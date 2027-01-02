package main

import (
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// ======== One replication ========

// A replication sends the autosnaps after the newest snapshot both ends have (the base), oldest
// first. With none newer it first takes one.

// replication goes to another pool here (localTarget) or one on a remote server (remoteTarget).
type replicationRun struct {
	srcPool       Pool
	relPath       string
	target        target
	every         string                           // the period of an autosnap it takes
	wantedName    string                           // the snapshot picked to be sent, if any
	noHold        bool                             // the source is a copy a remote server sent here, and prunes
	sameNameCount int                              // how many targets have a pool of that name (countSameTargets), 0 for a source that is a copy
	printLine     func(format string, args ...any) // the task window or the log
	reportSent    func(snapshotName string)        // told of each one sent, if set

	// The newest snapshot both have: its names here and there, "" without one.
	srcBaseName, targetBaseName string
	isOlder                     bool     // the picked one is older than the base, which then stays the base
	takenName                   string   // the autosnap taken for this, until it is sent
	rawOptions                  []string // more options for zfs send
}

// target is the end that receives.
type target interface {
	targetName() string
	// openTarget makes ready and says what is there of the source, oldest first. closeTarget is always called.
	openTarget(run *replicationRun) ([]knownSnapshot, error)
	closeTarget()
	// checkNewestGone, on zfs, when the target's newest snapshot isn't here any more: an error, or nil when
	// a full copy can take the place of the one it has.
	checkNewestGone(run *replicationRun, newest string) error
	freeBytes() int64 // bytes, 0 when not known
	// receiveSnapshot runs sendCommand, the changes since the base or all of it, and has the whole copy or nothing.
	receiveSnapshot(run *replicationRun, sendCommand []string, snapshotName string) error
}

// knownSnapshot is a snapshot by its zfs guid, or its btrfs uuid and received_uuid.
type knownSnapshot struct {
	name string
	ids  []string
}

// listKnownSnapshots lists the read-only snapshots of rel on a pool, oldest first.
func (p Pool) listKnownSnapshots(relPath string) ([]knownSnapshot, error) {
	if p.FS == "zfs" {
		return p.zfsListKnown(relPath)
	}
	return p.btrfsListKnown(relPath)
}

// findNewestBase finds the newest of theirs that is here too: its name here and there.
func findNewestBase(srcSnapshots, targetSnapshots []knownSnapshot) (srcBaseName, targetBaseName string) {
	newestIndex := -1
	for _, localSnapshot := range srcSnapshots {
		for _, snapshotId := range localSnapshot.ids {
			for i := len(targetSnapshots) - 1; i > newestIndex; i-- {
				if slices.Contains(targetSnapshots[i].ids, snapshotId) {
					newestIndex, srcBaseName, targetBaseName = i, localSnapshot.name, targetSnapshots[i].name
				}
			}
		}
	}
	return srcBaseName, targetBaseName
}

var errAlreadyThere = errors.New("already there")

// listSnapshotsToSend lists the snapshots to send, oldest first: the autosnaps after the base, and the wanted
// one in its place among them. errAlreadyThere when that is there already.
func (r *replicationRun) listSnapshotsToSend(srcSnapshots, targetSnapshots []knownSnapshot) ([]string, error) {
	namesToSend, isPast, isWanted := []string{}, r.srcBaseName == "", false
	for _, localSnapshot := range srcSnapshots {
		isPast = isPast || localSnapshot.name == r.srcBaseName
		isShared := slices.ContainsFunc(targetSnapshots, func(targetSnapshot knownSnapshot) bool {
			return slices.ContainsFunc(targetSnapshot.ids, func(snapshotId string) bool { return slices.Contains(localSnapshot.ids, snapshotId) })
		})
		if localSnapshot.name == r.wantedName {
			if isShared {
				return nil, errAlreadyThere
			}
			isWanted = true
		}
		if !isShared && isPast && (strings.HasPrefix(btrfsUnbasedName(localSnapshot.name), "autosnap_") || localSnapshot.name == r.wantedName) {
			namesToSend = append(namesToSend, localSnapshot.name)
		}
	}
	switch {
	case r.wantedName == "" || slices.Contains(namesToSend, r.wantedName):
		return namesToSend, nil
	case !isWanted:
		return nil, fmt.Errorf("no read-only snapshot %s of %s", r.wantedName, r.srcName())
	case r.srcPool.FS == "zfs":
		return nil, fmt.Errorf("%s already has the newer snapshot %s, and zfs only takes snapshots newer than the ones it has: %s can't be sent any more",
			r.target.targetName(), r.srcBaseName, r.wantedName)
	}
	// Older than the base: btrfs sends it on its own, as the changes from the base.
	r.isOlder = true
	return []string{r.wantedName}, nil
}

func (r *replicationRun) srcName() string { return poolItemName(r.srcPool.ID, r.relPath) }

// srcPath is what is replicated, for the filesystem's commands, and at one of its snapshots.
func (r *replicationRun) srcPath() string {
	if r.srcPool.FS == "zfs" {
		return r.srcPool.datasetName(r.relPath)
	}
	return poolItemName(r.srcPool.rootPath(), r.relPath)
}

func (r *replicationRun) snapshotPath(snapshotName string) string {
	if r.srcPool.FS == "zfs" {
		return r.srcPath() + "@" + snapshotName
	}
	return btrfsSnapshotPath(r.srcPool.rootPath(), r.relPath) + "/" + snapshotName
}

// runReplication returns the snapshots the target received, also when a later one failed.
func (r *replicationRun) runReplication() (sentNames []string, err error) {
	if err := checkStopRequest(); err != nil {
		return nil, errors.New("the array is stopping")
	}
	defer func() {
		if err != nil && stopContext.Err() != nil {
			r.deleteTakenSnapshot()
			err = errors.New("stopped before it finished; nothing was left half done")
		}
		if err != nil {
			writeSyslog("replicate %s to %s failed: %v", r.srcName(), r.target.targetName(), err)
		}
	}()
	r.printLine("Replicating %s to %s (%s)", r.srcName(), r.target.targetName(), r.srcPool.FS)
	if !r.srcExists() {
		return nil, fmt.Errorf("no %s %s", r.srcPool.itemKind(), r.srcPath())
	}
	// One at a time per source and target: the next send makes a remote server drop an uncommitted
	// copy, which must not be one still going.
	lock, err := takeFileLock(fmt.Sprintf("remote-%x", md5.Sum([]byte(r.srcName()+">"+r.target.targetName()))), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		return nil, fmt.Errorf("a replication of %s to %s is already running", r.srcName(), r.target.targetName())
	}
	defer lock.Close()
	defer r.target.closeTarget()
	targetSnapshots, err := r.target.openTarget(r)
	if err != nil {
		return nil, err
	}
	srcSnapshots, err := r.srcPool.listKnownSnapshots(r.relPath)
	if err != nil {
		return nil, err
	}
	r.srcBaseName, r.targetBaseName = findNewestBase(srcSnapshots, targetSnapshots)
	if count := len(targetSnapshots); r.srcPool.FS == "zfs" && count > 0 && r.targetBaseName != targetSnapshots[count-1].name {
		if err := r.target.checkNewestGone(r, targetSnapshots[count-1].name); err != nil {
			return nil, err
		}
		r.srcBaseName, r.targetBaseName, targetSnapshots = "", "", nil
	}
	namesToSend, err := r.listSnapshotsToSend(srcSnapshots, targetSnapshots)
	if errors.Is(err, errAlreadyThere) {
		r.printLine("Done: %s already has %s", r.target.targetName(), r.wantedName)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(namesToSend) == 0 {
		if err := r.takeSnapshot(); err != nil {
			return nil, err
		}
		namesToSend = []string{r.takenName}
	}
	for _, snapshotName := range namesToSend {
		if slices.ContainsFunc(targetSnapshots, func(targetSnapshot knownSnapshot) bool { return targetSnapshot.name == btrfsUnbasedName(snapshotName) }) {
			return nil, fmt.Errorf("%s already has a different snapshot named %s (not a copy of this one). Rename or delete one of them", r.target.targetName(), btrfsUnbasedName(snapshotName))
		}
	}
	for _, snapshotName := range namesToSend {
		snapshotName = r.currentName(snapshotName)
		if err := checkStopRequest(); err != nil {
			return sentNames, err
		}
		isGone, err := r.isSnapshotGone(snapshotName)
		if !isGone && err == nil {
			if err = r.sendSnapshot(snapshotName); err != nil && stopContext.Err() == nil {
				if isTimedOut, reason := r.isSnapshotGone(snapshotName); isTimedOut {
					isGone, err = true, reason
				}
			}
		}
		if err != nil {
			return sentNames, err
		}
		if isGone {
			continue
		}
		if err := r.btrfsMarkBase(snapshotName, r.srcBaseName); err != nil {
			r.printLine("Could not mark %s as the base: %v", snapshotName, err)
		}
		plainName := btrfsUnbasedName(snapshotName)
		r.srcBaseName, r.targetBaseName, sentNames = snapshotName, plainName, append(sentNames, plainName)
		if r.reportSent != nil {
			r.reportSent(plainName)
		}
		if snapshotName == r.takenName {
			r.takenName = ""
		}
	}
	r.printLine("Done: %s to %s (%d sent)", r.srcName(), r.target.targetName(), len(sentNames))
	return sentNames, nil
}

// sendSnapshot sends one, as the changes since r.srcBaseName if there is one.
func (r *replicationRun) sendSnapshot(snapshotName string) error {
	if r.srcBaseName != "" {
		r.printLine("Sending %s (changes since %s)", snapshotName, r.srcBaseName)
	} else {
		if err := r.checkTargetSpace(snapshotName); err != nil {
			return err
		}
		r.printLine("Full send of %s", snapshotName)
	}
	sendCommand := r.zfsSendCommand
	if r.srcPool.FS == "btrfs" {
		sendCommand = r.btrfsSendCommand
	}
	return r.target.receiveSnapshot(r, append(sendCommand(), r.snapshotPath(snapshotName)), snapshotName)
}

func (r *replicationRun) srcExists() bool {
	if r.srcPool.FS == "zfs" {
		return zfsExists(r.srcPath())
	}
	// A picked snapshot needs no subvolume.
	return folderExists(r.srcPath()) || r.wantedName != "" && folderExists(r.snapshotPath(r.wantedName))
}

// isSnapshotGone: a snapshot pruned or renamed since it was picked is skipped, unless the user picked it.
func (r *replicationRun) isSnapshotGone(snapshotName string) (bool, error) {
	if r.srcPool.FS == "zfs" && (zfsExists(r.snapshotPath(snapshotName)) || !zfsExists(r.srcPath())) ||
		r.srcPool.FS == "btrfs" && (fileExists(r.snapshotPath(snapshotName)) || !folderExists(btrfsSnapshotPath(r.srcPool.rootPath(), r.relPath))) {
		return false, nil
	}
	if snapshotName == r.wantedName {
		return true, fmt.Errorf("%s was deleted or renamed here before it could be sent", snapshotName)
	}
	r.printLine("  skipped %s: deleted or renamed here before it could be sent", snapshotName)
	return true, nil
}

// currentPath is where a btrfs snapshot is now, as Hold and Release rename it.
func (r *replicationRun) currentPath(snapshotName string) string {
	if snapshotName := r.currentName(snapshotName); fileExists(r.snapshotPath(snapshotName)) {
		return r.snapshotPath(snapshotName)
	}
	return r.snapshotPath(r.findRenamed(snapshotName, btrfsPlainName))
}

// currentName is the name of a snapshot now, which another replication may have made a base.
func (r *replicationRun) currentName(snapshotName string) string {
	if r.srcPool.FS != "btrfs" || fileExists(r.snapshotPath(snapshotName)) {
		return snapshotName
	}
	return r.findRenamed(snapshotName, btrfsUnbasedName)
}

// findRenamed finds the snapshot that plainOf gives the same name as snapshotName.
func (r *replicationRun) findRenamed(snapshotName string, plainOf func(string) string) string {
	entries, _ := os.ReadDir(btrfsSnapshotPath(r.srcPool.rootPath(), r.relPath))
	for _, entry := range entries {
		if plainOf(entry.Name()) == plainOf(snapshotName) {
			return entry.Name()
		}
	}
	return snapshotName
}

// targetPoolName is a target's pool as the names of bases have it: usb of disks/usb and server/usb.
func targetPoolName(target string) string {
	if match := remoteTargetPattern.FindStringSubmatch(target); match != nil {
		target = match[2]
	}
	return path.Base(target)
}

// countSameTargets counts the targets rel goes to that have a pool of the same name, target being one.
func countSameTargets(replications []ReplicationSchedule, pool, relPath, target string) int {
	targetPools := map[string]bool{target: true}
	for _, replication := range replications {
		if replication.isReplicationOf(pool, relPath, replication.Target) && targetPoolName(replication.Target) == targetPoolName(target) {
			targetPools[replication.Target] = true
		}
	}
	return len(targetPools)
}

// takeSnapshot takes an autosnap now, to be sent.
func (r *replicationRun) takeSnapshot() error {
	snapshotName := autosnapName(time.Now(), r.every, r.srcPool.FS)
	for {
		err := r.srcPool.takeSnapshot(r.relPath, snapshotName, true)
		if err == nil {
			break
		}
		if isThere := r.srcPool.FS == "zfs" && zfsExists(r.snapshotPath(snapshotName)) || r.srcPool.FS == "btrfs" && fileExists(r.snapshotPath(snapshotName)); !isThere {
			return fmt.Errorf("snapshot %s: %w", r.snapshotPath(snapshotName), err)
		}
		time.Sleep(time.Second) // another replication took one this very second
		snapshotName = autosnapName(time.Now(), r.every, r.srcPool.FS)
	}
	r.takenName = snapshotName
	if r.srcPool.FS == "btrfs" {
		_ = btrfsSync(r.srcPool.rootPath())
	}
	r.printLine("Took %s", snapshotName)
	return nil
}

// deleteTakenSnapshot deletes the autosnap taken for this when it never made it across.
func (r *replicationRun) deleteTakenSnapshot() {
	for i := 0; r.takenName != "" && i < 25; i++ {
		if r.srcPool.deleteSnapshot(r.relPath, r.takenName) == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// ---- Space ----

// checkTargetSpace fails when a first, full copy would not fit. An incremental one's size isn't known.
func (r *replicationRun) checkTargetSpace(snapshotName string) error {
	neededBytes, freeBytes := r.fullSendSize(snapshotName), r.target.freeBytes()
	if neededBytes == 0 || freeBytes == 0 {
		r.printLine("Could not size the copy; sending anyway")
		return nil
	}
	if neededBytes >= freeBytes {
		return fmt.Errorf("not enough space on %s: needs %s, %s free", r.target.targetName(), formatSize(neededBytes), formatSize(freeBytes))
	}
	return nil
}

// fullSendSize is the bytes a full send of a snapshot holds, 0 when not known.
func (r *replicationRun) fullSendSize(snapshotName string) int64 {
	if r.srcPool.FS == "zfs" {
		return r.zfsFullSendSize(snapshotName)
	}
	return r.btrfsFullSendSize(snapshotName)
}

// ---- To another pool here ----

// localTarget is a pool of this server as the target: <pool>/<rel>@<snapshot> on zfs, unmounted and
// read-only, or .snapshots/<rel>/<snapshot> on btrfs.
type localTarget struct {
	Pool
	snapshotFolder string // btrfs: the folder for the copies
	lock           *os.File
}

func (h *localTarget) targetName() string { return h.ID }

func (h *localTarget) openTarget(run *replicationRun) ([]knownSnapshot, error) {
	if h.FS == "btrfs" {
		return h.btrfsOpenTarget(run)
	}
	return h.zfsOpenTarget(run)
}

const childrenOnlyOption = "Only copies of its children are on %s. Delete them there, then replicate again"

func (h *localTarget) closeTarget() {
	if h.lock != nil {
		_ = h.lock.Close()
	}
}

func (h *localTarget) checkNewestGone(run *replicationRun, newestName string) error {
	if run.srcBaseName == "" {
		// Only of a copy of this source, never of a dataset of the target's own.
		if srcName, _ := zfsGetProperty(h.datasetName(run.relPath), "snapshot-browser:from"); srcName == run.srcPath() {
			return fmt.Errorf("The source dataset has changed by a rewrite, it no longer matches the dataset on %s. Rename %s and re-send, it will be a full send", h.ID, h.datasetName(run.relPath))
		}
		return fmt.Errorf("%s exists but shares no snapshot with %s", h.datasetName(run.relPath), run.srcPath())
	}
	return fmt.Errorf("the newest snapshot on %s, %s, is not here (any more), so changes can't be added to that copy. Delete it there, or the whole copy", h.ID, newestName)
}

func (h *localTarget) freeBytes() int64 {
	if h.FS == "zfs" {
		return zfsFreeBytes(h.RootDataset)
	}
	return freeBytes(h.rootPath())
}

func freeBytes(folderPath string) int64 {
	var space syscall.Statfs_t
	if syscall.Statfs(folderPath, &space) != nil {
		return 0
	}
	return int64(space.Bavail) * space.Frsize
}

func (h *localTarget) receiveSnapshot(run *replicationRun, sendCommand []string, snapshotName string) error {
	var err error
	if h.FS == "btrfs" {
		err = btrfsReceive(sendCommand, h.snapshotFolder, snapshotName)
	} else {
		err = h.zfsReceive(run, sendCommand, snapshotName)
	}
	if err != nil {
		return fmt.Errorf("send/receive of %s: %w", snapshotName, err)
	}
	run.printLine("  received %s on %s", btrfsUnbasedName(snapshotName), h.ID)
	return nil
}

// ======== Scheduled replications ========

// Scheduled replication sends what is new, then prunes the target, but never a base. It has locks
// of its own, so a long send holds up neither the snapshot run nor another replication.

var replicationStateFile = unraid.RuntimePath("autorepl.json")

func replicationLock(key string) string { return fmt.Sprintf("autorepl-%x", md5.Sum([]byte(key))) }

// replResult is the last of a schedule, for the Schedules tab.
type replResult struct {
	Time int64  `json:"time"`
	OK   bool   `json:"ok"`
	Msg  string `json:"msg"`
	Secs int64  `json:"secs"`
	Upto int64  `json:"upto,omitempty"` // when the newest snapshot sent was taken, or a whole pool sent
}

func readResults() map[string]*replResult {
	results := map[string]*replResult{}
	raw, _ := os.ReadFile(replicationStateFile)
	_ = json.Unmarshal(raw, &results)
	return results
}

// replicationKey names a replication schedule: pool/rel>target.
func (r ReplicationSchedule) replicationKey() string {
	return poolItemName(r.Pool, r.Rel) + ">" + r.Target
}

// replicationArguments names it for --job: source:<pool>/<rel>, then target:<pool> or remote:<server>/<pool>.
// parseReplicationArguments gives the key for those two, "" for a mistake.
func (r ReplicationSchedule) replicationArguments() []string {
	target := "target:" + r.Target
	if match := remoteTargetPattern.FindStringSubmatch(r.Target); match != nil {
		target = "remote:" + match[1] + "/" + match[2]
	}
	return []string{"source:" + poolItemName(r.Pool, r.Rel), target}
}

func parseReplicationArguments(srcArgument, targetArgument string) string {
	srcName, ok := strings.CutPrefix(srcArgument, "source:")
	if !ok || srcName == "" {
		return ""
	}
	if pool, ok := strings.CutPrefix(targetArgument, "target:"); ok && poolNamePattern.MatchString(pool) {
		return srcName + ">" + pool
	}
	server, pool, _ := strings.Cut(strings.TrimPrefix(targetArgument, "remote:"), "/")
	if targetName := "remote:" + server + ":" + pool; strings.HasPrefix(targetArgument, "remote:") && remoteTargetPattern.MatchString(targetName) {
		return srcName + ">" + targetName
	}
	return ""
}

func writeReplicationCron(replications []ReplicationSchedule) error {
	lines := []string{}
	for _, replication := range replications {
		if replication.Enabled && replication.hasCustomCron() {
			lines = append(lines, cronLine(replication.Every, "replicate --cron --job '"+strings.Join(replication.replicationArguments(), "' '")+"'"))
		}
	}
	return writeCronFile("replications", lines)
}

// isReplicationOf says whether it sends what is at rel to target. The top of the pool is never sent.
func (r ReplicationSchedule) isReplicationOf(pool, relPath, target string) bool {
	return relPath != "" && r.Pool == pool && r.Target == target && (r.Rel == relPath || r.Recursive && isInside(relPath, r.Rel))
}

// releaseBases releases the bases that no replication schedule, on or off, needs any more.
func releaseBases(oldReplications, newReplications []ReplicationSchedule, pools []Pool) {
	for _, oldReplication := range oldReplications {
		pool, isMounted := findPool(pools, oldReplication.Pool)
		switch {
		case !isMounted:
		case pool.FS == "btrfs":
			pool.btrfsReleaseBases(oldReplication, newReplications)
		case !remoteTargetPattern.MatchString(oldReplication.Target):
			pool.zfsReleaseBases(oldReplication, newReplications)
		}
	}
}

// errNotDue: nothing to do now.
var errNotDue = errors.New("not due")

// runReplications does the replications that are due, or the one that is named.
func (r *runner) runReplications() int {
	// Who asks for one has to know when it did not run.
	skippedCount := 0
	if r.onlyKey != "" {
		skippedCount = 1
		r.isWaiting = !r.isDryRun && !r.isCronRun
	}
	lockName, busyMessage := "autorepl", "a replication run is still going; skipping"
	if r.onlyKey != "" {
		lockName, busyMessage = replicationLock(r.onlyKey), r.onlyKey+" is still going; skipping"
	}
	releaseLock, ok := r.takeRunLock(lockName, busyMessage)
	if r.isSkipped = !ok; !ok {
		return skippedCount
	}
	defer releaseLock()
	if r.onlyKey != "" && !r.isDryRun { // cron did so before the scheduled run
		(&runner{isQuiet: true, output: r.output, markPath: "run:"}).runLogged((*runner).runSnapshotJobs)
	}
	if !r.waitForLock("autosnap", "waiting for the snapshot run to finish") || !r.waitForLock("autosanoid", "waiting for sanoid to finish") {
		r.isSkipped = true
		return skippedCount
	}
	schedules := readSchedules()
	r.startTime, r.settings, r.replications, r.offerByServer = time.Now(), readSettings(), schedules.Repls, map[string]serverOffer{}
	results, exitCode, isFound := readResults(), 0, false
	var ownLock *os.File // the lock of the one going on
	defer func() { _ = ownLock.Close() }()
	for _, replication := range schedules.Repls {
		replicationKey := replication.replicationKey()
		if r.onlyKey == "" && (!replication.Enabled || replication.Every == intervalScript || replication.hasCustomCron()) || r.onlyKey != "" && r.onlyKey != replicationKey {
			continue
		}
		isFound = true
		name := poolItemName(replication.Pool, replication.Rel) + " -> " + replication.Target
		if match := remoteTargetPattern.FindStringSubmatch(replication.Target); match != nil {
			name = poolItemName(replication.Pool, replication.Rel) + " -> " + match[1] + "/" + match[2]
		}
		if isStopping() {
			r.writeLogLine("stopping: %s and the rest skipped", name)
			exitCode = max(exitCode, skippedCount)
			break
		}
		if r.onlyKey == "" {
			_ = ownLock.Close()
			var err error
			if ownLock, err = takeFileLock(replicationLock(replicationKey), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				r.writeLogLine("%s: still going; skipping", name)
				continue
			}
		}
		startTime, lastResult := time.Now(), results[replicationKey]
		if lastResult == nil {
			lastResult = &replResult{}
		}
		scheduled := &scheduledReplication{runner: r, ReplicationSchedule: replication, label: name, lastResult: lastResult}
		scheduled.policy, scheduled.hasPolicy = schedules.Policies.findPolicy(replication.Dst)
		message, err := scheduled.runScheduled()
		if errors.Is(err, errNotDue) {
			r.reportRunResult("repl:"+replicationKey, "", "", nil)
			continue
		}
		r.reportRunResult("repl:"+replicationKey, "Replication", strings.Replace(name, " -> ", " to ", 1), err)
		if err != nil {
			message, exitCode = err.Error(), 1
			r.writeLogLine("%s: ERROR %s", name, message)
		} else {
			r.writeLogLine("%s: ok, %s", name, message)
		}
		if r.isDryRun {
			continue
		}
		lastResult.Time, lastResult.OK, lastResult.Msg, lastResult.Secs = time.Now().Unix(), err == nil, message, int64(time.Since(startTime).Seconds())
		saveResult(replicationKey, lastResult)
	}
	if r.onlyKey != "" && !isFound {
		r.writeLogLine("no replication %s", r.onlyKey)
		return 1
	}
	return exitCode
}

// saveResult saves only this one: others may be going, and save theirs.
func saveResult(key string, result *replResult) {
	if lock, err := takeFileLock("autorepl-results", syscall.LOCK_EX); err == nil {
		defer lock.Close()
	}
	results := readResults()
	results[key] = result
	_ = writeJSON(replicationStateFile, results)
}

// scheduledReplication is one of them, being done.
type scheduledReplication struct {
	*runner
	ReplicationSchedule
	label      string // for the log
	lastResult *replResult
	policy     Keep // what the target keeps, unless it mirrors the source
	hasPolicy  bool

	srcPool      Pool
	pools        []Pool
	remoteTarget *remoteTarget // the target, on a remote server
	localTarget  *localTarget  // or here
}

// runScheduled says what it did.
func (s *scheduledReplication) runScheduled() (string, error) {
	var ok bool
	s.pools = listPools()
	if s.srcPool, ok = findPool(s.pools, s.Pool); !ok {
		return "", fmt.Errorf("%s not mounted", s.Pool)
	}
	target, err := findTarget(s.Target, s.srcPool, s.pools)
	if err != nil {
		return "", err
	}
	sleepingPools := []Pool{s.srcPool}
	switch target := target.(type) {
	case *remoteTarget: // only the disks here can be seen
		s.remoteTarget = target
	case *localTarget:
		s.localTarget, sleepingPools = target, append(sleepingPools, target.Pool)
	}
	if s.Quiet && s.skipSleepingPools("repl:"+s.replicationKey(), s.label, sleepingPools...) {
		return "", errNotDue
	}
	items, err := s.listSrcItems()
	if err != nil {
		return "", err
	}
	item := items.findItem(s.Rel)
	if item == nil || item.Recv {
		return "", errors.New("no such " + s.srcPool.itemKind())
	}
	relPaths, settings, startTime := []string{}, s.settings.forPool(s.srcPool), time.Now().Unix()
	if s.Rel != "" {
		relPaths = append(relPaths, s.Rel)
	}
	for _, item := range items { // each is sent on its own
		if s.Recursive && isInside(item.Rel, s.Rel) && !item.isLeftOut(settings) && !s.hasCloserSchedule(item.Rel) {
			relPaths = append(relPaths, item.Rel)
		}
	}
	// Before what is due: nothing may prune the base between two sends.
	s.zfsHoldBases(items, relPaths)
	if s.onlyKey == "" {
		isDueNow, err := s.isDue(item.Snaps)
		if err != nil {
			return "", err
		}
		if !isDueNow {
			return "", errNotDue
		}
	}
	if err := s.checkOfferedPool(); err != nil {
		return "", err
	}
	if s.Dst != "mirror" && !s.hasPolicy {
		s.writeLogLine("%s: policy %s is gone; target not pruned", s.label, s.Dst)
	}
	sentCount, prunedCount, failedCount, failures := 0, 0, 0, []string{}
	for _, relPath := range relPaths {
		if err := checkStopRequest(); err != nil {
			return "", err
		}
		s.writeLogLine("%s: replicate %s", s.label, poolItemName(s.Pool, relPath))
		count, month, notSentCount, err := s.replicateItem(relPath)
		sentCount, prunedCount, failedCount = sentCount+count, prunedCount+month, failedCount+notSentCount
		if errors.Is(err, errStopping) {
			return "", err
		}
		if err != nil {
			s.writeLogLine("%s: %s: %v", s.label, poolItemName(s.Pool, relPath), err)
			if !slices.Contains(failures, err.Error()) {
				failures = append(failures, err.Error())
			}
		}
	}
	if s.Rel == "" && (sentCount > 0 || len(failures) == 0) {
		s.lastResult.Upto = startTime // it has no snapshot of its own that says so
	}
	if sentCount > 0 {
		if items, err := s.listSrcItems(); err == nil {
			s.zfsHoldBases(items, relPaths)
		}
	}
	if failedCount > 0 {
		failures = append(failures, notPrunedText(failedCount))
	}
	if len(failures) > 0 {
		return "", errors.New(strings.Join(failures, "; "))
	}
	if s.isDryRun {
		return formatCount(len(relPaths), s.srcPool.itemKind()) + " to replicate", nil
	}
	return fmt.Sprintf("%d sent, %d pruned", sentCount, prunedCount), nil
}

// hasCloserSchedule says whether a closer schedule sends what is at rel to the same target.
func (s *scheduledReplication) hasCloserSchedule(relPath string) bool {
	return slices.ContainsFunc(s.replications, func(replication ReplicationSchedule) bool {
		return replication.Enabled && len(replication.Rel) > len(s.Rel) && replication.isReplicationOf(s.Pool, relPath, s.Target)
	})
}

// serverOffer are the pools a remote server offers now, by their kind, or why it can't be asked.
type serverOffer struct {
	pools orderedMap[string]
	err   error
}

// checkOfferedPool asks a remote server for its pools, once a run.
func (s *scheduledReplication) checkOfferedPool() error {
	if s.remoteTarget == nil {
		return nil
	}
	offer, isAsked := s.offerByServer[s.remoteTarget.Name]
	if !isAsked {
		_, offer.err = s.remoteTarget.fetchRemoteInfo(loginWaitSeconds)
		offer.pools = s.remoteTarget.Offers
		s.offerByServer[s.remoteTarget.Name] = offer
	}
	if offer.err == nil && offer.pools[s.remoteTarget.remotePool] != s.srcPool.FS {
		return fmt.Errorf("%s is not a %s pool offered by %s right now", s.remoteTarget.remotePool, s.srcPool.FS, s.remoteTarget.Name)
	}
	return offer.err
}

// listSrcItems lists the source, with what other pools here have too.
func (s *scheduledReplication) listSrcItems() (Items, error) {
	items, err := s.srcPool.listItems()
	if err == nil && s.localTarget != nil {
		err = markSharedSnapshots(items, s.srcPool, []Pool{s.localTarget.Pool})
	}
	return items, err
}

func (s *scheduledReplication) replicateItem(relPath string) (sentCount, prunedCount, failedCount int, err error) {
	if !s.isDryRun {
		if sentCount, err = s.sendItem(relPath); err != nil {
			return sentCount, 0, 0, err
		}
	}
	if s.Dst != "mirror" && !s.hasPolicy {
		return sentCount, 0, 0, nil
	}
	if s.remoteTarget != nil {
		prunedCount, failedCount, err = s.pruneRemoteTarget(relPath)
	} else {
		prunedCount, failedCount, err = s.pruneLocalTarget(relPath)
	}
	return sentCount, prunedCount, failedCount, err
}

func (s *scheduledReplication) sendItem(relPath string) (int, error) {
	itemName := ""
	if relPath != s.Rel {
		itemName = poolItemName(s.Pool, relPath) + " @ "
	}
	run := &replicationRun{srcPool: s.srcPool, relPath: relPath, every: s.intervalPeriod(), sameNameCount: countSameTargets(s.replications, s.Pool, relPath, s.Target), printLine: func(format string, args ...any) {
		// The log has a line for each one sent, and what was passed over.
		if strings.HasPrefix(format, "  skipped") || strings.HasPrefix(format, "Could not hold") || strings.HasPrefix(format, "Could not mark") {
			s.writeLogLine("%s: %s%s", s.label, itemName, strings.TrimSpace(fmt.Sprintf(format, args...)))
		}
	}}
	if s.remoteTarget != nil {
		run.target = &remoteTarget{SendTo: s.remoteTarget.SendTo, remotePool: s.remoteTarget.remotePool}
	} else {
		run.target = &localTarget{Pool: s.localTarget.Pool}
	}
	run.reportSent = func(snapshotName string) { s.writeLogLine("%s: sent %s%s", s.label, itemName, snapshotName) }
	sentNames, err := run.runReplication()
	forgetRemoteCopies()
	if relPath == s.Rel && len(sentNames) > 0 {
		lastSnapshot := Snapshot{Name: sentNames[len(sentNames)-1]}
		if items, err := s.srcPool.listItems(); err == nil && items.findItem(relPath) != nil {
			for _, currentSnapshot := range items.findItem(relPath).Snaps {
				if btrfsUnbasedName(currentSnapshot.Name) == lastSnapshot.Name {
					lastSnapshot = currentSnapshot
				}
			}
		}
		if _, takenTime, ok := lastSnapshot.parseAutosnapName(); ok {
			s.lastResult.Upto = takenTime
		}
	}
	return len(sentNames), err
}

// isDue: the newest snapshot both ends have is from before this period.
func (s *scheduledReplication) isDue(snapshots Snapshots) (bool, error) {
	sinceTime := periodStart(s.Every, s.startTime)
	if s.Rel == "" {
		return s.lastResult.Upto < sinceTime, nil
	}
	ids := []string{}
	if s.remoteTarget != nil {
		// Not asked again once a run sent it one this period.
		if s.lastResult.Upto >= sinceTime {
			return false, nil
		}
		targetSnapshots, err := s.remoteTarget.listRemoteCopies(s.remoteTarget.remotePool, s.Rel)
		if err != nil {
			return false, err
		}
		for _, pair := range matchRemoteSnapshots(snapshots, targetSnapshots) {
			ids = append(ids, pair.localName)
		}
	}
	for _, snapshot := range snapshots {
		if s.localTarget != nil && len(snapshot.Peers) == 0 || s.remoteTarget != nil && !slices.Contains(ids, snapshot.Name) {
			continue
		}
		newestTime := snapshot.Created
		if _, takenTime, ok := snapshot.parseAutosnapName(); ok {
			newestTime = takenTime
		}
		if newestTime >= sinceTime {
			return false, nil
		}
	}
	return true, nil
}

// listMirrorExpired lists the autosnaps among copies that the source no longer has. Nothing goes unless
// one is still there: the source could not be read otherwise.
func listMirrorExpired(copies []Snapshot, isInSrc func(snapshot Snapshot) bool) []string {
	goneNames, isAnyThere := []string{}, false
	for _, copy := range copies {
		if isInSrc(copy) {
			isAnyThere = true
		} else if _, _, ok := copy.parseAutosnapName(); ok && !copy.isHeld && len(copy.Base) == 0 {
			goneNames = append(goneNames, copy.Name)
		}
	}
	if !isAnyThere {
		return nil
	}
	return goneNames
}

// pruneLocalTarget is for another pool here.
func (s *scheduledReplication) pruneLocalTarget(relPath string) (prunedCount, failedCount int, err error) {
	items, err := s.localTarget.listItems()
	if err != nil {
		return 0, 0, err
	}
	return s.runner.pruneSnapshots(s.localTarget.Pool, &s.srcPool, s.pools, items, []string{relPath}, s.label, func(snapshots Snapshots) []string {
		copies := []Snapshot{}
		for _, snapshot := range snapshots {
			if snapshot.Recv {
				snapshot.Recv = false // expired passes those by
				copies = append(copies, snapshot)
			}
		}
		if s.hasPolicy {
			return listExpiredSnapshots(s.policy, copies, false)
		}
		return listMirrorExpired(copies, func(snapshot Snapshot) bool { return slices.Contains(snapshot.Peers, s.Pool) })
	})
}

// pruneRemoteTarget is for one on a remote server, which refuses to delete its newest copy too.
func (s *scheduledReplication) pruneRemoteTarget(relPath string) (prunedCount, failedCount int, err error) {
	items, err := s.srcPool.listItems()
	if err != nil {
		return 0, 0, err
	}
	targetSnapshots, err := s.remoteTarget.listRemoteCopies(s.remoteTarget.remotePool, relPath)
	if err != nil || len(targetSnapshots) == 0 || items.findItem(relPath) == nil {
		return 0, 0, err
	}
	copies, pairs := []Snapshot{}, matchRemoteSnapshots(items.findItem(relPath).Snaps, targetSnapshots)
	for i, known := range targetSnapshots {
		copies = append(copies, Snapshot{Name: known.name, isHeld: i == len(targetSnapshots)-1})
	}
	var goneNames []string
	if s.hasPolicy {
		// Its answer has no times: a zfs one is in the order they were taken.
		goneNames = listExpiredSnapshots(s.policy, copies, s.srcPool.FS == "zfs")
	} else {
		goneNames = listMirrorExpired(copies, func(copy Snapshot) bool {
			return slices.ContainsFunc(pairs, func(pair snapshotPair) bool { return pair.remoteName == copy.Name })
		})
	}
	for _, snapshotName := range goneNames {
		s.writeLogLine("%s: prune %s:%s @ %s", s.label, s.remoteTarget.targetName(), relPath, snapshotName)
		if !s.isDryRun {
			if err := checkStopRequest(); err != nil {
				return prunedCount, failedCount, err
			}
			if err := s.remoteTarget.askRemote(&jsonObject{}, "delete", s.remoteTarget.remotePool, relPath, snapshotName); err != nil {
				s.writeLogLine("%s: prune %s: %v", s.label, snapshotName, err)
				if !strings.Contains(err.Error(), "is held here") { // that is on purpose
					failedCount++
				}
				continue
			}
		}
		prunedCount++
	}
	return prunedCount, failedCount, nil
}
