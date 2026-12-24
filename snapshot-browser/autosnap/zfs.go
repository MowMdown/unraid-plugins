package main

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Everything that only zfs does.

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

// A held snapshot is not deleted until it is released. The tag says whose a hold is:
//
//	snapshot-browser:manual           the Hold button
//	snapshot-browser:<server>/<pool>  on the autosnap last sent there, until the
//	                                  next one is (remote.go)
//	snapshot-browser:./<pool>         on the replication base for another pool here,
//	                                  while sanoid prunes this one (holdBase)
//	anything else                     not ours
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

// holdBase keeps what a replication to another pool here builds on from sanoid,
// which doesn't know of it: the newest snapshot both have. The items are marked by
// markShared.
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

// dropReceived takes back what a failed zfs receive left. A dataset that it made
// goes whole. Another goes back to the snapshot before, as zfs only receives on
// top of an unchanged one.
func dropReceived(ds, snap string, whole bool) {
	switch {
	case whole && isDataset(ds):
		_, _ = run("zfs", "destroy", "-r", ds)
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

// put sets them on a dataset: what was set on the live one is, the rest inherited.
// canmount is always set: zfs refuses to inherit it, and left at noauto the dataset
// would not mount at the next array start.
func (s slot) put(ds string) {
	for _, p := range s {
		if p.source == "local" || p.property == "canmount" {
			_, _ = run("zfs", "set", p.property+"="+p.value, ds)
		} else {
			_, _ = run("zfs", "inherit", p.property, ds)
		}
	}
}

// swapZFS puts the dataset in, which is not mounted, in the place of live, which
// becomes out: not mounted, and tagged with rel, what it was. It undoes what it did
// when a step fails. after is what went wrong once they were swapped: not to be undone.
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

// cloneOptions are for a clone that takes a dataset's place: its own settings
// (compression, quota...), unmounted. Mount settings come with the swap, encryption
// ones with the clone.
func cloneOptions(ds string) ([]string, error) {
	options := []string{"-o", "canmount=noauto"}
	not := []string{"mountpoint", "canmount", "keylocation", "keyformat", "pbkdf2iters", "encryption"}
	out, err := run("zfs", "get", "-H", "-p", "-s", "local", "-o", "property,value", "all", ds)
	for _, l := range lines(out) {
		property, value, _ := strings.Cut(l, "\t")
		if !slices.Contains(not, property) && !strings.HasPrefix(property, "snapshot-browser:") {
			options = append(options, "-o", property+"="+value)
		}
	}
	return options, err
}
