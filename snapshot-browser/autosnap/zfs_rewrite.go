package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// ======== Rewrite ========

// Rewriting a zfs dataset copies its files into <name>.rewrite with the properties picked, as those
// only apply to what is written after a change. A swap then trades their places.

const rewriteSuffix = ".rewrite"

func zfsRewrite(req *request) (any, error) {
	if unraid.IsStopping() {
		return nil, errArrayStopping
	}
	if req.pool.FS != "zfs" || !req.isLiveItem() || req.relPath == "" || req.item.Mnt == "" || req.item.Recv || req.item.Prev != "" {
		return nil, errors.New("Unknown dataset")
	}
	relPath, targetRelPath, livePath := req.relPath, req.relPath+rewriteSuffix, string(req.item.Mnt)
	if err := req.checkNameFree(targetRelPath); err != nil {
		return nil, fmt.Errorf("%w: rename or delete it first", err)
	}
	if childNames := req.items.listChildren(relPath); len(childNames) > 0 {
		return nil, fmt.Errorf("%s has child datasets (%s): they would not be in the copy. Move them out first.", relPath, strings.Join(childNames, ", "))
	}
	newValues, _, err := req.parsePostedProperties()
	if err != nil {
		return nil, err
	}
	dataset := req.pool.datasetName(relPath)
	livePool, _ := zfsGetProperty(dataset, "encryption")
	if parentDataset, _ := zfsGetProperty(path.Dir(dataset), "encryption"); livePool != "off" && parentDataset == "off" {
		return nil, fmt.Errorf("%s is encrypted and %s is not, so the copy would not be encrypted", relPath, path.Dir(dataset))
	}
	if !req.isTask {
		const risk = "Data written to the current dataset during a rewrite will not transfer.\nStop all containers and/or VMs first."
		if err := req.warnUser(relPath+" is in use", req.pool.listPathUsers(livePath, false), risk); err != nil {
			return nil, err
		}
		return req.startTask("rel", "props"), nil
	}

	req.printToTask("Rewriting %s into %s", relPath, targetRelPath)
	neededBytes, err := zfsRewriteSize(dataset, newValues)
	if err != nil {
		return nil, err
	}
	if !req.hasFreeSpace(neededBytes, zfsFreeBytes(path.Dir(dataset))) {
		return nil, errors.New("Not enough free space, nothing changed")
	}
	options, isReadOnly, err := zfsRewriteProperties(dataset, newValues)
	if err != nil {
		return nil, err
	}
	// Copied from a snapshot, so that all of it is of one moment.
	snapshotName := "rewrite_" + timeStamp()
	if _, err := runCommand("zfs", "snapshot", dataset+"@"+snapshotName); err != nil {
		return nil, err
	}
	err = req.zfsCopyDataset(livePath+"/.zfs/snapshot/"+snapshotName, dataset, req.pool.datasetName(targetRelPath), options)
	_, saveErr := runCommand("zfs", "destroy", dataset+"@"+snapshotName)
	if err != nil {
		return nil, fmt.Errorf("%w. %s is unchanged", err, relPath)
	}
	warningText := ""
	if saveErr != nil {
		warningText += fmt.Sprintf(", but could not delete %s@%s", dataset, snapshotName)
	}
	if isReadOnly {
		if _, err := runCommand("zfs", "set", "readonly=on", req.pool.datasetName(targetRelPath)); err != nil {
			warningText += ", but could not make it read-only"
		}
	}
	return messageReply("Rewrote %s into %s%s. %s is unchanged: use Swap on %s to put it in its place.", relPath, targetRelPath, warningText, relPath, targetRelPath), nil
}

// zfsCopyDataset copies a snapshot of dataset into a new dataset, made under a staging name that goes
// again when something fails.
func (q *request) zfsCopyDataset(srcSnapshotName, dataset, targetDataset string, options []string) (err error) {
	tempDataset := makeTempPath(path.Dir(targetDataset))
	referencedBytes := func(dataset string) int64 {
		value, _ := zfsGetProperty(dataset, "logicalreferenced")
		byteCount, _ := strconv.ParseInt(value, 10, 64)
		return byteCount
	}
	totalBytes := max(1, referencedBytes(dataset))
	ended := sendToFooter(func(result string) any {
		return jsonObject{"id": os.Getpid(), "at": time.Now().Unix(), "name": poolItemName(q.pool.ID, q.relPath), "percent": min(99, referencedBytes(tempDataset)*100/totalBytes), "done": result}
	})
	defer func() { ended(err) }()
	defer func() {
		if datasetType, _ := zfsGetProperty(tempDataset, "type"); err != nil && datasetType != "" {
			q.printToTask("Undoing: deleting %s", tempDataset)
			_, _ = runCommand("zfs", "destroy", "-r", tempDataset)
		}
	}()
	commandLine := []string{"zfs", "create"}
	for _, option := range options {
		commandLine = append(commandLine, "-o", option)
	}
	_, err = runCommand(append(commandLine, tempDataset)...)
	if mountedValue, _ := zfsGetProperty(tempDataset, "mounted"); err == nil && mountedValue != "yes" {
		err = errors.New("The new dataset is not mounted")
	}
	if err != nil {
		return err
	}
	q.printToTask("Created %s", tempDataset)
	q.printToTask("Settings: %s", strings.Join(options, ", "))
	mountPath, _ := zfsGetProperty(tempDataset, "mountpoint")
	// Opening it mounts it: before that its files are not on its filesystem, and not counted.
	if _, err := os.ReadDir(srcSnapshotName); err != nil {
		return fmt.Errorf("Cannot open the snapshot: %w", err)
	}
	if err := q.copyFolder(srcSnapshotName, mountPath, "--reflink=never"); stopContext.Err() != nil {
		return errors.New("Aborted")
	} else if err != nil {
		q.printToTask("%v", err)
		return errors.New("Copy failed")
	}
	if err := copyPermissions(mountPath, srcSnapshotName); err != nil {
		return fmt.Errorf("Cannot set owner and permissions: %w", err)
	}
	_, err = runCommand("zfs", "rename", tempDataset, targetDataset)
	return err
}

// zfsRewriteSize is the most the copy can take: its size without compression if that changes.
func zfsRewriteSize(dataset string, newValues map[string]string) (int64, error) {
	oldCompression, _ := zfsGetProperty(dataset, "compression")
	newCompression, isChanging := newValues["compression"]
	if isChanging && newCompression == "" {
		newCompression, _ = zfsGetProperty(path.Dir(dataset), "compression")
	}
	sizeText := "referenced"
	if isChanging && newCompression != oldCompression && oldCompression != "off" {
		sizeText = "logicalreferenced"
	}
	value, _ := zfsGetProperty(dataset, sizeText)
	byteCount, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("Cannot read the size of %s, nothing changed", dataset)
	}
	return byteCount, nil
}

// zfsRewriteProperties are the settings of dataset with the changes in newValues ("": not set), name=value.
func zfsRewriteProperties(dataset string, newValues map[string]string) (options []string, isReadOnly bool, err error) {
	ownSettings, err := zfsListCloneOptions(dataset)
	values := map[string]string{}
	for _, option := range ownSettings {
		if name, value, isSet := strings.Cut(option, "="); isSet {
			values[name] = value
		}
	}
	// These can only be set when it is made.
	for _, name := range []string{"casesensitivity", "normalization", "utf8only"} {
		values[name], _ = zfsGetProperty(dataset, name)
	}
	maps.Copy(values, newValues)
	isReadOnly = values["readonly"] == "on"
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if value := values[name]; name != "canmount" && name != "readonly" && value != "" && value != "-" {
			options = append(options, name+"="+value)
		}
	}
	return options, isReadOnly, err
}

// zfsSwap, on zfs: a rewritten one takes the place of its original, which Revert can put back.
func zfsSwap(req *request) (any, error) {
	if err := checkDestructive(); err != nil {
		return nil, err
	}
	relPath, isSet := strings.CutSuffix(req.relPath, rewriteSuffix)
	if req.pool.FS != "zfs" || !isSet || !req.isLiveItem() || req.item.Recv || req.item.Prev != "" {
		return nil, errors.New("Not a rewritten dataset")
	}
	oldItem := req.items.findItem(relPath)
	if oldItem == nil || relPath == "" || oldItem.Recv || oldItem.Prev != "" {
		return nil, fmt.Errorf("%s is not here to swap with", relPath)
	}
	if err := req.items.zfsCheckRollback(relPath); err != nil {
		return nil, err
	}
	for _, item := range []*Item{oldItem, req.item} {
		if childNames := req.items.listChildren(item.Rel); len(childNames) > 0 {
			return nil, fmt.Errorf("%s has child datasets (%s): move them out first.", item.Rel, strings.Join(childNames, ", "))
		}
		if item.Mnt == "" {
			continue
		}
		// Not one to go past: what runs would keep using the old one.
		if pathUsers := req.pool.listPathUsers(string(item.Mnt), true); len(pathUsers) > 0 {
			return nil, fmt.Errorf("%s is in use (%s). Stop Docker and VMs first.", item.Rel, strings.Join(pathUsers, ", "))
		}
	}
	// It goes in unmounted, and gets the mount settings of the place.
	liveDataset, newDataset := req.pool.datasetName(relPath), req.pool.datasetName(req.relPath)
	canmountValue, _ := zfsGetProperty(newDataset, "canmount")
	mountedValue, _ := zfsGetProperty(newDataset, "mounted")
	undo := func() {
		_, _ = runCommand("zfs", "set", "canmount="+canmountValue, newDataset)
		if mountedValue == "yes" {
			_, _ = runCommand("zfs", "mount", newDataset)
		}
	}
	_, _ = runCommand("zfs", "set", "canmount=noauto", newDataset)
	if mountedValue == "yes" {
		if _, err := runCommand("zfs", "unmount", newDataset); err != nil {
			undo()
			return nil, fmt.Errorf("Cannot unmount %s, nothing changed: %w", req.relPath, err)
		}
	}
	output := liveDataset + "_rollback_" + timeStamp()
	afterErr, err := zfsSwapDatasets(liveDataset, newDataset, output, relPath, false, "")
	if err != nil {
		undo()
		return nil, err
	}
	if afterErr != nil {
		return nil, afterErr
	}
	return messageReply("Swapped %s with %s. The old one is saved as %s: Revert puts it back, and deleting it keeps the new one.", relPath, req.relPath, path.Base(output)), nil
}
