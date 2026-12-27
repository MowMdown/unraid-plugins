package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// DNS runs on its own port behind a redirect. Holding port 53, even on just
// this address, would stop a Pi-hole or AdGuard container from publishing it.
const dnsPort = 10053

// Not reachable from the WiFi network unless LAN access is on.
var privateNets = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "169.254.0.0/16"}

func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().As4()
	n := binary.BigEndian.Uint32(b[:]) | (1<<(32-p.Bits()) - 1)
	binary.BigEndian.PutUint32(b[:], n)
	return netip.AddrFrom4(b)
}

// Container has its own LAN address (Unraid's "Custom: br0" networks).
type Container struct {
	Name string
	IP   netip.Addr
	Dev  string // interface the server reaches it through
}

// Reachable reports whether the server itself can talk to the container. A
// macvlan or ipvlan container is cut off from its own host unless Unraid's
// "Host access to custom networks" has set up a shim or vhost interface.
func (c Container) Reachable() bool { return isShim(c.Dev) }

// blocked marks forwarded packets that clients may not send.
const blocked = "0x10000000/0x10000000"

// firewall builds the iptables-restore input. Only our own chains are listed,
// so with --noflush nothing else is touched.
//
// The decision is made in the mangle table and only carried out in the filter
// table, so it holds when something flushes the filter table: whatever is still
// marked then is dropped on its way out.
func firewall(c Config, uplinks []string, containers []Container, mgmtPorts []string) string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	outs := slices.Clone(uplinks)

	w("*mangle")
	// No faked source addresses. A device has none yet when it asks for one.
	w(":WIFI_AP_IN - [0:0]")
	w("-A WIFI_AP_IN -i %s -s 0.0.0.0/32 -p udp --dport 67 -j RETURN", apLink)
	w("-A WIFI_AP_IN -i %s ! -s %s -j DROP", apLink, c.Address.Masked())

	w(":WIFI_AP_LOCAL - [0:0]")
	if !c.Management {
		for _, port := range mgmtPorts {
			w("-A WIFI_AP_LOCAL -i %s -p tcp --dport %s -j DROP", apLink, port)
		}
	}

	w(":WIFI_AP_FWD - [0:0]")
	w("-A WIFI_AP_FWD -m conntrack --ctstate RELATED,ESTABLISHED -j RETURN")
	if !c.LAN {
		for _, up := range uplinks {
			w("-A WIFI_AP_FWD -i %s -o %s -j MARK --set-xmark %s", up, apLink, blocked)
		}
	}
	w("-A WIFI_AP_FWD ! -i %s -j RETURN", apLink)
	w("-A WIFI_AP_FWD -m conntrack --ctstate DNAT -j RETURN") // published container ports
	for _, ct := range containers {
		if ct.Reachable() {
			w("-A WIFI_AP_FWD -d %s -o %s -j RETURN", ct.IP, ct.Dev)
			if !slices.Contains(outs, ct.Dev) {
				outs = append(outs, ct.Dev)
			}
		}
	}
	for _, n := range privateNets {
		if c.LAN {
			for _, up := range uplinks {
				w("-A WIFI_AP_FWD -d %s -o %s -j RETURN", n, up)
			}
		}
		w("-A WIFI_AP_FWD -d %s -j MARK --set-xmark %s", n, blocked)
	}
	if c.Internet {
		for _, up := range uplinks {
			w("-A WIFI_AP_FWD -o %s -j RETURN", up)
		}
	}
	w("-A WIFI_AP_FWD -j MARK --set-xmark %s", blocked)

	w(":WIFI_AP_OUT - [0:0]")
	w("-A WIFI_AP_OUT -m mark --mark %s -j DROP", blocked)
	w("COMMIT")

	w("*filter")
	w(":WIFI_AP - [0:0]")
	w("-A WIFI_AP -m mark --mark %s -j REJECT", blocked)
	w("-A WIFI_AP -o %s -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT", apLink)
	// Published container ports: leave the verdict to Docker's own rules.
	w("-A WIFI_AP -i %s -m conntrack ! --ctstate DNAT -j ACCEPT", apLink)
	w("COMMIT")

	w("*nat")
	w(":WIFI_AP_PRE - [0:0]")
	w(":WIFI_AP_POST - [0:0]")
	for _, proto := range []string{"udp", "tcp"} {
		w("-A WIFI_AP_PRE -i %s -d %s -p %s --dport 53 -j REDIRECT --to-ports %d", apLink, c.Address.Addr(), proto, dnsPort)
	}
	for _, out := range outs {
		w("-A WIFI_AP_POST -s %s -o %s -j MASQUERADE", c.Address.Masked(), out)
	}
	w("COMMIT")
	return b.String()
}

// managementPorts are the ports that control the server: the ones set under
// Management Access, and the consoles of VMs, which listen on every interface.
func managementPorts(ident map[string]string) []string {
	ports := []string{"5700:5999"}
	for _, p := range [][2]string{{"PORT", "80"}, {"PORTSSL", "443"}, {"PORTSSH", "22"}, {"PORTTELNET", "23"}} {
		port := p[1]
		if n, err := strconv.ParseUint(ident[p[0]], 10, 16); err == nil && n > 0 {
			port = ident[p[0]]
		}
		ports = append(ports, port)
	}
	return ports
}

var hooks = [][3]string{
	{"mangle", "PREROUTING", "WIFI_AP_IN"},
	{"mangle", "INPUT", "WIFI_AP_LOCAL"},
	{"mangle", "FORWARD", "WIFI_AP_FWD"},
	{"mangle", "POSTROUTING", "WIFI_AP_OUT"},
	{"filter", "FORWARD", "WIFI_AP"},
	{"nat", "PREROUTING", "WIFI_AP_PRE"},
	{"nat", "POSTROUTING", "WIFI_AP_POST"},
}

// syncFirewall reloads our chains when the rules changed or went missing.
func (d *daemon) syncFirewall(rules string) error {
	missing := false
	for _, h := range hooks {
		if _, err := run("iptables", "-w", "-t", h[0], "-C", h[1], "-j", h[2]); err != nil {
			missing = true
		}
	}
	if !missing && rules == d.rules {
		return nil
	}
	if _, err := runInput(rules, "iptables-restore", "-w", "--noflush"); err != nil {
		return err
	}
	for _, h := range hooks {
		if _, err := run("iptables", "-w", "-t", h[0], "-C", h[1], "-j", h[2]); err == nil {
			continue
		}
		if _, err := run("iptables", "-w", "-t", h[0], "-I", h[1], "1", "-j", h[2]); err != nil {
			return err
		}
	}
	d.rules = rules
	return nil
}

func (d *daemon) clearFirewall() {
	for _, h := range hooks {
		// Failures just mean it isn't there.
		run("iptables", "-w", "-t", h[0], "-D", h[1], "-j", h[2])
		run("iptables", "-w", "-t", h[0], "-F", h[2])
		run("iptables", "-w", "-t", h[0], "-X", h[2])
	}
	d.rules = ""
}

// routeDevs returns the interfaces named in `ip route` output, without ours.
func routeDevs(out string) []string {
	var devs []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if i := slices.Index(f, "dev"); i >= 0 && i+1 < len(f) && f[i+1] != apLink && !slices.Contains(devs, f[i+1]) {
			devs = append(devs, f[i+1])
		}
	}
	return devs
}

func uplinks() ([]string, error) {
	out, err := run("ip", "-4", "route", "show")
	return parseUplinks(out), err
}

// parseUplinks finds the interfaces that lead to the LAN: those with a default
// route, and the shims Unraid adds for host access, which take over the LAN's
// own route from br0.
func parseUplinks(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		devs := routeDevs(line)
		if strings.HasPrefix(line, "default ") || (len(devs) > 0 && isShim(devs[0])) {
			lines = append(lines, line)
		}
	}
	return routeDevs(strings.Join(lines, "\n"))
}

func isShim(dev string) bool {
	return strings.HasPrefix(dev, "shim-") || strings.HasPrefix(dev, "vhost")
}

// Tried in order when the address is left to us. The first one is what nearly
// everybody gets, so it stays the same across restarts.
var autoAddresses = []string{"10.77.0.1/24", "10.177.77.1/24", "172.31.77.1/24", "192.168.177.1/24"}

// pickAddress returns the configured address, or the first free automatic one.
func pickAddress(want netip.Prefix, ipAddrOut string) (netip.Prefix, error) {
	if want.IsValid() {
		return want, checkOverlap(want, ipAddrOut)
	}
	for _, a := range autoAddresses {
		if p := netip.MustParsePrefix(a); checkOverlap(p, ipAddrOut) == nil {
			return p, nil
		}
	}
	return want, errors.New("no free address found for the WiFi network; set one in the advanced settings")
}

// checkOverlap refuses a subnet the server already uses elsewhere.
func checkOverlap(p netip.Prefix, ipAddrOut string) error {
	for _, line := range strings.Split(ipAddrOut, "\n") {
		f := strings.Fields(line) // 2: br0 inet 192.168.1.10/24 ...
		if len(f) < 4 || f[1] == apLink {
			continue
		}
		if q, err := netip.ParsePrefix(f[3]); err == nil && q.Overlaps(p) {
			return fmt.Errorf("the WiFi subnet %s overlaps %s on %s; choose another address", p.Masked(), q.Masked(), f[1])
		}
	}
	return nil
}

func dnsmasqArgs(c Config, hostname, runDir string) []string {
	first, last := c.Address.Masked().Addr().Next(), lastAddr(c.Address).Prev()
	ip := c.Address.Addr()
	// Hand out the larger side of our own address, leaving up to ten addresses
	// next to it free for devices set up by hand.
	var lo, hi netip.Addr
	if below, above := distance(first, ip), distance(ip, last); above >= below {
		lo, hi = step(ip, min(11, above/2+1)), last
	} else {
		lo, hi = first, step(ip, -min(11, below/2+1))
	}
	return []string{
		"--keep-in-foreground", "--conf-file=/dev/null", "--log-facility=-", "--pid-file=",
		"--interface=" + apLink, "--except-interface=lo", "--bind-interfaces",
		fmt.Sprintf("--port=%d", dnsPort),
		"--dhcp-authoritative",
		// Device names and addresses stay out of the syslog, which people
		// share when they ask for help.
		"--quiet-dhcp",
		// Devices choose their own names. Keep those out of the way of real
		// ones, or one calling itself "wpad" or "nas" would get their traffic.
		// The domain isn't handed out, so nothing searches it.
		"--dhcp-fqdn", "--domain=wifi-ap.internal", "--dhcp-option=option:domain-name",
		fmt.Sprintf("--dhcp-range=%s,%s,12h", lo, hi),
		"--dhcp-leasefile=" + runDir + "/leases",
		"--dhcp-option=option:router," + ip.String(),
		"--dhcp-option=option:dns-server," + ip.String(),
		// The server's hosts file says its name is 127.0.0.1, which is no use
		// to anyone else.
		"--no-hosts",
		"--host-record=" + hostname + "," + ip.String(),
	}
}

func distance(a, b netip.Addr) int {
	x, y := a.As4(), b.As4()
	return int(binary.BigEndian.Uint32(y[:])) - int(binary.BigEndian.Uint32(x[:]))
}

func step(a netip.Addr, n int) netip.Addr {
	b := a.As4()
	binary.BigEndian.PutUint32(b[:], uint32(int(binary.BigEndian.Uint32(b[:]))+n))
	return netip.AddrFrom4(b)
}

// includeInterface adds or removes ap0 in Unraid's "Interface Extra" list,
// which is what makes the webGUI, SMB, NFS and SSH listen on it. The user's
// other entries stay as they are.
func includeInterface(path string, on bool) (changed bool, err error) {
	kv, err := readKV(path)
	if err != nil {
		return false, err
	}
	list := strings.Fields(kv["include_interfaces"])
	if slices.Contains(list, apLink) == on {
		return false, nil
	}
	if on {
		list = append(list, apLink)
	} else {
		list = slices.DeleteFunc(list, func(s string) bool { return s == apLink })
	}
	return true, writeFile(path, fmt.Sprintf("include_interfaces=\"%s\"\nexclude_interfaces=\"%s\"\n",
		strings.Join(list, " "), kv["exclude_interfaces"]))
}

// lanContainers asks Docker for running containers with their own LAN address.
// Docker being stopped is normal (no array yet) and yields none.
func (d *daemon) lanContainers() ([]Container, error) {
	if !exists(d.dockerSock) {
		return nil, nil
	}
	hc := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", d.dockerSock)
		},
	}}
	get := func(path string, v any) error {
		resp, err := hc.Get("http://docker" + path)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("docker %s: %s", path, resp.Status)
		}
		return json.NewDecoder(resp.Body).Decode(v)
	}
	var nets []struct{ Name, Driver string }
	if err := get("/networks", &nets); err != nil {
		if errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "connection refused") {
			return nil, nil
		}
		return nil, err
	}
	own := map[string]bool{}
	for _, n := range nets {
		own[n.Name] = n.Driver == "macvlan" || n.Driver == "ipvlan"
	}
	var cts []struct {
		Names           []string
		NetworkSettings struct {
			Networks map[string]struct{ IPAddress string }
		}
	}
	if err := get("/containers/json", &cts); err != nil {
		return nil, err
	}
	var out []Container
	for _, ct := range cts {
		for name, n := range ct.NetworkSettings.Networks {
			ip, err := netip.ParseAddr(n.IPAddress)
			if !own[name] || err != nil || len(ct.Names) == 0 {
				continue
			}
			c := Container{Name: strings.TrimPrefix(ct.Names[0], "/"), IP: ip}
			if route, err := run("ip", "-4", "-o", "route", "get", ip.String()); err == nil {
				if devs := routeDevs(route); len(devs) > 0 {
					c.Dev = devs[0]
				}
			}
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b Container) int { return a.IP.Compare(b.IP) })
	return out, nil
}
