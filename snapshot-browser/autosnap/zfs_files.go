package main

import (
	"context"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var zfsFolderPattern = regexp.MustCompile(`/\.zfs(/|$)`)

// zfsFindOldName is the same for a dataset, by listing folders: zfs can't look up a name, and zfs diff
// takes far longer. isInTime: it was not cut off.
func zfsFindOldName(filePath, oldName, snapshotRoot string, takenTime int64, deadline time.Time) (foundPath string, isInTime bool) {
	output, _ := runCommand("stat", "-c", "%W", filePath)
	if createdTime, _ := strconv.ParseInt(strings.TrimSpace(output), 10, 64); createdTime > takenTime {
		return "", true
	}
	if foundPath := zfsFindNearby(filePath, oldName, snapshotRoot, deadline); foundPath != "" {
		return foundPath, true
	}
	return zfsFindFile(filePath, snapshotRoot, deadline)
}

// zfsFindNearby looks in the folder it is in, under the name that folder had: mostly enough.
func zfsFindNearby(filePath, oldName, snapshotRoot string, deadline time.Time) string {
	folderPath := path.Dir(oldName)
	if folderPath != "/" && !isSameFile(path.Dir(filePath), snapshotRoot+folderPath) {
		if folderPath = zfsFindNearby(path.Dir(filePath), folderPath, snapshotRoot, deadline); folderPath == "" {
			return ""
		}
	}
	oldPath, _ := zfsFindFile(filePath, strings.TrimSuffix(snapshotRoot+folderPath, "/"), deadline, "-maxdepth", "1")
	if oldPath == "" {
		return ""
	}
	return strings.TrimSuffix(folderPath, "/") + oldPath
}

// zfsFindFile is where a file is under searchPath. Only folders are read.
func zfsFindFile(filePath, searchPath string, deadline time.Time, depthOptions ...string) (foundPath string, isInTime bool) {
	searchContext, stopSearch := context.WithDeadline(context.Background(), deadline)
	defer stopSearch()
	commandLine := append([]string{searchPath, "-mindepth", "1"}, depthOptions...)
	output, _ := commandOutput(exec.CommandContext(searchContext, "find", append(commandLine, "-xdev", "-inum", fileInode(filePath), "-print", "-quit")...))
	if searchContext.Err() != nil {
		return "", false
	}
	if foundPath = strings.TrimSuffix(output, "\n"); foundPath == "" || !isSameFile(filePath, foundPath) {
		return "", true
	}
	return strings.TrimPrefix(foundPath, searchPath), true
}

var zfsOctalPattern = regexp.MustCompile(`\\0[0-7]{3}`)

// zfsDiff reads zfs diff -FH: "<M|+|-|R>\t<type>\t<path>[\t<new path>]", odd bytes as \0ooo.
func (d *differ) zfsDiff(dataset, oldName, newName, mountPath string) error {
	newLabel := dataset
	if newName != "" {
		newLabel += "@" + newName
	}
	output, err := commandOutput(longCommand("zfs", "diff", "-FH", dataset+"@"+oldName, newLabel))
	if err != nil {
		return err
	}
	toRelPath := func(changedPath string) string {
		changedPath = zfsOctalPattern.ReplaceAllStringFunc(changedPath, func(octal string) string { return unescapePath(`\` + octal[2:]) })
		return strings.TrimLeft(strings.TrimPrefix(changedPath, strings.TrimSuffix(mountPath, "/")), "/")
	}
	for _, line := range splitLines(output) {
		fields := strings.Split(line, "\t")
		// A folder is "modified" when an entry in it came or went: left out.
		if len(fields) < 3 || fields[0] == "M" && fields[1] == "/" {
			continue
		}
		switch fields[0] {
		case "R":
			d.changes[toRelPath(fields[len(fields)-1])] = fileChange{'R', toRelPath(fields[2])}
		case "-":
			d.deletedPaths[toRelPath(fields[2])] = true
		case "+":
			d.changes[toRelPath(fields[2])] = fileChange{kind: 'A'}
		default:
			d.changes[toRelPath(fields[2])] = fileChange{kind: 'M'}
		}
	}
	// zfs also lists files that were only touched (a chown to the same owner).
	for changedPath, change := range d.changes {
		if oldPath, _ := d.findOldPath(changedPath); change.kind == 'M' && isFileUnchanged(d.oldRootPath+"/"+oldPath, d.newRootPath+"/"+changedPath) {
			delete(d.changes, changedPath)
		}
	}
	return nil
}
