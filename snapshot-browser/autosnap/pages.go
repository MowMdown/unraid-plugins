package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// What the pages show of the pools: they only draw what table and marks answer.

// shown lists a pool for a page: with sizes, and what other pools have of it.
func (p Pool) shown(pools []Pool) (Items, error) {
	items, err := p.list()
	if err != nil {
		return nil, err
	}
	p.readHolds(items)
	if p.FS == "btrfs" {
		p.readSizes(items)
	}
	p.findAway(items, pools)
	// One that can't be read shows nothing shared; pruning stops for that.
	_ = markShared(items, p, pools)
	for _, it := range items {
		for i := range it.Snaps {
			it.Snaps[i].IDs = nil // no page shows them
		}
	}
	return items, nil
}

// ---- The pool tables ----

type tableAnswer struct {
	FS      string              `json:"fs"`
	Items   Items               `json:"items"`
	Hidden  int                 `json:"hidden"`  // how many the exclusions leave out
	Folders map[string][]string `json:"folders"` // rel => the plain folders right in it
	Store   nullable            `json:"store"`   // btrfs: .snapshots, a subvolume too, only to browse
	Quota   nullable            `json:"quota"`   // btrfs: see quotaState
	// Destructive mode is on.
	Destructive bool           `json:"destructive"`
	Targets     []string       `json:"targets"` // the pools here it can replicate to
	Remotes     byName[string] `json:"remotes"` // and those on remote servers
}

func table(q *request) (any, error) {
	p, found := findPool(q.pools, q.Get("pool"))
	if !found {
		return nil, fmt.Errorf("%s is not a btrfs or zfs pool", q.Get("pool"))
	}
	all, err := p.shown(q.pools)
	if err != nil {
		return nil, err
	}
	set := loadSettings()
	docker := unraid.DockerFolder(p.ID)
	hidden := func(rel string) bool {
		return set.hidden(rel) || set.HideDocker && docker != "" && strings.HasPrefix(rel, docker+"/")
	}
	a := tableAnswer{FS: p.FS, Items: Items{}, Folders: map[string][]string{}, Destructive: set.Destructive, Targets: p.targets(q.pools), Remotes: loadRemotes().targets(p.FS)}
	for _, it := range all {
		if hidden(it.Rel) {
			a.Hidden++
		} else {
			a.Items = append(a.Items, it)
		}
	}
	if set.bySanoid(p) {
		p.addSanoid(a.Items, set.SanoidConf)
	} else {
		s := loadSchedules()
		for _, it := range a.Items {
			if !it.Recv && it.Prev == "" && it.Rel != store {
				it.Policy = policyFor(s.Jobs, p.ID, it.Rel)
			}
		}
	}
	if q.on("folders") {
		for _, it := range a.Items {
			if it.Mnt != "" && !it.Recv && it.Rel != store {
				if list := plainFolders(it, a.Items, hidden); len(list) > 0 {
					a.Folders[it.Rel] = list
				}
			}
		}
	}
	if p.FS == "btrfs" {
		if dir := p.top() + "/" + store; isDir(dir) {
			a.Store = nullable(dir)
		}
		a.Quota = nullable(p.quotaState())
	}
	return a, nil
}

// plainFolders lists the folders right in an item that Convert could make one of
// its own.
func plainFolders(it *Item, items Items, hidden func(rel string) bool) []string {
	list, not := []string{}, kinds(string(it.Mnt))
	entries, _ := os.ReadDir(string(it.Mnt))
	for _, e := range entries {
		rel := label(it.Rel, e.Name())
		if it.Rel == "" {
			rel = e.Name()
		}
		if e.IsDir() && e.Name()[0] != '.' && items.get(rel) == nil && !hidden(rel) && not[string(it.Mnt)+"/"+e.Name()] == "" {
			list = append(list, e.Name())
		}
	}
	return list
}

const (
	btrfsMagic = 0x9123683e
	zfsMagic   = 0x2fc12fc1
	btrfsInode = 256 // the root of every subvolume
)

// kinds finds the subvolumes and datasets right in a folder: a btrfs subvolume's
// root is inode 256, and a zfs dataset is a mountpoint, another device. That sees
// them even where the pool itself isn't known here. Full path => kind.
func kinds(dir string) map[string]string {
	found := map[string]string{}
	dir, err := filepath.EvalSymlinks(dir)
	var fs syscall.Statfs_t
	if err != nil || !unraid.OnPool(dir) || syscall.Statfs(dir, &fs) != nil || fs.Type != btrfsMagic && fs.Type != zfsMagic {
		return found
	}
	var here, st syscall.Stat_t
	if syscall.Stat(dir, &here) != nil {
		return found
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		full := dir + "/" + e.Name()
		if !e.IsDir() || e.Name() == ".zfs" || syscall.Stat(full, &st) != nil {
			continue
		}
		if fs.Type == btrfsMagic && st.Ino == btrfsInode {
			found[full] = "subvolume"
		} else if fs.Type == zfsMagic && st.Dev != here.Dev {
			found[full] = "dataset"
		}
	}
	return found
}

// ---- The file browser ----

type marksAnswer struct {
	Pool    string            `json:"pool"` // "" when the folder is on none
	Pools   []string          `json:"pools"`
	FS      string            `json:"fs"`
	Marks   map[string]string `json:"marks"`   // full path => what it is
	Snapped []string          `json:"snapped"` // those with snapshots, here or on another pool

	// These go by where each is mounted.
	Snaps map[string][]markSnap `json:"snaps"` // oldest first
	Away  map[string][]markCopy `json:"away"`
	Rels  map[string]string     `json:"rels"` // its name on the pool, for what can be snapshotted and sent
	Prev  map[string]string     `json:"prev"` // what a rollback of it set aside, for Revert

	RO []string `json:"ro"` // shown with a lock
	// Received has those with only snapshots here, by where each would be.
	Received    map[string]*ghost `json:"received"`
	Destructive bool              `json:"destructive"`
	Targets     []string          `json:"targets"`
	Remotes     byName[string]    `json:"remotes"`
}

type markSnap struct {
	Name    string   `json:"name"`
	Path    nullable `json:"path"`
	Used    *int64   `json:"used"`
	Created int64    `json:"created"`
	Taken   int64    `json:"taken"`
	Ahead   bool     `json:"ahead"`
}

// markCopy is one that can be picked to restore from. Here is what this pool
// calls the same snapshot, when it has it.
type markCopy struct {
	Key     string   `json:"key"`
	Name    string   `json:"name"`
	Pool    string   `json:"pool"`
	Created int64    `json:"created"`
	Taken   int64    `json:"taken"`
	Here    nullable `json:"here"`
}

// ghost is one with only snapshots here, received or of a deleted subvolume, and
// nothing writable in its place. In is the folder that shows it.
type ghost struct {
	Rel     string     `json:"rel"`
	Fetched nullable   `json:"fetched"`
	In      string     `json:"in"`
	Snaps   []markCopy `json:"snaps"`
}

func marks(q *request) (any, error) {
	path := q.Get("path")
	a := marksAnswer{Pools: []string{}, Marks: kinds(path), Snapped: []string{}, Snaps: map[string][]markSnap{},
		Away: map[string][]markCopy{}, Rels: map[string]string{}, Prev: map[string]string{}, RO: []string{},
		Received: map[string]*ghost{}, Targets: []string{}, Remotes: byName[string]{}}
	for _, p := range q.pools {
		a.Pools = append(a.Pools, p.ID)
	}
	p, found := poolOf(q.pools, path)
	if q.Has("pool") {
		p, found = findPool(q.pools, q.Get("pool"))
	}
	if !found {
		return a, nil
	}
	items, err := p.shown(q.pools)
	if err != nil {
		return nil, err
	}
	a.Remotes = loadRemotes().targets(p.FS)
	a.Pool, a.FS, a.Destructive, a.Targets = p.ID, p.FS, loadSettings().Destructive, p.targets(q.pools)
	if dir := p.top() + "/" + store; p.FS == "btrfs" && isDir(dir) {
		a.Marks[dir] = "store"
	}
	for _, it := range items {
		a.add(it, p, items)
	}
	return a, nil
}

func (a *marksAnswer) add(it *Item, p Pool, items Items) {
	mnt := string(it.Mnt)
	for _, s := range it.Snaps {
		if s.Path == "" {
			continue
		}
		a.Marks[string(s.Path)] = "snapshot"
		if s.RO {
			a.RO = append(a.RO, string(s.Path))
		}
		if mnt != "" {
			a.Snaps[mnt] = append(a.Snaps[mnt], markSnap{s.Name, s.Path, s.Used, s.Created, s.Taken, s.Ahead})
		}
	}
	if mnt == "" {
		if place := it.wouldBe(p, items); place != "" && it.Recv && len(it.Snaps) > 0 {
			a.Received[place] = newGhost(it, p, place)
		}
		return
	}
	if it.Rel != "" {
		a.Marks[mnt] = p.kind()
	}
	if it.RO {
		a.RO = append(a.RO, mnt)
	}
	if len(it.Away) > 0 {
		a.Away[mnt] = it.copies()
	}
	if len(it.Away) > 0 || len(a.Snaps[mnt]) > 0 {
		a.Snapped = append(a.Snapped, mnt)
	}
	if !it.Recv && it.Rel != store {
		a.Rels[mnt] = it.Rel
	}
	for _, old := range items {
		if old.Prev != "" && old.Prev == it.Rel {
			a.Prev[mnt] = old.Rel
			break
		}
	}
}

// wouldBe: where one that isn't mounted would be. A fetched one is in the place
// of what it is of, unless that is live: then it is only in the pool's table.
func (it *Item) wouldBe(p Pool, items Items) string {
	switch {
	case it.Fetched != "" && items.get(it.Fetched) != nil:
		return ""
	case it.Fetched != "":
		return p.top() + "/" + it.Fetched
	case p.FS == "zfs":
		return string(it.place)
	}
	return p.top() + "/" + it.Rel
}

// newGhost is shown in the folder it would be in, or the closest above that is
// there: copies from a remote server are in a folder of that server's name, which
// is often only there once something is restored.
func newGhost(it *Item, p Pool, place string) *ghost {
	g := &ghost{Rel: it.Rel, Fetched: nullable(it.Fetched), In: filepath.Dir(place), Snaps: []markCopy{}}
	for !isDir(g.In) {
		g.In = filepath.Dir(g.In)
	}
	for _, s := range it.Snaps {
		g.Snaps = append(g.Snaps, markCopy{Key: s.Name, Name: s.Name, Pool: p.ID, Created: s.Created, Taken: s.Taken})
	}
	g.Snaps = append(g.Snaps, it.copies()...)
	return g
}

// copies lists the ones on other pools.
func (it *Item) copies() []markCopy {
	list := []markCopy{}
	for _, c := range it.Away {
		m := markCopy{Key: c.key(), Name: c.Name, Pool: c.Pool, Created: c.Created, Taken: c.Created}
		for _, s := range it.Snaps {
			if s.As[c.Pool] == c.Name {
				m.Here = nullable(s.Name)
				break
			}
		}
		list = append(list, m)
	}
	return list
}
