package main

import (
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func valid() map[string]string {
	return map[string]string{"SSID": "Tower", "PASSPHRASE": "correct horse!!"}
}

func TestParseConfig(t *testing.T) {
	c, err := parseConfig(valid())
	if err != nil {
		t.Fatal(err)
	}
	if !c.Enabled || !c.Internet || c.LAN || c.Address.IsValid() || c.Channel != 0 {
		t.Errorf("defaults: %+v", c)
	}
	short := valid()
	short["PASSPHRASE"] = "8 chars!" // the least WPA2 allows
	if _, err := parseConfig(short); err != nil {
		t.Error(err)
	}
	for _, bad := range [][2]string{
		{"SSID", ""}, {"SSID", strings.Repeat("a", 33)}, {"SSID", `a"b`}, {"SSID", "a\x01"},
		{"PASSPHRASE", "7 chars"}, {"SECURITY", "open"}, {"PASSPHRASE", `quote"quote"quote`}, {"PASSPHRASE", `back\slash\slash`}, {"PASSPHRASE", "dollar$sign$sign"}, {"PASSPHRASE", strings.Repeat("a", 64)},
		{"BAND", "6"}, {"CHANNEL", "x"},
		{"ADDRESS", "10.77.0.0/24"}, {"ADDRESS", "10.77.0.255/24"}, {"ADDRESS", "8.8.8.8/24"}, {"ADDRESS", "10.0.0.1/8"}, {"ADDRESS", "fd00::1/64"},
	} {
		kv := valid()
		kv[bad[0]] = bad[1]
		if _, err := parseConfig(kv); err == nil {
			t.Errorf("accepted %s=%q", bad[0], bad[1])
		}
	}
}

func TestEnsureConfigKeepsSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "wifi-ap.cfg")
	if err := ensureConfig(path, "Tower"); err != nil {
		t.Fatal(err)
	}
	first, _ := readKV(path)
	if c, err := parseConfig(first); err != nil || c.SSID != "Tower" || len(c.Passphrase) != 12 {
		t.Fatalf("%+v %v", c, err)
	}
	if err := ensureConfig(path, "Other"); err != nil {
		t.Fatal(err)
	}
	if again, _ := readKV(path); again["PASSPHRASE"] != first["PASSPHRASE"] || again["SSID"] != "Tower" {
		t.Error("second run changed the settings")
	}
}

const intelPhy = `Wiphy phy0
	Band 1:
		Frequencies:
			* 2412.0 MHz [1] (22.0 dBm)
			* 2437.0 MHz [6] (22.0 dBm)
			* 2484.0 MHz [14] (disabled)
	Band 2:
		Frequencies:
			* 5180.0 MHz [36] (22.0 dBm) (no IR)
			* 5200.0 MHz [40] (22.0 dBm) (no IR)
			* 5260.0 MHz [52] (22.0 dBm) (no IR, radar detection)
	Supported Ciphers:
		* CCMP-128 (00-0f-ac:4)
		* CMAC (00-0f-ac:6)
	Supported interface modes:
		 * managed
		 * AP
		 * AP/VLAN
	Band 4:
			* 5955.0 MHz [1] (22.0 dBm)
`

func TestPlans(t *testing.T) {
	info := parsePhy(intelPhy)
	chans := info.Chans
	if !info.AP || !info.PMF || len(chans) != 2 {
		t.Fatalf("%+v", info)
	}
	if parsePhy(strings.Replace(intelPhy, "\t\t * AP\n", "", 1)).AP {
		t.Error("AP/VLAN alone is not access point mode")
	}
	if p, err := plans(chans, "auto", 0); err != nil || len(p) != 1 || p[0].Number != 6 || p[0].Width() != 20 {
		t.Errorf("2.4-only card: %+v %v", p, err)
	}
	if _, err := plans(chans, "5", 0); err == nil {
		t.Error("offered 5 GHz on a card that can't")
	}

	full := []Channel{{2437, 6}, {5180, 36}, {5200, 40}, {5220, 44}, {5240, 48}, {5745, 149}, {5765, 153}, {5825, 165}}
	p, err := plans(full, "auto", 0)
	if err != nil || len(p) != 2 || p[0].Number != 36 || p[0].Center != 5210 || p[0].HT40 != 1 || p[1].Band() != "2.4" {
		t.Errorf("full card: %+v %v", p, err)
	}
	for _, want := range []Plan{
		{Channel{5220, 44}, 1, 5210}, {Channel{5240, 48}, -1, 5210},
		{Channel{5765, 153}, -1, 0}, // 157 and 161 missing, so 40 MHz
		{Channel{5825, 165}, 0, 0},
	} {
		if p, err := plans(full, "auto", want.Number); err != nil || p[0] != want {
			t.Errorf("channel %d: %+v %v", want.Number, p, err)
		}
	}
}

// An Intel card: 5 GHz is closed until a scan has heard a country.
func TestLearnRegion(t *testing.T) {
	dir := t.TempDir()
	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\ncd "+dir+"\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(dir, "before"), []byte(intelPhy), 0o600)
	os.WriteFile(filepath.Join(dir, "after"), []byte(strings.ReplaceAll(intelPhy, " (no IR)", "")), 0o600)
	stub("ip", `[ "$*" = "link set wlan0 up" ] && touch up`)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	// The first scan reports busy, the second one hears a neighbour.
	stub("iw", `case "$*" in
"dev wlan0 scan") [ -e up ] || exit 1; [ -e tried ] && touch heard; touch tried; [ -e heard ] ;;
"phy phy0 info") [ -e heard ] && cat after || cat before ;;
esac`)
	if got := learnRegion("phy0"); !has5GHz(got) || len(got) != 4 {
		t.Errorf("after hearing a neighbour: %v", got)
	}
	stub("iw", `[ "$1" = phy ] && cat before; true`)
	if got := learnRegion("phy0"); has5GHz(got) || len(got) != 2 {
		t.Errorf("with no neighbours: %v", got)
	}
}

func TestSupplicantConf(t *testing.T) {
	c := Config{SSID: "IEEE", Passphrase: "password"}
	got, err := supplicantConf(c, Plan{Channel{5180, 36}, 1, 5210}, "wpa2", true, "/run/x")
	if err != nil {
		t.Fatal(err)
	}
	// Test vector from IEEE 802.11i, annex H.4.
	for _, want := range []string{"ssid=49454545\n", "psk=f42c6fc52df0ebef9ebb4b90b38a5f902e83fe1b135a70e23aed762e9710a12e\n", "vht_center_freq1=5210\n", "ht40=1\n",
		"wps_disabled=1\n", "ieee80211w=1\n", "key_mgmt=WPA-PSK\n", "ap_isolate=0\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "password") {
		t.Error("plain password in the WPA2 config")
	}

	c.Isolate = true
	mixed, _ := supplicantConf(c, Plan{}, "mixed", true, "/run/x")
	wpa3, _ := supplicantConf(c, Plan{}, "wpa3", true, "/run/x")
	for _, want := range []string{"key_mgmt=WPA-PSK SAE\n", "sae_password=\"password\"\n", "ieee80211w=1\n", "psk=f42c", "ap_isolate=1\n"} {
		if !strings.Contains(mixed, want) {
			t.Errorf("mixed: missing %q in\n%s", want, mixed)
		}
	}
	if !strings.Contains(wpa3, "ieee80211w=2\n") || strings.Contains(wpa3, "psk=") {
		t.Errorf("wpa3:\n%s", wpa3)
	}
	if old, _ := supplicantConf(c, Plan{}, "wpa2", false, "/run/x"); strings.Contains(old, "ieee80211w") {
		t.Error("frame protection on a card without it")
	}
}

func TestDHCPRange(t *testing.T) {
	for addr, want := range map[string]string{
		"10.77.0.1/24":   "10.77.0.12,10.77.0.254",
		"10.77.0.254/24": "10.77.0.1,10.77.0.243",
		"10.77.0.1/28":   "10.77.0.8,10.77.0.14",
	} {
		args := dnsmasqArgs(Config{Address: netip.MustParsePrefix(addr)}, "tower", "/run/x")
		if !slices.Contains(args, "--dhcp-range="+want+",12h") {
			t.Errorf("%s: want %s in %v", addr, want, args)
		}
	}
}

// The settings page compares against default.cfg to tell what was changed.
func TestDefaultsMatchPage(t *testing.T) {
	kv, err := readKV("src/default.cfg")
	if err != nil || len(kv) != 11 {
		t.Fatalf("%v %v", kv, err)
	}
	kv["SSID"], kv["PASSPHRASE"] = valid()["SSID"], valid()["PASSPHRASE"]
	page, err := parseConfig(kv)
	if err != nil {
		t.Fatal(err)
	}
	if ours, _ := parseConfig(valid()); page != ours {
		t.Errorf("default.cfg gives %+v, the daemon %+v", page, ours)
	}
}

func TestPickAddress(t *testing.T) {
	const lan = "9: br0    inet 10.77.3.10/16 brd 10.77.255.255 scope global br0\n"
	const all = "9: br0    inet 10.0.0.2/8 scope global br0\n8: x    inet 172.16.0.1/12 scope global x\n7: y    inet 192.168.0.1/16 scope global y\n"
	for _, tc := range []struct{ want, addrs, got string }{
		{"", "", "10.77.0.1/24"}, {"", lan, "10.177.77.1/24"}, {"", all, ""},
		{"10.5.0.1/24", lan, "10.5.0.1/24"}, {"10.77.0.1/24", lan, ""},
	} {
		want, _ := netip.ParsePrefix(tc.want)
		got, err := pickAddress(want, tc.addrs)
		if (err == nil) != (tc.got != "") || (err == nil && got.String() != tc.got) {
			t.Errorf("%q: got %v, %v", tc.want, got, err)
		}
	}
}

func TestOverlap(t *testing.T) {
	out := "1: lo    inet 127.0.0.1/8 scope host lo\n9: br0    inet 10.77.3.10/16 brd 10.77.255.255 scope global br0\n"
	if checkOverlap(netip.MustParsePrefix("10.77.0.1/24"), out) == nil {
		t.Error("missed an overlap with the LAN")
	}
	if err := checkOverlap(netip.MustParsePrefix("10.78.0.1/24"), out); err != nil {
		t.Error(err)
	}
}

func TestIncludeInterfaceKeepsOthers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "network-extra.cfg")
	os.WriteFile(path, []byte("include_interfaces=\"tailscale1\"\r\nexclude_interfaces=\"eth1\"\r\n"), 0o600)
	check := func(on, changed bool, include string) {
		t.Helper()
		got, err := includeInterface(path, on)
		kv, _ := readKV(path)
		if err != nil || got != changed || kv["include_interfaces"] != include || kv["exclude_interfaces"] != "eth1" {
			t.Errorf("changed=%v err=%v %v", got, err, kv)
		}
	}
	check(true, true, "tailscale1 ap0")
	check(true, false, "tailscale1 ap0")
	check(false, true, "tailscale1")
}

func TestParseUplinks(t *testing.T) {
	out := `default via 192.168.1.1 dev br0 proto dhcp metric 1009
10.77.0.0/24 dev ap0 proto kernel scope link src 10.77.0.1
172.17.0.0/16 dev docker0 proto kernel scope link src 172.17.0.1
192.168.1.0/24 dev shim-br0 proto kernel scope link src 192.168.1.10
192.168.1.0/24 dev br0 proto kernel scope link src 192.168.1.10 metric 1
192.168.122.0/24 dev virbr0 proto kernel scope link src 192.168.122.1 linkdown
`
	if got := parseUplinks(out); !slices.Equal(got, []string{"br0", "shim-br0"}) {
		t.Error(got)
	}
}

func TestSecurityModes(t *testing.T) {
	for _, tc := range []struct {
		want string
		pmf  bool
		try  []string
	}{
		{"mixed", true, []string{"mixed", "wpa2"}}, {"mixed", false, []string{"wpa2"}},
		{"wpa2", true, []string{"wpa2"}}, {"wpa3", true, []string{"wpa3"}}, {"wpa3", false, nil},
	} {
		got, err := securityModes(tc.want, tc.pmf)
		if !slices.Equal(got, tc.try) || (err != nil) != (tc.try == nil) {
			t.Errorf("%s pmf=%v: %v %v", tc.want, tc.pmf, got, err)
		}
	}
}

func TestManagementPorts(t *testing.T) {
	got := managementPorts(map[string]string{"PORT": "8080", "PORTSSL": "1 -j ACCEPT", "PORTSSH": ""})
	if want := []string{"5700:5999", "8080", "443", "22", "23"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestUnraidRegion(t *testing.T) {
	d := &daemon{wirelessCfg: filepath.Join(t.TempDir(), "wireless.cfg")}
	if got, err := d.unraidWiFi(); got != "" || err != nil {
		t.Errorf("no settings file: %q %v", got, err)
	}
	for cfg, want := range map[string]string{
		`REGION="DE"`: "DE", `REGION=""`: "", "REGION=\"\"\nREGION_XX=\"US\"": "",
		"REGION=\"00\"\nREGION_XX=\"nz\"": "NZ", "REGION=\"00\"\nREGION_XX=\"\"": "",
	} {
		os.WriteFile(d.wirelessCfg, []byte("[wlan0]\nWIFI=\"no\"\n"+cfg+"\n[Home]\nREGION=\"FR\"\n"), 0o600)
		if got, err := d.unraidWiFi(); got != want || err != nil {
			t.Errorf("%q: got %q, %v", cfg, got, err)
		}
	}
	os.WriteFile(d.wirelessCfg, []byte("[wlan0]\nWIFI=\"yes\"\n"), 0o600)
	if _, err := d.unraidWiFi(); err == nil {
		t.Error("took the card while Unraid is using it")
	}
}

func TestConnected(t *testing.T) {
	leases := parseLeases("1798400000 aa:bb:cc:00:00:01 10.77.0.20 iPhone.wifi-ap.internal *\n1798400000 aa:bb:cc:00:00:09 10.77.0.21 gone *\n")
	dump := `Station aa:bb:cc:00:00:02 (on ap0)
	authorized:	yes
Station aa:bb:cc:00:00:03 (on ap0)
	authorized:	no
Station aa:bb:cc:00:00:01 (on ap0)
	signal:  	-52 [-52, -62] dBm
	signal avg:	-53 [-53, -62] dBm
	authorized:	yes
	connected time:	90 seconds
`
	want := []client{
		{Name: "iPhone", IP: "10.77.0.20", MAC: "aa:bb:cc:00:00:01", Signal: -53, Joined: 910},
		{MAC: "aa:bb:cc:00:00:02"}, // address set by hand
	}
	if got := connected(dump, leases, time.Unix(1000, 0)); !slices.Equal(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got := connected("", leases, time.Unix(1000, 0)); got != nil {
		t.Errorf("nobody connected, got %+v", got)
	}
}
