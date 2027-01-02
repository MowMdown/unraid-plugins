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

const stopWaitTime = 20 * time.Second

func main() {
	args := os.Args[1:]
	command := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	heedSignals()
	if runJob, ok := map[string]func(*runner) int{"": (*runner).runSnapshotJobs, "replicate": (*runner).runReplications, "sanoid": (*runner).runSanoidPools}[command]; ok {
		os.Exit(parseRunOptions(command, args).runLogged(runJob))
	}
	if err := runCommandLine(command, args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func parseRunOptions(command string, args []string) *runner {
	run, isWrong := &runner{markPath: "run:" + command, output: os.Stdout}, false
	flags := flag.NewFlagSet("autosnap", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&run.isDryRun, "n", false, "the same as --dry-run")
	flags.BoolVar(&run.isDryRun, "dry-run", false, "say what would be done, change nothing")
	flags.BoolVar(&run.isQuiet, "quiet", false, "no output but the log")
	if command == "replicate" {
		flags.BoolVar(&run.isCronRun, "cron", false, "the one job is run by its own cron schedule")
		// Its names are two words, which flag doesn't take.
		if i := slices.Index(args, "--job"); i >= 0 {
			names := append(slices.Clone(args[i+1:]), "", "")
			run.onlyKey = parseReplicationArguments(names[0], names[1])
			args = slices.Concat(args[:i], args[min(i+3, len(args)):])
			isWrong = run.onlyKey == ""
		}
	} else if command == "" {
		flags.StringVar(&run.onlyKey, "job", "", "one saved schedule now, even one that is off, by its `name`")
	}
	// A mistake must not pass for a run of cron: a script goes by the exit code.
	isWrong = flags.Parse(args) != nil || flags.NArg() > 0 || isWrong
	flags.Visit(func(option *flag.Flag) { isWrong = isWrong || option.Name == "job" && run.onlyKey == "" })
	if isWrong {
		name := "'POOL/DATASET'"
		if command == "replicate" {
			name = "source:POOL/DATASET target:POOL (or remote:SERVER/POOL)"
		}
		fmt.Fprintf(os.Stderr, "Use --job %s\n", name)
		os.Exit(1)
	}
	return run
}

// runLogged does it. Cron throws away what is printed, so whatever ends it early goes in the log.
func (r *runner) runLogged(runJob func(*runner) int) (exitCode int) {
	const runName = "Schedule Run"
	defer func() {
		if panicValue := recover(); panicValue != nil {
			r.writeLogLine("ERROR %v", panicValue)
			r.reportRunResult(r.markPath, runName, "", fmt.Errorf("%v", panicValue))
			exitCode = 1
		}
	}()
	if err := checkSavedSettings(); err != nil {
		r.writeLogLine("ERROR %v", err)
		r.reportRunResult(r.markPath, runName, "", err)
		return 1
	}
	exitCode = runJob(r)
	if r.isSkipped {
		return exitCode
	}
	r.reportRunResult(r.markPath, "", "", nil)
	return exitCode
}

func runCommandLine(command string, args []string) error {
	argument := ""
	if len(args) > 0 {
		argument = args[0]
	}
	switch command {
	case "request":
		form, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		return runRequest(string(form))
	case "task":
		if err := runTask(argument); err != nil {
			if !isStopping() {
				taskName, itemName := describeTask(argument)
				reportResult(unraid.Message{What: taskName + " Failed", More: failureText(itemName, err), End: unraid.Failed})
			}
			return fmt.Errorf("Error: %w", err)
		}
		return nil
	case "serve":
		if err := serveRequest(argument, os.Getenv("SSH_ORIGINAL_COMMAND")); err != nil {
			return fmt.Errorf("snapshot-browser: %w", err)
		}
		return nil
	case "install":
		if err := checkSavedSettings(); err != nil {
			return err
		}
		return errors.Join(syncAuthorizedKeys(readRemotes().Accept), readSettings().writeScheduleCron(), readSettings().writeSanoidCron(), writeReplicationCron(readSchedules().Repls))
	case "remove":
		stopRuns(stopWaitTime)
		return syncAuthorizedKeys(nil)
	case "start":
		cleanAfterStart()
		return nil
	case "stop":
		err := unraid.SetStopping(true)
		stopRuns(stopWaitTime)
		return err
	}
	return fmt.Errorf("unknown command %s", command)
}

// ======== Requests of the pages ========

// A page gets JSON: its answer, {ok}, {msg}, {error}, {inuse}, {locked}, or {task} for a task window.
// Targets are checked against a fresh listing, in a task again.

type request struct {
	url.Values
	command string
	isTask  bool // it runs as a task: what it does shows in the window

	pools []Pool
	// For those that are about one pool:
	pool     Pool
	items    Items
	relPath  string // what most work on: a subvolume or dataset (item, nil when unknown)
	item     *Item
	snapshot *Snapshot // and one of its snapshots
	poolCopy *Copy     // or a copy on another pool to work from
	newName  string    // a new name
}

type handler func(req *request) (any, error)

// Those that are about no pool, or find it themselves.
var generalActions = map[string]handler{
	"pools":       showPools,
	"settings":    saveExclusions,
	"destructive": saveDestructive,
	"onmain":      saveOnMain,

	"schedules":      showSchedules,
	"saveschedules":  savePostedSchedules,
	"runschedule":    runSnapshotSchedule,
	"runrepl":        runReplicationSchedule,
	"sanoid":         saveSanoidSettings,
	"sanoidconf":     showSanoidConfig,
	"savesanoidconf": saveSanoidConfig,
	"sanoidpreview":  previewSanoidRun,

	"remotes":       showServers,
	"saveremotes":   saveServerTab,
	"testremote":    testServer,
	"remotetargets": showRemoteTargets,
	"remotebases":   func(req *request) (any, error) { return listRemoteBases(req.isFieldSet("refresh")), nil },
	"remoteinv":     showRemoteCopies,
	"restoreremote": restoreRemoteCopy,

	"list":  showPoolTable,
	"marks": showFileMarks,
}

var poolActions = map[string]handler{
	"history":  listDeleted,
	"versions": listFileVersions,
	"download": downloadFile,
	"restore":  restoreFile,
	"diff":     diffSnapshots,

	"create": createItem,
	"rename": renameItem,
	"props":  showProperties,
	"delete": deleteItem,
	"quota":  btrfsEnableQuota,

	"setprops":     saveProperties,
	"deletefolder": deleteFolder,

	"snapshot":    takeItemSnapshot,
	"snapshots":   takeManySnapshots,
	"renamesnap":  renameSnapshot,
	"hold":        holdSnapshot,
	"release":     releaseSnapshot,
	"releasesent": releaseSnapshot,
	"deletesnap":  deleteItemSnapshot,
	"deletesnaps": deleteSnapshots,

	"restorevol": createFromSnapshot,
	"rollback":   rollbackItem,
	"revert":     zfsRevert,
	"replicate":  replicateItem,
	"convert":    convertFolder,
	"rewrite":    zfsRewrite,
	"swap":       zfsSwap,
}

var (
	errArrayStopping = errors.New("The array is stopping")
	okReply          = jsonObject{"ok": true}
)

func messageReply(format string, args ...any) jsonObject {
	return jsonObject{"msg": fmt.Sprintf(format, args...)}
}

// isFieldSet: a tick, or any field that isn't empty or 0.
func (q *request) isFieldSet(field string) bool { return q.Get(field) != "" && q.Get(field) != "0" }

// readFields reads fields that hold JSON: each name, then what to read it into.
func (q *request) readFields(fields ...any) error {
	for i := 0; i < len(fields); i += 2 {
		name := fields[i].(string)
		if err := json.Unmarshal([]byte(q.Get(name)), fields[i+1]); err != nil {
			return fmt.Errorf("Bad %s: %w", name, err)
		}
	}
	return nil
}

// printToTask writes a line to the task window.
func (q *request) printToTask(format string, args ...any) {
	if q.isTask {
		fmt.Printf(format+"\n", args...)
	}
}

// runAction does the request. Its error can be a useWarning.
func (q *request) runAction() (any, error) {
	if err := checkSavedSettings(); err != nil {
		return nil, err
	}
	q.command, q.pools = q.Get("cmd"), listPools()
	if action := generalActions[q.command]; action != nil {
		return action(q)
	}
	action := poolActions[q.command]
	if action == nil {
		return nil, errors.New("Unknown command")
	}
	if err := q.findRequestedPool(); err != nil {
		return nil, err
	}
	return action(q)
}

func (q *request) findRequestedPool() error {
	var isFound bool
	if q.pool, isFound = findPool(q.pools, q.Get("pool")); !q.Has("pool") {
		// The file browser sends only a path.
		q.pool, isFound = findPathPool(q.pools, q.Get("path"))
	}
	if !isFound {
		return fmt.Errorf("%s is not a btrfs or zfs pool", q.Get("pool"))
	}
	var err error
	if q.items, err = q.pool.listItems(); err != nil {
		return err
	}
	q.pool.zfsReadHolds(q.items)
	if !q.isFieldSet("here") { // History leaves out copies on other pools
		q.pool.btrfsListCopies(q.items, q.pools)
	}
	q.relPath, q.item, q.newName = q.Get("rel"), q.items.findItem(q.Get("rel")), strings.TrimSpace(q.Get("name"))
	if q.item != nil {
		q.snapshot = q.item.Snaps.findSnapshot(q.Get("snap"))
		q.poolCopy = q.item.Away.findCopy(q.Get("snap"))
	}
	return nil
}

func (snaps Snapshots) findSnapshot(snapshotName string) *Snapshot {
	for i := range snaps {
		if snaps[i].Name == snapshotName {
			return &snaps[i]
		}
	}
	return nil
}

func (copies Copies) findCopy(key string) *Copy {
	for i := range copies {
		if copies[i].copyKey() == key {
			return &copies[i]
		}
	}
	return nil
}

// isLiveItem: it is about a subvolume or dataset that is there, not only its snapshots.
func (q *request) isLiveItem() bool { return q.item != nil && !q.item.Orphan }

// itemName is how messages name an item.
func (q *request) itemName(relPath string) string {
	if relPath == "" {
		return q.pool.ID
	}
	return relPath
}

// ---- Tasks ----

func (q *request) startTask(fields ...string) any {
	values := url.Values{"cmd": {q.command}}
	if q.pool.ID != "" {
		values.Set("pool", q.pool.ID)
	}
	for _, field := range fields {
		if q.Has(field) {
			values.Set(field, q.Get(field))
		}
	}
	return jsonObject{"task": unraid.TaskCommand(base64.RawURLEncoding.EncodeToString([]byte(values.Encode())))}
}

var taskCommands = []string{"restore", "replicate", "restorevol", "rollback", "convert", "rewrite", "restoreremote", "deletefolder"}

// describeTask says what a task does and to what, for a notification.
func describeTask(argument string) (taskName, itemName string) {
	raw, _ := base64.RawURLEncoding.DecodeString(argument)
	values, _ := url.ParseQuery(string(raw))
	taskName = map[string]string{"replicate": "Replication", "rollback": "Rollback", "convert": "Convert", "rewrite": "Rewrite", "deletefolder": "Delete"}[values.Get("cmd")]
	if taskName == "" {
		taskName = "Restore"
	}
	relPath := values.Get("rel")
	if command := values.Get("cmd"); command == "convert" || command == "deletefolder" { // the folder in it
		relPath = strings.TrimPrefix(relPath+"/"+values.Get("name"), "/")
	}
	if itemName = values.Get("path"); relPath != "" {
		itemName = poolItemName(values.Get("pool"), relPath)
	}
	if targetName := values.Get("target"); values.Get("cmd") == "replicate" && targetName != "" {
		if match := remoteTargetPattern.FindStringSubmatch(targetName); match != nil {
			targetName = match[1] + "/" + match[2]
		}
		itemName += " to " + targetName
	}
	return taskName, itemName
}

// runTask does one, and says how it ended as its last line.
func runTask(argument string) error {
	raw, err := base64.RawURLEncoding.DecodeString(argument)
	if err != nil {
		return errors.New("bad arguments")
	}
	values, err := url.ParseQuery(string(raw))
	if err != nil || !slices.Contains(taskCommands, values.Get("cmd")) {
		return errors.New("bad arguments")
	}
	req := &request{Values: values, isTask: true}
	answer, err := req.runAction()
	if err != nil {
		return err
	}
	if reply, _ := answer.(jsonObject); reply["msg"] != nil {
		req.printToTask("%s", reply["msg"])
	}
	return nil
}

// runRequest answers the one on stdin, whose fields are form-encoded.
func runRequest(form string) error {
	values, err := url.ParseQuery(form)
	if err != nil {
		return err
	}
	answer, err := (&request{Values: values}).runAction()
	var warning useWarning
	var keyRequest passphraseRequest
	switch {
	case errors.As(err, &warning):
		answer = warning
	case errors.As(err, &keyRequest):
		answer = keyRequest
	case err != nil:
		answer = jsonObject{"error": err.Error()}
	}
	return sendReply(answer)
}

// useWarning is what could go wrong, and why. The page sends it again with force to go on.
type useWarning struct {
	List  []string `json:"inuse"`
	Title string   `json:"title"`
	Risk  string   `json:"risk"`
}

func (u useWarning) Error() string { return u.Title + ": " + strings.Join(u.List, ", ") }

func (q *request) warnUser(title string, details []string, riskText string) error {
	if q.isTask || q.isFieldSet("force") || len(details) == 0 {
		return nil
	}
	return useWarning{details, title, riskText}
}

// ---- The first tab, and settings ----

func showPools(req *request) (any, error) {
	poolIds := []string{}
	for _, pool := range req.pools {
		poolIds = append(poolIds, pool.ID)
	}
	slices.SortFunc(poolIds, func(firstId, secondId string) int { return compareNames(path.Base(firstId), path.Base(secondId)) })
	return jsonObject{"pools": poolIds, "settings": readSettings()}, nil
}

// saveExclusions: what the tables and recursive schedules leave out.
func saveExclusions(req *request) (any, error) {
	settings := readSettings()
	settings.HideDocker, settings.Hide = req.isFieldSet("hide_docker"), []string{}
	for _, line := range splitLines(req.Get("hide")) {
		if line = strings.TrimSpace(line); line != "" {
			settings.Hide = append(settings.Hide, line)
		}
	}
	return jsonObject{"ok": true, "settings": settings}, settings.writeSettings()
}

// saveDestructive: Delete, Rollback and the properties show, and are allowed.
func saveDestructive(req *request) (any, error) {
	settings := readSettings()
	settings.Destructive = req.isFieldSet("on")
	return jsonObject{"ok": true, "destructive": settings.Destructive}, settings.writeSettings()
}

// saveOnMain: the line under each pool on Unraid's Main page (SnapshotManagerAdditions.page).
func saveOnMain(req *request) (any, error) {
	settings := readSettings()
	settings.Main = req.isFieldSet("on")
	return okReply, settings.writeSettings()
}

// compareNames compares names as people sort them: disk2 before disk10, and case aside.
func compareNames(firstName, secondName string) int {
	firstName, secondName = strings.ToLower(firstName), strings.ToLower(secondName)
	leadingDigits := func(text string) string {
		return text[:len(text)-len(strings.TrimLeft(text, "0123456789"))]
	}
	for firstName != "" && secondName != "" {
		if firstNumber, secondNumber := leadingDigits(firstName), leadingDigits(secondName); firstNumber != "" && secondNumber != "" {
			firstName, secondName = firstName[len(firstNumber):], secondName[len(secondNumber):]
			firstNumber, secondNumber = strings.TrimLeft(firstNumber, "0"), strings.TrimLeft(secondNumber, "0")
			if len(firstNumber) != len(secondNumber) {
				return len(firstNumber) - len(secondNumber)
			}
			if order := strings.Compare(firstNumber, secondNumber); order != 0 {
				return order
			}
			continue
		}
		if firstName[0] != secondName[0] {
			return int(firstName[0]) - int(secondName[0])
		}
		firstName, secondName = firstName[1:], secondName[1:]
	}
	return len(firstName) - len(secondName)
}

// ======== What the pages show ========

// listShownItems lists a pool for a page: with sizes, and what other pools have of it.
func (p Pool) listShownItems(pools []Pool) (Items, error) {
	items, err := p.listItems()
	if err != nil {
		return nil, err
	}
	p.zfsReadHolds(items)
	if p.FS == "btrfs" {
		p.btrfsReadSizes(items)
	}
	p.btrfsListCopies(items, pools)
	// One that can't be read shows nothing shared; pruning stops for that.
	_ = markSharedSnapshots(items, p, pools)
	for _, item := range items {
		for i := range item.Snaps {
			item.Snaps[i].IDs = nil // no page shows them
		}
	}
	return items, nil
}

// ---- The pool tables ----

type tableAnswer struct {
	FS          string              `json:"fs"`
	Items       Items               `json:"items"`
	Hidden      int                 `json:"hidden"`  // how many the exclusions leave out
	Folders     map[string][]string `json:"folders"` // rel => the plain folders right in it
	Store       nullableText        `json:"store"`   // btrfs: .snapshots, a subvolume too, only to browse
	Quota       nullableText        `json:"quota"`   // btrfs: see btrfsQuotaState
	Destructive bool                `json:"destructive"`
	Targets     []string            `json:"targets"` // the pools here it can replicate to
	Remotes     orderedMap[string]  `json:"remotes"` // and those on remote servers
}

func showPoolTable(req *request) (any, error) {
	pool, isFound := findPool(req.pools, req.Get("pool"))
	if !isFound {
		return nil, fmt.Errorf("%s is not a btrfs or zfs pool", req.Get("pool"))
	}
	allItems, err := pool.listShownItems(req.pools)
	if err != nil {
		return nil, err
	}
	settings := readSettings().forPool(pool)
	isHidden := settings.isHiddenItem
	answer := tableAnswer{FS: pool.FS, Items: Items{}, Folders: map[string][]string{}, Destructive: settings.Destructive, Targets: pool.listLocalTargets(req.pools), Remotes: readRemotes().listRemoteTargets(pool.FS)}
	for _, item := range allItems {
		if isHidden(item.Rel) {
			answer.Hidden++
		} else {
			answer.Items = append(answer.Items, item)
		}
	}
	if settings.isSanoidPool(pool) {
		pool.addSanoidPolicies(answer.Items, settings.SanoidConf)
	} else {
		schedules := readSchedules()
		for _, item := range answer.Items {
			if !item.Recv && item.Prev == "" && item.Rel != storeName {
				item.Policy = findPolicy(schedules.Jobs, pool.ID, item.Rel)
			}
		}
	}
	if req.isFieldSet("folders") {
		for _, item := range answer.Items {
			if item.Mnt != "" && !item.Recv && item.Rel != storeName {
				if folderNames := listPlainFolders(item, answer.Items, isHidden); len(folderNames) > 0 {
					answer.Folders[item.Rel] = folderNames
				}
			}
		}
	}
	if pool.FS == "btrfs" {
		if folderPath := pool.rootPath() + "/" + storeName; folderExists(folderPath) {
			answer.Store = nullableText(folderPath)
		}
		answer.Quota = nullableText(pool.btrfsQuotaState())
	}
	return answer, nil
}

// listPlainFolders lists the folders right in an item that Convert could change.
func listPlainFolders(item *Item, items Items, isHidden func(relPath string) bool) []string {
	folderNames, childTypes := []string{}, listChildTypes(string(item.Mnt))
	entries, _ := os.ReadDir(string(item.Mnt))
	for _, entry := range entries {
		relPath := poolItemName(item.Rel, entry.Name())
		if item.Rel == "" {
			relPath = entry.Name()
		}
		if entry.IsDir() && entry.Name()[0] != '.' && items.findItem(relPath) == nil && !isHidden(relPath) && childTypes[string(item.Mnt)+"/"+entry.Name()] == "" {
			folderNames = append(folderNames, entry.Name())
		}
	}
	return folderNames
}

// listChildTypes finds the subvolumes (inode 256) and datasets (another device) right in a folder.
func listChildTypes(folderPath string) map[string]string {
	typeByPath := map[string]string{}
	folderPath, err := filepath.EvalSymlinks(folderPath)
	var space syscall.Statfs_t
	if err != nil || !unraid.IsPoolPath(folderPath) || syscall.Statfs(folderPath, &space) != nil || space.Type != btrfsMagic && space.Type != zfsMagic {
		return typeByPath
	}
	var folderInfo, info syscall.Stat_t
	if syscall.Stat(folderPath, &folderInfo) != nil {
		return typeByPath
	}
	entries, _ := os.ReadDir(folderPath)
	for _, entry := range entries {
		fullPath := folderPath + "/" + entry.Name()
		if !entry.IsDir() || entry.Name() == ".zfs" || syscall.Stat(fullPath, &info) != nil {
			continue
		}
		if space.Type == btrfsMagic && info.Ino == btrfsInode {
			typeByPath[fullPath] = "subvolume"
		} else if space.Type == zfsMagic && info.Dev != folderInfo.Dev {
			typeByPath[fullPath] = "dataset"
		}
	}
	return typeByPath
}

// ---- The file browser ----

type marksAnswer struct {
	Pool    string            `json:"pool"` // "" when the folder is on none
	Pools   []string          `json:"pools"`
	FS      string            `json:"fs"`
	Marks   map[string]string `json:"marks"`   // full path => what it is
	Snapped []string          `json:"snapped"` // those with snapshots, here or on another pool

	// These go by where each is mounted.
	Snaps map[string][]markedSnapshot `json:"snaps"` // oldest first
	Away  map[string][]restorableCopy `json:"away"`
	Rels  map[string]string           `json:"rels"` // its name on the pool, for what can be snapshotted and sent
	Prev  map[string]string           `json:"prev"` // what a rollback of it set aside, for Revert

	RO []string `json:"ro"` // shown with a lock
	// Received has those with only snapshots here, by where each would be.
	Received    map[string]*snapshotsOnlyItem `json:"received"`
	Destructive bool                          `json:"destructive"`
	Targets     []string                      `json:"targets"`
	Remotes     orderedMap[string]            `json:"remotes"`
}

type markedSnapshot struct {
	Name    string       `json:"name"`
	Path    nullableText `json:"path"`
	Used    *int64       `json:"used"`
	Created int64        `json:"created"`
	Taken   int64        `json:"taken"`
	Ahead   bool         `json:"ahead"`
}

// restorableCopy is one to restore from. Here is this pool's name for the same snapshot.
type restorableCopy struct {
	Key     string       `json:"key"`
	Name    string       `json:"name"`
	Pool    string       `json:"pool"`
	Created int64        `json:"created"`
	Taken   int64        `json:"taken"`
	Here    nullableText `json:"here"`
}

// snapshotsOnlyItem is one with only snapshots here, and nothing writable in its place.
type snapshotsOnlyItem struct {
	Rel     string           `json:"rel"`
	Fetched nullableText     `json:"fetched"`
	In      string           `json:"in"`
	Snaps   []restorableCopy `json:"snaps"`
}

func showFileMarks(req *request) (any, error) {
	itemPath := req.Get("path")
	answer := marksAnswer{Pools: []string{}, Marks: listChildTypes(itemPath), Snapped: []string{}, Snaps: map[string][]markedSnapshot{},
		Away: map[string][]restorableCopy{}, Rels: map[string]string{}, Prev: map[string]string{}, RO: []string{},
		Received: map[string]*snapshotsOnlyItem{}, Targets: []string{}, Remotes: orderedMap[string]{}}
	for _, pool := range req.pools {
		answer.Pools = append(answer.Pools, pool.ID)
	}
	pool, isFound := findPathPool(req.pools, itemPath)
	if req.Has("pool") {
		pool, isFound = findPool(req.pools, req.Get("pool"))
	}
	if !isFound {
		return answer, nil
	}
	items, err := pool.listShownItems(req.pools)
	if err != nil {
		return nil, err
	}
	answer.Remotes = readRemotes().listRemoteTargets(pool.FS)
	answer.Pool, answer.FS, answer.Destructive, answer.Targets = pool.ID, pool.FS, readSettings().Destructive, pool.listLocalTargets(req.pools)
	if folderPath := pool.rootPath() + "/" + storeName; pool.FS == "btrfs" && folderExists(folderPath) {
		answer.Marks[folderPath] = "store"
	}
	for _, item := range items {
		answer.addItem(item, pool, items)
	}
	return answer, nil
}

func (a *marksAnswer) addItem(item *Item, pool Pool, items Items) {
	mountPath := string(item.Mnt)
	for _, snapshot := range item.Snaps {
		if snapshot.Path == "" {
			continue
		}
		a.Marks[string(snapshot.Path)] = "snapshot"
		if snapshot.RO {
			a.RO = append(a.RO, string(snapshot.Path))
		}
		if mountPath != "" {
			a.Snaps[mountPath] = append(a.Snaps[mountPath], markedSnapshot{snapshot.Name, snapshot.Path, snapshot.Used, snapshot.Created, snapshot.Taken, snapshot.Ahead})
		}
	}
	if mountPath == "" {
		if expectedPath := item.expectedPath(pool, items); expectedPath != "" && item.Recv && len(item.Snaps) > 0 {
			a.Received[expectedPath] = makeSnapshotsOnlyItem(item, pool, expectedPath)
		}
		return
	}
	if item.Rel != "" {
		a.Marks[mountPath] = pool.itemKind()
	}
	if item.RO {
		a.RO = append(a.RO, mountPath)
	}
	if len(item.Away) > 0 {
		a.Away[mountPath] = item.listRestorableCopies()
	}
	if len(item.Away) > 0 || len(a.Snaps[mountPath]) > 0 {
		a.Snapped = append(a.Snapped, mountPath)
	}
	if !item.Recv && item.Rel != storeName {
		a.Rels[mountPath] = item.Rel
	}
	for _, oldItem := range items {
		if oldItem.Prev != "" && oldItem.Prev == item.Rel {
			a.Prev[mountPath] = oldItem.Rel
			break
		}
	}
}

// expectedPath: where one that isn't mounted would be. A fetched one takes the place of what it is of,
// unless that is live.
func (it *Item) expectedPath(pool Pool, items Items) string {
	switch {
	case it.Fetched != "" && items.findItem(it.Fetched) != nil:
		return ""
	case it.Fetched != "":
		return pool.rootPath() + "/" + it.Fetched
	case pool.FS == "zfs":
		return string(it.displayPath)
	}
	return pool.rootPath() + "/" + it.Rel
}

// makeSnapshotsOnlyItem is shown in the folder it would be in, or the closest above that is there.
func makeSnapshotsOnlyItem(item *Item, pool Pool, expectedPath string) *snapshotsOnlyItem {
	onlyItem := &snapshotsOnlyItem{Rel: item.Rel, Fetched: nullableText(item.Fetched), In: filepath.Dir(expectedPath), Snaps: []restorableCopy{}}
	for !folderExists(onlyItem.In) {
		onlyItem.In = filepath.Dir(onlyItem.In)
	}
	for _, snapshot := range item.Snaps {
		onlyItem.Snaps = append(onlyItem.Snaps, restorableCopy{Key: snapshot.Name, Name: snapshot.Name, Pool: pool.ID, Created: snapshot.Created, Taken: snapshot.Taken})
	}
	onlyItem.Snaps = append(onlyItem.Snaps, item.listRestorableCopies()...)
	return onlyItem
}

func (it *Item) listRestorableCopies() []restorableCopy {
	copies := []restorableCopy{}
	for _, copy := range it.Away {
		restorable := restorableCopy{Key: copy.copyKey(), Name: copy.Name, Pool: copy.Pool, Created: copy.Created, Taken: copy.Created}
		for _, snapshot := range it.Snaps {
			if snapshot.As[copy.Pool] == copy.Name {
				restorable.Here = nullableText(snapshot.Name)
				break
			}
		}
		copies = append(copies, restorable)
	}
	return copies
}
