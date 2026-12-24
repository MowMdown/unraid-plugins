package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// What the rest of the engine builds on: the settings, what is on a pool and which of it
// other pools have, putting things in place, and JSON.

// ---- Settings ----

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
	set := Settings{HideDocker: true, Hide: []string{}, Main: true, Sanoid: []string{}, SanoidConf: sanoidConfFile, SanoidCron: sanoidCron}
	_ = json.Unmarshal(raw, &set)
	set.Sanoid = slices.DeleteFunc(set.Sanoid, func(id string) bool { return !poolRe.MatchString(id) })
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

// ---- What is on a pool ----

// What is on a pool: its subvolumes or datasets, with their snapshots. zfs.go
// and btrfs.go read it; the schedules and the pages both go by it.

// Item is a subvolume or dataset, or on btrfs only the snapshots of one that
// isn't here (received, or it was deleted). The JSON is what the pages get.
type Item struct {
	Rel    string   `json:"-"` // its name on the pool, "" for the pool itself
	Mnt    nullable `json:"mnt"`
	RO     bool     `json:"ro"`
	Snaps  Snaps    `json:"snaps"`            // oldest first
	Recv   bool     `json:"recv,omitempty"`   // received by a replication, not the pool's own
	Orphan bool     `json:"orphan,omitempty"` // btrfs: only a .snapshots/<rel> folder, no subvolume
	// From is where a received one came from: <pool>/<rel>, or
	// <server>:<pool>/<rel> from a remote server.
	From    string `json:"from,omitempty"`
	Prev    string `json:"prev,omitempty"`    // zfs: the dataset a rollback swapped it out for
	Fetched string `json:"fetched,omitempty"` // zfs: the dataset whose snapshot it is, fetched from a remote server

	// Bytes, nil when not known. Free is what it can still grow by, within its
	// quota if it has one.
	Used      *int64  `json:"used"`
	Free      *int64  `json:"free"`
	Receiving int     `json:"receiving,omitempty"` // on the pool itself: copies not finished yet
	Away      Copies  `json:"away,omitempty"`
	Policy    *policy `json:"policy,omitempty"` // of the schedule that covers it
	LeftOut   bool    `json:"leftout,omitempty"`

	place nullable // zfs: its mountpoint, mounted or not
	id    string   // btrfs: the subvolume's
}

// Items are in the order the filesystem lists them. In JSON: rel => item.
type Items []*Item

// Snap is a snapshot of one.
type Snap struct {
	Name string   `json:"-"`
	Path nullable `json:"path"`
	RO   bool     `json:"ro"`
	Used *int64   `json:"used"` // what deleting it would free, nil when not known
	// Created is when it was made here, for a received copy when it arrived.
	// Taken is when the snapshot was that it copies: by its name, if this plugin
	// gave it. Both as the filesystem recorded them otherwise, 0 when not known.
	Created int64    `json:"created"`
	Taken   int64    `json:"taken"`
	Holds   []string `json:"holds,omitempty"` // the tags of a held one
	Ahead   bool     `json:"ahead,omitempty"` // btrfs: going to it is a fast forward
	Recv    bool     `json:"recv"`            // received by a replication
	// IDs are what a copy elsewhere is known by: the zfs guid, or the btrfs uuid
	// and the received_uuid of one received here.
	IDs []string `json:"ids,omitempty"`

	// Set by markShared: the other pools that have it too, its name there (a held
	// one has another), and those whose next replication builds on it.
	Peers []string          `json:"peers,omitempty"`
	As    map[string]string `json:"as,omitempty"`
	Base  []string          `json:"base,omitempty"`

	remote []string // set by markBases: those of Base that are on remote servers

	held bool   // not to be deleted
	id   string // btrfs: the subvolume's
}

// Snaps, in JSON: name => snapshot.
type Snaps []Snap

func (items Items) MarshalJSON() ([]byte, error) {
	return inOrder(items, func(it *Item) (string, any) { return it.Rel, it })
}

func (snaps Snaps) MarshalJSON() ([]byte, error) {
	return inOrder(snaps, func(s Snap) (string, any) { return s.Name, s })
}

func (items Items) get(rel string) *Item {
	for _, it := range items {
		if it.Rel == rel {
			return it
		}
	}
	return nil
}

func (p Pool) list() (Items, error) {
	if p.FS == "zfs" {
		return p.listZFS()
	}
	return p.listBtrfs()
}

// leftOut says whether schedules and replications pass one by when they do all
// that is in another: received copies (a snapshot would stop replication into
// them), what a rollback set aside, the snapshot store and exclusions.
func (it *Item) leftOut(set Settings) bool {
	return it.Recv || it.Prev != "" || it.Rel == store || set.hidden(it.Rel)
}

// ---- Copies on other pools ----

// Snapshots that several pools here have, by replication. Remote servers are
// asked by askCopies (remote.go).

// markShared marks, for every other pool of the same kind here, the snapshots
// that pool has too, and the newest of them: the next replication builds on it
// (replicate.go). It is the same one by zfs guid or btrfs uuid, whatever
// its name.
func markShared(items Items, p Pool, pools []Pool) error {
	for _, peer := range pools {
		if peer.ID == p.ID || peer.FS != p.FS {
			continue
		}
		there, err := peer.finder()
		if err != nil {
			return fmt.Errorf("cannot list the snapshots on %s: %w", peer.ID, err)
		}
		markOn(items, peer.ID, there)
	}
	// The newest copy from a remote server is what its next send builds on, and
	// serve never deletes it: a base too.
	for _, it := range items {
		if server := serverOf(it.From); it.Recv && server != "" && len(it.Snaps) > 0 {
			last := &it.Snaps[len(it.Snaps)-1]
			last.Base = append(last.Base, server)
		}
	}
	return nil
}

func markOn(items Items, peer string, there func(rel string, s Snap) (string, bool)) {
	for _, it := range items {
		if it.Rel == "" || it.Fetched != "" {
			continue
		}
		var base *Snap
		for i := range it.Snaps {
			s := &it.Snaps[i]
			if len(s.IDs) == 0 { // one a dry run would have taken
				continue
			}
			name, ok := there(it.Rel, *s)
			if !ok {
				continue
			}
			if s.As == nil {
				s.As = map[string]string{}
			}
			s.Peers, s.As[peer] = append(s.Peers, peer), name
			base = s
		}
		if base != nil {
			base.Base = append(base.Base, peer)
		}
	}
}

// finder gives a function that finds a snapshot of another pool on this one:
// its name here.
func (p Pool) finder() (func(rel string, s Snap) (string, bool), error) {
	if p.FS == "zfs" {
		guids, err := p.guids()
		return func(rel string, s Snap) (string, bool) {
			name, ok := guids[rel][s.IDs[0]]
			return name, ok
		}, err
	}
	all, err := p.subvols("-u", "-R")
	return btrfsFinder(all), err
}

var serverRe = regexp.MustCompile(`^([^/:]+):`)

// serverOf: the remote server in an Item's From, "" when it is a pool here.
func serverOf(from string) string {
	if m := serverRe.FindStringSubmatch(from); m != nil {
		return m[1]
	}
	return ""
}

// Copy is a snapshot on another btrfs pool of what this one has. Restore,
// History and Roll back can use it too. Its key is <name>@<pool>.
type Copy struct {
	Name    string   `json:"name"`
	Pool    string   `json:"pool"`
	Path    nullable `json:"path"`
	Created int64    `json:"created"`
}

func (c Copy) key() string { return c.Name + "@" + c.Pool }

// Copies are oldest first. In JSON: key => copy.
type Copies []Copy

func (copies Copies) MarshalJSON() ([]byte, error) {
	return inOrder(copies, func(c Copy) (string, any) { return c.key(), c })
}

// findAway fills in Away. Names this pool also has are listed too, so a restore
// can still read the other pool's copy. One with neither snapshots nor a
// subvolume here is left out: it is restored on the pool that has them.
func (p Pool) findAway(items Items, pools []Pool) {
	by := map[string]*Item{}
	for _, it := range items {
		by[it.Rel] = it
	}
	for _, peer := range pools {
		if p.FS != "btrfs" || peer.FS != p.FS || peer.ID == p.ID {
			continue
		}
		all, _ := peer.subvols("-r", "-R")
		theirs := map[string]bool{} // rel => came there from elsewhere than here
		for _, sv := range all {
			rel, name, ok := sv.split()
			it := by[rel]
			// Ones taken there are of a subvolume there: used only when it is here too.
			if !ok || it == nil || sv.received == "" && (rel == "" || it.Mnt == "") {
				continue
			}
			// Two pools can hold the same name from different pools of a remote server.
			other, known := theirs[rel]
			if !known {
				from := peer.from(rel)
				other = serverOf(from) != "" && from != p.from(rel)
				theirs[rel] = other
			}
			if other {
				continue
			}
			c := Copy{Name: name, Pool: peer.ID, Path: nullable(peer.top() + "/" + sv.path)}
			if c.Created, ok = namedTime(name); !ok {
				c.Created = changed(string(c.Path))
			}
			it.Away = append(it.Away, c)
		}
	}
	for _, it := range items {
		sort.SliceStable(it.Away, func(i, j int) bool { return it.Away[i].Created < it.Away[j].Created })
	}
}

// ---- Putting things in place ----

// Putting subvolumes, datasets and folders in place: where restored and swapped-out
// ones go, and the steps that get them there.

// nextTo is where "restore a copy next to it" puts one. A folder at the top of the
// pool becomes .<name>, so Unraid makes no share of it (rename it to share it);
// another folder <name>.restore; a file <name>.restore.<ext>.
func nextTo(path, top string, folder bool) string {
	dir, name := filepath.Split(path)
	if folder {
		if dir == top+"/" {
			return dir + "." + name
		}
		return path + ".restore"
	}
	if i := strings.LastIndex(name, "."); i > 0 {
		return dir + name[:i] + ".restore" + name[i:]
	}
	return path + ".restore"
}

// parents makes the missing folders above rel on a pool, each like the matching one
// in from (the pool's .snapshots). A remote server's copies don't carry that: with ""
// they are made as a share's folder.
func parents(top, rel, from string) error {
	parts := strings.Split(rel, "/")
	for i := range parts[:len(parts)-1] {
		sub := "/" + strings.Join(parts[:i+1], "/")
		other := ""
		if from != "" {
			other = from + sub
		}
		if err := makeFolder(top+sub, other); err != nil {
			return err
		}
	}
	return nil
}

// snapInto makes a writable btrfs snapshot of from, by way of a staging name.
func snapInto(from, to string) error {
	if exists(to) {
		return fmt.Errorf("%s already exists", filepath.Base(to))
	}
	tmp := staging(filepath.Dir(to))
	if _, err := run("btrfs", "subvolume", "snapshot", from, tmp); err != nil {
		return err
	}
	if os.Rename(tmp, to) == nil {
		return nil
	}
	_, _ = run("btrfs", "subvolume", "delete", tmp)
	return fmt.Errorf("Cannot move it into place at %s", to)
}

// tidy drops the empty folder .snapshots/<rel>, and empty ones above it.
func tidy(top, rel string) {
	for dir := top + "/" + store + "/" + rel; dir != top+"/"+store; dir = filepath.Dir(dir) {
		if syscall.Rmdir(dir) != nil {
			return
		}
	}
}

// ---- JSON ----

// Reading and writing JSON.

type object = map[string]any

// inOrder writes a list as a JSON object, in its order (a map would lose it).
func inOrder[T any](list []T, entry func(T) (key string, value any)) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	b.WriteByte('{')
	for i, one := range list {
		if i > 0 {
			b.WriteByte(',')
		}
		key, value := entry(one)
		if err := e.Encode(key); err != nil {
			return nil, err
		}
		b.WriteByte(':')
		if err := e.Encode(value); err != nil {
			return nil, err
		}
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// readInOrder reads one back, giving each entry to add. PHP, as older versions were
// written in, has [] for an empty one.
func readInOrder[T any](raw []byte, add func(key string, value T)) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	if open, err := d.Token(); err != nil || open != json.Delim('{') {
		return err
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return err
		}
		var value T
		if err := d.Decode(&value); err != nil {
			return err
		}
		add(key.(string), value)
	}
	return nil
}

// byName is a JSON object the pages show in the order people sort names.
type byName[T any] map[string]T

func (m byName[T]) sorted() []string { return slices.SortedFunc(maps.Keys(m), natural) }

func (m byName[T]) MarshalJSON() ([]byte, error) {
	return inOrder(m.sorted(), func(name string) (string, any) { return name, m[name] })
}

func (m *byName[T]) UnmarshalJSON(raw []byte) error {
	*m = byName[T]{}
	return readInOrder(raw, func(name string, value T) { (*m)[name] = value })
}

// nullable is a text that is null in JSON when it is empty: where something is
// that isn't mounted.
type nullable string

func (p nullable) MarshalJSON() ([]byte, error) {
	if p == "" {
		return []byte("null"), nil
	}
	return json.Marshal(string(p))
}

// checkSaved is asked before anything goes by the saved settings: one that is damaged
// must not count as empty, or the next save would wipe what was in it.
func checkSaved() error {
	for file, into := range map[string]any{settingsFile: &Settings{}, schedulesFile: &Schedules{}, remotesFile: &Remotes{}} {
		raw, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = json.Unmarshal(raw, into)
		}
		if err != nil {
			return fmt.Errorf("%s is damaged: put back a copy of it, or delete it to start over (%w)", file, err)
		}
	}
	return nil
}

// writeJSON replaces a file in one step.
func writeJSON(file string, v any) error {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "    ")
	err := e.Encode(v)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(file), 0o755)
	}
	if err == nil {
		err = os.WriteFile(file+".tmp", b.Bytes(), 0o644)
	}
	if err == nil {
		err = os.Rename(file+".tmp", file)
	}
	return err
}
