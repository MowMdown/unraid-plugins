// wifi-ap turns an Unraid server's WiFi card into an always-on access point, so
// devices can join it and use the services running on the server.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/syslog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type daemon struct {
	cfgPath, extraCfg, wirelessCfg string
	runDir, dockerSock, svcsScript string
	identCfg                       string
	interval                       time.Duration
	noRadio                        bool // tests: use an existing ap0
	hostname, rules                string
	containers                     []Container // last known, with their own LAN address
	dockerErr                      string      // last one logged
}

type client struct {
	Name   string `json:"name"`
	IP     string `json:"ip"`
	MAC    string `json:"mac"`
	Signal int    `json:"signal,omitempty"` // dBm
	Joined int64  `json:"joined,omitempty"` // unix time
}

// status is read by the settings page.
type status struct {
	State       string   `json:"state"` // starting, running, error, disabled, stopped
	Message     string   `json:"message,omitempty"`
	Band        string   `json:"band,omitempty"`
	Channel     int      `json:"channel,omitempty"`
	Width       int      `json:"width,omitempty"`
	Security    string   `json:"security,omitempty"`
	Address     string   `json:"address,omitempty"`
	NeedsRegion bool     `json:"needs_region,omitempty"` // 5 GHz may work with one
	Clients     []client `json:"clients,omitempty"`
	Unreachable []string `json:"unreachable,omitempty"` // containers that need host access
}

var errRegionChanged = errors.New("the region in Unraid's WiFi settings changed")

func logf(format string, a ...any) { log.Printf(format, a...) }

func main() {
	log.SetFlags(0)
	d := &daemon{}
	flag.StringVar(&d.cfgPath, "config", "/boot/config/plugins/wifi-ap/wifi-ap.cfg", "settings file")
	flag.StringVar(&d.extraCfg, "extra", "/boot/config/network-extra.cfg", "Unraid's extra listening interfaces")
	flag.StringVar(&d.wirelessCfg, "wireless", "/boot/config/wireless.cfg", "Unraid's WiFi client settings")
	flag.StringVar(&d.identCfg, "ident", "/boot/config/ident.cfg", "Unraid's management settings")
	flag.DurationVar(&d.interval, "interval", 10*time.Second, "how often to check the network, and the first retry delay")
	flag.StringVar(&d.runDir, "run", "/var/run/wifi-ap", "runtime directory")
	flag.StringVar(&d.dockerSock, "docker", "/var/run/docker.sock", "Docker socket")
	flag.StringVar(&d.svcsScript, "services", "/usr/local/emhttp/webGui/scripts/update_services", "script that makes Unraid's services rebind")
	flag.BoolVar(&d.noRadio, "no-radio", false, "use an existing ap0 interface (for tests)")
	flag.Parse()
	d.hostname, _ = os.Hostname()

	switch flag.Arg(0) {
	case "daemon":
		if w, err := syslog.New(syslog.LOG_DAEMON|syslog.LOG_INFO, "wifi-ap"); err == nil {
			log.SetOutput(w)
		}
		if err := d.serve(); err != nil {
			logf("%v", err)
			os.Exit(1)
		}
	case "uninstall":
		if _, err := includeInterface(d.extraCfg, false); err != nil {
			log.Fatal(err)
		}
		d.rebindServices()
	default:
		log.Fatal("usage: wifi-ap [flags] daemon|uninstall")
	}
}

func (d *daemon) serve() error {
	if err := os.MkdirAll(d.runDir, 0o700); err != nil {
		return err
	}
	if err := ensureConfig(d.cfgPath, d.hostname); err != nil {
		return err
	}
	// A crash leaves these running, and they would block the new ones. KILL
	// frees their ports right away.
	run("pkill", "-KILL", "-x", "wifi-ap-radio|wifi-ap-dhcp")
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGTERM, syscall.SIGINT)

	wait, lastErr := d.interval, ""
	for {
		kv, err := readKV(d.cfgPath)
		if err != nil {
			return err
		}
		c, err := parseConfig(kv)
		if err == nil && !c.Enabled {
			d.report(status{State: "disabled"})
			d.rebindServices()
			<-quit
			return nil
		}
		if err == nil {
			d.report(status{State: "starting"})
			began := time.Now()
			err = d.session(c, quit)
			d.teardown()
			if err == nil {
				d.report(status{State: "stopped"})
				return nil
			}
			if err == errRegionChanged {
				logf("%v, restarting", err)
				continue
			}
			if time.Since(began) > 5*time.Minute {
				wait = d.interval
			}
		}
		if err.Error() != lastErr { // once is enough for the syslog
			lastErr = err.Error()
			logf("%v (will keep trying)", err)
		}
		d.report(status{State: "error", Message: err.Error()})
		select {
		case <-quit:
			d.report(status{State: "stopped"})
			return nil
		case <-time.After(wait):
			wait = min(2*wait, 2*time.Minute)
		}
	}
}

// session runs the network until something fails (error) or we're told to stop.
func (d *daemon) session(c Config, quit <-chan os.Signal) error {
	var err error
	if c.Country, err = d.unraidWiFi(); err != nil {
		return err
	}
	addrs, err := run("ip", "-4", "-o", "addr", "show")
	if err != nil {
		return err
	}
	if c.Address, err = pickAddress(c.Address, addrs); err != nil {
		return err
	}
	// The rules go in before anybody can join.
	if err := d.sync(c); err != nil {
		return err
	}
	var air onAirState
	radio := &child{done: make(chan struct{})}
	if !d.noRadio {
		if air, radio, err = d.startRadio(c); err != nil {
			return err
		}
		defer radio.stop()
	}

	// IPv4 only: nothing here filters or routes IPv6.
	if err := os.WriteFile("/proc/sys/net/ipv6/conf/"+apLink+"/disable_ipv6", []byte("1"), 0); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := run("ip", "addr", "replace", c.Address.String(), "brd", "+", "dev", apLink); err != nil {
		return err
	}
	if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1"), 0); err != nil {
		return err
	}
	dnsmasq, err := d.alias("dnsmasq", "wifi-ap-dhcp")
	if err != nil {
		return err
	}
	dhcp, err := startChild(dnsmasq, dnsmasqArgs(c, d.hostname, d.runDir)...)
	if err != nil {
		return err
	}
	defer dhcp.stop()
	if _, err := includeInterface(d.extraCfg, true); err != nil {
		return err
	}
	d.rebindServices()
	d.report(d.running(c, air))
	logf("on air at %s (channel %d, %d MHz, %s)", c.Address.Addr(), air.Number, air.Width(), air.Security)

	tick := time.NewTicker(d.interval)
	defer tick.Stop()
	for {
		select {
		case <-quit:
			return nil
		case <-radio.done:
			return fmt.Errorf("the access point stopped: %w", radio.err)
		case <-dhcp.done:
			return fmt.Errorf("the DHCP server stopped: %w", dhcp.err)
		case <-tick.C:
			if region, err := d.unraidWiFi(); err != nil {
				return err
			} else if region != c.Country {
				return errRegionChanged
			}
			if !onAir() {
				return errors.New("the access point went off the air")
			}
			// Docker networks and the default route come and go.
			if err := d.sync(c); err != nil {
				return err
			}
			d.report(d.running(c, air))
		}
	}
}

// sync brings the firewall in line with the current routes and containers.
func (d *daemon) sync(c Config) error {
	ups, err := uplinks()
	if err != nil {
		return err
	}
	// Trouble with Docker must not take the network down: keep the last list.
	if containers, err := d.lanContainers(); err == nil {
		d.containers, d.dockerErr = containers, ""
	} else if err.Error() != d.dockerErr {
		d.dockerErr = err.Error()
		logf("listing containers: %v", err)
	}
	ident, err := readKV(d.identCfg)
	if err != nil {
		return err
	}
	return d.syncFirewall(firewall(c, ups, d.containers, managementPorts(ident)))
}

func (d *daemon) running(c Config, air onAirState) status {
	st := status{State: "running", Band: air.Band(), Channel: air.Number, Width: air.Width(), Security: air.Security, Address: c.Address.Addr().String(), NeedsRegion: needsRegion(c, air), Clients: d.clients()}
	for _, ct := range d.containers {
		if !ct.Reachable() {
			st.Unreachable = append(st.Unreachable, ct.Name)
		}
	}
	return st
}

// teardown leaves Unraid's services bound to our address. Rebinding restarts
// Samba and NFS for the whole LAN, which a radio hiccup must not do; when the
// network goes away for good, rc.wifi-ap asks for it.
func (d *daemon) teardown() {
	d.clearFirewall()
	if d.noRadio {
		run("ip", "addr", "flush", "dev", apLink)
	} else {
		d.stopRadio()
	}
}

// rebindServices has Unraid restart the services whose addresses changed. It
// leaves the others alone.
func (d *daemon) rebindServices() {
	if exists(d.svcsScript) {
		if _, err := run(d.svcsScript); err != nil {
			logf("%v", err)
		}
	}
}

// clients lists the devices on the network now. The leases alone would keep
// showing ones that left hours ago.
func (d *daemon) clients() []client {
	b, _ := os.ReadFile(filepath.Join(d.runDir, "leases"))
	leases := parseLeases(string(b))
	if d.noRadio {
		return leases
	}
	out, err := run("iw", "dev", apLink, "station", "dump")
	if err != nil {
		logf("%v", err)
		return nil
	}
	return connected(out, leases, time.Now())
}

// connected reads `iw station dump` and adds the names and addresses we know.
// Devices with an address set by hand, or just joining, have none.
func connected(dump string, leases []client, now time.Time) []client {
	var out []client
	for _, block := range strings.Split("\n"+dump, "\nStation ")[1:] {
		mac, _, _ := strings.Cut(block, " ")
		c := client{MAC: mac}
		if i := slices.IndexFunc(leases, func(l client) bool { return l.MAC == mac }); i >= 0 {
			c = leases[i]
		}
		authorized := false
		for _, line := range strings.Split(block, "\n") {
			k, v, _ := strings.Cut(strings.TrimSpace(line), ":")
			f := strings.Fields(v)
			if len(f) == 0 {
				continue
			}
			switch k {
			case "authorized": // has given the right password
				authorized = f[0] == "yes"
			case "signal avg":
				c.Signal, _ = strconv.Atoi(f[0])
			case "connected time":
				if s, err := strconv.ParseInt(f[0], 10, 64); err == nil {
					c.Joined = now.Unix() - s
				}
			}
		}
		if authorized {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b client) int { return strings.Compare(a.MAC, b.MAC) })
	return out
}

func parseLeases(leases string) []client {
	var out []client
	for _, line := range strings.Split(leases, "\n") {
		if f := strings.Fields(line); len(f) >= 4 { // expiry mac ip name client-id
			out = append(out, client{Name: strings.TrimSuffix(strings.Trim(f[3], "*"), ".wifi-ap.internal"), IP: f[2], MAC: f[1]})
		}
	}
	return out
}

func (d *daemon) report(s status) {
	b, _ := json.Marshal(s)
	if err := writeFile(filepath.Join(d.runDir, "status.json"), string(b)); err != nil {
		logf("%v", err)
	}
}

// alias links a system binary under another process name. Unraid's own scripts
// stop WiFi with `pkill wpa_supplicant` and `killall dnsmasq`.
func (d *daemon) alias(program, name string) (string, error) {
	path, err := exec.LookPath(program)
	if err != nil {
		return "", err
	}
	link := filepath.Join(d.runDir, name)
	if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return link, os.Symlink(path, link)
}

// child is a supervised process. err is valid once done is closed.
type child struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

type logWriter string

func (w logWriter) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(p)), "\n") {
		logf("%s: %s", string(w), line)
	}
	return len(p), nil
}

func startChild(path string, args ...string) (*child, error) {
	c := &child{cmd: exec.Command(path, args...), done: make(chan struct{})}
	out := logWriter(filepath.Base(path))
	c.cmd.Stdout, c.cmd.Stderr = out, out
	if err := c.cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		if c.err = c.cmd.Wait(); c.err == nil {
			c.err = errors.New("it exited")
		}
		close(c.done)
	}()
	return c, nil
}

func (c *child) stop() {
	c.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-c.done:
	case <-time.After(5 * time.Second):
		c.cmd.Process.Kill()
		<-c.done
	}
}

func (c *child) waitOnAir(limit time.Duration) error {
	deadline := time.After(limit)
	for {
		if onAir() {
			return nil
		}
		select {
		case <-c.done:
			return c.err
		case <-deadline:
			return errors.New("it did not come up in time")
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func run(name string, args ...string) (string, error) { return runInput("", name, args...) }

func runInput(stdin, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
