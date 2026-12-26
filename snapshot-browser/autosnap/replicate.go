package main

import (
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// ======== One replication ========

// A replication sends the autosnaps after the newest snapshot both ends have (the base), oldest
// first, each as the changes since the one before. With none newer it first takes one.

// replication is one to do. The target is another pool here (here, below) or
// one on a remote server (there, in remote.go).
type replication struct {
	from   Pool
	rel    string
	to     target
	every  string                           // the period of an autosnap it takes
	want   string                           // the snapshot picked to be sent, if any
	noHold bool                             // the source is a copy a remote server sent here, and prunes
	same   int                              // how many targets have a pool of that name (sameName), 0 for a source that is a copy
	say    func(format string, args ...any) // the task window or the log
	did    func(snap string)                // told of each one sent, if set

	// The newest snapshot both have: its names here and there, "" without one.
	base, there string
	older       bool     // the picked one is older than the base, which then stays the base
	made        string   // the autosnap taken for this, until it is sent
	raw         []string // more options for zfs send
}

// target is the end that receives.
type target interface {
	name() string
	// open makes ready to receive and says what is there of the source, oldest
	// first. close is called at the end, also when open failed.
	open(r *replication) ([]known, error)
	close()
	// newestGone is asked for zfs when the target's newest snapshot isn't here any more: an error, or
	// nil when the target can put a full copy in the place of the one it has.
	newestGone(r *replication, newest string) error
	free() int64 // bytes, 0 when not known
	// receive runs send, which is snap as the changes since the base (or all of
	// it), and either has the whole copy then or nothing of it.
	receive(r *replication, send []string, snap string) error
}

// known is a snapshot by what a copy of it is known by: the zfs guid, or the btrfs uuid and, for
// one received, the received_uuid.
type known struct {
	name string
	ids  []string
}

// knownOf lists the read-only snapshots of rel on a pool, oldest first.
func (p Pool) knownOf(rel string) ([]known, error) {
	list := []known{}
	if p.FS == "zfs" {
		out, err := run("zfs", "list", "-H", "-p", "-o", "name,guid", "-t", "snapshot", "-d", "1", "-s", "createtxg", p.dataset(rel))
		for _, l := range lines(out) {
			name, guid, _ := strings.Cut(l, "\t")
			_, name, _ = strings.Cut(name, "@")
			list = append(list, known{name, []string{guid}})
		}
		return list, err
	}
	all, err := p.subvols("-u", "-R", "-r")
	for _, sv := range all {
		if of, name, ok := sv.split(); ok && of == rel && !exists(markOf(p.top()+"/"+sv.path)) {
			k := known{name, []string{sv.uuid}}
			if sv.received != "" {
				k.ids = append(k.ids, sv.received)
			}
			list = append(list, k)
		}
	}
	return list, err
}

// findBase finds the newest of theirs that is here too, which the send builds
// on: its name here and there, "" when there is none.
func findBase(here, theirs []known) (base, there string) {
	newest := -1
	for _, h := range here {
		for _, id := range h.ids {
			for i := len(theirs) - 1; i > newest; i-- {
				if slices.Contains(theirs[i].ids, id) {
					newest, base, there = i, h.name, theirs[i].name
				}
			}
		}
	}
	return base, there
}

var errHasIt = errors.New("already there")

// pick lists the snapshots to send, oldest first: the autosnaps after the base,
// and the wanted one in its place among them. errHasIt when that is there already.
func (r *replication) pick(here, theirs []known) ([]string, error) {
	send, past, wanted := []string{}, r.base == "", false
	for _, h := range here {
		past = past || h.name == r.base
		shared := slices.ContainsFunc(theirs, func(t known) bool {
			return slices.ContainsFunc(t.ids, func(id string) bool { return slices.Contains(h.ids, id) })
		})
		if h.name == r.want {
			if shared {
				return nil, errHasIt
			}
			wanted = true
		}
		if !shared && past && (strings.HasPrefix(unbased(h.name), "autosnap_") || h.name == r.want) {
			send = append(send, h.name)
		}
	}
	switch {
	case r.want == "" || slices.Contains(send, r.want):
		return send, nil
	case !wanted:
		return nil, fmt.Errorf("no read-only snapshot %s of %s", r.want, r.source())
	case r.from.FS == "zfs":
		return nil, fmt.Errorf("%s already has the newer snapshot %s, and zfs only takes snapshots newer than the ones it has: %s can't be sent any more",
			r.to.name(), r.base, r.want)
	}
	// Older than the base: btrfs sends it on its own, as the changes from the base.
	r.older = true
	return []string{r.want}, nil
}

func (r *replication) source() string { return label(r.from.ID, r.rel) }

// place is what is replicated, as the filesystem's commands name it, and at the
// one of its snapshots.
func (r *replication) place() string {
	if r.from.FS == "zfs" {
		return r.from.dataset(r.rel)
	}
	return label(r.from.top(), r.rel)
}

func (r *replication) at(snap string) string {
	if r.from.FS == "zfs" {
		return r.place() + "@" + snap
	}
	return snapPath(r.from.top(), r.rel) + "/" + snap
}

// run does it, and returns the snapshots the target received, also when a later
// one failed.
func (r *replication) run() (sent []string, err error) {
	if err := goOn(); err != nil {
		return nil, errors.New("the array is stopping")
	}
	defer func() {
		if err != nil && told.Err() != nil {
			r.takeBack()
			err = errors.New("stopped before it finished; nothing was left half done")
		}
		if err != nil {
			syslog("replicate %s to %s failed: %v", r.source(), r.to.name(), err)
		}
	}()
	r.say("Replicating %s to %s (%s)", r.source(), r.to.name(), r.from.FS)
	if !r.isThere() {
		return nil, fmt.Errorf("no %s %s", r.from.kind(), r.place())
	}
	// One at a time per source and target: a remote server drops an uncommitted copy when the next
	// send of it starts, which must not be one still going.
	lock, err := lockFile(fmt.Sprintf("remote-%x", md5.Sum([]byte(r.source()+">"+r.to.name()))), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		return nil, fmt.Errorf("a replication of %s to %s is already running", r.source(), r.to.name())
	}
	defer lock.Close()
	defer r.to.close()
	theirs, err := r.to.open(r)
	if err != nil {
		return nil, err
	}
	here, err := r.from.knownOf(r.rel)
	if err != nil {
		return nil, err
	}
	r.base, r.there = findBase(here, theirs)
	if n := len(theirs); r.from.FS == "zfs" && n > 0 && r.there != theirs[n-1].name {
		if err := r.to.newestGone(r, theirs[n-1].name); err != nil {
			return nil, err
		}
		r.base, r.there, theirs = "", "", nil
	}
	send, err := r.pick(here, theirs)
	if errors.Is(err, errHasIt) {
		r.say("Done: %s already has %s", r.to.name(), r.want)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(send) == 0 {
		if err := r.take(); err != nil {
			return nil, err
		}
		send = []string{r.made}
	}
	for _, snap := range send {
		if slices.ContainsFunc(theirs, func(t known) bool { return t.name == unbased(snap) }) {
			return nil, fmt.Errorf("%s already has a different snapshot named %s (not a copy of this one). Rename or delete one of them", r.to.name(), unbased(snap))
		}
	}
	for _, snap := range send {
		snap = r.nameNow(snap)
		if err := goOn(); err != nil {
			return sent, err
		}
		gone, err := r.isGone(snap)
		if !gone && err == nil {
			if err = r.send(snap); err != nil && told.Err() == nil {
				if late, why := r.isGone(snap); late {
					gone, err = true, why
				}
			}
		}
		if err != nil {
			return sent, err
		}
		if gone {
			continue
		}
		if err := r.markBase(snap, r.base); err != nil {
			r.say("Could not mark %s as the base: %v", snap, err)
		}
		own := unbased(snap)
		r.base, r.there, sent = snap, own, append(sent, own)
		if r.did != nil {
			r.did(own)
		}
		if snap == r.made {
			r.made = ""
		}
	}
	r.say("Done: %s to %s (%d sent)", r.source(), r.to.name(), len(sent))
	return sent, nil
}

// send sends one, as the changes since r.base if there is one.
func (r *replication) send(snap string) error {
	if r.base != "" {
		r.say("Sending %s (changes since %s)", snap, r.base)
	} else {
		if err := r.fits(snap); err != nil {
			return err
		}
		r.say("Full send of %s", snap)
	}
	argv := []string{"btrfs", "send", "-q"}
	if r.from.FS == "zfs" {
		argv = append([]string{"zfs", "send"}, r.raw...)
		if r.base != "" {
			argv = append(argv, "-i", "@"+r.base)
		}
	} else if r.base != "" {
		argv = append(argv, "-p", r.now(r.base))
	}
	return r.to.receive(r, append(argv, r.at(snap)), snap)
}

func (r *replication) isThere() bool {
	if r.from.FS == "zfs" {
		return isDataset(r.place())
	}
	// A picked snapshot needs no subvolume.
	return isDir(r.place()) || r.want != "" && isDir(r.at(r.want))
}

// isGone says whether a snapshot is gone from the source since it was picked (pruned, or renamed
// by a hold). It is skipped, unless the user picked it. False when the source can't be read.
func (r *replication) isGone(snap string) (bool, error) {
	if r.from.FS == "zfs" && (isDataset(r.at(snap)) || !isDataset(r.place())) ||
		r.from.FS == "btrfs" && (exists(r.at(snap)) || !isDir(snapPath(r.from.top(), r.rel))) {
		return false, nil
	}
	if snap == r.want {
		return true, fmt.Errorf("%s was deleted or renamed here before it could be sent", snap)
	}
	r.say("  skipped %s: deleted or renamed here before it could be sent", snap)
	return true, nil
}

// now is where a btrfs snapshot is now. Hold and Release rename it (filesystems.go),
// also the one the next send builds on during a long send.
func (r *replication) now(snap string) string {
	if name := r.nameNow(snap); exists(r.at(name)) {
		return r.at(name)
	}
	return r.at(r.named(snap, ownName))
}

// nameNow is the name of a snapshot now, which another replication may have made a base.
func (r *replication) nameNow(snap string) string {
	if r.from.FS != "btrfs" || exists(r.at(snap)) {
		return snap
	}
	return r.named(snap, unbased)
}

// named finds the snapshot that as gives the same name as snap.
func (r *replication) named(snap string, as func(string) string) string {
	entries, _ := os.ReadDir(snapPath(r.from.top(), r.rel))
	for _, e := range entries {
		if as(e.Name()) == as(snap) {
			return e.Name()
		}
	}
	return snap
}

// markBase: a btrfs snapshot has arrived, so it is the base for the target's pool from now on, and
// only then the one before no longer is.
func (r *replication) markBase(snap, before string) error {
	if r.from.FS != "btrfs" || r.older || r.same == 0 {
		return nil
	}
	// Several replications can go at once, so one at a time does this.
	lock, err := lockFile("bases", syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer lock.Close()
	dir := snapPath(r.from.top(), r.rel)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	for _, to := range newBase(names, path.Base(r.now(snap)), before, poolName(r.to.name()), r.same) {
		if exists(dir + "/" + to[1]) {
			return fmt.Errorf("%s already exists", to[1])
		}
		if err := os.Rename(dir+"/"+to[0], dir+"/"+to[1]); err != nil {
			return err
		}
	}
	return nil
}

// newBase lists what to rename, [from, to] in this order, to make snap the base for a pool instead
// of the one before. same is how many targets have a pool
// of that name: with more than one, each keeps its base, and never fewer than the oldest and the
// newest stay.
func newBase(names []string, snap, before, pool string, same int) [][2]string {
	if _, _, ok := (Snap{Name: snap}).autosnap(); !ok {
		return nil
	}
	renames, bases := [][2]string{}, 0
	if pools := baseFor(snap); slices.Contains(pools, pool) {
		bases++
	} else {
		renames = append(renames, [2]string{snap, baseName(snap, append(pools, pool))})
	}
	others := []string{}
	for _, name := range names {
		if ownName(name) != ownName(snap) && slices.Contains(baseFor(name), pool) {
			others = append(others, name)
		}
	}
	// Oldest first, held or not.
	slices.SortFunc(others, func(a, b string) int { return strings.Compare(ownName(a), ownName(b)) })
	bases += len(others)
	letGo := func(i int) {
		pools := slices.DeleteFunc(baseFor(others[i]), func(p string) bool { return p == pool })
		renames = append(renames, [2]string{others[i], baseName(others[i], pools)})
		others = slices.Delete(others, i, i+1)
	}
	// As many bases as targets: each has its own, so the one before was only this one's.
	if i := slices.IndexFunc(others, func(name string) bool { return ownName(name) == ownName(before) }); i >= 0 && bases >= same {
		letGo(i)
	}
	for len(others) >= same {
		letGo(len(others) - 1)
	}
	return renames
}

// poolName is a target's pool as the names of bases have it: usb of disks/usb, server/usb and
// remote:server:usb.
func poolName(target string) string {
	if m := remoteRe.FindStringSubmatch(target); m != nil {
		target = m[2]
	}
	return path.Base(target)
}

// sameName counts the targets rel goes to that have a pool of the same name, target being one.
func sameName(repls []Repl, pool, rel, target string) int {
	same := map[string]bool{target: true}
	for _, r := range repls {
		if r.covers(pool, rel, r.Target) && poolName(r.Target) == poolName(target) {
			same[r.Target] = true
		}
	}
	return len(same)
}

// take takes an autosnap now, to be sent.
func (r *replication) take() error {
	name := autosnapName(time.Now(), r.every, r.from.FS)
	for {
		err := r.from.snapshot(r.rel, name, true)
		if err == nil {
			break
		}
		if there := r.from.FS == "zfs" && isDataset(r.at(name)) || r.from.FS == "btrfs" && exists(r.at(name)); !there {
			return fmt.Errorf("snapshot %s: %w", r.at(name), err)
		}
		time.Sleep(time.Second) // another replication took one this very second
		name = autosnapName(time.Now(), r.every, r.from.FS)
	}
	r.made = name
	if r.from.FS == "btrfs" {
		_ = syncBtrfs(r.from.top())
	}
	r.say("Took %s", name)
	return nil
}

// takeBack deletes the autosnap taken for this when it never made it across. A
// send still letting go of it makes that fail for a moment.
func (r *replication) takeBack() {
	for i := 0; r.made != "" && i < 25; i++ {
		if r.from.delete(r.rel, r.made) == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// ---- Space ----

// fits fails when a first, full copy would not fit. How big an incremental one is,
// is not known before it is sent.
func (r *replication) fits(snap string) error {
	needs, free := r.fullSize(snap), r.to.free()
	if needs == 0 || free == 0 {
		r.say("Could not size the copy; sending anyway")
		return nil
	}
	if needs >= free {
		return fmt.Errorf("not enough space on %s: needs %s, %s free", r.to.name(), size(needs), size(free))
	}
	return nil
}

// fullSize is the bytes a full send of a snapshot holds, 0 when not known.
func (r *replication) fullSize(snap string) int64 {
	if r.from.FS == "zfs" {
		out, _ := run(append(append([]string{"zfs", "send", "-nP"}, r.raw...), r.at(snap))...)
		for _, l := range lines(out) {
			if f := strings.Fields(l); len(f) == 2 && f[0] == "size" {
				n, _ := strconv.ParseInt(f[1], 10, 64)
				return n
			}
		}
		return 0
	}
	// btrfs sizes come from quotas: they are turned on, and counted out.
	top := r.from.top()
	if r.from.quotaState() == "off" {
		r.say("Turning on btrfs quotas on %s to size the copy (one-time count, can take a while)", top)
		if _, err := run("btrfs", "quota", "enable", top); err != nil {
			return 0
		}
	}
	_ = long("btrfs", "quota", "rescan", "-W", top).Run()
	all, _ := r.from.subvols()
	i := slices.IndexFunc(all, func(sv subvol) bool { return top+"/"+sv.path == r.at(snap) })
	out, _ := run("btrfs", "qgroup", "show", "--raw", "-r", "-e", top)
	if i < 0 {
		return 0
	}
	return readQgroups(out)[all[i].id].holds
}

// ---- To another pool here ----

// here is a pool of this server as the target: <pool>/<rel>@<snapshot> on zfs, unmounted,
// read-only and tagged with its source, or .snapshots/<rel>/<snapshot> on btrfs.
type here struct {
	Pool
	dir  string // btrfs: the folder for the copies
	lock *os.File
}

func (h *here) name() string { return h.ID }

func (h *here) open(r *replication) ([]known, error) {
	if h.FS == "btrfs" {
		dir, err := snapDir(h.top(), r.rel, r.from.top())
		if err != nil {
			return nil, err
		}
		h.dir = dir
		cleanIncomplete(h.top())
		if h.lock, err = receiving(); err != nil {
			return nil, err
		}
		return h.knownOf(r.rel)
	}
	if err := r.sendRaw(); err != nil || !isDataset(h.dataset(r.rel)) {
		return nil, err
	}
	theirs, err := h.knownOf(r.rel)
	if err == nil && len(theirs) == 0 {
		if onlyChildren(h.dataset(r.rel)) {
			return nil, fmt.Errorf(childrenOnly, h.ID)
		}
		err = h.newestGone(r, "")
	}
	if to, _ := zfsGet(h.dataset(r.rel), "encryption"); err == nil && len(r.raw) > 0 && to == "off" {
		err = fmt.Errorf("The copy on %s is not encrypted, delete it to send an encrypted one", h.ID)
	}
	return theirs, err
}

const childrenOnly = "Only copies of its children are on %s. Delete them there, then replicate again"

// onlyChildren: a dataset without snapshots, made to hold copies of what is inside it.
func onlyChildren(ds string) bool {
	snaps, _ := run("zfs", "list", "-H", "-o", "name", "-t", "snapshot", "-d", "1", ds)
	all, _ := run("zfs", "list", "-H", "-o", "name", "-t", "filesystem", "-d", "1", ds)
	return len(lines(snaps)) == 0 && len(lines(all)) > 1
}

// sendRaw: an encrypted zfs dataset is sent as it is, never decrypted.
func (r *replication) sendRaw() error {
	switch encrypted, _ := zfsGet(r.place(), "encryption"); encrypted {
	case "": // never sent unencrypted by mistake
		return fmt.Errorf("cannot tell whether %s is encrypted", r.place())
	case "off", "-":
	default:
		r.raw = []string{"-w"}
	}
	return nil
}

func (h *here) close() {
	if h.lock != nil {
		_ = h.lock.Close()
	}
}

func (h *here) newestGone(r *replication, newest string) error {
	if r.base == "" {
		// Only of a copy of this source, never of a dataset of the target's own.
		if from, _ := zfsGet(h.dataset(r.rel), "snapshot-browser:from"); from == r.place() {
			return fmt.Errorf("The source dataset has changed by a rewrite, it no longer matches the dataset on %s. Rename %s and re-send, it will be a full send", h.ID, h.dataset(r.rel))
		}
		return fmt.Errorf("%s exists but shares no snapshot with %s", h.dataset(r.rel), r.place())
	}
	return fmt.Errorf("the newest snapshot on %s, %s, is not here (any more), so changes can't be added to that copy. Delete it there, or the whole copy", h.ID, newest)
}

func (h *here) free() int64 {
	if h.FS == "zfs" {
		return available(h.Root)
	}
	return freeSpace(h.top())
}

func freeSpace(dir string) int64 {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return 0
	}
	return int64(st.Bavail) * st.Frsize
}

func (h *here) receive(r *replication, send []string, snap string) error {
	var err error
	if h.FS == "btrfs" {
		err = receiveBtrfs(send, h.dir, snap)
	} else {
		err = h.receiveZFS(r, send, snap)
	}
	if err != nil {
		return fmt.Errorf("send/receive of %s: %w", snap, err)
	}
	r.say("  received %s on %s", unbased(snap), h.ID)
	return nil
}

// ======== Scheduled replications ========

// Scheduled replication sends what is new, then prunes the target, but never a base. The source is
// only pruned by its snapshot schedule. It waits for
// the snapshot run, and has a lock of its own so a long send never holds that up.
// One on a cron schedule of its own has a cron line of its own (writeReplCron), and the scheduled
// run leaves it out, as it does one for a script of the user. Each replication has a lock too:
// several can go at once, none twice.

var replState = unraid.Run("autorepl.json")

func replLock(key string) string { return fmt.Sprintf("autorepl-%x", md5.Sum([]byte(key))) }

// replResult is the last of a schedule, for the Schedules tab.
type replResult struct {
	Time int64  `json:"time"`
	OK   bool   `json:"ok"`
	Msg  string `json:"msg"`
	Secs int64  `json:"secs"`
	Upto int64  `json:"upto,omitempty"` // when the newest snapshot sent was taken, or a whole pool sent
}

func loadResults() map[string]*replResult {
	results := map[string]*replResult{}
	raw, _ := os.ReadFile(replState)
	_ = json.Unmarshal(raw, &results)
	return results
}

// key names a replication schedule: pool/rel>target.
func (r Repl) key() string { return label(r.Pool, r.Rel) + ">" + r.Target }

// args names it for --job: source:<pool>/<rel>, then target:<pool> or remote:<server>/<pool>.
// replNamed gives the key for those two, "" for a mistake.
func (r Repl) args() []string {
	target := "target:" + r.Target
	if m := remoteRe.FindStringSubmatch(r.Target); m != nil {
		target = "remote:" + m[1] + "/" + m[2]
	}
	return []string{"source:" + label(r.Pool, r.Rel), target}
}

func replNamed(source, target string) string {
	from, ok := strings.CutPrefix(source, "source:")
	if !ok || from == "" {
		return ""
	}
	if pool, ok := strings.CutPrefix(target, "target:"); ok && poolRe.MatchString(pool) {
		return from + ">" + pool
	}
	server, pool, _ := strings.Cut(strings.TrimPrefix(target, "remote:"), "/")
	if to := "remote:" + server + ":" + pool; strings.HasPrefix(target, "remote:") && remoteRe.MatchString(to) {
		return from + ">" + to
	}
	return ""
}

// writeReplCron writes the cron lines of the replications with a cron schedule.
func writeReplCron(repls []Repl) error {
	lines := []string{}
	for _, r := range repls {
		if r.Enabled && r.custom() {
			lines = append(lines, cronLine(r.Every, "replicate --cron --job '"+strings.Join(r.args(), "' '")+"'"))
		}
	}
	return writeCron("replications", lines)
}

// covers says whether it sends what is at rel on a pool to target. Never the top of the pool: a
// whole pool ("") is all that is in it.
func (r Repl) covers(pool, rel, target string) bool {
	return rel != "" && r.Pool == pool && r.Target == target && (r.Rel == rel || r.Recursive && within(rel, r.Rel))
}

// releaseBases releases the bases (holdBases) that no replication schedule needs any more, off
// ones counting as schedules.
func releaseBases(was, now []Repl, pools []Pool) {
	for _, old := range was {
		p, mounted := findPool(pools, old.Pool)
		if mounted && p.FS == "btrfs" {
			p.unnameBases(old, now)
		}
		if !mounted || p.FS != "zfs" || remoteRe.MatchString(old.Target) {
			continue
		}
		for _, h := range holdsOn(p.dataset(old.Rel), "-r") {
			ds, _, _ := strings.Cut(h.snap, "@")
			rel := relOf(p.Root, ds)
			if h.tag == holdPrefix+"./"+old.Target && !slices.ContainsFunc(now, func(r Repl) bool { return r.covers(p.ID, rel, old.Target) }) {
				_, _ = run("zfs", "release", h.tag, h.snap)
			}
		}
	}
}

// unnameBases does that on btrfs for what a schedule there was covers.
func (p Pool) unnameBases(old Repl, now []Repl) {
	all, _ := p.subvols("-r")
	for _, sv := range all {
		rel, snap, ok := sv.split()
		pools, pool := baseFor(snap), poolName(old.Target)
		needed := slices.ContainsFunc(now, func(r Repl) bool { return poolName(r.Target) == pool && r.covers(p.ID, rel, r.Target) })
		if !ok || needed || !slices.Contains(pools, pool) || !old.covers(p.ID, rel, old.Target) {
			continue
		}
		dir := snapPath(p.top(), rel)
		to := dir + "/" + baseName(snap, slices.DeleteFunc(pools, func(one string) bool { return one == pool }))
		if !exists(to) {
			_ = os.Rename(dir+"/"+snap, to)
		}
	}
}

// errNotNow: nothing to do now.
var errNotNow = errors.New("not due")

// replicate does the replications that are due, or the one that is named.
func (r *runner) replicate() int {
	// Who asks for one has to know when it did not run.
	skipped := 0
	if r.only != "" {
		skipped = 1
		r.patient = !r.dry && !r.cron
	}
	lock, busy := "autorepl", "a replication run is still going; skipping"
	if r.only != "" {
		lock, busy = replLock(r.only), r.only+" is still going; skipping"
	}
	done, ok := r.start(lock, busy)
	if r.skipped = !ok; !ok {
		return skipped
	}
	defer done()
	if r.only != "" && !r.dry { // cron did so before the scheduled run
		(&runner{quiet: true, out: r.out, mark: "run:"}).run((*runner).snapshots)
	}
	if !r.waitFor("autosnap", "waiting for the snapshot run to finish") || !r.waitFor("autosanoid", "waiting for sanoid to finish") {
		r.skipped = true
		return skipped
	}
	schedules := loadSchedules()
	r.now, r.settings, r.repls, r.offers = time.Now(), loadSettings(), schedules.Repls, map[string]offers{}
	results, code, found := loadResults(), 0, false
	var mine *os.File // the lock of the one going on
	defer func() { _ = mine.Close() }()
	for _, s := range schedules.Repls {
		key := s.key()
		if r.only == "" && (!s.Enabled || s.Every == byScript || s.custom()) || r.only != "" && r.only != key {
			continue
		}
		found = true
		name := label(s.Pool, s.Rel) + " -> " + s.Target
		if m := remoteRe.FindStringSubmatch(s.Target); m != nil {
			name = label(s.Pool, s.Rel) + " -> " + m[1] + "/" + m[2]
		}
		if stopping() {
			r.say("stopping: %s and the rest skipped", name)
			code = max(code, skipped)
			break
		}
		if r.only == "" {
			_ = mine.Close()
			var err error
			if mine, err = lockFile(replLock(key), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				r.say("%s: still going; skipping", name)
				continue
			}
		}
		begun, last := time.Now(), results[key]
		if last == nil {
			last = &replResult{}
		}
		one := &scheduled{runner: r, Repl: s, called: name, last: last}
		one.policy, one.hasPolicy = schedules.Policies.get(s.Dst)
		msg, err := one.run()
		if errors.Is(err, errNotNow) {
			r.ended("repl:"+key, "", "", nil)
			continue
		}
		r.ended("repl:"+key, "Replication", strings.Replace(name, " -> ", " to ", 1), err)
		if err != nil {
			msg, code = err.Error(), 1
			r.say("%s: ERROR %s", name, msg)
		} else {
			r.say("%s: ok, %s", name, msg)
		}
		if r.dry {
			continue
		}
		last.Time, last.OK, last.Msg, last.Secs = time.Now().Unix(), err == nil, msg, int64(time.Since(begun).Seconds())
		saveResult(key, last)
	}
	if r.only != "" && !found {
		r.say("no replication %s", r.only)
		return 1
	}
	return code
}

// saveResult saves only this one: others may be going, and save theirs.
func saveResult(key string, result *replResult) {
	if lock, err := lockFile("autorepl-results", syscall.LOCK_EX); err == nil {
		defer lock.Close()
	}
	all := loadResults()
	all[key] = result
	_ = writeJSON(replState, all)
}

// scheduled is one of them, being done.
type scheduled struct {
	*runner
	Repl
	called    string // for the log
	last      *replResult
	policy    Keep // what the target keeps, unless it mirrors the source
	hasPolicy bool

	from   Pool
	pools  []Pool
	remote *there // the target, on a remote server
	here   *here  // or here
}

// run says what it did.
func (s *scheduled) run() (string, error) {
	var ok bool
	s.pools = mountedPools()
	if s.from, ok = findPool(s.pools, s.Pool); !ok {
		return "", fmt.Errorf("%s not mounted", s.Pool)
	}
	to, err := findTarget(s.Target, s.from, s.pools)
	if err != nil {
		return "", err
	}
	quiet := []Pool{s.from}
	switch to := to.(type) {
	case *there: // only the disks here can be seen
		s.remote = to
	case *here:
		s.here, quiet = to, append(quiet, to.Pool)
	}
	if s.Quiet && s.asleep("repl:"+s.key(), s.called, quiet...) {
		return "", errNotNow
	}
	items, err := s.list()
	if err != nil {
		return "", err
	}
	it := items.get(s.Rel)
	if it == nil || it.Recv {
		return "", errors.New("no such " + s.from.kind())
	}
	rels, set, start := []string{}, s.settings.on(s.from), time.Now().Unix()
	if s.Rel != "" {
		rels = append(rels, s.Rel)
	}
	for _, in := range items { // each is sent on its own
		if s.Recursive && within(in.Rel, s.Rel) && !in.leftOut(set) && !s.closer(in.Rel) {
			rels = append(rels, in.Rel)
		}
	}
	// Before what is due: nothing may prune the base between two sends.
	s.holdBases(items, rels)
	if s.only == "" {
		due, err := s.due(it.Snaps)
		if err != nil {
			return "", err
		}
		if !due {
			return "", errNotNow
		}
	}
	if err := s.checkOffer(); err != nil {
		return "", err
	}
	if s.Dst != "mirror" && !s.hasPolicy {
		s.say("%s: policy %s is gone; target not pruned", s.called, s.Dst)
	}
	sent, pruned, left, wrong := 0, 0, 0, []string{}
	for _, rel := range rels {
		if err := goOn(); err != nil {
			return "", err
		}
		s.say("%s: replicate %s", s.called, label(s.Pool, rel))
		n, m, not, err := s.one(rel)
		sent, pruned, left = sent+n, pruned+m, left+not
		if errors.Is(err, errStopping) {
			return "", err
		}
		if err != nil {
			s.say("%s: %s: %v", s.called, label(s.Pool, rel), err)
			if !slices.Contains(wrong, err.Error()) {
				wrong = append(wrong, err.Error())
			}
		}
	}
	if s.Rel == "" && (sent > 0 || len(wrong) == 0) {
		s.last.Upto = start // it has no snapshot of its own that says so
	}
	if sent > 0 {
		if items, err := s.list(); err == nil {
			s.holdBases(items, rels)
		}
	}
	if left > 0 {
		wrong = append(wrong, notPruned(left))
	}
	if len(wrong) > 0 {
		return "", errors.New(strings.Join(wrong, "; "))
	}
	if s.dry {
		return counted(len(rels), s.from.kind()) + " to replicate", nil
	}
	return fmt.Sprintf("%d sent, %d pruned", sent, pruned), nil
}

// closer says whether a closer schedule sends what is at rel to the same target.
func (s *scheduled) closer(rel string) bool {
	return slices.ContainsFunc(s.repls, func(r Repl) bool {
		return r.Enabled && len(r.Rel) > len(s.Rel) && r.covers(s.Pool, rel, s.Target)
	})
}

// offers are the pools a remote server offers now, by their kind, or why it can't be asked.
type offers struct {
	pools byName[string]
	err   error
}

// checkOffer asks a remote server for its pools, once a run: those saved may be from when one was
// away.
func (s *scheduled) checkOffer() error {
	if s.remote == nil {
		return nil
	}
	now, asked := s.offers[s.remote.Name]
	if !asked {
		_, now.err = s.remote.info(loginWait)
		now.pools = s.remote.Offers
		s.offers[s.remote.Name] = now
	}
	if now.err == nil && now.pools[s.remote.pool] != s.from.FS {
		return fmt.Errorf("%s is not a %s pool offered by %s right now", s.remote.pool, s.from.FS, s.remote.Name)
	}
	return now.err
}

// list lists the source, with what other pools here have too.
func (s *scheduled) list() (Items, error) {
	items, err := s.from.list()
	if err == nil && s.here != nil {
		err = markShared(items, s.from, []Pool{s.here.Pool})
	}
	return items, err
}

// one sends and prunes one subvolume or dataset.
func (s *scheduled) one(rel string) (sent, pruned, left int, err error) {
	if !s.dry {
		if sent, err = s.send(rel); err != nil {
			return sent, 0, 0, err
		}
	}
	if s.Dst != "mirror" && !s.hasPolicy {
		return sent, 0, 0, nil
	}
	if s.remote != nil {
		pruned, left, err = s.pruneRemote(rel)
	} else {
		pruned, left, err = s.pruneTarget(rel)
	}
	return sent, pruned, left, err
}

func (s *scheduled) send(rel string) (int, error) {
	of := ""
	if rel != s.Rel {
		of = label(s.Pool, rel) + " @ "
	}
	r := &replication{from: s.from, rel: rel, every: s.period(), same: sameName(s.repls, s.Pool, rel, s.Target), say: func(format string, args ...any) {
		// The log has a line for each one sent, and what was passed over.
		if strings.HasPrefix(format, "  skipped") || strings.HasPrefix(format, "Could not hold") || strings.HasPrefix(format, "Could not mark") {
			s.say("%s: %s%s", s.called, of, strings.TrimSpace(fmt.Sprintf(format, args...)))
		}
	}}
	if s.remote != nil {
		r.to = &there{SendTo: s.remote.SendTo, pool: s.remote.pool}
	} else {
		r.to = &here{Pool: s.here.Pool}
	}
	r.did = func(snap string) { s.say("%s: sent %s%s", s.called, of, snap) }
	sent, err := r.run()
	askAgain()
	if rel == s.Rel && len(sent) > 0 {
		last := Snap{Name: sent[len(sent)-1]}
		if items, err := s.from.list(); err == nil && items.get(rel) != nil {
			for _, now := range items.get(rel).Snaps {
				if unbased(now.Name) == last.Name {
					last = now
				}
			}
		}
		if _, taken, ok := last.autosnap(); ok {
			s.last.Upto = taken
		}
	}
	return len(sent), err
}

// due: the newest snapshot both ends have is from before this period.
func (s *scheduled) due(snaps Snaps) (bool, error) {
	since := periodStart(s.Every, s.now)
	if s.Rel == "" {
		return s.last.Upto < since, nil
	}
	both := []string{}
	if s.remote != nil {
		// Not asked again once a run sent it one this period.
		if s.last.Upto >= since {
			return false, nil
		}
		theirs, err := s.remote.copiesOn(s.remote.pool, s.Rel)
		if err != nil {
			return false, err
		}
		for _, p := range sharedWith(snaps, theirs) {
			both = append(both, p.here)
		}
	}
	for _, one := range snaps {
		if s.here != nil && len(one.Peers) == 0 || s.remote != nil && !slices.Contains(both, one.Name) {
			continue
		}
		taken := one.Created
		if _, t, ok := one.autosnap(); ok {
			taken = t
		}
		if taken >= since {
			return false, nil
		}
	}
	return true, nil
}

// holdBases holds what the next sends to a pool here build on (zfs): while that pool is away,
// pruning can't see that it has it.
func (s *scheduled) holdBases(items Items, rels []string) {
	if s.dry || s.here == nil || s.from.FS != "zfs" {
		return
	}
	for _, rel := range rels {
		if err := s.from.holdBase(items, rel, s.here.ID); err != nil {
			s.say("%s: cannot hold the base of %s: %v", s.called, label(s.Pool, rel), err)
		}
	}
}

// mirrored lists the autosnaps among copies that the source no longer has. Nothing goes
// unless one of them is still there: the source could not be read otherwise.
func mirrored(copies []Snap, still func(s Snap) bool) []string {
	gone, any := []string{}, false
	for _, c := range copies {
		if still(c) {
			any = true
		} else if _, _, ok := c.autosnap(); ok && !c.held && len(c.Base) == 0 {
			gone = append(gone, c.Name)
		}
	}
	if !any {
		return nil
	}
	return gone
}

// pruneTarget is for another pool here.
func (s *scheduled) pruneTarget(rel string) (pruned, left int, err error) {
	items, err := s.here.list()
	if err != nil {
		return 0, 0, err
	}
	return s.runner.prune(s.here.Pool, &s.from, s.pools, items, []string{rel}, s.called, func(snaps Snaps) []string {
		copies := []Snap{}
		for _, one := range snaps {
			if one.Recv {
				one.Recv = false // expired passes those by
				copies = append(copies, one)
			}
		}
		if s.hasPolicy {
			return expired(s.policy, copies, false)
		}
		return mirrored(copies, func(one Snap) bool { return slices.Contains(one.Peers, s.Pool) })
	})
}

// pruneRemote is for one on a remote server, by what that answers. The newest copy there is
// the base, which it refuses to delete too.
func (s *scheduled) pruneRemote(rel string) (pruned, left int, err error) {
	items, err := s.from.list()
	if err != nil {
		return 0, 0, err
	}
	theirs, err := s.remote.copiesOn(s.remote.pool, rel)
	if err != nil || len(theirs) == 0 || items.get(rel) == nil {
		return 0, 0, err
	}
	copies, both := []Snap{}, sharedWith(items.get(rel).Snaps, theirs)
	for i, k := range theirs {
		copies = append(copies, Snap{Name: k.name, held: i == len(theirs)-1})
	}
	var gone []string
	if s.hasPolicy {
		// Its answer has no times: a zfs one is in the order they were taken.
		gone = expired(s.policy, copies, s.from.FS == "zfs")
	} else {
		gone = mirrored(copies, func(c Snap) bool {
			return slices.ContainsFunc(both, func(p pair) bool { return p.there == c.Name })
		})
	}
	for _, snap := range gone {
		s.say("%s: prune %s:%s @ %s", s.called, s.remote.name(), rel, snap)
		if !s.dry {
			if err := goOn(); err != nil {
				return pruned, left, err
			}
			if err := s.remote.ask(&object{}, "delete", s.remote.pool, rel, snap); err != nil {
				s.say("%s: prune %s: %v", s.called, snap, err)
				if !strings.Contains(err.Error(), "is held here") { // that is on purpose
					left++
				}
				continue
			}
		}
		pruned++
	}
	return pruned, left, nil
}
