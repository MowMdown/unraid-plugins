package main

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// Settings is settings.json: what the lists and the schedules leave out, the pools
// left to sanoid (sanoid.go), and what the pages show.
type Settings struct {
	HideDocker  bool     `json:"hide_docker"`
	Hide        []string `json:"hide"`        // patterns of names
	Destructive bool     `json:"destructive"` // the pages offer to roll back and delete
	Main        bool     `json:"main"`        // show the pools on Unraid's Main page
	Sanoid      []string `json:"sanoid"`      // pools whose snapshots sanoid takes and prunes
	SanoidConf  string   `json:"sanoid_conf"`
	SanoidCron  string   `json:"sanoid_cron"` // when sanoid runs, "" for not from here

	hide []*regexp.Regexp
}

var settingsFile = unraid.Config("settings.json")

func loadSettings() Settings {
	raw, _ := os.ReadFile(settingsFile)
	return parseSettings(raw)
}

func (s Settings) save() error {
	if err := writeJSON(settingsFile, s); err != nil {
		return fmt.Errorf("Cannot save settings: %w", err)
	}
	return nil
}

func parseSettings(raw []byte) Settings {
	o, _ := decode(raw).(object)
	set := Settings{HideDocker: true, Main: true, Destructive: truthy(o["destructive"]), Hide: textsOf(o["hide"]),
		Sanoid: []string{}, SanoidConf: text(o["sanoid_conf"], ""), SanoidCron: text(o["sanoid_cron"], sanoidCron)}
	if v := o["hide_docker"]; v != nil {
		set.HideDocker = truthy(v)
	}
	if v := o["main"]; v != nil {
		set.Main = truthy(v)
	}
	for _, id := range textsOf(o["sanoid"]) {
		if poolRe.MatchString(id) {
			set.Sanoid = append(set.Sanoid, id)
		}
	}
	if !sanoidConfOK(set.SanoidConf) {
		set.SanoidConf = sanoidConfFile
	}
	if set.SanoidCron != "" && !cronOK(set.SanoidCron) {
		set.SanoidCron = sanoidCron
	}
	for _, pattern := range set.Hide {
		if re := globRe(pattern); re != nil {
			set.hide = append(set.hide, re)
		}
	}
	return set
}

var setQuote = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, `^`, `\^`)

// globRe turns a pattern into a regexp that matches a whole name: * is
// anything, / included. nil for one that can't match anything.
func globRe(pattern string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString(`(?s)^`)
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*':
			b.WriteString(`.*`)
		case '?':
			b.WriteString(`.`)
		case '[':
			// [abc], [a-z], and [!abc] for any but those. A ] right at the start
			// is one of them.
			set, not := pattern[i+1:], ""
			if strings.HasPrefix(set, "!") || strings.HasPrefix(set, "^") {
				set, not = set[1:], "^"
			}
			end := -1
			if len(set) > 1 {
				end = 1 + strings.IndexByte(set[1:], ']')
			}
			if end < 1 {
				b.WriteString(`\[`)
				continue
			}
			b.WriteString("[" + not + setQuote.Replace(set[:end]) + "]")
			i = len(pattern) - len(set) + end
		case '\\':
			if i+1 < len(pattern) {
				i++
			}
			b.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
		default:
			b.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
		}
	}
	re, err := regexp.Compile(b.String() + `$`)
	if err != nil {
		return nil
	}
	return re
}

var layerRe = regexp.MustCompile(`(^|/)[0-9a-f]{64}(-init)?$`) // a Docker image layer

func (s Settings) hidden(rel string) bool {
	if rel == "" || rel == store {
		return false
	}
	return s.HideDocker && layerRe.MatchString(rel) ||
		slices.ContainsFunc(s.hide, func(re *regexp.Regexp) bool { return re.MatchString(rel) })
}

// bySanoid says whether sanoid takes and prunes the snapshots of a pool.
func (s Settings) bySanoid(p Pool) bool { return p.FS == "zfs" && slices.Contains(s.Sanoid, p.ID) }
