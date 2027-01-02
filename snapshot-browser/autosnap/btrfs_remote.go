package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

func (s *copyServer) btrfsListReceived() (map[string]copyIDs, error) {
	copiesByPath := map[string]copyIDs{}
	subvols, err := s.btrfsListSubvolumes("-R", "-r")
	for _, subvol := range subvols {
		itemName, snapshotName, _ := subvol.snapshotParts()
		if relPath, ok := strings.CutPrefix(itemName, s.peerName+"/"); ok && subvol.receivedUuid != "" && !fileExists(btrfsMarkPath(s.rootPath()+"/"+subvol.path)) {
			copiesByPath[relPath] = append(copiesByPath[relPath], knownSnapshot{snapshotName, []string{subvol.receivedUuid}})
		}
	}
	return copiesByPath, err
}

// btrfsHasCopies: one cut off doesn't count.
func (s *copyServer) btrfsHasCopies() bool {
	entries, _ := os.ReadDir(s.copyFolder())
	return slices.ContainsFunc(entries, func(entry os.DirEntry) bool {
		copyPath := s.copyFolder() + "/" + entry.Name()
		return entry.Name()[0] != '.' && btrfsIsSubvolume(copyPath) && !fileExists(btrfsMarkPath(copyPath))
	})
}

func (s *copyServer) btrfsListUncommitted() []string {
	snapshotNames := []string{}
	entries, _ := os.ReadDir(s.copyFolder())
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".receiving")
		if info, err := entry.Info(); ok && err == nil && name[0] == '.' && info.Size() > 0 {
			snapshotNames = append(snapshotNames, name[1:])
		}
	}
	return snapshotNames
}

func (s *copyServer) btrfsReceiveCommand() ([]string, error) {
	if err := btrfsMakeStore(s.rootPath()); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.copyFolder(), 0o755); err != nil {
		return nil, err
	}
	for _, name := range []string{s.snapshotName, btrfsUnbasedName(s.snapshotName)} {
		if copyPath := s.copyFolder() + "/" + name; fileExists(copyPath) {
			return nil, fmt.Errorf("%s already exists", copyPath)
		}
	}
	return []string{"btrfs", "receive", "-q", s.copyFolder()}, os.WriteFile(s.markPath(), nil, 0o644)
}

func (s *copyServer) btrfsMarkPending(checksum, srcName string) error {
	err := os.WriteFile(s.markPath(), []byte(checksum), 0o644)
	if err == nil {
		err = os.WriteFile(s.copyFolder()+"/"+srcNoteName, []byte(srcName+"\n"), 0o644)
	}
	if err == nil {
		// On disk before the sender hears it arrived, see btrfsKeepReceived.
		err = btrfsSync(s.rootPath())
	}
	return err
}

// btrfsFetchCopy receives one into .snapshots/<rel>. remoteSnapshots end with it.
func (s *SendTo) btrfsFetchCopy(request []string, remoteSnapshots []knownSnapshot, relPath, snapshotName string, targetPool Pool, printLine func(string, ...any)) (string, error) {
	snapshotFolder, err := btrfsSnapshotFolder(targetPool.rootPath(), relPath, targetPool.rootPath())
	if err != nil {
		return "", err
	}
	btrfsCleanIncomplete(targetPool.rootPath())
	lock, err := btrfsLockReceive()
	if err != nil {
		return "", err
	}
	defer lock.Close()
	localSnapshots, err := targetPool.listKnownSnapshots(relPath)
	if err != nil {
		return "", err
	}
	lastIndex := len(remoteSnapshots) - 1
	if baseName, _ := findNewestBase(localSnapshots, remoteSnapshots[lastIndex:]); baseName != "" {
		printLine("Already here: %s", baseName)
		return snapshotFolder + "/" + baseName, nil
	}
	if _, parentName := findNewestBase(localSnapshots, remoteSnapshots[:lastIndex]); parentName != "" {
		printLine("Fetching %s (changes since %s)", snapshotName, parentName)
		request = append(request, parentName)
	} else {
		printLine("Fetching %s (full copy)", snapshotName)
	}
	if err := btrfsReceive(s.sshCommand(loginWaitSeconds, request...), snapshotFolder, snapshotName); err != nil {
		return "", s.notReceivedError(snapshotName, err)
	}
	printLine("Done: %s is in %s", snapshotName, snapshotFolder)
	return snapshotFolder + "/" + snapshotName, nil
}

func (s *copyServer) btrfsSendBackCommand(parentName string) []string {
	commandLine := []string{"btrfs", "send", "-q"}
	if parentName != "" {
		commandLine = append(commandLine, "-p", s.copyFolder()+"/"+parentName)
	}
	return append(commandLine, s.copyFolder()+"/"+s.snapshotName)
}
