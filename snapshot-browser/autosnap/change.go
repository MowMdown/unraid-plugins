package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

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
		return "", errors.New("Bad name")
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
	// btrfs snapshots are subvolumes of their own and stay (Create here brings the
	// subvolume back from them). Only subvolumes inside this one stop it: btrfs won't
	// delete a subvolume holding them.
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

// deleteDataset: zfs snapshots belong to the dataset, so destroying it would take
// them too: they stop it, and so do datasets inside it. What a rollback set aside
// goes with its snapshots (deleting it keeps the rollback), and so does one fetched
// from a remote server.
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
			return nil, errors.New("Bad name")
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

// pull receives a btrfs copy from another pool into this one's .snapshots/<rel>, as
// the changes since a snapshot both have when there is one, and returns its name
// here. It is then a snapshot like the others (and a base for the next replication),
// under its own name, as btrfs receives it: a received copy can't be moved to another
// folder, nor take another name here.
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
	if exists(dir + "/" + c.Name) {
		return "", fmt.Errorf("This pool already has a different snapshot named %s", c.Name)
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
	q.say("Received %s/%s", dir, c.Name)
	return c.Name, nil
}

// replicateNow sends one to another pool, or a pool on a remote server.
func replicateNow(q *request) (any, error) {
	switch {
	case !q.isOne() || q.rel == "":
		return nil, errors.New("Pick a dataset or subvolume, not the pool root")
	case unraid.Stopping():
		return nil, errArrayStopping
	case q.item.Recv:
		return nil, errors.New("This is a received copy; replicate from where it came from")
	// One snapshot picked to be sent (a manual one, say).
	case q.Get("snap") != "" && (q.snap == nil || !q.snap.RO):
		return nil, errors.New("Pick a read-only snapshot")
	}
	// An autosnap it takes is marked with the period of the replication schedule there
	// is for this.
	r := &replication{from: q.pool, rel: q.rel, every: "daily", want: q.Get("snap"), say: q.say}
	schedules := loadSchedules()
	for _, s := range schedules.Repls {
		if s.Pool == q.pool.ID && s.Rel == q.rel && s.Target == q.Get("target") {
			r.every = s.Every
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
