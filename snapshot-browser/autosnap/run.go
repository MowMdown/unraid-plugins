package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// A run: for each snapshot schedule that is on, takes the autosnaps that are
// due and deletes the ones past their counts.

const logMax = 2 << 20 // bytes, then the log starts over

type runner struct {
	dry   bool   // say what would be done, change nothing
	only  string // one schedule now (pool/name), even one that is off
	quiet bool   // no output but the log

	now      time.Time
	pools    []Pool
	jobs     []Job
	settings Settings
	bases    map[string]askedBases // on remote servers, by pool
	stop     atomic.Bool           // got a signal
}

type askedBases struct {
	at    time.Time
	bases map[string][]string
	err   error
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
		fmt.Print(line)
	}
}

// stopping: the array is, or the plugin is being removed (SIGTERM).
func (r *runner) stopping() bool {
	return r.stop.Load() || unraid.Stopping()
}

// goOn is asked before each step, so a run stops between two, never in one.
func (r *runner) goOn() error {
	if r.stopping() {
		return errors.New("stopping, not finished")
	}
	return nil
}

// run returns the exit code.
func (r *runner) run() int {
	if st, err := os.Stat(unraid.Log); !r.dry && err == nil && st.Size() > logMax {
		_ = os.Rename(unraid.Log, unraid.Log+".1")
	}
	// One run at a time. Replication (scripts/autorepl) waits for this lock too.
	lock, err := os.OpenFile(unraid.Lock, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil || syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		r.say("another autosnap run is still going; skipping")
		return 0
	}
	defer lock.Close()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		for range signals {
			r.stop.Store(true)
		}
	}()
	if r.stopping() {
		r.say("the array is stopping; skipping")
		return 0
	}

	schedules, err := loadSchedules()
	if err != nil {
		r.say("ERROR %v", err)
		return 1
	}
	r.now, r.pools, r.jobs, r.settings = time.Now(), mountedPools(), schedules.Jobs, loadSettings()
	r.bases = map[string]askedBases{}
	found, failed := false, false
	for _, j := range r.jobs {
		name := label(j.Pool, j.Rel)
		if r.only == "" && !j.Enabled || r.only != "" && r.only != name {
			continue
		}
		found = true
		pool, mounted := findPool(r.pools, j.Pool)
		// Left to sanoid: the schedule is kept, for when it isn't any more.
		if mounted && r.settings.bySanoid(pool) {
			if r.only != "" {
				r.say("%s: sanoid takes the snapshots of %s", name, j.Pool)
				failed = true
			}
			continue
		}
		if r.stopping() {
			r.say("stopping: %s and the rest skipped", name)
			break
		}
		err := errors.New("pool not mounted")
		if mounted {
			err = r.job(j, pool, name)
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
func (r *runner) job(j Job, p Pool, name string) error {
	// A quiet one leaves the pool alone while any of its disks sleep.
	if j.Quiet && r.only == "" {
		disks := p.sleeping()
		said := asleepBefore("snap:"+name, len(disks) > 0)
		if len(disks) > 0 {
			if !said {
				r.say("%s: skipped while %s sleeps (quiet)", name, strings.Join(disks, ", "))
			}
			return nil
		}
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
	periods := due(j.Keep, it.Snaps, r.now)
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
		if err := r.take(p, todo, snap, name); err != nil {
			return err
		}
	}
	if len(periods) > 0 && !r.dry {
		if items, err = p.list(); err != nil {
			return err
		}
	}

	pruned, err := r.prune(j, p, items, rels, name)
	if err != nil {
		return err
	}
	if !r.quiet || len(periods) > 0 || pruned > 0 {
		r.say("%s: ok, %d taken, %d pruned", name, len(periods), pruned)
	}
	return nil
}

// take makes the snapshot snap of each of rels: on zfs all at once, as zfs
// snapshot -r does, but without received copies.
func (r *runner) take(p Pool, rels []string, snap, name string) error {
	if err := r.goOn(); err != nil || len(rels) == 0 {
		return err
	}
	if p.FS == "zfs" {
		argv := []string{"zfs", "snapshot"}
		for _, rel := range rels {
			argv = append(argv, p.dataset(rel)+"@"+snap)
		}
		_, err := run(argv...)
		return err
	}
	for _, rel := range rels {
		if err := r.goOn(); err != nil {
			return err
		}
		dir, err := snapDir(p.top(), rel)
		if err != nil {
			return err
		}
		if _, err := run("btrfs", "subvolume", "snapshot", "-r", label(p.top(), rel), dir+"/"+snap); err != nil {
			r.say("%s: take %s of %s: %v", name, snap, label(p.ID, rel), err)
		}
	}
	return nil
}

type target struct{ rel, snap string }

// prune deletes what has expired of each of rels, and returns how many went.
// It never deletes a held snapshot or a replication base.
func (r *runner) prune(j Job, p Pool, items Items, rels []string, name string) (int, error) {
	list := func() (gone []target) {
		for _, rel := range rels {
			if it := items.get(rel); it != nil {
				for _, snap := range expired(j.Keep, it.Snaps, false) {
					gone = append(gone, target{rel, snap})
				}
			}
		}
		return gone
	}
	markShared(items, p, r.pools)
	if len(list()) == 0 {
		return 0, nil
	}
	// Remote servers are only asked when there is something to delete.
	bases, err := r.askBases(p)
	if err != nil {
		return 0, fmt.Errorf("nothing pruned, as the replication bases on remote servers are not known: %w", err)
	}
	for rel, names := range bases {
		if it := items.get(rel); it != nil {
			for i := range it.Snaps {
				s := &it.Snaps[i]
				s.held = s.held || slices.Contains(names, s.Name)
			}
		}
	}
	pruned := 0
	for _, t := range list() {
		of := label(p.ID, t.rel)
		if of == name {
			r.say("%s: prune %s", name, t.snap)
		} else {
			r.say("%s: prune %s @ %s", name, of, t.snap)
		}
		if !r.dry {
			if err := r.goOn(); err != nil {
				return pruned, err
			}
			if err := p.delete(t); err != nil {
				r.say("%s: prune %s: %v", name, t.snap, err)
				continue
			}
		}
		pruned++
	}
	return pruned, nil
}

func (p Pool) delete(t target) error {
	argv := []string{"zfs", "destroy", p.dataset(t.rel) + "@" + t.snap}
	if p.FS == "btrfs" {
		argv = []string{"btrfs", "subvolume", "delete", snapPath(p.top(), t.rel) + "/" + t.snap}
	}
	_, err := run(argv...)
	return err
}

// askBases asks for a pool's bases on remote servers once a minute at most, for
// all the schedules on it.
func (r *runner) askBases(p Pool) (map[string][]string, error) {
	asked, ok := r.bases[p.ID]
	if !ok || time.Since(asked.at) >= time.Minute {
		bases, err := remoteBases(p)
		asked = askedBases{time.Now(), bases, err}
		r.bases[p.ID] = asked
	}
	return asked.bases, asked.err
}

func snapPath(top, rel string) string {
	if rel == "" {
		rel = ".root"
	}
	return top + "/" + store + "/" + rel
}

// snapDir makes the folder for the snapshots of rel on a btrfs pool. Each
// folder it makes takes the owner and mode of the matching live one.
func snapDir(top, rel string) (string, error) {
	dir, like := top+"/"+store, top
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		// A subvolume, so snapshots of the top level leave it out.
		if _, err := run("btrfs", "subvolume", "create", dir); err != nil {
			return "", err
		}
	}
	parts := []string{".root"}
	if rel != "" {
		parts = strings.Split(rel, "/")
	}
	for _, part := range parts {
		dir = filepath.Join(dir, part)
		if rel != "" {
			like = filepath.Join(like, part)
		}
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			continue
		}
		if err := os.Mkdir(dir, 0o755); err != nil {
			return "", fmt.Errorf("Cannot create %s", dir)
		}
		var st syscall.Stat_t
		if syscall.Stat(like, &st) == nil {
			_ = syscall.Chown(dir, int(st.Uid), int(st.Gid))
			_ = syscall.Chmod(dir, st.Mode&0o7777)
		}
	}
	return dir, nil
}

// asleepBefore remembers which schedules were skipped for sleeping disks, so
// the log says so once per sleep and not at every check: true when key was
// noted already. asleep false forgets it.
func asleepBefore(key string, asleep bool) bool {
	raw, _ := os.ReadFile(unraid.Asleep)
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
	_ = os.WriteFile(unraid.Asleep, []byte(strings.Join(noted, "\n")), 0o644)
	return before
}
