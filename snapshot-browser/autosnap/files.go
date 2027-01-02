package main

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// ======== History and restore ========

// fileLocation is a file or folder of a pool, which may be gone.
type fileLocation struct {
	item      *Item
	innerPath string // "" for the subvolume or dataset itself, else with a / in front
}

func (p fileLocation) livePath() string { return string(p.item.Mnt) + p.innerPath }

// findLivePath resolves a path on the pool, outside snapshot folders, "" when it is no such path.
// What is gone is kept as given, below the nearest folder that is there.
func (p Pool) findLivePath(requestedPath string) string {
	if requestedPath == "" || strings.Contains(requestedPath, "\x00") {
		return ""
	}
	restPath, realPath := "", ""
	for currentPath := requestedPath; ; {
		var err error
		if realPath, err = filepath.EvalSymlinks(currentPath); err == nil {
			break
		}
		folderName := path.Base(currentPath)
		if folderName == "." || folderName == ".." || folderName == "/" || currentPath == path.Dir(currentPath) {
			return ""
		}
		restPath = "/" + folderName + restPath
		currentPath = path.Dir(currentPath)
	}
	fullPath := path.Clean(realPath + restPath)
	if fullPath != p.rootPath() && !strings.HasPrefix(fullPath, p.rootPath()+"/") || zfsFolderPattern.MatchString(fullPath) ||
		strings.HasPrefix(fullPath+"/", p.rootPath()+"/"+storeName+"/") {
		return ""
	}
	return fullPath
}

// findPathItems finds what a path is in, the deepest first: its own item, then the ones around that.
func (items Items) findPathItems(itemPath string) []fileLocation {
	locations := []fileLocation{}
	for _, item := range items {
		mountPath := string(item.Mnt)
		if mountPath != "" && (itemPath == mountPath || strings.HasPrefix(itemPath, mountPath+"/")) {
			locations = append(locations, fileLocation{item, itemPath[len(mountPath):]})
		}
	}
	sort.SliceStable(locations, func(i, j int) bool { return len(locations[i].innerPath) < len(locations[j].innerPath) })
	return locations
}

// snapshotSource is a snapshot to restore from: one here, or a copy on another pool.
type srcSnapshot struct {
	key, name, poolId string
	path              string
	takenTime         int64
}

// listSrcSnapshots lists an item's, newest first.
func (p Pool) listSrcSnapshots(item *Item) []srcSnapshot {
	srcSnapshots := []srcSnapshot{}
	for _, snapshot := range item.Snaps {
		// By when each was taken: a received copy is created when it arrives.
		srcSnapshots = append(srcSnapshots, srcSnapshot{snapshot.Name, snapshot.Name, p.ID, string(snapshot.Path), snapshot.Taken})
	}
	for _, copy := range item.Away {
		srcSnapshots = append(srcSnapshots, srcSnapshot{copy.copyKey(), copy.Name, copy.Pool, string(copy.Path), copy.Created})
	}
	sort.SliceStable(srcSnapshots, func(i, j int) bool { return srcSnapshots[i].takenTime > srcSnapshots[j].takenTime })
	return srcSnapshots
}

// pathInSnapshot is where innerPath is in the snapshot, "" when a symlink leads its folder out.
// The file itself is not resolved, so a symlink is restored as one.
func (s srcSnapshot) pathInSnapshot(innerPath string) string {
	if s.path == "" || innerPath == "" {
		return s.path
	}
	snapshotRoot, err := filepath.EvalSymlinks(s.path)
	if err != nil {
		return ""
	}
	folderPath, err := filepath.EvalSymlinks(filepath.Dir(s.path + innerPath))
	if err != nil || folderPath != snapshotRoot && !strings.HasPrefix(folderPath, strings.TrimSuffix(snapshotRoot, "/")+"/") {
		return ""
	}
	return s.path + innerPath
}

// historySnapshot is a snapshot that can hold a file: of its own item, or of one around that.
type historySnapshot struct {
	srcSnapshot
	fileLocation // the file in the item it is of
}

// listHistorySnapshots lists those of a path (findPathItems), newest first, at most maxCount of each item
// (0: all). A folder from before it was an item of its own is in those of the item around it.
func (p Pool) listHistorySnapshots(locations []fileLocation, maxCount int) []historySnapshot {
	snapshots := []historySnapshot{}
	for i, location := range locations {
		srcSnapshots := p.listSrcSnapshots(location.item)
		if i > 0 {
			srcSnapshots = listSnapshotsBeforeChild(srcSnapshots, location.item, locations[i-1].item)
		}
		if maxCount > 0 {
			srcSnapshots = srcSnapshots[:min(maxCount, len(srcSnapshots))]
		}
		for _, src := range srcSnapshots {
			snapshots = append(snapshots, historySnapshot{src, location})
		}
	}
	sort.SliceStable(snapshots, func(i, j int) bool { return snapshots[i].takenTime > snapshots[j].takenTime })
	return snapshots
}

// listSnapshotsBeforeChild leaves those from when the child was still a folder in the item. Later ones have an
// empty folder there, or none.
func listSnapshotsBeforeChild(srcSnapshots []srcSnapshot, item, child *Item) []srcSnapshot {
	childPath := string(child.Mnt)
	// Reading a snapshot can mean mounting it. So of those taken since the child was made, only look up to the
	// first with the empty folder: it can be made some time before it takes the folder's place.
	output, _ := runCommand("stat", "-c", "%W", childPath)
	createdTime, _ := strconv.ParseInt(strings.TrimSpace(output), 10, 64)
	first := 0
	if createdTime > 0 {
		first = sort.Search(len(srcSnapshots), func(i int) bool { return srcSnapshots[i].takenTime <= createdTime })
	}
	readFolder := func(src srcSnapshot) (isThere, isFilled bool) {
		folderPath := src.pathInSnapshot(childPath[len(item.Mnt):])
		if info := readFileInfo(folderPath); info == nil || !info.isFolder() {
			return false, false
		}
		folder, err := os.Open(folderPath)
		if err != nil {
			return false, false
		}
		defer func() { _ = folder.Close() }()
		names, _ := folder.Readdirnames(1)
		return true, len(names) > 0
	}
	for ; first > 0; first-- {
		if isThere, isFilled := readFolder(srcSnapshots[first-1]); isThere && !isFilled {
			break
		}
	}
	// All from the newest that has it on, as it may have had another name before.
	for ; first < len(srcSnapshots); first++ {
		if _, isFilled := readFolder(srcSnapshots[first]); isFilled {
			break
		}
	}
	return srcSnapshots[first:]
}

// snapshotItem is what a listed file's snapshot is of.
type snapshotItem struct {
	Rel string `json:"rel"`
	Of  string `json:"of"` // its name to show, "" when all listed are of the file's own item
}

// nameSnapshotItems sets the names to show.
func (q *request) nameSnapshotItems(ownItem *Item, listed []*snapshotItem) {
	if !slices.ContainsFunc(listed, func(s *snapshotItem) bool { return s.Rel != ownItem.Rel }) {
		return
	}
	for _, s := range listed {
		s.Of = path.Base(q.itemName(s.Rel))
	}
}

type fileInfo struct {
	Type  string `json:"type"` // d for a folder, f for anything else
	Size  *int64 `json:"size"` // null for a folder
	MTime int64  `json:"mtime"`
}

func readFileInfo(filePath string) *fileInfo {
	var info syscall.Stat_t
	if filePath == "" || syscall.Lstat(filePath, &info) != nil {
		return nil
	}
	if info.Mode&syscall.S_IFMT == syscall.S_IFDIR {
		return &fileInfo{"d", nil, info.Mtim.Sec}
	}
	return &fileInfo{"f", &info.Size, info.Mtim.Sec}
}

func (i *fileInfo) isFolder() bool { return i.Type == "d" }

type goneFile struct {
	*fileInfo
	snapshotItem
	Name string `json:"name"`
	Snap string `json:"snap"`
	Path string `json:"path"`

	newerFolder string // the folder in the next newer snapshot, where a renamed one has its new name
}

// listDeleted lists what is in the newest 50 snapshots of each item around a folder but not there any more,
// newest first, so each name shows its latest copy. What was only renamed is left out.
func listDeleted(req *request) (any, error) {
	requestedPath, goneFiles := req.pool.findLivePath(req.Get("path")), []goneFile{}
	emptyReply := jsonObject{"entries": goneFiles, "gone": false}
	if requestedPath == "" {
		return emptyReply, nil
	}
	_, err := os.Stat(requestedPath)
	isGone := err != nil
	locations := req.items.findPathItems(requestedPath)
	if len(locations) == 0 || !isGone && !folderExists(requestedPath) {
		return emptyReply, nil
	}
	seen := map[string]bool{}
	// The folder in the next newer snapshot, by item and pool, or as it is now.
	type place struct{ relPath, poolId string }
	newerFolders := map[place]string{{locations[0].item.Rel, req.pool.ID}: requestedPath}
	for _, src := range req.pool.listHistorySnapshots(locations, 50) {
		folderPath, srcPlace := src.pathInSnapshot(src.innerPath), place{src.item.Rel, src.poolId}
		if info := readFileInfo(folderPath); info == nil || !info.isFolder() {
			continue
		}
		entries, _ := os.ReadDir(folderPath)
		for _, entry := range entries {
			fileName := entry.Name()
			if seen[fileName] {
				continue
			}
			seen[fileName] = true
			if fileExists(requestedPath + "/" + fileName) {
				continue
			}
			if info := readFileInfo(folderPath + "/" + fileName); info != nil {
				goneFiles = append(goneFiles, goneFile{info, snapshotItem{Rel: src.item.Rel}, fileName, src.key, folderPath + "/" + fileName, newerFolders[srcPlace]})
			}
		}
		newerFolders[srcPlace] = folderPath
	}
	if !isGone {
		goneFiles = removeRenamed(goneFiles, requestedPath)
	}
	listed := []*snapshotItem{}
	for i := range goneFiles {
		listed = append(listed, &goneFiles[i].snapshotItem)
	}
	req.nameSnapshotItems(locations[0].item, listed)
	return jsonObject{"entries": goneFiles, "gone": isGone}, nil
}

// removeRenamed takes out those still in the folder under another name. That one may be renamed again
// later, or saved as a new file, so each step is looked at.
func removeRenamed(goneFiles []goneFile, livePath string) []goneFile {
	readFolders, isRenamed := map[string]folderFiles{}, map[string]bool{}
	readFolder := func(folderPath string) folderFiles {
		if _, isRead := readFolders[folderPath]; !isRead {
			readFolders[folderPath] = readFolderFiles(folderPath)
		}
		return readFolders[folderPath]
	}
	for _, gone := range goneFiles {
		if gone.newerFolder == "" {
			continue
		}
		oldFolder := readFolder(filepath.Dir(gone.Path))
		fileId := oldFolder.idByName[gone.Name]
		if fileId == "" {
			continue
		}
		for _, newName := range readFolder(gone.newerFolder).namesById[fileId] {
			// A hard link that was there already: this name of it is deleted.
			if oldFolder.idByName[newName] == fileId {
				continue
			}
			// Newest first, so what happened to the newer name is known.
			if isRenamed[newName] || fileExists(livePath+"/"+newName) {
				isRenamed[gone.Name] = true
			}
		}
	}
	return slices.DeleteFunc(goneFiles, func(gone goneFile) bool { return isRenamed[gone.Name] })
}

// folderFiles is what is in a folder, by inode and birth time (as isSameFile compares).
type folderFiles struct {
	idByName  map[string]string
	namesById map[string][]string
}

// readFolderFiles leaves out subvolumes and datasets: those have inode numbers of their own.
func readFolderFiles(folderPath string) folderFiles {
	files := folderFiles{map[string]string{}, map[string][]string{}}
	var folderInfo syscall.Stat_t
	if syscall.Stat(folderPath, &folderInfo) != nil {
		return files
	}
	output, _ := runCommand("find", folderPath, "-mindepth", "1", "-maxdepth", "1", "-exec", "stat", "--printf", `%d\n%i %w\n%n\0`, "{}", "+")
	for _, line := range strings.Split(output, "\x00") {
		fields := strings.SplitN(line, "\n", 3)
		if len(fields) < 3 || fields[0] != strconv.FormatUint(folderInfo.Dev, 10) {
			continue
		}
		fileName := filepath.Base(fields[2])
		files.idByName[fileName] = fields[1]
		files.namesById[fields[1]] = append(files.namesById[fields[1]], fileName)
	}
	return files
}

// findRequestedFile finds the one a request is about, in all it is in (findPathItems). It may be gone.
func (q *request) findRequestedFile() ([]fileLocation, error) {
	kind, requestedPath := q.pool.itemKind(), q.pool.findLivePath(q.Get("path"))
	if requestedPath == "" {
		return nil, errors.New("Not a path on this pool")
	}
	locations := q.items.findPathItems(requestedPath)
	if len(locations) == 0 {
		return nil, fmt.Errorf("Not inside a %s", kind)
	}
	// A whole one can only be copied, from when it was a folder.
	isWholeCopy := q.command == "restore" && q.Get("mode") == "copy" && q.Has("rel") && q.Get("rel") != locations[0].item.Rel
	if locations[0].innerPath == "" && !isWholeCopy {
		return nil, fmt.Errorf("Use the %ss tab for a whole %s", strings.ToUpper(kind[:1])+kind[1:], kind)
	}
	return locations, nil
}

type fileVersion struct {
	*fileInfo
	snapshotItem
	Snap    string `json:"snap"`
	Name    string `json:"name"`
	Pool    string `json:"pool"`
	Path    string `json:"path"`
	Created int64  `json:"created"`
	Same    bool   `json:"same"` // as it is now
	Was     string `json:"was"`  // where it was then, when it had another name
	Next    string `json:"next"` // where it went after this snapshot, when it was renamed then
}

func listFileVersions(req *request) (any, error) {
	locations, err := req.findRequestedFile()
	if err != nil {
		return nil, err
	}
	livePath := locations[0].livePath()
	currentInfo, versions := readFileInfo(livePath), []fileVersion{}
	files, isTimedOut := req.findOlderNames(locations)
	for _, found := range files {
		version := fileVersion{snapshotItem: snapshotItem{Rel: found.item.Rel}, Snap: found.key, Name: found.name, Pool: found.poolId, Path: found.findPath(found.livePath), Created: found.takenTime, Next: found.nextPath}
		if version.fileInfo = readFileInfo(version.Path); version.fileInfo == nil {
			continue
		}
		if found.livePath != livePath {
			version.Was = found.livePath
		}
		// Never said of a folder: its time doesn't change with what is deeper in it.
		version.Same = currentInfo != nil && !version.isFolder() && !currentInfo.isFolder() && *version.Size == *currentInfo.Size && version.MTime == currentInfo.MTime
		versions = append(versions, version)
	}
	listed := []*snapshotItem{}
	for i := range versions {
		listed = append(listed, &versions[i].snapshotItem)
	}
	req.nameSnapshotItems(locations[0].item, listed)
	return jsonObject{"path": livePath, "current": currentInfo, "versions": versions, "late": isTimedOut}, nil
}

var dotsPattern = regexp.MustCompile(`/\.{0,2}(/|$)`)

// findRequestedVersion finds what a request picked: where the file is live, the snapshot, the file in it, and that
// file. rel is the item the snapshot is of, as two can have one of the same name.
func (q *request) findRequestedVersion() (location fileLocation, src historySnapshot, itemPath string, info *fileInfo, err error) {
	locations, err := q.findRequestedFile()
	if err != nil {
		return
	}
	location = locations[0]
	src.fileLocation = location
	if q.Has("rel") {
		i := slices.IndexFunc(locations, func(l fileLocation) bool { return l.item.Rel == q.Get("rel") })
		if i < 0 {
			err = errUnknownSnapshot
			return
		}
		src.fileLocation = locations[i]
	}
	// One from before it was renamed is at its old path in the snapshot.
	if oldPath := q.Get("was"); oldPath != "" {
		restPath, ok := strings.CutPrefix(oldPath, string(src.item.Mnt)+"/")
		if !ok || dotsPattern.MatchString(oldPath) || strings.Contains(oldPath, "\x00") {
			err = errors.New("Bad path")
			return
		}
		src.innerPath = "/" + restPath
	}
	for _, srcSnapshot := range q.pool.listSrcSnapshots(src.item) {
		if srcSnapshot.key == q.Get("snap") {
			src.srcSnapshot, itemPath = srcSnapshot, srcSnapshot.pathInSnapshot(src.innerPath)
		}
	}
	if itemPath == "" {
		err = errUnknownSnapshot
	} else if info = readFileInfo(itemPath); info == nil {
		err = errors.New("Not in that snapshot")
	}
	return
}

// downloadFile says which file the page is to be sent.
func downloadFile(req *request) (any, error) {
	_, _, itemPath, _, err := req.findRequestedVersion()
	if err != nil {
		return nil, err
	}
	if info, err := os.Lstat(itemPath); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("Only files can be downloaded")
	}
	return jsonObject{"file": itemPath}, nil
}

// restoreFile puts a version next to the original (mode copy) or in its place (replace).
func restoreFile(req *request) (any, error) {
	location, src, srcPath, info, err := req.findRequestedVersion()
	if err != nil {
		return nil, err
	}
	livePath, isCopy := location.livePath(), req.Get("mode") == "copy"
	targetPath := livePath
	currentStat, _ := os.Lstat(livePath)
	isFolder := currentStat != nil && currentStat.IsDir()
	switch {
	case isCopy:
		if targetPath = restoredCopyPath(livePath, req.pool.rootPath(), info.isFolder()); fileExists(targetPath) {
			return nil, fmt.Errorf("%s already exists", path.Base(targetPath))
		}
	case req.Get("mode") != "replace":
		return nil, errors.New("Bad mode")
	case info.isFolder():
		if currentStat != nil && !folderExists(livePath) && currentStat.Mode()&os.ModeSymlink == 0 {
			return nil, errors.New("A file is in the way")
		}
		for _, item := range req.items {
			if strings.HasPrefix(string(item.Mnt), livePath+"/") {
				return nil, fmt.Errorf("This folder holds another %s; restore inside it instead", req.pool.itemKind())
			}
		}
	case isFolder:
		return nil, errors.New("A folder is in the way")
	}
	if !req.isTask {
		req.Set("path", livePath)
		return req.startTask("path", "rel", "snap", "was", "mode", "first"), nil
	}

	// Before anything is replaced. When that fails, nothing is.
	if req.isFieldSet("first") && !isCopy {
		name := "manual_" + timeStamp()
		if err := req.pool.takeSnapshot(location.item.Rel, name, true); err != nil {
			return nil, err
		}
		req.printToTask("Took snapshot %s of %s", name, req.itemName(location.item.Rel))
	}
	if isCopy {
		req.printToTask("Copying %s", srcPath)
	} else {
		req.printToTask("Restoring %s", srcPath)
	}
	if err := req.restoreParentFolders(livePath, src); err != nil {
		return nil, err
	}
	if info.isFolder() && isFolder && !isCopy {
		// A folder that is still there is made to match the snapshot exactly.
		err = req.streamCommand("rsync", "-aHAX", "--delete", "--info=progress2", "--no-inc-recursive", srcPath+"/", livePath+"/")
	} else {
		err = req.restoreCopy(srcPath, targetPath, !isCopy)
	}
	if err != nil {
		return nil, err
	}
	if isCopy {
		return messageReply("Restored as %s", targetPath), nil
	}
	return messageReply("Restored %s from %s", livePath, req.Get("snap")), nil
}

func (q *request) streamCommand(commandLine ...string) error {
	command := longCommand(commandLine...)
	command.Stdout, command.Stderr = os.Stdout, os.Stdout
	if err := command.Run(); err != nil {
		return fmt.Errorf("%s failed", commandLine[0])
	}
	return nil
}

// restoreParentFolders makes the missing folders above a file as they were in the snapshot.
func (q *request) restoreParentFolders(livePath string, src historySnapshot) error {
	type missingFolder struct{ livePath, innerPath string }
	missingFolders := []missingFolder{}
	for folder := (missingFolder{path.Dir(livePath), path.Dir(src.innerPath)}); !folderExists(folder.livePath); {
		missingFolders = append([]missingFolder{folder}, missingFolders...)
		folder = missingFolder{path.Dir(folder.livePath), path.Dir(folder.innerPath)}
	}
	for _, folder := range missingFolders {
		if os.Mkdir(folder.livePath, 0o755) != nil {
			return fmt.Errorf("Cannot create %s", folder.livePath)
		}
		if err := copyPermissions(folder.livePath, src.pathInSnapshot(folder.innerPath)); err != nil {
			return fmt.Errorf("Cannot set the owner and mode of %s: %w", folder.livePath, err)
		}
		q.printToTask("Created folder %s", folder.livePath)
	}
	return nil
}

// restoreCopy copies into a private folder beside where it goes, then moves it in one step.
func (q *request) restoreCopy(srcPath, targetPath string, isReplacing bool) error {
	folderPath := makeTempPath(path.Dir(targetPath))
	if os.Mkdir(folderPath, 0o700) != nil {
		return errors.New("Cannot create a folder for the restored copy")
	}
	defer func() { _ = os.RemoveAll(folderPath) }()
	if err := q.streamCommand("cp", "-a", "-T", "--reflink=auto", srcPath, folderPath+"/item"); err != nil {
		return err
	}
	if !isReplacing && fileExists(targetPath) || os.Rename(folderPath+"/item", targetPath) != nil {
		return fmt.Errorf("Cannot move it into place at %s", targetPath)
	}
	return nil
}

// ======== Older names ========

// maxRenameTime is what looking for older names may take in all.
const maxRenameTime = 10 * time.Second

type foundFile struct {
	historySnapshot
	livePath string // its path then, as a live one
	nextPath string // its path in the snapshot after that, if it was renamed in between
}

// findPath is where a live path is in the snapshot, "" when it isn't.
func (s historySnapshot) findPath(livePath string) string {
	innerPath, isInside := strings.CutPrefix(livePath, string(s.item.Mnt)+"/")
	if !isInside {
		return ""
	}
	if filePath := s.pathInSnapshot("/" + innerPath); readFileInfo(filePath) != nil {
		return filePath
	}
	return ""
}

// findOlderNames follows a file back through its snapshots, newest first. isTimedOut: time ran out.
// Only where nothing is at the path itself is its older name looked up.
func (q *request) findOlderNames(locations []fileLocation) (files []foundFile, isTimedOut bool) {
	deadline := time.Now().Add(maxRenameTime)
	livePath := locations[0].livePath()
	currentPath := livePath // its path in the snapshot gone through last, a newer one
	// Where it was last found, by item and pool: a file has an inode of its own in each.
	type place struct{ relPath, poolId string }
	foundPaths := map[place]string{}
	if readFileInfo(livePath) != nil {
		foundPaths[place{locations[0].item.Rel, q.pool.ID}] = livePath
	}
	for _, src := range q.pool.listHistorySnapshots(locations, 0) {
		nextPath, srcPlace, mountPath := "", place{src.item.Rel, src.poolId}, string(src.item.Mnt)
		innerPath, isInside := strings.CutPrefix(currentPath, mountPath)
		if newerPath := foundPaths[srcPlace]; src.findPath(currentPath) == "" && newerPath != "" && isInside {
			oldName, isInTime := "", true
			switch {
			case time.Now().After(deadline):
				isInTime = false
			case q.pool.FS == "btrfs":
				oldName = btrfsFindOldName(newerPath, src.path)
			default:
				oldName, isInTime = zfsFindOldName(newerPath, innerPath, src.path, src.takenTime, deadline)
			}
			isTimedOut = isTimedOut || !isInTime
			if oldName == "" || src.findPath(mountPath+oldName) == "" {
				// Made after this snapshot, so it isn't in older ones either.
				currentPath, foundPaths = livePath, map[place]string{}
			} else {
				nextPath, currentPath = currentPath, mountPath+oldName
			}
		}
		filePath := src.findPath(currentPath)
		if filePath != "" {
			foundPaths[srcPlace] = filePath
		}
		if currentPath != livePath && src.findPath(livePath) != "" {
			files = append(files, foundFile{src, livePath, ""})
		}
		if filePath != "" {
			files = append(files, foundFile{src, currentPath, nextPath})
		}
	}
	return files, isTimedOut
}

// isSameFile: a new file can get the inode number of one that is gone, but not when it was made.
func isSameFile(firstPath, secondPath string) bool {
	output, err := runCommand("stat", "-c", "%i %w", firstPath, secondPath)
	lines := splitLines(output)
	return err == nil && len(lines) == 2 && lines[0] == lines[1]
}

func fileInode(filePath string) string {
	var info syscall.Stat_t
	_ = syscall.Lstat(filePath, &info)
	return strconv.FormatUint(info.Ino, 10)
}

// ======== Diff ========

// What changed between two snapshots, or since one (to is ""). Only reads.

type diffAnswer struct {
	A       string       `json:"a"`
	B       string       `json:"b"`
	Live    nullableText `json:"live"`
	Total   int          `json:"total"`
	Changes []diffLine   `json:"changes"`
}

type diffLine struct {
	Path string       `json:"p"`
	Kind string       `json:"s"` // A, M, D or R
	Old  nullableText `json:"o"`
	Type string       `json:"t"`
	Size *int64       `json:"z"`
	Time *int64       `json:"m"`
}

const maxChanges = 20000 // that a page lists

func diffSnapshots(req *request) (any, error) {
	oldName, newName := req.Get("from"), req.Get("to")
	if req.item == nil {
		return nil, errors.New("No such " + req.pool.itemKind())
	}
	oldSnapshot, newSnapshot := req.item.Snaps.findSnapshot(oldName), req.item.Snaps.findSnapshot(newName)
	switch {
	case oldSnapshot == nil || newSnapshot == nil && newName != "":
		return nil, errUnknownSnapshot
	case oldName == newName:
		return nil, errors.New("Pick two different snapshots")
	}
	if unraid.IsStopping() {
		return nil, errArrayStopping
	}
	differ := &differ{oldRootPath: string(oldSnapshot.Path), newRootPath: string(req.item.Mnt), changes: map[string]fileChange{}, deletedPaths: map[string]bool{}}
	if newSnapshot != nil {
		differ.newRootPath = string(newSnapshot.Path)
	}
	if differ.oldRootPath == "" || differ.newRootPath == "" {
		return nil, errors.New("Not mounted, so its files cannot be compared")
	}
	// Snapshots do not change: a pair is worked out once and kept in RAM.
	isFixed, cachePath := newSnapshot != nil && oldSnapshot.RO && newSnapshot.RO, ""
	if isFixed {
		cacheKey := md5.Sum([]byte(fmt.Sprint(differ.oldRootPath, "\n", differ.newRootPath, "\n", oldSnapshot.Created, oldSnapshot.IDs, newSnapshot.Created, newSnapshot.IDs)))
		cachePath = unraid.RuntimePath("diff") + "/" + hex.EncodeToString(cacheKey[:]) + ".json"
		if raw, err := os.ReadFile(cachePath); err == nil && json.Valid(raw) {
			return json.RawMessage(raw), nil
		}
	}
	var err error
	switch {
	case req.pool.FS == "zfs":
		err = differ.zfsDiff(req.pool.datasetName(req.relPath), oldName, newName, string(req.item.Mnt))
	case isFixed:
		err = differ.btrfsDiff()
	default:
		err = differ.btrfsDiffLive()
	}
	if err != nil {
		return nil, err
	}
	answer := differ.listChanges(req.item.Mnt)
	if isFixed {
		saveDiffAnswer(cachePath, answer)
	}
	return answer, nil
}

// saveDiffAnswer moves it into place whole. The last 20 stay.
func saveDiffAnswer(cachePath string, answer diffAnswer) {
	folderPath := filepath.Dir(cachePath)
	raw, err := json.Marshal(answer)
	if err != nil || os.MkdirAll(folderPath, 0o700) != nil {
		return
	}
	tempPath := folderPath + "/" + strconv.Itoa(os.Getpid())
	if os.WriteFile(tempPath, raw, 0o600) == nil {
		_ = os.Rename(tempPath, cachePath)
	}
	files, _ := filepath.Glob(folderPath + "/*.json")
	changedTimes := map[string]int64{}
	for _, fileName := range files {
		if info, err := os.Stat(fileName); err == nil {
			changedTimes[fileName] = info.ModTime().UnixNano()
		}
	}
	sort.Slice(files, func(i, j int) bool { return changedTimes[files[i]] > changedTimes[files[j]] })
	for _, fileName := range files[min(20, len(files)):] {
		_ = os.Remove(fileName)
	}
}

type fileChange struct {
	kind    byte
	oldPath string // R: its old path
}

// differ works out the changes from a to b, two folders. Paths are inside them.
type differ struct {
	oldRootPath, newRootPath string
	changes                  map[string]fileChange
	deletedPaths             map[string]bool // what went, by its old path
}

func (d *differ) listChanges(livePath nullableText) diffAnswer {
	d.mergeDeletedFiles()
	delete(d.changes, "")
	paths := []string{}
	for changedPath := range d.changes {
		paths = append(paths, changedPath)
	}
	sort.Strings(paths)
	answer := diffAnswer{d.oldRootPath, d.newRootPath, livePath, len(paths), []diffLine{}}
	for _, changedPath := range paths[:min(maxChanges, len(paths))] {
		change := d.changes[changedPath]
		line := diffLine{Path: changedPath, Kind: string(change.kind), Old: nullableText(change.oldPath), Type: "f"}
		// Size and date from the newer side, or the older one for what is gone.
		sideRootPath := d.newRootPath
		if change.kind == 'D' {
			sideRootPath = d.oldRootPath
		}
		if info := readFileInfo(sideRootPath + "/" + changedPath); info != nil {
			line.Type, line.Size, line.Time = info.Type, info.Size, &info.MTime
		}
		// Inside a renamed folder: its old path, to restore the older version.
		if oldPath, _ := d.findOldPath(changedPath); change.kind == 'M' && oldPath != changedPath {
			line.Old = nullableText(oldPath)
		}
		answer.Changes = append(answer.Changes, line)
	}
	return answer
}

// mergeDeletedFiles puts in what is gone. A path both gone and new was replaced: modified, unless the same.
func (d *differ) mergeDeletedFiles() {
	for changedPath := range d.deletedPaths {
		change, isThere := d.changes[changedPath]
		switch {
		case !isThere:
			d.changes[changedPath] = fileChange{kind: 'D'}
		case change.kind == 'A' && isFileUnchanged(d.oldRootPath+"/"+changedPath, d.newRootPath+"/"+changedPath):
			delete(d.changes, changedPath)
		case change.kind == 'A':
			d.changes[changedPath] = fileChange{kind: 'M'}
		}
	}
	d.deletedPaths = nil
}

// isFileUnchanged: type, mode, owner, size and date all match (not size and date for a folder).
func isFileUnchanged(oldPath, newPath string) bool {
	var oldInfo, newInfo syscall.Stat_t
	if syscall.Lstat(oldPath, &oldInfo) != nil || syscall.Lstat(newPath, &newInfo) != nil || oldInfo.Mode != newInfo.Mode || oldInfo.Uid != newInfo.Uid || oldInfo.Gid != newInfo.Gid {
		return false
	}
	return oldInfo.Mode&syscall.S_IFMT == syscall.S_IFDIR || oldInfo.Size == newInfo.Size && oldInfo.Mtim.Sec == newInfo.Mtim.Sec
}

// findOldPath gives the old path of one: it, or a folder above it, may be renamed or new.
func (d *differ) findOldPath(changedPath string) (oldPath string, isOld bool) {
	for parentPath, restPath := changedPath, ""; parentPath != ""; {
		switch change := d.changes[parentPath]; change.kind {
		case 'A':
			return "", false
		case 'R':
			return change.oldPath + restPath, true
		}
		i := strings.LastIndex(parentPath, "/")
		restPath = "/" + parentPath[i+1:] + restPath
		parentPath = parentPath[:max(i, 0)]
	}
	return changedPath, true
}
