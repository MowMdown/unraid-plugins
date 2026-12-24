package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// schedules.json: the policies, the snapshot schedules (jobs) and the
// replication schedules (repls). The Schedules tab reads and saves it through
// the engine, so what a file may hold is only decided here.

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

// ---- Loosely typed JSON ----
// The file may be from an older version or edited by hand, and the page sends
// what its fields hold: a count can be a string, a tick 1 or true.

type object = map[string]any

func text(v any, none string) string {
	switch v := v.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		if v {
			return "1"
		}
		return ""
	}
	return none
}

func truthy(v any) bool {
	switch v := v.(type) {
	case bool:
		return v
	case string:
		return v != "" && v != "0"
	case json.Number:
		f, _ := v.Float64()
		return f != 0
	case []any:
		return len(v) > 0
	case object:
		return len(v) > 0
	}
	return false
}

func keepOf(v any) Keep {
	var keep Keep
	counts, _ := v.(object)
	for _, p := range periods {
		n, _ := strconv.ParseFloat(strings.TrimSpace(text(counts[p], "0")), 64)
		*keep.count(p) = int(max(0, min(10000, n)))
	}
	return keep
}

// inOrder writes a list as a JSON object, in its order (a map would lose it).
func inOrder[T any](list []T, entry func(T) (key string, value any)) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	b.WriteByte('{')
	for i, one := range list {
		if i > 0 {
			b.WriteByte(',')
		}
		key, value := entry(one)
		if err := e.Encode(key); err != nil {
			return nil, err
		}
		b.WriteByte(':')
		if err := e.Encode(value); err != nil {
			return nil, err
		}
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// objects gives the objects in a list. PHP writes a list with gaps, and some
// lists with one entry, as an object: then those in it, in their order.
func objects(raw json.RawMessage) []object {
	list := []object{}
	for _, m := range members(raw) {
		if o, ok := decode(m.value).(object); ok {
			list = append(list, o)
		}
	}
	return list
}

type member struct {
	name  string
	value json.RawMessage
}

// members lists what is in a JSON object, in its order (a map would lose it),
// or in a list, named by place: PHP writes an empty object as [].
func members(raw json.RawMessage) []member {
	d := json.NewDecoder(bytes.NewReader(raw))
	open, _ := d.Token()
	if open != json.Delim('{') && open != json.Delim('[') {
		return nil
	}
	list := []member{}
	for i := 0; d.More(); i++ {
		m := member{name: strconv.Itoa(i)}
		if open == json.Delim('{') {
			t, err := d.Token()
			if err != nil {
				break
			}
			m.name, _ = t.(string)
		}
		if d.Decode(&m.value) != nil {
			break
		}
		list = append(list, m)
	}
	return list
}

func decode(raw json.RawMessage) any {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	_ = d.Decode(&v)
	return v
}

// lists is schedules.json, or what the page sends, before it is read further.
type lists struct {
	Policies json.RawMessage `json:"policies"`
	Jobs     json.RawMessage `json:"jobs"`
	Repls    json.RawMessage `json:"repls"`
}

// ---- Reading ----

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
	return writeJSON(schedulesFile, object{"policies": s.Policies, "jobs": jobs, "repls": s.Repls})
}

// writeJSON replaces a file in one step.
func writeJSON(file string, v any) error {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "    ")
	err := e.Encode(v)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(file), 0o755)
	}
	if err == nil {
		err = os.WriteFile(file+".tmp", b.Bytes(), 0o644)
	}
	if err == nil {
		err = os.Rename(file+".tmp", file)
	}
	if err != nil {
		return fmt.Errorf("Cannot save schedules: %w", err)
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
