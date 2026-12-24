package main

import (
	"strconv"
	"strings"
)

// Reading a zfs pool.

const (
	zfsProps = "name,used,available,mountpoint,readonly,mounted," +
		"snapshot-browser:from,snapshot-browser:prev,snapshot-browser:fetched"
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
		f := append(strings.Split(l, "\t"), "", "", "", "", "", "", "", "")
		it := &Item{Rel: relOf(root, f[0]), Used: bytes(f[1]), Free: bytes(f[2]), RO: f[4] == "on",
			From: set(f[6]), Prev: set(f[7]), Fetched: set(f[8])}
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
		s := Snap{Name: name, RO: true, Used: bytes(f[1]), Created: taken, Taken: taken, IDs: []string{f[3]},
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
	argv, held := []string{"zfs", "holds", "-H"}, map[string]*Snap{}
	for _, it := range items {
		for i := range it.Snaps {
			if s := &it.Snaps[i]; s.held {
				name := p.dataset(it.Rel) + "@" + s.Name
				argv, held[name] = append(argv, name), s
			}
		}
	}
	if len(held) == 0 {
		return
	}
	out, _ := run(argv...)
	for _, l := range lines(out) {
		if f := strings.Split(l, "\t"); len(f) > 1 && held[f[0]] != nil && f[1] != "" {
			held[f[0]].Holds = append(held[f[0]].Holds, f[1])
		}
	}
}

// guids: rel => guid => the snapshot with it, for all on the pool.
func (p Pool) guids() map[string]map[string]string {
	out, _ := run("zfs", "list", "-H", "-p", "-o", "name,guid", "-t", "snapshot", "-r", p.Root)
	by := map[string]map[string]string{}
	for _, l := range lines(out) {
		name, guid, _ := strings.Cut(l, "\t")
		ds, snap, _ := strings.Cut(name, "@")
		add(by, relOf(p.Root, ds), guid, snap)
	}
	return by
}

func add(by map[string]map[string]string, rel, id, snap string) {
	if by[rel] == nil {
		by[rel] = map[string]string{}
	}
	by[rel][id] = snap
}
