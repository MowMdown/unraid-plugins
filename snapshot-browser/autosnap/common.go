package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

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

// What is on a pool: its subvolumes or datasets, with their snapshots.
// filesystems.go reads it; the schedules and the pages both go by it.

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
	// Created is when it was made here, or a received copy arrived. Taken is when the snapshot it
	// copies was, by its name if this plugin gave it. 0 when not known.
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

// leftOut says whether schedules and replications of all that is in another skip this one:
// received copies, what a rollback set aside, the snapshot store and exclusions.
func (it *Item) leftOut(set Settings) bool {
	return it.Recv || it.Prev != "" || it.Rel == store || set.hidden(it.Rel)
}

// ---- Copies on other pools ----

// Snapshots that several pools here have, by replication. Remote servers are
// asked by askCopies (remote.go).

// markShared marks the snapshots that other pools here have too, by zfs guid or btrfs uuid, and
// the newest of them: the next replication builds on it.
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

// findAway fills in Away, also with names this pool has, so a restore can read the other copy.
// One with neither snapshots nor a subvolume here is left out.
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

// nextTo is where "restore a copy next to it" puts one: <name>.restore, or .<name> for a folder
// at the top of the pool, so Unraid makes no share of it.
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

// parents makes the missing folders above rel on a pool, each like the matching one in from, or
// as a share's folder when from is "".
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

// ======== The pools ========

// The pools here. What is on one is above.

// Pool is a mounted btrfs or zfs filesystem: a pool, an array disk or an Unassigned Devices
// drive. ID is Unraid's name for it ("cache", "disk2", "disks/recon").
type Pool struct {
	ID   string
	FS   string // btrfs or zfs
	Root string // zfs: its root dataset
	src  string
}

func (p Pool) top() string               { return unraid.Mountpoint(p.ID) }
func (p Pool) dataset(rel string) string { return label(p.Root, rel) }

// kind is what this filesystem calls the things that have snapshots.
func (p Pool) kind() string {
	if p.FS == "zfs" {
		return "dataset"
	}
	return "subvolume"
}

var (
	octalRe = regexp.MustCompile(`\\[0-7]{3}`)
	topRe   = regexp.MustCompile(`(^|,)subvolid=5(,|$)`)
)

// parsePools finds the pools in /proc/mounts: btrfs where its top level is mounted, zfs
// by a pool's root dataset, both only where Unraid mounts pools.
func parsePools(mounts string) []Pool {
	list := []Pool{}
	for _, l := range lines(mounts) {
		f := strings.Split(l, " ")
		if len(f) < 4 {
			continue
		}
		id, ok := unraid.PoolID(unescape(f[1]))
		if !ok || slices.ContainsFunc(list, func(p Pool) bool { return p.ID == id }) {
			continue
		}
		switch {
		case f[2] == "zfs" && !strings.Contains(f[0], "/"):
			list = append(list, Pool{ID: id, FS: "zfs", Root: f[0], src: f[0]})
		case f[2] == "btrfs" && topRe.MatchString(f[3]):
			list = append(list, Pool{ID: id, FS: "btrfs", src: f[0]})
		}
	}
	// One filesystem mounted twice counts once, under its pool's own name
	// rather than a drive path.
	once := []Pool{}
	for _, p := range list {
		i := slices.IndexFunc(once, func(o Pool) bool { return o.FS == p.FS && o.src == p.src })
		if i >= 0 && strings.Contains(p.ID, "/") {
			continue
		}
		if i >= 0 {
			once = slices.Delete(once, i, i+1)
		}
		once = append(once, p)
	}
	return once
}

// unescape reads a path as /proc has it: \040 for a space.
func unescape(path string) string {
	return octalRe.ReplaceAllStringFunc(path, func(s string) string {
		n, _ := strconv.ParseUint(s[1:], 8, 8)
		return string([]byte{byte(n)})
	})
}

func mountedPools() []Pool {
	mounts, _ := os.ReadFile("/proc/mounts")
	return parsePools(string(mounts))
}

func findPool(pools []Pool, id string) (Pool, bool) {
	i := slices.IndexFunc(pools, func(p Pool) bool { return p.ID == id })
	if i < 0 {
		return Pool{}, false
	}
	return pools[i], true
}

// poolOf finds the pool a path is on.
func poolOf(pools []Pool, path string) (Pool, bool) {
	var on Pool
	for _, p := range pools {
		if (path == p.top() || strings.HasPrefix(path, p.top()+"/")) && len(p.ID) > len(on.ID) {
			on = p
		}
	}
	return on, on.ID != ""
}

// targets lists the pools here that this one can replicate to: those of its kind.
func (p Pool) targets(pools []Pool) []string {
	list := []string{}
	for _, peer := range pools {
		if peer.FS == p.FS && peer.ID != p.ID {
			list = append(list, peer.ID)
		}
	}
	return list
}

// ---- Sleeping disks ----

var (
	btrfsDeviceRe = regexp.MustCompile(`\spath (/dev/\S+)`)
	zfsDeviceRe   = regexp.MustCompile(`\s(/dev/\S+)`)
)

// sleeping lists the spun-down disks under a pool, read without waking them.
func (p Pool) sleeping() []string {
	argv, find := []string{"btrfs", "filesystem", "show", p.top()}, btrfsDeviceRe
	if p.FS == "zfs" {
		argv, find = []string{"zpool", "status", "-P", "-L", p.Root}, zfsDeviceRe
	}
	out, _ := run(argv...)
	disks, asleep := unraid.ReadDisks(), []string{}
	for _, m := range find.FindAllStringSubmatch(out, -1) {
		drive := disks.Drive(filepath.Base(m[1]))
		if drive != "" && !slices.Contains(asleep, drive) && disks.Sleeping(drive) {
			asleep = append(asleep, drive)
		}
	}
	return asleep
}

// ======== Commands ========

// Running commands, and being told to stop.

// told is done once this program gets a SIGTERM: the array is stopping, the plugin is removed or
// the user stopped the task. It cuts off only commands that can take hours (see long).
var told, tell = context.WithCancel(context.Background())

var errStopping = errors.New("stopping, not finished")

// heedSignals makes a signal stop this program between two steps, never in one.
func heedSignals() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	// A closed task window is no reason to stop half way.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	go func() {
		for range signals {
			tell()
		}
	}()
}

func stopping() bool { return told.Err() != nil || unraid.Stopping() }

// goOn is asked before each step.
func goOn() error {
	if stopping() {
		return errStopping
	}
	return nil
}

// ---- Commands ----

// run runs a command and returns its output, or what it said went wrong.
func run(argv ...string) (string, error) {
	return output(exec.Command(argv[0], argv[1:]...))
}

func output(cmd *exec.Cmd) (string, error) {
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	if err == nil || errors.Is(err, exec.ErrWaitDelay) { // that: something it left running has its output open
		return out.String(), nil
	}
	return out.String(), failure(cmd, err, stderr.String(), out.String())
}

// failure is the first of what a command said that isn't empty, or else its name
// and exit code.
func failure(cmd *exec.Cmd, err error, said ...string) error {
	for _, s := range said {
		if s = strings.TrimSpace(s); s != "" {
			return errors.New(s)
		}
	}
	return fmt.Errorf("%s: %w", strings.Join(cmd.Args, " "), err)
}

// long is a command that is ended when this program is told to stop. Its error is
// then like any other, so what was begun can be undone.
func long(argv ...string) *exec.Cmd {
	cmd := exec.CommandContext(told, argv[0], argv[1:]...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second // then it is killed
	return cmd
}

// begin starts a command and gives the function that waits for it and says what
// went wrong, by what it wrote to stderr.
func begin(cmd *exec.Cmd) (wait func() error, err error) {
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() error {
		if err := cmd.Wait(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
			return failure(cmd, err, quietly(stderr.String()))
		}
		return nil
	}, nil
}

var chatter = regexp.MustCompile(`(?m)^At (subvol|snapshot) .*\n?`)

// quietly leaves out what btrfs send and receive write to stderr when all is well.
func quietly(said string) string { return strings.TrimSpace(chatter.ReplaceAllString(said, "")) }

// pipe runs send | receive.
func pipe(send, receive *exec.Cmd) error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	send.Stdout, receive.Stdin = w, r
	received, err := begin(receive)
	_ = r.Close()
	if err != nil {
		_ = w.Close()
		return err
	}
	sent, err := begin(send)
	_ = w.Close()
	if err == nil {
		err = sent()
	}
	// A receive that fails breaks the send too: its reason comes first.
	if e := received(); e != nil {
		return e
	}
	return err
}

func lines(out string) []string {
	return strings.FieldsFunc(out, func(r rune) bool { return r == '\n' })
}

// syslog says something in the server's log.
func syslog(format string, args ...any) {
	_, _ = run("logger", "-t", "snapshot-browser", "--", fmt.Sprintf(format, args...))
}

// ---- Files ----

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func isDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// lockFile takes a lock, held until it is closed or this program ends. how:
// syscall.LOCK_EX or LOCK_SH, with LOCK_NB to fail rather than wait.
func lockFile(name string, how int) (*os.File, error) {
	f, err := os.OpenFile(unraid.Run(name+".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	for {
		if err = syscall.Flock(int(f.Fd()), how); !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// staging is a name nobody else has, in dir. Things are made under it and then renamed into
// place, so nothing half done is at the final name and nothing planted there can redirect it.
func staging(dir string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return dir + "/." + hex.EncodeToString(b)
}

// like gives a folder the owner and mode of another.
func like(dir, other string) error {
	var st syscall.Stat_t
	if err := syscall.Stat(other, &st); err != nil {
		return err
	}
	return errors.Join(os.Chown(dir, int(st.Uid), int(st.Gid)), syscall.Chmod(dir, st.Mode&0o7777))
}

// size writes a number of bytes as numfmt --to=iec does: 1.5G.
func size(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d", n)
	}
	f, unit := float64(n)/1024, 0
	for ; f >= 1024 && unit < 5; unit++ {
		f /= 1024
	}
	if f < 10 {
		return fmt.Sprintf("%.1f%c", math.Ceil(f*10)/10, "KMGTPE"[unit])
	}
	return fmt.Sprintf("%.0f%c", math.Ceil(f), "KMGTPE"[unit])
}

// counted(2, "snapshot") is "2 snapshots".
func counted(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// stamp is the time in the names given to what is made now.
func stamp() string { return time.Now().Format("20060102-150405") }

// ======== Array start and stop ========

// arrayStarted lets the scheduled runs go again, after taking away the copies left
// unfinished by a crash or power loss.
func arrayStarted() {
	_ = unraid.SetStopping(false)
	unraid.RestoreCron()
	tops := []string{}
	for _, p := range mountedPools() {
		if p.FS == "btrfs" {
			tops = append(tops, p.top())
		}
	}
	cleanIncomplete(tops...)
}

// stopRuns stops all that this program has going, so the pools can unmount. Each gets a SIGTERM
// to stop cleanly; what is still going after wait is killed.
func stopRuns(wait time.Duration) {
	// The logins kept open to remote servers close last, once nothing uses them.
	defer closeLogins()
	ours := []int{}
	for _, p := range processes() {
		if p.ours {
			ours = append(ours, p.pid)
			_ = syscall.Kill(p.pid, syscall.SIGTERM)
		}
	}
	for end := time.Now().Add(wait); ; time.Sleep(200 * time.Millisecond) {
		now := processes()
		left := slices.DeleteFunc(slices.Clone(now), func(p process) bool {
			// One a page asks for now ends by itself: it finds the array stopping.
			return !p.ours || p.request && !slices.Contains(ours, p.pid)
		})
		if len(left) == 0 {
			return
		}
		if time.Now().Before(end) {
			continue
		}
		syslog("something still going after %s; killing it", wait)
		kill := []int{}
		for _, p := range left {
			kill = append(kill, p.pid)
		}
		// Listed before anything ends: what loses its parent isn't found under it.
		for i := 0; i < len(kill); i++ {
			for _, p := range now {
				if p.parent == kill[i] && !slices.Contains(kill, p.pid) {
					kill = append(kill, p.pid)
				}
			}
		}
		for _, pid := range kill {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		return
	}
}

type process struct {
	pid, parent int
	ours        bool // it runs this program, and isn't this one
	request     bool // for a page
}

func processes() []process {
	list := []process{}
	me, _ := os.Stat("/proc/self/exe")
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range dirs {
		stat, err := os.ReadFile(dir + "/stat")
		// <pid> (<name>) <state> <parent>, and a name can have spaces and brackets.
		after := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
		if err != nil || len(after) < 2 || after[0] == "Z" {
			continue
		}
		p := process{}
		p.pid, _ = strconv.Atoi(filepath.Base(dir))
		p.parent, _ = strconv.Atoi(after[1])
		if exe, err := os.Stat(dir + "/exe"); err == nil && me != nil && p.pid != os.Getpid() {
			args, _ := os.ReadFile(dir + "/cmdline")
			words := strings.Split(string(args), "\x00")
			p.ours, p.request = os.SameFile(exe, me), len(words) > 1 && words[1] == "request"
		}
		list = append(list, p)
	}
	return list
}
