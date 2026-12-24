package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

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
// its own; Keep holds the counts that apply.
type Job struct {
	Pool      string `json:"pool"`
	Rel       string `json:"rel"`
	Enabled   bool   `json:"enabled"`
	Recursive bool   `json:"recursive"`
	Policy    string `json:"policy"`
	Own       Keep   `json:"own"`
	Keep      Keep   `json:"keep"`
	Quiet     bool   `json:"quiet"`
}

// Repl is a replication schedule: how often, from where, to which target
// (another pool here, or remote:<server>:<its pool>), and in Dst what the
// target keeps: "mirror" (the copies of what the source still has) or a policy.
type Repl struct {
	Pool      string `json:"pool"`
	Rel       string `json:"rel"`
	Target    string `json:"target"`
	Enabled   bool   `json:"enabled"`
	Recursive bool   `json:"recursive"`
	Quiet     bool   `json:"quiet"`
	Every     string `json:"every"`
	Dst       string `json:"dst"`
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

// ---- Reading ----

// lists is schedules.json, or what the page sends, before it is read further.
type lists struct {
	Policies json.RawMessage `json:"policies"`
	Jobs     json.RawMessage `json:"jobs"`
	Repls    json.RawMessage `json:"repls"`
}

var schedulesFile = unraid.Config("schedules.json")

// loadSchedules reads schedules.json; no file means no schedules yet. One that
// can't be read gives no schedules either, so the tab can save new ones, and
// the error, for the log.
func loadSchedules() (*Schedules, error) {
	raw, err := os.ReadFile(schedulesFile)
	if errors.Is(err, os.ErrNotExist) {
		return readSchedules(lists{}), nil
	}
	var l lists
	if err == nil {
		err = json.Unmarshal(raw, &l)
	}
	if err != nil {
		return readSchedules(lists{}), fmt.Errorf("%s cannot be read: %w", schedulesFile, err)
	}
	return readSchedules(l), nil
}

func readSchedules(l lists) *Schedules {
	s := &Schedules{Policies: defaultPolicies, Jobs: []Job{}, Repls: []Repl{}}
	if len(l.Policies) > 0 && string(l.Policies) != "null" {
		s.Policies = Policies{}
		for _, m := range members(l.Policies) {
			// Anything but an object is no policy; [] is PHP's empty one.
			if v := decode(m.value); policyNameOK(m.name) && isMap(v) {
				s.Policies = append(s.Policies, Policy{m.name, keepOf(v)})
			}
		}
	}
	for _, o := range objects(l.Jobs) {
		j := jobOf(o)
		j.Keep = j.Own
		if j.Policy != "custom" {
			j.Keep, _ = s.Policies.get(j.Policy)
		}
		s.Jobs = append(s.Jobs, j)
	}
	for _, o := range objects(l.Repls) {
		s.Repls = append(s.Repls, replOf(o))
	}
	return s
}

func isMap(v any) bool {
	_, isObject := v.(object)
	_, isList := v.([]any)
	return isObject || isList
}

func jobOf(o object) Job {
	return Job{Pool: text(o["pool"], ""), Rel: strings.Trim(text(o["rel"], ""), "/"),
		Enabled: truthy(o["enabled"]), Recursive: truthy(o["recursive"]), Quiet: truthy(o["quiet"]),
		Policy: text(o["policy"], "custom"), Own: keepOf(o["keep"])}
}

func replOf(o object) Repl {
	r := Repl{Pool: text(o["pool"], ""), Rel: strings.Trim(text(o["rel"], ""), "/"), Target: text(o["target"], ""),
		Enabled: truthy(o["enabled"]), Recursive: truthy(o["recursive"]), Quiet: truthy(o["quiet"]),
		Every: text(o["every"], ""), Dst: text(o["dst"], "mirror")}
	switch r.Every {
	case "frequent", "hourly", "daily", "weekly":
	default:
		r.Every = "daily"
	}
	if !policyNameOK(r.Dst) {
		r.Dst = "mirror"
	}
	return r
}

// ---- Saving ----

var (
	policyNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,32}$`)
	poolRe       = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)?$`)
	relRe        = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9 _.:+-]*(/[A-Za-z0-9_][A-Za-z0-9 _.:+-]*)*$`)
	remoteRe     = regexp.MustCompile(`^remote:([A-Za-z0-9][A-Za-z0-9_-]{0,31}):([^:]+)$`)
)

func policyNameOK(name string) bool {
	return policyNameRe.MatchString(name) && name != "custom" && name != "mirror"
}

// check says what is wrong with a schedule, if anything.
func (j Job) check(p Policies) error {
	if !poolRe.MatchString(j.Pool) || j.Rel != "" && !relRe.MatchString(j.Rel) {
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
	if !poolRe.MatchString(r.Pool) || !relRe.MatchString(r.Rel) || !target {
		return fmt.Errorf("Bad replication: %s", name)
	}
	if _, ok := p.get(r.Dst); !ok && r.Dst != "mirror" {
		return fmt.Errorf("%s keeps policy %s on the target, which does not exist", name, r.Dst)
	}
	return nil
}

// saveSchedules checks what the Schedules tab sent and saves it.
func saveSchedules(l lists) error {
	for _, m := range members(l.Policies) {
		if !policyNameOK(m.name) {
			return fmt.Errorf("Bad policy name: %s", m.name)
		}
	}
	if len(l.Policies) == 0 {
		l.Policies = json.RawMessage("{}")
	}
	s := readSchedules(l)

	type savedJob struct {
		Pool      string `json:"pool"`
		Rel       string `json:"rel"`
		Enabled   bool   `json:"enabled"`
		Recursive bool   `json:"recursive"`
		Quiet     bool   `json:"quiet"`
		Policy    string `json:"policy"`
		Keep      *Keep  `json:"keep,omitempty"` // custom only
	}
	jobs := []savedJob{}
	seen := map[string]bool{}  // the jobs
	twice := map[string]bool{} // the replications
	for _, j := range s.Jobs {
		if err := j.check(s.Policies); err != nil {
			return err
		}
		name := label(j.Pool, j.Rel)
		if seen[name] {
			return fmt.Errorf("%s has two schedules", name)
		}
		seen[name] = true
		saved := savedJob{j.Pool, j.Rel, j.Enabled, j.Recursive, j.Quiet, j.Policy, nil}
		if j.Policy == "custom" {
			saved.Keep = &j.Own
		}
		jobs = append(jobs, saved)
	}
	for _, r := range s.Repls {
		if err := r.check(s.Policies); err != nil {
			return err
		}
		name := label(r.Pool, r.Rel) + " to " + r.Target
		if twice[name] {
			return fmt.Errorf("%s is there twice", name)
		}
		twice[name] = true
	}
	if err := writeJSON(schedulesFile, object{"policies": s.Policies, "jobs": jobs, "repls": s.Repls}); err != nil {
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
	can := []struct {
		id string
		canSchedule
	}{}
	pools := slices.Clone(q.pools)
	slices.SortFunc(pools, func(a, b Pool) int { return natural(unraid.DriveName(a.ID), unraid.DriveName(b.ID)) })
	for _, p := range pools {
		items, err := p.list()
		one := canSchedule{p.FS, []string{}, err != nil}
		for _, it := range items {
			if !it.leftOut(set) {
				one.Rels = append(one.Rels, it.Rel)
			}
		}
		slices.SortFunc(one.Rels, natural)
		can = append(can, struct {
			id string
			canSchedule
		}{p.ID, one})
	}
	poolsJSON, err := inOrder(can, func(c struct {
		id string
		canSchedule
	}) (string, any) {
		return c.id, c.canSchedule
	})
	if err != nil {
		return nil, err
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
	running := ""
	if lock, err := lockFile("autorepl", syscall.LOCK_SH|syscall.LOCK_NB); err == nil {
		_ = lock.Close()
	} else {
		now, _ := os.ReadFile(replRunning)
		running = strings.TrimSpace(string(now))
	}
	schedules, _ := loadSchedules()
	remotes := loadRemotes()
	return struct {
		savedSchedules
		Pools       json.RawMessage        `json:"pools"`
		Settings    Settings               `json:"settings"`
		Log         []string               `json:"log"`
		SanoidWrong nullable               `json:"sanoidwrong"`
		ReplState   map[string]*replResult `json:"replstate"`
		ReplRunning string                 `json:"replrunning"`
		Remotes     map[string]targetList  `json:"remotes"`
	}{savedSchedules{schedules, defaultPolicies}, poolsJSON, set, log[max(0, len(log)-200):], wrong, loadResults(), running,
		map[string]targetList{"btrfs": remotes.targets("btrfs"), "zfs": remotes.targets("zfs")}}, nil
}

type savedSchedules struct {
	*Schedules
	Defaults Policies `json:"defaults"`
}

func setSchedules(q *request) (any, error) {
	policies := q.json("policies")
	if err := saveSchedules(lists{policies, q.json("jobs"), q.json("repls")}); err != nil {
		return nil, err
	}
	s, err := loadSchedules()
	return struct {
		OK bool `json:"ok"`
		savedSchedules
	}{true, savedSchedules{s, defaultPolicies}}, err
}

// runSchedule runs one saved schedule now, or with dry says what that would do.
func runSchedule(q *request) (any, error) {
	job := q.Get("job")
	schedules, _ := loadSchedules()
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
	schedules, _ := loadSchedules()
	if !slices.ContainsFunc(schedules.Repls, func(r Repl) bool { return r.key() == job }) {
		return nil, fmt.Errorf("No saved replication %s", job)
	}
	if unraid.Stopping() {
		return nil, errArrayStopping
	}
	if q.on("dry") {
		return ranNow(q, job, (*runner).replicate), nil
	}
	cmd := exec.Command(unraid.Engine(), "replicate", "--quiet", "--job", job)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return ok, cmd.Start()
}
