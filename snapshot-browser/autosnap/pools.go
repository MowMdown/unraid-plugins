package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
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

// The pools, and what is on them: subvolumes or datasets with their
// snapshots, only as much as schedules need. include/listing.php has the full
// listing the pages show; the two must agree on what is received and what is
// held.

// run runs a command and returns its output, or what it said went wrong.
func run(argv ...string) (string, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	if err == nil {
		return out.String(), nil
	}
	for _, said := range []string{stderr.String(), out.String()} {
		if said = strings.TrimSpace(said); said != "" {
			return out.String(), errors.New(said)
		}
	}
	return out.String(), fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
}

func lines(out string) []string {
	return strings.FieldsFunc(out, func(r rune) bool { return r == '\n' })
}

// ---- Pools ----

// Pool is a mounted btrfs or zfs filesystem. ID is Unraid's name for it
// ("cache", "disk2", "disks/recon").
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

// parsePools finds the pools in /proc/mounts, as pools() in include/lib.php
// does: btrfs where its top level is mounted, zfs by a pool's root dataset, both
// only where Unraid mounts pools.
func parsePools(mounts string) []Pool {
	list := []Pool{}
	for _, l := range lines(mounts) {
		f := strings.Split(l, " ")
		if len(f) < 4 {
			continue
		}
		mnt := octalRe.ReplaceAllStringFunc(f[1], func(s string) string {
			n, _ := strconv.ParseUint(s[1:], 8, 8)
			return string([]byte{byte(n)})
		})
		id, ok := unraid.PoolID(mnt)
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

// ---- What is on one ----

// Item is a subvolume or dataset, or on btrfs only the snapshots of one
// (received, or it was deleted). Snaps are oldest first.
type Item struct {
	Rel   string
	Recv  bool // a received copy: its replication schedule prunes it
	Prev  bool // zfs: what a rollback set aside
	Snaps []Snap
}

// Items are in the order the filesystem lists them.
type Items []*Item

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

const zfsProps = "name,readonly,mounted,snapshot-browser:from,snapshot-browser:prev,snapshot-browser:fetched"

func (p Pool) listZFS() (Items, error) {
	datasets, err := run("zfs", "list", "-H", "-p", "-o", zfsProps, "-t", "filesystem", "-r", p.Root)
	if err != nil {
		return nil, err
	}
	snaps, err := run("zfs", "list", "-H", "-p", "-o", "name,creation,guid,userrefs", "-s", "createtxg", "-t", "snapshot", "-r", p.Root)
	if err != nil {
		return nil, err
	}
	return parseZFS(p.Root, datasets, snaps), nil
}

// relOf is the other way round of Pool.dataset.
func relOf(root, ds string) string {
	return strings.TrimPrefix(strings.TrimPrefix(ds, root), "/")
}

func parseZFS(root, datasets, snaps string) Items {
	items := Items{}
	by := map[string]*Item{}
	for _, l := range lines(datasets) {
		f := append(strings.Split(l, "\t"), "", "", "-", "-", "-")
		it := &Item{Rel: relOf(root, f[0]), Prev: f[4] != "-"}
		// Tagged with its source, or (older copies) read-only and not mounted.
		copied := it.Rel != "" && (f[3] != "-" || f[1] == "on" && f[2] != "yes")
		it.Recv = f[5] != "-" || !it.Prev && copied
		items = append(items, it)
		by[it.Rel] = it
	}
	for _, l := range lines(snaps) {
		f := append(strings.Split(l, "\t"), "", "", "")
		ds, name, _ := strings.Cut(f[0], "@")
		it := by[relOf(root, ds)]
		if it == nil {
			continue
		}
		taken, _ := strconv.ParseInt(f[1], 10, 64)
		it.Snaps = append(it.Snaps, Snap{Name: name, Taken: taken, guid: f[2], recv: it.Recv, held: f[3] != "0"})
	}
	return items
}

// subvol is a line of btrfs subvolume list.
type subvol struct {
	path, uuid, received, otime string
}

var (
	subvolRe = regexp.MustCompile(`^ID \d+(.*?) path (?:<FS_TREE>/)?(.+)$`)
	fieldRe  = regexp.MustCompile(` (uuid|received_uuid|otime) +(\S+(?: \d\d:\d\d:\d\d)?)`)
)

func parseSubvols(out string) []subvol {
	list := []subvol{}
	for _, l := range lines(out) {
		m := subvolRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		sv := subvol{path: m[2], received: "-"}
		for _, f := range fieldRe.FindAllStringSubmatch(m[1], -1) {
			switch f[1] {
			case "uuid":
				sv.uuid = f[2]
			case "received_uuid":
				sv.received = f[2]
			case "otime":
				sv.otime = f[2]
			}
		}
		list = append(list, sv)
	}
	return list
}

func (p Pool) subvols(options ...string) ([]subvol, error) {
	out, err := run(append(append([]string{"btrfs", "subvolume", "list"}, options...), p.top())...)
	return parseSubvols(out), err
}

func (p Pool) listBtrfs() (Items, error) {
	all, err := p.subvols("-u", "-R")
	if err != nil {
		return nil, err
	}
	dated, err := p.subvols("-s")
	if err != nil {
		return nil, err
	}
	made := map[string]string{}
	for _, sv := range dated {
		made[sv.path] = sv.otime
	}
	// When one was taken: by its name if this plugin gave it, else when it
	// was made here.
	taken := func(path string) int64 {
		if t, ok := namedTime(filepath.Base(path)); ok {
			return t
		}
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", made[path], time.Local); err == nil {
			return t.Unix()
		}
		var st syscall.Stat_t
		if syscall.Stat(p.top()+"/"+path, &st) == nil {
			return st.Ctim.Sec
		}
		return 0
	}
	receiving := func(dir, name string) bool {
		_, err := os.Lstat(p.top() + "/" + dir + "/." + name + ".receiving")
		return err == nil
	}
	return arrangeBtrfs(all, taken, receiving), nil
}

const store = ".snapshots" // where a btrfs pool keeps its snapshots

// arrangeBtrfs sorts subvolumes into live ones and their snapshots:
// .snapshots/<rel>/<name> is one of <rel>, .snapshots/.root/<name> of the top
// level. One marked as still being received is left out.
func arrangeBtrfs(all []subvol, taken func(path string) int64, receiving func(dir, name string) bool) Items {
	items := Items{{}}
	by := map[string]*Item{"": items[0]}
	add := func(it *Item) *Item {
		items = append(items, it)
		by[it.Rel] = it
		return it
	}
	for _, sv := range all {
		if sv.path != store && !strings.HasPrefix(sv.path, store+"/") {
			add(&Item{Rel: sv.path})
		}
	}
	for _, sv := range all {
		dir, name := filepath.Split(sv.path)
		dir = strings.TrimSuffix(dir, "/")
		rel, inside := strings.CutPrefix(dir, store+"/")
		if !inside || receiving(dir, name) {
			continue
		}
		if rel == ".root" {
			rel = ""
		}
		it := by[rel]
		if it == nil {
			it = add(&Item{Rel: rel, Recv: true})
		}
		it.Snaps = append(it.Snaps, Snap{Name: name, Taken: taken(sv.path),
			recv: rel != "" && sv.received != "-", held: heldRe.MatchString(name)})
	}
	for _, it := range items {
		sort.SliceStable(it.Snaps, func(i, j int) bool { return it.Snaps[i].Taken < it.Snaps[j].Taken })
	}
	return items
}

// ---- Replication bases ----

// markBases marks, for every other pool of the same kind here, the newest
// snapshot of each item that pool has too: the next replication builds on it.
// It is the same one by zfs guid or btrfs uuid, whatever its name.
func markBases(items Items, p Pool, pools []Pool) {
	for _, peer := range pools {
		if peer.ID == p.ID || peer.FS != p.FS {
			continue
		}
		shared := p.sharedWith(peer)
		for _, it := range items {
			if it.Rel == "" {
				continue
			}
			for i := len(it.Snaps) - 1; i >= 0; i-- {
				if shared(it.Rel, it.Snaps[i]) {
					it.Snaps[i].base = true
					break
				}
			}
		}
	}
}

func (p Pool) sharedWith(peer Pool) func(rel string, s Snap) bool {
	if p.FS == "zfs" {
		there := map[string]bool{} // by "<rel>\t<guid>"
		out, _ := run("zfs", "list", "-H", "-p", "-o", "name,guid", "-t", "snapshot", "-r", peer.Root)
		for _, l := range lines(out) {
			name, guid, _ := strings.Cut(l, "\t")
			ds, _, _ := strings.Cut(name, "@")
			there[relOf(peer.Root, ds)+"\t"+guid] = true
		}
		return func(rel string, s Snap) bool { return s.guid != "" && there[rel+"\t"+s.guid] }
	}
	here, _ := p.subvols("-u", "-R")
	there, _ := peer.subvols("-u", "-R")
	return sharedBtrfs(here, there)
}

// sharedBtrfs: a copy counts once it is fully received, which is when btrfs
// sets its received_uuid. One sent from here has our uuid as its received_uuid;
// for one received here from that pool, ours is its uuid there.
func sharedBtrfs(here, there []subvol) func(rel string, s Snap) bool {
	ids := map[string]subvol{}
	for _, sv := range here {
		ids[sv.path] = sv
	}
	sent, source := map[string]bool{}, map[string]bool{}
	for _, sv := range there {
		dir := filepath.Dir(sv.path)
		source[dir+"\t"+sv.uuid] = true
		if sv.received != "-" {
			sent[dir+"\t"+sv.received] = true
		}
	}
	return func(rel string, s Snap) bool {
		dir := store + "/" + rel
		sv, ok := ids[dir+"/"+s.Name]
		return ok && (sent[dir+"\t"+sv.uuid] || sv.received != "-" && source[dir+"\t"+sv.received])
	}
}

// markRemoteBases marks the bases on remote servers: snapshots by rel, as
// scripts/remote-bases lists them.
func markRemoteBases(items Items, bases map[string][]string) {
	for _, it := range items {
		for i := range it.Snaps {
			if slices.Contains(bases[it.Rel], it.Snaps[i].Name) {
				it.Snaps[i].base = true
			}
		}
	}
}

// ---- Exclusions and sanoid, from settings.json ----

// Settings is the part of settings.json that schedules go by.
type Settings struct {
	hideDocker bool
	hide       []*regexp.Regexp
	sanoid     []string // pools whose snapshots sanoid takes and prunes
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

// covered lists what a schedule takes snapshots of: the one it names and, when
// recursive, everything inside that has no closer schedule. Not received copies
// (a snapshot would stop replication into them), nor what a rollback set aside,
// nor exclusions.
func covered(items Items, j Job, jobs []Job, set Settings) []string {
	rels := []string{j.Rel}
	if !j.Recursive {
		return rels
	}
	for _, it := range items {
		if !within(it.Rel, j.Rel) || it.Recv || it.Prev || it.Rel == store || set.hidden(it.Rel) {
			continue
		}
		if jobFor(jobs, j.Pool, it.Rel).Rel == j.Rel {
			rels = append(rels, it.Rel)
		}
	}
	return rels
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

// remoteBases asks scripts/remote-bases which snapshots of a pool are the base
// for the next send to a remote server. It knows the servers and their logins.
// A server that doesn't answer never holds up pruning: zfs has the last autosnap
// sent there held, and btrfs falls back to a full send.
func remoteBases(p Pool) (map[string][]string, error) {
	out, err := run(unraid.Script("remote-bases"), p.ID)
	if err != nil {
		return nil, err
	}
	bases := map[string][]string{}
	for _, m := range members(json.RawMessage(out)) {
		var names []string
		if err := json.Unmarshal(m.value, &names); err != nil {
			return nil, err
		}
		bases[m.name] = names
	}
	return bases, nil
}
