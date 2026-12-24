package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// A run: for each snapshot schedule that is on, takes the autosnaps that are
// due and deletes the ones past their counts.

const logMax = 2 << 20 // bytes, then the log starts over

// runner is one run, by cron or by hand: of the snapshot schedules here, of the
// replications (autorepl.go) or of sanoid (sanoid.go).
type runner struct {
	dry   bool      // say what would be done, change nothing
	only  string    // one schedule now, even one that is off
	quiet bool      // no output but the log
	out   io.Writer // where the output goes

	now      time.Time
	jobs     []Job
	settings Settings
}

func (r *runner) say(format string, args ...any) {
	line := time.Now().Format("2006-01-02 15:04:05 ") + fmt.Sprintf(format, args...) + "\n"
	if !r.dry {
		if f, err := os.OpenFile(unraid.Log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			_, _ = f.WriteString(line)
			_ = f.Close()
		}
	}
	if !r.quiet {
		_, _ = io.WriteString(r.out, line)
	}
}

// start takes the lock of a kind of run, of which there is one at a time. It says
// so when another is going, and returns false.
func (r *runner) start(lock, busy string) (done func(), ok bool) {
	f, err := lockFile(lock, syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		r.say("%s", busy)
		return nil, false
	}
	if stopping() {
		r.say("the array is stopping; skipping")
		_ = f.Close()
		return nil, false
	}
	return func() { _ = f.Close() }, true
}

// waitFor waits until no run has a lock: false when told to stop first.
func (r *runner) waitFor(lock, busy string) bool {
	for said := false; ; said = true {
		f, err := lockFile(lock, syscall.LOCK_SH|syscall.LOCK_NB)
		if err == nil {
			_ = f.Close()
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return true
		}
		if stopping() {
			r.say("stopping; skipping")
			return false
		}
		if !said {
			r.say("%s", busy)
		}
		time.Sleep(time.Second)
	}
}

// snapshots does the snapshot schedules that are on, and returns the exit code.
func (r *runner) snapshots() int {
	if st, err := os.Stat(unraid.Log); !r.dry && err == nil && st.Size() > logMax {
		_ = os.Rename(unraid.Log, unraid.Log+".1")
	}
	done, ok := r.start("autosnap", "another autosnap run is still going; skipping")
	if !ok {
		return 0
	}
	defer done()
	schedules := loadSchedules()
	pools := mountedPools()
	r.now, r.jobs, r.settings = time.Now(), schedules.Jobs, loadSettings()
	found, failed := false, false
	for _, j := range r.jobs {
		name := label(j.Pool, j.Rel)
		if r.only == "" && !j.Enabled || r.only != "" && r.only != name {
			continue
		}
		found = true
		pool, mounted := findPool(pools, j.Pool)
		// Left to sanoid: the schedule is kept, for when it isn't any more.
		if mounted && r.settings.bySanoid(pool) {
			if r.only != "" {
				r.say("%s: sanoid takes the snapshots of %s", name, j.Pool)
				failed = true
			}
			continue
		}
		if stopping() {
			r.say("stopping: %s and the rest skipped", name)
			break
		}
		err := errors.New("pool not mounted")
		if mounted {
			err = r.job(j, pool, pools, name)
		}
		if err != nil {
			r.say("%s: ERROR %v", name, err)
			failed = true
		}
	}
	if r.only != "" && !found {
		r.say("no schedule %s", r.only)
		return 1
	}
	if failed {
		return 1
	}
	return 0
}

// job does one schedule.
func (r *runner) job(j Job, p Pool, pools []Pool, name string) error {
	if j.Quiet && r.asleep("snap:"+name, name, p) {
		return nil
	}
	items, err := p.list()
	if err != nil {
		return err
	}
	it := items.get(j.Rel)
	if it == nil || it.Recv {
		return errors.New("no such " + p.kind())
	}
	rels := covered(items, j, r.jobs, r.settings)

	// What is due on the one named is taken of all of them, under one name.
	periods, missed := due(j.Keep, it.Snaps, r.now), 0
	for _, period := range periods {
		snap := autosnapName(r.now, period, p.FS)
		todo := slices.DeleteFunc(slices.Clone(rels), func(rel string) bool {
			return slices.ContainsFunc(items.get(rel).Snaps, func(s Snap) bool { return s.Name == snap })
		})
		if len(todo) > 1 {
			r.say("%s: take %s (%d %ss)", name, snap, len(todo), p.kind())
		} else {
			r.say("%s: take %s", name, snap)
		}
		if r.dry {
			// Counts as taken for the pruning below.
			for _, rel := range todo {
				one := items.get(rel)
				one.Snaps = append(one.Snaps, Snap{Name: snap, Taken: r.now.Unix()})
			}
			continue
		}
		n, err := r.take(p, todo, snap, name)
		if err != nil {
			return err
		}
		missed += n
	}
	if len(periods) > 0 && !r.dry {
		if items, err = p.list(); err != nil {
			return err
		}
	}

	pruned, err := r.prune(p, pools, items, rels, name, func(snaps Snaps) []string { return expired(j.Keep, snaps, false) })
	if err != nil {
		return err
	}
	if missed > 0 {
		return fmt.Errorf("%s could not be taken", counted(missed, "snapshot"))
	}
	if !r.quiet || len(periods) > 0 || pruned > 0 {
		r.say("%s: ok, %d taken, %d pruned", name, len(periods), pruned)
	}
	return nil
}

// take makes the snapshot snap of each of rels: on zfs all at once, as zfs
// snapshot -r does, but without received copies. On btrfs the others go on when one
// fails: it returns how many did.
func (r *runner) take(p Pool, rels []string, snap, name string) (missed int, err error) {
	if err := goOn(); err != nil || len(rels) == 0 {
		return 0, err
	}
	if p.FS == "zfs" {
		argv := []string{"zfs", "snapshot"}
		for _, rel := range rels {
			argv = append(argv, p.dataset(rel)+"@"+snap)
		}
		_, err := run(argv...)
		return 0, err
	}
	for _, rel := range rels {
		if err := goOn(); err != nil {
			return missed, err
		}
		if err := p.snapshot(rel, snap, true); err != nil {
			r.say("%s: take %s of %s: %v", name, snap, label(p.ID, rel), err)
			missed++
		}
	}
	return missed, nil
}

// prune deletes the snapshots of each of rels that expired names, and returns how
// many went. expired gets them marked: those held and the replication bases are not
// to be named.
func (r *runner) prune(p Pool, pools []Pool, items Items, rels []string, name string, expired func(Snaps) []string) (int, error) {
	type one struct{ rel, snap string }
	list := func() (gone []one) {
		for _, rel := range rels {
			if it := items.get(rel); it != nil {
				for _, snap := range expired(it.Snaps) {
					gone = append(gone, one{rel, snap})
				}
			}
		}
		return gone
	}
	if err := markShared(items, p, pools); err != nil {
		return 0, fmt.Errorf("nothing pruned: %w", err)
	}
	if len(list()) == 0 {
		return 0, nil
	}
	// Remote servers are only asked when there is something to delete. One that is
	// off never holds this up: zfs holds the last autosnap sent there, and btrfs
	// sends a full copy when the base is gone.
	askCopies("prune").markBases(items, p)
	pruned := 0
	for _, gone := range list() {
		of := label(p.ID, gone.rel)
		if of == name {
			r.say("%s: prune %s", name, gone.snap)
		} else {
			r.say("%s: prune %s @ %s", name, of, gone.snap)
		}
		if !r.dry {
			if err := goOn(); err != nil {
				return pruned, err
			}
			if err := p.delete(gone.rel, gone.snap); err != nil {
				r.say("%s: prune %s: %v", name, gone.snap, err)
				continue
			}
		}
		pruned++
	}
	return pruned, nil
}

// asleep: a quiet schedule leaves its pools alone while any of their disks sleep, but
// not one that is run by hand. key names it, so that the log says so once per sleep and
// not at every check.
func (r *runner) asleep(key, name string, pools ...Pool) bool {
	if r.only != "" {
		return false
	}
	disks := []string{}
	for _, p := range pools {
		disks = append(disks, p.sleeping()...)
	}
	slices.Sort(disks)
	disks = slices.Compact(disks)
	if said := asleepBefore(key, len(disks) > 0); len(disks) > 0 && !said {
		r.say("%s: skipped while %s sleeps (quiet)", name, strings.Join(disks, ", "))
	}
	return len(disks) > 0
}

var asleepFile = unraid.Run("asleep")

// asleepBefore remembers which were skipped for sleeping disks: true when key was noted
// already. asleep false forgets it.
func asleepBefore(key string, asleep bool) bool {
	raw, _ := os.ReadFile(asleepFile)
	noted := lines(string(raw))
	before := slices.Contains(noted, key)
	if asleep == before {
		return before
	}
	if asleep {
		noted = append(noted, key)
	} else {
		noted = slices.DeleteFunc(noted, func(n string) bool { return n == key })
	}
	_ = os.WriteFile(asleepFile, []byte(strings.Join(noted, "\n")), 0o644)
	return before
}

// ---- By hand ----

// The buttons for snapshots: take, rename, hold, release and delete.

var errUnknownSnapshot = errors.New("Unknown snapshot")

func takeOne(q *request) (any, error) { return q.takeSnapshots([]string{q.rel}) }

func takeMany(q *request) (any, error) {
	var rels []string
	if q.read("rels", &rels) != nil || len(rels) == 0 {
		return nil, errors.New("Nothing selected")
	}
	return q.takeSnapshots(rels)
}

type someFailed struct {
	OK     bool     `json:"ok"`
	Failed []string `json:"failed"`
	Count  *int     `json:"count,omitempty"` // how many were taken
}

// takeSnapshots takes one of each, all with the same name and options. recursive
// also takes everything inside. zfs takes them all in one step; btrfs one by one, as
// it has no recursive snapshot. Failures are reported and the rest still go.
func (q *request) takeSnapshots(rels []string) (any, error) {
	name := q.name
	if name == "" {
		name = "manual_" + stamp()
	}
	if !snapRe.MatchString(name) {
		return nil, errors.New("Bad snapshot name")
	}
	failed, todo := []string{}, []*Item{}
	add := func(it *Item) {
		if !slices.Contains(todo, it) {
			todo = append(todo, it)
		}
	}
	for _, rel := range rels {
		it := q.items.get(rel)
		if why := it.noSnapshot(); why != "" {
			failed = append(failed, q.called(rel)+": "+why)
			continue
		}
		add(it)
		for _, in := range q.items {
			if q.on("recursive") && within(in.Rel, rel) && in.noSnapshot() == "" {
				add(in)
			}
		}
	}
	taken, atOnce := 0, []string{}
	for _, it := range todo {
		called := q.called(it.Rel)
		if it.Snaps.get(name) != nil {
			failed = append(failed, called+": "+name+" already exists")
			continue
		}
		if q.pool.FS == "zfs" {
			atOnce = append(atOnce, q.pool.dataset(it.Rel)+"@"+name)
			continue
		}
		if err := q.pool.snapshot(it.Rel, name, q.on("readonly")); err != nil {
			failed = append(failed, called+": "+err.Error())
			continue
		}
		taken++
	}
	if len(atOnce) > 0 {
		if _, err := run(append([]string{"zfs", "snapshot"}, atOnce...)...); err != nil {
			failed = append(failed, err.Error())
		} else {
			taken += len(atOnce)
		}
	}
	if q.cmd == "snapshot" && len(failed) > 0 && len(todo) <= 1 {
		return nil, errors.New(strings.Join(failed, "\n"))
	}
	return someFailed{true, failed, &taken}, nil
}

// noSnapshot says why none is taken of one by hand, "" when it can be: a received
// copy would stop taking what is sent to it.
func (it *Item) noSnapshot() string {
	switch {
	case it == nil || it.Rel == store:
		return "unknown item"
	case it.Prev != "":
		return "set aside by a rollback, not snapshotted"
	case it.Recv:
		return "received copy, not snapshotted"
	}
	return ""
}

// snapshot takes one. On btrfs that of the top level leaves out the subvolumes in it;
// zfs ones are always read-only.
func (p Pool) snapshot(rel, name string, readonly bool) error {
	if p.FS == "zfs" {
		_, err := run("zfs", "snapshot", p.dataset(rel)+"@"+name)
		return err
	}
	dir, err := snapDir(p.top(), rel, p.top())
	if err != nil {
		return err
	}
	argv := []string{"btrfs", "subvolume", "snapshot"}
	if readonly {
		argv = append(argv, "-r")
	}
	_, err = run(append(argv, label(p.top(), rel), dir+"/"+name)...)
	return err
}

func (p Pool) delete(rel, snap string) error {
	argv := []string{"zfs", "destroy", p.dataset(rel) + "@" + snap}
	if p.FS == "btrfs" {
		argv = []string{"btrfs", "subvolume", "delete", snapPath(p.top(), rel) + "/" + snap}
	}
	_, err := run(argv...)
	return err
}

func renameSnap(q *request) (any, error) {
	switch {
	case q.snap == nil:
		return nil, errUnknownSnapshot
	case !snapRe.MatchString(q.name):
		return nil, errors.New("Bad snapshot name")
	// On btrfs the name is the hold, so another would end it unnoticed.
	case q.pool.FS == "btrfs" && heldRe.MatchString(q.snap.Name) && !heldRe.MatchString(q.name):
		return nil, errors.New("This snapshot is held: release it first")
	}
	return ok, q.renameSnapTo(q.name)
}

func (q *request) renameSnapTo(name string) error {
	if q.item.Snaps.get(name) != nil {
		return fmt.Errorf("%s already exists", name)
	}
	if q.pool.FS == "zfs" {
		ds := q.pool.dataset(q.rel)
		_, err := run("zfs", "rename", ds+"@"+q.snap.Name, ds+"@"+name)
		return err
	}
	path := string(q.snap.Path)
	if os.Rename(path, filepath.Dir(path)+"/"+name) != nil {
		return errors.New("Rename failed")
	}
	return nil
}

func holdSnap(q *request) (any, error) {
	if q.snap == nil {
		return nil, errUnknownSnapshot
	}
	if q.pool.FS == "zfs" {
		_, err := run("zfs", "hold", manualHold, q.pool.dataset(q.rel)+"@"+q.snap.Name)
		return ok, err
	}
	if heldRe.MatchString(q.snap.Name) {
		return nil, fmt.Errorf("%s is already held", q.snap.Name)
	}
	return ok, q.renameSnapTo(heldName(q.snap.Name))
}

// releaseSnap removes, on zfs, every hold, whoever put it there (the page names them
// first), but the replications': those go with releasesent.
func releaseSnap(q *request) (any, error) {
	if q.snap == nil {
		return nil, errUnknownSnapshot
	}
	if q.pool.FS == "btrfs" {
		if q.cmd == "releasesent" {
			return nil, errors.New("Only zfs has holds for replication")
		}
		if !heldRe.MatchString(q.snap.Name) {
			return nil, fmt.Errorf("%s is not held", q.snap.Name)
		}
		return ok, q.renameSnapTo(ownName(q.snap.Name))
	}
	for _, tag := range q.snap.Holds {
		if (sentTo(tag) != "") == (q.cmd == "releasesent") {
			if _, err := run("zfs", "release", tag, q.pool.dataset(q.rel)+"@"+q.snap.Name); err != nil {
				return nil, err
			}
		}
	}
	return ok, nil
}

func deleteSnap(q *request) (any, error) {
	if q.snap == nil {
		return nil, errUnknownSnapshot
	}
	if len(q.snap.Holds) > 0 {
		return nil, errors.New("This snapshot is " + heldWhy(q.snap.Holds))
	}
	if err := q.pool.delete(q.rel, q.snap.Name); err != nil {
		return nil, err
	}
	if q.item.Orphan && len(q.item.Snaps) == 1 {
		tidy(q.pool.top(), q.rel)
	}
	return ok, nil
}

// deleteSnaps deletes many: failures are reported and the rest still go.
func deleteSnaps(q *request) (any, error) {
	var list []struct{ Rel, Snap string }
	if q.read("list", &list) != nil || len(list) == 0 {
		return nil, errors.New("Nothing selected")
	}
	failed := []string{}
	for _, one := range list {
		rel, snap := one.Rel, one.Snap
		why, it := "unknown snapshot", q.items.get(rel)
		if it != nil {
			if s := it.Snaps.get(snap); s != nil {
				why = ""
				if len(s.Holds) > 0 {
					why = heldWhy(s.Holds)
				} else if err := q.pool.delete(rel, snap); err != nil {
					why = err.Error()
				}
			}
		}
		if why != "" {
			failed = append(failed, q.called(rel)+" @ "+snap+": "+why)
			continue
		}
		it.Snaps = slices.DeleteFunc(it.Snaps, func(s Snap) bool { return s.Name == snap })
	}
	for _, it := range q.items {
		if it.Orphan && len(it.Snaps) == 0 {
			tidy(q.pool.top(), it.Rel)
		}
	}
	return someFailed{OK: true, Failed: failed}, nil
}
