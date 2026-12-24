package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// Rolling one back (or forward) to one of its snapshots, and reverting a rollback.
// Destructive mode only.

func mayDestroy() error {
	if !loadSettings().Destructive {
		return errors.New("Turn on Destructive mode first")
	}
	if unraid.Stopping() {
		return errArrayStopping
	}
	return nil
}

func rollback(q *request) (any, error) {
	if err := mayDestroy(); err != nil {
		return nil, err
	}
	called := q.called(q.rel)
	switch {
	case !q.isOne() || q.snap == nil && q.away == nil:
		return nil, errUnknownSnapshot
	case q.item.Recv:
		return nil, errors.New("This is a received copy: use Create here instead")
	case q.item.Prev != "":
		return nil, errors.New("Revert it first")
	}
	if q.item.Mnt != "" {
		const risk = "Rolling back while they run can crash them, and what they write during it can be lost."
		if err := q.busy(string(q.item.Mnt), called, risk, q.rel != ""); err != nil {
			return nil, err
		}
	}
	switch {
	case q.pool.FS == "zfs" && q.rel == "":
		return q.rollRoot()
	case q.pool.FS == "zfs":
		return q.rollDataset()
	case q.rel == "":
		return nil, errors.New("The top level of a btrfs pool cannot be rolled back")
	}

	if inside := q.items.inside(q.rel); len(inside) > 0 {
		return nil, fmt.Errorf("%s has nested subvolumes (%s): a rollback would lose them. Move them out first.", called, strings.Join(inside, ", "))
	}
	// After a rollback the newer ones are ahead of it: going there is a fast forward.
	done, forward := "Rolled back", q.snap != nil && q.snap.Ahead
	if forward {
		done = "Fast-forwarded"
	}
	name, from := q.Get("snap"), ""
	if q.snap != nil {
		from = string(q.snap.Path)
	} else {
		// To a copy on another pool: it is received here first.
		if !q.task {
			return q.asTask("rel", "snap"), nil
		}
		var err error
		if name, err = q.pull(); err != nil {
			return nil, err
		}
		from = snapPath(q.pool.top(), q.rel) + "/" + name
	}
	// A rollback saves what is there now, to fast forward back to. A fast forward does
	// not, once its popup has said so.
	saved, err := q.rollSubvolume(from, !forward || !q.on("forward"))
	if err != nil {
		return nil, err
	}
	return message("%s", strings.TrimSpace(fmt.Sprintf("%s %s to %s. %s", done, called, name, saved))), nil
}

// rollSubvolume makes a writable snapshot of from under a staging name, moves the
// subvolume aside and the new one into its place, then deletes the old one, once
// saved as rollback_<time>. Its snapshots, newer ones included, are kept. Returns what
// to add to the message.
func (q *request) rollSubvolume(from string, save bool) (string, error) {
	live := q.pool.top() + "/" + q.rel
	dir, name := filepath.Split(live)
	drop := func(path string) error {
		_, err := run("btrfs", "subvolume", "delete", path)
		return err
	}
	keep := ""
	if save {
		var err error
		if keep, err = snapDir(q.pool.top(), q.rel, q.pool.top()); err != nil {
			return "", err
		}
	}
	tmp := staging(strings.TrimSuffix(dir, "/"))
	if _, err := run("btrfs", "subvolume", "snapshot", from, tmp); err != nil {
		return "", fmt.Errorf("Rollback failed, nothing changed: %w", err)
	}
	old := dir + "." + name + ".rollback-" + stamp()
	if os.Rename(live, old) != nil {
		_ = drop(tmp)
		return "", fmt.Errorf("Cannot move %s aside", live)
	}
	if os.Rename(tmp, live) != nil {
		back := os.Rename(old, live)
		_ = drop(tmp)
		if back != nil {
			return "", fmt.Errorf("Rollback failed, and the subvolume is still at %s: %w", old, back)
		}
		return "", errors.New("Rollback failed, nothing changed")
	}
	saved := ""
	if save {
		snap := "rollback_" + stamp()
		if _, err := run("btrfs", "subvolume", "snapshot", "-r", old, keep+"/"+snap); err != nil {
			return fmt.Sprintf("The version before could not be saved as a snapshot, so it is still at %s (%v)", old, err), nil
		}
		saved = "The version before is saved as " + snap + "."
	}
	if err := drop(old); err != nil {
		saved = strings.TrimSpace(fmt.Sprintf("%s The old copy could not be deleted: %s (%v)", saved, old, err))
	}
	return saved, nil
}

// newerThan lists the snapshots of an item after one.
func (snaps Snaps) newerThan(name string) Snaps {
	return snaps[slices.IndexFunc(snaps, func(s Snap) bool { return s.Name == name })+1:]
}

// heldOnes are the names of those that are held.
func (snaps Snaps) heldOnes() []string {
	names := []string{}
	for _, s := range snaps {
		if len(s.Holds) > 0 {
			names = append(names, s.Name)
		}
	}
	return names
}

// rollDataset keeps newer snapshots by swapping datasets instead of zfs rollback: a
// clone of the snapshot is promoted (it takes the older snapshots) and takes the
// dataset's name; the dataset is set aside as <name>_rollback_<time>, with its newer
// snapshots, unmounted (so Unraid makes no share of it) and tagged
// snapshot-browser:prev=<rel>. Revert puts it back; deleting it keeps the rollback. One
// at a time: no rollback while there is one set aside.
func (q *request) rollDataset() (any, error) {
	for _, it := range q.items {
		if it.Prev == q.rel {
			return nil, fmt.Errorf("%s is already rolled back. Revert it first, or delete %s to keep it as it is.", q.rel, path.Base(it.Rel))
		}
	}
	// Datasets inside would go with the renamed one.
	if inside := q.items.inside(q.rel); len(inside) > 0 {
		return nil, fmt.Errorf("%s has child datasets (%s): move them out first.", q.rel, strings.Join(inside, ", "))
	}
	ds, snap := q.pool.dataset(q.rel), q.snap.Name
	tmp, out := staging(path.Dir(ds)), ds+"_rollback_"+stamp()
	options, err := cloneOptions(ds)
	if err != nil {
		return nil, err
	}
	argv := append([]string{"zfs", "clone"}, options...)
	if _, err := run(append(argv, ds+"@"+snap, tmp)...); err != nil {
		return nil, err
	}
	if _, err := run("zfs", "promote", tmp); err != nil {
		_, _ = run("zfs", "destroy", tmp)
		return nil, fmt.Errorf("Rollback failed, nothing changed: %w", err)
	}
	after, err := swapZFS(ds, tmp, out, q.rel, q.on("force"))
	if err != nil {
		// Give the snapshots back and drop the clone.
		_, _ = run("zfs", "promote", ds)
		_, _ = run("zfs", "destroy", tmp)
		return nil, err
	}
	if after != nil {
		return nil, after
	}
	with := ""
	if n := len(q.item.Snaps.newerThan(snap)); n > 0 {
		with = " with the " + counted(n, "newer snapshot")
	}
	return message("Rolled back %s to %s. The version before is saved as %s%s.", q.rel, snap, path.Base(out), with), nil
}

// rollRoot: the pool's root dataset can't be renamed, so it uses zfs rollback, which
// destroys the newer snapshots (-r).
func (q *request) rollRoot() (any, error) {
	newer := q.item.Snaps.newerThan(q.snap.Name)
	if held := newer.heldOnes(); len(held) > 0 {
		return nil, fmt.Errorf("Newer snapshots are held: %s. Release them first.", strings.Join(held, ", "))
	}
	argv, gone := []string{"zfs", "rollback"}, ""
	if len(newer) > 0 {
		argv, gone = append(argv, "-r"), " and deleted "+counted(len(newer), "newer snapshot")
	}
	if _, err := run(append(argv, q.pool.Root+"@"+q.snap.Name)...); err != nil {
		return nil, err
	}
	return message("Rolled back %s to %s%s", q.pool.ID, q.snap.Name, gone), nil
}

// revert, on zfs: what a rollback set aside becomes the live dataset again and takes
// its older snapshots back (swapZFS); the one the rollback made then goes, with the
// snapshots taken of it since. They trade names, by way of a staging one.
func revert(q *request) (any, error) {
	if err := mayDestroy(); err != nil {
		return nil, err
	}
	if q.pool.FS != "zfs" || q.item == nil || q.item.Prev == "" {
		return nil, errors.New("Not a dataset from before a rollback")
	}
	rel := q.item.Prev
	now := q.items.get(rel)
	if now == nil || now.Recv {
		return nil, fmt.Errorf("%s is not here to revert", rel)
	}
	if inside := q.items.inside(rel); len(inside) > 0 {
		return nil, fmt.Errorf("%s has child datasets (%s): a revert would lose them. Move them out first.", rel, strings.Join(inside, ", "))
	}
	if now.Mnt != "" {
		const risk = "Reverting while they run can crash them, and what they write during it can be lost."
		if err := q.busy(string(now.Mnt), rel, risk, true); err != nil {
			return nil, err
		}
	}
	live, aside := q.pool.dataset(rel), q.pool.dataset(q.rel)
	if err := canDrop(live, aside, now); err != nil {
		return nil, err
	}
	tmp := staging(path.Dir(aside))
	if _, err := run("zfs", "rename", aside, tmp); err != nil {
		return nil, err
	}
	after, err := swapZFS(live, tmp, aside, rel, q.on("force"))
	if err != nil {
		_, _ = run("zfs", "rename", tmp, aside)
		return nil, err
	}
	if after != nil {
		return nil, after
	}
	left := ""
	if _, err := run("zfs", "destroy", "-r", aside); err != nil {
		left = fmt.Sprintf(" The rolled back version could not be deleted, so it is still there as %s: %v", path.Base(aside), err)
	}
	return message("Reverted %s.%s", rel, left), nil
}

// canDrop stops a revert when the version it deletes could not be: a snapshot taken
// since the rollback is held or has clones. The older ones go back to the one set
// aside, a clone of the one rolled back to.
func canDrop(live, aside string, it *Item) error {
	since := it.Snaps
	origin, _ := zfsGet(aside, "origin")
	if at, ok := strings.CutPrefix(origin, live+"@"); ok {
		since = since.newerThan(at)
	}
	if held := since.heldOnes(); len(held) > 0 {
		return fmt.Errorf("A revert would delete %s's snapshots taken since the rollback, but some are held: %s. Release them first.", it.Rel, strings.Join(held, ", "))
	}
	for _, s := range since {
		if clones := clonesOf(live + "@" + s.Name); clones != "" {
			return fmt.Errorf("A revert would delete %s's snapshot %s, but %s was made from it. Delete that first.", it.Rel, s.Name, clones)
		}
	}
	return nil
}
