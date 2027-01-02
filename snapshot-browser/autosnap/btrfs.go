package main

import (
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ======== btrfs ========

const btrfsMagic = 0x9123683e
const btrfsInode = 256 // the root of every subvolume

var btrfsDevicePattern = regexp.MustCompile(`\spath (/dev/\S+)`)

// subvol is a line of btrfs subvolume list, with only the fields that were asked for.
type btrfsSubvol struct {
	id, path, uuid, parentUuid, receivedUuid, createdText string
}

var (
	subvolPattern = regexp.MustCompile(`^ID (\d+)(.*?) path (?:<FS_TREE>/)?(.+)$`)
	fieldPattern  = regexp.MustCompile(` (uuid|parent_uuid|received_uuid|otime) +(\S+(?: \d\d:\d\d:\d\d)?)`)
)

func btrfsParseSubvolumes(output string) []btrfsSubvol {
	subvols := []btrfsSubvol{}
	for _, line := range splitLines(output) {
		match := subvolPattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		subvol := btrfsSubvol{id: match[1], path: match[3]}
		for _, fields := range fieldPattern.FindAllStringSubmatch(match[2], -1) {
			if fields[2] == "-" {
				continue
			}
			switch fields[1] {
			case "uuid":
				subvol.uuid = fields[2]
			case "parent_uuid":
				subvol.parentUuid = fields[2]
			case "received_uuid":
				subvol.receivedUuid = fields[2]
			case "otime":
				subvol.createdText = fields[2]
			}
		}
		subvols = append(subvols, subvol)
	}
	return subvols
}

func (p Pool) btrfsListSubvolumes(options ...string) ([]btrfsSubvol, error) {
	output, err := runCommand(append(append([]string{"btrfs", "subvolume", "list"}, options...), p.rootPath())...)
	return btrfsParseSubvolumes(output), err
}

// listUUIDs: its own, its parent's and the one it was received from ("" for none).
func (sv btrfsSubvol) listUUIDs() []string { return []string{sv.uuid, sv.parentUuid, sv.receivedUuid} }

// snapshotParts takes a snapshot's path apart: .snapshots/<rel>/<name>, .snapshots/.root/<name> at the top.
func (sv btrfsSubvol) snapshotParts() (relPath, name string, ok bool) {
	folderPath, name := filepath.Split(sv.path)
	relPath, ok = strings.CutPrefix(strings.TrimSuffix(folderPath, "/"), storeName+"/")
	if relPath == ".root" {
		relPath = ""
	}
	return relPath, name, ok
}

func (p Pool) btrfsListPool() (Items, error) {
	subvols, err := p.btrfsListSubvolumes("-u", "-q", "-R")
	if err != nil {
		return nil, err
	}
	readOnlySubvols, err := p.btrfsListSubvolumes("-r")
	if err != nil {
		return nil, err
	}
	datedSubvols, err := p.btrfsListSubvolumes("-s")
	if err != nil {
		return nil, err
	}
	btrfs := btrfsPool{rootPath: p.rootPath(), subvols: subvols, isReadOnly: map[string]bool{}, srcByPath: map[string]string{},
		isReceiving: func(subvol btrfsSubvol) bool {
			folderPath, snapshotName := filepath.Split(subvol.path)
			_, err := os.Lstat(p.rootPath() + "/" + folderPath + "." + snapshotName + ".receiving")
			return err == nil
		},
		readSrc: p.btrfsReadSrc}
	for _, subvol := range readOnlySubvols {
		btrfs.isReadOnly[subvol.path] = true
	}
	for _, subvol := range datedSubvols {
		btrfs.srcByPath[subvol.path] = subvol.createdText
	}
	return btrfs.listItems(), nil
}

const srcNoteName = ".snapshot-browser-from"

// btrfsReadSrc: where the copies in .snapshots/<rel> came from, "" when never noted.
func (p Pool) btrfsReadSrc(relPath string) string {
	raw, _ := os.ReadFile(p.rootPath() + "/" + storeName + "/" + relPath + "/" + srcNoteName)
	return strings.TrimSpace(string(raw))
}

type btrfsPool struct {
	rootPath    string
	subvols     []btrfsSubvol
	isReadOnly  map[string]bool               // by path
	srcByPath   map[string]string             // when each snapshot was, in local time
	isReceiving func(subvol btrfsSubvol) bool // marked as not finished (btrfsMarkPath)
	readSrc     func(relPath string) string
}

// listItems sorts the subvolumes into live ones and their snapshots.
func (b btrfsPool) listItems() Items {
	rootItem := &Item{Mnt: nullableText(b.rootPath)}
	items, itemsByPath := Items{rootItem}, map[string]*Item{"": rootItem}
	subvolByItem := map[*Item]btrfsSubvol{}
	addItem := func(item *Item) *Item {
		items = append(items, item)
		itemsByPath[item.Rel] = item
		return item
	}
	for _, subvol := range b.subvols {
		if subvol.path != storeName && !strings.HasPrefix(subvol.path, storeName+"/") {
			item := addItem(&Item{Rel: subvol.path, Mnt: b.mountedPath(subvol), RO: b.isReadOnly[subvol.path], UUIDs: subvol.listUUIDs(), subvolId: subvol.id})
			subvolByItem[item] = subvol
		}
	}
	parentByUuid := map[string]string{} // by uuid
	for _, subvol := range b.subvols {
		relPath, snapshotName, ok := subvol.snapshotParts()
		if !ok {
			continue
		}
		if b.isReceiving(subvol) {
			rootItem.Receiving++
			continue
		}
		item := itemsByPath[relPath]
		if item == nil {
			item = addItem(&Item{Rel: relPath, Orphan: true, Recv: true, From: b.readSrc(relPath)})
		}
		snapshot := Snapshot{Name: snapshotName, Path: b.mountedPath(subvol), RO: b.isReadOnly[subvol.path], Created: b.createdTime(subvol), IDs: []string{subvol.uuid}, UUIDs: subvol.listUUIDs(),
			Recv: relPath != "" && subvol.receivedUuid != "", isHeld: btrfsHeldPattern.MatchString(snapshotName), snapshotId: subvol.id}
		if snapshot.Taken, ok = timeFromName(snapshotName); !ok {
			snapshot.Taken = snapshot.Created
		}
		if subvol.receivedUuid != "" {
			if relPath != "" && item.From == "" { // also of one that was imported
				item.From = b.readSrc(relPath)
			}
			snapshot.IDs = append(snapshot.IDs, subvol.receivedUuid)
		}
		if snapshot.isHeld {
			snapshot.Holds = []string{manualHold}
		}
		item.Snaps = append(item.Snaps, snapshot)
		parentByUuid[subvol.uuid] = subvol.parentUuid
	}
	for _, item := range items {
		sort.SliceStable(item.Snaps, func(i, j int) bool { return item.Snaps[i].Taken < item.Snaps[j].Taken })
		// Made from one of its own snapshots: the newer ones are ahead, except those taken since.
		subvol, isPast := subvolByItem[item], false
		for i := range item.Snaps {
			snapshot := &item.Snaps[i]
			snapshot.Ahead = isPast && parentByUuid[snapshot.IDs[0]] != subvol.uuid
			isPast = isPast || subvol.parentUuid != "" && snapshot.IDs[0] == subvol.parentUuid
		}
	}
	return items
}

func (b btrfsPool) mountedPath(subvol btrfsSubvol) nullableText {
	return nullableText(b.rootPath + "/" + subvol.path)
}

func (b btrfsPool) createdTime(subvol btrfsSubvol) int64 {
	if when, err := time.ParseInLocation("2006-01-02 15:04:05", b.srcByPath[subvol.path], time.Local); err == nil {
		return when.Unix()
	}
	return btrfsChangedTime(string(b.mountedPath(subvol)))
}

func btrfsChangedTime(filePath string) int64 {
	var info syscall.Stat_t
	if syscall.Stat(filePath, &info) != nil {
		return 0
	}
	return info.Ctim.Sec
}

// ---- Sizes ----

var qgroupPattern = regexp.MustCompile(`^\s*0/(\d+)\s+(\d+)\s+(\d+)\s+(\d+|none)\s+(\d+|none)`)

// btrfsReadSizes gets the pool's size, and the rest from qgroups, which exist only with quotas on.
func (p Pool) btrfsReadSizes(items Items) {
	var space syscall.Statfs_t
	if syscall.Statfs(p.rootPath(), &space) != nil {
		return
	}
	freeBytes := int64(space.Bavail) * space.Frsize
	usedBytes := int64(space.Blocks)*space.Frsize - freeBytes
	output, _ := runCommand("btrfs", "qgroup", "show", "--raw", "-r", "-e", p.rootPath())
	btrfsSetSizes(items, usedBytes, freeBytes, output)
}

// subvolSizes is what a subvolume holds, what only it has, and what it may still grow by.
type subvolSizes struct{ totalBytes, ownBytes, freeBytes int64 }

// btrfsParseQgroups: by the subvolume's id.
func btrfsParseQgroups(output string) map[string]subvolSizes {
	sizesById := map[string]subvolSizes{}
	parseNumber := func(text string) int64 { byteCount, _ := strconv.ParseInt(text, 10, 64); return byteCount }
	freeUnderLimit := func(limit string, usedBytes int64) int64 {
		if limit == "none" {
			return math.MaxInt64
		}
		return max(0, parseNumber(limit)-usedBytes)
	}
	for _, line := range splitLines(output) {
		if match := qgroupPattern.FindStringSubmatch(line); match != nil {
			sizes := subvolSizes{totalBytes: parseNumber(match[2]), ownBytes: parseNumber(match[3])}
			sizes.freeBytes = min(freeUnderLimit(match[4], sizes.totalBytes), freeUnderLimit(match[5], sizes.ownBytes))
			sizesById[match[1]] = sizes
		}
	}
	return sizesById
}

func btrfsSetSizes(items Items, usedBytes, freeBytes int64, qgroupLines string) {
	sizesById := btrfsParseQgroups(qgroupLines)
	for _, item := range items {
		if item.Rel == "" {
			item.Used, item.Free = &usedBytes, &freeBytes
		} else if sizes, ok := sizesById[item.subvolId]; ok {
			leftBytes := min(freeBytes, sizes.freeBytes)
			item.Used, item.Free = &sizes.totalBytes, &leftBytes
		}
		for i := range item.Snaps {
			if sizes, ok := sizesById[item.Snaps[i].snapshotId]; ok {
				item.Snaps[i].Used = &sizes.ownBytes
			}
		}
	}
}

// btrfsQuotaState is "off", "on", or "counting" until btrfs went through the pool.
func (p Pool) btrfsQuotaState() string {
	if _, err := runCommand("btrfs", "qgroup", "show", p.rootPath()); err != nil {
		return "off"
	}
	output, err := runCommand("btrfs", "quota", "rescan", "-s", p.rootPath())
	if err == nil && strings.Contains(strings.ToLower(output), "rescan operation running") {
		return "counting"
	}
	return "on"
}

// btrfsMatchSnapshots: a copy counts once btrfs has set its received_uuid, so when it is complete.
// That is the uuid it has where it was sent from, or for one received there its uuid here.
func btrfsMatchSnapshots(subvols []btrfsSubvol) func(relPath string, snapshot Snapshot) (string, bool) {
	namesByReceived, namesByUuid := map[string]map[string]string{}, map[string]map[string]string{}
	for _, subvol := range subvols {
		if relPath, snapshotName, ok := subvol.snapshotParts(); ok {
			addSnapshotId(namesByUuid, relPath, subvol.uuid, snapshotName)
			if subvol.receivedUuid != "" {
				addSnapshotId(namesByReceived, relPath, subvol.receivedUuid, snapshotName)
			}
		}
	}
	return func(relPath string, snapshot Snapshot) (string, bool) {
		snapshotName, ok := namesByReceived[relPath][snapshot.IDs[0]]
		if !ok && len(snapshot.IDs) > 1 {
			snapshotName, ok = namesByUuid[relPath][snapshot.IDs[1]]
		}
		return snapshotName, ok
	}
}

// ---- Holds ----

// btrfs has no holds: here autosnap_<time>_<period> becomes hold_<time>_<period>, so no schedule
// counts or sends it. A base (below) keeps its pools: hold_<time>_<period>_<pool>.
var (
	btrfsHeldPattern      = regexp.MustCompile(`^hold_[A-Za-z0-9_]`)
	btrfsHeldStampPattern = regexp.MustCompile(`^` + timeStampPattern + `_[a-z]+$`)
)

// The base of a replication is kept, on zfs by a hold, on btrfs by its name: once sent it becomes
// base_<time>_<period>_<pool>, with +<pool> for each other pool. It counts, but is never pruned.
var basePattern = regexp.MustCompile(`^(base|hold)_(\d{8}-\d{6}_[a-z]+)_(.+)$`)

// btrfsListBasePools lists the pools a name says it is the base for, btrfsUnbasedName is the name without them,
// and btrfsBaseName the name of an autosnap that is the base for pools.
func btrfsListBasePools(snapshotName string) []string {
	if match := basePattern.FindStringSubmatch(snapshotName); match != nil {
		return strings.Split(match[3], "+")
	}
	return nil
}

func btrfsUnbasedName(snapshotName string) string {
	match := basePattern.FindStringSubmatch(snapshotName)
	if match == nil {
		return snapshotName
	}
	if match[1] == "hold" {
		return "hold_" + match[2]
	}
	return "autosnap_" + match[2]
}

func btrfsBaseName(snapshotName string, pools []string) string {
	snapshotName = btrfsUnbasedName(snapshotName)
	if len(pools) == 0 {
		return snapshotName
	}
	if plainName, ok := strings.CutPrefix(snapshotName, "autosnap_"); ok {
		snapshotName = "base_" + plainName
	}
	return snapshotName + "_" + strings.Join(pools, "+")
}

// btrfsHeldName and btrfsReleasedName give a snapshot's name while held and after; btrfsPlainName is without both.
func btrfsHeldName(snapshotName string) string {
	pools := btrfsListBasePools(snapshotName)
	snapshotName = btrfsUnbasedName(snapshotName)
	if plainName, ok := strings.CutPrefix(snapshotName, "autosnap_"); ok && btrfsHeldStampPattern.MatchString(plainName) {
		snapshotName = plainName
	}
	return btrfsBaseName("hold_"+snapshotName, pools)
}

func btrfsReleasedName(snapshotName string) string {
	return btrfsBaseName(btrfsPlainName(snapshotName), btrfsListBasePools(snapshotName))
}

func btrfsPlainName(snapshotName string) string {
	snapshotName = btrfsUnbasedName(snapshotName)
	if !btrfsHeldPattern.MatchString(snapshotName) {
		return snapshotName
	}
	snapshotName = strings.TrimPrefix(snapshotName, "hold_")
	if btrfsHeldStampPattern.MatchString(snapshotName) {
		return "autosnap_" + snapshotName
	}
	return snapshotName
}

// ---- Receiving ----

// A btrfs copy is unfinished while .snapshots/<rel>/.<name>.receiving is there. One from a
// remote server keeps that mark until the sender commits it.

func btrfsMarkPath(copyPath string) string {
	folderPath, copyName := filepath.Split(copyPath)
	return folderPath + "." + copyName + ".receiving"
}

// btrfsLockReceive keeps btrfsCleanIncomplete away until the file it returns is closed.
func btrfsLockReceive() (*os.File, error) { return takeFileLock("recv", syscall.LOCK_SH) }

// btrfsKeepReceived makes a copy that arrived count. It goes to disk before the mark goes, or a power loss
// could leave one that looks whole with empty files.
func btrfsKeepReceived(copyPath string) error {
	folderPath := filepath.Dir(copyPath)
	if err := btrfsSync(folderPath); err != nil {
		return err
	}
	if plainPath := folderPath + "/" + btrfsUnbasedName(filepath.Base(copyPath)); plainPath != copyPath {
		if err := os.Rename(copyPath, plainPath); err != nil {
			return err
		}
	}
	if err := os.Remove(btrfsMarkPath(copyPath)); err != nil {
		return err
	}
	return btrfsSync(folderPath)
}

func btrfsSync(folderPath string) error {
	_, err := runCommand("btrfs", "filesystem", "sync", folderPath)
	return err
}

// btrfsReceive receives into folderPath as copyName; a failed one leaves nothing. Needs btrfsLockReceive().
func btrfsReceive(sendCommand []string, folderPath, copyName string) error {
	copyPath := folderPath + "/" + copyName
	for _, existingPath := range []string{copyPath, folderPath + "/" + btrfsUnbasedName(copyName)} {
		if fileExists(existingPath) {
			return fmt.Errorf("%s already exists", existingPath)
		}
	}
	if err := os.WriteFile(btrfsMarkPath(copyPath), nil, 0o644); err != nil {
		return fmt.Errorf("cannot mark %s as receiving: %w", copyPath, err)
	}
	err := runPipe(longCommand(sendCommand...), longCommand("btrfs", "receive", folderPath))
	if err == nil {
		err = btrfsKeepReceived(copyPath)
	}
	if err != nil {
		btrfsDropReceived(copyPath)
	}
	return err
}

// btrfsDropReceived takes away a copy and its mark. If the copy can't go the mark stays, to try again.
func btrfsDropReceived(copyPath string) {
	if fileExists(copyPath) {
		if _, err := runCommand("btrfs", "subvolume", "delete", copyPath); err != nil {
			return
		}
	}
	_ = os.Remove(btrfsMarkPath(copyPath))
}

// btrfsCleanIncomplete deletes the marked copies that never finished, only while nothing is received.
func btrfsCleanIncomplete(rootPaths ...string) {
	lock, err := takeFileLock("recv", syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		return
	}
	defer lock.Close()
	for _, rootPath := range rootPaths {
		_ = filepath.WalkDir(rootPath+"/"+storeName, func(itemPath string, entry fs.DirEntry, err error) error {
			switch {
			case err != nil:
				if entry == nil || entry.IsDir() {
					return fs.SkipDir
				}
			case entry.IsDir():
				if btrfsIsSubvolume(itemPath) && itemPath != rootPath+"/"+storeName {
					return fs.SkipDir // a snapshot: not what is in it
				}
			case entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), ".") && strings.HasSuffix(entry.Name(), ".receiving"):
				btrfsCleanMarked(itemPath, entry)
			}
			return nil
		})
	}
}

func btrfsCleanMarked(markPath string, entry fs.DirEntry) {
	// One from a remote server that is whole: its sender may be about to commit it.
	if info, err := entry.Info(); err != nil || info.Size() > 0 && time.Since(info.ModTime()) < 10*time.Minute {
		return
	}
	copyName := strings.TrimSuffix(strings.TrimPrefix(entry.Name(), "."), ".receiving")
	copyPath := filepath.Dir(markPath) + "/" + copyName
	isUnfinished := fileExists(copyPath)
	btrfsDropReceived(copyPath)
	if isUnfinished && !fileExists(copyPath) {
		writeSyslog("deleted %s: it never finished receiving", copyPath)
	}
}

func btrfsIsSubvolume(folderPath string) bool {
	var info syscall.Stat_t
	return syscall.Lstat(folderPath, &info) == nil && info.Mode&syscall.S_IFMT == syscall.S_IFDIR && info.Ino == btrfsInode
}

// btrfsSnapshotPath is where the snapshots of rel are on a btrfs pool.
func btrfsSnapshotPath(rootPath, relPath string) string {
	if relPath == "" {
		relPath = ".root"
	}
	return rootPath + "/" + storeName + "/" + relPath
}

// btrfsSnapshotFolder makes that folder, each part with the owner and mode of the live one or a share's.
func btrfsSnapshotFolder(rootPath, relPath, liveRootPath string) (string, error) {
	snapshotFolder := rootPath + "/" + storeName
	if err := btrfsMakeStore(rootPath); err != nil {
		return "", err
	}
	parts := []string{".root"}
	if relPath != "" {
		parts = strings.Split(relPath, "/")
	}
	for _, folderName := range parts {
		snapshotFolder += "/" + folderName
		if relPath != "" {
			liveRootPath += "/" + folderName
		}
		if err := makeFolder(snapshotFolder, liveRootPath); err != nil {
			return "", err
		}
	}
	return snapshotFolder, nil
}

// btrfsMakeStore makes .snapshots, a subvolume, so snapshots of the top level leave it out.
func btrfsMakeStore(rootPath string) error {
	if folderExists(rootPath + "/" + storeName) {
		return nil
	}
	_, err := runCommand("btrfs", "subvolume", "create", rootPath+"/"+storeName)
	if folderExists(rootPath + "/" + storeName) { // another replication may make it at the same time
		return nil
	}
	return err
}

// btrfsListCopies fills in Away, also with names this pool has, so a restore can read the other copy.
func (p Pool) btrfsListCopies(items Items, pools []Pool) {
	itemsByPath := map[string]*Item{}
	for _, item := range items {
		itemsByPath[item.Rel] = item
	}
	for _, otherPool := range pools {
		if p.FS != "btrfs" || otherPool.FS != p.FS || otherPool.ID == p.ID {
			continue
		}
		subvols, _ := otherPool.btrfsListSubvolumes("-r", "-R")
		otherRelPaths := map[string]bool{} // rel => came there from elsewhere than here
		for _, subvol := range subvols {
			relPath, snapshotName, ok := subvol.snapshotParts()
			item := itemsByPath[relPath]
			// Ones taken there are of a subvolume there: used only when it is here too.
			if !ok || item == nil || subvol.receivedUuid == "" && (relPath == "" || item.Mnt == "") {
				continue
			}
			// Two pools can hold the same name from different pools of a remote server.
			isOther, isKnown := otherRelPaths[relPath]
			if !isKnown {
				srcName := otherPool.btrfsReadSrc(relPath)
				isOther = findSrcServer(srcName) != "" && srcName != p.btrfsReadSrc(relPath)
				otherRelPaths[relPath] = isOther
			}
			if isOther {
				continue
			}
			copy := Copy{Name: snapshotName, Pool: otherPool.ID, Path: nullableText(otherPool.rootPath() + "/" + subvol.path)}
			if copy.Created, ok = timeFromName(snapshotName); !ok {
				copy.Created = btrfsChangedTime(string(copy.Path))
			}
			item.Away = append(item.Away, copy)
		}
	}
	for _, item := range items {
		sort.SliceStable(item.Away, func(i, j int) bool { return item.Away[i].Created < item.Away[j].Created })
	}
}

// btrfsCopySnapshot makes a writable btrfs snapshot of srcPath, by way of a staging name.
func btrfsCopySnapshot(srcPath, targetPath string) error {
	if fileExists(targetPath) {
		return fmt.Errorf("%s already exists", filepath.Base(targetPath))
	}
	tempPath := makeTempPath(filepath.Dir(targetPath))
	if _, err := runCommand("btrfs", "subvolume", "snapshot", srcPath, tempPath); err != nil {
		return err
	}
	if os.Rename(tempPath, targetPath) == nil {
		return nil
	}
	_, _ = runCommand("btrfs", "subvolume", "delete", tempPath)
	return fmt.Errorf("Cannot move it into place at %s", targetPath)
}

// btrfsCleanFolders drops the empty folder .snapshots/<rel> and empty ones above it, with the note of its source.
func btrfsCleanFolders(rootPath, relPath string) {
	folderPath := rootPath + "/" + storeName + "/" + relPath
	if leftEntries, _ := os.ReadDir(folderPath); len(leftEntries) == 1 && leftEntries[0].Name() == srcNoteName && !fileExists(rootPath+"/"+relPath) {
		_ = os.Remove(folderPath + "/" + srcNoteName)
	}
	for ; folderPath != rootPath+"/"+storeName; folderPath = filepath.Dir(folderPath) {
		if syscall.Rmdir(folderPath) != nil {
			return
		}
	}
}
