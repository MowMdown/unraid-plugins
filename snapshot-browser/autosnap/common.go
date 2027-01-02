package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// ---- Settings ----

// Settings is settings.json.
type Settings struct {
	HideDocker  bool     `json:"hide_docker"`
	Hide        []string `json:"hide"`        // patterns of names
	Destructive bool     `json:"destructive"` // the pages offer to roll back, delete and change properties
	Main        bool     `json:"main"`        // show the pools on Unraid's Main page
	Sanoid      []string `json:"sanoid"`      // pools whose snapshots sanoid takes and prunes
	SanoidConf  string   `json:"sanoid_conf"`
	SanoidCron  string   `json:"sanoid_cron"` // when it and the schedules run, "" for sanoid not from here and those every 15 minutes

	hiddenPatterns []*regexp.Regexp
	dockerPath     string // the folder Docker keeps its images in, on the pool this is for (forPool)
}

func (s Settings) forPool(pool Pool) Settings {
	s.dockerPath = unraid.FindDockerFolder(pool.ID)
	return s
}

var settingsFile = unraid.ConfigPath("settings.json")

func readSettings() Settings {
	raw, _ := os.ReadFile(settingsFile)
	return parseSettings(raw)
}

func (s Settings) writeSettings() error {
	if err := writeJSON(settingsFile, s); err != nil {
		return fmt.Errorf("Cannot save settings: %w", err)
	}
	return nil
}

func parseSettings(raw []byte) Settings {
	settings := Settings{HideDocker: true, Hide: []string{}, Main: true, Sanoid: []string{}, SanoidConf: sanoidConfigFile, SanoidCron: sanoidCronFile}
	_ = json.Unmarshal(raw, &settings)
	settings.Sanoid = slices.DeleteFunc(settings.Sanoid, func(poolId string) bool { return !poolNamePattern.MatchString(poolId) })
	if !isSanoidPath(settings.SanoidConf) {
		settings.SanoidConf = sanoidConfigFile
	}
	if settings.SanoidCron != "" && !isValidTimer(settings.SanoidCron) {
		settings.SanoidCron = sanoidCronFile
	}
	for _, pattern := range settings.Hide {
		if expression := globToRegexp(pattern); expression != nil {
			settings.hiddenPatterns = append(settings.hiddenPatterns, expression)
		}
	}
	return settings
}

var globQuoter = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, `^`, `\^`)

// globToRegexp turns a pattern into a regexp for a whole name; * takes / too. nil when it can't match.
func globToRegexp(pattern string) *regexp.Regexp {
	var builder strings.Builder
	builder.WriteString(`(?s)^`)
	for i := 0; i < len(pattern); i++ {
		switch char := pattern[i]; char {
		case '*':
			builder.WriteString(`.*`)
		case '?':
			builder.WriteString(`.`)
		case '[':
			// [abc], [a-z] and [!abc]. A ] right at the start is one of them.
			characters, negation := pattern[i+1:], ""
			if strings.HasPrefix(characters, "!") || strings.HasPrefix(characters, "^") {
				characters, negation = characters[1:], "^"
			}
			endPosition := -1
			if len(characters) > 1 {
				endPosition = 1 + strings.IndexByte(characters[1:], ']')
			}
			if endPosition < 1 {
				builder.WriteString(`\[`)
				continue
			}
			builder.WriteString("[" + negation + globQuoter.Replace(characters[:endPosition]) + "]")
			i = len(pattern) - len(characters) + endPosition
		case '\\':
			if i+1 < len(pattern) {
				i++
			}
			builder.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
		default:
			builder.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
		}
	}
	expression, err := regexp.Compile(builder.String() + `$`)
	if err != nil {
		return nil
	}
	return expression
}

var layerPattern = regexp.MustCompile(`(^|/)[0-9a-f]{64}(-init)?$`) // a Docker image layer

func (s Settings) isHiddenItem(relPath string) bool {
	if relPath == "" || relPath == storeName {
		return false
	}
	return s.HideDocker && (layerPattern.MatchString(relPath) || s.dockerPath != "" && strings.HasPrefix(relPath, s.dockerPath+"/")) ||
		slices.ContainsFunc(s.hiddenPatterns, func(pattern *regexp.Regexp) bool { return pattern.MatchString(relPath) })
}

// isSanoidPool says whether sanoid takes and prunes the snapshots of a pool.
func (s Settings) isSanoidPool(pool Pool) bool {
	return pool.FS == "zfs" && slices.Contains(s.Sanoid, pool.ID)
}

// ---- What is on a pool ----

// Item is a subvolume or dataset, or on btrfs only the snapshots of one that isn't here.
type Item struct {
	Rel    string       `json:"-"` // its name on the pool, "" for the pool itself
	Mnt    nullableText `json:"mnt"`
	RO     bool         `json:"ro"`
	Snaps  Snapshots    `json:"snaps"`            // oldest first
	UUIDs  []string     `json:"uuids,omitempty"`  // for the page: subvol.uuids, or the zfs guid
	Recv   bool         `json:"recv,omitempty"`   // received by a replication, not the pool's own
	Orphan bool         `json:"orphan,omitempty"` // btrfs: only a .snapshots/<rel> folder, no subvolume
	// <pool>/<rel>, or <server>:<pool>/<rel> from a remote server.
	From    string            `json:"from,omitempty"`
	Prev    string            `json:"prev,omitempty"`    // zfs: the dataset a rollback swapped it out for
	Fetched string            `json:"fetched,omitempty"` // zfs: the dataset whose snapshot it is, fetched from a remote server
	Props   map[string]string `json:"props,omitempty"`   // zfs: those of zfsSettableProperties

	// nil when not known. Free: within its quota if it has one.
	Used      *int64      `json:"used"`
	Free      *int64      `json:"free"`
	Receiving int         `json:"receiving,omitempty"` // on the pool itself: copies not finished yet
	Away      Copies      `json:"away,omitempty"`
	Policy    *itemPolicy `json:"policy,omitempty"` // of the schedule that covers it
	LeftOut   bool        `json:"leftout,omitempty"`

	displayPath nullableText // zfs: its mountpoint, mounted or not
	subvolId    string       // btrfs: the subvolume's
}

// Items are in the order the filesystem lists them. In JSON: rel => item.
type Items []*Item

type Snapshot struct {
	Name string       `json:"-"`
	Path nullableText `json:"path"`
	RO   bool         `json:"ro"`
	Used *int64       `json:"used"` // what deleting it would free, nil when not known
	// Created: made here, or arrived. Taken: when the original was, 0 when not known.
	Created int64    `json:"created"`
	Taken   int64    `json:"taken"`
	Holds   []string `json:"holds,omitempty"` // the tags of a held one
	Ahead   bool     `json:"ahead,omitempty"` // btrfs: going to it is a fast forward
	Recv    bool     `json:"recv"`            // received by a replication
	// The zfs guid, or the btrfs uuid and the received_uuid of one received here.
	IDs   []string `json:"ids,omitempty"`
	UUIDs []string `json:"uuids,omitempty"` // as an Item's

	// Set by markSharedSnapshots: other pools that have it, its name there, and those that build on it.
	Peers []string          `json:"peers,omitempty"`
	As    map[string]string `json:"as,omitempty"`
	Base  []string          `json:"base,omitempty"`

	remotePools []string // set by markRemoteBases: those of Base that are on remote servers

	isHeld     bool   // not to be deleted
	snapshotId string // btrfs: the subvolume's
}

// Snapshots, in JSON: name => snapshot.
type Snapshots []Snapshot

func (items Items) MarshalJSON() ([]byte, error) {
	return writeOrderedJSON(items, func(item *Item) (string, any) { return item.Rel, item })
}

func (snaps Snapshots) MarshalJSON() ([]byte, error) {
	return writeOrderedJSON(snaps, func(snapshot Snapshot) (string, any) { return snapshot.Name, snapshot })
}

func (items Items) findItem(relPath string) *Item {
	for _, item := range items {
		if item.Rel == relPath {
			return item
		}
	}
	return nil
}

func (p Pool) listItems() (Items, error) {
	if p.FS == "zfs" {
		return p.zfsListPool()
	}
	return p.btrfsListPool()
}

// isLeftOut: schedules and replications of all that is in another skip this one.
func (it *Item) isLeftOut(settings Settings) bool {
	return it.Recv || it.Prev != "" || it.Rel == storeName || unfinishedPattern.MatchString(it.Rel) || settings.isHiddenItem(it.Rel)
}

// One still being made (makeTempPath), or a rewritten one that has not taken its place yet.
var unfinishedPattern = regexp.MustCompile(`((^|/)\.[0-9a-f]{16}|\.rewrite)$`)

// ---- Copies on other pools ----

// markSharedSnapshots marks the snapshots that other pools here have too, and the newest of them:
// the next replication builds on it.
func markSharedSnapshots(items Items, pool Pool, pools []Pool) error {
	for _, otherPool := range pools {
		if otherPool.ID == pool.ID || otherPool.FS != pool.FS {
			continue
		}
		findOnPeer, err := otherPool.makeSnapshotFinder()
		if err != nil {
			return fmt.Errorf("cannot list the snapshots on %s: %w", otherPool.ID, err)
		}
		markPeerSnapshots(items, otherPool.ID, findOnPeer)
	}
	// Also a base: the newest copy from a remote server, which serve never deletes.
	for _, item := range items {
		if server := findSrcServer(item.From); item.Recv && server != "" && len(item.Snaps) > 0 {
			lastSnapshot := &item.Snaps[len(item.Snaps)-1]
			lastSnapshot.Base = append(lastSnapshot.Base, server)
		}
	}
	return nil
}

func markPeerSnapshots(items Items, peerName string, findOnPeer func(relPath string, snapshot Snapshot) (string, bool)) {
	for _, item := range items {
		if item.Rel == "" || item.Fetched != "" {
			continue
		}
		var baseSnapshot *Snapshot
		for i := range item.Snaps {
			snapshot := &item.Snaps[i]
			if len(snapshot.IDs) == 0 { // one a dry run would have taken
				continue
			}
			peerSnapshotName, ok := findOnPeer(item.Rel, *snapshot)
			if !ok {
				continue
			}
			if snapshot.As == nil {
				snapshot.As = map[string]string{}
			}
			snapshot.Peers, snapshot.As[peerName] = append(snapshot.Peers, peerName), peerSnapshotName
			baseSnapshot = snapshot
		}
		if baseSnapshot != nil {
			baseSnapshot.Base = append(baseSnapshot.Base, peerName)
		}
	}
}

// makeSnapshotFinder gives a function that finds a snapshot of another pool on this one: its name here.
func (p Pool) makeSnapshotFinder() (func(relPath string, snapshot Snapshot) (string, bool), error) {
	if p.FS == "zfs" {
		namesByGuid, err := p.zfsListIds()
		return zfsMatchSnapshots(namesByGuid), err
	}
	subvols, err := p.btrfsListSubvolumes("-u", "-R")
	return btrfsMatchSnapshots(subvols), err
}

var serverPattern = regexp.MustCompile(`^([^/:]+):`)

// findSrcServer: the remote server in an Item's From, "" when it is a pool here.
func findSrcServer(srcName string) string {
	if match := serverPattern.FindStringSubmatch(srcName); match != nil {
		return match[1]
	}
	return ""
}

// Copy is a snapshot on another btrfs pool of what this one has. Its key is <name>@<pool>.
type Copy struct {
	Name    string       `json:"name"`
	Pool    string       `json:"pool"`
	Path    nullableText `json:"path"`
	Created int64        `json:"created"`
}

func (c Copy) copyKey() string { return c.Name + "@" + c.Pool }

// Copies are oldest first. In JSON: key => copy.
type Copies []Copy

func (copies Copies) MarshalJSON() ([]byte, error) {
	return writeOrderedJSON(copies, func(copy Copy) (string, any) { return copy.copyKey(), copy })
}

// ---- Putting things in place ----

// restoredCopyPath is where "restore a copy next to it" puts one. A folder at the top of the pool gets
// .<name>, so Unraid makes no share of it.
func restoredCopyPath(itemPath, rootPath string, isFolder bool) string {
	folderPath, name := filepath.Split(itemPath)
	if isFolder {
		if folderPath == rootPath+"/" {
			return folderPath + "." + name
		}
		return itemPath + ".restore"
	}
	if i := strings.LastIndex(name, "."); i > 0 {
		return folderPath + name[:i] + ".restore" + name[i:]
	}
	return itemPath + ".restore"
}

// makeParentFolders makes the missing folders above rel, each like the one in srcRootPath, or as a share's folder.
func makeParentFolders(rootPath, relPath, srcRootPath string) error {
	parts := strings.Split(relPath, "/")
	for i := range parts[:len(parts)-1] {
		subPath := "/" + strings.Join(parts[:i+1], "/")
		otherPath := ""
		if srcRootPath != "" {
			otherPath = srcRootPath + subPath
		}
		if err := makeFolder(rootPath+subPath, otherPath); err != nil {
			return err
		}
	}
	return nil
}

// ---- JSON ----

type jsonObject = map[string]any

// writeOrderedJSON writes a list as a JSON object, in its order (a map would lose it).
func writeOrderedJSON[T any](elements []T, makeEntry func(T) (key string, value any)) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	buffer.WriteByte('{')
	for i, element := range elements {
		if i > 0 {
			buffer.WriteByte(',')
		}
		key, value := makeEntry(element)
		if err := encoder.Encode(key); err != nil {
			return nil, err
		}
		buffer.WriteByte(':')
		if err := encoder.Encode(value); err != nil {
			return nil, err
		}
	}
	buffer.WriteByte('}')
	return buffer.Bytes(), nil
}

// readOrderedJSON reads one back. PHP, as older versions were written in, has [] for an empty one.
func readOrderedJSON[T any](raw []byte, addEntry func(keyToken string, value T)) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if openToken, err := decoder.Token(); err != nil || openToken != json.Delim('{') {
		return err
	}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return err
		}
		var value T
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		addEntry(keyToken.(string), value)
	}
	return nil
}

// orderedMap is a JSON object the pages show in the order people sort names.
type orderedMap[T any] map[string]T

func (m orderedMap[T]) sortedNames() []string { return slices.SortedFunc(maps.Keys(m), compareNames) }

func (m orderedMap[T]) MarshalJSON() ([]byte, error) {
	return writeOrderedJSON(m.sortedNames(), func(name string) (string, any) { return name, m[name] })
}

func (m *orderedMap[T]) UnmarshalJSON(raw []byte) error {
	*m = orderedMap[T]{}
	return readOrderedJSON(raw, func(name string, value T) { (*m)[name] = value })
}

// nullableText is a text that is null in JSON when it is empty.
type nullableText string

func (p nullableText) MarshalJSON() ([]byte, error) {
	if p == "" {
		return []byte("null"), nil
	}
	return json.Marshal(string(p))
}

// checkSavedSettings: damaged settings must not count as empty, or the next save would wipe them.
func checkSavedSettings() error {
	for filePath, value := range map[string]any{settingsFile: &Settings{}, schedulesFile: &Schedules{}, remotesFile: &Remotes{}} {
		raw, err := os.ReadFile(filePath)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = json.Unmarshal(raw, value)
		}
		if err != nil {
			return fmt.Errorf("%s is damaged: put back a copy of it, or delete it to start over (%w)", filePath, err)
		}
	}
	return nil
}

func writeJSON(filePath string, value any) error {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "    ")
	err := encoder.Encode(value)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(filePath), 0o755)
	}
	if err == nil {
		err = os.WriteFile(filePath+".tmp", buffer.Bytes(), 0o644)
	}
	if err == nil {
		err = os.Rename(filePath+".tmp", filePath)
	}
	return err
}

// ======== Commands ========

// told is done once this program gets a SIGTERM (array stop, plugin removed, task stopped).
// It cuts off only commands that can take hours (see longCommand).
var stopContext, requestStop = context.WithCancel(context.Background())

var errStopping = errors.New("stopping, not finished")

// errAborted ends a Convert or Rewrite that was told to stop while it could still be undone.
var errAborted = errors.New("Aborted, nothing changed")

// heedSignals makes a signal stop this program between two steps, never in one.
func heedSignals() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	// A closed task window is no reason to stop half way.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	go func() {
		for range signals {
			requestStop()
		}
	}()
}

func isStopping() bool { return stopContext.Err() != nil || unraid.IsStopping() }

// checkStopRequest is asked before each step.
func checkStopRequest() error {
	if isStopping() {
		return errStopping
	}
	return nil
}

// ---- Commands ----

// runCommand returns a command's output, or what it said went wrong.
func runCommand(commandLine ...string) (string, error) {
	return commandOutput(exec.Command(commandLine[0], commandLine[1:]...))
}

func commandOutput(command *exec.Cmd) (string, error) {
	var output, errorOutput bytes.Buffer
	command.Stdout, command.Stderr = &output, &errorOutput
	err := command.Run()
	if err == nil || errors.Is(err, exec.ErrWaitDelay) { // that: something it left running has its output open
		return output.String(), nil
	}
	return output.String(), commandError(command, err, errorOutput.String(), output.String())
}

// commandError is the first of what a command said that isn't empty, or its name and exit code.
func commandError(command *exec.Cmd, err error, outputs ...string) error {
	for _, text := range outputs {
		if text = strings.TrimSpace(text); text != "" {
			return errors.New(text)
		}
	}
	return fmt.Errorf("%s: %w", strings.Join(command.Args, " "), err)
}

// longCommand is a command that ends when this program is told to stop, with an error like any other.
func longCommand(commandLine ...string) *exec.Cmd {
	command := exec.CommandContext(stopContext, commandLine[0], commandLine[1:]...)
	command.Cancel = func() error { return command.Process.Signal(syscall.SIGTERM) }
	command.WaitDelay = 10 * time.Second // then it is killed
	return command
}

// startCommand starts a command and gives the function that waits for it and says what went wrong.
func startCommand(command *exec.Cmd) (wait func() error, err error) {
	var errorOutput bytes.Buffer
	command.Stderr = &errorOutput
	if err := command.Start(); err != nil {
		return nil, err
	}
	return func() error {
		if err := command.Wait(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
			return commandError(command, err, removeChatter(errorOutput.String()))
		}
		return nil
	}, nil
}

var chatterPattern = regexp.MustCompile(`(?m)^At (subvol|snapshot) .*\n?`)

// removeChatter leaves out what btrfs send and receive write to stderr when all is well.
func removeChatter(output string) string {
	return strings.TrimSpace(chatterPattern.ReplaceAllString(output, ""))
}

func runPipe(sendCommand, receiveCommand *exec.Cmd) error {
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	sendCommand.Stdout, receiveCommand.Stdin = writer, reader
	waitReceive, err := startCommand(receiveCommand)
	_ = reader.Close()
	if err != nil {
		_ = writer.Close()
		return err
	}
	waitSend, err := startCommand(sendCommand)
	_ = writer.Close()
	if err == nil {
		err = waitSend()
	}
	// A receive that fails breaks the send too: its reason comes first.
	if receiveErr := waitReceive(); receiveErr != nil {
		return receiveErr
	}
	return err
}

func splitLines(output string) []string {
	return strings.FieldsFunc(output, func(char rune) bool { return char == '\n' })
}

func writeSyslog(format string, args ...any) {
	_, _ = runCommand("logger", "-t", "snapshot-browser", "--", fmt.Sprintf(format, args...))
}

// failureText is what a message says of a failure: "cache/data failed: why".
func failureText(itemName string, err error) string {
	if itemName == "" {
		return err.Error()
	}
	return itemName + " failed: " + err.Error()
}

// reportResult logs how something ended, and lets Unraid know.
func reportResult(message unraid.Message) {
	writeSyslog("%s: %s", message.What, message.More)
	unraid.SendNotification(message)
}

// ---- Files ----

func fileExists(itemPath string) bool {
	_, err := os.Lstat(itemPath)
	return err == nil
}

func folderExists(itemPath string) bool {
	info, err := os.Stat(itemPath)
	return err == nil && info.IsDir()
}

// takeFileLock takes a lock, held until it is closed or this program ends. how: as for flock.
func takeFileLock(lockName string, lockMode int) (*os.File, error) {
	file, err := os.OpenFile(unraid.RuntimePath(lockName+".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	for {
		if err = syscall.Flock(int(file.Fd()), lockMode); !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// makeTempPath is a name nobody else has, in folderPath. Things are made under it and then renamed into
// place, so nothing half done is at the final name and nothing planted there can redirect it.
func makeTempPath(folderPath string) string {
	data := make([]byte, 8)
	_, _ = rand.Read(data)
	return folderPath + "/." + hex.EncodeToString(data)
}

func copyPermissions(folderPath, srcPath string) error {
	var info syscall.Stat_t
	if err := syscall.Stat(srcPath, &info); err != nil {
		return err
	}
	return errors.Join(os.Chown(folderPath, int(info.Uid), int(info.Gid)), syscall.Chmod(folderPath, info.Mode&0o7777))
}

// formatSize writes a number of bytes in units of 1000, as the pages do: 1.5GB.
func formatSize(byteCount int64) string {
	if byteCount < 1000 {
		return fmt.Sprintf("%dB", byteCount)
	}
	value, unit := float64(byteCount)/1000, 0
	for ; value >= 1000 && unit < 5; unit++ {
		value /= 1000
	}
	if value < 10 {
		return fmt.Sprintf("%.1f%cB", math.Ceil(value*10)/10, "KMGTPE"[unit])
	}
	return fmt.Sprintf("%.0f%cB", math.Ceil(value), "KMGTPE"[unit])
}

// formatCount(2, "snapshot") is "2 snapshots".
func formatCount(count int, word string) string {
	if count == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", count, word)
}

func timeStamp() string { return time.Now().Format("20060102-150405") }

// ======== Array start and stop ========

// cleanAfterStart lets the scheduled runs go again, after removing unfinished copies.
func cleanAfterStart() {
	_ = unraid.SetStopping(false)
	unraid.RestoreCrontab()
	rootPaths := []string{}
	for _, pool := range listPools() {
		if pool.FS == "btrfs" {
			rootPaths = append(rootPaths, pool.rootPath())
		}
	}
	btrfsCleanIncomplete(rootPaths...)
}

// stopRuns stops all that this program has going, so the pools can unmount: first with SIGTERM.
func stopRuns(wait time.Duration) {
	// The logins kept open to remote servers close last, once nothing uses them.
	defer closeLogins()
	ownIds := []int{}
	for _, process := range listProcesses() {
		if process.isOurs {
			ownIds = append(ownIds, process.processId)
			_ = syscall.Kill(process.processId, syscall.SIGTERM)
		}
	}
	for deadline := time.Now().Add(wait); ; time.Sleep(200 * time.Millisecond) {
		running := listProcesses()
		remaining := slices.DeleteFunc(slices.Clone(running), func(process processInfo) bool {
			// One a page asks for now ends by itself: it finds the array stopping.
			return !process.isOurs || process.isRequest && !slices.Contains(ownIds, process.processId)
		})
		if len(remaining) == 0 {
			return
		}
		if time.Now().Before(deadline) {
			continue
		}
		writeSyslog("something still going after %s; killing it", wait)
		processIds := []int{}
		for _, process := range remaining {
			processIds = append(processIds, process.processId)
		}
		// Listed before anything ends: what loses its parent isn't found under it.
		for i := 0; i < len(processIds); i++ {
			for _, process := range running {
				if process.parentId == processIds[i] && !slices.Contains(processIds, process.processId) {
					processIds = append(processIds, process.processId)
				}
			}
		}
		for _, processId := range processIds {
			_ = syscall.Kill(processId, syscall.SIGKILL)
		}
		return
	}
}

type processInfo struct {
	processId, parentId int
	isOurs              bool // it runs this program, and isn't this one
	isRequest           bool // for a page
}

func listProcesses() []processInfo {
	processes := []processInfo{}
	ownProgram, _ := os.Stat("/proc/self/exe")
	processPaths, _ := filepath.Glob("/proc/[0-9]*")
	for _, folderPath := range processPaths {
		statText, err := os.ReadFile(folderPath + "/stat")
		// <pid> (<name>) <state> <parent>, and a name can have spaces and brackets.
		statFields := strings.Fields(string(statText[strings.LastIndexByte(string(statText), ')')+1:]))
		if err != nil || len(statFields) < 2 || statFields[0] == "Z" {
			continue
		}
		process := processInfo{}
		process.processId, _ = strconv.Atoi(filepath.Base(folderPath))
		process.parentId, _ = strconv.Atoi(statFields[1])
		if program, err := os.Stat(folderPath + "/exe"); err == nil && ownProgram != nil && process.processId != os.Getpid() {
			commandLine, _ := os.ReadFile(folderPath + "/cmdline")
			commandWords := strings.Split(string(commandLine), "\x00")
			process.isOurs, process.isRequest = os.SameFile(program, ownProgram), len(commandWords) > 1 && commandWords[1] == "request"
		}
		processes = append(processes, process)
	}
	return processes
}

// makeFolder makes one that isn't there, like another or else as a share.
func makeFolder(folderPath, srcPath string) error {
	if folderExists(folderPath) {
		return nil
	}
	if err := os.Mkdir(folderPath, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("Cannot create %s", folderPath)
	}
	if copyPermissions(folderPath, srcPath) != nil {
		unraid.SetSharePermissions(folderPath)
	}
	return nil
}
