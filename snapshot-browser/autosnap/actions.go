package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// ======== Create, rename and delete ========

// readNewName is the name given to one, relative to the pool; with /mnt/<pool>/ or <pool>/ in front too.
func (q *request) readNewName() (string, error) {
	newName := strings.Trim(q.newName, "/")
	for _, prefix := range []string{strings.TrimPrefix(q.pool.rootPath(), "/") + "/", q.pool.ID + "/"} {
		if relPath, ok := strings.CutPrefix(newName, prefix); ok {
			newName = relPath
			break
		}
	}
	if !relPathPattern.MatchString(newName) {
		return "", errBadName
	}
	return newName, nil
}

// checkNameFree says why a name can't be used: a subvolume, or a .snapshots folder.
func (q *request) checkNameFree(relPath string) error {
	item := q.items.findItem(relPath)
	switch {
	case item == nil:
		return nil
	case item.Orphan:
		return fmt.Errorf("%s/%s already exists", storeName, relPath)
	}
	return fmt.Errorf("%s already exists", relPath)
}

func createItem(req *request) (any, error) {
	relPath, err := req.readNewName()
	if err != nil {
		return nil, err
	}
	// A new subvolume may take the name of one that is gone, and its snapshots.
	if item := req.items.findItem(relPath); item != nil && !item.Orphan {
		return nil, req.checkNameFree(relPath)
	}
	if req.pool.FS == "zfs" {
		return okReply, req.pool.zfsCreateDataset(relPath)
	}
	return okReply, req.pool.btrfsCreateSubvolume(relPath)
}

var errUnknownItem = errors.New("Unknown item")

func renameItem(req *request) (any, error) {
	if !req.isLiveItem() || req.relPath == "" {
		return nil, errUnknownItem
	}
	relPath, err := req.readNewName()
	if err == nil {
		err = req.checkNameFree(relPath)
	}
	if err != nil {
		return nil, err
	}
	if req.pool.FS == "zfs" {
		_, err := runCommand("zfs", "rename", req.pool.datasetName(req.relPath), req.pool.datasetName(relPath))
		return okReply, err
	}
	return okReply, req.pool.btrfsRenameSubvolume(req.relPath, relPath)
}

// listChildren lists the subvolumes or datasets in relPath, at any depth.
func (items Items) listChildren(relPath string) []string {
	relPaths := []string{}
	for _, item := range items {
		if item.Rel != "" && isInside(item.Rel, relPath) && !item.Orphan {
			relPaths = append(relPaths, item.Rel)
		}
	}
	return relPaths
}

func deleteItem(req *request) (any, error) {
	if !req.isLiveItem() || req.relPath == "" {
		return nil, errUnknownItem
	}
	if req.pool.FS == "zfs" {
		return okReply, req.zfsDeleteDataset()
	}
	return okReply, req.btrfsDeleteSubvolume()
}

// deleteFolder deletes a plain folder with all in it, as a task unless it is empty.
func deleteFolder(req *request) (any, error) {
	if err := checkDestructive(); err != nil {
		return nil, err
	}
	folderPath, _, err := req.checkPlainFolder()
	if err != nil {
		return nil, err
	}
	if !req.isTask {
		riskText := "What uses it loses its files. Stop them first to be safe."
		if err := req.warnUser(req.newName+" is in use", req.pool.listPathUsers(folderPath, true), riskText); err != nil {
			return nil, err
		}
		if os.Remove(folderPath) == nil { // only an empty one
			return okReply, nil
		}
		return req.startTask("rel", "name"), nil
	}
	req.printToTask("Deleting %s", folderPath)
	// Never into another subvolume, dataset or mount, even one made since the check.
	if err := req.streamCommand("rm", "-rf", "--one-file-system", "--", folderPath); err != nil {
		return nil, fmt.Errorf("%s is not deleted, or only in part: %w", folderPath, err)
	}
	return messageReply("Deleted %s", folderPath), nil
}

// checkPlainFolder is the folder name in the item: nothing else is mounted or kept in it.
func (q *request) checkPlainFolder() (folderPath, relPath string, err error) {
	switch {
	case !q.isLiveItem() || q.item.Recv || q.item.Mnt == "":
		return "", "", errors.New("Unknown " + q.pool.itemKind())
	case unraid.IsStopping():
		return "", "", errArrayStopping
	case q.newName == "" || strings.Contains(q.newName, "/") || q.newName[0] == '.':
		return "", "", errors.New("Bad folder name")
	}
	parentPath := string(q.item.Mnt)
	folderPath, relPath = parentPath+"/"+q.newName, q.newName
	if q.relPath != "" {
		relPath = q.relPath + "/" + q.newName
	}
	info, err := os.Lstat(folderPath)
	if err != nil || !info.IsDir() || q.items.findItem(relPath) != nil || listChildTypes(parentPath)[folderPath] != "" {
		return "", "", fmt.Errorf("%s is not a plain folder", folderPath)
	}
	childNames, err := q.pool.listNested(folderPath, q.item)
	if err == nil && len(childNames) > 0 {
		err = fmt.Errorf("%s holds other mounts, subvolumes or datasets (%s): move them out first.",
			folderPath, strings.Join(childNames[:min(5, len(childNames))], ", "))
	}
	return folderPath, relPath, err
}

// createFromSnapshot makes a writable one of a snapshot of a received or deleted one. The snapshots stay.
func createFromSnapshot(req *request) (any, error) {
	if req.item == nil || !req.item.Recv {
		if req.pool.FS == "zfs" {
			return nil, errors.New("Not a received dataset")
		}
		return nil, errors.New("Not a received or deleted subvolume")
	}
	if req.snapshot == nil && req.poolCopy == nil {
		return nil, errUnknownSnapshot
	}
	if req.pool.FS == "zfs" {
		return req.zfsCloneDataset()
	}
	return req.btrfsImportSubvolume()
}

func replicateItem(req *request) (any, error) {
	isPicked := req.Get("snap") != ""
	switch {
	case req.item == nil || req.relPath == "":
		return nil, errors.New("Pick a dataset or subvolume, not the pool root")
	case unraid.IsStopping():
		return nil, errArrayStopping
	// Any snapshot can be sent, also a received one or one whose subvolume is gone.
	case isPicked && (req.snapshot == nil || !req.snapshot.RO):
		return nil, errors.New("Pick a read-only snapshot")
	// Without one it takes a new one, and the next receive into a copy would fail on that.
	case !isPicked && (req.item.Recv || !req.isLiveItem()):
		return nil, errors.New("This is a received copy: pick one of its snapshots to send")
	}
	// An autosnap it takes has the period of the replication schedule for this.
	run := &replicationRun{srcPool: req.pool, relPath: req.relPath, every: "daily", wantedName: req.Get("snap"), noHold: req.item.Recv && findSrcServer(req.item.From) != "", printLine: req.printToTask}
	schedules := readSchedules()
	if !req.item.Recv {
		run.sameNameCount = countSameTargets(schedules.Repls, req.pool.ID, req.relPath, req.Get("target"))
	}
	for _, replication := range schedules.Repls {
		if replication.Pool == req.pool.ID && replication.Rel == req.relPath && replication.Target == req.Get("target") {
			run.every = replication.intervalPeriod()
		}
	}
	var err error
	if run.target, err = findTarget(req.Get("target"), req.pool, req.pools); err != nil {
		return nil, err
	}
	if !req.isTask {
		return req.startTask("rel", "target", "snap"), nil
	}
	if _, err := run.runReplication(); err != nil {
		return nil, err
	}
	// The others hold or mark the base themselves.
	if local, ok := run.target.(*localTarget); ok && req.pool.FS == "zfs" && !req.item.Recv {
		items, err := req.pool.listItems()
		if err == nil {
			err = markSharedSnapshots(items, req.pool, []Pool{local.Pool})
		}
		if err == nil {
			err = req.pool.zfsHoldBase(items, req.relPath, local.ID)
		}
		if err != nil {
			req.printToTask("Could not hold the base: %v", err)
		}
	}
	itemName := req.relPath
	if run.wantedName != "" {
		itemName += "@" + run.wantedName
	}
	return messageReply("Replicated %s to %s", itemName, run.target.targetName()), nil
}

// findTarget is a pool here by its name, or remote:<server>:<its pool>.
func findTarget(targetName string, srcPool Pool, pools []Pool) (target, error) {
	if match := remoteTargetPattern.FindStringSubmatch(targetName); match != nil {
		server := readRemotes().findSendServer(match[1])
		if server == nil {
			return nil, fmt.Errorf("no remote server %s (Remote tab)", match[1])
		}
		if !poolNamePattern.MatchString(match[2]) {
			return nil, fmt.Errorf("Pick a pool on %s", match[1])
		}
		return &remoteTarget{SendTo: server, remotePool: match[2]}, nil
	}
	pool, ok := findPool(pools, targetName)
	switch {
	case !ok:
		return nil, fmt.Errorf("%s not mounted", targetName)
	case pool.FS != srcPool.FS || pool.ID == srcPool.ID:
		return nil, fmt.Errorf("%s is not a %s pool to send to", targetName, srcPool.FS)
	}
	return &localTarget{Pool: pool}, nil
}

// ======== Rollback and revert ========

// Destructive mode only.

func checkDestructive() error {
	if !readSettings().Destructive {
		return errors.New("Turn on Destructive mode first")
	}
	if unraid.IsStopping() {
		return errArrayStopping
	}
	return nil
}

func rollbackItem(req *request) (any, error) {
	if err := checkDestructive(); err != nil {
		return nil, err
	}
	label := req.itemName(req.relPath)
	switch {
	case !req.isLiveItem() || req.snapshot == nil && req.poolCopy == nil:
		return nil, errUnknownSnapshot
	case req.item.Recv:
		action := "Import Subvolume"
		if req.pool.FS == "zfs" {
			action = "Clone Dataset"
		}
		return nil, fmt.Errorf("This is a received copy: use %s instead", action)
	case req.item.Prev != "":
		return nil, errors.New("Revert it first")
	}
	if req.item.Mnt != "" {
		const risk = "Rolling back while they run can crash them, and what they write during it can be lost."
		if err := req.warnPathUsed(string(req.item.Mnt), label, risk, req.relPath != ""); err != nil {
			return nil, err
		}
	}
	switch {
	case req.pool.FS == "zfs" && req.relPath == "":
		return req.zfsRollbackRoot()
	case req.pool.FS == "zfs":
		return req.zfsRollbackDataset()
	case req.relPath == "":
		return nil, errors.New("The top level of a btrfs pool cannot be rolled back")
	}
	return req.btrfsRollbackSubvolume(label)
}

func (snaps Snapshots) listNewer(snapshotName string) Snapshots {
	return snaps[slices.IndexFunc(snaps, func(snapshot Snapshot) bool { return snapshot.Name == snapshotName })+1:]
}

func (snaps Snapshots) listHeldNames() []string {
	heldNames := []string{}
	for _, snapshot := range snaps {
		if len(snapshot.Holds) > 0 {
			heldNames = append(heldNames, snapshot.Name)
		}
	}
	return heldNames
}

// ======== Convert ========

// Converting a folder into a subvolume (cp --reflink) or dataset (cp) of the same name.
// The folder is kept as .<name>.old-<time>.

func convertFolder(req *request) (any, error) {
	kind, newName := req.pool.itemKind(), req.newName
	folderPath, relPath, err := req.checkPlainFolder()
	if err != nil {
		return nil, err
	}
	if req.pool.FS == "zfs" && !zfsNamePattern.MatchString(newName) {
		return nil, errors.New("zfs names take only letters, digits and _ . : - or space: rename the folder first")
	}
	parentPath := string(req.item.Mnt)
	if !req.isTask {
		risks, riskText := req.listConvertRisks(folderPath)
		if err := req.warnUser("Before converting "+newName, risks, riskText); err != nil {
			return nil, err
		}
		return req.startTask("rel", "name"), nil
	}

	oldPath := parentPath + "/." + newName + ".old-" + timeStamp()
	req.printToTask("Converting %s into a %s", folderPath, kind)
	req.printToTask("Checked: a plain folder, nothing mounted inside, %s is free", oldPath)
	if err := req.checkFolderSpace(folderPath); err != nil {
		return nil, err
	}
	tempPath := makeTempPath(parentPath)
	mountedPath, removeCommand := tempPath, []string{"btrfs", "subvolume", "delete", tempPath}
	if req.pool.FS == "zfs" {
		tempPath = req.pool.datasetName(req.relPath) + "/" + path.Base(tempPath)
		removeCommand = []string{"zfs", "destroy", "-r", tempPath}
		mountedPath, err = zfsMakeTempDataset(tempPath)
	} else {
		err = btrfsMakeTempSubvolume(tempPath, folderPath)
	}
	if err != nil {
		return nil, err
	}
	req.printToTask("Created %s %s", kind, tempPath)
	undoConvert := func(reason error) (any, error) {
		req.printToTask("Undoing: deleting %s", tempPath)
		_, _ = runCommand(removeCommand...)
		return nil, reason
	}
	reflinkOption := "--reflink=auto"
	if req.pool.FS == "btrfs" {
		reflinkOption = "--reflink=always"
	}
	err = req.copyFolder(folderPath, mountedPath, reflinkOption)
	if err != nil && req.pool.FS == "btrfs" && stopContext.Err() == nil {
		// Files with copy-on-write on and off: a real copy of what can't be shared.
		req.printToTask("%v", err)
		if err := req.btrfsCheckCopySpace(folderPath); err != nil {
			return undoConvert(err)
		}
		err = req.copyFolder(folderPath, mountedPath, "--reflink=auto")
	}
	if stopContext.Err() != nil {
		return undoConvert(errAborted)
	}
	if err != nil {
		req.printToTask("%v", err)
		return undoConvert(errors.New("Copy failed, nothing changed"))
	}
	req.printToTask("Setting owner and permissions from %s", folderPath)
	if err := copyPermissions(mountedPath, folderPath); err != nil {
		return undoConvert(fmt.Errorf("Cannot set owner and permissions, nothing changed: %w", err))
	}
	req.printToTask("Renaming %s to %s", folderPath, oldPath)
	if os.Rename(folderPath, oldPath) != nil {
		return undoConvert(fmt.Errorf("Cannot rename %s, nothing changed", folderPath))
	}
	req.printToTask("Putting the new %s in its place", kind)
	if req.pool.FS == "zfs" {
		_, err = runCommand("zfs", "rename", tempPath, req.pool.datasetName(relPath))
	} else {
		err = os.Rename(mountedPath, folderPath)
	}
	if err != nil {
		req.printToTask("Undoing: renaming %s back to %s", oldPath, folderPath)
		if restoreErr := os.Rename(oldPath, folderPath); restoreErr != nil {
			return undoConvert(fmt.Errorf("Convert failed, and the folder is still at %s: %w", oldPath, err))
		}
		return undoConvert(fmt.Errorf("Convert failed, nothing changed: %w", err))
	}
	return messageReply("Converted %s. The old folder is kept as %s: delete it when you are happy.", newName, path.Base(oldPath)), nil
}

// listConvertRisks: what the user should know first, and may go past.
func (q *request) listConvertRisks(folderPath string) (risks []string, riskText string) {
	risks = q.pool.listPathUsers(folderPath, true)
	if len(risks) > 0 {
		riskText = "Stop what uses it first: it keeps using the old folder. "
	}
	if count := countOutsideLinks(folderPath); count > 0 {
		verbText := " have"
		if count == 1 {
			verbText = " has"
		}
		risks = append(risks, formatCount(count, "file")+verbText+" hardlinks outside it")
		riskText += "Those links become separate copies, and new ones (Sonarr, Radarr) fall back to copying, so it uses more space."
	}
	return risks, strings.TrimSpace(riskText)
}

func (q *request) checkFolderSpace(folderPath string) error {
	if q.pool.FS == "btrfs" {
		q.printToTask("Space: reflink copy, no extra space needed")
		return nil
	}
	return q.zfsCheckFolderSpace(folderPath)
}

func (q *request) isFolderFitting(folderPath string, freeBytes int64) (bool, error) {
	q.printToTask("Space: measuring %s...", folderPath)
	output, err := commandOutput(longCommand("du", "-sxB1", folderPath))
	if stopContext.Err() != nil {
		return false, errAborted
	}
	sizeText, _, _ := strings.Cut(output, "\t")
	byteCount, closeErr := strconv.ParseInt(sizeText, 10, 64)
	if closeErr != nil {
		return false, fmt.Errorf("Cannot measure %s, nothing changed: %w", folderPath, errors.Join(err, closeErr))
	}
	return q.hasFreeSpace(byteCount, freeBytes), nil
}

func (q *request) hasFreeSpace(neededBytes, freeBytes int64) bool {
	unitBytes, name := 1e9, "GB"
	if q.pool.FS == "zfs" { // as the table shows them
		unitBytes, name = 1<<30, "GiB"
	}
	q.printToTask("Space: needs %.1f %s, %.1f %s free", float64(neededBytes)/unitBytes, name, float64(freeBytes)/unitBytes, name)
	return neededBytes <= freeBytes
}

// copyFolder copies a folder's contents into another, counting the lines of cp -v for the progress.
func (q *request) copyFolder(folderPath, targetPath, reflinkOption string) error {
	q.printToTask("Counting files in %s...", folderPath)
	totalCount := max(1, countFiles(folderPath))
	if stopContext.Err() != nil {
		return errAborted
	}
	q.printToTask("Copying %d files and folders from %s/ to %s/", totalCount, folderPath, targetPath)
	startTime := time.Now()
	command := longCommand("cp", "-av", reflinkOption, folderPath+"/.", targetPath+"/")
	command.Env = append(os.Environ(), "LC_ALL=C")
	output, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	waitCommand, err := startCommand(command)
	if err != nil {
		return err
	}
	doneCount, lastUpdate := 0, time.Time{}
	for reader := bufio.NewReader(output); ; {
		line, err := reader.ReadString('\n')
		if strings.Contains(line, " -> ") {
			doneCount++
			if time.Since(lastUpdate) >= time.Second/2 {
				lastUpdate = time.Now()
				fmt.Print(progressBar(doneCount, totalCount) + "\r")
			}
		}
		if err != nil {
			if err != io.EOF {
				_ = output.Close()
			}
			break
		}
	}
	if err := waitCommand(); err != nil {
		fmt.Println()
		return err
	}
	fmt.Println(progressBar(totalCount, totalCount))
	copiedCount := countFiles(targetPath)
	if stopContext.Err() != nil {
		return errAborted
	}
	q.printToTask("Copied %d files and folders in %ds", copiedCount, int(time.Since(startTime).Seconds()))
	return nil
}

func countFiles(folderPath string) int {
	count := 0
	walkFilesystem(folderPath, func(string, *syscall.Stat_t) { count++ })
	return count
}

func progressBar(count, totalCount int) string {
	count = min(count, totalCount)
	percent := count * 100 / totalCount
	filledCount := percent * 40 / 100
	return fmt.Sprintf("[%s%s] %3d%%  %d/%d", strings.Repeat("#", filledCount), strings.Repeat(".", 40-filledCount), percent, count, totalCount)
}

// ======== What is in use ========

// warnPathUsed warns when something uses a path. The user may go on.
func (q *request) warnPathUsed(itemPath, label, riskText string, isMoving bool) error {
	if q.isTask || q.isFieldSet("force") {
		return nil
	}
	return q.warnUser(label+" is in use", q.pool.listPathUsers(itemPath, isMoving), riskText+" Stop them first to be safe.")
}

// listPathUsers lists the open files, containers and VMs that use a path, on its own filesystem only.
// isMoving: it gets unmounted or renamed, so containers that bind a folder above it count too.
func (p Pool) listPathUsers(usedPath string, isMoving bool) []string {
	var folderInfo syscall.Stat_t
	pathUsers := []string{}
	if syscall.Stat(usedPath, &folderInfo) != nil {
		return pathUsers
	}
	isInside := func(filePath string) bool {
		var info syscall.Stat_t
		return (filePath == usedPath || strings.HasPrefix(filePath, usedPath+"/")) && syscall.Stat(filePath, &info) == nil && info.Dev == folderInfo.Dev
	}
	if programNames := listOpenFiles(isInside); len(programNames) > 0 {
		pathUsers = append(pathUsers, "Open files: "+strings.Join(programNames, ", "))
	}
	programNames, vmNames := []string{}, []string{}
	for _, container := range listContainers() {
		if slices.ContainsFunc(container.mounts, func(mount mount) bool {
			srcPath := unraid.PoolPath(p.ID, mount.srcPath)
			isMountLost := isMoving && strings.HasPrefix(usedPath, srcPath+"/") && strings.HasPrefix(srcPath, p.rootPath()) &&
				!strings.Contains(mount.propagation, "slave") && !strings.Contains(mount.propagation, "shared")
			return isInside(srcPath) || isMountLost
		}) {
			programNames = append(programNames, container.name)
		}
	}
	output, _ := runCommand("virsh", "list", "--name")
	for _, vmName := range splitLines(output) {
		vmName = strings.TrimSpace(vmName)
		if vmName == "" {
			continue
		}
		vmDisks, _ := runCommand("virsh", "domblklist", vmName)
		for _, line := range splitLines(vmDisks) {
			_, filePath, _ := strings.Cut(strings.TrimSpace(line), " ")
			if filePath = strings.TrimSpace(filePath); strings.HasPrefix(filePath, "/") && isInside(unraid.PoolPath(p.ID, filePath)) {
				vmNames = append(vmNames, vmName)
				break
			}
		}
	}
	if len(programNames) > 0 {
		pathUsers = append(pathUsers, "Containers: "+strings.Join(programNames, ", "))
	}
	if len(vmNames) > 0 {
		pathUsers = append(pathUsers, "VMs: "+strings.Join(vmNames, ", "))
	}
	return pathUsers
}

// listOpenFiles names the processes with an open file or working folder that is inside.
func listOpenFiles(isInside func(filePath string) bool) []string {
	programNames := []string{}
	processPaths, _ := filepath.Glob("/proc/[0-9]*")
	for _, folderPath := range processPaths {
		if folderPath == "/proc/"+strconv.Itoa(os.Getpid()) {
			continue
		}
		openPaths, _ := filepath.Glob(folderPath + "/fd/*")
		if slices.ContainsFunc(append(openPaths, folderPath+"/cwd"), func(linkPath string) bool {
			filePath, err := os.Readlink(linkPath)
			return err == nil && isInside(filePath)
		}) {
			programLine, _ := os.ReadFile(folderPath + "/comm")
			if programName := strings.TrimSpace(string(programLine)); !slices.Contains(programNames, programName) {
				programNames = append(programNames, programName)
			}
		}
	}
	return programNames
}

type dockerContainer struct {
	name   string
	mounts []mount
}

type mount struct{ srcPath, propagation string }

func listContainers() []dockerContainer {
	output, err := runCommand("docker", "ps", "-q")
	ids := splitLines(output)
	if err != nil || len(ids) == 0 {
		return nil
	}
	const format = "{{.Name}}{{range .Mounts}}|{{.Source}}>{{.Propagation}}{{end}}"
	// It fails when one has just stopped, but still lists the others.
	output, _ = runCommand(append([]string{"docker", "inspect", "--format", format}, ids...)...)
	containers := []dockerContainer{}
	for _, line := range splitLines(output) {
		fields := strings.Split(line, "|")
		container := dockerContainer{name: strings.TrimPrefix(fields[0], "/")}
		for _, mountText := range fields[1:] {
			srcPath, propagation, _ := strings.Cut(mountText, ">")
			container.mounts = append(container.mounts, mount{srcPath, propagation})
		}
		containers = append(containers, container)
	}
	return containers
}

// listNested lists what is mounted, or is a subvolume or dataset, inside a folder of an item.
func (p Pool) listNested(folderPath string, item *Item) ([]string, error) {
	nestedPaths := []string{}
	addPath := func(nestedPath string) {
		if strings.HasPrefix(nestedPath, folderPath+"/") && !slices.Contains(nestedPaths, nestedPath) {
			nestedPaths = append(nestedPaths, nestedPath)
		}
	}
	mounts, _ := os.ReadFile("/proc/self/mountinfo")
	for _, line := range splitLines(string(mounts)) {
		if fields := strings.Split(line, " "); len(fields) > 4 {
			addPath(unescapePath(fields[4]))
		}
	}
	var err error
	nestedMounts := []string{}
	if p.FS == "btrfs" {
		nestedMounts = btrfsListNested(folderPath)
	} else {
		nestedMounts, err = p.zfsListNested(item.Rel) // those not mounted count too
	}
	for _, nestedPath := range nestedMounts {
		addPath(nestedPath)
	}
	return nestedPaths, err
}

// countOutsideLinks counts the files in a folder with hardlinks outside it, which become copies.
func countOutsideLinks(folderPath string) int {
	type linkedFile struct{ linkCount, insideCount uint64 }
	fileByInode := map[uint64]*linkedFile{}
	walkFilesystem(folderPath, func(_ string, info *syscall.Stat_t) {
		if info.Mode&syscall.S_IFMT != syscall.S_IFREG || info.Nlink < 2 {
			return
		}
		if fileByInode[info.Ino] == nil {
			fileByInode[info.Ino] = &linkedFile{linkCount: uint64(info.Nlink)}
		}
		fileByInode[info.Ino].insideCount++
	})
	count := 0
	for _, file := range fileByInode {
		if file.insideCount < file.linkCount {
			count++
		}
	}
	return count
}

// walkFilesystem goes through a folder on its own filesystem, until this program is told to stop.
func walkFilesystem(folderPath string, visit func(itemPath string, info *syscall.Stat_t)) {
	var rootInfo syscall.Stat_t
	if syscall.Lstat(folderPath, &rootInfo) != nil {
		return
	}
	_ = filepath.WalkDir(folderPath, func(itemPath string, entry os.DirEntry, err error) error {
		if stopContext.Err() != nil {
			return filepath.SkipAll
		}
		var info syscall.Stat_t
		if err != nil || itemPath == folderPath || syscall.Lstat(itemPath, &info) != nil {
			return nil
		}
		visit(itemPath, &info)
		if entry.IsDir() && info.Dev != rootInfo.Dev {
			return filepath.SkipDir
		}
		return nil
	})
}
