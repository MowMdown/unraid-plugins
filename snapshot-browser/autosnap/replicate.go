package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A replication: sends the autosnaps of a subvolume or dataset that came after
// the newest snapshot both ends have (the base), oldest first, each as the changes
// since the one before. On the target each keeps its name, as btrfs and zfs
// receive it. With none newer it first takes one. Other snapshots are not sent, as
// the next autosnap has their changes, but for one that is picked.

// replication is one to do. The target is another pool here (here, below) or
// one on a remote server (there, in remote.go).
type replication struct {
	from  Pool
	rel   string
	to    target
	every string                           // the period of an autosnap it takes
	want  string                           // the snapshot picked to be sent, if any
	say   func(format string, args ...any) // the task window or the log
	did   func(snap string)                // told of each one sent, if set

	// The newest snapshot both have: its names here and there, "" without one.
	base, there string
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
	// newestGone is asked for zfs, which only takes changes on top of its newest
	// snapshot, when that one isn't here any more: an error, or nil when the target
	// can put a full copy in the place of the one it has.
	newestGone(r *replication, newest string) error
	free() int64 // bytes, 0 when not known
	// receive runs send, which is snap as the changes since the base (or all of
	// it), and either has the whole copy then or nothing of it.
	receive(r *replication, send []string, snap string) error
}

// known is a snapshot by what a copy of it is known by, not its name: the zfs
// guid, or on btrfs the uuid and, for one received, the received_uuid, which btrfs
// sets at the very end.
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
		if !shared && past && (strings.HasPrefix(h.name, "autosnap_") || h.name == r.want) {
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
		if slices.ContainsFunc(theirs, func(t known) bool { return t.name == snap }) {
			return nil, fmt.Errorf("%s already has a different snapshot named %s (not a copy of this one). Rename or delete one of them", r.to.name(), snap)
		}
	}
	for _, snap := range send {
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
		r.base, r.there, sent = snap, snap, append(sent, snap)
		if r.did != nil {
			r.did(snap)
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
	return isDir(r.place())
}

// isGone says whether a snapshot is gone from the source since it was picked:
// autosnap prunes while a long send goes on, also what still waits to be sent, and
// on btrfs a hold renames it. That one is passed over, as the next one's changes
// cover it; only the one picked to be sent has to be there. A source that can't be
// read at all doesn't count.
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

// now is where a btrfs snapshot is now. Hold and Release rename it (btrfs.go),
// also the one the next send builds on during a long send.
func (r *replication) now(snap string) string {
	for _, name := range []string{snap, heldName(snap), ownName(snap)} {
		if exists(r.at(name)) {
			return r.at(name)
		}
	}
	return r.at(snap)
}

// take takes an autosnap now, to be sent.
func (r *replication) take() error {
	name := autosnapName(time.Now(), r.every, r.from.FS)
	var err error
	if r.from.FS == "btrfs" {
		err = r.from.snapshot(r.rel, name, true)
	} else {
		_, err = run("zfs", "snapshot", r.at(name))
	}
	if err != nil {
		return fmt.Errorf("snapshot %s: %w", r.at(name), err)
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

// here is a pool of this server as the target of a replication:
//
//	zfs    <pool>/<rel>@<snapshot>, unmounted, read-only and tagged
//	       snapshot-browser:from=<source>
//	btrfs  .snapshots/<rel>/<snapshot>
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
	if !isDataset(h.dataset(r.rel)) {
		return nil, nil
	}
	theirs, err := h.knownOf(r.rel)
	if err == nil && len(theirs) == 0 {
		err = h.newestGone(r, "")
	}
	return theirs, err
}

func (h *here) close() {
	if h.lock != nil {
		_ = h.lock.Close()
	}
}

func (h *here) newestGone(r *replication, newest string) error {
	if r.base == "" {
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
	r.say("  received %s on %s", snap, h.ID)
	return nil
}
