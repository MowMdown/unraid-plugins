package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// serve <server>: the receiving end of replication from a remote server. sshd runs
// it, and only it, for that server's key (AcceptFrom.authLine). What the sender
// asked for is in SSH_ORIGINAL_COMMAND, each argument URL-encoded, and nothing else
// runs:
//
//	info                                          who we are, the pools offered
//	list      <pool> <rel>                        the received snapshots of one, with ids
//	recv      <pool> <rel> <snap> <fs> <parent|-> <from> [aside]  receive a send
//	                                              stream (stdin). aside: zfs, a full
//	                                              copy to take the old one's place
//	commit    <pool> <rel> <snap> <size> <sha256> keep it, if it all arrived
//	get       <pool> <rel> <snap> [<parent>]      send one back (stdout)
//	delete    <pool> <rel> <snap>                 prune one, never the newest
//	inventory [refresh|prune|restore]             every copy this server sent here (and
//	                                              what for, for the syslog)
//
// <pool> is one of those picked for that server (Remote > Accept from). Copies land
// under the sender's name, apart from this server's own shares and snapshots, and
// show and restore like any received copy:
//
//	btrfs  .snapshots/<server>/<rel>/<snap>
//	zfs    <pool>/<server>/<rel>@<snap>, read-only and unmounted; <pool>/<server> is
//	       made with canmount=off, so no folder or share shows up
//
// <rel> in requests is the sender's own: <server>/ is added here. Each is tagged with
// where it came from, <server>:<its pool>/<rel>: the zfs property
// snapshot-browser:from, or .snapshot-browser-from in the btrfs folder.
//
// Both servers can be a version apart, so these requests and their answers only
// change together with protocol.
type server struct {
	peer  string
	acc   *AcceptFrom
	pools []Pool

	Pool      // the one this request is for
	rel, snap string
	staged    bool // zfs: the copy worked on is at stage()
}

func serve(peer, request string) error {
	s := &server{peer: peer, pools: mountedPools()}
	if s.acc = loadRemotes().acceptFrom(peer); s.acc == nil || !s.acc.Enabled || !serverNameRe.MatchString(peer) {
		return errors.New("this server is not accepting copies from you")
	}
	if unraid.Stopping() {
		return errors.New("the array is stopping here; try again later")
	}
	args := []string{}
	for _, word := range strings.Fields(request) {
		a, err := url.PathUnescape(word)
		if err != nil {
			return errors.New("bad request")
		}
		args = append(args, a)
	}
	next := func() string {
		if len(args) == 0 {
			return ""
		}
		a := args[0]
		args = args[1:]
		return a
	}
	verb := next()
	switch verb {
	case "info":
		s.note("check connection and pools")
		return answer(s.info())
	case "inventory":
		why := map[string]string{"refresh": "refresh snapshots", "prune": "check snapshots before pruning there",
			"restore": "list snapshots to restore"}[next()]
		if why == "" {
			why = "list snapshots"
		}
		s.note(why)
		all, err := s.inventory()
		if err != nil {
			return err
		}
		return answer(all)
	}
	// Everything else names the pool first, then the copy.
	if err := s.usePool(next()); err != nil {
		return err
	}
	var err error
	if s.rel, err = s.relArg(next()); err != nil {
		return err
	}
	if verb == "list" {
		s.note("compare snapshots of " + s.rel + " on " + s.ID)
		have, err := s.mine()
		if err != nil {
			return err
		}
		return answer(object{"fs": s.FS, "snaps": have.names(), "ids": have})
	}
	if s.snap, err = snapArg(next()); err != nil {
		return err
	}
	// A commit is the end of a recv, so not said.
	if says := map[string]string{"recv": "receive %s on %s", "get": "send back %s from %s", "delete": "prune %s on %s"}[verb]; says != "" {
		s.note(fmt.Sprintf(says, s.rel+"@"+s.snap, s.ID))
	}
	switch verb {
	case "recv":
		return s.receive(next(), next(), next(), next())
	case "commit":
		return s.commit(next() + " " + strings.ToLower(next()))
	case "get":
		return s.sendBack(next())
	case "delete":
		return s.prune()
	}
	return errors.New("unknown request")
}

func answer(v any) error {
	e := json.NewEncoder(os.Stdout)
	e.SetEscapeHTML(false)
	return e.Encode(v)
}

// note says in the syslog here what the sender asked for, in plain words.
func (s *server) note(what string) { syslog("%s: %s", s.peer, what) }

// usePool picks one of the pools offered to the sender. Only one mounted right now:
// with it missing its folder would be in RAM.
func (s *server) usePool(id string) error {
	if !slices.Contains(s.acc.Pools, id) {
		return fmt.Errorf("%s is not offered to you here", id)
	}
	p, ok := findPool(s.pools, id)
	if !ok {
		return fmt.Errorf("%s is not mounted here right now", id)
	}
	s.Pool = p
	return nil
}

var snapRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:+-]*$`)

func (s *server) relArg(rel string) (string, error) {
	// zfs names take no spaces.
	if !relRe.MatchString(rel) || s.FS == "zfs" && strings.Contains(rel, " ") {
		return "", errors.New("bad name")
	}
	return rel, nil
}

func snapArg(snap string) (string, error) {
	if !snapRe.MatchString(snap) || len(snap) > 200 {
		return "", errors.New("bad snapshot name")
	}
	return snap, nil
}

// ---- What is here ----

func (s *server) ds() string  { return s.Root + "/" + s.peer + "/" + s.rel }
func (s *server) dir() string { return snapPath(s.top(), s.peer+"/"+s.rel) }

// mark is the file beside a btrfs copy until it is committed. It holds its
// "<size> <sha256>" once it has all been received.
func (s *server) mark() string { return markOf(s.dir() + "/" + s.snap) }

// stage is where a zfs full copy that will take rel's place is received: a name no
// sender can ask for, and not a copy of anything until its commit.
func (s *server) stage() string { return path.Dir(s.ds()) + "/." + path.Base(s.ds()) + ".receiving" }

// received are the finished copies of one, oldest first. In JSON: snapshot => id.
type received []known

func (r received) MarshalJSON() ([]byte, error) {
	return inOrder(r, func(k known) (string, any) { return k.name, k.ids[0] })
}

func (r received) names() []string {
	names := []string{}
	for _, k := range r {
		names = append(names, k.name)
	}
	return names
}

func (r received) has(snap string) bool {
	return slices.ContainsFunc(r, func(k known) bool { return k.name == snap })
}

// received lists the sender's finished copies on the pool, by rel as it names them.
// On btrfs one is finished once read-only with a received_uuid (btrfs sets both at
// the very end) and no longer marked; on zfs once it has no
// snapshot-browser:pending. The id is that of the sender's snapshot it copies. A
// listing that fails is an error, not "none": the sender prunes by what is here.
func (s *server) received() (map[string]received, error) {
	copies := map[string]received{}
	if s.FS == "zfs" {
		from := s.Root + "/" + s.peer
		if !isDataset(from) {
			return copies, nil
		}
		out, err := run("zfs", "list", "-H", "-p", "-o", "name,guid,snapshot-browser:pending", "-t", "snapshot", "-s", "createtxg", "-r", from)
		for _, l := range lines(out) {
			f := append(strings.Split(l, "\t"), "", "")
			ds, snap, _ := strings.Cut(f[0], "@")
			if rel, ok := strings.CutPrefix(ds, from+"/"); ok && f[2] == "-" {
				copies[rel] = append(copies[rel], known{snap, []string{f[1]}})
			}
		}
		return copies, err
	}
	all, err := s.subvols("-R", "-r")
	for _, sv := range all {
		of, snap, _ := sv.split()
		if rel, ok := strings.CutPrefix(of, s.peer+"/"); ok && sv.received != "" && !exists(markOf(s.top()+"/"+sv.path)) {
			copies[rel] = append(copies[rel], known{snap, []string{sv.received}})
		}
	}
	return copies, err
}

// from is the tag on the copies of rel here, "" when there is none.
func (s *server) from(rel string) string {
	if s.FS == "btrfs" {
		return s.Pool.from(s.peer + "/" + rel)
	}
	tag, _ := zfsGet(s.Root+"/"+s.peer+"/"+rel, "snapshot-browser:from")
	return tag
}

// mine lists the finished copies of rel, if they are the sender's; none when rel
// here is something else (a share of this server, or another's copies), so the
// sender never builds on, fetches or prunes what is not its own.
func (s *server) mine() (received, error) {
	if !strings.HasPrefix(s.from(s.rel), s.peer+":") {
		return received{}, nil
	}
	copies, err := s.received()
	return append(received{}, copies[s.rel]...), err
}

// sentHere is mine, for requests that make no sense for anything else.
func (s *server) sentHere() (received, error) {
	if !strings.HasPrefix(s.from(s.rel), s.peer+":") {
		return nil, fmt.Errorf("%s here did not come from you", s.rel)
	}
	return s.mine()
}

// inUse says whether rel here holds something with no tag: a share of this server
// that happens to be named <server>/<rel>, snapshots of it, or copies from one of
// its own pools. Folders that lead to copies of what is inside rel don't count, nor
// does a copy that was cut off.
func (s *server) inUse() bool {
	if s.FS == "zfs" {
		return isDataset(s.ds())
	}
	if exists(s.top() + "/" + s.peer + "/" + s.rel) {
		return true
	}
	entries, _ := os.ReadDir(s.dir())
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		copy := s.dir() + "/" + e.Name()
		return e.Name()[0] != '.' && isSubvolume(copy) && !exists(markOf(copy))
	})
}

// uncommitted lists the copies of rel that arrived but were never committed, as the
// sender was cut off before it could.
func (s *server) uncommitted() []string {
	snaps := []string{}
	if s.FS == "zfs" {
		out, _ := run("zfs", "list", "-H", "-o", "name,snapshot-browser:pending", "-t", "snapshot", "-d", "1", s.ds())
		for _, l := range lines(out) {
			name, pending, _ := strings.Cut(l, "\t")
			if _, snap, _ := strings.Cut(name, "@"); pending != "-" {
				snaps = append(snaps, snap)
			}
		}
		return snaps
	}
	entries, _ := os.ReadDir(s.dir())
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".receiving")
		if st, err := e.Info(); ok && err == nil && name[0] == '.' && st.Size() > 0 {
			snaps = append(snaps, name[1:])
		}
	}
	return snaps
}

// drop takes away one copy (and a btrfs one's mark).
func (s *server) drop(snap string) {
	switch {
	case s.staged:
		s.dropStage()
	case s.FS == "zfs":
		// A dataset made by this receive goes whole; otherwise the snapshot.
		out, _ := run("zfs", "list", "-H", "-o", "name", "-t", "snapshot", "-d", "1", s.ds())
		if strings.TrimSpace(out) == s.ds()+"@"+snap {
			_, _ = run("zfs", "destroy", "-r", s.ds())
		} else {
			_, _ = run("zfs", "destroy", s.ds()+"@"+snap)
		}
	default:
		dropBtrfs(s.dir() + "/" + snap)
	}
}

func (s *server) dropStage() {
	if isDataset(s.stage()) {
		_, _ = run("zfs", "destroy", "-r", s.stage())
	}
}

// ---- Requests ----

func (s *server) info() any {
	host, _ := os.Hostname()
	offered := object{}
	for _, id := range s.acc.Pools {
		if p, ok := findPool(s.pools, id); ok {
			offered[id] = object{"fs": p.FS, "free": freeSpace(p.top())}
		}
	}
	return object{"protocol": protocol, "you": s.peer, "host": host, "pools": offered}
}

// inventory is what the sender has here, pool by pool. missing: pools offered but
// not mounted now, so their copies are unknown.
func (s *server) inventory() (any, error) {
	type copy struct {
		rel, From string
		snaps     received
	}
	all, missing := object{}, []string{}
	for _, id := range s.acc.Pools {
		if s.usePool(id) != nil {
			missing = append(missing, id)
			continue
		}
		have, err := s.received()
		if err != nil {
			return nil, err
		}
		copies := []copy{}
		for rel, snaps := range have {
			if from, ok := strings.CutPrefix(s.from(rel), s.peer+":"); ok {
				copies = append(copies, copy{rel, from, snaps})
			}
		}
		sort.Slice(copies, func(i, j int) bool { return natural(copies[i].rel, copies[j].rel) < 0 })
		if len(copies) == 0 {
			continue
		}
		list, err := inOrder(copies, func(c copy) (string, any) {
			return c.rel, object{"from": c.From, "snaps": c.snaps.names(), "ids": c.snaps}
		})
		if err != nil {
			return nil, err
		}
		all[id] = object{"fs": s.FS, "copies": json.RawMessage(list)}
	}
	return object{"protocol": protocol, "pools": all, "missing": missing}, nil
}

// receive takes a copy in while its sha256 is worked out. It counts only after a
// commit with the same size and sha256 from the sender: a cut connection can look
// like a normal end of input here.
func (s *server) receive(kind, parent, from, aside string) error {
	if kind != s.FS {
		return fmt.Errorf("%s here is %s; a %s copy cannot go there", s.ID, s.FS, kind)
	}
	var err error
	if parent == "-" {
		parent = ""
	} else if parent, err = snapArg(parent); err != nil {
		return err
	}
	if from, err = s.relArg(from); err != nil {
		return err
	}
	from = s.peer + ":" + from
	// Only into a rel that holds this very source's copies, or nothing yet: never
	// next to a share of this server's own, which would make these copies its
	// snapshots, nor among another source's copies.
	tag := s.from(s.rel)
	if tag != "" && tag != "-" && tag != from {
		return fmt.Errorf("%s on %s here holds copies of something else; send it to another pool there, or remove them on this server", s.rel, s.ID)
	}
	if (tag == "" || tag == "-") && s.inUse() {
		return fmt.Errorf("%s on %s here is in use by this server (a share or its snapshots); send it to another pool there", s.rel, s.ID)
	}
	// A copy left uncommitted by an earlier try that was cut off: the sender never
	// builds on one, and runs one replication of a rel at a time, so it goes.
	for _, snap := range s.uncommitted() {
		s.drop(snap)
	}
	if s.FS == "zfs" {
		s.dropStage()
	}
	copies, err := s.received()
	if err != nil {
		return err
	}
	have, replaces := copies[s.rel], s.FS == "zfs" && parent == "" && aside == "aside"
	if have.has(s.snap) && !replaces {
		return fmt.Errorf("%s@%s is already here", s.rel, s.snap)
	}
	if parent != "" && !have.has(parent) {
		return fmt.Errorf("%s@%s is not here, so changes since it cannot be received", s.rel, parent)
	}
	var argv []string
	if s.FS == "zfs" {
		argv, err = s.zfsReceive(parent, replaces)
	} else {
		cleanIncomplete(s.top())
		// Held until this ends.
		var lock *os.File
		if lock, err = receiving(); err == nil {
			defer lock.Close()
			argv, err = s.btrfsReceive()
		}
	}
	if err != nil {
		return err
	}
	got, err := takeIn(argv)
	if err != nil {
		s.drop(s.snap)
		if unraid.Stopping() {
			return errors.New("its array is stopping")
		}
		return fmt.Errorf("receiving %s@%s failed: %w", s.rel, s.snap, err)
	}
	// From here a hang-up doesn't take the copy away: it is out of use until the
	// commit, and the next receive drops it.
	if err := s.pend(fmt.Sprintf("%d %s", got.Size, got.SHA256), from); err != nil {
		return err
	}
	return answer(got)
}

// zfsReceive and btrfsReceive make ready for a receive and return its command.
func (s *server) zfsReceive(parent string, replaces bool) ([]string, error) {
	first := []string{"zfs", "recv", "-u", "-o", "canmount=noauto", "-o", "readonly=on"}
	switch {
	case isDataset(s.ds()) && parent != "":
		// Dropping an uncommitted copy takes its snapshot but not its changes, and zfs
		// only receives on top of an unchanged snapshot. While it is read-only nobody
		// else changed it.
		if ro, _ := zfsGet(s.ds(), "readonly"); ro == "on" {
			_, _ = run("zfs", "rollback", s.ds()+"@"+parent)
		}
		return []string{"zfs", "recv", "-u", s.ds() + "@" + s.snap}, nil
	case isDataset(s.ds()) && replaces:
		s.staged = true
		return append(first, s.stage()+"@"+s.snap), nil
	case isDataset(s.ds()):
		return nil, fmt.Errorf("%s already exists here; it can only take changes since a snapshot it has", s.ds())
	case parent != "":
		return nil, fmt.Errorf("%s is not here", s.ds())
	}
	if err := makeParents(s.Root, s.peer+"/"+s.rel); err != nil {
		return nil, err
	}
	return append(first, s.ds()+"@"+s.snap), nil
}

// makeParents makes the datasets above <root>/<rel> that aren't there, unmounted
// (canmount=off): a folder at the top of the pool would show up as a share, and a
// mounted one would cover a folder of that name.
func makeParents(root, rel string) error {
	parts := strings.Split(rel, "/")
	for _, part := range parts[:len(parts)-1] {
		root += "/" + part
		if !isDataset(root) {
			if _, err := run("zfs", "create", "-o", "canmount=off", root); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *server) btrfsReceive() ([]string, error) {
	if err := makeStore(s.top()); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.dir(), 0o755); err != nil {
		return nil, err
	}
	if copy := s.dir() + "/" + s.snap; exists(copy) {
		return nil, fmt.Errorf("%s already exists", copy)
	}
	return []string{"btrfs", "receive", "-q", s.dir()}, os.WriteFile(s.mark(), nil, 0o644)
}

// takeIn feeds the stream on stdin to a command. The sender gone (sshd hangs up) or
// the array stopping ends the command.
func takeIn(argv []string) (arrived, error) {
	cmd := long(argv...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return arrived{}, err
	}
	wait, err := begin(cmd)
	if err != nil {
		return arrived{}, err
	}
	type result struct {
		arrived
		err error
	}
	copied := make(chan result, 1)
	go func() {
		sum := sha256.New()
		n, err := io.CopyBuffer(io.MultiWriter(in, sum), os.Stdin, make([]byte, 1<<20))
		_ = in.Close()
		copied <- result{arrived{n, hex.EncodeToString(sum.Sum(nil))}, err}
	}()
	select {
	case got := <-copied:
		if err := wait(); err != nil {
			return got.arrived, err
		}
		if got.Size == 0 {
			return got.arrived, errors.New("nothing arrived")
		}
		return got.arrived, got.err
	case <-told.Done(): // a read that waits for the sender can't be broken off
		_ = wait()
		return arrived{}, errStopping
	}
}

// pend keeps a copy out of use until it is committed with sum, its
// "<size> <sha256>", and tags it with where it came from.
func (s *server) pend(sum, from string) error {
	if s.FS == "btrfs" {
		err := os.WriteFile(s.mark(), []byte(sum), 0o644)
		if err == nil {
			err = os.WriteFile(s.dir()+"/.snapshot-browser-from", []byte(from+"\n"), 0o644)
		}
		if err == nil {
			// On disk before the sender hears it arrived, see keep.
			err = syncBtrfs(s.top())
		}
		return err
	}
	ds := s.ds()
	if s.staged {
		ds = s.stage()
	}
	if _, err := run("zfs", "set", "snapshot-browser:pending="+sum, ds+"@"+s.snap); err != nil || s.staged {
		return err // one that takes the old copy's place is tagged by swap
	}
	_, err := run("zfs", "set", "snapshot-browser:from="+from, ds)
	return err
}

// commit keeps the copy if sum is what arrived.
func (s *server) commit(sum string) error {
	got := ""
	if s.FS == "zfs" {
		pending := func(ds string) string {
			v, _ := zfsGet(ds+"@"+s.snap, "snapshot-browser:pending")
			return strings.TrimPrefix(v, "-")
		}
		got = pending(s.stage())
		s.staged = got != ""
		if !s.staged {
			got = pending(s.ds())
		}
	} else {
		raw, _ := os.ReadFile(s.mark())
		got = strings.TrimSpace(string(raw))
	}
	// A copy already committed is not waiting: a repeated commit leaves it be.
	if got == "" {
		return fmt.Errorf("%s@%s is not waiting for a commit", s.rel, s.snap)
	}
	if got != sum {
		s.drop(s.snap)
		return errors.New("the copy did not arrive whole")
	}
	if s.staged {
		old, err := s.swap()
		if err != nil {
			return err
		}
		return answer(object{"ok": true, "aside": old})
	}
	var err error
	if s.FS == "zfs" {
		_, err = run("zfs", "inherit", "snapshot-browser:pending", s.ds()+"@"+s.snap)
	} else if err = os.Remove(s.mark()); err == nil {
		err = syncBtrfs(s.top())
	}
	if err != nil {
		return err
	}
	return answer(object{"ok": true})
}

// swap puts the full copy received at stage() in rel's place. The old copy is only
// renamed, to <rel>.old-<time>, with its snapshots. Copies of datasets inside rel
// stay where they were. Returns the old one's new name.
func (s *server) swap() (string, error) {
	tag := func(ds, from string) error {
		_, err := run("zfs", "set", "snapshot-browser:from="+from, ds)
		return err
	}
	from, suffix := s.from(s.rel), ".old-"+stamp()
	live, old := s.ds(), s.ds()+suffix
	// Its tag follows its name first, so it never passes for the new copy.
	if err := tag(live, from+suffix); err != nil {
		return "", err
	}
	_, err := run("zfs", "rename", live, old)
	if err == nil {
		_ = tag(s.stage(), from)
		if _, err = run("zfs", "rename", s.stage(), live); err != nil {
			_, _ = run("zfs", "rename", old, live)
		}
	}
	if err != nil {
		_ = tag(live, from)
		s.dropStage()
		return "", fmt.Errorf("cannot rename the old copy of %s, nothing changed: %w", s.rel, err)
	}
	if _, err := run("zfs", "inherit", "snapshot-browser:pending", live+"@"+s.snap); err != nil {
		return "", err
	}
	out, _ := run("zfs", "list", "-H", "-o", "name", "-d", "1", old)
	for _, ds := range lines(out) {
		if ds != old {
			_, _ = run("zfs", "rename", ds, live+"/"+path.Base(ds))
		}
	}
	return s.rel + suffix, nil
}

// sendBack sends a copy back, as the changes since parent when there is one.
func (s *server) sendBack(parent string) error {
	have, err := s.sentHere()
	if err != nil {
		return err
	}
	for _, snap := range []string{s.snap, parent} {
		if snap != "" && !have.has(snap) {
			return fmt.Errorf("no copy %s@%s here", s.rel, snap)
		}
	}
	// zfs: raw, so an encrypted copy goes back still encrypted.
	argv, at := []string{"zfs", "send", "-w"}, s.ds()+"@"
	if s.FS == "btrfs" {
		argv, at = []string{"btrfs", "send", "-q"}, s.dir()+"/"
		if parent != "" {
			argv = append(argv, "-p", at+parent)
		}
	} else if parent != "" {
		argv = append(argv, "-i", "@"+parent)
	}
	cmd := long(append(argv, at+s.snap)...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

// prune is by the sender's schedule. Never the newest copy, which the next send
// builds on.
func (s *server) prune() error {
	have, err := s.sentHere()
	if err != nil {
		return err
	}
	if !have.has(s.snap) {
		return answer(object{"ok": true, "gone": true})
	}
	if have[len(have)-1].name == s.snap {
		return fmt.Errorf("%s@%s is the newest copy here; it stays as the base for the next send", s.rel, s.snap)
	}
	if err := s.delete(s.peer+"/"+s.rel, s.snap); err != nil {
		return err
	}
	return answer(object{"ok": true})
}
