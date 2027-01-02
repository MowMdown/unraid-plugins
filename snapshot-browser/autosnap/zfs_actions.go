package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// zfsCreateDataset: left as made it belongs to root, and SMB users can't write to it.
func (p Pool) zfsCreateDataset(relPath string) error {
	dataset := p.datasetName(relPath)
	if _, err := runCommand("zfs", "create", dataset); err != nil {
		return err
	}
	if mountedValue, _ := zfsGetProperty(dataset, "mounted"); mountedValue == "yes" {
		folderPath, _ := zfsGetProperty(dataset, "mountpoint")
		unraid.SetSharePermissions(folderPath)
	}
	return nil
}

// zfsDeleteDataset is stopped by snapshots and datasets inside, as destroying it takes them too.
// What a rollback set aside, or one fetched from a remote server, goes with its snapshots.
func (q *request) zfsDeleteDataset() error {
	dataset, isSetAside := q.pool.datasetName(q.relPath), q.item.Prev != "" || q.item.Fetched != ""
	if len(q.item.Snaps) > 0 && !isSetAside {
		return fmt.Errorf("%s contains snapshots: delete them first", q.relPath)
	}
	if childNames := q.items.listChildren(q.relPath); len(childNames) > 0 {
		return fmt.Errorf("%s contains %s: delete or move it first", q.relPath, childNames[0])
	}
	if !isSetAside {
		_, err := runCommand("zfs", "destroy", dataset)
		return err
	}
	for _, snapshot := range q.item.Snaps {
		if slices.ContainsFunc(snapshot.Holds, func(holdTag string) bool { return zfsHoldTarget(holdTag) == "" }) {
			return fmt.Errorf("%s@%s is held: release it first", q.relPath, snapshot.Name)
		}
	}
	// One restored from is what that is a clone of; the -R zfs would suggest destroys the clone too.
	for _, snapshot := range q.item.Snaps {
		if clones := zfsListClones(dataset + "@" + snapshot.Name); clones != "" {
			cloneNames := strings.ReplaceAll(strings.ReplaceAll(clones, q.pool.RootDataset+"/", ""), ",", ", ")
			return fmt.Errorf("%s can't be deleted: %s was made from it and still needs it", q.relPath, cloneNames)
		}
	}
	zfsReleaseSent(dataset, "")
	_, err := runCommand("zfs", "destroy", "-r", dataset)
	return err
}

// zfsListClones are the datasets made from a snapshot, comma separated.
func zfsListClones(snapshotName string) string {
	clones, _ := zfsGetProperty(snapshotName, "clones")
	return strings.TrimPrefix(clones, "-")
}

// zfsCloneDataset makes a writable dataset of a snapshot of a received one.
func (q *request) zfsCloneDataset() (any, error) {
	relPath := strings.Trim(q.newName, "/")
	if !relPathPattern.MatchString(relPath) {
		return nil, errBadName
	}
	if err := q.checkNameFree(relPath); err != nil {
		return nil, err
	}
	if err := q.pool.makeWritable(q.pool.datasetName(q.relPath)+"@"+q.snapshot.Name, relPath); err != nil {
		return nil, err
	}
	return messageReply("Created %s from %s", q.pool.datasetName(relPath), q.snapshot.Name), nil
}

// zfsRollbackDataset swaps in a promoted clone, not zfs rollback, so newer snapshots are kept. The old
// one is set aside as <name>_rollback_<time>, tagged snapshot-browser:prev=<rel>, for Revert.
func (q *request) zfsRollbackDataset() (any, error) {
	if err := q.items.zfsCheckRollback(q.relPath); err != nil {
		return nil, err
	}
	// Datasets inside would go with the renamed one.
	if childNames := q.items.listChildren(q.relPath); len(childNames) > 0 {
		return nil, fmt.Errorf("%s has child datasets (%s): move them out first.", q.relPath, strings.Join(childNames, ", "))
	}
	dataset, snapshotName, passphrase := q.pool.datasetName(q.relPath), q.snapshot.Name, q.Get("passphrase")
	if zfsIsKeyStatus(dataset, "available") {
		if err := zfsCheckKey(dataset, q.relPath, passphrase); err != nil {
			return nil, err
		}
	}
	tempPath, asideDataset := makeTempPath(path.Dir(dataset)), dataset+"_rollback_"+timeStamp()
	options, err := zfsListCloneOptions(dataset)
	if err != nil {
		return nil, err
	}
	commandLine := append([]string{"zfs", "clone"}, options...)
	if _, err := runCommand(append(commandLine, dataset+"@"+snapshotName, tempPath)...); err != nil {
		return nil, err
	}
	afterErr, err := zfsSwapDatasets(dataset, tempPath, asideDataset, q.relPath, q.isFieldSet("force"), passphrase)
	if err != nil {
		_, _ = runCommand("zfs", "destroy", tempPath)
		return nil, err
	}
	if afterErr != nil {
		return nil, afterErr
	}
	extraText := ""
	if count := len(q.item.Snaps.listNewer(snapshotName)); count > 0 {
		extraText = " with the " + formatCount(count, "newer snapshot")
	}
	return messageReply("Rolled back %s to %s. The version before is saved as %s%s.", q.relPath, snapshotName, path.Base(asideDataset), extraText), nil
}

// zfsCheckRollback: Revert only ever goes one back.
func (items Items) zfsCheckRollback(relPath string) error {
	for _, item := range items {
		if item.Prev == relPath {
			return fmt.Errorf("%s is already rolled back. Revert it first, or delete %s to keep it as it is.", relPath, path.Base(item.Rel))
		}
	}
	return nil
}

// zfsRollbackRoot: the root dataset can't be renamed, so zfs rollback, which destroys newer snapshots.
func (q *request) zfsRollbackRoot() (any, error) {
	newerSnapshots := q.item.Snaps.listNewer(q.snapshot.Name)
	if heldNames := newerSnapshots.listHeldNames(); len(heldNames) > 0 {
		return nil, fmt.Errorf("Newer snapshots are held: %s. Release them first.", strings.Join(heldNames, ", "))
	}
	commandLine, warningText := []string{"zfs", "rollback"}, ""
	if len(newerSnapshots) > 0 {
		commandLine, warningText = append(commandLine, "-r"), " and deleted "+formatCount(len(newerSnapshots), "newer snapshot")
	}
	if _, err := runCommand(append(commandLine, q.pool.RootDataset+"@"+q.snapshot.Name)...); err != nil {
		return nil, err
	}
	return messageReply("Rolled back %s to %s%s", q.pool.ID, q.snapshot.Name, warningText), nil
}

// zfsRevert, on zfs: what a rollback set aside is live again, with its older snapshots (zfsSwapDatasets).
func zfsRevert(req *request) (any, error) {
	if err := checkDestructive(); err != nil {
		return nil, err
	}
	if req.pool.FS != "zfs" || req.item == nil || req.item.Prev == "" {
		return nil, errors.New("Not a dataset from before a rollback")
	}
	relPath := req.item.Prev
	newItem := req.items.findItem(relPath)
	if newItem == nil || newItem.Recv {
		return nil, fmt.Errorf("%s is not here to revert", relPath)
	}
	if childNames := req.items.listChildren(relPath); len(childNames) > 0 {
		return nil, fmt.Errorf("%s has child datasets (%s): a revert would lose them. Move them out first.", relPath, strings.Join(childNames, ", "))
	}
	if newItem.Mnt != "" {
		const risk = "Reverting while they run can crash them, and what they write during it can be lost."
		if err := req.warnPathUsed(string(newItem.Mnt), relPath, risk, true); err != nil {
			return nil, err
		}
	}
	liveDataset, asideDataset := req.pool.datasetName(relPath), req.pool.datasetName(req.relPath)
	if err := zfsCheckRevert(liveDataset, asideDataset, newItem); err != nil {
		return nil, err
	}
	passphrase := req.Get("passphrase")
	if zfsIsKeyStatus(liveDataset, "available") {
		var err error
		// After a swap it isn't a clone, and has its own key.
		if zfsIsCloneOf(asideDataset, liveDataset) {
			err = zfsCheckKey(liveDataset, relPath, passphrase)
		} else if zfsIsKeyStatus(asideDataset, "unavailable") {
			err = zfsCheckKey(asideDataset, req.relPath, passphrase)
		}
		if err != nil {
			return nil, err
		}
	}
	tempPath := makeTempPath(path.Dir(asideDataset))
	if _, err := runCommand("zfs", "rename", asideDataset, tempPath); err != nil {
		return nil, err
	}
	afterErr, err := zfsSwapDatasets(liveDataset, tempPath, asideDataset, relPath, req.isFieldSet("force"), passphrase)
	if err != nil {
		_, _ = runCommand("zfs", "rename", tempPath, asideDataset)
		return nil, err
	}
	if afterErr != nil {
		return nil, afterErr
	}
	warningText := ""
	if _, err := runCommand("zfs", "destroy", "-r", asideDataset); err != nil {
		warningText = fmt.Sprintf(" The rolled back version could not be deleted, so it is still there as %s: %v", path.Base(asideDataset), err)
	}
	return messageReply("Reverted %s.%s", relPath, warningText), nil
}

// zfsCheckRevert stops a revert when a snapshot taken since the rollback is held or has clones.
func zfsCheckRevert(liveDataset, asideDataset string, item *Item) error {
	newerSnapshots := item.Snaps
	originDataset, _ := zfsGetProperty(asideDataset, "origin")
	if originSnapshotName, ok := strings.CutPrefix(originDataset, liveDataset+"@"); ok {
		newerSnapshots = newerSnapshots.listNewer(originSnapshotName)
	}
	if heldNames := newerSnapshots.listHeldNames(); len(heldNames) > 0 {
		return fmt.Errorf("A revert would delete %s's snapshots taken since the rollback, but some are held: %s. Release them first.", item.Rel, strings.Join(heldNames, ", "))
	}
	for _, snapshot := range newerSnapshots {
		if cloneNames := zfsListClones(liveDataset + "@" + snapshot.Name); cloneNames != "" {
			return fmt.Errorf("A revert would delete %s's snapshot %s, but %s was made from it. Delete that first.", item.Rel, snapshot.Name, cloneNames)
		}
	}
	return nil
}

var zfsNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.: -]+$`)

// zfsIsSharingBlocks: zfs block cloning works on this pool, so copies take no space.
func (p Pool) zfsIsSharingBlocks() bool {
	output, _ := runCommand("zpool", "get", "-H", "-o", "value", "feature@block_cloning", p.RootDataset)
	moduleSetting, _ := os.ReadFile("/sys/module/zfs/parameters/zfs_bclone_enabled")
	feature := strings.TrimSpace(output)
	return (feature == "enabled" || feature == "active") && strings.TrimSpace(string(moduleSetting)) == "1"
}

// zfsMakeTempDataset makes the dataset a folder is converted into, and says where it is mounted.
func zfsMakeTempDataset(dataset string) (mountPath string, err error) {
	_, err = runCommand("zfs", "create", dataset)
	if mountedValue, _ := zfsGetProperty(dataset, "mounted"); err == nil && mountedValue != "yes" {
		err = errors.New("The new dataset is not mounted, nothing changed")
	}
	if err != nil {
		_, _ = runCommand("zfs", "destroy", "-r", dataset) // it can be there, only not mounted
		return "", err
	}
	mountPath, _ = zfsGetProperty(dataset, "mountpoint")
	return mountPath, nil
}

func (q *request) zfsCheckFolderSpace(folderPath string) error {
	if q.pool.zfsIsSharingBlocks() {
		q.printToTask("Space: block cloning is on, no extra space needed")
		return nil
	}
	isFitting, err := q.isFolderFitting(folderPath, zfsFreeBytes(q.pool.datasetName(q.relPath)))
	if err == nil && !isFitting {
		err = errors.New("Not enough free space, nothing changed")
	}
	return err
}

// zfsListNested lists where the datasets of one are mounted, or would be.
func (p Pool) zfsListNested(relPath string) ([]string, error) {
	output, err := runCommand("zfs", "list", "-H", "-o", "mountpoint", "-r", p.datasetName(relPath))
	return splitLines(output), err
}
