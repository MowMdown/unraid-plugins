package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// Scheduled replication: for each schedule that is due (nothing sent to the target since
// its period started) it sends what is new, then prunes:
//
//	target  its received autosnaps: with mirror those the source no longer has, with a
//	        policy those past its counts
//	source  its autosnaps of this period but the base, when it has no snapshot schedule.
//	        One that is off counts as having one: turning it off must never delete
//	        anything
//
// A replication base is never pruned on either end. Snapshots go first: cron starts this
// once those are done, and it waits for a run still going. Its own lock, so that a long
// send never holds up the scheduled snapshots; a run still going makes the next one skip.

var (
	replState   = unraid.Run("autorepl.json")
	replRunning = unraid.Run("autorepl.running") // the key of the one going on
)

// replResult is the last of a schedule, for the Schedules tab.
type replResult struct {
	Time int64  `json:"time"`
	OK   bool   `json:"ok"`
	Msg  string `json:"msg"`
	Secs int64  `json:"secs"`
	Upto int64  `json:"upto,omitempty"` // when the newest snapshot sent was taken
}

func loadResults() map[string]*replResult {
	results := map[string]*replResult{}
	raw, _ := os.ReadFile(replState)
	_ = json.Unmarshal(raw, &results)
	return results
}

// key names a replication schedule: pool/rel>target.
func (r Repl) key() string { return label(r.Pool, r.Rel) + ">" + r.Target }

// errNotNow: nothing to do now.
var errNotNow = errors.New("not due")

// replicate does the replications that are due, or the one that is named.
func (r *runner) replicate() int {
	done, ok := r.start("autorepl", "a replication run is still going; skipping")
	if !ok {
		return 0
	}
	defer done()
	if !r.waitFor("autosnap", "waiting for the snapshot run to finish") || !r.waitFor("autosanoid", "waiting for sanoid to finish") {
		return 0
	}
	schedules, err := loadSchedules()
	if err != nil {
		r.say("ERROR %v", err)
		return 1
	}
	r.now, r.jobs, r.settings = time.Now(), schedules.Jobs, loadSettings()
	results, code, found := loadResults(), 0, false
	defer os.Remove(replRunning)
	for _, s := range schedules.Repls {
		key := s.key()
		if r.only == "" && !s.Enabled || r.only != "" && r.only != key {
			continue
		}
		found = true
		name := label(s.Pool, s.Rel) + " -> " + s.Target
		if m := remoteRe.FindStringSubmatch(s.Target); m != nil {
			name = label(s.Pool, s.Rel) + " -> " + m[1] + "/" + m[2]
		}
		if stopping() {
			r.say("stopping: %s and the rest skipped", name)
			break
		}
		_ = os.WriteFile(replRunning, []byte(key), 0o644)
		begun, last := time.Now(), results[key]
		if last == nil {
			last = &replResult{}
		}
		one := &scheduled{runner: r, Repl: s, called: name, last: last}
		one.policy, one.hasPolicy = schedules.Policies.get(s.Dst)
		msg, err := one.run()
		if errors.Is(err, errNotNow) {
			continue
		}
		if err != nil {
			msg, code = err.Error(), 1
			r.say("%s: ERROR %s", name, msg)
		} else {
			r.say("%s: ok, %s", name, msg)
		}
		if r.dry {
			continue
		}
		last.Time, last.OK, last.Msg, last.Secs = time.Now().Unix(), err == nil, msg, int64(time.Since(begun).Seconds())
		results[key] = last
		_ = writeJSON(replState, results)
	}
	if r.only != "" && !found {
		r.say("no replication %s", r.only)
		return 1
	}
	return code
}

// scheduled is one of them, being done.
type scheduled struct {
	*runner
	Repl
	called    string // for the log
	last      *replResult
	policy    Keep // what the target keeps, unless it mirrors the source
	hasPolicy bool

	from   Pool
	pools  []Pool
	remote *there // the target, on a remote server
	here   *here  // or here
}

// run says what it did.
func (s *scheduled) run() (string, error) {
	var ok bool
	s.pools = mountedPools()
	if s.from, ok = findPool(s.pools, s.Pool); !ok {
		return "", fmt.Errorf("%s not mounted", s.Pool)
	}
	to, err := findTarget(s.Target, s.from, s.pools)
	if err != nil {
		return "", err
	}
	quiet := []Pool{s.from}
	switch to := to.(type) {
	case *there: // only the disks here can be seen
		if s.remote = to; to.Offers.fs(to.pool) != s.from.FS {
			return "", fmt.Errorf("%s is not a %s pool offered by %s (test it on the Remote tab)", to.name(), s.from.FS, to.Name)
		}
	case *here:
		s.here, quiet = to, append(quiet, to.Pool)
	}
	if s.Quiet && s.asleep("repl:"+s.key(), s.called, quiet...) {
		return "", errNotNow
	}
	items, err := s.list()
	if err != nil {
		return "", err
	}
	it := items.get(s.Rel)
	if it == nil || it.Recv {
		return "", errors.New("no such " + s.from.kind())
	}
	rels := []string{s.Rel}
	for _, in := range items { // each is sent on its own
		if s.Recursive && within(in.Rel, s.Rel) && !in.leftOut(s.settings) {
			rels = append(rels, in.Rel)
		}
	}
	// Before what is due: sanoid must not prune the base between two sends.
	s.holdBases(items, rels)
	if s.only == "" {
		due, err := s.due(it.Snaps)
		if err != nil {
			return "", err
		}
		if !due {
			return "", errNotNow
		}
	}
	if s.Dst != "mirror" && !s.hasPolicy {
		s.say("%s: policy %s is gone; target not pruned", s.called, s.Dst)
	}
	sent, pruned, wrong := 0, 0, []string{}
	for _, rel := range rels {
		if err := goOn(); err != nil {
			return "", err
		}
		s.say("%s: replicate %s", s.called, label(s.Pool, rel))
		n, m, err := s.one(rel)
		sent, pruned = sent+n, pruned+m
		if errors.Is(err, errStopping) {
			return "", err
		}
		if err != nil {
			s.say("%s: %s: %v", s.called, label(s.Pool, rel), err)
			if !slices.Contains(wrong, err.Error()) {
				wrong = append(wrong, err.Error())
			}
		}
	}
	if sent > 0 {
		if items, err := s.list(); err == nil {
			s.holdBases(items, rels)
		}
	}
	if len(wrong) > 0 {
		return "", errors.New(strings.Join(wrong, "; "))
	}
	if s.dry {
		return counted(len(rels), s.from.kind()) + " to replicate", nil
	}
	return fmt.Sprintf("%d sent, %d pruned", sent, pruned), nil
}

// list lists the source, with what other pools here have too.
func (s *scheduled) list() (Items, error) {
	items, err := s.from.list()
	if err == nil && s.here != nil {
		markShared(items, s.from, []Pool{s.here.Pool})
	}
	return items, err
}

// one sends and prunes one subvolume or dataset.
func (s *scheduled) one(rel string) (sent, pruned int, err error) {
	if !s.dry {
		if sent, err = s.send(rel); err != nil {
			return sent, 0, err
		}
	}
	// Also with sanoid: a schedule saved here still keeps the autosnaps it took, which are
	// named like the ones a replication takes.
	if jobFor(s.jobs, s.Pool, rel) == nil {
		if pruned, err = s.pruneSource(rel); err != nil {
			return sent, pruned, err
		}
	}
	if s.Dst != "mirror" && !s.hasPolicy {
		return sent, pruned, nil
	}
	n := 0
	if s.remote != nil {
		n, err = s.pruneRemote(rel)
	} else {
		n, err = s.pruneTarget(rel)
	}
	return sent, pruned + n, err
}

func (s *scheduled) send(rel string) (int, error) {
	of := ""
	if rel != s.Rel {
		of = label(s.Pool, rel) + " @ "
	}
	r := &replication{from: s.from, rel: rel, every: s.Every, say: func(format string, args ...any) {
		// The log has a line for each one sent, and what was passed over.
		if strings.HasPrefix(format, "  skipped") {
			s.say("%s: %s%s", s.called, of, strings.TrimSpace(fmt.Sprintf(format, args...)))
		}
	}}
	if s.remote != nil {
		r.to = &there{SendTo: s.remote.SendTo, pool: s.remote.pool}
	} else {
		r.to = &here{Pool: s.here.Pool}
	}
	r.did = func(snap string) { s.say("%s: sent %s%s", s.called, of, snap) }
	sent, err := r.run()
	askAgain()
	if rel == s.Rel && len(sent) > 0 {
		last := Snap{Name: sent[len(sent)-1]}
		if items, err := s.from.list(); err == nil && items.get(rel) != nil {
			if now := items.get(rel).Snaps.get(last.Name); now != nil {
				last = *now
			}
		}
		if _, taken, ok := last.autosnap(); ok {
			s.last.Upto = taken
		}
	}
	return len(sent), err
}

// due: the newest snapshot both ends have is from before this period.
func (s *scheduled) due(snaps Snaps) (bool, error) {
	since := periodStart(s.Every, s.now)
	both := []string{}
	if s.remote != nil {
		// Not asked again once a run sent it one this period.
		if s.last.Upto >= since {
			return false, nil
		}
		theirs, err := s.remote.copiesOn(s.remote.pool, s.Rel)
		if err != nil {
			return false, err
		}
		for _, p := range sharedWith(snaps, theirs) {
			both = append(both, p.here)
		}
	}
	for _, one := range snaps {
		if s.here != nil && len(one.Peers) == 0 || s.remote != nil && !slices.Contains(both, one.Name) {
			continue
		}
		taken := one.Created
		if _, t, ok := one.autosnap(); ok {
			taken = t
		}
		if taken >= since {
			return false, nil
		}
	}
	return true, nil
}

// holdBases holds what the next sends to a pool here build on, when sanoid prunes the source.
func (s *scheduled) holdBases(items Items, rels []string) {
	if s.dry || s.here == nil || !s.settings.bySanoid(s.from) {
		return
	}
	for _, rel := range rels {
		if err := s.from.holdBase(items, rel, s.here.ID); err != nil {
			s.say("%s: cannot hold the base of %s: %v", s.called, label(s.Pool, rel), err)
		}
	}
}

func (s *scheduled) pruneSource(rel string) (int, error) {
	items, err := s.from.list()
	if err != nil {
		return 0, err
	}
	// Sanoid prunes all that are named as its own, a replication's too.
	short := s.settings.bySanoid(s.from)
	return s.runner.prune(s.from, s.pools, items, []string{rel}, s.called, func(snaps Snaps) []string {
		of := []Snap{}
		for _, one := range snaps {
			if period, _, _ := one.autosnap(); period == s.Every && (!short || shortRe.MatchString(one.Name)) {
				of = append(of, one)
			}
		}
		return expired(Keep{}, of, false)
	})
}

// mirrored lists the autosnaps among copies that the source no longer has. Nothing goes
// unless one of them is still there: the source could not be read otherwise.
func mirrored(copies []Snap, still func(s Snap) bool) []string {
	gone, any := []string{}, false
	for _, c := range copies {
		if still(c) {
			any = true
		} else if _, _, ok := c.autosnap(); ok && !c.held && len(c.Base) == 0 {
			gone = append(gone, c.Name)
		}
	}
	if !any {
		return nil
	}
	return gone
}

// pruneTarget is for another pool here.
func (s *scheduled) pruneTarget(rel string) (int, error) {
	items, err := s.here.list()
	if err != nil {
		return 0, err
	}
	return s.runner.prune(s.here.Pool, s.pools, items, []string{rel}, s.called, func(snaps Snaps) []string {
		copies := []Snap{}
		for _, one := range snaps {
			if one.Recv {
				one.Recv = false // expired passes those by
				copies = append(copies, one)
			}
		}
		if s.hasPolicy {
			return expired(s.policy, copies, false)
		}
		return mirrored(copies, func(one Snap) bool { return slices.Contains(one.Peers, s.Pool) })
	})
}

// pruneRemote is for one on a remote server, by what that answers. The newest copy there is
// the base, which it refuses to delete too.
func (s *scheduled) pruneRemote(rel string) (int, error) {
	items, err := s.from.list()
	if err != nil {
		return 0, err
	}
	theirs, err := s.remote.copiesOn(s.remote.pool, rel)
	if err != nil || len(theirs) == 0 || items.get(rel) == nil {
		return 0, err
	}
	copies, both := []Snap{}, sharedWith(items.get(rel).Snaps, theirs)
	for i, k := range theirs {
		copies = append(copies, Snap{Name: k.name, held: i == len(theirs)-1})
	}
	gone := []string{}
	if s.hasPolicy {
		// Its answer has no times: a zfs one is in the order they were taken.
		gone = expired(s.policy, copies, s.from.FS == "zfs")
	} else {
		gone = mirrored(copies, func(c Snap) bool {
			return slices.ContainsFunc(both, func(p pair) bool { return p.there == c.Name })
		})
	}
	pruned := 0
	for _, snap := range gone {
		s.say("%s: prune %s:%s @ %s", s.called, s.remote.name(), rel, snap)
		if !s.dry {
			if err := goOn(); err != nil {
				return pruned, err
			}
			if err := s.remote.ask(&object{}, "delete", s.remote.pool, rel, snap); err != nil {
				s.say("%s: prune %s: %v", s.called, snap, err)
				continue
			}
		}
		pruned++
	}
	return pruned, nil
}
