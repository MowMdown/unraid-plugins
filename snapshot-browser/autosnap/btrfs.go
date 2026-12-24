package main

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Reading a btrfs pool.

const (
	store = ".snapshots" // the subvolume of a pool that has its snapshots

	// The tag of a hold by the user (include/holds.php). A held btrfs snapshot is
	// one whose name starts with hold_; on the pages it has this tag too.
	manualHold = "snapshot-browser:manual"
)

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

// from: where the copies in .snapshots/<rel> came from ("" when that was never
// noted), as zfs keeps in snapshot-browser:from.
func (p Pool) from(rel string) string {
	raw, _ := os.ReadFile(p.top() + "/" + store + "/" + rel + "/.snapshot-browser-from")
	return strings.TrimSpace(string(raw))
}

// btrfsPool is what btrfs says of a pool.
type btrfsPool struct {
	top       string
	all       []subvol
	ro        map[string]bool      // by path
	made      map[string]string    // when each snapshot was, in local time
	receiving func(sv subvol) bool // marked as not finished (scripts/clean-incomplete)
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
			it := put(&Item{Rel: sv.path, Mnt: b.path(sv), RO: b.ro[sv.path], id: sv.id})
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
		s := Snap{Name: name, Path: b.path(sv), RO: b.ro[sv.path], Created: b.created(sv), IDs: []string{sv.uuid},
			Recv: rel != "" && sv.received != "", held: heldRe.MatchString(name), id: sv.id}
		if s.Taken, ok = namedTime(name); !ok {
			s.Taken = s.Created
		}
		if sv.received != "" {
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
		// Made from one of its own snapshots (Create here, Rollback): the newer ones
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

// readSizes gets the sizes. The pool itself shows the whole filesystem's, as on
// zfs. The rest come from qgroups, which exist only with quotas on: what a
// subvolume holds, and what deleting a snapshot would free. They are only read:
// nothing here sets a limit.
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

func setSizes(items Items, used, free int64, qgroups string) {
	type size struct{ holds, own, left int64 }
	sizes := map[string]size{}
	number := func(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }
	left := func(limit string, used int64) int64 {
		if limit == "none" {
			return math.MaxInt64
		}
		return max(0, number(limit)-used)
	}
	for _, l := range lines(qgroups) {
		if m := qgroupRe.FindStringSubmatch(l); m != nil {
			s := size{holds: number(m[2]), own: number(m[3])}
			s.left = min(left(m[4], s.holds), left(m[5], s.own))
			sizes[m[1]] = s
		}
	}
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
