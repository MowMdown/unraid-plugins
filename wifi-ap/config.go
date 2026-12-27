package main

import (
	"bufio"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Config mirrors wifi-ap.cfg, which the settings page writes as KEY="value".
type Config struct {
	Enabled    bool
	SSID       string
	Passphrase string
	Country    string       // from Unraid's own WiFi settings, may be empty
	Security   string       // mixed (WPA2 and WPA3), wpa2 or wpa3
	Band       string       // auto, 5 or 2.4
	Channel    int          // 0 = pick one
	Address    netip.Prefix // zero = pick a free one
	Internet   bool         // share the server's internet connection
	LAN        bool         // let clients reach other devices on the LAN
	Management bool         // let clients reach the webGUI, SSH and VM consoles
	Isolate    bool         // keep clients from reaching each other
}

var (
	countryRE    = regexp.MustCompile(`^[A-Z]{2}$`)
	passphraseRE = regexp.MustCompile("^[ !#%-\\[\\]-~]{8,63}$") // printable ASCII except " $ and \
)

// readKV reads a flat KEY="value" file. A missing file is an empty map.
func readKV(path string) (map[string]string, error) {
	kv := map[string]string{}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return kv, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if !ok || strings.HasPrefix(k, "#") || strings.HasPrefix(k, ";") {
			continue
		}
		if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
			v = v[1 : len(v)-1]
		}
		// First one wins, as in Unraid's own scripts: wireless.cfg keeps its
		// global settings ahead of the per-network sections.
		if _, dup := kv[k]; !dup {
			kv[k] = v
		}
	}
	return kv, sc.Err()
}

func parseConfig(kv map[string]string) (Config, error) {
	get := func(k, def string) string {
		if v := kv[k]; v != "" {
			return v
		}
		return def
	}
	c := Config{
		Enabled:    get("ENABLED", "yes") == "yes",
		SSID:       kv["SSID"],
		Passphrase: kv["PASSPHRASE"],
		Security:   get("SECURITY", "mixed"),
		Band:       get("BAND", "auto"),
		Internet:   get("INTERNET", "yes") == "yes",
		LAN:        get("LAN", "no") == "yes",
		Management: get("MANAGEMENT", "yes") == "yes",
		Isolate:    get("ISOLATE", "no") == "yes",
	}
	if len(c.SSID) < 1 || len(c.SSID) > 32 {
		return c, errors.New("network name must be 1 to 32 bytes long")
	}
	if strings.ContainsAny(c.SSID, "\"$\\`") || strings.ContainsFunc(c.SSID, unicode.IsControl) {
		return c, errors.New("network name can't contain \", $, \\ or `")
	}
	if !passphraseRE.MatchString(c.Passphrase) {
		return c, errors.New(`password must be 8 to 63 printable characters, without ", $ or \`)
	}
	if c.Security != "mixed" && c.Security != "wpa2" && c.Security != "wpa3" {
		return c, fmt.Errorf("unknown security mode %q", c.Security)
	}
	if c.Band != "auto" && c.Band != "5" && c.Band != "2.4" {
		return c, fmt.Errorf("unknown band %q", c.Band)
	}
	if ch := get("CHANNEL", "auto"); ch != "auto" {
		n, err := strconv.Atoi(ch)
		if err != nil || n < 1 {
			return c, fmt.Errorf("channel %q is not a number", ch)
		}
		c.Channel = n
	}
	if kv["ADDRESS"] == "" {
		return c, nil
	}
	p, err := netip.ParsePrefix(kv["ADDRESS"])
	if err != nil || !p.Addr().Is4() || !p.Addr().IsPrivate() || p.Bits() < 16 || p.Bits() > 28 {
		return c, errors.New("address must be a private IPv4 address with a /16 to /28 prefix, like 10.77.0.1/24")
	}
	if p.Addr() == p.Masked().Addr() || p.Addr() == lastAddr(p) {
		return c, errors.New("address must be a host address, not the first or last of its subnet")
	}
	c.Address = p
	return c, nil
}

// ensureConfig fills in the network name and password on first run.
func ensureConfig(path, hostname string) error {
	kv, err := readKV(path)
	if err != nil {
		return err
	}
	if kv["SSID"] != "" && kv["PASSPHRASE"] != "" {
		return nil
	}
	if kv["SSID"] == "" {
		kv["SSID"] = hostname
	}
	if kv["PASSPHRASE"] == "" {
		kv["PASSPHRASE"] = newPassphrase()
	}
	var b strings.Builder
	for _, k := range []string{"ENABLED", "SSID", "PASSPHRASE", "SECURITY", "BAND", "CHANNEL", "ADDRESS", "INTERNET", "LAN", "MANAGEMENT", "ISOLATE"} {
		if v, ok := kv[k]; ok {
			fmt.Fprintf(&b, "%s=\"%s\"\n", k, v)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeFile(path, b.String())
}

// newPassphrase is 12 characters (about 59 bits) with no look-alikes, because
// somebody has to enter it with a TV remote.
func newPassphrase() string {
	const alphabet = "abcdefghjkmnpqrstuvwxyz23456789"
	out := make([]byte, 0, 12)
	buf := make([]byte, 1)
	for len(out) < cap(out) {
		rand.Read(buf)
		if int(buf[0]) < 256-256%len(alphabet) {
			out = append(out, alphabet[int(buf[0])%len(alphabet)])
		}
	}
	return string(out)
}

func writeFile(path, content string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
