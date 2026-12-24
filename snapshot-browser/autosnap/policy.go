package main

import (
	"regexp"
	"sort"
	"strings"
	"time"
)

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
	shortRe    = regexp.MustCompile(`^autosnap_\d{8}-\d{6}_[a-z]$`)
	namedRe    = regexp.MustCompile(`^(?:autosnap|manual|rollback)_` + stampRe + `(?:_[a-z]+)?$`)
	notDigits  = regexp.MustCompile(`\D`)
)

// stampTime reads a stamp, which is in local time.
func stampTime(s string) (int64, bool) {
	t, err := time.ParseInLocation("20060102150405", notDigits.ReplaceAllString(s, ""), time.Local)
	return t.Unix(), err == nil
}

// autosnap gives the period of an autosnap and when it was taken. ok is false
// for any other snapshot.
//
// On btrfs they are named autosnap_YYYYMMDD-HHMMSS_h, and on zfs as sanoid
// does, autosnap_YYYY-MM-DD_HH:MM:SS_hourly, so either can go on from the
// other's. For those the time zfs recorded is used, when it is known: sanoid may
// run in UTC, and names its snapshots in it. Legacy: older versions used the short names on zfs too. They count
// the same until they are gone.
func (s Snap) autosnap() (period string, taken int64, ok bool) {
	m := autosnapRe.FindStringSubmatch(s.Name)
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

// periodStart is when the period holding t began. Weeks start on Monday.
func periodStart(period string, t time.Time) int64 {
	y, m, d := t.Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, t.Location())
	switch period {
	case "frequent":
		return day.Unix() + (t.Unix()-day.Unix())/900*900
	case "hourly":
		return time.Date(y, m, d, t.Hour(), 0, 0, 0, t.Location()).Unix()
	case "weekly":
		return time.Date(y, m, d-(int(t.Weekday())+6)%7, 0, 0, 0, 0, t.Location()).Unix()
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

// expired lists the autosnaps past each period's count, oldest first. Received
// ones are not looked at: their replication schedule prunes them. Held ones and
// replication bases take a place in the count but are never listed.
//
// inOrder: snaps are oldest first, whatever their times say.
func expired(keep Keep, snaps []Snap, inOrder bool) []string {
	type aged struct {
		Snap
		taken int64
	}
	by := map[string][]aged{}
	for i, s := range snaps {
		if p, t, ok := s.autosnap(); ok && !s.Recv {
			if inOrder {
				t = int64(i)
			}
			by[p] = append(by[p], aged{s, t})
		}
	}
	gone := []aged{}
	for _, p := range periods {
		of := by[p]
		sort.SliceStable(of, func(i, j int) bool { return of[i].taken > of[j].taken })
		for i, s := range of {
			if i >= *keep.count(p) && !s.held && len(s.Base) == 0 {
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
