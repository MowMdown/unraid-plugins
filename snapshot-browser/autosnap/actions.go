package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// ======== Create, rename and delete ========

// The buttons that make, rename and delete subvolumes and datasets.

// newRel is the name given to one, relative to the pool. /mnt/<pool>/x, /<pool>/x and
// <pool>/x are taken too.
func (q *request) newRel() (string, error) {
	name := strings.Trim(q.name, "/")
	for _, before := range []string{strings.TrimPrefix(q.pool.top(), "/") + "/", q.pool.ID + "/"} {
		if rel, ok := strings.CutPrefix(name, before); ok {
			name = rel
			break
		}
	}
	if !relRe.MatchString(name) {
		return "", errBadName
	}
	return name, nil
}

// taken says why a name can't be used: a subvolume, or a .snapshots folder.
func (q *request) taken(rel string) error {
	it := q.items.get(rel)
	switch {
	case it == nil:
		return nil
	case it.Orphan:
		return fmt.Errorf("%s/%s already exists", store, rel)
	}
	return fmt.Errorf("%s already exists", rel)
}

func create(q *request) (any, error) {
	rel, err := q.newRel()
	if err != nil {
		return nil, err
	}
	// A new subvolume may take the name of one that is gone: its snapshots become the
	// new one's.
	if it := q.items.get(rel); it != nil && !it.Orphan {
		return nil, q.taken(rel)
	}
	// Left as made it belongs to root, and SMB users can't write to it.
	if q.pool.FS == "zfs" {
		ds := q.pool.dataset(rel)
		if _, err := run("zfs", "create", ds); err != nil {
			return nil, err
		}
		if mounted, _ := zfsGet(ds, "mounted"); mounted == "yes" {
			dir, _ := zfsGet(ds, "mountpoint")
			unraid.LikeShare(dir)
		}
		return ok, nil
	}
	path := q.pool.top() + "/" + rel
	if exists(path) {
		return nil, fmt.Errorf("%s already exists", path)
	}
	if !isDir(path[:strings.LastIndex(path, "/")]) {
		return nil, errors.New("Parent folder does not exist")
	}
	if _, err := run("btrfs", "subvolume", "create", path); err != nil {
		return nil, err
	}
	unraid.LikeShare(path)
	return ok, nil
}

var errUnknownItem = errors.New("Unknown item")

func rename(q *request) (any, error) {
	if !q.isOne() || q.rel == "" {
		return nil, errUnknownItem
	}
	rel, err := q.newRel()
	if err == nil {
		err = q.taken(rel)
	}
	if err != nil {
		return nil, err
	}
	if q.pool.FS == "zfs" {
		_, err := run("zfs", "rename", q.pool.dataset(q.rel), q.pool.dataset(rel))
		return ok, err
	}
	top := q.pool.top()
	if exists(top + "/" + rel) {
		return nil, fmt.Errorf("%s/%s already exists", top, rel)
	}
	if os.Rename(top+"/"+q.rel, top+"/"+rel) != nil {
		return nil, errors.New("Rename failed")
	}
	// Its snapshots stay with it.
	if isDir(snapPath(top, q.rel)) {
		if i := strings.LastIndex(rel, "/"); i > 0 {
			if _, err := snapDir(top, rel[:i], top); err != nil {
				return nil, err
			}
		}
		if err := os.Rename(snapPath(top, q.rel), snapPath(top, rel)); err != nil {
			return nil, fmt.Errorf("Renamed, but its snapshots are still in %s: %w", snapPath(top, q.rel), err)
		}
	}
	return ok, nil
}

// inside lists the subvolumes or datasets in rel, at any depth.
func (items Items) inside(rel string) []string {
	list := []string{}
	for _, it := range items {
		if it.Rel != "" && within(it.Rel, rel) && !it.Orphan {
			list = append(list, it.Rel)
		}
	}
	return list
}

func deleteItem(q *request) (any, error) {
	if !q.isOne() || q.rel == "" {
		return nil, errUnknownItem
	}
	if q.pool.FS == "zfs" {
		return ok, q.deleteDataset()
	}
	// btrfs snapshots are subvolumes of their own and stay. Only subvolumes inside this one stop it.
	path := q.pool.top() + "/" + q.rel
	inside := q.items.inside(q.rel)
	for _, it := range q.items {
		for _, s := range it.Snaps {
			if strings.HasPrefix(string(s.Path), path+"/") {
				inside = append(inside, q.called(it.Rel)+"@"+s.Name)
			}
		}
	}
	if len(inside) > 0 {
		return nil, fmt.Errorf("%s holds other subvolumes or snapshots (%s): move or delete them first.", q.rel, strings.Join(inside, ", "))
	}
	if _, err := run("btrfs", "subvolume", "delete", path); err != nil {
		return nil, err
	}
	tidy(q.pool.top(), q.rel)
	return ok, nil
}

// deleteFolder deletes a plain folder with all that is in it, as a task unless it is empty.
func deleteFolder(q *request) (any, error) {
	if err := mayDestroy(); err != nil {
		return nil, err
	}
	folder, _, err := q.plainFolder()
	if err != nil {
		return nil, err
	}
	if !q.task {
		risk := "What uses it loses its files. Stop them first to be safe."
		if err := q.warn(q.name+" is in use", q.pool.using(folder, true), risk); err != nil {
			return nil, err
		}
		if os.Remove(folder) == nil { // only an empty one
			return ok, nil
		}
		return q.asTask("rel", "name"), nil
	}
	q.say("Deleting %s", folder)
	// Never into another subvolume, dataset or mount, even one made since the check.
	if err := q.stream("rm", "-rf", "--one-file-system", "--", folder); err != nil {
		return nil, fmt.Errorf("%s is not deleted, or only in part: %w", folder, err)
	}
	return message("Deleted %s", folder), nil
}

// plainFolder is the folder name in the item, checked: nothing else is mounted or kept in it.
func (q *request) plainFolder() (folder, rel string, err error) {
	switch {
	case !q.isOne() || q.item.Recv || q.item.Mnt == "":
		return "", "", errors.New("Unknown " + q.pool.kind())
	case unraid.Stopping():
		return "", "", errArrayStopping
	case q.name == "" || strings.Contains(q.name, "/") || q.name[0] == '.':
		return "", "", errors.New("Bad folder name")
	}
	in := string(q.item.Mnt)
	folder, rel = in+"/"+q.name, q.name
	if q.rel != "" {
		rel = q.rel + "/" + q.name
	}
	st, err := os.Lstat(folder)
	if err != nil || !st.IsDir() || q.items.get(rel) != nil || kinds(in)[folder] != "" {
		return "", "", fmt.Errorf("%s is not a plain folder", folder)
	}
	inside, err := q.pool.nested(folder, q.item)
	if err == nil && len(inside) > 0 {
		err = fmt.Errorf("%s holds other mounts, subvolumes or datasets (%s): move them out first.",
			folder, strings.Join(inside[:min(5, len(inside))], ", "))
	}
	return folder, rel, err
}

// deleteDataset is stopped by snapshots and datasets inside: destroying it would take them too.
// What a rollback set aside, or one fetched from a remote server, goes with its snapshots.
func (q *request) deleteDataset() error {
	ds, aside := q.pool.dataset(q.rel), q.item.Prev != "" || q.item.Fetched != ""
	if len(q.item.Snaps) > 0 && !aside {
		return fmt.Errorf("%s contains snapshots: delete them first", q.rel)
	}
	if inside := q.items.inside(q.rel); len(inside) > 0 {
		return fmt.Errorf("%s contains %s: delete or move it first", q.rel, inside[0])
	}
	if !aside {
		_, err := run("zfs", "destroy", ds)
		return err
	}
	for _, s := range q.item.Snaps {
		if slices.ContainsFunc(s.Holds, func(tag string) bool { return sentTo(tag) == "" }) {
			return fmt.Errorf("%s@%s is held: release it first", q.rel, s.Name)
		}
	}
	// One that was restored from is what that is a clone of. zfs would suggest -R,
	// which destroys the clone too.
	for _, s := range q.item.Snaps {
		if clones := clonesOf(ds + "@" + s.Name); clones != "" {
			made := strings.ReplaceAll(strings.ReplaceAll(clones, q.pool.Root+"/", ""), ",", ", ")
			return fmt.Errorf("%s can't be deleted: %s was made from it and still needs it", q.rel, made)
		}
	}
	releaseSent(ds, "")
	_, err := run("zfs", "destroy", "-r", ds)
	return err
}

// clonesOf are the datasets made from a snapshot, comma separated.
func clonesOf(snap string) string {
	clones, _ := zfsGet(snap, "clones")
	return strings.TrimPrefix(clones, "-")
}

// countSizes turns on space accounting only (no limits); btrfs then counts the pool.
func countSizes(q *request) (any, error) {
	if q.pool.FS != "btrfs" {
		return nil, errors.New("Only btrfs pools use quotas for sizes")
	}
	_, err := run("btrfs", "quota", "enable", q.pool.top())
	return ok, err
}

// createHere makes a writable one of a snapshot of a received (or deleted) subvolume
// or dataset. The snapshots are left alone, so replication into them keeps working.
func createHere(q *request) (any, error) {
	if q.item == nil || !q.item.Recv {
		if q.pool.FS == "zfs" {
			return nil, errors.New("Not a received dataset")
		}
		return nil, errors.New("Not a received or deleted subvolume")
	}
	if q.snap == nil && q.away == nil {
		return nil, errUnknownSnapshot
	}
	if q.pool.FS == "zfs" {
		rel := strings.Trim(q.name, "/")
		if !relRe.MatchString(rel) {
			return nil, errBadName
		}
		if err := q.taken(rel); err != nil {
			return nil, err
		}
		if err := q.pool.makeWritable(q.pool.dataset(q.rel)+"@"+q.snap.Name, rel); err != nil {
			return nil, err
		}
		return message("Created %s from %s", q.pool.dataset(rel), q.snap.Name), nil
	}
	top := q.pool.top()
	path := top + "/" + q.rel
	// Making the subvolume around it left an empty folder in its place.
	_ = syscall.Rmdir(path)
	if exists(path) {
		return nil, fmt.Errorf("%s already exists", path)
	}
	// From a copy on another pool it is received first, which can take a while.
	if q.away != nil && !q.task {
		return q.asTask("rel", "snap"), nil
	}
	from := top + "/" + store
	if serverOf(q.item.From) != "" {
		from = ""
	}
	if err := parents(top, q.rel, from); err != nil {
		return nil, err
	}
	snap, back := q.Get("snap"), ""
	if q.away != nil {
		var err error
		if snap, err = q.pull(); err != nil {
			return nil, err
		}
		back = " (copied back from " + q.away.Pool + ")"
	}
	if err := snapInto(snapPath(top, q.rel)+"/"+snap, path); err != nil {
		return nil, err
	}
	return message("Created %s from %s%s", path, snap, back), nil
}

// pull receives a btrfs copy from another pool into .snapshots/<rel>, incrementally if it can,
// and returns its name here. btrfs can't rename or move a received copy.
func (q *request) pull() (string, error) {
	c := q.away
	dir, err := snapDir(q.pool.top(), q.rel, q.pool.top())
	if err != nil {
		return "", err
	}
	if err := markShared(q.items, q.pool, q.pools); err != nil {
		return "", err
	}
	parent, gap := "", int64(-1)
	for _, s := range q.item.Snaps {
		there := s.As[c.Pool]
		if there == c.Name {
			q.say("Using %s/%s, this pool's copy of %s", dir, s.Name, c.Name)
			return s.Name, nil
		}
		if there == "" {
			continue
		}
		// When each was taken, as the other pool dates them: copies here were created
		// when they arrived, so a batch of them would look equally close.
		taken := s.Taken
		if k := q.item.Away.get(there + "@" + c.Pool); k != nil {
			taken = k.Created
		}
		if d := max(taken-c.Created, c.Created-taken); gap < 0 || d < gap {
			gap, parent = d, there
		}
	}
	own := unbased(c.Name)
	if exists(dir + "/" + own) {
		return "", fmt.Errorf("This pool already has a different snapshot named %s", own)
	}
	send, how := []string{"btrfs", "send", "-q"}, "full copy"
	if parent != "" {
		folder := strings.TrimSuffix(string(c.Path), "/"+c.Name)
		send, how = append(send, "-p", folder+"/"+parent), "changes since "+parent
	}
	q.say("Receiving %s from %s (%s)...", c.Name, c.Pool, how)
	lock, err := receiving()
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if err := receiveBtrfs(append(send, string(c.Path)), dir, c.Name); err != nil {
		return "", fmt.Errorf("Could not receive %s from %s: %w", c.Name, c.Pool, err)
	}
	q.say("Received %s/%s", dir, own)
	return own, nil
}

// replicateNow sends one to another pool, or a pool on a remote server.
func replicateNow(q *request) (any, error) {
	picked := q.Get("snap") != ""
	switch {
	case q.item == nil || q.rel == "":
		return nil, errors.New("Pick a dataset or subvolume, not the pool root")
	case unraid.Stopping():
		return nil, errArrayStopping
	// Any snapshot can be sent, also a received one or one whose subvolume is gone.
	case picked && (q.snap == nil || !q.snap.RO):
		return nil, errors.New("Pick a read-only snapshot")
	// Without one it takes a new one, and the next receive into a copy would fail on that.
	case !picked && (q.item.Recv || !q.isOne()):
		return nil, errors.New("This is a received copy: pick one of its snapshots to send")
	}
	// An autosnap it takes is marked with the period of the replication schedule there
	// is for this.
	r := &replication{from: q.pool, rel: q.rel, every: "daily", want: q.Get("snap"), noHold: q.item.Recv && serverOf(q.item.From) != "", say: q.say}
	schedules := loadSchedules()
	if !q.item.Recv {
		r.same = sameName(schedules.Repls, q.pool.ID, q.rel, q.Get("target"))
	}
	for _, s := range schedules.Repls {
		if s.Pool == q.pool.ID && s.Rel == q.rel && s.Target == q.Get("target") {
			r.every = s.period()
		}
	}
	var err error
	if r.to, err = findTarget(q.Get("target"), q.pool, q.pools); err != nil {
		return nil, err
	}
	if !q.task {
		return q.asTask("rel", "target", "snap"), nil
	}
	if _, err := r.run(); err != nil {
		return nil, err
	}
	// The others hold or mark the base themselves.
	if to, ok := r.to.(*here); ok && q.pool.FS == "zfs" && !q.item.Recv {
		items, err := q.pool.list()
		if err == nil {
			err = markShared(items, q.pool, []Pool{to.Pool})
		}
		if err == nil {
			err = q.pool.holdBase(items, q.rel, to.ID)
		}
		if err != nil {
			q.say("Could not hold the base: %v", err)
		}
	}
	what := q.rel
	if r.want != "" {
		what += "@" + r.want
	}
	return message("Replicated %s to %s", what, r.to.name()), nil
}

// findTarget is a pool here by its name, or remote:<server>:<its pool>.
func findTarget(name string, from Pool, pools []Pool) (target, error) {
	if m := remoteRe.FindStringSubmatch(name); m != nil {
		s := loadRemotes().sendTo(m[1])
		if s == nil {
			return nil, fmt.Errorf("no remote server %s (Remote tab)", m[1])
		}
		if !poolRe.MatchString(m[2]) {
			return nil, fmt.Errorf("Pick a pool on %s", m[1])
		}
		return &there{SendTo: s, pool: m[2]}, nil
	}
	p, ok := findPool(pools, name)
	switch {
	case !ok:
		return nil, fmt.Errorf("%s not mounted", name)
	case p.FS != from.FS || p.ID == from.ID:
		return nil, fmt.Errorf("%s is not a %s pool to send to", name, from.FS)
	}
	return &here{Pool: p}, nil
}

// ======== Rollback and revert ========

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
		use := "Import Subvolume"
		if q.pool.FS == "zfs" {
			use = "Clone Dataset"
		}
		return nil, fmt.Errorf("This is a received copy: use %s instead", use)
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

// rollSubvolume swaps a writable snapshot of from into the subvolume's place and deletes the old
// one, saved first as rollback_<time> with save. Returns what to add to the message.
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

// rollDataset swaps in a promoted clone, not zfs rollback, so newer snapshots are kept. The old
// one is set aside as <name>_rollback_<time>, tagged snapshot-browser:prev=<rel>, for Revert.
func (q *request) rollDataset() (any, error) {
	if err := q.items.notRolledBack(q.rel); err != nil {
		return nil, err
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

// notRolledBack: Revert only ever goes one back.
func (items Items) notRolledBack(rel string) error {
	for _, it := range items {
		if it.Prev == rel {
			return fmt.Errorf("%s is already rolled back. Revert it first, or delete %s to keep it as it is.", rel, path.Base(it.Rel))
		}
	}
	return nil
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

// revert, on zfs: what a rollback set aside becomes live again, with its older snapshots
// (swapZFS). The one the rollback made goes, with the snapshots taken of it since.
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

// canDrop stops a revert when the version it deletes can't be: a snapshot taken since the
// rollback is held or has clones.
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

// ======== Convert ========

// Converting a folder into a subvolume (cp --reflink) or dataset (cp) of the same name. The
// folder is kept as .<name>.old-<time> until the user deletes it.

var zfsNameRe = regexp.MustCompile(`^[A-Za-z0-9_.: -]+$`)

func convert(q *request) (any, error) {
	kind, name := q.pool.kind(), q.name
	folder, rel, err := q.plainFolder()
	if err != nil {
		return nil, err
	}
	if q.pool.FS == "zfs" && !zfsNameRe.MatchString(name) {
		return nil, errors.New("zfs names take only letters, digits and _ . : - or space: rename the folder first")
	}
	in := string(q.item.Mnt)
	if !q.task {
		list, risk := q.convertRisks(folder)
		if err := q.warn("Before converting "+name, list, risk); err != nil {
			return nil, err
		}
		return q.asTask("rel", "name"), nil
	}

	old := in + "/." + name + ".old-" + stamp()
	q.say("Converting %s into a %s", folder, kind)
	q.say("Checked: a plain folder, nothing mounted inside, %s is free", old)
	if err := q.roomFor(folder); err != nil {
		return nil, err
	}
	// The new one is made under a staging name; undo deletes it again.
	made := staging(in)
	tmp, remove := made, []string{"btrfs", "subvolume", "delete", made}
	if q.pool.FS == "zfs" {
		made = q.pool.dataset(q.rel) + "/" + path.Base(made)
		remove = []string{"zfs", "destroy", "-r", made}
		_, err := run("zfs", "create", made)
		if mounted, _ := zfsGet(made, "mounted"); err == nil && mounted != "yes" {
			err = errors.New("The new dataset is not mounted, nothing changed")
		}
		if err != nil {
			_, _ = run(remove...) // it can be there, only not mounted
			return nil, err
		}
		tmp, _ = zfsGet(made, "mountpoint")
	} else {
		if _, err := run("btrfs", "subvolume", "create", tmp); err != nil {
			return nil, err
		}
		// Copy-on-write off: only the same can share its data.
		if said, _ := run("lsattr", "-d", folder); strings.Contains(strings.SplitN(said, " ", 2)[0], "C") {
			_, _ = run("chattr", "+C", tmp)
		}
	}
	q.say("Created %s %s", kind, made)
	undo := func(why error) (any, error) {
		q.say("Undoing: deleting %s", made)
		_, _ = run(remove...)
		return nil, why
	}
	reflink := "--reflink=auto"
	if q.pool.FS == "btrfs" {
		reflink = "--reflink=always"
	}
	err = q.copyInto(folder, tmp, reflink)
	if err != nil && q.pool.FS == "btrfs" && told.Err() == nil {
		// Files with copy-on-write on and off: a real copy of what can't be shared.
		q.say("%v", err)
		q.say("btrfs can't share all of its data, so it is copied")
		if fits, err := q.fits(folder, freeSpace(q.pool.top())-1<<30); err != nil {
			return undo(err)
		} else if !fits {
			return undo(errors.New("Not enough free space, nothing changed"))
		}
		err = q.copyInto(folder, tmp, "--reflink=auto")
	}
	if told.Err() != nil {
		return undo(errAborted)
	}
	if err != nil {
		q.say("%v", err)
		return undo(errors.New("Copy failed, nothing changed"))
	}
	q.say("Setting owner and permissions from %s", folder)
	if err := like(tmp, folder); err != nil {
		return undo(fmt.Errorf("Cannot set owner and permissions, nothing changed: %w", err))
	}
	q.say("Renaming %s to %s", folder, old)
	if os.Rename(folder, old) != nil {
		return undo(fmt.Errorf("Cannot rename %s, nothing changed", folder))
	}
	q.say("Putting the new %s in its place", kind)
	if q.pool.FS == "zfs" {
		_, err = run("zfs", "rename", made, q.pool.dataset(rel))
	} else {
		err = os.Rename(tmp, folder)
	}
	if err != nil {
		q.say("Undoing: renaming %s back to %s", old, folder)
		if back := os.Rename(old, folder); back != nil {
			return undo(fmt.Errorf("Convert failed, and the folder is still at %s: %w", old, err))
		}
		return undo(fmt.Errorf("Convert failed, nothing changed: %w", err))
	}
	return message("Converted %s. The old folder is kept as %s: delete it when you are happy.", name, path.Base(old)), nil
}

// convertRisks: what the user should know first, and may go past.
func (q *request) convertRisks(folder string) (list []string, risk string) {
	list = q.pool.using(folder, true)
	if len(list) > 0 {
		risk = "Stop what uses it first: it keeps using the old folder. "
	}
	if n := outsideLinks(folder); n > 0 {
		has := " have"
		if n == 1 {
			has = " has"
		}
		list = append(list, counted(n, "file")+has+" hardlinks outside it")
		risk += "Those links become separate copies, and new ones (Sonarr, Radarr) fall back to copying, so it uses more space."
	}
	return list, strings.TrimSpace(risk)
}

// roomFor measures a folder, which can take a while.
func (q *request) roomFor(folder string) error {
	if q.pool.FS == "btrfs" {
		q.say("Space: reflink copy, no extra space needed")
		return nil
	}
	if q.pool.clonesBlocks() {
		q.say("Space: block cloning is on, no extra space needed")
		return nil
	}
	fits, err := q.fits(folder, available(q.pool.dataset(q.rel)))
	if err == nil && !fits {
		err = errors.New("Not enough free space, nothing changed")
	}
	return err
}

// fits: a real copy of a folder takes no more than free.
func (q *request) fits(folder string, free int64) (bool, error) {
	q.say("Space: measuring %s...", folder)
	out, err := output(long("du", "-sxB1", folder))
	if told.Err() != nil {
		return false, errAborted
	}
	needs, _, _ := strings.Cut(out, "\t")
	n, e := strconv.ParseInt(needs, 10, 64)
	if e != nil {
		return false, fmt.Errorf("Cannot measure %s, nothing changed: %w", folder, errors.Join(err, e))
	}
	return q.room(n, free), nil
}

func (q *request) room(needs, free int64) bool {
	unit, name := 1e9, "GB"
	if q.pool.FS == "zfs" { // as the table shows them
		unit, name = 1<<30, "GiB"
	}
	q.say("Space: needs %.1f %s, %.1f %s free", float64(needs)/unit, name, float64(free)/unit, name)
	return needs <= free
}

// clonesBlocks: zfs block cloning works on this pool, so copies take no space.
func (p Pool) clonesBlocks() bool {
	out, _ := run("zpool", "get", "-H", "-o", "value", "feature@block_cloning", p.Root)
	on, _ := os.ReadFile("/sys/module/zfs/parameters/zfs_bclone_enabled")
	feature := strings.TrimSpace(out)
	return (feature == "enabled" || feature == "active") && strings.TrimSpace(string(on)) == "1"
}

// copyInto copies what is in a folder into another. It counts the lines of cp -v for a progress
// bar: sending every name to the task window would stall the page.
func (q *request) copyInto(folder, to, reflink string) error {
	q.say("Counting files in %s...", folder)
	total := max(1, countFiles(folder))
	if told.Err() != nil {
		return errAborted
	}
	q.say("Copying %d files and folders from %s/ to %s/", total, folder, to)
	start := time.Now()
	cmd := long("cp", "-av", reflink, folder+"/.", to+"/")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	wait, err := begin(cmd)
	if err != nil {
		return err
	}
	done, drawn := 0, time.Time{}
	for r := bufio.NewReader(out); ; {
		line, err := r.ReadString('\n')
		if strings.Contains(line, " -> ") {
			done++
			if time.Since(drawn) >= time.Second/2 {
				drawn = time.Now()
				fmt.Print(progress(done, total) + "\r")
			}
		}
		if err != nil {
			if err != io.EOF {
				_ = out.Close()
			}
			break
		}
	}
	if err := wait(); err != nil {
		fmt.Println()
		return err
	}
	fmt.Println(progress(total, total))
	copied := countFiles(to)
	if told.Err() != nil {
		return errAborted
	}
	q.say("Copied %d files and folders in %ds", copied, int(time.Since(start).Seconds()))
	return nil
}

func countFiles(dir string) int {
	n := 0
	walkHere(dir, func(string, *syscall.Stat_t) { n++ })
	return n
}

func progress(n, total int) string {
	n = min(n, total)
	percent := n * 100 / total
	full := percent * 40 / 100
	return fmt.Sprintf("[%s%s] %3d%%  %d/%d", strings.Repeat("#", full), strings.Repeat(".", 40-full), percent, n, total)
}

// ======== What is in use ========

// What uses a subvolume, dataset or folder, looked up before a rollback, revert or
// convert touches it.

// busy warns when something uses a path. The user may go on.
func (q *request) busy(path, called, risk string, moves bool) error {
	if q.task || q.on("force") {
		return nil
	}
	return q.warn(called+" is in use", q.pool.using(path, moves), risk+" Stop them first to be safe.")
}

// using lists the open files, containers and VMs that use a path, on its own filesystem only.
// moves: it gets unmounted or renamed, so containers that bind a folder above it count too.
func (p Pool) using(path string, moves bool) []string {
	var here syscall.Stat_t
	list := []string{}
	if syscall.Stat(path, &here) != nil {
		return list
	}
	inside := func(file string) bool {
		var st syscall.Stat_t
		return (file == path || strings.HasPrefix(file, path+"/")) && syscall.Stat(file, &st) == nil && st.Dev == here.Dev
	}
	if names := openFiles(inside); len(names) > 0 {
		list = append(list, "Open files: "+strings.Join(names, ", "))
	}
	names, vms := []string{}, []string{}
	for _, c := range containers() {
		if slices.ContainsFunc(c.mounts, func(m mount) bool {
			source := unraid.OnThis(p.ID, m.source)
			loses := moves && strings.HasPrefix(path, source+"/") && strings.HasPrefix(source, p.top()) &&
				!strings.Contains(m.propagation, "slave") && !strings.Contains(m.propagation, "shared")
			return inside(source) || loses
		}) {
			names = append(names, c.name)
		}
	}
	out, _ := run("virsh", "list", "--name")
	for _, vm := range lines(out) {
		vm = strings.TrimSpace(vm)
		if vm == "" {
			continue
		}
		disks, _ := run("virsh", "domblklist", vm)
		for _, l := range lines(disks) {
			_, file, _ := strings.Cut(strings.TrimSpace(l), " ")
			if file = strings.TrimSpace(file); strings.HasPrefix(file, "/") && inside(unraid.OnThis(p.ID, file)) {
				vms = append(vms, vm)
				break
			}
		}
	}
	if len(names) > 0 {
		list = append(list, "Containers: "+strings.Join(names, ", "))
	}
	if len(vms) > 0 {
		list = append(list, "VMs: "+strings.Join(vms, ", "))
	}
	return list
}

// openFiles names the processes with an open file or working folder that is inside.
func openFiles(inside func(file string) bool) []string {
	names := []string{}
	procs, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range procs {
		if dir == "/proc/"+strconv.Itoa(os.Getpid()) {
			continue
		}
		open, _ := filepath.Glob(dir + "/fd/*")
		if slices.ContainsFunc(append(open, dir+"/cwd"), func(link string) bool {
			file, err := os.Readlink(link)
			return err == nil && inside(file)
		}) {
			name, _ := os.ReadFile(dir + "/comm")
			if s := strings.TrimSpace(string(name)); !slices.Contains(names, s) {
				names = append(names, s)
			}
		}
	}
	return names
}

type container struct {
	name   string
	mounts []mount
}

type mount struct{ source, propagation string }

// containers lists the running ones.
func containers() []container {
	out, err := run("docker", "ps", "-q")
	ids := lines(out)
	if err != nil || len(ids) == 0 {
		return nil
	}
	const format = "{{.Name}}{{range .Mounts}}|{{.Source}}>{{.Propagation}}{{end}}"
	// It fails when one has just stopped, and still lists the others.
	out, _ = run(append([]string{"docker", "inspect", "--format", format}, ids...)...)
	list := []container{}
	for _, l := range lines(out) {
		f := strings.Split(l, "|")
		c := container{name: strings.TrimPrefix(f[0], "/")}
		for _, m := range f[1:] {
			source, propagation, _ := strings.Cut(m, ">")
			c.mounts = append(c.mounts, mount{source, propagation})
		}
		list = append(list, c)
	}
	return list
}

// nested lists what is mounted, or is a subvolume or dataset, inside a folder of an
// item.
func (p Pool) nested(dir string, it *Item) ([]string, error) {
	list := []string{}
	add := func(path string) {
		if strings.HasPrefix(path, dir+"/") && !slices.Contains(list, path) {
			list = append(list, path)
		}
	}
	mounts, _ := os.ReadFile("/proc/self/mountinfo")
	for _, l := range lines(string(mounts)) {
		if f := strings.Split(l, " "); len(f) > 4 {
			add(unescape(f[4]))
		}
	}
	if p.FS == "btrfs" {
		_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() && path != dir && isSubvolume(path) {
				add(path)
				return filepath.SkipDir
			}
			return nil
		})
		return list, nil
	}
	// Those not mounted count too.
	out, err := run("zfs", "list", "-H", "-o", "mountpoint", "-r", p.dataset(it.Rel))
	for _, mnt := range lines(out) {
		add(mnt)
	}
	return list, err
}

// outsideLinks counts the files in a folder with hardlinks outside it: those links
// can't cross into a new subvolume or dataset, so they become copies.
func outsideLinks(dir string) int {
	type file struct{ links, inside uint64 }
	files := map[uint64]*file{}
	walkHere(dir, func(_ string, st *syscall.Stat_t) {
		if st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Nlink < 2 {
			return
		}
		if files[st.Ino] == nil {
			files[st.Ino] = &file{links: uint64(st.Nlink)}
		}
		files[st.Ino].inside++
	})
	n := 0
	for _, f := range files {
		if f.inside < f.links {
			n++
		}
	}
	return n
}

// walkHere goes through all that is in a folder, on the folder's own filesystem, as
// find -xdev does, until this program is told to stop.
func walkHere(dir string, do func(path string, st *syscall.Stat_t)) {
	var top syscall.Stat_t
	if syscall.Lstat(dir, &top) != nil {
		return
	}
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if told.Err() != nil {
			return filepath.SkipAll
		}
		var st syscall.Stat_t
		if err != nil || path == dir || syscall.Lstat(path, &st) != nil {
			return nil
		}
		do(path, &st)
		if d.IsDir() && st.Dev != top.Dev {
			return filepath.SkipDir
		}
		return nil
	})
}
