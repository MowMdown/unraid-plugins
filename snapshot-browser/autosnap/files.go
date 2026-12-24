package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
)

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

// livePath resolves a path on the pool, outside snapshot folders. It, and folders above
// it, may be gone: the nearest one there is resolved, the rest kept. "" when it is no
// such path.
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

// at is where inner is in the snapshot, "" when that can't be. A folder in a snapshot can
// be a symlink to somewhere else: the folder holding the file must really be inside the
// snapshot. The file itself is left unresolved, so a symlink is still restored as one.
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

// deletedIn lists what is in a snapshot of a folder but not there any more, or all of it
// when the folder itself is gone. The newest 50 snapshots, newest first, so each name
// shows its latest copy.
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
		if q.pool.FS == "zfs" {
			_, err = run("zfs", "snapshot", q.pool.dataset(at.in.Rel)+"@"+name)
		} else {
			err = q.pool.snapshot(at.in.Rel, name, true)
		}
		if err != nil {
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
		like(full, from.at(dir))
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
