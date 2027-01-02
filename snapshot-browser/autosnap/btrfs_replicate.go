package main

import (
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
)

// btrfsListKnown leaves out what is still being received.
func (p Pool) btrfsListKnown(relPath string) ([]knownSnapshot, error) {
	snapshots := []knownSnapshot{}
	subvols, err := p.btrfsListSubvolumes("-u", "-R", "-r")
	for _, subvol := range subvols {
		if snapshotRelPath, snapshotName, ok := subvol.snapshotParts(); ok && snapshotRelPath == relPath && !fileExists(btrfsMarkPath(p.rootPath()+"/"+subvol.path)) {
			known := knownSnapshot{snapshotName, []string{subvol.uuid}}
			if subvol.receivedUuid != "" {
				known.ids = append(known.ids, subvol.receivedUuid)
			}
			snapshots = append(snapshots, known)
		}
	}
	return snapshots, err
}

// btrfsSendCommand sends the changes since the base, or all of it.
func (r *replicationRun) btrfsSendCommand() []string {
	commandLine := []string{"btrfs", "send", "-q"}
	if r.srcBaseName != "" {
		commandLine = append(commandLine, "-p", r.currentPath(r.srcBaseName))
	}
	return commandLine
}

// btrfsFullSendSize: btrfs sizes come from quotas: they are turned on, and counted out.
func (r *replicationRun) btrfsFullSendSize(snapshotName string) int64 {
	rootPath := r.srcPool.rootPath()
	if r.srcPool.btrfsQuotaState() == "off" {
		r.printLine("Turning on btrfs quotas on %s to size the copy (one-time count, can take a while)", rootPath)
		if _, err := runCommand("btrfs", "quota", "enable", rootPath); err != nil {
			return 0
		}
	}
	_ = longCommand("btrfs", "quota", "rescan", "-W", rootPath).Run()
	subvols, _ := r.srcPool.btrfsListSubvolumes()
	i := slices.IndexFunc(subvols, func(subvol btrfsSubvol) bool { return rootPath+"/"+subvol.path == r.snapshotPath(snapshotName) })
	output, _ := runCommand("btrfs", "qgroup", "show", "--raw", "-r", "-e", rootPath)
	if i < 0 {
		return 0
	}
	return btrfsParseQgroups(output)[subvols[i].id].totalBytes
}

func (h *localTarget) btrfsOpenTarget(run *replicationRun) ([]knownSnapshot, error) {
	folderPath, err := btrfsSnapshotFolder(h.rootPath(), run.relPath, run.srcPool.rootPath())
	if err != nil {
		return nil, err
	}
	h.snapshotFolder = folderPath
	btrfsCleanIncomplete(h.rootPath())
	if h.lock, err = btrfsLockReceive(); err != nil {
		return nil, err
	}
	return h.btrfsListKnown(run.relPath)
}

// btrfsMarkBase: a btrfs snapshot has arrived, so it is the base for the target's pool from now on.
func (r *replicationRun) btrfsMarkBase(snapshotName, oldBaseName string) error {
	if r.srcPool.FS != "btrfs" || r.isOlder || r.sameNameCount == 0 {
		return nil
	}
	// Several replications can go at once, so one at a time does this.
	lock, err := takeFileLock("bases", syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer lock.Close()
	folderPath := btrfsSnapshotPath(r.srcPool.rootPath(), r.relPath)
	entries, err := os.ReadDir(folderPath)
	if err != nil {
		return err
	}
	snapshotNames := []string{}
	for _, entry := range entries {
		snapshotNames = append(snapshotNames, entry.Name())
	}
	for _, rename := range btrfsListBaseRenames(snapshotNames, path.Base(r.currentPath(snapshotName)), oldBaseName, targetPoolName(r.target.targetName()), r.sameNameCount) {
		if fileExists(folderPath + "/" + rename[1]) {
			return fmt.Errorf("%s already exists", rename[1])
		}
		if err := os.Rename(folderPath+"/"+rename[0], folderPath+"/"+rename[1]); err != nil {
			return err
		}
	}
	return nil
}

// btrfsListBaseRenames lists what to rename, [from, to], to move a pool's base to snapshotName. sameNameCount is
// how many targets have a pool of that name: with more than one, each keeps its base.
func btrfsListBaseRenames(snapshotNames []string, snapshotName, oldBaseName, pool string, sameNameCount int) [][2]string {
	if _, _, ok := (Snapshot{Name: snapshotName}).parseAutosnapName(); !ok {
		return nil
	}
	renames, baseCount := [][2]string{}, 0
	if pools := btrfsListBasePools(snapshotName); slices.Contains(pools, pool) {
		baseCount++
	} else {
		baseName := btrfsBaseName(snapshotName, append(pools, pool))
		if !basePattern.MatchString(baseName) {
			return nil // a name with sanoid's longer time can't be a base: it keeps its name, and the base before stays
		}
		renames = append(renames, [2]string{snapshotName, baseName})
	}
	basesOfPool := []string{}
	for _, otherName := range snapshotNames {
		if btrfsPlainName(otherName) != btrfsPlainName(snapshotName) && slices.Contains(btrfsListBasePools(otherName), pool) {
			basesOfPool = append(basesOfPool, otherName)
		}
	}
	// Oldest first, held or not.
	slices.SortFunc(basesOfPool, func(firstName, secondName string) int {
		return strings.Compare(btrfsPlainName(firstName), btrfsPlainName(secondName))
	})
	baseCount += len(basesOfPool)
	releaseBase := func(i int) {
		pools := slices.DeleteFunc(btrfsListBasePools(basesOfPool[i]), func(otherPool string) bool { return otherPool == pool })
		renames = append(renames, [2]string{basesOfPool[i], btrfsBaseName(basesOfPool[i], pools)})
		basesOfPool = slices.Delete(basesOfPool, i, i+1)
	}
	// As many bases as targets: each has its own, so the one before was only this one's.
	if i := slices.IndexFunc(basesOfPool, func(otherName string) bool { return btrfsPlainName(otherName) == btrfsPlainName(oldBaseName) }); i >= 0 && baseCount >= sameNameCount {
		releaseBase(i)
	}
	for len(basesOfPool) >= sameNameCount {
		releaseBase(len(basesOfPool) - 1)
	}
	return renames
}

// btrfsReleaseBases takes the pool of a schedule there was from the names of its bases.
func (p Pool) btrfsReleaseBases(oldReplication ReplicationSchedule, newReplications []ReplicationSchedule) {
	subvols, _ := p.btrfsListSubvolumes("-r")
	for _, subvol := range subvols {
		relPath, snapshotName, ok := subvol.snapshotParts()
		pools, pool := btrfsListBasePools(snapshotName), targetPoolName(oldReplication.Target)
		isStillNeeded := slices.ContainsFunc(newReplications, func(replication ReplicationSchedule) bool {
			return targetPoolName(replication.Target) == pool && replication.isReplicationOf(p.ID, relPath, replication.Target)
		})
		if !ok || isStillNeeded || !slices.Contains(pools, pool) || !oldReplication.isReplicationOf(p.ID, relPath, oldReplication.Target) {
			continue
		}
		folderPath := btrfsSnapshotPath(p.rootPath(), relPath)
		newPath := folderPath + "/" + btrfsBaseName(snapshotName, slices.DeleteFunc(pools, func(otherPool string) bool { return otherPool == pool }))
		if !fileExists(newPath) {
			_ = os.Rename(folderPath+"/"+snapshotName, newPath)
		}
	}
}
