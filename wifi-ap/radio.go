package main

import (
	"crypto/pbkdf2"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	wifiCard = "wlan0" // the only wireless name Unraid supports
	apLink   = "ap0"   // not wlan0: Unraid treats an active wlan0 as an uplink
)

// Channel is one the regulatory domain lets us start an access point on.
type Channel struct{ Freq, Number int }

// Plan is a channel plus the widest layout the neighbouring channels allow.
type Plan struct {
	Channel
	HT40   int // secondary channel: -1 below, 1 above, 0 none
	Center int // 80 MHz centre frequency, 0 if not available
}

func (p Plan) Band() string {
	if p.Freq < 3000 {
		return "2.4"
	}
	return "5"
}

func (p Plan) Width() int {
	switch {
	case p.Center != 0:
		return 80
	case p.HT40 != 0:
		return 40
	}
	return 20
}

var freqRE = regexp.MustCompile(`^\s+\* (\d+)(?:\.\d+)? MHz \[(\d+)\](.*)$`)

// phyInfo is what we need to know from `iw phy <phy> info`.
type phyInfo struct {
	AP    bool      // access point mode
	PMF   bool      // protected management frames, which WPA3 requires
	Chans []Channel // 2.4/5 GHz, no radar detection, may start transmitting
}

func parsePhy(out string) (info phyInfo) {
	inModes := false
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "Supported interface modes:") {
			inModes = true
			continue
		}
		if inModes {
			if t := strings.TrimSpace(line); strings.HasPrefix(t, "* ") {
				info.AP = info.AP || t == "* AP"
				continue
			}
			inModes = false
		}
		if strings.Contains(line, "(00-0f-ac:6)") { // the CMAC cipher
			info.PMF = true
		}
		m := freqRE.FindStringSubmatch(line)
		if m == nil || strings.Contains(m[3], "disabled") || strings.Contains(m[3], "no IR") || strings.Contains(m[3], "radar") {
			continue
		}
		freq, _ := strconv.Atoi(m[1])
		num, _ := strconv.Atoi(m[2])
		if freq < 5900 {
			info.Chans = append(info.Chans, Channel{freq, num})
		}
	}
	return info
}

// plans lists what to try, best first. Auto prefers 5 GHz and keeps 2.4 GHz as
// the fallback for cards whose driver refuses at start.
func plans(chans []Channel, band string, channel int) ([]Plan, error) {
	usable := map[int]Channel{}
	for _, c := range chans {
		usable[c.Number] = c
	}
	order := []int{36, 149, 40, 44, 48, 153, 157, 161, 165, 6, 1, 11}
	if channel != 0 {
		order = []int{channel}
	}
	var out []Plan
	seen := map[string]bool{}
	for _, n := range order {
		c, ok := usable[n]
		if !ok {
			continue
		}
		p := layout(c, usable)
		if (band != "auto" && band != p.Band()) || seen[p.Band()] {
			continue
		}
		seen[p.Band()] = true
		out = append(out, p)
	}
	if len(out) == 0 {
		if channel != 0 {
			return nil, fmt.Errorf("the card or your country's rules don't allow an access point on channel %d", channel)
		}
		if band == "5" {
			return nil, errors.New("this card can't run a 5 GHz access point here; set the region in Unraid's WiFi settings, or use 2.4 GHz")
		}
		return nil, errors.New("no channel is available for an access point; set the region in Unraid's WiFi settings")
	}
	return out, nil
}

func layout(c Channel, usable map[int]Channel) Plan {
	p := Plan{Channel: c}
	for _, first := range []int{36, 149} {
		i := (c.Number - first) / 4
		if c.Number < first || i > 3 || (c.Number-first)%4 != 0 {
			continue
		}
		has := func(n int) bool { _, ok := usable[first+4*n]; return ok }
		if pair := i ^ 1; has(pair) {
			p.HT40 = 1
			if pair < i {
				p.HT40 = -1
			}
			if has(0) && has(1) && has(2) && has(3) {
				p.Center = 5000 + 5*(first+6)
			}
		}
	}
	return p
}

// securityModes lists what to try, best first. Mixed falls back to WPA2 for
// drivers that claim to support WPA3 but refuse to start with it.
func securityModes(want string, pmf bool) ([]string, error) {
	switch {
	case want == "wpa3" && !pmf:
		return nil, errors.New("this WiFi card doesn't support WPA3; choose another security mode")
	case want == "mixed" && pmf:
		return []string{"mixed", "wpa2"}, nil
	case want == "mixed":
		return []string{"wpa2"}, nil
	}
	return []string{want}, nil
}

// supplicantConf runs wpa_supplicant as an access point. The name and key go in
// as hex. WPA3 needs the password itself, which parseConfig has checked for
// quotes and control characters.
func supplicantConf(c Config, p Plan, security string, pmf bool, ctrlDir string) (string, error) {
	psk, err := pbkdf2.Key(sha1.New, c.Passphrase, []byte(c.SSID), 4096, 32)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("ctrl_interface=%s", ctrlDir)
	if c.Country != "" {
		w("country=%s", c.Country)
	}
	isolate := 0
	if c.Isolate {
		isolate = 1
	}
	w("ap_isolate=%d", isolate)
	w("network={")
	w("\tmode=2")
	w("\tssid=%s", hex.EncodeToString([]byte(c.SSID)))
	w("\tproto=RSN")
	w("\tpairwise=CCMP")
	w("\tgroup=CCMP")
	w("\twps_disabled=1")
	keyMgmt := map[string]string{"wpa2": "WPA-PSK", "mixed": "WPA-PSK SAE", "wpa3": "SAE"}[security]
	w("\tkey_mgmt=%s", keyMgmt)
	if security != "wpa3" {
		w("\tpsk=%s", hex.EncodeToString(psk))
	}
	if security != "wpa2" {
		w("\tsae_password=\"%s\"", c.Passphrase)
	}
	// Protected management frames stop forged "disconnect" messages. Optional
	// where WPA2 devices may join, as older ones can't do it.
	switch {
	case security == "wpa3":
		w("\tieee80211w=2")
	case pmf:
		w("\tieee80211w=1")
	}
	w("\tfrequency=%d", p.Freq)
	if p.HT40 != 0 {
		w("\tht40=%d", p.HT40)
	}
	if p.Center != 0 {
		w("\tvht=1")
		w("\tmax_oper_chwidth=1")
		w("\tvht_center_freq1=%d", p.Center)
	}
	w("}")
	return b.String(), nil
}

// unraidWiFi reads Unraid's own WiFi settings: the region set there, and an
// error if Unraid needs the card for itself.
func (d *daemon) unraidWiFi() (region string, err error) {
	kv, err := readKV(d.wirelessCfg)
	if err != nil {
		return "", err
	}
	if kv["WIFI"] == "yes" {
		return "", errors.New("Unraid is using the WiFi card to join a network; turn that off in Network Settings first")
	}
	region = kv["REGION"]
	if region == "00" { // "Manual" on the settings page
		region = kv["REGION_XX"]
	}
	if region = strings.ToUpper(region); !countryRE.MatchString(region) {
		return "", nil // "Automatic"
	}
	return region, nil
}

// needsRegion reports whether setting a region might get us onto 5 GHz. Intel
// cards ignore it.
func needsRegion(c Config, air onAirState) bool {
	driver, _ := os.Readlink("/sys/class/net/" + wifiCard + "/device/driver")
	return c.Country == "" && c.Band != "2.4" && air.Band() == "2.4" && filepath.Base(driver) != "iwlwifi"
}

type onAirState struct {
	Plan
	Security string
}

// startRadio creates ap0 and returns once it is on air.
func (d *daemon) startRadio(c Config) (onAirState, *child, error) {
	if !exists("/sys/class/net/" + wifiCard) {
		return onAirState{}, nil, errors.New("no WiFi card found (wlan0 is missing)")
	}
	name, err := os.ReadFile("/sys/class/net/" + wifiCard + "/phy80211/name")
	if err != nil {
		return onAirState{}, nil, err
	}
	phy := strings.TrimSpace(string(name))
	unblockRadios()
	if c.Country != "" {
		if _, err := run("iw", "reg", "set", c.Country); err != nil {
			return onAirState{}, nil, err
		}
		time.Sleep(time.Second) // the kernel applies the region asynchronously
	}
	out, err := run("iw", "phy", phy, "info")
	if err != nil {
		return onAirState{}, nil, err
	}
	info := parsePhy(out)
	if !info.AP {
		return onAirState{}, nil, errors.New("this WiFi card or its driver doesn't support access point mode")
	}
	modes, err := securityModes(c.Security, info.PMF)
	if err != nil {
		return onAirState{}, nil, err
	}
	chans, learned := info.Chans, false
	if c.Band != "2.4" && (c.Channel == 0 || c.Channel > 14) && !has5GHz(chans) {
		if found := learnRegion(phy); has5GHz(found) {
			chans, learned = found, true
		}
	}
	list, err := plans(chans, c.Band, c.Channel)
	if err != nil {
		return onAirState{}, nil, err
	}
	if !learned { // taking the card down makes it forget the region again
		if _, err := run("ip", "link", "set", wifiCard, "down"); err != nil {
			return onAirState{}, nil, err
		}
	}
	supplicant, err := d.alias("wpa_supplicant", "wifi-ap-radio")
	if err != nil {
		return onAirState{}, nil, err
	}
	conf := filepath.Join(d.runDir, "radio.conf")
	var lastErr error
	for _, mode := range modes {
		for _, p := range list {
			d.stopRadio()
			if _, err = run("iw", "phy", phy, "interface", "add", apLink, "type", "__ap"); err != nil {
				return onAirState{}, nil, err
			}
			text, err := supplicantConf(c, p, mode, info.PMF, filepath.Join(d.runDir, "ctrl"))
			if err != nil {
				return onAirState{}, nil, err
			}
			if err := writeFile(conf, text); err != nil {
				return onAirState{}, nil, err
			}
			// -q: log errors only. Otherwise anyone in range could fill
			// Unraid's small log partition with failed attempts to join.
			radio, err := startChild(supplicant, "-q", "-i", apLink, "-D", "nl80211", "-c", conf)
			if err != nil {
				return onAirState{}, nil, err
			}
			if lastErr = radio.waitOnAir(15 * time.Second); lastErr == nil {
				return onAirState{p, mode}, radio, nil
			}
			radio.stop()
			logf("channel %d with %s security failed: %v", p.Number, mode, lastErr)
		}
	}
	return onAirState{}, nil, fmt.Errorf("the WiFi card would not start an access point: %w", lastErr)
}

func has5GHz(chans []Channel) bool {
	return slices.ContainsFunc(chans, func(c Channel) bool { return c.Freq > 5000 })
}

// learnRegion lets the card hear which country it is in, and returns the
// channels that opens up. Intel firmware ignores `iw reg set` and keeps 5 GHz
// closed until a nearby network has announced a country.
func learnRegion(phy string) (chans []Channel) {
	if _, err := run("ip", "link", "set", wifiCard, "up"); err != nil {
		logf("%v", err)
		return nil
	}
	for range 3 {
		if _, err := run("iw", "dev", wifiCard, "scan"); err != nil {
			logf("%v", err) // often just busy
		}
		time.Sleep(time.Second)
		info, err := run("iw", "phy", phy, "info")
		if err != nil {
			logf("%v", err)
			return nil
		}
		if chans = parsePhy(info).Chans; has5GHz(chans) {
			logf("5 GHz unlocked by scanning for nearby networks")
			return chans
		}
	}
	logf("5 GHz stays locked: no nearby network told the card its country")
	return chans
}

// onAir is false when the radio went quiet, even if its process still runs.
func onAir() bool {
	b, _ := os.ReadFile("/sys/class/net/" + apLink + "/carrier")
	return strings.TrimSpace(string(b)) == "1"
}

func (d *daemon) stopRadio() {
	if exists("/sys/class/net/" + apLink) {
		if _, err := run("iw", "dev", apLink, "del"); err != nil {
			logf("%v", err)
		}
	}
}

func unblockRadios() {
	types, _ := filepath.Glob("/sys/class/rfkill/*/type")
	for _, t := range types {
		if b, _ := os.ReadFile(t); strings.TrimSpace(string(b)) == "wlan" {
			if err := os.WriteFile(filepath.Join(filepath.Dir(t), "soft"), []byte("0"), 0); err != nil {
				logf("rfkill: %v", err)
			}
		}
	}
}
