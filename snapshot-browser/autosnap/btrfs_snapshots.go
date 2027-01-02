package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// btrfsTakeSnapshot takes one. That of the top level leaves out the subvolumes in it.
func (p Pool) btrfsTakeSnapshot(relPath, snapshotName string, isReadOnly bool) error {
	snapshotFolder, err := btrfsSnapshotFolder(p.rootPath(), relPath, p.rootPath())
	if err != nil {
		return err
	}
	commandLine := []string{"btrfs", "subvolume", "snapshot"}
	if isReadOnly {
		commandLine = append(commandLine, "-r")
	}
	_, err = runCommand(append(commandLine, poolItemName(p.rootPath(), relPath), snapshotFolder+"/"+snapshotName)...)
	return err
}

func (q *request) btrfsRenameSnapshot(newName string) error {
	itemPath := string(q.snapshot.Path)
	if os.Rename(itemPath, filepath.Dir(itemPath)+"/"+newName) != nil {
		return errors.New("Rename failed")
	}
	return nil
}

func (q *request) btrfsHoldSnapshot() error {
	if btrfsHeldPattern.MatchString(q.snapshot.Name) {
		return fmt.Errorf("%s is already held", q.snapshot.Name)
	}
	return q.renameSnapshotTo(btrfsHeldName(q.snapshot.Name))
}

func (q *request) btrfsReleaseSnapshot() error {
	if q.command == "releasesent" {
		return errors.New("Only zfs has holds for replication")
	}
	if !btrfsHeldPattern.MatchString(q.snapshot.Name) {
		return fmt.Errorf("%s is not held", q.snapshot.Name)
	}
	return q.renameSnapshotTo(btrfsReleasedName(q.snapshot.Name))
}

// btrfsIsBase: its name says it is the base for a target's pool.
func (s Snapshot) btrfsIsBase(target string) bool {
	return !s.Recv && slices.Contains(btrfsListBasePools(s.Name), targetPoolName(target))
}

// btrfsMarkNamedBases marks the bases on btrfs that are named so, as markSharedSnapshots marks what it finds.
func (it *Item) btrfsMarkNamedBases() {
	for i := range it.Snaps {
		if snapshot := &it.Snaps[i]; !snapshot.Recv {
			snapshot.Base = append(snapshot.Base, btrfsListBasePools(snapshot.Name)...)
		}
	}
}
