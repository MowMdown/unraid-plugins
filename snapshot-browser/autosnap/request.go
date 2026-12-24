package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// The requests of the pages. A page sends its fields (cmd, and pool or a path, which
// picks the pool) and gets JSON: what it asked for, {ok} or {msg}, {error}, {inuse}
// (see inUse), or {task} for what takes long: that goes on in a task window of
// Unraid's, which runs the same request as a task. Every target is checked against a
// fresh listing of the pool first, in a task again.

type request struct {
	url.Values
	cmd  string
	task bool // it runs as a task: what it does shows in the window

	pools []Pool
	// For those that are about one pool:
	pool  Pool
	items Items
	rel   string // what most work on: a subvolume or dataset (item, nil when unknown)
	item  *Item
	snap  *Snap  // and one of its snapshots
	away  *Copy  // or a copy on another pool to work from
	name  string // a new name
}

type handler func(q *request) (any, error)

// Those that are about no pool, or find it themselves.
var general = map[string]handler{
	"pools":       listPools,
	"settings":    setExclusions,
	"destructive": setDestructive,
	"onmain":      setOnMain,

	"schedules":      schedulesTab,
	"saveschedules":  setSchedules,
	"runschedule":    runSchedule,
	"runrepl":        runReplication,
	"sanoid":         setSanoid,
	"sanoidconf":     sanoidConf,
	"savesanoidconf": saveSanoidConf,
	"sanoidpreview":  previewSanoid,

	"remotes":       serverList,
	"saveremotes":   setServers,
	"testremote":    testServer,
	"remotetargets": targetsNow,
	"remotebases":   func(q *request) (any, error) { return allBases(q.on("refresh")), nil },
	"remoteinv":     remoteCopies,
	"restoreremote": restoreRemote,

	"list":  table,
	"marks": marks,
}

var onPool = map[string]handler{
	"history":  deletedIn,
	"versions": versions,
	"download": download,
	"restore":  restoreFile,
	"diff":     diff,

	"create": create,
	"rename": rename,
	"delete": deleteItem,
	"quota":  countSizes,

	"snapshot":    takeOne,
	"snapshots":   takeMany,
	"renamesnap":  renameSnap,
	"hold":        holdSnap,
	"release":     releaseSnap,
	"releasesent": releaseSnap,
	"deletesnap":  deleteSnap,
	"deletesnaps": deleteSnaps,

	"restorevol": createHere,
	"rollback":   rollback,
	"revert":     revert,
	"replicate":  replicateNow,
	"convert":    convert,
}

var (
	errArrayStopping = errors.New("The array is stopping")
	ok               = object{"ok": true}
)

func message(format string, args ...any) object { return object{"msg": fmt.Sprintf(format, args...)} }

// on: a tick, or any field that isn't empty or 0.
func (q *request) on(field string) bool { return q.Get(field) != "" && q.Get(field) != "0" }

// read reads fields that hold JSON: each name, then what to read it into.
func (q *request) read(fields ...any) error {
	for i := 0; i < len(fields); i += 2 {
		name := fields[i].(string)
		if err := json.Unmarshal([]byte(q.Get(name)), fields[i+1]); err != nil {
			return fmt.Errorf("Bad %s: %w", name, err)
		}
	}
	return nil
}

// say writes a line to the task window.
func (q *request) say(format string, args ...any) {
	if q.task {
		fmt.Printf(format+"\n", args...)
	}
}

// answer does the request. Its error can be an inUse.
func (q *request) answer() (any, error) {
	if err := checkSaved(); err != nil {
		return nil, err
	}
	q.cmd, q.pools = q.Get("cmd"), mountedPools()
	if do := general[q.cmd]; do != nil {
		return do(q)
	}
	do := onPool[q.cmd]
	if do == nil {
		return nil, errors.New("Unknown command")
	}
	if err := q.pickPool(); err != nil {
		return nil, err
	}
	return do(q)
}

func (q *request) pickPool() error {
	var found bool
	if q.pool, found = findPool(q.pools, q.Get("pool")); !q.Has("pool") {
		// The file browser sends only a path.
		q.pool, found = poolOf(q.pools, q.Get("path"))
	}
	if !found {
		return fmt.Errorf("%s is not a btrfs or zfs pool", q.Get("pool"))
	}
	var err error
	if q.items, err = q.pool.list(); err != nil {
		return err
	}
	q.pool.readHolds(q.items)
	if !q.on("here") { // History leaves out copies on other pools
		q.pool.findAway(q.items, q.pools)
	}
	q.rel, q.item, q.name = q.Get("rel"), q.items.get(q.Get("rel")), strings.TrimSpace(q.Get("name"))
	if q.item != nil {
		q.snap = q.item.Snaps.get(q.Get("snap"))
		q.away = q.item.Away.get(q.Get("snap"))
	}
	return nil
}

func (snaps Snaps) get(name string) *Snap {
	for i := range snaps {
		if snaps[i].Name == name {
			return &snaps[i]
		}
	}
	return nil
}

func (copies Copies) get(key string) *Copy {
	for i := range copies {
		if copies[i].key() == key {
			return &copies[i]
		}
	}
	return nil
}

// isOne: the request is about a subvolume or dataset that is there, not about only
// the snapshots of one.
func (q *request) isOne() bool { return q.item != nil && !q.item.Orphan }

// called is how messages name an item.
func (q *request) called(rel string) string {
	if rel == "" {
		return q.pool.ID
	}
	return rel
}

// ---- Tasks ----

// asTask has the page run this request, with these fields of it, as a task.
func (q *request) asTask(fields ...string) any {
	v := url.Values{"cmd": {q.cmd}}
	if q.pool.ID != "" {
		v.Set("pool", q.pool.ID)
	}
	for _, f := range fields {
		if q.Has(f) {
			v.Set(f, q.Get(f))
		}
	}
	return object{"task": unraid.TaskCommand(base64.RawURLEncoding.EncodeToString([]byte(v.Encode())))}
}

var tasks = []string{"restore", "replicate", "restorevol", "rollback", "convert", "restoreremote"}

// runTask does one, and says how it ended as its last line.
func runTask(arg string) error {
	raw, err := base64.RawURLEncoding.DecodeString(arg)
	if err != nil {
		return errors.New("bad arguments")
	}
	v, err := url.ParseQuery(string(raw))
	if err != nil || !slices.Contains(tasks, v.Get("cmd")) {
		return errors.New("bad arguments")
	}
	q := &request{Values: v, task: true}
	a, err := q.answer()
	if err != nil {
		return err
	}
	if m, _ := a.(object); m["msg"] != nil {
		q.say("%s", m["msg"])
	}
	return nil
}

// runRequest answers the one on stdin, whose fields are form-encoded.
func runRequest(form string) error {
	v, err := url.ParseQuery(form)
	if err != nil {
		return err
	}
	a, err := (&request{Values: v}).answer()
	var asks inUse
	switch {
	case errors.As(err, &asks):
		a = asks
	case err != nil:
		a = object{"error": err.Error()}
	}
	return answer(a)
}

// inUse is what could go wrong when the user goes on, and why. The page sends the
// request again with force if they do. A task was confirmed before it started.
type inUse struct {
	List  []string `json:"inuse"`
	Title string   `json:"title"`
	Risk  string   `json:"risk"`
}

func (u inUse) Error() string { return u.Title + ": " + strings.Join(u.List, ", ") }

func (q *request) warn(title string, list []string, risk string) error {
	if q.task || q.on("force") || len(list) == 0 {
		return nil
	}
	return inUse{list, title, risk}
}

// ---- The first tab, and settings ----

func listPools(q *request) (any, error) {
	ids := []string{}
	for _, p := range q.pools {
		ids = append(ids, p.ID)
	}
	slices.SortFunc(ids, func(a, b string) int { return natural(path.Base(a), path.Base(b)) })
	return object{"pools": ids, "settings": loadSettings()}, nil
}

// setExclusions: what the tables and recursive schedules leave out.
func setExclusions(q *request) (any, error) {
	set := loadSettings()
	set.HideDocker, set.Hide = q.on("hide_docker"), []string{}
	for _, l := range lines(q.Get("hide")) {
		if l = strings.TrimSpace(l); l != "" {
			set.Hide = append(set.Hide, l)
		}
	}
	return object{"ok": true, "settings": set}, set.save()
}

// setDestructive: Delete and Rollback show, and are allowed.
func setDestructive(q *request) (any, error) {
	set := loadSettings()
	set.Destructive = q.on("on")
	return object{"ok": true, "destructive": set.Destructive}, set.save()
}

// setOnMain: the line under each pool on Unraid's Main page (MainPools.page).
func setOnMain(q *request) (any, error) {
	set := loadSettings()
	set.Main = q.on("on")
	return ok, set.save()
}

// natural compares names as people sort them: disk2 before disk10, and case aside.
func natural(a, b string) int {
	a, b = strings.ToLower(a), strings.ToLower(b)
	digits := func(s string) string {
		return s[:len(s)-len(strings.TrimLeft(s, "0123456789"))]
	}
	for a != "" && b != "" {
		if m, n := digits(a), digits(b); m != "" && n != "" {
			a, b = a[len(m):], b[len(n):]
			m, n = strings.TrimLeft(m, "0"), strings.TrimLeft(n, "0")
			if len(m) != len(n) {
				return len(m) - len(n)
			}
			if c := strings.Compare(m, n); c != 0 {
				return c
			}
			continue
		}
		if a[0] != b[0] {
			return int(a[0]) - int(b[0])
		}
		a, b = a[1:], b[1:]
	}
	return len(a) - len(b)
}
