package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// ======== Policies ========

// The rules of a policy: the periods it counts, how autosnaps are named by them, and
// which are due or past the counts. Nothing here runs a command or reads a file.

// periods are the kinds of autosnap, in the order they are taken.
var periods = []string{"frequent", "hourly", "daily", "weekly", "monthly", "yearly"}

// Keep is how many snapshots of each period a policy keeps.
type Keep struct {
	Frequent int `json:"frequent"`
	Hourly   int `json:"hourly"`
	Daily    int `json:"daily"`
	Weekly   int `json:"weekly"`
	Monthly  int `json:"monthly"`
	Yearly   int `json:"yearly"`
	Newest   int `json:"newest"` // never pruned, of any period
}

func (k *Keep) count(period string) *int {
	switch period {
	case "frequent":
		return &k.Frequent
	case "hourly":
		return &k.Hourly
	case "daily":
		return &k.Daily
	case "weekly":
		return &k.Weekly
	case "monthly":
		return &k.Monthly
	}
	return &k.Yearly
}

// stampRe matches the time in a snapshot name: YYYYMMDD-HHMMSS (btrfs, and
// zfs in older versions), or sanoid's YYYY-MM-DD_HH:MM:SS (dashes too).
const stampRe = `(\d{8}-\d{6}|\d{4}-\d\d-\d\d_\d\d[-:]\d\d[-:]\d\d)`

var (
	autosnapRe = regexp.MustCompile(`^autosnap_` + stampRe + `_([a-z]+)$`)
	namedRe    = regexp.MustCompile(`^(?:autosnap|manual|rollback)_` + stampRe + `(?:_[a-z]+)?$`)
	notDigits  = regexp.MustCompile(`\D`)
)

// stampTime reads a stamp, which is in local time.
func stampTime(s string) (int64, bool) {
	t, err := time.ParseInLocation("20060102150405", notDigits.ReplaceAllString(s, ""), time.Local)
	return t.Unix(), err == nil
}

// autosnap gives an autosnap's period and time, ok false for any other snapshot. Names are btrfs's
// short ones or sanoid's; for sanoid's the time zfs recorded counts, as it may name in UTC.
func (s Snap) autosnap() (period string, taken int64, ok bool) {
	m := autosnapRe.FindStringSubmatch(unbased(s.Name)) // a base counts as the autosnap it is
	if m == nil {
		return "", 0, false
	}
	for _, p := range periods {
		if m[2] == p || m[2] == p[:1] || m[2] == "frequently" && p == "frequent" {
			period = p
		}
	}
	taken, ok = stampTime(m[1])
	if m[1][4] == '-' && s.Taken != 0 {
		taken, ok = s.Taken, true
	}
	return period, taken, ok && period != ""
}

// autosnapName names one taken at t.
func autosnapName(t time.Time, period, fs string) string {
	if fs == "zfs" {
		if period == "frequent" {
			period = "frequently"
		}
		return "autosnap_" + t.Format("2006-01-02_15:04:05") + "_" + period
	}
	return "autosnap_" + t.Format("20060102-150405") + "_" + period[:1]
}

// namedTime is when a snapshot was taken by its name, for the names this
// plugin gives, held or not.
func namedTime(name string) (int64, bool) {
	if m := namedRe.FindStringSubmatch(ownName(name)); m != nil {
		return stampTime(m[1])
	}
	return 0, false
}

// periodStart is when the period holding t began. Weeks start on Sunday. Frequent is every time
// the Policy Engine timer comes.
func periodStart(period string, t time.Time) int64 {
	y, m, d := t.Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, t.Location())
	switch period {
	case "frequent":
		return cronLast(cmp.Or(loadSettings().SanoidCron, sanoidCron), t)
	case "hourly":
		return time.Date(y, m, d, t.Hour(), 0, 0, 0, t.Location()).Unix()
	case "weekly":
		return time.Date(y, m, d-int(t.Weekday()), 0, 0, 0, 0, t.Location()).Unix()
	case "monthly":
		return time.Date(y, m, 1, 0, 0, 0, 0, t.Location()).Unix()
	case "yearly":
		return time.Date(y, 1, 1, 0, 0, 0, 0, t.Location()).Unix()
	}
	return day.Unix()
}

// due lists the periods that need a snapshot now: ones that are kept, with
// none taken since the period began. One held since counts as taken.
func due(keep Keep, snaps []Snap, now time.Time) []string {
	newest := map[string]int64{}
	for _, s := range snaps {
		s.Name = ownName(s.Name)
		if p, t, ok := s.autosnap(); ok && t > newest[p] {
			newest[p] = t
		}
	}
	list := []string{}
	for _, p := range periods {
		if *keep.count(p) > 0 && newest[p] < periodStart(p, now) {
			list = append(list, p)
		}
	}
	return list
}

// expired lists the autosnaps past each period's count, oldest first. Received ones are skipped;
// held ones, bases and the newest it always keeps count but are never listed. inOrder: snaps are oldest first already.
func expired(keep Keep, snaps []Snap, inOrder bool) []string {
	type aged struct {
		Snap
		taken int64
	}
	by, all := map[string][]aged{}, []aged{}
	for i, s := range snaps {
		if p, t, ok := s.autosnap(); ok && !s.Recv {
			if inOrder {
				t = int64(i)
			}
			by[p] = append(by[p], aged{s, t})
			all = append(all, aged{s, t})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].taken > all[j].taken })
	stays := map[string]bool{}
	for _, s := range all[:min(len(all), max(0, keep.Newest))] {
		stays[s.Name] = true
	}
	gone := []aged{}
	for _, p := range periods {
		of := by[p]
		sort.SliceStable(of, func(i, j int) bool { return of[i].taken > of[j].taken })
		for i, s := range of {
			if i >= *keep.count(p) && !stays[s.Name] && !s.held && len(s.Base) == 0 {
				gone = append(gone, s)
			}
		}
	}
	sort.SliceStable(gone, func(i, j int) bool { return gone[i].taken < gone[j].taken })
	names := []string{}
	for _, s := range gone {
		names = append(names, s.Name)
	}
	return names
}

// policy is what a page shows of the one an item goes by. Off when its schedule is.
type policy struct {
	Name  string `json:"name"`
	Keep  Keep   `json:"keep"`
	Off   bool   `json:"off"`
	Prune *bool  `json:"prune,omitempty"` // by sanoid: whether it prunes, as it can only take them
	By    string `json:"by,omitempty"`
}

func policyFor(jobs []Job, pool, rel string) *policy {
	if j := jobFor(jobs, pool, rel); j != nil {
		return &policy{Name: j.Policy, Keep: j.Keep, Off: !j.Enabled}
	}
	return nil
}

// ---- What a schedule covers ----

// label names <rel> on a pool; rel "" is the pool itself.
func label(pool, rel string) string {
	if rel == "" {
		return pool
	}
	return pool + "/" + rel
}

// within says whether rel is inside of; everything is inside the pool itself.
func within(rel, of string) bool {
	return rel != of && (of == "" || strings.HasPrefix(rel, of+"/"))
}

// jobFor is the schedule rel goes by, on or off: its own, else the closest
// recursive one above it. Only that one snapshots and prunes it. nil: none.
func jobFor(jobs []Job, pool, rel string) *Job {
	var best *Job
	for i := range jobs {
		j := &jobs[i]
		if j.Pool != pool {
			continue
		}
		if j.Rel == rel {
			return j
		}
		if j.Recursive && within(rel, j.Rel) && (best == nil || len(j.Rel) > len(best.Rel)) {
			best = j
		}
	}
	return best
}

// covered lists what a schedule takes snapshots of: the one it names and, when
// recursive, everything inside that has no closer schedule.
func covered(items Items, j Job, jobs []Job, set Settings) []string {
	rels := []string{j.Rel}
	if !j.Recursive {
		return rels
	}
	for _, it := range items {
		if !within(it.Rel, j.Rel) || it.leftOut(set) {
			continue
		}
		if jobFor(jobs, j.Pool, it.Rel).Rel == j.Rel {
			rels = append(rels, it.Rel)
		}
	}
	return rels
}

// ======== Schedules ========

// schedules.json: the policies, the snapshot schedules (jobs) and the
// replication schedules (repls).

// Policy is a named set of counts.
type Policy struct {
	Name string
	Keep Keep
}

// Policies keep the order they were saved in. In JSON: name => counts.
type Policies []Policy

// Job is a snapshot schedule. It names a policy, or "custom" with counts of
// its own (Own); Keep holds the counts that apply. gone: there is no such policy, so nothing may
// be taken or pruned.
type Job struct {
	Pool      string `json:"pool"`
	Rel       string `json:"rel"`
	Enabled   bool   `json:"enabled"`
	Recursive bool   `json:"recursive"`
	Policy    string `json:"policy"`
	Own       Keep   `json:"own"`
	Keep      Keep   `json:"keep"`
	Quiet     bool   `json:"quiet"`

	gone bool
}

// Repl is a replication schedule. The target is another pool here or remote:<server>:<its pool>.
// Dst is what it keeps: "mirror" (what the source still has) or a policy.
type Repl struct {
	Pool      string `json:"pool"`
	Rel       string `json:"rel"`
	Target    string `json:"target"`
	Enabled   bool   `json:"enabled"`
	Recursive bool   `json:"recursive"`
	Quiet     bool   `json:"quiet"`
	Every     string `json:"every"` // one of sendEvery, or a cron schedule
	Dst       string `json:"dst"`
}

var sendEvery = []string{"frequent", "hourly", "daily", "weekly", "monthly", byScript}

// byScript: only a script of the user runs it, with --job.
const byScript = "script"

func (r Repl) custom() bool { return cronOK(r.Every) }

// period is what the autosnaps it takes are marked with.
func (r Repl) period() string {
	switch {
	case r.custom():
		return cronPeriod(r.Every)
	case r.Every == byScript:
		return "daily"
	}
	return r.Every
}

// Schedules is all of schedules.json.
type Schedules struct {
	Policies Policies `json:"policies"`
	Jobs     []Job    `json:"jobs"`
	Repls    []Repl   `json:"repls"`
}

// defaultPolicies are used until the user saves their own.
var defaultPolicies = Policies{
	{"default", Keep{Hourly: 24, Daily: 7, Weekly: 4, Monthly: 3}},
	{"frequent", Keep{Frequent: 4, Hourly: 24, Daily: 7}},
	{"archive", Keep{Daily: 30, Weekly: 8, Monthly: 12, Yearly: 2}},
}

func (p Policies) get(name string) (Keep, bool) {
	for _, one := range p {
		if one.Name == name {
			return one.Keep, true
		}
	}
	return Keep{}, false
}

// MarshalJSON writes them as an object, in their order.
func (p Policies) MarshalJSON() ([]byte, error) {
	return inOrder(p, func(one Policy) (string, any) { return one.Name, one.Keep })
}

func (p *Policies) UnmarshalJSON(raw []byte) error {
	*p = Policies{}
	return readInOrder(raw, func(name string, keep Keep) { *p = append(*p, Policy{name, keep}) })
}

// ---- Reading ----

var schedulesFile = unraid.Config("schedules.json")

// loadSchedules reads schedules.json; no file means no schedules yet.
func loadSchedules() *Schedules {
	s := &Schedules{Policies: defaultPolicies}
	raw, _ := os.ReadFile(schedulesFile)
	_ = json.Unmarshal(raw, s)
	s.fill()
	return s
}

// fill puts in what is left out in the file, or by the page, and the counts that apply.
func (s *Schedules) fill() {
	s.Jobs, s.Repls = append([]Job{}, s.Jobs...), append([]Repl{}, s.Repls...)
	for i := range s.Jobs {
		j := &s.Jobs[i]
		j.Rel, j.Own = strings.Trim(j.Rel, "/"), Keep{}
		if j.Policy == "custom" {
			j.Own = j.Keep
		} else {
			var there bool
			j.Keep, there = s.Policies.get(j.Policy)
			j.gone = !there
		}
	}
	for i := range s.Repls {
		r := &s.Repls[i]
		r.Rel = strings.Trim(r.Rel, "/")
		if r.Dst == "" {
			r.Dst = "mirror"
		}
	}
}

// ---- Saving ----

var (
	policyNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,32}$`)
	poolRe       = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)?$`)
	relRe        = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9 _.:+-]*(/[A-Za-z0-9_][A-Za-z0-9 _.:+-]*)*$`)
	remoteRe     = regexp.MustCompile(`^remote:([A-Za-z0-9][A-Za-z0-9_-]{0,31}):([^:]+)$`)
)

var errBadName = errors.New("Only plain English letters, numbers, spaces and _ . : + - are allowed in names")

func policyNameOK(name string) bool {
	return policyNameRe.MatchString(name) && name != "custom" && name != "mirror"
}

// check says what is wrong with a schedule, if anything.
func (j Job) check(p Policies) error {
	if j.Rel != "" && !relRe.MatchString(j.Rel) {
		return fmt.Errorf("%s: %w", label(j.Pool, j.Rel), errBadName)
	}
	if !poolRe.MatchString(j.Pool) {
		return fmt.Errorf("Bad schedule: %s", label(j.Pool, j.Rel))
	}
	if _, ok := p.get(j.Policy); !ok && j.Policy != "custom" {
		return fmt.Errorf("%s uses policy %s, which does not exist", label(j.Pool, j.Rel), j.Policy)
	}
	return nil
}

func (r Repl) check(p Policies) error {
	name := label(r.Pool, r.Rel) + " to " + r.Target
	target := poolRe.MatchString(r.Target) && r.Target != r.Pool
	if m := remoteRe.FindStringSubmatch(r.Target); m != nil {
		target = poolRe.MatchString(m[2])
	}
	if r.Rel != "" && !relRe.MatchString(r.Rel) {
		return fmt.Errorf("%s: %w", name, errBadName)
	}
	if !poolRe.MatchString(r.Pool) || r.Rel == "" && !r.Recursive || !target {
		return fmt.Errorf("Bad replication: %s", name)
	}
	if !slices.Contains(sendEvery, r.Every) && (!r.custom() || cronLast(r.Every, time.Now()) == 0) {
		return fmt.Errorf("Bad period for %s: %s", name, r.Every)
	}
	if _, ok := p.get(r.Dst); !ok && r.Dst != "mirror" {
		return fmt.Errorf("%s keeps policy %s on the target, which does not exist", name, r.Dst)
	}
	return nil
}

// save checks what the Schedules tab sent and saves it.
func (s *Schedules) save() error {
	for _, p := range s.Policies {
		if !policyNameOK(p.Name) {
			return fmt.Errorf("Bad policy name: %s", p.Name)
		}
	}
	s.fill()
	seen := map[string]bool{}
	for _, j := range s.Jobs {
		name := label(j.Pool, j.Rel)
		if err := j.check(s.Policies); err != nil {
			return err
		}
		if seen[name] {
			return fmt.Errorf("%s has two schedules", name)
		}
		seen[name] = true
	}
	for _, r := range s.Repls {
		if err := r.check(s.Policies); err != nil {
			return err
		}
		if seen[r.key()] {
			return fmt.Errorf("%s to %s is there twice", label(r.Pool, r.Rel), r.Target)
		}
		seen[r.key()] = true
	}
	if err := writeJSON(schedulesFile, s); err != nil {
		return fmt.Errorf("Cannot save schedules: %w", err)
	}
	return nil
}

// ---- The Schedules tab ----

type canSchedule struct {
	FS   string   `json:"fs"`
	Rels []string `json:"rels"`
	Bad  bool     `json:"bad"` // it can't be listed; the others can still be edited
}

// schedulesTab is all it shows: the policies and schedules, what can be scheduled on each
// pool (not received copies or excluded ones), the settings and the end of the log.
func schedulesTab(q *request) (any, error) {
	set := loadSettings()
	can := byName[canSchedule]{}
	for _, p := range q.pools {
		items, err := p.list()
		one := canSchedule{p.FS, []string{}, err != nil}
		for _, it := range items {
			if !it.leftOut(set.on(p)) {
				one.Rels = append(one.Rels, it.Rel)
			}
		}
		slices.SortFunc(one.Rels, natural)
		can[p.ID] = one
	}
	raw, _ := os.ReadFile(unraid.Log)
	log := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(raw) == 0 {
		log = []string{}
	}
	var wrong nullable // why sanoid.conf can't be used
	if _, err := sanoidPolicies(set.SanoidConf, nil); err != nil {
		wrong = nullable(err.Error())
	}
	// Left to sanoid, which isn't there to run. With no timer it is run by the user, from anywhere.
	_, err := sanoidProgram()
	gone := err != nil && len(set.Sanoid) > 0 && set.SanoidCron != ""
	schedules, running := loadSchedules(), []string{}
	for _, r := range schedules.Repls {
		if lock, err := lockFile(replLock(r.key()), syscall.LOCK_SH|syscall.LOCK_NB); err == nil {
			_ = lock.Close()
		} else {
			running = append(running, r.key())
		}
	}
	remotes := loadRemotes()
	return struct {
		savedSchedules
		Pools       byName[canSchedule]    `json:"pools"`
		Settings    Settings               `json:"settings"`
		Log         []string               `json:"log"`
		SanoidGone  bool                   `json:"sanoidgone"`
		SanoidWrong nullable               `json:"sanoidwrong"`
		ReplState   map[string]*replResult `json:"replstate"`
		ReplRunning []string               `json:"replrunning"`
		Remotes     object                 `json:"remotes"`
	}{savedSchedules{schedules, defaultPolicies}, can, set, log[max(0, len(log)-200):], gone, wrong, loadResults(), running,
		object{"btrfs": remotes.targets("btrfs"), "zfs": remotes.targets("zfs")}}, nil
}

type savedSchedules struct {
	*Schedules
	Defaults Policies `json:"defaults"`
}

func setSchedules(q *request) (any, error) {
	s := &Schedules{}
	if err := q.read("policies", &s.Policies, "jobs", &s.Jobs, "repls", &s.Repls); err != nil {
		return nil, err
	}
	was := loadSchedules().Repls
	if err := s.save(); err != nil {
		return nil, err
	}
	releaseBases(was, s.Repls, mountedPools())
	if err := writeReplCron(s.Repls); err != nil {
		return nil, fmt.Errorf("Cannot save the cron schedules: %w", err)
	}
	if err := unraid.UpdateCron(); err != nil {
		return nil, err
	}
	return struct {
		OK bool `json:"ok"`
		savedSchedules
	}{true, savedSchedules{s, defaultPolicies}}, nil
}

// runSchedule runs one saved schedule now, or with dry says what that would do.
func runSchedule(q *request) (any, error) {
	job := q.Get("job")
	schedules := loadSchedules()
	i := slices.IndexFunc(schedules.Jobs, func(j Job) bool { return label(j.Pool, j.Rel) == job })
	if i < 0 {
		return nil, fmt.Errorf("No saved schedule %s", job)
	}
	if p, ok := findPool(q.pools, schedules.Jobs[i].Pool); ok && loadSettings().bySanoid(p) {
		return nil, fmt.Errorf("sanoid takes the snapshots of %s", p.ID)
	}
	if unraid.Stopping() {
		return nil, errArrayStopping
	}
	return ranNow(q, job, (*runner).snapshots), nil
}

// ranNow runs one here and gives what it said.
func ranNow(q *request, job string, do func(*runner) int) any {
	var out strings.Builder
	code := do(&runner{only: job, dry: q.on("dry"), out: &out})
	return ranAnswer{code == 0, strings.TrimSpace(out.String())}
}

// runReplication says what a saved replication would do, or starts it now, on its own: a
// send can take hours.
func runReplication(q *request) (any, error) {
	job := q.Get("job")
	schedules := loadSchedules()
	i := slices.IndexFunc(schedules.Repls, func(r Repl) bool { return r.key() == job })
	if i < 0 {
		return nil, fmt.Errorf("No saved replication %s", job)
	}
	if unraid.Stopping() {
		return nil, errArrayStopping
	}
	if q.on("dry") {
		return ranNow(q, job, (*runner).replicate), nil
	}
	cmd := exec.Command(unraid.Engine(), append([]string{"replicate", "--quiet", "--job"}, schedules.Repls[i].args()...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return ok, cmd.Start()
}

// ======== Snapshots ========

// A run: for each snapshot schedule that is on, takes the autosnaps that are
// due and deletes the ones past their counts.

const logMax = 2 << 20 // bytes, then the log starts over

// runner is one run, by cron or by hand: of the snapshot schedules here, of the
// replications (replicate.go) or of sanoid (sanoid.go).
type runner struct {
	dry     bool      // say what would be done, change nothing
	only    string    // one schedule now, even one that is off
	cron    bool      // that one is run by its own cron schedule
	quiet   bool      // no output but the log
	patient bool      // wait for a run that is still going
	out     io.Writer // where the output goes
	mark    string    // of a run that ends early: each command its own, or one that works clears another's

	skipped bool // it did nothing, so it doesn't show that anything works again

	now      time.Time
	jobs     []Job
	settings Settings
	repls    []Repl
	offers   map[string]offers // what each remote server said this run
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

// ended lets Unraid know how what a run did ended, but not when it was told to stop. The log has it.
func (r *runner) ended(key, what, of string, err error) {
	switch {
	case r.dry || stopping():
	case err == nil:
		unraid.Heard(unraid.Message{Key: key})
	default:
		unraid.Heard(unraid.Message{Key: key, What: what + " Failed", More: failedAt(of, err), End: unraid.Failed})
	}
}

// start takes the lock of a kind of run, of which there is one at a time. It says
// so when another is going, and returns false.
func (r *runner) start(lock, busy string) (done func(), ok bool) {
	f, err := lockFile(lock, syscall.LOCK_EX|syscall.LOCK_NB)
	for errors.Is(err, syscall.EWOULDBLOCK) && r.patient && r.waitFor(lock, "waiting for the run that is still going") {
		f, err = lockFile(lock, syscall.LOCK_EX|syscall.LOCK_NB)
	}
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
		r.skipped = true
		return 0
	}
	defer done()
	schedules := loadSchedules()
	pools := mountedPools()
	r.now, r.jobs, r.repls, r.settings = time.Now(), schedules.Jobs, schedules.Repls, loadSettings()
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
		r.ended("snap:"+name, "Snapshot", name, err)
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
	if j.gone {
		return fmt.Errorf("policy %s does not exist; nothing taken or pruned", j.Policy)
	}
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
	rels := covered(items, j, r.jobs, r.settings.on(p))

	// What is due on the one named is taken of all of them, under one name.
	periods, missed := due(j.Keep, it.Snaps, r.now), 0
	if clockWentBack(r.now) && (j.Keep.Frequent > 0 || j.Keep.Hourly > 0) {
		periods = slices.DeleteFunc(periods, func(p string) bool { return p == "frequent" || p == "hourly" })
		const skip = "Snapshot skipped due to daylight saving/standard time shift"
		r.say("%s: %s", name, skip)
		if !r.dry { // once for that hour
			unraid.Heard(unraid.Message{Key: "clock:" + r.now.Format("2006010215"), What: "Snapshot Skipped", More: skip, End: unraid.CutOff})
		}
	}
	for _, period := range periods {
		snap := autosnapName(r.now, period, p.FS)
		todo := slices.DeleteFunc(slices.Clone(rels), func(rel string) bool {
			return slices.ContainsFunc(items.get(rel).Snaps, func(s Snap) bool { return s.Name == snap })
		})
		if len(todo) == 0 {
			continue
		}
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

	pruned, left, err := r.prune(p, nil, pools, items, rels, name, func(snaps Snaps) []string { return expired(j.Keep, snaps, false) })
	if err != nil {
		return err
	}
	wrong := []string{}
	if missed > 0 {
		wrong = append(wrong, counted(missed, "snapshot")+" could not be taken")
	}
	if left > 0 {
		wrong = append(wrong, notPruned(left))
	}
	if len(wrong) > 0 {
		return errors.New(strings.Join(wrong, "; "))
	}
	if !r.quiet || len(periods) > 0 || pruned > 0 {
		r.say("%s: ok, %d taken, %d pruned", name, len(periods), pruned)
	}
	return nil
}

// take makes the snapshot snap of each of rels: on zfs all at once, without received copies. On
// btrfs the others go on when one fails, and it returns how many did.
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
		if err != nil && strings.Contains(err.Error(), "out of space") {
			err = errors.New("Pool is full, no snapshots taken. Free up space or delete snapshots")
		}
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

func notPruned(n int) string { return counted(n, "snapshot") + " could not be pruned" }

// clockWentBack: this hour comes for the second time, as daylight saving time ended. The names
// for it are taken.
func clockWentBack(t time.Time) bool { return !t.IsDST() && t.Add(-time.Hour).IsDST() }

// prune deletes the snapshots of each of rels that expired names. It returns how many went, and
// how many could not be deleted. expired gets them marked: held ones and replication bases are not
// to be named. source is the pool they are copies from, nil for a pool's own.
func (r *runner) prune(p Pool, source *Pool, pools []Pool, items Items, rels []string, name string, expired func(Snaps) []string) (pruned, left int, err error) {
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
	if source != nil {
		err = markShared(items, p, []Pool{*source})
	} else {
		for _, rel := range rels {
			if it := items.get(rel); it != nil {
				it.namedBases()
			}
		}
		if len(list()) > 0 {
			err = r.findBases(items, rels, p, pools)
		}
	}
	if err != nil {
		return 0, 0, fmt.Errorf("nothing pruned: %w", err)
	}
	for _, gone := range list() {
		of := label(p.ID, gone.rel)
		if of == name {
			r.say("%s: prune %s", name, gone.snap)
		} else {
			r.say("%s: prune %s @ %s", name, of, gone.snap)
		}
		if !r.dry {
			if err := goOn(); err != nil {
				return pruned, left, err
			}
			if err := p.delete(gone.rel, gone.snap); err != nil {
				r.say("%s: prune %s: %v", name, gone.snap, err)
				left++
				continue
			}
		}
		pruned++
	}
	return pruned, left, nil
}

// namedBases marks the bases on btrfs that are named so, as markShared marks what it finds.
func (it *Item) namedBases() {
	for i := range it.Snaps {
		if s := &it.Snaps[i]; !s.Recv {
			s.Base = append(s.Base, baseFor(s.Name)...)
		}
	}
}

// findBases marks the bases of rels that nothing on them says are one yet: sent by an older
// version, or the hold was released. All others are known by their name or hold, so no other pool
// is read nor server asked.
func (r *runner) findBases(items Items, rels []string, p Pool, pools []Pool) error {
	p.readHolds(items)
	ask, servers := []Pool{}, false
	for _, s := range r.repls {
		for _, rel := range rels {
			it := items.get(rel)
			if it == nil || !s.covers(p.ID, rel, s.Target) || slices.ContainsFunc(it.Snaps, func(one Snap) bool { return one.isBase(p.FS, s.Target) }) {
				continue
			}
			if remoteRe.MatchString(s.Target) {
				servers = true
			} else if to, ok := findPool(pools, s.Target); ok && !slices.Contains(ask, to) {
				ask = append(ask, to)
			}
		}
	}
	if servers {
		askCopies("prune").markBases(items, p)
	}
	return markShared(items, p, ask)
}

// isBase: its name (btrfs) or a hold (zfs) says it is the base for a target.
func (s Snap) isBase(fs, target string) bool {
	if fs == "btrfs" {
		return !s.Recv && slices.Contains(baseFor(s.Name), poolName(target))
	}
	tag := holdPrefix + "./" + target
	if m := remoteRe.FindStringSubmatch(target); m != nil {
		tag = holdPrefix + m[1] + "/" + m[2]
	}
	return slices.Contains(s.Holds, tag)
}

// asleep: a quiet schedule leaves its pools alone while any of their disks sleep, but not one run
// by hand. key names it, so the log says so once per sleep.
func (r *runner) asleep(key, name string, pools ...Pool) bool {
	if r.only != "" && !r.cron {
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

// takeSnapshots takes one of each, all with the same name; recursive also of everything inside.
// Failures are reported and the rest still go.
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
		return ok, q.renameSnapTo(releasedName(q.snap.Name))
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
