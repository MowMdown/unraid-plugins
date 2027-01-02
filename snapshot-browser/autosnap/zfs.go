package main

import (
	"errors"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ======== zfs ========

const zfsMagic = 0x2fc12fc1

var zfsDevicePattern = regexp.MustCompile(`\s(/dev/\S+)`)

var (
	zfsItemProperties = "name,used,available,mountpoint,readonly,mounted," +
		"snapshot-browser:from,snapshot-browser:prev,snapshot-browser:fetched,guid," + strings.Join(zfsSettableProperties, ",")
	zfsSnapshotProperties = "name,used,creation,guid,userrefs"
)

func (p Pool) zfsListPool() (Items, error) {
	datasetLines, err := runCommand("zfs", "list", "-H", "-p", "-o", zfsItemProperties, "-t", "filesystem", "-r", p.RootDataset)
	if err != nil {
		return nil, err
	}
	snapshotLines, err := runCommand("zfs", "list", "-H", "-p", "-o", zfsSnapshotProperties, "-s", "createtxg", "-t", "snapshot", "-r", p.RootDataset)
	if err != nil {
		return nil, err
	}
	return zfsParseItems(p.RootDataset, datasetLines, snapshotLines), nil
}

// zfsRelPath is the other way round of Pool.dataset.
func zfsRelPath(rootDataset, dataset string) string {
	return strings.TrimPrefix(strings.TrimPrefix(dataset, rootDataset), "/")
}

func zfsParseItems(rootDataset, datasetLines, snapshotLines string) Items {
	items, itemsByPath := Items{}, map[string]*Item{}
	parseBytes := func(text string) *int64 {
		byteCount, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil
		}
		return &byteCount
	}
	setValue := func(text string) string { // a property that isn't set shows as -
		if text == "-" {
			return ""
		}
		return text
	}
	for _, line := range splitLines(datasetLines) {
		fields := append(strings.Split(line, "\t"), "", "", "", "", "", "", "", "", "")
		item := &Item{Rel: zfsRelPath(rootDataset, fields[0]), Used: parseBytes(fields[1]), Free: parseBytes(fields[2]), RO: fields[4] == "on",
			From: setValue(fields[6]), Prev: setValue(fields[7]), Fetched: setValue(fields[8]), UUIDs: []string{fields[9]}}
		if ownSettings := strings.Split(line, "\t"); len(ownSettings) == 10+len(zfsSettableProperties) {
			item.Props = map[string]string{}
			for i, snapshotName := range zfsSettableProperties {
				item.Props[snapshotName] = ownSettings[10+i]
			}
		}
		if strings.HasPrefix(fields[3], "/") {
			item.displayPath = nullableText(fields[3])
		}
		// A received dataset is often not mounted (recv -u): listed, with nothing to browse.
		isMounted := fields[5] == "yes"
		if isMounted {
			item.Mnt = item.displayPath
		}
		// Received: tagged with its source, or (older copies) read-only and not mounted.
		isReceived := item.Rel != "" && (item.From != "" || item.RO && !isMounted)
		item.Recv = item.Fetched != "" || item.Prev == "" && isReceived
		items = append(items, item)
		itemsByPath[item.Rel] = item
	}
	for _, line := range splitLines(snapshotLines) {
		fields := append(strings.Split(line, "\t"), "", "", "", "")
		dataset, snapshotName, _ := strings.Cut(fields[0], "@")
		item := itemsByPath[zfsRelPath(rootDataset, dataset)]
		if item == nil {
			continue
		}
		takenTime, _ := strconv.ParseInt(fields[2], 10, 64)
		snapshot := Snapshot{Name: snapshotName, RO: true, Used: parseBytes(fields[1]), Created: takenTime, Taken: takenTime, IDs: []string{fields[3]}, UUIDs: []string{fields[3]},
			Recv: item.Recv, isHeld: fields[4] != "0"}
		if item.Mnt != "" {
			snapshot.Path = item.Mnt + "/.zfs/snapshot/" + nullableText(snapshotName)
		}
		item.Snaps = append(item.Snaps, snapshot)
	}
	return items
}

// zfsReadHolds gets the holds on the snapshots: zfs won't destroy those.
func (p Pool) zfsReadHolds(items Items) {
	snapshotNames, snapshotByName := []string{}, map[string]*Snapshot{}
	for _, item := range items {
		for i := range item.Snaps {
			if snapshot := &item.Snaps[i]; snapshot.isHeld && p.FS == "zfs" {
				snapshotName := p.datasetName(item.Rel) + "@" + snapshot.Name
				snapshotNames, snapshotByName[snapshotName] = append(snapshotNames, snapshotName), snapshot
			}
		}
	}
	for _, hold := range zfsListSnapshotHolds(snapshotNames) {
		if snapshot := snapshotByName[hold.snapshotName]; snapshot != nil {
			snapshot.Holds = append(snapshot.Holds, hold.holdTag)
		}
	}
}

// zfsListIds: rel => guid => the snapshot with it, for all on the pool.
func (p Pool) zfsListIds() (map[string]map[string]string, error) {
	output, err := runCommand("zfs", "list", "-H", "-p", "-o", "name,guid", "-t", "snapshot", "-r", p.RootDataset)
	namesById := map[string]map[string]string{}
	for _, line := range splitLines(output) {
		fullName, snapshotGuid, _ := strings.Cut(line, "\t")
		dataset, snapshotName, _ := strings.Cut(fullName, "@")
		addSnapshotId(namesById, zfsRelPath(p.RootDataset, dataset), snapshotGuid, snapshotName)
	}
	return namesById, err
}

func zfsMatchSnapshots(namesByGuid map[string]map[string]string) func(relPath string, snapshot Snapshot) (string, bool) {
	return func(relPath string, snapshot Snapshot) (string, bool) {
		snapshotName, ok := namesByGuid[relPath][snapshot.IDs[0]]
		return snapshotName, ok
	}
}

func zfsExists(name string) bool {
	_, err := runCommand("zfs", "list", "-H", "-o", "name", name)
	return err == nil
}

// zfsGetProperty reads one property and where it is set. Both "" when it isn't there, "-" when not set.
func zfsGetProperty(itemName, property string) (value, valueSrc string) {
	output, err := runCommand("zfs", "get", "-H", "-p", "-o", "value,source", property, itemName)
	if err != nil {
		return "", ""
	}
	value, valueSrc, _ = strings.Cut(strings.TrimRight(output, "\n"), "\t")
	return value, valueSrc
}

func zfsFreeBytes(dataset string) int64 {
	value, _ := zfsGetProperty(dataset, "available")
	byteCount, _ := strconv.ParseInt(value, 10, 64)
	return byteCount
}

// ---- Holds ----

// A hold's tag: manual (the Hold button), <server>/<pool> (last sent there) or ./<pool> (a base
// for a pool here). Any other is not ours.
const (
	manualHold = "snapshot-browser:manual"
	holdPrefix = "snapshot-browser:"
)

var sentTagPattern = regexp.MustCompile(`^` + holdPrefix + `([^/]+/.+)$`)

// zfsHoldTarget is the pool a replication's hold is for, <server>/<pool>; "" for any other tag.
func zfsHoldTarget(holdTag string) string {
	if match := sentTagPattern.FindStringSubmatch(holdTag); match != nil {
		return match[1]
	}
	return ""
}

// zfsHoldReason says why a snapshot with these tags can't be deleted.
func zfsHoldReason(tags []string) string {
	targetNames := []string{}
	for _, holdTag := range tags {
		if targetName := zfsHoldTarget(holdTag); targetName != "" {
			targetNames = append(targetNames, strings.TrimPrefix(targetName, "./"))
		}
	}
	if len(targetNames) > 0 {
		return "held as the last one sent to " + strings.Join(targetNames, ", ") + ": release that first"
	}
	return "held: release it first"
}

type snapshotHold struct{ snapshotName, holdTag string } // snapshotName: its full name

// zfsListHolds lists the holds on the snapshots of a dataset, with -r of all in it.
func zfsListHolds(dataset string, options ...string) []snapshotHold {
	commandLine := append(append([]string{"zfs", "list", "-H", "-p", "-o", "userrefs,name", "-t", "snapshot"}, options...), dataset)
	output, _ := runCommand(commandLine...)
	heldNames := []string{}
	for _, line := range splitLines(output) {
		holdCount, name, _ := strings.Cut(line, "\t")
		if count, _ := strconv.Atoi(holdCount); count > 0 {
			heldNames = append(heldNames, name)
		}
	}
	return zfsListSnapshotHolds(heldNames)
}

func zfsListSnapshotHolds(snapshotNames []string) []snapshotHold {
	if len(snapshotNames) == 0 {
		return nil
	}
	output, _ := runCommand(append([]string{"zfs", "holds", "-H"}, snapshotNames...)...)
	holds := []snapshotHold{}
	for _, line := range splitLines(output) {
		if fields := strings.Split(line, "\t"); len(fields) > 1 && fields[1] != "" {
			holds = append(holds, snapshotHold{fields[0], fields[1]})
		}
	}
	return holds
}

// zfsReleaseSent releases the replication holds on a dataset and all in it: all, or only a server's
// (".": those for pools here).
func zfsReleaseSent(dataset, server string) {
	for _, hold := range zfsListHolds(dataset, "-r") {
		if to := zfsHoldTarget(hold.holdTag); to != "" && (server == "" || strings.HasPrefix(to, server+"/")) {
			_, _ = runCommand("zfs", "release", hold.holdTag, hold.snapshotName)
		}
	}
}

// zfsMoveHold holds a snapshot with a tag, then lets go of the dataset's others with that tag.
func zfsMoveHold(dataset, snapshotName, holdTag string) error {
	heldNames := []string{}
	for _, hold := range zfsListHolds(dataset, "-d", "1") {
		if hold.holdTag == holdTag {
			heldNames = append(heldNames, hold.snapshotName)
		}
	}
	if !slices.Contains(heldNames, dataset+"@"+snapshotName) {
		if _, err := runCommand("zfs", "hold", holdTag, dataset+"@"+snapshotName); err != nil {
			return err
		}
	}
	for _, old := range heldNames {
		if old != dataset+"@"+snapshotName {
			_, _ = runCommand("zfs", "release", holdTag, old)
		}
	}
	return nil
}

// zfsHoldBase keeps the base of a replication to another pool here from being pruned.
func (p Pool) zfsHoldBase(items Items, relPath, target string) error {
	item := items.findItem(relPath)
	if item == nil {
		return nil
	}
	for i := len(item.Snaps) - 1; i >= 0; i-- {
		if slices.Contains(item.Snaps[i].Peers, target) {
			return zfsMoveHold(p.datasetName(relPath), item.Snaps[i].Name, holdPrefix+"./"+target)
		}
	}
	return nil
}

// ---- Receiving ----

func (h *localTarget) zfsReceive(run *replicationRun, sendCommand []string, snapshotName string) error {
	dataset := h.datasetName(run.relPath)
	receiveCommand := []string{"zfs", "recv", "-u"}
	if run.srcBaseName == "" {
		if parentDataset := path.Dir(dataset); strings.Contains(run.relPath, "/") && !zfsExists(parentDataset) {
			if _, err := runCommand("zfs", "create", "-p", parentDataset); err != nil {
				return err
			}
		}
		receiveCommand = append(receiveCommand, "-o", "canmount=noauto", "-o", "readonly=on")
	}
	if err := runPipe(longCommand(sendCommand...), longCommand(append(receiveCommand, dataset+"@"+snapshotName)...)); err != nil {
		zfsDropReceived(dataset, snapshotName, run.srcBaseName == "")
		return err
	}
	// For the pages: where it came from.
	if _, err := runCommand("zfs", "set", "snapshot-browser:from="+run.srcPath(), dataset); err != nil {
		run.printLine("Could not tag %s with its source", dataset)
	}
	return nil
}

// zfsDropReceived takes back what a failed zfs receive left: the whole dataset if it made it,
// else back to the snapshot before.
func zfsDropReceived(dataset, snapshotName string, isWhole bool) {
	switch {
	case isWhole && zfsExists(dataset):
		// Not with copies of its children in it, sent at the same time.
		if datasetNames, err := runCommand("zfs", "list", "-H", "-o", "name", "-t", "filesystem", "-d", "1", dataset); err == nil && len(splitLines(datasetNames)) == 1 {
			_, _ = runCommand("zfs", "destroy", "-r", dataset)
		}
	case !isWhole && zfsExists(dataset+"@"+snapshotName):
		_, _ = runCommand("zfs", "destroy", dataset+"@"+snapshotName)
		output, _ := runCommand("zfs", "list", "-H", "-o", "name", "-t", "snapshot", "-S", "createtxg", "-d", "1", dataset)
		if leftDatasets := splitLines(output); len(leftDatasets) > 0 {
			_, _ = runCommand("zfs", "rollback", leftDatasets[0])
		}
	}
}

// ---- Swapping one for another ----

// mountSettings is the mount settings of a dataset's place, as they were on the live one.
type mountSettings [2]struct{ property, value, source string }

func zfsReadMountpoint(dataset string) (settings mountSettings) {
	for i, propertyName := range []string{"canmount", "mountpoint"} {
		settings[i].property = propertyName
		settings[i].value, settings[i].source = zfsGetProperty(dataset, propertyName)
	}
	return settings
}

// zfsSetMountpoint sets them on a dataset. canmount is always set: zfs won't inherit it, and noauto would not
// mount at the next array start.
func (s mountSettings) zfsSetMountpoint(dataset string) {
	for _, setting := range s {
		if setting.source == "local" || setting.property == "canmount" {
			_, _ = runCommand("zfs", "set", setting.property+"="+setting.value, dataset)
		} else {
			_, _ = runCommand("zfs", "inherit", setting.property, dataset)
		}
	}
}

// zfsLoadKey loads the key of a dataset, with the passphrase if one was typed. isTest only tries it.
func zfsLoadKey(dataset, passphrase string, isTest bool) error {
	commandLine := []string{"zfs", "load-key"}
	if isTest {
		commandLine = append(commandLine, "-n")
	}
	if passphrase != "" {
		command := exec.Command("zfs", append(commandLine[1:], "-L", "prompt", dataset)...)
		command.Stdin = strings.NewReader(passphrase + "\n")
		_, err := commandOutput(command)
		return err
	}
	if keyLocation, _ := zfsGetProperty(dataset, "keylocation"); keyLocation == "prompt" {
		return errors.New("it needs its passphrase")
	}
	_, err := runCommand(append(commandLine, dataset)...)
	return err
}

// passphraseRequest: the page asks for the passphrase of a dataset and sends the command again with it.
type passphraseRequest struct {
	RelPath string `json:"locked"`
	IsWrong bool   `json:"wrong"` // the one typed
}

func (p passphraseRequest) Error() string { return p.RelPath + " needs its passphrase" }

// zfsCheckKey stops when a dataset has a key of its own that can't be loaded again: a promote moves the key,
// and zfs unloads it.
func zfsCheckKey(dataset, relPath, passphrase string) error {
	if rootDataset, _ := zfsGetProperty(dataset, "encryptionroot"); rootDataset != dataset {
		return nil
	}
	err := zfsLoadKey(dataset, passphrase, true)
	if err == nil {
		return nil
	}
	if keyFormat, _ := zfsGetProperty(dataset, "keyformat"); keyFormat == "raw" {
		return fmt.Errorf("The encryption key of %s cannot be loaded, nothing changed: %w", relPath, err)
	}
	return passphraseRequest{relPath, passphrase != ""}
}

func zfsIsKeyStatus(dataset, status string) bool {
	keyStatus, _ := zfsGetProperty(dataset, "keystatus")
	return keyStatus == status
}

// zfsIsCloneOf: made from a snapshot of originDataset.
func zfsIsCloneOf(dataset, originDataset string) bool {
	originSnapshot, _ := zfsGetProperty(dataset, "origin")
	return strings.HasPrefix(originSnapshot, originDataset+"@")
}

// zfsSwapDatasets puts newDataset, unmounted, in the place of liveDataset. A failed step is undone.
// after is what went wrong once they were swapped: not to be undone.
func zfsSwapDatasets(liveDataset, newDataset, asideDataset, relPath string, isForced bool, passphrase string) (afterErr, err error) {
	mountSettings := zfsReadMountpoint(liveDataset)
	if mountSettings[0].value == "" || mountSettings[1].value == "" {
		return nil, errors.New("Cannot read its mount settings, nothing changed")
	}
	// Only what was mounted is unmounted, and mounted again.
	mountedValue, _ := zfsGetProperty(liveDataset, "mounted")
	// From a rollback: it takes the older snapshots, and gives them back when a step fails.
	isClone, isKeyLoaded := zfsIsCloneOf(newDataset, liveDataset), zfsIsKeyStatus(liveDataset, "available")
	if isClone {
		if _, err := runCommand("zfs", "promote", newDataset); err != nil {
			return nil, fmt.Errorf("Cannot promote it, nothing changed: %w", err)
		}
		// One still loaded from before a rollback can be out of date.
		if isKeyLoaded {
			_, _ = runCommand("zfs", "unload-key", newDataset)
		}
	}
	if isKeyLoaded && zfsIsKeyStatus(newDataset, "unavailable") {
		if err := zfsLoadKey(newDataset, passphrase, false); err != nil {
			if isClone {
				_, _ = runCommand("zfs", "promote", liveDataset)
			}
			return nil, fmt.Errorf("Cannot load its encryption key, nothing changed: %w", err)
		}
	}
	remount := func() {
		if isClone {
			_, _ = runCommand("zfs", "promote", liveDataset)
		}
		mountSettings.zfsSetMountpoint(liveDataset)
		if mountedValue == "yes" {
			_, _ = runCommand("zfs", "mount", liveDataset)
		}
	}
	_, _ = runCommand("zfs", "set", "canmount=noauto", liveDataset)
	if mountedValue == "yes" {
		commandLine := []string{"zfs", "unmount"}
		if isForced {
			commandLine = append(commandLine, "-f")
		}
		if _, err := runCommand(append(commandLine, liveDataset)...); err != nil {
			remount()
			return nil, fmt.Errorf("Cannot unmount it, nothing changed: %w", err)
		}
	}
	if _, err := runCommand("zfs", "rename", liveDataset, asideDataset); err != nil {
		remount()
		return nil, fmt.Errorf("Cannot rename it, nothing changed: %w", err)
	}
	if _, err := runCommand("zfs", "rename", newDataset, liveDataset); err != nil {
		_, _ = runCommand("zfs", "rename", asideDataset, liveDataset)
		remount()
		return nil, fmt.Errorf("Revert failed, nothing changed: %w", err)
	}
	_, _ = runCommand("zfs", "inherit", "snapshot-browser:prev", liveDataset)
	mountSettings.zfsSetMountpoint(liveDataset)
	if _, err := runCommand("zfs", "set", "snapshot-browser:prev="+relPath, asideDataset); err != nil {
		afterErr = fmt.Errorf("%s is swapped, but %s could not be marked as the version before: %w", relPath, path.Base(asideDataset), err)
	}
	if mountedValue == "yes" && mountSettings[0].value != "off" {
		// Setting its mountpoint can have mounted it already.
		_, err := runCommand("zfs", "mount", liveDataset)
		if mountedNow, _ := zfsGetProperty(liveDataset, "mounted"); mountedNow != "yes" {
			afterErr = fmt.Errorf("%s is swapped, but the new version could not be mounted: %v. The version before is still there as %s", relPath, err, path.Base(asideDataset))
		}
	}
	return afterErr, nil
}

// zfsListCloneOptions are its own settings for a clone that takes a dataset's place, unmounted.
func zfsListCloneOptions(dataset string) ([]string, error) {
	options := []string{"-o", "canmount=noauto"}
	skippedNames := []string{"mountpoint", "canmount", "keylocation", "keyformat", "pbkdf2iters", "encryption"}
	output, err := runCommand("zfs", "get", "-H", "-p", "-s", "local,received", "-o", "property,value", "all", dataset)
	for _, line := range splitLines(output) {
		property, value, _ := strings.Cut(line, "\t")
		// get -p gives none as 0, which zfs doesn't take back.
		if (property == "quota" || property == "refquota") && value == "0" {
			value = "none"
		}
		if !slices.Contains(skippedNames, property) && !strings.HasPrefix(property, "snapshot-browser:") {
			options = append(options, "-o", property+"="+value)
		}
	}
	return options, err
}
