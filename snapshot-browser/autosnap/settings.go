package main

import (
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// settings.json: what the lists and the schedules leave out, and the pools left
// to sanoid.

// Settings is the part of settings.json that is used here.
type Settings struct {
	hideDocker  bool
	hide        []*regexp.Regexp
	sanoid      []string // pools whose snapshots sanoid takes and prunes
	destructive bool     // the pages offer to roll back and delete
}

func loadSettings() Settings {
	raw, _ := os.ReadFile(unraid.Config("settings.json"))
	return parseSettings(raw)
}

func parseSettings(raw []byte) Settings {
	o, _ := decode(raw).(object)
	set := Settings{hideDocker: true}
	if v, ok := o["hide_docker"]; ok && v != nil {
		set.hideDocker = truthy(v)
	}
	texts := func(key string) (list []string) {
		values, _ := o[key].([]any)
		if keyed, ok := o[key].(object); ok { // a PHP list with gaps
			for _, v := range keyed {
				values = append(values, v)
			}
		}
		for _, v := range values {
			if s := text(v, ""); s != "" {
				list = append(list, s)
			}
		}
		return list
	}
	for _, pattern := range texts("hide") {
		if re := globRe(pattern); re != nil {
			set.hide = append(set.hide, re)
		}
	}
	set.sanoid = texts("sanoid")
	set.destructive = truthy(o["destructive"])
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
	return s.hideDocker && layerRe.MatchString(rel) ||
		slices.ContainsFunc(s.hide, func(re *regexp.Regexp) bool { return re.MatchString(rel) })
}

// bySanoid says whether sanoid takes and prunes the snapshots of a pool.
func (s Settings) bySanoid(p Pool) bool { return p.FS == "zfs" && slices.Contains(s.sanoid, p.ID) }
