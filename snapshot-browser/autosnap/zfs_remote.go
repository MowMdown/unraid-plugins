package main

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

func (s *copyServer) zfsListReceived() (map[string]copyIDs, error) {
	copiesByPath := map[string]copyIDs{}
	parentDataset := s.RootDataset + "/" + s.peerName
	if !zfsExists(parentDataset) {
		return copiesByPath, nil
	}
	output, err := runCommand("zfs", "list", "-H", "-p", "-o", "name,guid,snapshot-browser:pending", "-t", "snapshot", "-s", "createtxg", "-r", parentDataset)
	for _, line := range splitLines(output) {
		fields := append(strings.Split(line, "\t"), "", "")
		dataset, snapshotName, _ := strings.Cut(fields[0], "@")
		if relPath, ok := strings.CutPrefix(dataset, parentDataset+"/"); ok && fields[2] == "-" {
			copiesByPath[relPath] = append(copiesByPath[relPath], knownSnapshot{snapshotName, []string{fields[1]}})
		}
	}
	return copiesByPath, err
}

func (s *copyServer) zfsListUncommitted() []string {
	snapshotNames := []string{}
	output, _ := runCommand("zfs", "list", "-H", "-o", "name,snapshot-browser:pending", "-t", "snapshot", "-d", "1", s.copyDataset())
	for _, line := range splitLines(output) {
		name, pendingSum, _ := strings.Cut(line, "\t")
		if _, snapshotName, _ := strings.Cut(name, "@"); pendingSum != "-" {
			snapshotNames = append(snapshotNames, snapshotName)
		}
	}
	return snapshotNames
}

// zfsDropCopy: a dataset made by this receive goes whole, unless copies of its children are in it.
func (s *copyServer) zfsDropCopy(snapshotName string) {
	output, err := runCommand("zfs", "list", "-H", "-o", "name", "-t", "filesystem,snapshot", "-d", "1", s.copyDataset())
	if err == nil && slices.Equal(splitLines(output), []string{s.copyDataset(), s.copyDataset() + "@" + snapshotName}) {
		_, _ = runCommand("zfs", "destroy", "-r", s.copyDataset())
	} else {
		_, _ = runCommand("zfs", "destroy", s.copyDataset()+"@"+snapshotName)
	}
}

func (s *copyServer) zfsDropStage() {
	if zfsExists(s.stageDataset()) {
		_, _ = runCommand("zfs", "destroy", "-r", s.stageDataset())
	}
}

func (s *copyServer) zfsReceiveCommand(parentName string, isReplacing bool) ([]string, error) {
	snapshotOptions := []string{"zfs", "recv", "-u", "-o", "canmount=noauto", "-o", "readonly=on"}
	switch {
	case zfsExists(s.copyDataset()) && parentName != "":
		// Dropping an uncommitted copy leaves its changes, and zfs only receives on top of an unchanged
		// snapshot. While it is read-only nobody else changed it.
		if readOnlyValue, _ := zfsGetProperty(s.copyDataset(), "readonly"); readOnlyValue == "on" {
			_, _ = runCommand("zfs", "rollback", s.copyDataset()+"@"+parentName)
		}
		return []string{"zfs", "recv", "-u", s.copyDataset() + "@" + s.snapshotName}, nil
	case zfsExists(s.copyDataset()) && isReplacing:
		s.isStaged = true
		return append(snapshotOptions, s.stageDataset()+"@"+s.snapshotName), nil
	case zfsExists(s.copyDataset()):
		return nil, fmt.Errorf("%s already exists here; it can only take changes since a snapshot it has", s.copyDataset())
	case parentName != "":
		return nil, fmt.Errorf("%s is not here", s.copyDataset())
	}
	if err := zfsMakeParents(s.RootDataset, s.peerName+"/"+s.relPath); err != nil {
		return nil, err
	}
	return append(snapshotOptions, s.copyDataset()+"@"+s.snapshotName), nil
}

func (s *copyServer) zfsMarkPending(checksum, srcName string) error {
	dataset := s.copyDataset()
	if s.isStaged {
		dataset = s.stageDataset()
	}
	if _, err := runCommand("zfs", "set", "snapshot-browser:pending="+checksum, dataset+"@"+s.snapshotName); err != nil || s.isStaged {
		return err // one that takes the old copy's place is tagged by swap
	}
	_, err := runCommand("zfs", "set", "snapshot-browser:from="+srcName, dataset)
	return err
}

// zfsReadPending is what the waiting copy is marked with, "" for none, and sees whether it is a staged one.
func (s *copyServer) zfsReadPending() string {
	readPending := func(dataset string) string {
		pendingValue, _ := zfsGetProperty(dataset+"@"+s.snapshotName, "snapshot-browser:pending")
		return strings.TrimPrefix(pendingValue, "-")
	}
	receivedSum := readPending(s.stageDataset())
	s.isStaged = receivedSum != ""
	if !s.isStaged {
		receivedSum = readPending(s.copyDataset())
	}
	return receivedSum
}

// zfsMakeParents makes the missing datasets above <root>/<rel> with canmount=off: mounted, they
// would show up as a share.
func zfsMakeParents(rootDataset, relPath string) error {
	parts := strings.Split(relPath, "/")
	for _, folderName := range parts[:len(parts)-1] {
		rootDataset += "/" + folderName
		if !zfsExists(rootDataset) {
			if _, err := runCommand("zfs", "create", "-o", "canmount=off", rootDataset); err != nil {
				return err
			}
		}
	}
	return nil
}

// zfsSwapStage puts the full copy at stageDataset() in rel's place and returns the old one's new name,
// <rel>.old-<time>. Copies of datasets inside rel stay.
func (s *copyServer) zfsSwapStage() (string, error) {
	setSrcTag := func(dataset, srcName string) error {
		_, err := runCommand("zfs", "set", "snapshot-browser:from="+srcName, dataset)
		return err
	}
	srcName, suffix := s.readSrc(s.relPath), ".old-"+timeStamp()
	liveDataset, oldDataset := s.copyDataset(), s.copyDataset()+suffix
	// Its tag follows its name first, so it never passes for the new copy.
	if err := setSrcTag(liveDataset, srcName+suffix); err != nil {
		return "", err
	}
	_, err := runCommand("zfs", "rename", liveDataset, oldDataset)
	if err == nil {
		if err = setSrcTag(s.stageDataset(), srcName); err == nil {
			_, err = runCommand("zfs", "rename", s.stageDataset(), liveDataset)
		}
		if err != nil {
			_, _ = runCommand("zfs", "rename", oldDataset, liveDataset)
		}
	}
	if err != nil {
		_ = setSrcTag(liveDataset, srcName)
		s.zfsDropStage()
		return "", fmt.Errorf("cannot rename the old copy of %s, nothing changed: %w", s.relPath, err)
	}
	if _, err := runCommand("zfs", "inherit", "snapshot-browser:pending", liveDataset+"@"+s.snapshotName); err != nil {
		return "", err
	}
	output, _ := runCommand("zfs", "list", "-H", "-o", "name", "-d", "1", oldDataset)
	for _, dataset := range splitLines(output) {
		if dataset != oldDataset {
			_, _ = runCommand("zfs", "rename", dataset, liveDataset+"/"+path.Base(dataset))
		}
	}
	return s.relPath + suffix, nil
}

// zfsFetchCopy receives one as the dataset <rel>_<snapshot>.
func (s *SendTo) zfsFetchCopy(request []string, relPath, snapshotName string, targetPool Pool, printLine func(string, ...any)) (string, error) {
	dataset := targetPool.datasetName(relPath) + "_" + snapshotName
	if zfsExists(dataset + "@" + snapshotName) {
		printLine("Already here: %s", snapshotName)
		return dataset + "@" + snapshotName, nil
	}
	if zfsExists(dataset) {
		return "", fmt.Errorf("%s already exists", dataset)
	}
	if err := zfsMakeParents(targetPool.RootDataset, relPath); err != nil {
		return "", err
	}
	printLine("Fetching %s (full copy)", snapshotName)
	err := runPipe(longCommand(s.sshCommand(loginWaitSeconds, request...)...), longCommand("zfs", "recv", "-u", "-o", "canmount=noauto", "-o", "readonly=on",
		"-o", "snapshot-browser:fetched="+relPath, dataset+"@"+snapshotName))
	if err != nil {
		zfsDropReceived(dataset, snapshotName, true)
		return "", s.notReceivedError(snapshotName, err)
	}
	printLine("Done: %s is in %s", snapshotName, dataset)
	return dataset + "@" + snapshotName, nil
}

// zfsSendBackCommand: raw, so an encrypted copy goes back still encrypted.
func (s *copyServer) zfsSendBackCommand(parentName string) []string {
	commandLine := []string{"zfs", "send", "-w"}
	if parentName != "" {
		commandLine = append(commandLine, "-i", "@"+parentName)
	}
	return append(commandLine, s.copyDataset()+"@"+s.snapshotName)
}
