package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// btrfsCreateSubvolume: left as made it belongs to root, and SMB users can't write to it.
func (p Pool) btrfsCreateSubvolume(relPath string) error {
	itemPath := p.rootPath() + "/" + relPath
	if fileExists(itemPath) {
		return fmt.Errorf("%s already exists", itemPath)
	}
	if !folderExists(itemPath[:strings.LastIndex(itemPath, "/")]) {
		return errors.New("Parent folder does not exist")
	}
	if _, err := runCommand("btrfs", "subvolume", "create", itemPath); err != nil {
		return err
	}
	unraid.SetSharePermissions(itemPath)
	return nil
}

// btrfsRenameSubvolume renames one with its snapshots.
func (p Pool) btrfsRenameSubvolume(oldPath, newPath string) error {
	rootPath := p.rootPath()
	if fileExists(rootPath + "/" + newPath) {
		return fmt.Errorf("%s/%s already exists", rootPath, newPath)
	}
	if os.Rename(rootPath+"/"+oldPath, rootPath+"/"+newPath) != nil {
		return errors.New("Rename failed")
	}
	if folderExists(btrfsSnapshotPath(rootPath, oldPath)) {
		if i := strings.LastIndex(newPath, "/"); i > 0 {
			if _, err := btrfsSnapshotFolder(rootPath, newPath[:i], rootPath); err != nil {
				return err
			}
		}
		if err := os.Rename(btrfsSnapshotPath(rootPath, oldPath), btrfsSnapshotPath(rootPath, newPath)); err != nil {
			return fmt.Errorf("Renamed, but its snapshots are still in %s: %w", btrfsSnapshotPath(rootPath, oldPath), err)
		}
	}
	return nil
}

// btrfsDeleteSubvolume: btrfs snapshots are subvolumes of their own and stay. Only subvolumes inside this one stop it.
func (q *request) btrfsDeleteSubvolume() error {
	itemPath := q.pool.rootPath() + "/" + q.relPath
	childNames := q.items.listChildren(q.relPath)
	for _, item := range q.items {
		for _, snapshot := range item.Snaps {
			if strings.HasPrefix(string(snapshot.Path), itemPath+"/") {
				childNames = append(childNames, q.itemName(item.Rel)+"@"+snapshot.Name)
			}
		}
	}
	if len(childNames) > 0 {
		return fmt.Errorf("%s holds other subvolumes or snapshots (%s): move or delete them first.", q.relPath, strings.Join(childNames, ", "))
	}
	if _, err := runCommand("btrfs", "subvolume", "delete", itemPath); err != nil {
		return err
	}
	btrfsCleanFolders(q.pool.rootPath(), q.relPath)
	return nil
}

// btrfsEnableQuota turns on space accounting only (no limits); btrfs then counts the pool.
func btrfsEnableQuota(req *request) (any, error) {
	if req.pool.FS != "btrfs" {
		return nil, errors.New("Only btrfs pools use quotas for sizes")
	}
	_, err := runCommand("btrfs", "quota", "enable", req.pool.rootPath())
	return okReply, err
}

// btrfsImportSubvolume makes a writable subvolume of a snapshot of a received or deleted one.
func (q *request) btrfsImportSubvolume() (any, error) {
	rootPath := q.pool.rootPath()
	subvolPath := rootPath + "/" + q.relPath
	// Making the subvolume around it left an empty folder in its place.
	_ = syscall.Rmdir(subvolPath)
	if fileExists(subvolPath) {
		return nil, fmt.Errorf("%s already exists", subvolPath)
	}
	// From a copy on another pool it is received first, which can take a while.
	if q.poolCopy != nil && !q.isTask {
		return q.startTask("rel", "snap"), nil
	}
	srcPath := rootPath + "/" + storeName
	if findSrcServer(q.item.From) != "" {
		srcPath = ""
	}
	if err := makeParentFolders(rootPath, q.relPath, srcPath); err != nil {
		return nil, err
	}
	snapshotName, receivedName := q.Get("snap"), ""
	if q.poolCopy != nil {
		var err error
		if snapshotName, err = q.btrfsReceiveCopy(); err != nil {
			return nil, err
		}
		receivedName = " (copied back from " + q.poolCopy.Pool + ")"
	}
	if err := btrfsCopySnapshot(btrfsSnapshotPath(rootPath, q.relPath)+"/"+snapshotName, subvolPath); err != nil {
		return nil, err
	}
	return messageReply("Created %s from %s%s", subvolPath, snapshotName, receivedName), nil
}

// btrfsReceiveCopy receives a btrfs copy from another pool into .snapshots/<rel>, incrementally if it can.
func (q *request) btrfsReceiveCopy() (string, error) {
	copy := q.poolCopy
	snapshotFolder, err := btrfsSnapshotFolder(q.pool.rootPath(), q.relPath, q.pool.rootPath())
	if err != nil {
		return "", err
	}
	if err := markSharedSnapshots(q.items, q.pool, q.pools); err != nil {
		return "", err
	}
	parentName, smallestGap := "", int64(-1)
	for _, snapshot := range q.item.Snaps {
		srcSnapshotName := snapshot.As[copy.Pool]
		if srcSnapshotName == copy.Name {
			q.printToTask("Using %s/%s, this pool's copy of %s", snapshotFolder, snapshot.Name, copy.Name)
			return snapshot.Name, nil
		}
		if srcSnapshotName == "" {
			continue
		}
		// By when each was taken: copies here were created when they arrived.
		takenTime := snapshot.Taken
		if candidate := q.item.Away.findCopy(srcSnapshotName + "@" + copy.Pool); candidate != nil {
			takenTime = candidate.Created
		}
		if timeGap := max(takenTime-copy.Created, copy.Created-takenTime); smallestGap < 0 || timeGap < smallestGap {
			smallestGap, parentName = timeGap, srcSnapshotName
		}
	}
	plainName := btrfsUnbasedName(copy.Name)
	if fileExists(snapshotFolder + "/" + plainName) {
		return "", fmt.Errorf("This pool already has a different snapshot named %s", plainName)
	}
	sendCommand, sendMode := []string{"btrfs", "send", "-q"}, "full copy"
	if parentName != "" {
		folderPath := strings.TrimSuffix(string(copy.Path), "/"+copy.Name)
		sendCommand, sendMode = append(sendCommand, "-p", folderPath+"/"+parentName), "changes since "+parentName
	}
	q.printToTask("Receiving %s from %s (%s)...", copy.Name, copy.Pool, sendMode)
	lock, err := btrfsLockReceive()
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if err := btrfsReceive(append(sendCommand, string(copy.Path)), snapshotFolder, copy.Name); err != nil {
		return "", fmt.Errorf("Could not receive %s from %s: %w", copy.Name, copy.Pool, err)
	}
	q.printToTask("Received %s/%s", snapshotFolder, plainName)
	return plainName, nil
}

func (q *request) btrfsRollbackSubvolume(label string) (any, error) {
	if childNames := q.items.listChildren(q.relPath); len(childNames) > 0 {
		return nil, fmt.Errorf("%s has nested subvolumes (%s): a rollback would lose them. Move them out first.", label, strings.Join(childNames, ", "))
	}
	// After a rollback the newer ones are ahead of it: going there is a fast forward.
	actionText, isForward := "Rolled back", q.snapshot != nil && q.snapshot.Ahead
	if isForward {
		actionText = "Fast-forwarded"
	}
	snapshotName, srcPath := q.Get("snap"), ""
	if q.snapshot != nil {
		srcPath = string(q.snapshot.Path)
	} else {
		// To a copy on another pool: it is received here first.
		if !q.isTask {
			return q.startTask("rel", "snap"), nil
		}
		var err error
		if snapshotName, err = q.btrfsReceiveCopy(); err != nil {
			return nil, err
		}
		srcPath = btrfsSnapshotPath(q.pool.rootPath(), q.relPath) + "/" + snapshotName
	}
	// A rollback saves what is there now. A fast forward doesn't, once its popup has said so.
	savedText, err := q.btrfsReplaceSubvolume(srcPath, !isForward || !q.isFieldSet("forward"))
	if err != nil {
		return nil, err
	}
	return messageReply("%s", strings.TrimSpace(fmt.Sprintf("%s %s to %s. %s", actionText, label, snapshotName, savedText))), nil
}

// btrfsReplaceSubvolume swaps a writable snapshot of srcPath into the subvolume's place and deletes the old
// one, saved first as rollback_<time> with isOldSaved. Returns what to add to the message.
func (q *request) btrfsReplaceSubvolume(srcPath string, isOldSaved bool) (string, error) {
	subvolPath := q.pool.rootPath() + "/" + q.relPath
	folderPath, subvolName := filepath.Split(subvolPath)
	deleteSubvol := func(itemPath string) error {
		_, err := runCommand("btrfs", "subvolume", "delete", itemPath)
		return err
	}
	snapshotFolder := ""
	if isOldSaved {
		var err error
		if snapshotFolder, err = btrfsSnapshotFolder(q.pool.rootPath(), q.relPath, q.pool.rootPath()); err != nil {
			return "", err
		}
	}
	tempPath := makeTempPath(strings.TrimSuffix(folderPath, "/"))
	if _, err := runCommand("btrfs", "subvolume", "snapshot", srcPath, tempPath); err != nil {
		return "", fmt.Errorf("Rollback failed, nothing changed: %w", err)
	}
	oldPath := folderPath + "." + subvolName + ".rollback-" + timeStamp()
	if os.Rename(subvolPath, oldPath) != nil {
		_ = deleteSubvol(tempPath)
		return "", fmt.Errorf("Cannot move %s aside", subvolPath)
	}
	if os.Rename(tempPath, subvolPath) != nil {
		restoreErr := os.Rename(oldPath, subvolPath)
		_ = deleteSubvol(tempPath)
		if restoreErr != nil {
			return "", fmt.Errorf("Rollback failed, and the subvolume is still at %s: %w", oldPath, restoreErr)
		}
		return "", errors.New("Rollback failed, nothing changed")
	}
	savedText := ""
	if isOldSaved {
		snapshotName := "rollback_" + timeStamp()
		if _, err := runCommand("btrfs", "subvolume", "snapshot", "-r", oldPath, snapshotFolder+"/"+snapshotName); err != nil {
			return fmt.Sprintf("The version before could not be saved as a snapshot, so it is still at %s (%v)", oldPath, err), nil
		}
		savedText = "The version before is saved as " + snapshotName + "."
	}
	if err := deleteSubvol(oldPath); err != nil {
		savedText = strings.TrimSpace(fmt.Sprintf("%s The old copy could not be deleted: %s (%v)", savedText, oldPath, err))
	}
	return savedText, nil
}

// btrfsMakeTempSubvolume makes the subvolume a folder is converted into.
func btrfsMakeTempSubvolume(subvolPath, folderPath string) error {
	if _, err := runCommand("btrfs", "subvolume", "create", subvolPath); err != nil {
		return err
	}
	// Copy-on-write off: only the same can share its data.
	if output, _ := runCommand("lsattr", "-d", folderPath); strings.Contains(strings.SplitN(output, " ", 2)[0], "C") {
		_, _ = runCommand("chattr", "+C", subvolPath)
	}
	return nil
}

// btrfsCheckCopySpace is for a folder that needs a real copy.
func (q *request) btrfsCheckCopySpace(folderPath string) error {
	q.printToTask("btrfs can't share all of its data, so it is copied")
	isFitting, err := q.isFolderFitting(folderPath, freeBytes(q.pool.rootPath())-1<<30)
	if err == nil && !isFitting {
		err = errors.New("Not enough free space, nothing changed")
	}
	return err
}

// btrfsListNested lists the subvolumes in a folder, not those inside them.
func btrfsListNested(folderPath string) []string {
	nestedPaths := []string{}
	_ = filepath.WalkDir(folderPath, func(nestedPath string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() && nestedPath != folderPath && btrfsIsSubvolume(nestedPath) {
			nestedPaths = append(nestedPaths, nestedPath)
			return filepath.SkipDir
		}
		return nil
	})
	return nestedPaths
}
