package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// ======== Policies ========

// The rules of a policy. Nothing here runs a command or reads a file.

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

func (k *Keep) periodCount(period string) *int {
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

// timeStampPattern matches the time in a snapshot name: YYYYMMDD-HHMMSS, or sanoid's YYYY-MM-DD_HH:MM:SS.
const timeStampPattern = `(\d{8}-\d{6}|\d{4}-\d\d-\d\d_\d\d[-:]\d\d[-:]\d\d)`

var (
	autosnapPattern  = regexp.MustCompile(`^autosnap_` + timeStampPattern + `_([a-z]+)$`)
	namedTimePattern = regexp.MustCompile(`^(?:autosnap|manual|rollback)_` + timeStampPattern + `(?:_[a-z]+)?$`)
	notDigitsPattern = regexp.MustCompile(`\D`)
)

// parseTimeStamp reads a stamp, which is in local time.
func parseTimeStamp(stampText string) (int64, bool) {
	when, err := time.ParseInLocation("20060102150405", notDigitsPattern.ReplaceAllString(stampText, ""), time.Local)
	return when.Unix(), err == nil
}

// parseAutosnapName gives an autosnap's period and time. For sanoid's names the time zfs recorded counts,
// as it may name in UTC.
func (s Snapshot) parseAutosnapName() (period string, takenTime int64, ok bool) {
	match := autosnapPattern.FindStringSubmatch(btrfsUnbasedName(s.Name)) // a base counts as the autosnap it is
	if match == nil {
		return "", 0, false
	}
	for _, knownPeriod := range periods {
		if match[2] == knownPeriod || match[2] == knownPeriod[:1] || match[2] == "frequently" && knownPeriod == "frequent" {
			period = knownPeriod
		}
	}
	takenTime, ok = parseTimeStamp(match[1])
	if match[1][4] == '-' && s.Taken != 0 {
		takenTime, ok = s.Taken, true
	}
	return period, takenTime, ok && period != ""
}

func autosnapName(when time.Time, period, fs string) string {
	if fs == "zfs" {
		if period == "frequent" {
			period = "frequently"
		}
		return "autosnap_" + when.Format("2006-01-02_15:04:05") + "_" + period
	}
	return "autosnap_" + when.Format("20060102-150405") + "_" + period[:1]
}

// timeFromName is when a snapshot was taken by its name, held or not.
func timeFromName(snapshotName string) (int64, bool) {
	if match := namedTimePattern.FindStringSubmatch(btrfsPlainName(snapshotName)); match != nil {
		return parseTimeStamp(match[1])
	}
	return 0, false
}

// periodStart is when the period holding that time began. Weeks start on Sunday.
// Frequent is every time the Policy Engine timer comes.
func periodStart(period string, when time.Time) int64 {
	year, month, dayNumber := when.Date()
	date := time.Date(year, month, dayNumber, 0, 0, 0, 0, when.Location())
	switch period {
	case "frequent":
		return lastCronTime(cmp.Or(readSettings().SanoidCron, sanoidCronFile), when)
	case "hourly":
		return time.Date(year, month, dayNumber, when.Hour(), 0, 0, 0, when.Location()).Unix()
	case "weekly":
		return time.Date(year, month, dayNumber-int(when.Weekday()), 0, 0, 0, 0, when.Location()).Unix()
	case "monthly":
		return time.Date(year, month, 1, 0, 0, 0, 0, when.Location()).Unix()
	case "yearly":
		return time.Date(year, 1, 1, 0, 0, 0, 0, when.Location()).Unix()
	}
	return date.Unix()
}

// listDuePeriods lists the periods that are kept, with no snapshot since the period began.
func listDuePeriods(keep Keep, snapshots []Snapshot, currentTime time.Time) []string {
	newestTimes := map[string]int64{}
	for _, snapshot := range snapshots {
		snapshot.Name = btrfsPlainName(snapshot.Name)
		if period, takenTime, ok := snapshot.parseAutosnapName(); ok && takenTime > newestTimes[period] {
			newestTimes[period] = takenTime
		}
	}
	duePeriods := []string{}
	for _, period := range periods {
		if *keep.periodCount(period) > 0 && newestTimes[period] < periodStart(period, currentTime) {
			duePeriods = append(duePeriods, period)
		}
	}
	return duePeriods
}

// listExpiredSnapshots lists the autosnaps past each period's count, oldest first. Received ones are skipped;
// held ones, bases and the newest count but are never listed. isSorted: oldest first already.
func listExpiredSnapshots(keep Keep, snapshots []Snapshot, isSorted bool) []string {
	type datedSnapshot struct {
		Snapshot
		takenTime int64
	}
	snapshotsByPeriod, datedSnapshots := map[string][]datedSnapshot{}, []datedSnapshot{}
	for i, dated := range snapshots {
		if period, takenTime, ok := dated.parseAutosnapName(); ok && !dated.Recv {
			if isSorted {
				takenTime = int64(i)
			}
			snapshotsByPeriod[period] = append(snapshotsByPeriod[period], datedSnapshot{dated, takenTime})
			datedSnapshots = append(datedSnapshots, datedSnapshot{dated, takenTime})
		}
	}
	sort.SliceStable(datedSnapshots, func(i, j int) bool { return datedSnapshots[i].takenTime > datedSnapshots[j].takenTime })
	keptNames := map[string]bool{}
	for _, dated := range datedSnapshots[:min(len(datedSnapshots), max(0, keep.Newest))] {
		keptNames[dated.Name] = true
	}
	expired := []datedSnapshot{}
	for _, period := range periods {
		datedSnapshots := snapshotsByPeriod[period]
		sort.SliceStable(datedSnapshots, func(i, j int) bool { return datedSnapshots[i].takenTime > datedSnapshots[j].takenTime })
		for i, dated := range datedSnapshots {
			if i >= *keep.periodCount(period) && !keptNames[dated.Name] && !dated.isHeld && len(dated.Base) == 0 {
				expired = append(expired, dated)
			}
		}
	}
	sort.SliceStable(expired, func(i, j int) bool { return expired[i].takenTime < expired[j].takenTime })
	names := []string{}
	for _, dated := range expired {
		names = append(names, dated.Name)
	}
	return names
}

// itemPolicy is what a page shows of the one an item goes by. Off when its schedule is.
type itemPolicy struct {
	Name  string `json:"name"`
	Keep  Keep   `json:"keep"`
	Off   bool   `json:"off"`
	Prune *bool  `json:"prune,omitempty"` // by sanoid: whether it prunes, as it can only take them
	By    string `json:"by,omitempty"`
}

func findPolicy(schedules []SnapshotSchedule, pool, relPath string) *itemPolicy {
	if schedule := findSchedule(schedules, pool, relPath); schedule != nil {
		return &itemPolicy{Name: schedule.Policy, Keep: schedule.Keep, Off: !schedule.Enabled}
	}
	return nil
}

// ---- What a schedule covers ----

// poolItemName names <rel> on a pool; rel "" is the pool itself.
func poolItemName(pool, relPath string) string {
	if relPath == "" {
		return pool
	}
	return pool + "/" + relPath
}

// isInside says whether relPath is inside parentRelPath; everything is inside the pool itself.
func isInside(relPath, parentRelPath string) bool {
	return relPath != parentRelPath && (parentRelPath == "" || strings.HasPrefix(relPath, parentRelPath+"/"))
}

// findSchedule is the schedule relPath goes by, on or off: its own, else the closest recursive one above it.
func findSchedule(schedules []SnapshotSchedule, pool, relPath string) *SnapshotSchedule {
	var bestSchedule *SnapshotSchedule
	for i := range schedules {
		schedule := &schedules[i]
		if schedule.Pool != pool {
			continue
		}
		if schedule.Rel == relPath {
			return schedule
		}
		if schedule.Recursive && isInside(relPath, schedule.Rel) && (bestSchedule == nil || len(schedule.Rel) > len(bestSchedule.Rel)) {
			bestSchedule = schedule
		}
	}
	return bestSchedule
}

// listScheduledItems lists what a schedule takes snapshots of, leaving out what has a closer schedule.
func listScheduledItems(items Items, schedule SnapshotSchedule, schedules []SnapshotSchedule, settings Settings) []string {
	relPaths := []string{schedule.Rel}
	if !schedule.Recursive {
		return relPaths
	}
	for _, item := range items {
		if !isInside(item.Rel, schedule.Rel) || item.isLeftOut(settings) {
			continue
		}
		if findSchedule(schedules, schedule.Pool, item.Rel).Rel == schedule.Rel {
			relPaths = append(relPaths, item.Rel)
		}
	}
	return relPaths
}

// ======== Schedules ========

// schedules.json.

type Policy struct {
	Name string
	Keep Keep
}

// Policies keep the order they were saved in. In JSON: name => counts.
type Policies []Policy

// SnapshotSchedule is a snapshot schedule, with a policy or "custom" with counts of its own (Own).
// gone: there is no such policy, so nothing may be taken or pruned.
type SnapshotSchedule struct {
	Pool      string `json:"pool"`
	Rel       string `json:"rel"`
	Enabled   bool   `json:"enabled"`
	Recursive bool   `json:"recursive"`
	Policy    string `json:"policy"`
	Own       Keep   `json:"own"`
	Keep      Keep   `json:"keep"`
	Quiet     bool   `json:"quiet"`

	isPolicyGone bool
}

// ReplicationSchedule is a replication schedule. The target is another pool here or remote:<server>:<pool>.
// Dst is what it keeps: "mirror" (what the source still has) or a policy.
type ReplicationSchedule struct {
	Pool      string `json:"pool"`
	Rel       string `json:"rel"`
	Target    string `json:"target"`
	Enabled   bool   `json:"enabled"`
	Recursive bool   `json:"recursive"`
	Quiet     bool   `json:"quiet"`
	Every     string `json:"every"` // one of sendIntervals, or a cron schedule
	Dst       string `json:"dst"`
}

var sendIntervals = []string{"frequent", "hourly", "daily", "weekly", "monthly", intervalScript}

// intervalScript: only a script of the user runs it, with --job.
const intervalScript = "script"

func (r ReplicationSchedule) hasCustomCron() bool { return isValidCron(r.Every) }

// intervalPeriod is what the autosnaps it takes are marked with.
func (r ReplicationSchedule) intervalPeriod() string {
	switch {
	case r.hasCustomCron():
		return cronPeriod(r.Every)
	case r.Every == intervalScript:
		return "daily"
	}
	return r.Every
}

// Schedules is all of schedules.json.
type Schedules struct {
	Policies Policies              `json:"policies"`
	Jobs     []SnapshotSchedule    `json:"jobs"`
	Repls    []ReplicationSchedule `json:"repls"`
}

// defaultPolicies are used until the user saves their own.
var defaultPolicies = Policies{
	{"default", Keep{Hourly: 24, Daily: 7, Weekly: 4, Monthly: 3}},
	{"frequent", Keep{Frequent: 4, Hourly: 24, Daily: 7}},
	{"archive", Keep{Daily: 30, Weekly: 8, Monthly: 12, Yearly: 2}},
}

func (p Policies) findPolicy(policyName string) (Keep, bool) {
	for _, policy := range p {
		if policy.Name == policyName {
			return policy.Keep, true
		}
	}
	return Keep{}, false
}

// MarshalJSON writes them as an object, in their order.
func (p Policies) MarshalJSON() ([]byte, error) {
	return writeOrderedJSON(p, func(policy Policy) (string, any) { return policy.Name, policy.Keep })
}

func (p *Policies) UnmarshalJSON(raw []byte) error {
	*p = Policies{}
	return readOrderedJSON(raw, func(policyName string, keep Keep) { *p = append(*p, Policy{policyName, keep}) })
}

// ---- Reading ----

var schedulesFile = unraid.ConfigPath("schedules.json")

// readSchedules reads schedules.json; no file means no schedules yet.
func readSchedules() *Schedules {
	schedules := &Schedules{Policies: defaultPolicies}
	raw, _ := os.ReadFile(schedulesFile)
	_ = json.Unmarshal(raw, schedules)
	schedules.fillDefaults()
	return schedules
}

// fillDefaults puts in what is left out in the file, or by the page, and the counts that apply.
func (s *Schedules) fillDefaults() {
	s.Jobs, s.Repls = append([]SnapshotSchedule{}, s.Jobs...), append([]ReplicationSchedule{}, s.Repls...)
	for i := range s.Jobs {
		schedule := &s.Jobs[i]
		schedule.Rel, schedule.Own = strings.Trim(schedule.Rel, "/"), Keep{}
		if schedule.Policy == "custom" {
			schedule.Own = schedule.Keep
		} else {
			var isThere bool
			schedule.Keep, isThere = s.Policies.findPolicy(schedule.Policy)
			schedule.isPolicyGone = !isThere
		}
	}
	for i := range s.Repls {
		replication := &s.Repls[i]
		replication.Rel = strings.Trim(replication.Rel, "/")
		if replication.Dst == "" {
			replication.Dst = "mirror"
		}
	}
}

// ---- Saving ----

var (
	policyNamePattern   = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,32}$`)
	poolNamePattern     = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)?$`)
	relPathPattern      = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9 _.:+-]*(/[A-Za-z0-9_][A-Za-z0-9 _.:+-]*)*$`)
	remoteTargetPattern = regexp.MustCompile(`^remote:([A-Za-z0-9][A-Za-z0-9_-]{0,31}):([^:]+)$`)
)

var errBadName = errors.New("Only plain English letters, numbers, spaces and _ . : + - are allowed in names")

func isPolicyName(name string) bool {
	return policyNamePattern.MatchString(name) && name != "custom" && name != "mirror"
}

// checkSnapshotJob says what is wrong with a schedule, if anything.
func (j SnapshotSchedule) checkSnapshotJob(policies Policies) error {
	if j.Rel != "" && !relPathPattern.MatchString(j.Rel) {
		return fmt.Errorf("%s: %w", poolItemName(j.Pool, j.Rel), errBadName)
	}
	if !poolNamePattern.MatchString(j.Pool) {
		return fmt.Errorf("Bad schedule: %s", poolItemName(j.Pool, j.Rel))
	}
	if _, ok := policies.findPolicy(j.Policy); !ok && j.Policy != "custom" {
		return fmt.Errorf("%s uses policy %s, which does not exist", poolItemName(j.Pool, j.Rel), j.Policy)
	}
	return nil
}

func (r ReplicationSchedule) checkReplication(policies Policies) error {
	name := poolItemName(r.Pool, r.Rel) + " to " + r.Target
	isValidTarget := poolNamePattern.MatchString(r.Target) && r.Target != r.Pool
	if match := remoteTargetPattern.FindStringSubmatch(r.Target); match != nil {
		isValidTarget = poolNamePattern.MatchString(match[2])
	}
	if r.Rel != "" && !relPathPattern.MatchString(r.Rel) {
		return fmt.Errorf("%s: %w", name, errBadName)
	}
	if !poolNamePattern.MatchString(r.Pool) || r.Rel == "" && !r.Recursive || !isValidTarget {
		return fmt.Errorf("Bad replication: %s", name)
	}
	if !slices.Contains(sendIntervals, r.Every) && (!r.hasCustomCron() || lastCronTime(r.Every, time.Now()) == 0) {
		return fmt.Errorf("Bad period for %s: %s", name, r.Every)
	}
	if _, ok := policies.findPolicy(r.Dst); !ok && r.Dst != "mirror" {
		return fmt.Errorf("%s keeps policy %s on the target, which does not exist", name, r.Dst)
	}
	return nil
}

// saveSchedules checks what the Schedules tab sent and saves it.
func (s *Schedules) saveSchedules() error {
	for _, policy := range s.Policies {
		if !isPolicyName(policy.Name) {
			return fmt.Errorf("Bad policy name: %s", policy.Name)
		}
	}
	s.fillDefaults()
	seen := map[string]bool{}
	for _, schedule := range s.Jobs {
		name := poolItemName(schedule.Pool, schedule.Rel)
		if err := schedule.checkSnapshotJob(s.Policies); err != nil {
			return err
		}
		if seen[name] {
			return fmt.Errorf("%s has two schedules", name)
		}
		seen[name] = true
	}
	for _, replication := range s.Repls {
		if err := replication.checkReplication(s.Policies); err != nil {
			return err
		}
		if seen[replication.replicationKey()] {
			return fmt.Errorf("%s to %s is there twice", poolItemName(replication.Pool, replication.Rel), replication.Target)
		}
		seen[replication.replicationKey()] = true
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

func showSchedules(req *request) (any, error) {
	settings := readSettings()
	schedulables := orderedMap[canSchedule]{}
	for _, pool := range req.pools {
		items, err := pool.listItems()
		schedulable := canSchedule{pool.FS, []string{}, err != nil}
		for _, item := range items {
			if !item.isLeftOut(settings.forPool(pool)) {
				schedulable.Rels = append(schedulable.Rels, item.Rel)
			}
		}
		slices.SortFunc(schedulable.Rels, compareNames)
		schedulables[pool.ID] = schedulable
	}
	raw, _ := os.ReadFile(unraid.LogPath)
	logLines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(raw) == 0 {
		logLines = []string{}
	}
	var sanoidError nullableText // why sanoid.conf can't be used
	if _, err := readSanoidPolicies(settings.SanoidConf, nil); err != nil {
		sanoidError = nullableText(err.Error())
	}
	// Left to sanoid, which isn't there to run. With no timer it is run by the user, from anywhere.
	_, err := findSanoid()
	isGone := err != nil && len(settings.Sanoid) > 0 && settings.SanoidCron != ""
	schedules, runningKeys := readSchedules(), []string{}
	for _, replication := range schedules.Repls {
		if lock, err := takeFileLock(replicationLock(replication.replicationKey()), syscall.LOCK_SH|syscall.LOCK_NB); err == nil {
			_ = lock.Close()
		} else {
			runningKeys = append(runningKeys, replication.replicationKey())
		}
	}
	remotes := readRemotes()
	return struct {
		savedSchedules
		Pools       orderedMap[canSchedule] `json:"pools"`
		Settings    Settings                `json:"settings"`
		Log         []string                `json:"log"`
		SanoidGone  bool                    `json:"sanoidgone"`
		SanoidWrong nullableText            `json:"sanoidwrong"`
		ReplState   map[string]*replResult  `json:"replstate"`
		ReplRunning []string                `json:"replrunning"`
		Remotes     jsonObject              `json:"remotes"`
	}{savedSchedules{schedules, defaultPolicies}, schedulables, settings, logLines[max(0, len(logLines)-200):], isGone, sanoidError, readResults(), runningKeys,
		jsonObject{"btrfs": remotes.listRemoteTargets("btrfs"), "zfs": remotes.listRemoteTargets("zfs")}}, nil
}

type savedSchedules struct {
	*Schedules
	Defaults Policies `json:"defaults"`
}

func savePostedSchedules(req *request) (any, error) {
	schedules := &Schedules{}
	if err := req.readFields("policies", &schedules.Policies, "jobs", &schedules.Jobs, "repls", &schedules.Repls); err != nil {
		return nil, err
	}
	oldReplications := readSchedules().Repls
	if err := schedules.saveSchedules(); err != nil {
		return nil, err
	}
	releaseBases(oldReplications, schedules.Repls, listPools())
	if err := writeReplicationCron(schedules.Repls); err != nil {
		return nil, fmt.Errorf("Cannot save the cron schedules: %w", err)
	}
	if err := unraid.UpdateCrontab(); err != nil {
		return nil, err
	}
	return struct {
		OK bool `json:"ok"`
		savedSchedules
	}{true, savedSchedules{schedules, defaultPolicies}}, nil
}

// runSnapshotSchedule runs one saved schedule now, or with dry says what that would do.
func runSnapshotSchedule(req *request) (any, error) {
	jobName := req.Get("job")
	schedules := readSchedules()
	i := slices.IndexFunc(schedules.Jobs, func(schedule SnapshotSchedule) bool { return poolItemName(schedule.Pool, schedule.Rel) == jobName })
	if i < 0 {
		return nil, fmt.Errorf("No saved schedule %s", jobName)
	}
	if pool, ok := findPool(req.pools, schedules.Jobs[i].Pool); ok && readSettings().isSanoidPool(pool) {
		return nil, fmt.Errorf("sanoid takes the snapshots of %s", pool.ID)
	}
	if unraid.IsStopping() {
		return nil, errArrayStopping
	}
	return runManually(req, jobName, (*runner).runSnapshotJobs), nil
}

// runManually runs one here and gives what it said.
func runManually(req *request, jobName string, runJob func(*runner) int) any {
	var output strings.Builder
	exitCode := runJob(&runner{onlyKey: jobName, isDryRun: req.isFieldSet("dry"), output: &output})
	return ranAnswer{exitCode == 0, strings.TrimSpace(output.String())}
}

// runReplicationSchedule says what a saved replication would do, or starts it now, on its own.
func runReplicationSchedule(req *request) (any, error) {
	jobKey := req.Get("job")
	schedules := readSchedules()
	i := slices.IndexFunc(schedules.Repls, func(replication ReplicationSchedule) bool { return replication.replicationKey() == jobKey })
	if i < 0 {
		return nil, fmt.Errorf("No saved replication %s", jobKey)
	}
	if unraid.IsStopping() {
		return nil, errArrayStopping
	}
	if req.isFieldSet("dry") {
		return runManually(req, jobKey, (*runner).runReplications), nil
	}
	command := exec.Command(unraid.EnginePath(), append([]string{"replicate", "--quiet", "--job"}, schedules.Repls[i].replicationArguments()...)...)
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return okReply, command.Start()
}

// ======== Snapshots ========

const maxLogBytes = 2 << 20 // bytes, then the log starts over

// runner is one run, by cron or by hand, of the schedules, the replications or sanoid.
type runner struct {
	isDryRun  bool      // say what would be done, change nothing
	onlyKey   string    // one schedule now, even one that is off
	isCronRun bool      // that one is run by its own cron schedule
	isQuiet   bool      // no output but the log
	isWaiting bool      // wait for a run that is still going
	output    io.Writer // where the output goes
	markPath  string    // of a run that ends early: each command its own, or one that works clears another's

	isSkipped bool // it did nothing, so it doesn't show that anything works again

	startTime     time.Time
	schedules     []SnapshotSchedule
	settings      Settings
	replications  []ReplicationSchedule
	offerByServer map[string]serverOffer // what each remote server said this run
}

func (r *runner) writeLogLine(format string, args ...any) {
	line := time.Now().Format("2006-01-02 15:04:05 ") + fmt.Sprintf(format, args...) + "\n"
	if !r.isDryRun {
		if file, err := os.OpenFile(unraid.LogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			_, _ = file.WriteString(line)
			_ = file.Close()
		}
	}
	if !r.isQuiet {
		_, _ = io.WriteString(r.output, line)
	}
}

// reportRunResult lets Unraid know how a part of a run ended, but not when it was told to stop.
func (r *runner) reportRunResult(key, taskName, itemName string, err error) {
	switch {
	case r.isDryRun || isStopping():
	case err == nil:
		unraid.SendNotification(unraid.Message{Key: key})
	default:
		unraid.SendNotification(unraid.Message{Key: key, What: taskName + " Failed", More: failureText(itemName, err), End: unraid.Failed})
	}
}

// takeRunLock takes the lock of a kind of run, or says that another is going and returns false.
func (r *runner) takeRunLock(lockName, busyMessage string) (done func(), ok bool) {
	file, err := takeFileLock(lockName, syscall.LOCK_EX|syscall.LOCK_NB)
	for errors.Is(err, syscall.EWOULDBLOCK) && r.isWaiting && r.waitForLock(lockName, "waiting for the run that is still going") {
		file, err = takeFileLock(lockName, syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		r.writeLogLine("%s", busyMessage)
		return nil, false
	}
	if isStopping() {
		r.writeLogLine("the array is stopping; skipping")
		_ = file.Close()
		return nil, false
	}
	return func() { _ = file.Close() }, true
}

// waitForLock waits until no run has a lock: false when told to stop first.
func (r *runner) waitForLock(lockName, busyMessage string) bool {
	for isLogged := false; ; isLogged = true {
		file, err := takeFileLock(lockName, syscall.LOCK_SH|syscall.LOCK_NB)
		if err == nil {
			_ = file.Close()
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return true
		}
		if isStopping() {
			r.writeLogLine("stopping; skipping")
			return false
		}
		if !isLogged {
			r.writeLogLine("%s", busyMessage)
		}
		time.Sleep(time.Second)
	}
}

// runSnapshotJobs does the snapshot schedules that are on, and returns the exit code.
func (r *runner) runSnapshotJobs() int {
	if info, err := os.Stat(unraid.LogPath); !r.isDryRun && err == nil && info.Size() > maxLogBytes {
		_ = os.Rename(unraid.LogPath, unraid.LogPath+".1")
	}
	releaseLock, ok := r.takeRunLock("autosnap", "another autosnap run is still going; skipping")
	if !ok {
		r.isSkipped = true
		return 0
	}
	defer releaseLock()
	schedules := readSchedules()
	pools := listPools()
	r.startTime, r.schedules, r.replications, r.settings = time.Now(), schedules.Jobs, schedules.Repls, readSettings()
	isFound, hasFailed := false, false
	for _, schedule := range r.schedules {
		name := poolItemName(schedule.Pool, schedule.Rel)
		if r.onlyKey == "" && !schedule.Enabled || r.onlyKey != "" && r.onlyKey != name {
			continue
		}
		isFound = true
		pool, isMounted := findPool(pools, schedule.Pool)
		// Left to sanoid: the schedule is kept, for when it isn't any more.
		if isMounted && r.settings.isSanoidPool(pool) {
			if r.onlyKey != "" {
				r.writeLogLine("%s: sanoid takes the snapshots of %s", name, schedule.Pool)
				hasFailed = true
			}
			continue
		}
		if isStopping() {
			r.writeLogLine("stopping: %s and the rest skipped", name)
			break
		}
		err := errors.New("pool not mounted")
		if isMounted {
			err = r.runSnapshotJob(schedule, pool, pools, name)
		}
		if err != nil {
			r.writeLogLine("%s: ERROR %v", name, err)
			hasFailed = true
		}
		r.reportRunResult("snap:"+name, "Snapshot", name, err)
	}
	if r.onlyKey != "" && !isFound {
		r.writeLogLine("no schedule %s", r.onlyKey)
		return 1
	}
	if hasFailed {
		return 1
	}
	return 0
}

// runSnapshotJob does one schedule.
func (r *runner) runSnapshotJob(schedule SnapshotSchedule, pool Pool, pools []Pool, label string) error {
	if schedule.isPolicyGone {
		return fmt.Errorf("policy %s does not exist; nothing taken or pruned", schedule.Policy)
	}
	if schedule.Quiet && r.skipSleepingPools("snap:"+label, label, pool) {
		return nil
	}
	items, err := pool.listItems()
	if err != nil {
		return err
	}
	item := items.findItem(schedule.Rel)
	if item == nil || item.Recv {
		return errors.New("no such " + pool.itemKind())
	}
	relPaths := listScheduledItems(items, schedule, r.schedules, r.settings.forPool(pool))

	// What is due on the one named is taken of all of them, under one name.
	periods, missedCount := listDuePeriods(schedule.Keep, item.Snaps, r.startTime), 0
	if isRepeatedHour(r.startTime) && (schedule.Keep.Frequent > 0 || schedule.Keep.Hourly > 0) {
		periods = slices.DeleteFunc(periods, func(period string) bool { return period == "frequent" || period == "hourly" })
		const skippedFormat = "Snapshot skipped due to daylight saving/standard time shift"
		r.writeLogLine("%s: %s", label, skippedFormat)
		if !r.isDryRun { // once for that hour
			unraid.SendNotification(unraid.Message{Key: "clock:" + r.startTime.Format("2006010215"), What: "Snapshot Skipped", More: skippedFormat, End: unraid.Interrupted})
		}
	}
	for _, period := range periods {
		snapshotName := autosnapName(r.startTime, period, pool.FS)
		dueNames := slices.DeleteFunc(slices.Clone(relPaths), func(relPath string) bool {
			return slices.ContainsFunc(items.findItem(relPath).Snaps, func(snapshot Snapshot) bool { return snapshot.Name == snapshotName })
		})
		if len(dueNames) == 0 {
			continue
		}
		if len(dueNames) > 1 {
			r.writeLogLine("%s: take %s (%d %ss)", label, snapshotName, len(dueNames), pool.itemKind())
		} else {
			r.writeLogLine("%s: take %s", label, snapshotName)
		}
		if r.isDryRun {
			// Counts as taken for the pruning below.
			for _, relPath := range dueNames {
				item := items.findItem(relPath)
				item.Snaps = append(item.Snaps, Snapshot{Name: snapshotName, Taken: r.startTime.Unix()})
			}
			continue
		}
		count, err := r.takeSnapshots(pool, dueNames, snapshotName, label)
		if err != nil {
			return err
		}
		missedCount += count
	}
	if len(periods) > 0 && !r.isDryRun {
		if items, err = pool.listItems(); err != nil {
			return err
		}
	}

	prunedCount, failedCount, err := r.pruneSnapshots(pool, nil, pools, items, relPaths, label, func(snapshots Snapshots) []string { return listExpiredSnapshots(schedule.Keep, snapshots, false) })
	if err != nil {
		return err
	}
	failures := []string{}
	if missedCount > 0 {
		failures = append(failures, formatCount(missedCount, "snapshot")+" could not be taken")
	}
	if failedCount > 0 {
		failures = append(failures, notPrunedText(failedCount))
	}
	if len(failures) > 0 {
		return errors.New(strings.Join(failures, "; "))
	}
	if !r.isQuiet || len(periods) > 0 || prunedCount > 0 {
		r.writeLogLine("%s: ok, %d taken, %d pruned", label, len(periods), prunedCount)
	}
	return nil
}

// takeSnapshots makes the snapshot snapshotName of each of relPaths: on zfs all at once, without received copies.
// On btrfs the others go on when one fails. It returns how many did.
func (r *runner) takeSnapshots(pool Pool, relPaths []string, snapshotName, label string) (missedCount int, err error) {
	if err := checkStopRequest(); err != nil || len(relPaths) == 0 {
		return 0, err
	}
	if pool.FS == "zfs" {
		err := pool.zfsTakeSnapshots(relPaths, snapshotName)
		if err != nil && strings.Contains(err.Error(), "out of space") {
			err = errors.New("Pool is full, no snapshots taken. Free up space or delete snapshots")
		}
		return 0, err
	}
	for _, relPath := range relPaths {
		if err := checkStopRequest(); err != nil {
			return missedCount, err
		}
		if err := pool.takeSnapshot(relPath, snapshotName, true); err != nil {
			r.writeLogLine("%s: take %s of %s: %v", label, snapshotName, poolItemName(pool.ID, relPath), err)
			missedCount++
		}
	}
	return missedCount, nil
}

func notPrunedText(count int) string { return formatCount(count, "snapshot") + " could not be pruned" }

// isRepeatedHour: this hour comes for the second time, so the names for it are taken.
func isRepeatedHour(when time.Time) bool { return !when.IsDST() && when.Add(-time.Hour).IsDST() }

// pruneSnapshots deletes the snapshots that listExpired names. It returns how many went, and how many could
// not be deleted. srcPool is the pool they are copies from, nil for a pool's own.
func (r *runner) pruneSnapshots(pool Pool, srcPool *Pool, pools []Pool, items Items, relPaths []string, label string, listExpired func(Snapshots) []string) (prunedCount, failedCount int, err error) {
	type snapshotRef struct{ relPath, snapshotName string }
	listOrders := func() (expired []snapshotRef) {
		for _, relPath := range relPaths {
			if item := items.findItem(relPath); item != nil {
				for _, snapshotName := range listExpired(item.Snaps) {
					expired = append(expired, snapshotRef{relPath, snapshotName})
				}
			}
		}
		return expired
	}
	if srcPool != nil {
		err = markSharedSnapshots(items, pool, []Pool{*srcPool})
	} else {
		for _, relPath := range relPaths {
			if item := items.findItem(relPath); item != nil {
				item.btrfsMarkNamedBases()
			}
		}
		if len(listOrders()) > 0 {
			err = r.markMissingBases(items, relPaths, pool, pools)
		}
	}
	if err != nil {
		return 0, 0, fmt.Errorf("nothing pruned: %w", err)
	}
	for _, expired := range listOrders() {
		itemName := poolItemName(pool.ID, expired.relPath)
		if itemName == label {
			r.writeLogLine("%s: prune %s", label, expired.snapshotName)
		} else {
			r.writeLogLine("%s: prune %s @ %s", label, itemName, expired.snapshotName)
		}
		if !r.isDryRun {
			if err := checkStopRequest(); err != nil {
				return prunedCount, failedCount, err
			}
			if err := pool.deleteSnapshot(expired.relPath, expired.snapshotName); err != nil {
				r.writeLogLine("%s: prune %s: %v", label, expired.snapshotName, err)
				failedCount++
				continue
			}
		}
		prunedCount++
	}
	return prunedCount, failedCount, nil
}

// markMissingBases marks the bases that nothing on them says are one yet: sent by an older version, or
// the hold was released.
func (r *runner) markMissingBases(items Items, relPaths []string, pool Pool, pools []Pool) error {
	pool.zfsReadHolds(items)
	askedPools, hasServers := []Pool{}, false
	for _, replication := range r.replications {
		for _, relPath := range relPaths {
			item := items.findItem(relPath)
			if item == nil || !replication.isReplicationOf(pool.ID, relPath, replication.Target) || slices.ContainsFunc(item.Snaps, func(snapshot Snapshot) bool { return snapshot.isBaseSnapshot(pool.FS, replication.Target) }) {
				continue
			}
			if remoteTargetPattern.MatchString(replication.Target) {
				hasServers = true
			} else if targetPool, ok := findPool(pools, replication.Target); ok && !slices.Contains(askedPools, targetPool) {
				askedPools = append(askedPools, targetPool)
			}
		}
	}
	if hasServers {
		fetchRemoteCopies("prune").markRemoteBases(items, pool)
	}
	return markSharedSnapshots(items, pool, askedPools)
}

// isBaseSnapshot: it is marked as the base for a target.
func (s Snapshot) isBaseSnapshot(fs, target string) bool {
	if fs == "btrfs" {
		return s.btrfsIsBase(target)
	}
	return s.zfsIsBase(target)
}

// skipSleepingPools: a quiet schedule leaves its pools alone while any of their disks sleep, unless run by
// hand. key names it, so the log says so once per sleep.
func (r *runner) skipSleepingPools(key, label string, pools ...Pool) bool {
	if r.onlyKey != "" && !r.isCronRun {
		return false
	}
	diskNames := []string{}
	for _, pool := range pools {
		diskNames = append(diskNames, pool.listSleepingDisks()...)
	}
	slices.Sort(diskNames)
	diskNames = slices.Compact(diskNames)
	if isLogged := recordSleepingDisks(key, len(diskNames) > 0); len(diskNames) > 0 && !isLogged {
		r.writeLogLine("%s: skipped while %s sleeps (quiet)", label, strings.Join(diskNames, ", "))
	}
	return len(diskNames) > 0
}

var sleepingPoolsFile = unraid.RuntimePath("asleep")

// recordSleepingDisks remembers which were skipped for sleeping disks: true when key was noted already.
func recordSleepingDisks(key string, isAsleep bool) bool {
	raw, _ := os.ReadFile(sleepingPoolsFile)
	sleepingKeys := splitLines(string(raw))
	wasSleeping := slices.Contains(sleepingKeys, key)
	if isAsleep == wasSleeping {
		return wasSleeping
	}
	if isAsleep {
		sleepingKeys = append(sleepingKeys, key)
	} else {
		sleepingKeys = slices.DeleteFunc(sleepingKeys, func(notedKey string) bool { return notedKey == key })
	}
	_ = os.WriteFile(sleepingPoolsFile, []byte(strings.Join(sleepingKeys, "\n")), 0o644)
	return wasSleeping
}

// ---- By hand ----

// The buttons for snapshots: take, rename, hold, release and delete.

var errUnknownSnapshot = errors.New("Unknown snapshot")

func takeItemSnapshot(req *request) (any, error) { return req.takeSnapshots([]string{req.relPath}) }

func takeManySnapshots(req *request) (any, error) {
	var relPaths []string
	if req.readFields("rels", &relPaths) != nil || len(relPaths) == 0 {
		return nil, errors.New("Nothing selected")
	}
	return req.takeSnapshots(relPaths)
}

type someFailed struct {
	OK     bool     `json:"ok"`
	Failed []string `json:"failed"`
	Count  *int     `json:"count,omitempty"` // how many were taken
}

// takeSnapshots takes one of each, all with the same name; recursive also of everything inside.
func (q *request) takeSnapshots(relPaths []string) (any, error) {
	snapshotName := q.newName
	if snapshotName == "" {
		snapshotName = "manual_" + timeStamp()
	}
	if !snapshotNamePattern.MatchString(snapshotName) {
		return nil, errors.New("Bad snapshot name")
	}
	failures, todoItems := []string{}, []*Item{}
	addItem := func(item *Item) {
		if !slices.Contains(todoItems, item) {
			todoItems = append(todoItems, item)
		}
	}
	for _, relPath := range relPaths {
		item := q.items.findItem(relPath)
		if reason := item.findSnapshotObstacle(); reason != "" {
			failures = append(failures, q.itemName(relPath)+": "+reason)
			continue
		}
		addItem(item)
		for _, item := range q.items {
			if q.isFieldSet("recursive") && isInside(item.Rel, relPath) && item.findSnapshotObstacle() == "" {
				addItem(item)
			}
		}
	}
	takenCount, zfsRelPaths := 0, []string{}
	for _, item := range todoItems {
		label := q.itemName(item.Rel)
		if item.Snaps.findSnapshot(snapshotName) != nil {
			failures = append(failures, label+": "+snapshotName+" already exists")
			continue
		}
		if q.pool.FS == "zfs" {
			zfsRelPaths = append(zfsRelPaths, item.Rel)
			continue
		}
		if err := q.pool.takeSnapshot(item.Rel, snapshotName, q.isFieldSet("readonly")); err != nil {
			failures = append(failures, label+": "+err.Error())
			continue
		}
		takenCount++
	}
	if len(zfsRelPaths) > 0 {
		if err := q.pool.zfsTakeSnapshots(zfsRelPaths, snapshotName); err != nil {
			failures = append(failures, err.Error())
		} else {
			takenCount += len(zfsRelPaths)
		}
	}
	if q.command == "snapshot" && len(failures) > 0 && len(todoItems) <= 1 {
		return nil, errors.New(strings.Join(failures, "\n"))
	}
	return someFailed{true, failures, &takenCount}, nil
}

// findSnapshotObstacle says why none is taken by hand: a received copy would stop taking what is sent to it.
func (it *Item) findSnapshotObstacle() string {
	switch {
	case it == nil || it.Rel == storeName:
		return "unknown item"
	case it.Prev != "":
		return "set aside by a rollback, not snapshotted"
	case it.Recv:
		return "received copy, not snapshotted"
	}
	return ""
}

func (p Pool) takeSnapshot(relPath, snapshotName string, isReadOnly bool) error {
	if p.FS == "zfs" {
		return p.zfsTakeSnapshots([]string{relPath}, snapshotName)
	}
	return p.btrfsTakeSnapshot(relPath, snapshotName, isReadOnly)
}

func (p Pool) deleteSnapshot(relPath, snapshotName string) error {
	commandLine := []string{"zfs", "destroy", p.datasetName(relPath) + "@" + snapshotName}
	if p.FS == "btrfs" {
		commandLine = []string{"btrfs", "subvolume", "delete", btrfsSnapshotPath(p.rootPath(), relPath) + "/" + snapshotName}
	}
	_, err := runCommand(commandLine...)
	return err
}

func renameSnapshot(req *request) (any, error) {
	switch {
	case req.snapshot == nil:
		return nil, errUnknownSnapshot
	case !snapshotNamePattern.MatchString(req.newName):
		return nil, errors.New("Bad snapshot name")
	// On btrfs the name is the hold, so another would end it unnoticed.
	case req.pool.FS == "btrfs" && btrfsHeldPattern.MatchString(req.snapshot.Name) && !btrfsHeldPattern.MatchString(req.newName):
		return nil, errors.New("This snapshot is held: release it first")
	}
	return okReply, req.renameSnapshotTo(req.newName)
}

func (q *request) renameSnapshotTo(newName string) error {
	if q.item.Snaps.findSnapshot(newName) != nil {
		return fmt.Errorf("%s already exists", newName)
	}
	if q.pool.FS == "zfs" {
		return q.zfsRenameSnapshot(newName)
	}
	return q.btrfsRenameSnapshot(newName)
}

func holdSnapshot(req *request) (any, error) {
	if req.snapshot == nil {
		return nil, errUnknownSnapshot
	}
	if req.pool.FS == "zfs" {
		return okReply, req.zfsHoldSnapshot()
	}
	return okReply, req.btrfsHoldSnapshot()
}

func releaseSnapshot(req *request) (any, error) {
	if req.snapshot == nil {
		return nil, errUnknownSnapshot
	}
	if req.pool.FS == "btrfs" {
		return okReply, req.btrfsReleaseSnapshot()
	}
	return okReply, req.zfsReleaseSnapshot()
}

func deleteItemSnapshot(req *request) (any, error) {
	if req.snapshot == nil {
		return nil, errUnknownSnapshot
	}
	if len(req.snapshot.Holds) > 0 {
		return nil, errors.New("This snapshot is " + zfsHoldReason(req.snapshot.Holds))
	}
	if err := req.pool.deleteSnapshot(req.relPath, req.snapshot.Name); err != nil {
		return nil, err
	}
	if req.item.Orphan && len(req.item.Snaps) == 1 {
		btrfsCleanFolders(req.pool.rootPath(), req.relPath)
	}
	return okReply, nil
}

// deleteSnapshots deletes many: failures are reported and the rest still go.
func deleteSnapshots(req *request) (any, error) {
	var refs []struct{ Rel, Snap string }
	if req.readFields("list", &refs) != nil || len(refs) == 0 {
		return nil, errors.New("Nothing selected")
	}
	failures := []string{}
	for _, ref := range refs {
		relPath, snapshotName := ref.Rel, ref.Snap
		reason, item := "unknown snapshot", req.items.findItem(relPath)
		if item != nil {
			if snapshot := item.Snaps.findSnapshot(snapshotName); snapshot != nil {
				reason = ""
				if len(snapshot.Holds) > 0 {
					reason = zfsHoldReason(snapshot.Holds)
				} else if err := req.pool.deleteSnapshot(relPath, snapshotName); err != nil {
					reason = err.Error()
				}
			}
		}
		if reason != "" {
			failures = append(failures, req.itemName(relPath)+" @ "+snapshotName+": "+reason)
			continue
		}
		item.Snaps = slices.DeleteFunc(item.Snaps, func(snapshot Snapshot) bool { return snapshot.Name == snapshotName })
	}
	for _, item := range req.items {
		if item.Orphan && len(item.Snaps) == 0 {
			btrfsCleanFolders(req.pool.rootPath(), item.Rel)
		}
	}
	return someFailed{OK: true, Failed: failures}, nil
}
