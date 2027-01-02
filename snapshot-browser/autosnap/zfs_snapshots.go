package main

import (
	"slices"
)

// zfsTakeSnapshots takes one of each, all at the same moment.
func (p Pool) zfsTakeSnapshots(relPaths []string, snapshotName string) error {
	commandLine := []string{"zfs", "snapshot"}
	for _, relPath := range relPaths {
		commandLine = append(commandLine, p.datasetName(relPath)+"@"+snapshotName)
	}
	_, err := runCommand(commandLine...)
	return err
}

func (q *request) zfsRenameSnapshot(newName string) error {
	dataset := q.pool.datasetName(q.relPath)
	_, err := runCommand("zfs", "rename", dataset+"@"+q.snapshot.Name, dataset+"@"+newName)
	return err
}

func (q *request) zfsHoldSnapshot() error {
	_, err := runCommand("zfs", "hold", manualHold, q.pool.datasetName(q.relPath)+"@"+q.snapshot.Name)
	return err
}

// zfsReleaseSnapshot removes every hold but the replications': those go with releasesent.
func (q *request) zfsReleaseSnapshot() error {
	for _, holdTag := range q.snapshot.Holds {
		if (zfsHoldTarget(holdTag) != "") == (q.command == "releasesent") {
			if _, err := runCommand("zfs", "release", holdTag, q.pool.datasetName(q.relPath)+"@"+q.snapshot.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

// zfsIsBase: a hold says it is the base for a target.
func (s Snapshot) zfsIsBase(target string) bool {
	holdTag := holdPrefix + "./" + target
	if match := remoteTargetPattern.FindStringSubmatch(target); match != nil {
		holdTag = holdPrefix + match[1] + "/" + match[2]
	}
	return slices.Contains(s.Holds, holdTag)
}
