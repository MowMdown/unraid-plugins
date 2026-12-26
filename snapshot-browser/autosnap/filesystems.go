package main

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path"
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

// ======== The pools ========

// The pools here. What is on one is in common.go.

// Pool is a mounted btrfs or zfs filesystem: a pool, an array disk or an Unassigned Devices
// drive. ID is Unraid's name for it ("cache", "disk2", "disks/usb").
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

// ======== btrfs ========

// Everything that only btrfs does.

const store = ".snapshots" // the subvolume of a pool that has its snapshots

// subvol is a line of btrfs subvolume list. Of parent, received and otime only
// those asked for are set; the uuids are "" where there is none.
type subvol struct {
	id, path, uuid, parent, received, otime string
}

var (
	subvolRe = regexp.MustCompile(`^ID (\d+)(.*?) path (?:<FS_TREE>/)?(.+)$`)
	fieldRe  = regexp.MustCompile(` (uuid|parent_uuid|received_uuid|otime) +(\S+(?: \d\d:\d\d:\d\d)?)`)
)

func parseSubvols(out string) []subvol {
	list := []subvol{}
	for _, l := range lines(out) {
		m := subvolRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		sv := subvol{id: m[1], path: m[3]}
		for _, f := range fieldRe.FindAllStringSubmatch(m[2], -1) {
			if f[2] == "-" {
				continue
			}
			switch f[1] {
			case "uuid":
				sv.uuid = f[2]
			case "parent_uuid":
				sv.parent = f[2]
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

// uuids: its own, its parent's and the one it was received from ("" for none).
func (sv subvol) uuids() []string { return []string{sv.uuid, sv.parent, sv.received} }

// split takes the path of a snapshot apart: .snapshots/<rel>/<name> is one of
// <rel>, .snapshots/.root/<name> one of the top level.
func (sv subvol) split() (rel, name string, ok bool) {
	dir, name := filepath.Split(sv.path)
	rel, ok = strings.CutPrefix(strings.TrimSuffix(dir, "/"), store+"/")
	if rel == ".root" {
		rel = ""
	}
	return rel, name, ok
}

func (p Pool) listBtrfs() (Items, error) {
	all, err := p.subvols("-u", "-q", "-R")
	if err != nil {
		return nil, err
	}
	readonly, err := p.subvols("-r")
	if err != nil {
		return nil, err
	}
	dated, err := p.subvols("-s")
	if err != nil {
		return nil, err
	}
	b := btrfsPool{top: p.top(), all: all, ro: map[string]bool{}, made: map[string]string{},
		receiving: func(sv subvol) bool {
			dir, name := filepath.Split(sv.path)
			_, err := os.Lstat(p.top() + "/" + dir + "." + name + ".receiving")
			return err == nil
		},
		from: p.from}
	for _, sv := range readonly {
		b.ro[sv.path] = true
	}
	for _, sv := range dated {
		b.made[sv.path] = sv.otime
	}
	return b.items(), nil
}

const fromNote = ".snapshot-browser-from"

// from: where the copies in .snapshots/<rel> came from ("" when that was never
// noted), as zfs keeps in snapshot-browser:from.
func (p Pool) from(rel string) string {
	raw, _ := os.ReadFile(p.top() + "/" + store + "/" + rel + "/" + fromNote)
	return strings.TrimSpace(string(raw))
}

// btrfsPool is what btrfs says of a pool.
type btrfsPool struct {
	top       string
	all       []subvol
	ro        map[string]bool      // by path
	made      map[string]string    // when each snapshot was, in local time
	receiving func(sv subvol) bool // marked as not finished (markOf)
	from      func(rel string) string
}

// items sorts the subvolumes into live ones and their snapshots.
func (b btrfsPool) items() Items {
	root := &Item{Mnt: nullable(b.top)}
	items, by := Items{root}, map[string]*Item{"": root}
	subvols := map[*Item]subvol{}
	put := func(it *Item) *Item {
		items = append(items, it)
		by[it.Rel] = it
		return it
	}
	for _, sv := range b.all {
		if sv.path != store && !strings.HasPrefix(sv.path, store+"/") {
			it := put(&Item{Rel: sv.path, Mnt: b.path(sv), RO: b.ro[sv.path], UUIDs: sv.uuids(), id: sv.id})
			subvols[it] = sv
		}
	}
	parents := map[string]string{} // by uuid
	for _, sv := range b.all {
		rel, name, ok := sv.split()
		if !ok {
			continue
		}
		if b.receiving(sv) {
			root.Receiving++
			continue
		}
		it := by[rel]
		if it == nil {
			it = put(&Item{Rel: rel, Orphan: true, Recv: true, From: b.from(rel)})
		}
		s := Snap{Name: name, Path: b.path(sv), RO: b.ro[sv.path], Created: b.created(sv), IDs: []string{sv.uuid}, UUIDs: sv.uuids(),
			Recv: rel != "" && sv.received != "", held: heldRe.MatchString(name), id: sv.id}
		if s.Taken, ok = namedTime(name); !ok {
			s.Taken = s.Created
		}
		if sv.received != "" {
			if rel != "" && it.From == "" { // also of one that was imported
				it.From = b.from(rel)
			}
			s.IDs = append(s.IDs, sv.received)
		}
		if s.held {
			s.Holds = []string{manualHold}
		}
		it.Snaps = append(it.Snaps, s)
		parents[sv.uuid] = sv.parent
	}
	for _, it := range items {
		sort.SliceStable(it.Snaps, func(i, j int) bool { return it.Snaps[i].Taken < it.Snaps[j].Taken })
		// Made from one of its own snapshots (Import Subvolume, Rollback): the newer ones
		// are ahead of it, except those taken of it since.
		sv, past := subvols[it], false
		for i := range it.Snaps {
			s := &it.Snaps[i]
			s.Ahead = past && parents[s.IDs[0]] != sv.uuid
			past = past || sv.parent != "" && s.IDs[0] == sv.parent
		}
	}
	return items
}

func (b btrfsPool) path(sv subvol) nullable { return nullable(b.top + "/" + sv.path) }

func (b btrfsPool) created(sv subvol) int64 {
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", b.made[sv.path], time.Local); err == nil {
		return t.Unix()
	}
	return changed(string(b.path(sv)))
}

func changed(file string) int64 {
	var st syscall.Stat_t
	if syscall.Stat(file, &st) != nil {
		return 0
	}
	return st.Ctim.Sec
}

// ---- Sizes ----

var qgroupRe = regexp.MustCompile(`^\s*0/(\d+)\s+(\d+)\s+(\d+)\s+(\d+|none)\s+(\d+|none)`)

// readSizes gets the sizes: the whole filesystem's for the pool, and from qgroups, which exist
// only with quotas on, for the rest. Nothing here sets a limit.
func (p Pool) readSizes(items Items) {
	var st syscall.Statfs_t
	if syscall.Statfs(p.top(), &st) != nil {
		return
	}
	free := int64(st.Bavail) * st.Frsize
	used := int64(st.Blocks)*st.Frsize - free
	out, _ := run("btrfs", "qgroup", "show", "--raw", "-r", "-e", p.top())
	setSizes(items, used, free, out)
}

// qgroup is what btrfs counts of a subvolume: what it holds, what only it has,
// and what it may still grow by within its limits.
type qgroup struct{ holds, own, left int64 }

// readQgroups: by the subvolume's id.
func readQgroups(out string) map[string]qgroup {
	groups := map[string]qgroup{}
	number := func(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }
	left := func(limit string, used int64) int64 {
		if limit == "none" {
			return math.MaxInt64
		}
		return max(0, number(limit)-used)
	}
	for _, l := range lines(out) {
		if m := qgroupRe.FindStringSubmatch(l); m != nil {
			g := qgroup{holds: number(m[2]), own: number(m[3])}
			g.left = min(left(m[4], g.holds), left(m[5], g.own))
			groups[m[1]] = g
		}
	}
	return groups
}

func setSizes(items Items, used, free int64, qgroups string) {
	sizes := readQgroups(qgroups)
	for _, it := range items {
		if it.Rel == "" {
			it.Used, it.Free = &used, &free
		} else if s, ok := sizes[it.id]; ok {
			left := min(free, s.left)
			it.Used, it.Free = &s.holds, &left
		}
		for i := range it.Snaps {
			if s, ok := sizes[it.Snaps[i].id]; ok {
				it.Snaps[i].Used = &s.own
			}
		}
	}
}

// quotaState is "off", "on", or "counting" while btrfs goes through the pool
// after quotas are turned on: sizes are incomplete until then.
func (p Pool) quotaState() string {
	if _, err := run("btrfs", "qgroup", "show", p.top()); err != nil {
		return "off"
	}
	out, err := run("btrfs", "quota", "rescan", "-s", p.top())
	if err == nil && strings.Contains(strings.ToLower(out), "rescan operation running") {
		return "counting"
	}
	return "on"
}

// btrfsFinder: a copy counts once btrfs has set its received_uuid, which is when it is complete.
// That is the uuid it has where it was sent from, or for one received there its uuid here.
func btrfsFinder(all []subvol) func(rel string, s Snap) (string, bool) {
	sent, source := map[string]map[string]string{}, map[string]map[string]string{}
	for _, sv := range all {
		if rel, name, ok := sv.split(); ok {
			add(source, rel, sv.uuid, name)
			if sv.received != "" {
				add(sent, rel, sv.received, name)
			}
		}
	}
	return func(rel string, s Snap) (string, bool) {
		name, ok := sent[rel][s.IDs[0]]
		if !ok && len(s.IDs) > 1 {
			name, ok = source[rel][s.IDs[1]]
		}
		return name, ok
	}
}

// ---- Holds ----

// btrfs has no holds: here one is a name that starts with hold_. autosnap_<time>_<period> becomes
// hold_<time>_<period>, so no schedule counts or sends it. A base (below) keeps its pools:
// hold_<time>_<period>_<pool>.
var (
	heldRe      = regexp.MustCompile(`^hold_[A-Za-z0-9_]`)
	heldStampRe = regexp.MustCompile(`^` + stampRe + `_[a-z]+$`)
)

// The base of a replication is kept as well, whether its target is there or not: on zfs by a hold
// (holdPrefix), on btrfs by its name. autosnap_<time>_<period> becomes base_<time>_<period>_<pool>
// once it was sent there (markBase), with a +<pool> for each other pool it is the base for. It
// counts as the autosnap it is, but is never pruned.
var baseRe = regexp.MustCompile(`^(base|hold)_(\d{8}-\d{6}_[a-z]+)_(.+)$`)

// baseFor lists the pools a btrfs snapshot's name says it is the base for, and unbased is its name
// without that. baseName is the name of an autosnap that is the base for pools.
func baseFor(name string) []string {
	if m := baseRe.FindStringSubmatch(name); m != nil {
		return strings.Split(m[3], "+")
	}
	return nil
}

func unbased(name string) string {
	m := baseRe.FindStringSubmatch(name)
	if m == nil {
		return name
	}
	if m[1] == "hold" {
		return "hold_" + m[2]
	}
	return "autosnap_" + m[2]
}

func baseName(name string, pools []string) string {
	name = unbased(name)
	if len(pools) == 0 {
		return name
	}
	if own, ok := strings.CutPrefix(name, "autosnap_"); ok {
		name = "base_" + own
	}
	return name + "_" + strings.Join(pools, "+")
}

// heldName and releasedName give a btrfs snapshot's name while held and after. ownName is without
// the hold or being a base (the same for any other).
func heldName(name string) string {
	pools := baseFor(name)
	name = unbased(name)
	if own, ok := strings.CutPrefix(name, "autosnap_"); ok && heldStampRe.MatchString(own) {
		name = own
	}
	return baseName("hold_"+name, pools)
}

func releasedName(name string) string { return baseName(ownName(name), baseFor(name)) }

func ownName(name string) string {
	name = unbased(name)
	if !heldRe.MatchString(name) {
		return name
	}
	name = strings.TrimPrefix(name, "hold_")
	if heldStampRe.MatchString(name) {
		return "autosnap_" + name
	}
	return name
}

// ---- Receiving ----

// A btrfs copy is unfinished while .snapshots/<rel>/.<name>.receiving is there, even a read-only
// one. One from a remote server keeps that mark until the sender commits it (remote.go).

func markOf(copy string) string {
	dir, name := filepath.Split(copy)
	return dir + "." + name + ".receiving"
}

// receiving keeps cleanIncomplete away until the file it returns is closed.
func receiving() (*os.File, error) { return lockFile("recv", syscall.LOCK_SH) }

// keep makes a copy that arrived count, one sent as a base under its own name again. It goes to disk before the mark goes, or a power loss
// could leave one that looks whole with empty files; then the mark's removal does.
func keep(copy string) error {
	dir := filepath.Dir(copy)
	if err := syncBtrfs(dir); err != nil {
		return err
	}
	if own := dir + "/" + unbased(filepath.Base(copy)); own != copy {
		if err := os.Rename(copy, own); err != nil {
			return err
		}
	}
	if err := os.Remove(markOf(copy)); err != nil {
		return err
	}
	return syncBtrfs(dir)
}

func syncBtrfs(dir string) error {
	_, err := run("btrfs", "filesystem", "sync", dir)
	return err
}

// receiveBtrfs receives send into the folder dir as name; a failed one leaves
// nothing. The caller has receiving()'s lock.
func receiveBtrfs(send []string, dir, name string) error {
	copy := dir + "/" + name
	for _, there := range []string{copy, dir + "/" + unbased(name)} {
		if exists(there) {
			return fmt.Errorf("%s already exists", there)
		}
	}
	if err := os.WriteFile(markOf(copy), nil, 0o644); err != nil {
		return fmt.Errorf("cannot mark %s as receiving: %w", copy, err)
	}
	err := pipe(long(send...), long("btrfs", "receive", dir))
	if err == nil {
		err = keep(copy)
	}
	if err != nil {
		dropBtrfs(copy)
	}
	return err
}

// dropBtrfs takes away a copy and its mark. The mark stays when the copy can't be
// deleted, so it is tried again later.
func dropBtrfs(copy string) {
	if exists(copy) {
		if _, err := run("btrfs", "subvolume", "delete", copy); err != nil {
			return
		}
	}
	_ = os.Remove(markOf(copy))
}

// cleanIncomplete deletes the copies on btrfs pools that never finished. Only marked ones, and
// only while nothing is received.
func cleanIncomplete(tops ...string) {
	lock, err := lockFile("recv", syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		return
	}
	defer lock.Close()
	for _, top := range tops {
		_ = filepath.WalkDir(top+"/"+store, func(path string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				if d == nil || d.IsDir() {
					return fs.SkipDir
				}
			case d.IsDir():
				if isSubvolume(path) && path != top+"/"+store {
					return fs.SkipDir // a snapshot: not what is in it
				}
			case d.Type().IsRegular() && strings.HasPrefix(d.Name(), ".") && strings.HasSuffix(d.Name(), ".receiving"):
				cleanMarked(path, d)
			}
			return nil
		})
	}
}

func cleanMarked(mark string, d fs.DirEntry) {
	// One from a remote server that is whole: its sender may be about to commit
	// it, and has no lock any more. A newer send of that copy drops it at once.
	if st, err := d.Info(); err != nil || st.Size() > 0 && time.Since(st.ModTime()) < 10*time.Minute {
		return
	}
	name := strings.TrimSuffix(strings.TrimPrefix(d.Name(), "."), ".receiving")
	copy := filepath.Dir(mark) + "/" + name
	unfinished := exists(copy)
	dropBtrfs(copy)
	if unfinished && !exists(copy) {
		syslog("deleted %s: it never finished receiving", copy)
	}
}

func isSubvolume(dir string) bool {
	var st syscall.Stat_t
	return syscall.Lstat(dir, &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFDIR && st.Ino == btrfsInode
}

// snapPath is where the snapshots of rel are on a btrfs pool.
func snapPath(top, rel string) string {
	if rel == "" {
		rel = ".root"
	}
	return top + "/" + store + "/" + rel
}

// snapDir makes that folder. Each one it makes takes the owner and mode of the
// matching live one on the pool at live, or without one those of a share.
func snapDir(top, rel, live string) (string, error) {
	dir := top + "/" + store
	if err := makeStore(top); err != nil {
		return "", err
	}
	parts := []string{".root"}
	if rel != "" {
		parts = strings.Split(rel, "/")
	}
	for _, part := range parts {
		dir += "/" + part
		if rel != "" {
			live += "/" + part
		}
		if err := makeFolder(dir, live); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// makeStore makes .snapshots, a subvolume, so that snapshots of the top level
// leave it out.
func makeStore(top string) error {
	if isDir(top + "/" + store) {
		return nil
	}
	_, err := run("btrfs", "subvolume", "create", top+"/"+store)
	if isDir(top + "/" + store) { // another replication may make it at the same time
		return nil
	}
	return err
}

// makeFolder makes one that isn't there, like another or else as a share.
func makeFolder(dir, other string) error {
	if isDir(dir) {
		return nil
	}
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("Cannot create %s", dir)
	}
	if like(dir, other) != nil {
		unraid.LikeShare(dir)
	}
	return nil
}

// ======== zfs ========

// Everything that only zfs does.

var (
	zfsProps = "name,used,available,mountpoint,readonly,mounted," +
		"snapshot-browser:from,snapshot-browser:prev,snapshot-browser:fetched,guid," + strings.Join(zfsSettable, ",")
	zfsSnapProps = "name,used,creation,guid,userrefs"
)

func (p Pool) listZFS() (Items, error) {
	datasets, err := run("zfs", "list", "-H", "-p", "-o", zfsProps, "-t", "filesystem", "-r", p.Root)
	if err != nil {
		return nil, err
	}
	snaps, err := run("zfs", "list", "-H", "-p", "-o", zfsSnapProps, "-s", "createtxg", "-t", "snapshot", "-r", p.Root)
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
	items, by := Items{}, map[string]*Item{}
	bytes := func(s string) *int64 {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil
		}
		return &n
	}
	set := func(s string) string { // a property that isn't set shows as -
		if s == "-" {
			return ""
		}
		return s
	}
	for _, l := range lines(datasets) {
		f := append(strings.Split(l, "\t"), "", "", "", "", "", "", "", "", "")
		it := &Item{Rel: relOf(root, f[0]), Used: bytes(f[1]), Free: bytes(f[2]), RO: f[4] == "on",
			From: set(f[6]), Prev: set(f[7]), Fetched: set(f[8]), UUIDs: []string{f[9]}}
		if own := strings.Split(l, "\t"); len(own) == 10+len(zfsSettable) {
			it.Props = map[string]string{}
			for i, name := range zfsSettable {
				it.Props[name] = own[10+i]
			}
		}
		if strings.HasPrefix(f[3], "/") {
			it.place = nullable(f[3])
		}
		// A received dataset is often not mounted (replicate uses recv -u): it and
		// its snapshots are listed, with nothing to browse.
		mounted := f[5] == "yes"
		if mounted {
			it.Mnt = it.place
		}
		// Received: tagged with its source, or (older copies) read-only and not
		// mounted.
		copied := it.Rel != "" && (it.From != "" || it.RO && !mounted)
		it.Recv = it.Fetched != "" || it.Prev == "" && copied
		items = append(items, it)
		by[it.Rel] = it
	}
	for _, l := range lines(snaps) {
		f := append(strings.Split(l, "\t"), "", "", "", "")
		ds, name, _ := strings.Cut(f[0], "@")
		it := by[relOf(root, ds)]
		if it == nil {
			continue
		}
		taken, _ := strconv.ParseInt(f[2], 10, 64)
		s := Snap{Name: name, RO: true, Used: bytes(f[1]), Created: taken, Taken: taken, IDs: []string{f[3]}, UUIDs: []string{f[3]},
			Recv: it.Recv, held: f[4] != "0"}
		if it.Mnt != "" {
			s.Path = it.Mnt + "/.zfs/snapshot/" + nullable(name)
		}
		it.Snaps = append(it.Snaps, s)
	}
	return items
}

// readHolds gets the tags of the holds on the snapshots that have any: zfs
// won't destroy those.
func (p Pool) readHolds(items Items) {
	names, held := []string{}, map[string]*Snap{}
	for _, it := range items {
		for i := range it.Snaps {
			if s := &it.Snaps[i]; s.held && p.FS == "zfs" {
				name := p.dataset(it.Rel) + "@" + s.Name
				names, held[name] = append(names, name), s
			}
		}
	}
	for _, h := range holdTags(names) {
		if s := held[h.snap]; s != nil {
			s.Holds = append(s.Holds, h.tag)
		}
	}
}

// guids: rel => guid => the snapshot with it, for all on the pool.
func (p Pool) guids() (map[string]map[string]string, error) {
	out, err := run("zfs", "list", "-H", "-p", "-o", "name,guid", "-t", "snapshot", "-r", p.Root)
	by := map[string]map[string]string{}
	for _, l := range lines(out) {
		name, guid, _ := strings.Cut(l, "\t")
		ds, snap, _ := strings.Cut(name, "@")
		add(by, relOf(p.Root, ds), guid, snap)
	}
	return by, err
}

func add(by map[string]map[string]string, rel, id, snap string) {
	if by[rel] == nil {
		by[rel] = map[string]string{}
	}
	by[rel][id] = snap
}

// isDataset says whether a dataset, or a snapshot of one, is there.
func isDataset(name string) bool {
	_, err := run("zfs", "list", "-H", "-o", "name", name)
	return err == nil
}

// zfsGet reads one property of a dataset or snapshot, and where it is set (local,
// inherited from ...). Both "" when it isn't there, and "-" for one not set.
func zfsGet(name, property string) (value, source string) {
	out, err := run("zfs", "get", "-H", "-p", "-o", "value,source", property, name)
	if err != nil {
		return "", ""
	}
	value, source, _ = strings.Cut(strings.TrimRight(out, "\n"), "\t")
	return value, source
}

func available(ds string) int64 {
	value, _ := zfsGet(ds, "available")
	n, _ := strconv.ParseInt(value, 10, 64)
	return n
}

// ---- Holds ----

// The tag of a hold says whose it is: manual (the Hold button), <server>/<pool> (last sent there)
// or ./<pool> (base of a schedule to a pool here). Any other is not ours.
const (
	manualHold = "snapshot-browser:manual"
	holdPrefix = "snapshot-browser:"
)

var sentRe = regexp.MustCompile(`^` + holdPrefix + `([^/]+/.+)$`)

// sentTo is the pool a replication's hold is for, <server>/<pool>; "" for any other
// tag.
func sentTo(tag string) string {
	if m := sentRe.FindStringSubmatch(tag); m != nil {
		return m[1]
	}
	return ""
}

// heldWhy says why a snapshot with these tags can't be deleted.
func heldWhy(tags []string) string {
	to := []string{}
	for _, tag := range tags {
		if s := sentTo(tag); s != "" {
			to = append(to, strings.TrimPrefix(s, "./"))
		}
	}
	if len(to) > 0 {
		return "held as the last one sent to " + strings.Join(to, ", ") + ": release that first"
	}
	return "held: release it first"
}

type hold struct{ snap, tag string } // snap: its full name

// holdsOn lists the holds on the snapshots of a dataset, and with -r in the
// options of all in it.
func holdsOn(ds string, options ...string) []hold {
	argv := append(append([]string{"zfs", "list", "-H", "-p", "-o", "userrefs,name", "-t", "snapshot"}, options...), ds)
	out, _ := run(argv...)
	held := []string{}
	for _, l := range lines(out) {
		refs, name, _ := strings.Cut(l, "\t")
		if n, _ := strconv.Atoi(refs); n > 0 {
			held = append(held, name)
		}
	}
	return holdTags(held)
}

// holdTags asks zfs for the tags on snapshots that are held.
func holdTags(snaps []string) []hold {
	if len(snaps) == 0 {
		return nil
	}
	out, _ := run(append([]string{"zfs", "holds", "-H"}, snaps...)...)
	list := []hold{}
	for _, l := range lines(out) {
		if f := strings.Split(l, "\t"); len(f) > 1 && f[1] != "" {
			list = append(list, hold{f[0], f[1]})
		}
	}
	return list
}

// releaseSent releases the replication holds on the snapshots of a dataset and all
// in it: every one, or only a server's (".": those for pools here).
func releaseSent(ds, server string) {
	for _, h := range holdsOn(ds, "-r") {
		if to := sentTo(h.tag); to != "" && (server == "" || strings.HasPrefix(to, server+"/")) {
			_, _ = run("zfs", "release", h.tag, h.snap)
		}
	}
}

// holdOnly holds a snapshot with a tag, then lets go of the others of its dataset
// with that tag, so there is always one.
func holdOnly(ds, snap, tag string) error {
	with := []string{}
	for _, h := range holdsOn(ds, "-d", "1") {
		if h.tag == tag {
			with = append(with, h.snap)
		}
	}
	if !slices.Contains(with, ds+"@"+snap) {
		if _, err := run("zfs", "hold", tag, ds+"@"+snap); err != nil {
			return err
		}
	}
	for _, old := range with {
		if old != ds+"@"+snap {
			_, _ = run("zfs", "release", tag, old)
		}
	}
	return nil
}

// holdBase keeps the base of a replication to another pool here from being pruned. The items are
// marked by markShared.
func (p Pool) holdBase(items Items, rel, target string) error {
	it := items.get(rel)
	if it == nil {
		return nil
	}
	for i := len(it.Snaps) - 1; i >= 0; i-- {
		if slices.Contains(it.Snaps[i].Peers, target) {
			return holdOnly(p.dataset(rel), it.Snaps[i].Name, holdPrefix+"./"+target)
		}
	}
	return nil
}

// ---- Receiving ----

func (h *here) receiveZFS(r *replication, send []string, snap string) error {
	ds := h.dataset(r.rel)
	receive := []string{"zfs", "recv", "-u"}
	if r.base == "" {
		if up := path.Dir(ds); strings.Contains(r.rel, "/") && !isDataset(up) {
			if _, err := run("zfs", "create", "-p", up); err != nil {
				return err
			}
		}
		receive = append(receive, "-o", "canmount=noauto", "-o", "readonly=on")
	}
	if err := pipe(long(send...), long(append(receive, ds+"@"+snap)...)); err != nil {
		dropReceived(ds, snap, r.base == "")
		return err
	}
	// For the pages: where it came from.
	if _, err := run("zfs", "set", "snapshot-browser:from="+r.place(), ds); err != nil {
		r.say("Could not tag %s with its source", ds)
	}
	return nil
}

// dropReceived takes back what a failed zfs receive left: the whole dataset if it made it, else
// back to the snapshot before, as zfs only receives on top of an unchanged one.
func dropReceived(ds, snap string, whole bool) {
	switch {
	case whole && isDataset(ds):
		// Not with copies of its children in it, sent at the same time.
		if all, err := run("zfs", "list", "-H", "-o", "name", "-t", "filesystem", "-d", "1", ds); err == nil && len(lines(all)) == 1 {
			_, _ = run("zfs", "destroy", "-r", ds)
		}
	case !whole && isDataset(ds+"@"+snap):
		_, _ = run("zfs", "destroy", ds+"@"+snap)
		out, _ := run("zfs", "list", "-H", "-o", "name", "-t", "snapshot", "-S", "createtxg", "-d", "1", ds)
		if left := lines(out); len(left) > 0 {
			_, _ = run("zfs", "rollback", left[0])
		}
	}
}

// ---- Swapping one for another ----

// slot is the mount settings of a dataset's place, as they were on the live one.
type slot [2]struct{ property, value, source string }

func slotOf(ds string) (s slot) {
	for i, p := range []string{"canmount", "mountpoint"} {
		s[i].property = p
		s[i].value, s[i].source = zfsGet(ds, p)
	}
	return s
}

// put sets them on a dataset: what was set on the live one is, the rest inherited. canmount is
// always set: zfs won't inherit it, and noauto would not mount at the next array start.
func (s slot) put(ds string) {
	for _, p := range s {
		if p.source == "local" || p.property == "canmount" {
			_, _ = run("zfs", "set", p.property+"="+p.value, ds)
		} else {
			_, _ = run("zfs", "inherit", p.property, ds)
		}
	}
}

// swapZFS puts in, not mounted, in the place of live, which becomes out, tagged with rel. A step
// that fails is undone. after is what went wrong once they were swapped: not to be undone.
func swapZFS(live, in, out, rel string, force bool) (after, err error) {
	place := slotOf(live)
	if place[0].value == "" || place[1].value == "" {
		return nil, errors.New("Cannot read its mount settings, nothing changed")
	}
	// Only what was mounted is unmounted, and mounted again.
	mounted, _ := zfsGet(live, "mounted")
	remount := func() {
		place.put(live)
		if mounted == "yes" {
			_, _ = run("zfs", "mount", live)
		}
	}
	_, _ = run("zfs", "set", "canmount=noauto", live)
	if mounted == "yes" {
		argv := []string{"zfs", "unmount"}
		if force {
			argv = append(argv, "-f")
		}
		if _, err := run(append(argv, live)...); err != nil {
			remount()
			return nil, fmt.Errorf("Cannot unmount it, nothing changed: %w", err)
		}
	}
	if _, err := run("zfs", "rename", live, out); err != nil {
		remount()
		return nil, fmt.Errorf("Cannot rename it, nothing changed: %w", err)
	}
	if _, err := run("zfs", "rename", in, live); err != nil {
		_, _ = run("zfs", "rename", out, live)
		remount()
		return nil, fmt.Errorf("Revert failed, nothing changed: %w", err)
	}
	// Coming back from a rollback: it is a clone of the one going out, so it takes its
	// older snapshots back.
	if origin, _ := zfsGet(live, "origin"); strings.HasPrefix(origin, out+"@") {
		_, _ = run("zfs", "promote", live)
	}
	_, _ = run("zfs", "inherit", "snapshot-browser:prev", live)
	place.put(live)
	if _, err := run("zfs", "set", "snapshot-browser:prev="+rel, out); err != nil {
		after = fmt.Errorf("%s is swapped, but %s could not be marked as the version before: %w", rel, path.Base(out), err)
	}
	if mounted == "yes" && place[0].value != "off" {
		// Setting its mountpoint can have mounted it already.
		_, err := run("zfs", "mount", live)
		if now, _ := zfsGet(live, "mounted"); now != "yes" {
			after = fmt.Errorf("%s is swapped, but the new version could not be mounted: %v. The version before is still there as %s", rel, err, path.Base(out))
		}
	}
	return after, nil
}

// cloneOptions are for a clone that takes a dataset's place: its own settings, unmounted. Mount
// settings come with the swap, encryption ones with the clone.
func cloneOptions(ds string) ([]string, error) {
	options := []string{"-o", "canmount=noauto"}
	not := []string{"mountpoint", "canmount", "keylocation", "keyformat", "pbkdf2iters", "encryption"}
	out, err := run("zfs", "get", "-H", "-p", "-s", "local,received", "-o", "property,value", "all", ds)
	for _, l := range lines(out) {
		property, value, _ := strings.Cut(l, "\t")
		// get -p gives none as 0, which zfs doesn't take back.
		if (property == "quota" || property == "refquota") && value == "0" {
			value = "none"
		}
		if !slices.Contains(not, property) && !strings.HasPrefix(property, "snapshot-browser:") {
			options = append(options, "-o", property+"="+value)
		}
	}
	return options, err
}
