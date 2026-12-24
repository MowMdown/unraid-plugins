package main

import (
	"bufio"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// ======== History and restore ========

// The file browser: what is only in history, the versions of a file, downloading and
// restoring one.

// place is a file or folder of a pool, which may be gone: the subvolume or dataset it
// is in, and where in that.
type place struct {
	in    *Item
	inner string // "" for the subvolume or dataset itself, else with a / in front
}

func (p place) live() string { return string(p.in.Mnt) + p.inner }

var zfsDirRe = regexp.MustCompile(`/\.zfs(/|$)`)

// livePath resolves a path on the pool, outside snapshot folders, "" when it is no such path.
// What is gone is kept as given, below the nearest folder that is there.
func (p Pool) livePath(name string) string {
	if name == "" || strings.Contains(name, "\x00") {
		return ""
	}
	rest, real := "", ""
	for cur := name; ; {
		var err error
		if real, err = filepath.EvalSymlinks(cur); err == nil {
			break
		}
		base := path.Base(cur)
		if base == "." || base == ".." || base == "/" || cur == path.Dir(cur) {
			return ""
		}
		rest = "/" + base + rest
		cur = path.Dir(cur)
	}
	full := path.Clean(real + rest)
	if full != p.top() && !strings.HasPrefix(full, p.top()+"/") || zfsDirRe.MatchString(full) ||
		strings.HasPrefix(full+"/", p.top()+"/"+store+"/") {
		return ""
	}
	return full
}

// locate finds what a path is in: the deepest there is.
func (items Items) locate(name string) (place, bool) {
	var best *Item
	for _, it := range items {
		mnt := string(it.Mnt)
		if mnt != "" && (name == mnt || strings.HasPrefix(name, mnt+"/")) && (best == nil || len(mnt) > len(best.Mnt)) {
			best = it
		}
	}
	if best == nil {
		return place{}, false
	}
	return place{best, name[len(best.Mnt):]}, true
}

// source is a snapshot to restore from: one here, or a copy on another pool.
type source struct {
	key, name, pool string
	path            string
	taken           int64
}

// sources lists them for an item, newest first.
func (p Pool) sources(it *Item) []source {
	list := []source{}
	for _, s := range it.Snaps {
		// By when each was taken: a received copy is created when it arrives.
		list = append(list, source{s.Name, s.Name, p.ID, string(s.Path), s.Taken})
	}
	for _, c := range it.Away {
		list = append(list, source{c.key(), c.Name, c.Pool, string(c.Path), c.Created})
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].taken > list[j].taken })
	return list
}

// at is where inner is in the snapshot, "" when its folder is not really inside it (a symlink
// out). The file itself is not resolved, so a symlink is restored as one.
func (s source) at(inner string) string {
	if s.path == "" || inner == "" {
		return s.path
	}
	root, err := filepath.EvalSymlinks(s.path)
	if err != nil {
		return ""
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(s.path + inner))
	if err != nil || dir != root && !strings.HasPrefix(dir, strings.TrimSuffix(root, "/")+"/") {
		return ""
	}
	return s.path + inner
}

// fileInfo is what the pages show of a file.
type fileInfo struct {
	Type  string `json:"type"` // d for a folder, f for anything else
	Size  *int64 `json:"size"` // null for a folder
	MTime int64  `json:"mtime"`
}

func infoOf(name string) *fileInfo {
	var st syscall.Stat_t
	if name == "" || syscall.Lstat(name, &st) != nil {
		return nil
	}
	if st.Mode&syscall.S_IFMT == syscall.S_IFDIR {
		return &fileInfo{"d", nil, st.Mtim.Sec}
	}
	return &fileInfo{"f", &st.Size, st.Mtim.Sec}
}

func (i *fileInfo) isFolder() bool { return i.Type == "d" }

type goneFile struct {
	*fileInfo
	Name string `json:"name"`
	Snap string `json:"snap"`
	Path string `json:"path"`
}

// deletedIn lists what is in the newest 50 snapshots of a folder but not there any more, or all
// of it when the folder is gone. Newest first, so each name shows its latest copy.
func deletedIn(q *request) (any, error) {
	live, entries := q.pool.livePath(q.Get("path")), []goneFile{}
	nothing := object{"entries": entries, "gone": false}
	if live == "" {
		return nothing, nil
	}
	_, err := os.Stat(live)
	gone := err != nil
	at, found := q.items.locate(live)
	if !found || !gone && !isDir(live) {
		return nothing, nil
	}
	seen, from := map[string]bool{}, q.pool.sources(at.in)
	for _, s := range from[:min(50, len(from))] {
		dir := s.at(at.inner)
		if i := infoOf(dir); i == nil || !i.isFolder() {
			continue
		}
		files, _ := os.ReadDir(dir)
		for _, f := range files {
			name := f.Name()
			if seen[name] {
				continue
			}
			seen[name] = true
			if exists(live + "/" + name) {
				continue
			}
			if i := infoOf(dir + "/" + name); i != nil {
				entries = append(entries, goneFile{i, name, s.key, dir + "/" + name})
			}
		}
	}
	return object{"entries": entries, "gone": gone}, nil
}

// file finds the one a request is about. It may be gone.
func (q *request) file() (place, error) {
	kind, live := q.pool.kind(), q.pool.livePath(q.Get("path"))
	if live == "" {
		return place{}, errors.New("Not a path on this pool")
	}
	at, found := q.items.locate(live)
	if !found {
		return at, fmt.Errorf("Not inside a %s", kind)
	}
	if at.inner == "" {
		return at, fmt.Errorf("Use the %ss tab for a whole %s", strings.ToUpper(kind[:1])+kind[1:], kind)
	}
	return at, nil
}

type fileVersion struct {
	*fileInfo
	Snap    string `json:"snap"`
	Name    string `json:"name"`
	Pool    string `json:"pool"`
	Path    string `json:"path"`
	Created int64  `json:"created"`
	Same    bool   `json:"same"` // as it is now
	Was     string `json:"was"`  // where it was then, when it had another name
	Next    string `json:"next"` // where it went after this snapshot, when it was renamed then
}

func versions(q *request) (any, error) {
	at, err := q.file()
	if err != nil {
		return nil, err
	}
	now, list := infoOf(at.live()), []fileVersion{}
	found, late := q.trail(at)
	named := func(inner string) string {
		if inner == "" || inner == at.inner {
			return ""
		}
		return string(at.in.Mnt) + inner
	}
	for _, f := range found {
		v := fileVersion{Snap: f.key, Name: f.name, Pool: f.pool, Path: f.at(f.inner), Created: f.taken, Was: named(f.inner)}
		if v.fileInfo = infoOf(v.Path); v.fileInfo == nil {
			continue
		}
		if f.next != "" {
			v.Next = string(at.in.Mnt) + f.next
		}
		// Never said of a folder: its time doesn't change with what is deeper in it.
		v.Same = now != nil && !v.isFolder() && !now.isFolder() && *v.Size == *now.Size && v.MTime == now.MTime
		list = append(list, v)
	}
	return object{"path": at.live(), "current": now, "versions": list, "late": late}, nil
}

var dotsRe = regexp.MustCompile(`/\.{0,2}(/|$)`)

// version finds the one a request picked: the snapshot, the file in it, and that file.
func (q *request) version() (at place, from source, path string, i *fileInfo, err error) {
	if at, err = q.file(); err != nil {
		return
	}
	inner := at.inner
	// One from before it was renamed is at its old path in the snapshot.
	if was := q.Get("was"); was != "" {
		rest, ok := strings.CutPrefix(was, string(at.in.Mnt)+"/")
		if !ok || dotsRe.MatchString(was) || strings.Contains(was, "\x00") {
			err = errors.New("Bad path")
			return
		}
		inner = "/" + rest
	}
	for _, s := range q.pool.sources(at.in) {
		if s.key == q.Get("snap") {
			from, path = s, s.at(inner)
		}
	}
	if path == "" {
		err = errUnknownSnapshot
	} else if i = infoOf(path); i == nil {
		err = errors.New("Not in that snapshot")
	}
	return
}

// download says which file the page is to be sent.
func download(q *request) (any, error) {
	_, _, path, _, err := q.version()
	if err != nil {
		return nil, err
	}
	if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("Only files can be downloaded")
	}
	return object{"file": path}, nil
}

// restoreFile puts a version next to the original (mode copy) or in its place
// (replace), first after a snapshot of how it is now when that is asked for.
func restoreFile(q *request) (any, error) {
	at, from, src, i, err := q.version()
	if err != nil {
		return nil, err
	}
	live, copy := at.live(), q.Get("mode") == "copy"
	dest := live
	st, _ := os.Lstat(live)
	isFolder := st != nil && st.IsDir()
	switch {
	case copy:
		if dest = nextTo(live, q.pool.top(), i.isFolder()); exists(dest) {
			return nil, fmt.Errorf("%s already exists", path.Base(dest))
		}
	case q.Get("mode") != "replace":
		return nil, errors.New("Bad mode")
	case i.isFolder():
		if st != nil && !isDir(live) && st.Mode()&os.ModeSymlink == 0 {
			return nil, errors.New("A file is in the way")
		}
		for _, it := range q.items {
			if strings.HasPrefix(string(it.Mnt), live+"/") {
				return nil, fmt.Errorf("This folder holds another %s; restore inside it instead", q.pool.kind())
			}
		}
	case isFolder:
		return nil, errors.New("A folder is in the way")
	}
	if !q.task {
		q.Set("path", live)
		return q.asTask("path", "snap", "was", "mode", "first"), nil
	}

	// Before anything is replaced. When that fails, nothing is.
	if q.on("first") && !copy {
		name := "manual_" + stamp()
		if err := q.pool.snapshot(at.in.Rel, name, true); err != nil {
			return nil, err
		}
		q.say("Took snapshot %s of %s", name, q.called(at.in.Rel))
	}
	if copy {
		q.say("Copying %s", src)
	} else {
		q.say("Restoring %s", src)
	}
	if err := q.foldersAbove(at, from); err != nil {
		return nil, err
	}
	if i.isFolder() && isFolder && !copy {
		// A folder that is still there is made to match the snapshot exactly.
		err = q.stream("rsync", "-aHAX", "--delete", "--info=progress2", "--no-inc-recursive", src+"/", live+"/")
	} else {
		err = q.placeCopy(src, dest, !copy)
	}
	if err != nil {
		return nil, err
	}
	if copy {
		return message("Restored as %s", dest), nil
	}
	return message("Restored %s from %s", live, q.Get("snap")), nil
}

// stream runs a command whose output shows in the task window.
func (q *request) stream(argv ...string) error {
	cmd := long(argv...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stdout
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s failed", argv[0])
	}
	return nil
}

// foldersAbove makes the missing folders above a file as they were in the snapshot.
func (q *request) foldersAbove(at place, from source) error {
	missing := []string{}
	for dir := path.Dir(at.inner); dir != "/" && !isDir(string(at.in.Mnt)+dir); dir = path.Dir(dir) {
		missing = append([]string{dir}, missing...)
	}
	for _, dir := range missing {
		full := string(at.in.Mnt) + dir
		if os.Mkdir(full, 0o755) != nil {
			return fmt.Errorf("Cannot create %s", full)
		}
		if err := like(full, from.at(dir)); err != nil {
			return fmt.Errorf("Cannot set the owner and mode of %s: %w", full, err)
		}
		q.say("Created folder %s", full)
	}
	return nil
}

// placeCopy copies a file or folder into a new private folder beside where it goes, then
// moves it into place in one step.
func (q *request) placeCopy(src, dest string, replace bool) error {
	dir := staging(path.Dir(dest))
	if os.Mkdir(dir, 0o700) != nil {
		return errors.New("Cannot create a folder for the restored copy")
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := q.stream("cp", "-a", "-T", "--reflink=auto", src, dir+"/item"); err != nil {
		return err
	}
	if !replace && exists(dest) || os.Rename(dir+"/item", dest) != nil {
		return fmt.Errorf("Cannot move it into place at %s", dest)
	}
	return nil
}

// ======== Older names ========

// What a file or folder was called in older snapshots.

// renameTime is what looking for older names may take in all. After that a file is only found
// under the names known by then.
const renameTime = 10 * time.Second

type found struct {
	source
	inner string // its path in it
	next  string // its path in the snapshot after that, if it was renamed in between
}

// trail follows a file back through its snapshots, newest first. late: time ran out. Only where
// nothing is at the path itself is the name looked up that the file had before.
func (q *request) trail(at place) (list []found, late bool) {
	until := time.Now().Add(renameTime)
	now := at.inner // its path in the snapshot gone through last, a newer one
	// Where it was last found on each pool: a btrfs copy has inodes of its own.
	seen := map[string]string{}
	if infoOf(at.live()) != nil {
		seen[q.pool.ID] = at.live()
	}
	in := func(s source, name string) string {
		if file := s.at(name); infoOf(file) != nil {
			return file
		}
		return ""
	}
	for _, s := range q.pool.sources(at.in) {
		next := ""
		if in(s, now) == "" && seen[s.pool] != "" {
			old, inTime := "", true
			switch {
			case time.Now().After(until):
				inTime = false
			case q.pool.FS == "btrfs":
				old = btrfsName(seen[s.pool], s.path)
			default:
				old, inTime = zfsName(seen[s.pool], now, s.path, s.taken, until)
			}
			late = late || !inTime
			if old == "" || in(s, old) == "" {
				// Made after this snapshot, so it isn't in older ones either.
				now, seen = at.inner, map[string]string{}
			} else {
				next, now = now, old
			}
		}
		if file := in(s, now); file != "" {
			seen[s.pool] = file
		}
		if now != at.inner && in(s, at.inner) != "" {
			list = append(list, found{s, at.inner, ""})
		}
		if in(s, now) != "" {
			list = append(list, found{s, now, next})
		}
	}
	return list, late
}

// sameFile says whether two paths are the same file (or folder) at two times. A new file
// can get the inode number of one that is gone, but not when it was made.
func sameFile(a, b string) bool {
	out, err := run("stat", "-c", "%i %w", a, b)
	l := lines(out)
	return err == nil && len(l) == 2 && l[0] == l[1]
}

func inodeOf(file string) string {
	var st syscall.Stat_t
	_ = syscall.Lstat(file, &st)
	return strconv.FormatUint(st.Ino, 10)
}

// btrfsName is the path, in the snapshot at root, of what is now at file. A file keeps
// its inode in every snapshot of its subvolume, and btrfs finds the name.
func btrfsName(file, root string) string {
	out, err := run("btrfs", "inspect-internal", "inode-resolve", inodeOf(file), root)
	if err != nil {
		return ""
	}
	// One line for each hard link, but a name can hold line ends too.
	for _, name := range strings.Split("\n"+strings.TrimSuffix(out, "\n"), "\n"+root+"/")[1:] {
		if sameFile(file, root+"/"+name) {
			return "/" + name
		}
	}
	return ""
}

// zfsName is the same for a dataset, by listing its folder and then all of them: zfs can't look
// up a name, and zfs diff takes far longer. inTime: it was not cut off.
func zfsName(file, name, root string, taken int64, until time.Time) (old string, inTime bool) {
	out, _ := run("stat", "-c", "%W", file)
	if made, _ := strconv.ParseInt(strings.TrimSpace(out), 10, 64); made > taken {
		return "", true
	}
	if old := zfsNear(file, name, root, until); old != "" {
		return old, true
	}
	return findFile(file, root, until)
}

// zfsNear looks in the folder it is in, under the name that folder had: enough unless
// something was moved to another folder.
func zfsNear(file, name, root string, until time.Time) string {
	dir := path.Dir(name)
	if dir != "/" && !sameFile(path.Dir(file), root+dir) {
		if dir = zfsNear(path.Dir(file), dir, root, until); dir == "" {
			return ""
		}
	}
	old, _ := findFile(file, strings.TrimSuffix(root+dir, "/"), until, "-maxdepth", "1")
	if old == "" {
		return ""
	}
	return strings.TrimSuffix(dir, "/") + old
}

// findFile is where a file is under the folder in. Only folders are read, not the files
// in them.
func findFile(file, in string, until time.Time, depth ...string) (old string, inTime bool) {
	ctx, cancel := context.WithDeadline(context.Background(), until)
	defer cancel()
	argv := append([]string{in, "-mindepth", "1"}, depth...)
	out, _ := output(exec.CommandContext(ctx, "find", append(argv, "-xdev", "-inum", inodeOf(file), "-print", "-quit")...))
	if ctx.Err() != nil {
		return "", false
	}
	if old = strings.TrimSuffix(out, "\n"); old == "" || !sameFile(file, old) {
		return "", true
	}
	return strings.TrimPrefix(old, in), true
}

// ======== Diff ========

// The Diff tab: what changed in a subvolume or dataset between two of its snapshots, or
// since one (to is "", the live data). Only reads.

type diffAnswer struct {
	A       string     `json:"a"`
	B       string     `json:"b"`
	Live    nullable   `json:"live"`
	Total   int        `json:"total"`
	Changes []diffLine `json:"changes"`
}

type diffLine struct {
	Path string   `json:"p"`
	Kind string   `json:"s"` // A, M, D or R
	Old  nullable `json:"o"`
	Type string   `json:"t"`
	Size *int64   `json:"z"`
	Time *int64   `json:"m"`
}

const maxChanges = 20000 // that a page lists

func diff(q *request) (any, error) {
	from, to := q.Get("from"), q.Get("to")
	if q.item == nil {
		return nil, errors.New("No such " + q.pool.kind())
	}
	old, now := q.item.Snaps.get(from), q.item.Snaps.get(to)
	switch {
	case old == nil || now == nil && to != "":
		return nil, errUnknownSnapshot
	case from == to:
		return nil, errors.New("Pick two different snapshots")
	}
	if unraid.Stopping() {
		return nil, errArrayStopping
	}
	d := &differ{a: string(old.Path), b: string(q.item.Mnt), changes: map[string]change{}, gone: map[string]bool{}}
	if now != nil {
		d.b = string(now.Path)
	}
	if d.a == "" || d.b == "" {
		return nil, errors.New("Not mounted, so its files cannot be compared")
	}
	// Snapshots do not change: a pair is worked out once and kept in RAM.
	frozen, cache := now != nil && old.RO && now.RO, ""
	if frozen {
		id := md5.Sum([]byte(fmt.Sprint(d.a, "\n", d.b, "\n", old.Created, old.IDs, now.Created, now.IDs)))
		cache = unraid.Run("diff") + "/" + hex.EncodeToString(id[:]) + ".json"
		if raw, err := os.ReadFile(cache); err == nil && json.Valid(raw) {
			return json.RawMessage(raw), nil
		}
	}
	var err error
	switch {
	case q.pool.FS == "zfs":
		ds := q.pool.dataset(q.rel)
		until := ds
		if now != nil {
			until += "@" + to
		}
		err = d.zfs(ds+"@"+from, until, string(q.item.Mnt))
	case frozen:
		err = d.btrfs()
	default:
		err = d.rsync()
	}
	if err != nil {
		return nil, err
	}
	answer := d.answer(q.item.Mnt)
	if frozen {
		keepAnswer(cache, answer)
	}
	return answer, nil
}

// keepAnswer moves it into place whole, so another tab never reads half of it. The last 20
// stay.
func keepAnswer(cache string, a diffAnswer) {
	dir := filepath.Dir(cache)
	raw, err := json.Marshal(a)
	if err != nil || os.MkdirAll(dir, 0o700) != nil {
		return
	}
	tmp := dir + "/" + strconv.Itoa(os.Getpid())
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, cache)
	}
	files, _ := filepath.Glob(dir + "/*.json")
	made := map[string]int64{}
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			made[f] = st.ModTime().UnixNano()
		}
	}
	sort.Slice(files, func(i, j int) bool { return made[files[i]] > made[files[j]] })
	for _, f := range files[min(20, len(files)):] {
		_ = os.Remove(f)
	}
}

// change is what happened to a path: Added, Modified, Deleted or Renamed.
type change struct {
	kind byte
	old  string // R: its old path
}

// differ works out the changes from a to b, two folders. Paths are inside them.
type differ struct {
	a, b    string
	changes map[string]change
	gone    map[string]bool // what went, by its old path
}

func (d *differ) answer(live nullable) diffAnswer {
	d.merge()
	delete(d.changes, "")
	paths := []string{}
	for p := range d.changes {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	answer := diffAnswer{d.a, d.b, live, len(paths), []diffLine{}}
	for _, p := range paths[:min(maxChanges, len(paths))] {
		c := d.changes[p]
		line := diffLine{Path: p, Kind: string(c.kind), Old: nullable(c.old), Type: "f"}
		// Size and date from the newer side, or the older one for what is gone.
		in := d.b
		if c.kind == 'D' {
			in = d.a
		}
		if i := infoOf(in + "/" + p); i != nil {
			line.Type, line.Size, line.Time = i.Type, i.Size, &i.MTime
		}
		// Inside a renamed folder: its old path, to restore the older version.
		if was, _ := d.origin(p); c.kind == 'M' && was != p {
			line.Old = nullable(was)
		}
		answer.Changes = append(answer.Changes, line)
	}
	return answer
}

// merge puts in what is gone, by its old path, with the rest, by its new one. A path in
// both was replaced: modified, unless it is the same.
func (d *differ) merge() {
	for p := range d.gone {
		c, there := d.changes[p]
		switch {
		case !there:
			d.changes[p] = change{kind: 'D'}
		case c.kind == 'A' && looksSame(d.a+"/"+p, d.b+"/"+p):
			delete(d.changes, p)
		case c.kind == 'A':
			d.changes[p] = change{kind: 'M'}
		}
	}
	d.gone = nil
}

// looksSame: type, mode, owner, size and date all match (a folder's size and date follow
// its entries, so those do not count).
func looksSame(a, b string) bool {
	var x, y syscall.Stat_t
	if syscall.Lstat(a, &x) != nil || syscall.Lstat(b, &y) != nil || x.Mode != y.Mode || x.Uid != y.Uid || x.Gid != y.Gid {
		return false
	}
	return x.Mode&syscall.S_IFMT == syscall.S_IFDIR || x.Size == y.Size && x.Mtim.Sec == y.Mtim.Sec
}

// origin gives the old path of one: it, or a folder above it, may be renamed, or new:
// then there is none.
func (d *differ) origin(p string) (old string, was bool) {
	for x, rest := p, ""; x != ""; {
		switch c := d.changes[x]; c.kind {
		case 'A':
			return "", false
		case 'R':
			return c.old + rest, true
		}
		i := strings.LastIndex(x, "/")
		rest = "/" + x[i+1:] + rest
		x = x[:max(i, 0)]
	}
	return p, true
}

var zfsOctalRe = regexp.MustCompile(`\\0[0-7]{3}`)

// zfs reads zfs diff -FH: "<M|+|-|R>\t<type>\t<path>[\t<new path>]", odd bytes as \0ooo.
func (d *differ) zfs(from, to, mnt string) error {
	out, err := output(long("zfs", "diff", "-FH", from, to))
	if err != nil {
		return err
	}
	in := func(p string) string {
		p = zfsOctalRe.ReplaceAllStringFunc(p, func(s string) string { return unescape(`\` + s[2:]) })
		return strings.TrimLeft(strings.TrimPrefix(p, strings.TrimSuffix(mnt, "/")), "/")
	}
	for _, l := range lines(out) {
		f := strings.Split(l, "\t")
		// A folder is "modified" when an entry in it came or went: left out.
		if len(f) < 3 || f[0] == "M" && f[1] == "/" {
			continue
		}
		switch f[0] {
		case "R":
			d.changes[in(f[len(f)-1])] = change{'R', in(f[2])}
		case "-":
			d.gone[in(f[2])] = true
		case "+":
			d.changes[in(f[2])] = change{kind: 'A'}
		default:
			d.changes[in(f[2])] = change{kind: 'M'}
		}
	}
	// zfs also lists files that were only touched (a chown to the same owner).
	for p, c := range d.changes {
		if old, _ := d.origin(p); c.kind == 'M' && looksSame(d.a+"/"+old, d.b+"/"+p) {
			delete(d.changes, p)
		}
	}
	return nil
}

// btrfs lists the changes by btrfs send --no-data. Its commands run in order, through temporary
// names, so changes has each entry under the name it has at that point.
func (d *differ) btrfs() error {
	send, dump := long("btrfs", "send", "-q", "--no-data", "-p", d.a, d.b), long("btrfs", "receive", "--dump")
	stream, err := send.StdoutPipe()
	if err != nil {
		return err
	}
	in, err := dump.StdinPipe()
	if err != nil {
		return err
	}
	out, err := dump.StdoutPipe()
	if err != nil {
		return err
	}
	dumped, err := begin(dump)
	if err != nil {
		return err
	}
	sent, err := begin(send)
	if err != nil {
		_ = in.Close()
		_ = dumped()
		return err
	}
	done := make(chan error)
	go func() {
		// receive leaves at the end mark; the rest is read too, or send breaks.
		_, _ = io.Copy(in, stream)
		_ = in.Close()
		_, _ = io.Copy(io.Discard, stream)
		done <- sent()
	}()
	r := bufio.NewReader(out)
	for {
		line, err := r.ReadString('\n')
		if words := dumpWords(strings.TrimSuffix(line, "\n")); len(words) > 1 {
			d.command(words)
		}
		if err != nil {
			break
		}
	}
	err = <-done
	if e := dumped(); err == nil {
		err = e
	}
	// Moved away and back.
	for p, c := range d.changes {
		if c.kind == 'R' && c.old == p {
			delete(d.changes, p)
		}
	}
	return err
}

func (d *differ) command(words []string) {
	root := "./" + filepath.Base(d.b)
	in := func(p string) string {
		if p == root {
			return ""
		}
		return strings.TrimPrefix(p, root+"/")
	}
	p := in(words[1])
	switch words[0] {
	case "mkfile", "mkdir", "mknod", "mkfifo", "mksock", "symlink", "link":
		d.changes[p] = change{kind: 'A'}
	case "rename":
		for _, w := range words[2:] {
			if to, ok := strings.CutPrefix(w, "dest="); ok {
				d.moved(p, in(to))
				return
			}
		}
	case "unlink", "rmdir":
		old, was := d.origin(p)
		delete(d.changes, p)
		if was {
			d.gone[old] = true
		}
	case "write", "update_extent", "clone", "truncate", "chmod", "chown", "fallocate":
		if _, there := d.changes[p]; !there {
			d.changes[p] = change{kind: 'M'}
		}
	}
}

func (d *differ) moved(p, to string) {
	old, was := d.origin(p)
	delete(d.changes, p)
	inside := map[string]change{}
	for x, c := range d.changes {
		if rest, ok := strings.CutPrefix(x, p+"/"); ok {
			inside[to+"/"+rest] = c
			delete(d.changes, x)
		}
	}
	for x, c := range inside {
		d.changes[x] = c
	}
	if was {
		d.changes[to] = change{'R', old}
	} else {
		d.changes[to] = change{kind: 'A'}
	}
}

var (
	wordRe   = regexp.MustCompile(`(?s)(?:\\.|[^\s\\])+`)
	escapeRe = regexp.MustCompile(`(?s)\\([0-7]{3}|.)`)
	escapes  = map[string]string{"a": "\a", "b": "\b", "e": "\x1b", "f": "\f", "n": "\n", "r": "\r", "t": "\t", "v": "\v"}
)

// dumpWords splits a line of btrfs receive --dump at its spaces; in a path they (and other
// odd bytes) are escaped with a backslash.
func dumpWords(line string) []string {
	words := wordRe.FindAllString(line, -1)
	for i, w := range words {
		words[i] = escapeRe.ReplaceAllStringFunc(w, func(s string) string {
			if len(s) == 4 {
				return unescape(s)
			}
			if c, ok := escapes[s[1:]]; ok {
				return c
			}
			return s[1:]
		})
	}
	return words
}

// rsync: live data (or a writable snapshot) cannot be sent, so a dry run of rsync compares
// every file's size, date and owner. It changes nothing.
func (d *differ) rsync() error {
	cmd := long("rsync", "-anx8", "--delete", "--out-format=%i %n", d.b+"/", d.a+"/")
	out, err := output(cmd)
	if err != nil && cmd.ProcessState.ExitCode() != 24 { // 24: a file went away meanwhile
		return err
	}
	for _, l := range lines(out) {
		if p, ok := strings.CutPrefix(l, "*deleting"); ok {
			d.changes[strings.TrimSuffix(strings.TrimLeft(p, " "), "/")] = change{kind: 'D'}
			continue
		}
		if len(l) < 13 {
			continue
		}
		how, p := l[:11], strings.TrimSuffix(l[12:], "/")
		switch {
		case p == ".":
		case strings.Contains(how, "+++"):
			d.changes[p] = change{kind: 'A'}
		// A folder's date changes with its entries: only its owner or mode counts.
		case how[1] != 'd' || strings.ContainsAny(how[2:], "pog"):
			d.changes[p] = change{kind: 'M'}
		}
	}
	return nil
}
