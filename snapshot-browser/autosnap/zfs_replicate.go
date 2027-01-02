package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

func (p Pool) zfsListKnown(relPath string) ([]knownSnapshot, error) {
	snapshots := []knownSnapshot{}
	output, err := runCommand("zfs", "list", "-H", "-p", "-o", "name,guid", "-t", "snapshot", "-d", "1", "-s", "createtxg", p.datasetName(relPath))
	for _, line := range splitLines(output) {
		snapshotName, snapshotGuid, _ := strings.Cut(line, "\t")
		_, snapshotName, _ = strings.Cut(snapshotName, "@")
		snapshots = append(snapshots, knownSnapshot{snapshotName, []string{snapshotGuid}})
	}
	return snapshots, err
}

// zfsSendCommand sends the changes since the base, or all of it.
func (r *replicationRun) zfsSendCommand() []string {
	commandLine := append([]string{"zfs", "send"}, r.rawOptions...)
	if r.srcBaseName != "" {
		commandLine = append(commandLine, "-i", "@"+r.srcBaseName)
	}
	return commandLine
}

func (r *replicationRun) zfsFullSendSize(snapshotName string) int64 {
	output, _ := runCommand(append(append([]string{"zfs", "send", "-nP"}, r.rawOptions...), r.snapshotPath(snapshotName))...)
	for _, line := range splitLines(output) {
		if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "size" {
			byteCount, _ := strconv.ParseInt(fields[1], 10, 64)
			return byteCount
		}
	}
	return 0
}

func (h *localTarget) zfsOpenTarget(run *replicationRun) ([]knownSnapshot, error) {
	if err := run.zfsEnableRaw(); err != nil || !zfsExists(h.datasetName(run.relPath)) {
		return nil, err
	}
	targetSnapshots, err := h.zfsListKnown(run.relPath)
	if err == nil && len(targetSnapshots) == 0 {
		if zfsHasOnlyChildren(h.datasetName(run.relPath)) {
			return nil, fmt.Errorf(childrenOnlyOption, h.ID)
		}
		err = h.checkNewestGone(run, "")
	}
	if targetEncryption, _ := zfsGetProperty(h.datasetName(run.relPath), "encryption"); err == nil && len(run.rawOptions) > 0 && targetEncryption == "off" {
		err = fmt.Errorf("The copy on %s is not encrypted, delete it to send an encrypted one", h.ID)
	}
	return targetSnapshots, err
}

// zfsHasOnlyChildren: a dataset without snapshots, made to hold copies of what is inside it.
func zfsHasOnlyChildren(dataset string) bool {
	snapshotNames, _ := runCommand("zfs", "list", "-H", "-o", "name", "-t", "snapshot", "-d", "1", dataset)
	datasetNames, _ := runCommand("zfs", "list", "-H", "-o", "name", "-t", "filesystem", "-d", "1", dataset)
	return len(splitLines(snapshotNames)) == 0 && len(splitLines(datasetNames)) > 1
}

// zfsEnableRaw: an encrypted zfs dataset is sent as it is, never decrypted.
func (r *replicationRun) zfsEnableRaw() error {
	switch encryption, _ := zfsGetProperty(r.srcPath(), "encryption"); encryption {
	case "": // never sent unencrypted by mistake
		return fmt.Errorf("cannot tell whether %s is encrypted", r.srcPath())
	case "off", "-":
	default:
		r.rawOptions = []string{"-w"}
	}
	return nil
}

// zfsHoldBases holds what the next sends to a pool here build on (zfs): while that pool is away,
// pruning can't see that it has it.
func (s *scheduledReplication) zfsHoldBases(items Items, relPaths []string) {
	if s.isDryRun || s.localTarget == nil || s.srcPool.FS != "zfs" {
		return
	}
	for _, relPath := range relPaths {
		if err := s.srcPool.zfsHoldBase(items, relPath, s.localTarget.ID); err != nil {
			s.writeLogLine("%s: cannot hold the base of %s: %v", s.label, poolItemName(s.Pool, relPath), err)
		}
	}
}

// zfsReleaseBases releases the holds on the bases of a schedule there was, for a pool here.
func (p Pool) zfsReleaseBases(oldReplication ReplicationSchedule, newReplications []ReplicationSchedule) {
	for _, hold := range zfsListHolds(p.datasetName(oldReplication.Rel), "-r") {
		dataset, _, _ := strings.Cut(hold.snapshotName, "@")
		relPath := zfsRelPath(p.RootDataset, dataset)
		if hold.holdTag == holdPrefix+"./"+oldReplication.Target && !slices.ContainsFunc(newReplications, func(replication ReplicationSchedule) bool {
			return replication.isReplicationOf(p.ID, relPath, oldReplication.Target)
		}) {
			_, _ = runCommand("zfs", "release", hold.holdTag, hold.snapshotName)
		}
	}
}
