// autosnap is the engine of snapshot-browser: cron runs its schedules, and the pages send it what
// is clicked and draw what it answers. The README lists its commands.
package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

const stopWait = 20 * time.Second

func main() {
	args := os.Args[1:]
	command := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	heedSignals()
	if do, ok := map[string]func(*runner) int{"": (*runner).snapshots, "replicate": (*runner).replicate, "sanoid": (*runner).sanoid}[command]; ok {
		os.Exit(newRun(command, args).run(do))
	}
	if err := plugin(command, args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newRun(command string, args []string) *runner {
	r, wrong := &runner{mark: "run:" + command, out: os.Stdout}, false
	f := flag.NewFlagSet("autosnap", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.BoolVar(&r.dry, "n", false, "the same as --dry-run")
	f.BoolVar(&r.dry, "dry-run", false, "say what would be done, change nothing")
	f.BoolVar(&r.quiet, "quiet", false, "no output but the log")
	if command == "replicate" {
		f.BoolVar(&r.cron, "cron", false, "the one job is run by its own cron schedule")
		// Its names are two words, which flag doesn't take.
		if i := slices.Index(args, "--job"); i >= 0 {
			names := append(slices.Clone(args[i+1:]), "", "")
			r.only = replNamed(names[0], names[1])
			args = slices.Concat(args[:i], args[min(i+3, len(args)):])
			wrong = r.only == ""
		}
	} else if command == "" {
		f.StringVar(&r.only, "job", "", "one saved schedule now, even one that is off, by its `name`")
	}
	// A mistake must not pass for a run of cron: a script goes by the exit code.
	wrong = f.Parse(args) != nil || f.NArg() > 0 || wrong
	f.Visit(func(one *flag.Flag) { wrong = wrong || one.Name == "job" && r.only == "" })
	if wrong {
		name := "'POOL/DATASET'"
		if command == "replicate" {
			name = "source:POOL/DATASET target:POOL (or remote:SERVER/POOL)"
		}
		fmt.Fprintf(os.Stderr, "Use --job %s\n", name)
		os.Exit(1)
	}
	return r
}

// run does it. Cron throws away what is printed, so whatever ends it early goes in the log.
func (r *runner) run(do func(*runner) int) (code int) {
	const what = "Schedule Run"
	defer func() {
		if wrong := recover(); wrong != nil {
			r.say("ERROR %v", wrong)
			r.ended(r.mark, what, "", fmt.Errorf("%v", wrong))
			code = 1
		}
	}()
	if err := checkSaved(); err != nil {
		r.say("ERROR %v", err)
		r.ended(r.mark, what, "", err)
		return 1
	}
	code = do(r)
	if r.skipped {
		return code
	}
	r.ended(r.mark, "", "", nil)
	return code
}

func plugin(command string, args []string) error {
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	switch command {
	case "request":
		form, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		return runRequest(string(form))
	case "task":
		if err := runTask(arg); err != nil {
			if !stopping() {
				what, of := taskName(arg)
				report(unraid.Message{What: what + " Failed", More: failedAt(of, err), End: unraid.Failed})
			}
			return fmt.Errorf("Error: %w", err)
		}
		return nil
	case "serve":
		if err := serve(arg, os.Getenv("SSH_ORIGINAL_COMMAND")); err != nil {
			return fmt.Errorf("snapshot-browser: %w", err)
		}
		return nil
	case "install":
		if err := checkSaved(); err != nil {
			return err
		}
		return errors.Join(syncAuthorizedKeys(loadRemotes().Accept), loadSettings().writeCheckCron(), loadSettings().writeSanoidCron(), writeReplCron(loadSchedules().Repls))
	case "remove":
		stopRuns(stopWait)
		return syncAuthorizedKeys(nil)
	case "start":
		arrayStarted()
		return nil
	case "stop":
		err := unraid.SetStopping(true)
		stopRuns(stopWait)
		return err
	}
	return fmt.Errorf("unknown command %s", command)
}

// ======== Requests of the pages ========

// A page sends its fields and gets JSON: its answer, {ok}, {msg}, {error}, {inuse}, or {task} for
// what goes on in a task window. Targets are checked against a fresh listing, in a task again.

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
	"props":  propsOf,
	"delete": deleteItem,
	"quota":  countSizes,

	"setprops":     setProps,
	"deletefolder": deleteFolder,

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
	"rewrite":    rewrite,
	"swap":       swap,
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

var tasks = []string{"restore", "replicate", "restorevol", "rollback", "convert", "rewrite", "restoreremote", "deletefolder"}

// taskName says what a task does and to what, for a notification.
func taskName(arg string) (what, of string) {
	raw, _ := base64.RawURLEncoding.DecodeString(arg)
	v, _ := url.ParseQuery(string(raw))
	what = map[string]string{"replicate": "Replication", "rollback": "Rollback", "convert": "Convert", "rewrite": "Rewrite", "deletefolder": "Delete"}[v.Get("cmd")]
	if what == "" {
		what = "Restore"
	}
	rel := v.Get("rel")
	if cmd := v.Get("cmd"); cmd == "convert" || cmd == "deletefolder" { // the folder in it
		rel = strings.TrimPrefix(rel+"/"+v.Get("name"), "/")
	}
	if of = v.Get("path"); rel != "" {
		of = label(v.Get("pool"), rel)
	}
	if to := v.Get("target"); v.Get("cmd") == "replicate" && to != "" {
		if m := remoteRe.FindStringSubmatch(to); m != nil {
			to = m[1] + "/" + m[2]
		}
		of += " to " + to
	}
	return what, of
}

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

// setDestructive: Delete, Rollback and the properties show, and are allowed.
func setDestructive(q *request) (any, error) {
	set := loadSettings()
	set.Destructive = q.on("on")
	return object{"ok": true, "destructive": set.Destructive}, set.save()
}

// setOnMain: the line under each pool on Unraid's Main page (SnapshotManagerAdditions.page).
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

// ======== What the pages show ========

// What the pages show of the pools: they only draw what table and marks answer.

// shown lists a pool for a page: with sizes, and what other pools have of it.
func (p Pool) shown(pools []Pool) (Items, error) {
	items, err := p.list()
	if err != nil {
		return nil, err
	}
	p.readHolds(items)
	if p.FS == "btrfs" {
		p.readSizes(items)
	}
	p.findAway(items, pools)
	// One that can't be read shows nothing shared; pruning stops for that.
	_ = markShared(items, p, pools)
	for _, it := range items {
		for i := range it.Snaps {
			it.Snaps[i].IDs = nil // no page shows them
		}
	}
	return items, nil
}

// ---- The pool tables ----

type tableAnswer struct {
	FS      string              `json:"fs"`
	Items   Items               `json:"items"`
	Hidden  int                 `json:"hidden"`  // how many the exclusions leave out
	Folders map[string][]string `json:"folders"` // rel => the plain folders right in it
	Store   nullable            `json:"store"`   // btrfs: .snapshots, a subvolume too, only to browse
	Quota   nullable            `json:"quota"`   // btrfs: see quotaState
	// Destructive mode is on.
	Destructive bool           `json:"destructive"`
	Targets     []string       `json:"targets"` // the pools here it can replicate to
	Remotes     byName[string] `json:"remotes"` // and those on remote servers
}

func table(q *request) (any, error) {
	p, found := findPool(q.pools, q.Get("pool"))
	if !found {
		return nil, fmt.Errorf("%s is not a btrfs or zfs pool", q.Get("pool"))
	}
	all, err := p.shown(q.pools)
	if err != nil {
		return nil, err
	}
	set := loadSettings().on(p)
	hidden := set.hidden
	a := tableAnswer{FS: p.FS, Items: Items{}, Folders: map[string][]string{}, Destructive: set.Destructive, Targets: p.targets(q.pools), Remotes: loadRemotes().targets(p.FS)}
	for _, it := range all {
		if hidden(it.Rel) {
			a.Hidden++
		} else {
			a.Items = append(a.Items, it)
		}
	}
	if set.bySanoid(p) {
		p.addSanoid(a.Items, set.SanoidConf)
	} else {
		s := loadSchedules()
		for _, it := range a.Items {
			if !it.Recv && it.Prev == "" && it.Rel != store {
				it.Policy = policyFor(s.Jobs, p.ID, it.Rel)
			}
		}
	}
	if q.on("folders") {
		for _, it := range a.Items {
			if it.Mnt != "" && !it.Recv && it.Rel != store {
				if list := plainFolders(it, a.Items, hidden); len(list) > 0 {
					a.Folders[it.Rel] = list
				}
			}
		}
	}
	if p.FS == "btrfs" {
		if dir := p.top() + "/" + store; isDir(dir) {
			a.Store = nullable(dir)
		}
		a.Quota = nullable(p.quotaState())
	}
	return a, nil
}

// plainFolders lists the folders right in an item that Convert could make one of
// its own.
func plainFolders(it *Item, items Items, hidden func(rel string) bool) []string {
	list, not := []string{}, kinds(string(it.Mnt))
	entries, _ := os.ReadDir(string(it.Mnt))
	for _, e := range entries {
		rel := label(it.Rel, e.Name())
		if it.Rel == "" {
			rel = e.Name()
		}
		if e.IsDir() && e.Name()[0] != '.' && items.get(rel) == nil && !hidden(rel) && not[string(it.Mnt)+"/"+e.Name()] == "" {
			list = append(list, e.Name())
		}
	}
	return list
}

const (
	btrfsMagic = 0x9123683e
	zfsMagic   = 0x2fc12fc1
	btrfsInode = 256 // the root of every subvolume
)

// kinds finds the subvolumes (inode 256) and datasets (another device) right in a folder, even
// where the pool isn't known here. Full path => kind.
func kinds(dir string) map[string]string {
	found := map[string]string{}
	dir, err := filepath.EvalSymlinks(dir)
	var fs syscall.Statfs_t
	if err != nil || !unraid.OnPool(dir) || syscall.Statfs(dir, &fs) != nil || fs.Type != btrfsMagic && fs.Type != zfsMagic {
		return found
	}
	var here, st syscall.Stat_t
	if syscall.Stat(dir, &here) != nil {
		return found
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		full := dir + "/" + e.Name()
		if !e.IsDir() || e.Name() == ".zfs" || syscall.Stat(full, &st) != nil {
			continue
		}
		if fs.Type == btrfsMagic && st.Ino == btrfsInode {
			found[full] = "subvolume"
		} else if fs.Type == zfsMagic && st.Dev != here.Dev {
			found[full] = "dataset"
		}
	}
	return found
}

// ---- The file browser ----

type marksAnswer struct {
	Pool    string            `json:"pool"` // "" when the folder is on none
	Pools   []string          `json:"pools"`
	FS      string            `json:"fs"`
	Marks   map[string]string `json:"marks"`   // full path => what it is
	Snapped []string          `json:"snapped"` // those with snapshots, here or on another pool

	// These go by where each is mounted.
	Snaps map[string][]markSnap `json:"snaps"` // oldest first
	Away  map[string][]markCopy `json:"away"`
	Rels  map[string]string     `json:"rels"` // its name on the pool, for what can be snapshotted and sent
	Prev  map[string]string     `json:"prev"` // what a rollback of it set aside, for Revert

	RO []string `json:"ro"` // shown with a lock
	// Received has those with only snapshots here, by where each would be.
	Received    map[string]*ghost `json:"received"`
	Destructive bool              `json:"destructive"`
	Targets     []string          `json:"targets"`
	Remotes     byName[string]    `json:"remotes"`
}

type markSnap struct {
	Name    string   `json:"name"`
	Path    nullable `json:"path"`
	Used    *int64   `json:"used"`
	Created int64    `json:"created"`
	Taken   int64    `json:"taken"`
	Ahead   bool     `json:"ahead"`
}

// markCopy is one that can be picked to restore from. Here is what this pool
// calls the same snapshot, when it has it.
type markCopy struct {
	Key     string   `json:"key"`
	Name    string   `json:"name"`
	Pool    string   `json:"pool"`
	Created int64    `json:"created"`
	Taken   int64    `json:"taken"`
	Here    nullable `json:"here"`
}

// ghost is one with only snapshots here, received or of a deleted subvolume, and
// nothing writable in its place. In is the folder that shows it.
type ghost struct {
	Rel     string     `json:"rel"`
	Fetched nullable   `json:"fetched"`
	In      string     `json:"in"`
	Snaps   []markCopy `json:"snaps"`
}

func marks(q *request) (any, error) {
	path := q.Get("path")
	a := marksAnswer{Pools: []string{}, Marks: kinds(path), Snapped: []string{}, Snaps: map[string][]markSnap{},
		Away: map[string][]markCopy{}, Rels: map[string]string{}, Prev: map[string]string{}, RO: []string{},
		Received: map[string]*ghost{}, Targets: []string{}, Remotes: byName[string]{}}
	for _, p := range q.pools {
		a.Pools = append(a.Pools, p.ID)
	}
	p, found := poolOf(q.pools, path)
	if q.Has("pool") {
		p, found = findPool(q.pools, q.Get("pool"))
	}
	if !found {
		return a, nil
	}
	items, err := p.shown(q.pools)
	if err != nil {
		return nil, err
	}
	a.Remotes = loadRemotes().targets(p.FS)
	a.Pool, a.FS, a.Destructive, a.Targets = p.ID, p.FS, loadSettings().Destructive, p.targets(q.pools)
	if dir := p.top() + "/" + store; p.FS == "btrfs" && isDir(dir) {
		a.Marks[dir] = "store"
	}
	for _, it := range items {
		a.add(it, p, items)
	}
	return a, nil
}

func (a *marksAnswer) add(it *Item, p Pool, items Items) {
	mnt := string(it.Mnt)
	for _, s := range it.Snaps {
		if s.Path == "" {
			continue
		}
		a.Marks[string(s.Path)] = "snapshot"
		if s.RO {
			a.RO = append(a.RO, string(s.Path))
		}
		if mnt != "" {
			a.Snaps[mnt] = append(a.Snaps[mnt], markSnap{s.Name, s.Path, s.Used, s.Created, s.Taken, s.Ahead})
		}
	}
	if mnt == "" {
		if place := it.wouldBe(p, items); place != "" && it.Recv && len(it.Snaps) > 0 {
			a.Received[place] = newGhost(it, p, place)
		}
		return
	}
	if it.Rel != "" {
		a.Marks[mnt] = p.kind()
	}
	if it.RO {
		a.RO = append(a.RO, mnt)
	}
	if len(it.Away) > 0 {
		a.Away[mnt] = it.copies()
	}
	if len(it.Away) > 0 || len(a.Snaps[mnt]) > 0 {
		a.Snapped = append(a.Snapped, mnt)
	}
	if !it.Recv && it.Rel != store {
		a.Rels[mnt] = it.Rel
	}
	for _, old := range items {
		if old.Prev != "" && old.Prev == it.Rel {
			a.Prev[mnt] = old.Rel
			break
		}
	}
}

// wouldBe: where one that isn't mounted would be. A fetched one is in the place
// of what it is of, unless that is live: then it is only in the pool's table.
func (it *Item) wouldBe(p Pool, items Items) string {
	switch {
	case it.Fetched != "" && items.get(it.Fetched) != nil:
		return ""
	case it.Fetched != "":
		return p.top() + "/" + it.Fetched
	case p.FS == "zfs":
		return string(it.place)
	}
	return p.top() + "/" + it.Rel
}

// newGhost is shown in the folder it would be in, or the closest above that is there: a remote
// server's folder is often only there once something is restored.
func newGhost(it *Item, p Pool, place string) *ghost {
	g := &ghost{Rel: it.Rel, Fetched: nullable(it.Fetched), In: filepath.Dir(place), Snaps: []markCopy{}}
	for !isDir(g.In) {
		g.In = filepath.Dir(g.In)
	}
	for _, s := range it.Snaps {
		g.Snaps = append(g.Snaps, markCopy{Key: s.Name, Name: s.Name, Pool: p.ID, Created: s.Created, Taken: s.Taken})
	}
	g.Snaps = append(g.Snaps, it.copies()...)
	return g
}

// copies lists the ones on other pools.
func (it *Item) copies() []markCopy {
	list := []markCopy{}
	for _, c := range it.Away {
		m := markCopy{Key: c.key(), Name: c.Name, Pool: c.Pool, Created: c.Created, Taken: c.Created}
		for _, s := range it.Snaps {
			if s.As[c.Pool] == c.Name {
				m.Here = nullable(s.Name)
				break
			}
		}
		list = append(list, m)
	}
	return list
}
