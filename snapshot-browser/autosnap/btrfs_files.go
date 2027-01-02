package main

import (
	"bufio"
	"io"
	"path/filepath"
	"regexp"
	"strings"
)

// btrfsFindOldName is the path in a snapshot of what is now at filePath: it keeps its inode in every one.
func btrfsFindOldName(filePath, snapshotRoot string) string {
	output, err := runCommand("btrfs", "inspect-internal", "inode-resolve", fileInode(filePath), snapshotRoot)
	if err != nil {
		return ""
	}
	// One line for each hard link, but a name can hold line ends too.
	for _, foundName := range strings.Split("\n"+strings.TrimSuffix(output, "\n"), "\n"+snapshotRoot+"/")[1:] {
		if isSameFile(filePath, snapshotRoot+"/"+foundName) {
			return "/" + foundName
		}
	}
	return ""
}

// btrfsDiff lists the changes by btrfs send --no-data. Its commands go through temporary names,
// so changes has each entry under the name it has at that point.
func (d *differ) btrfsDiff() error {
	sendCommand, dumpCommand := longCommand("btrfs", "send", "-q", "--no-data", "-p", d.oldRootPath, d.newRootPath), longCommand("btrfs", "receive", "--dump")
	sendOutput, err := sendCommand.StdoutPipe()
	if err != nil {
		return err
	}
	dumpInput, err := dumpCommand.StdinPipe()
	if err != nil {
		return err
	}
	dumpOutput, err := dumpCommand.StdoutPipe()
	if err != nil {
		return err
	}
	waitDump, err := startCommand(dumpCommand)
	if err != nil {
		return err
	}
	waitSend, err := startCommand(sendCommand)
	if err != nil {
		_ = dumpInput.Close()
		_ = waitDump()
		return err
	}
	readDone := make(chan error)
	go func() {
		// receive leaves at the end mark; the rest is read too, or send breaks.
		_, _ = io.Copy(dumpInput, sendOutput)
		_ = dumpInput.Close()
		_, _ = io.Copy(io.Discard, sendOutput)
		readDone <- waitSend()
	}()
	reader := bufio.NewReader(dumpOutput)
	for {
		line, err := reader.ReadString('\n')
		if words := btrfsParseDump(strings.TrimSuffix(line, "\n")); len(words) > 1 {
			d.btrfsReadCommand(words)
		}
		if err != nil {
			break
		}
	}
	err = <-readDone
	if closeErr := waitDump(); err == nil {
		err = closeErr
	}
	// Moved away and back.
	for changedPath, change := range d.changes {
		if change.kind == 'R' && change.oldPath == changedPath {
			delete(d.changes, changedPath)
		}
	}
	return err
}

func (d *differ) btrfsReadCommand(words []string) {
	dumpRoot := "./" + filepath.Base(d.newRootPath)
	toRelPath := func(changedPath string) string {
		if changedPath == dumpRoot {
			return ""
		}
		return strings.TrimPrefix(changedPath, dumpRoot+"/")
	}
	changedPath := toRelPath(words[1])
	switch words[0] {
	case "mkfile", "mkdir", "mknod", "mkfifo", "mksock", "symlink", "link":
		d.changes[changedPath] = fileChange{kind: 'A'}
	case "rename":
		for _, word := range words[2:] {
			if newPath, ok := strings.CutPrefix(word, "dest="); ok {
				d.btrfsMoveChanges(changedPath, toRelPath(newPath))
				return
			}
		}
	case "unlink", "rmdir":
		oldPath, isOld := d.findOldPath(changedPath)
		delete(d.changes, changedPath)
		if isOld {
			d.deletedPaths[oldPath] = true
		}
	case "write", "update_extent", "clone", "truncate", "chmod", "chown", "fallocate":
		if _, isThere := d.changes[changedPath]; !isThere {
			d.changes[changedPath] = fileChange{kind: 'M'}
		}
	}
}

func (d *differ) btrfsMoveChanges(oldPath, newPath string) {
	originalPath, isOld := d.findOldPath(oldPath)
	delete(d.changes, oldPath)
	movedChanges := map[string]fileChange{}
	for changedPath, change := range d.changes {
		if restPath, ok := strings.CutPrefix(changedPath, oldPath+"/"); ok {
			movedChanges[newPath+"/"+restPath] = change
			delete(d.changes, changedPath)
		}
	}
	for changedPath, change := range movedChanges {
		d.changes[changedPath] = change
	}
	if isOld {
		d.changes[newPath] = fileChange{'R', originalPath}
	} else {
		d.changes[newPath] = fileChange{kind: 'A'}
	}
}

var (
	wordPattern   = regexp.MustCompile(`(?s)(?:\\.|[^\s\\])+`)
	escapePattern = regexp.MustCompile(`(?s)\\([0-7]{3}|.)`)
	escapes       = map[string]string{"a": "\a", "b": "\b", "e": "\x1b", "f": "\f", "n": "\n", "r": "\r", "t": "\t", "v": "\v"}
)

// btrfsParseDump splits a line of btrfs receive --dump, where paths have \ before spaces and odd bytes.
func btrfsParseDump(line string) []string {
	words := wordPattern.FindAllString(line, -1)
	for i, word := range words {
		words[i] = escapePattern.ReplaceAllStringFunc(word, func(escaped string) string {
			if len(escaped) == 4 {
				return unescapePath(escaped)
			}
			if escaped, ok := escapes[escaped[1:]]; ok {
				return escaped
			}
			return escaped[1:]
		})
	}
	return words
}

// btrfsDiffLive: live data can't be sent, so a dry run compares every file's size, date and owner.
func (d *differ) btrfsDiffLive() error {
	command := longCommand("rsync", "-anx8", "--delete", "--out-format=%i %n", d.newRootPath+"/", d.oldRootPath+"/")
	output, err := commandOutput(command)
	if err != nil && command.ProcessState.ExitCode() != 24 { // 24: a file went away meanwhile
		return err
	}
	for _, line := range splitLines(output) {
		if changedPath, ok := strings.CutPrefix(line, "*deleting"); ok {
			d.changes[strings.TrimSuffix(strings.TrimLeft(changedPath, " "), "/")] = fileChange{kind: 'D'}
			continue
		}
		if len(line) < 13 {
			continue
		}
		itemFlags, changedPath := line[:11], strings.TrimSuffix(line[12:], "/")
		switch {
		case changedPath == ".":
		case strings.Contains(itemFlags, "+++"):
			d.changes[changedPath] = fileChange{kind: 'A'}
		// A folder's date changes with its entries: only its owner or mode counts.
		case itemFlags[1] != 'd' || strings.ContainsAny(itemFlags[2:], "pog"):
			d.changes[changedPath] = fileChange{kind: 'M'}
		}
	}
	return nil
}
