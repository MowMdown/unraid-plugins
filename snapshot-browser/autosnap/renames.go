package main

import (
	"context"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// What a file or folder was called in older snapshots.

// renameTime is what looking for older names may take in all. After that a file is only
// found under the names known by then. There is no limit on snapshots: only one where
// the name is gone takes a look, which is once for each rename.
const renameTime = 10 * time.Second

type found struct {
	source
	inner string // its path in it
	next  string // its path in the snapshot after that, if it was renamed in between
}

// trail follows a file back through its snapshots, newest first. late: time ran out.
//
// Whatever is at the path itself always counts, also when a program or the user put
// another file there. Only where nothing is there is the name looked up that the file
// had before.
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

// zfsName is the same for a dataset, where file is name in a newer snapshot or now, and
// the older one was taken at taken. zfs can't look up a name, so this lists folders:
// first the one it is in, then all of them. (zfs diff finds it too, but takes far
// longer.) inTime: it was not cut off.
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
