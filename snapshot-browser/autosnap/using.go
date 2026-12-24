package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// What uses a subvolume, dataset or folder, looked up before a rollback, revert or
// convert touches it.

// busy warns when something uses a path. The user may go on.
func (q *request) busy(path, called, risk string, moves bool) error {
	if q.task || q.on("force") {
		return nil
	}
	return q.warn(called+" is in use", q.pool.using(path, moves), risk+" Stop them first to be safe.")
}

// using lists the processes with files open in a path on the pool, and the running
// containers and VMs with a mount or disk in it. Only files on its own filesystem
// count, so subvolumes and datasets inside it are left out. moves: the path gets
// unmounted or renamed, so a container that binds a folder above it (without slave
// propagation) would lose sight of it too. A path in a user share counts where it is on
// this pool.
func (p Pool) using(path string, moves bool) []string {
	var here syscall.Stat_t
	list := []string{}
	if syscall.Stat(path, &here) != nil {
		return list
	}
	inside := func(file string) bool {
		var st syscall.Stat_t
		return (file == path || strings.HasPrefix(file, path+"/")) && syscall.Stat(file, &st) == nil && st.Dev == here.Dev
	}
	if names := openFiles(inside); len(names) > 0 {
		list = append(list, "Open files: "+strings.Join(names, ", "))
	}
	for _, c := range containers() {
		if slices.ContainsFunc(c.mounts, func(m mount) bool {
			source := unraid.OnThis(p.ID, m.source)
			loses := moves && strings.HasPrefix(path, source+"/") && strings.HasPrefix(source, p.top()) &&
				!strings.Contains(m.propagation, "slave") && !strings.Contains(m.propagation, "shared")
			return inside(source) || loses
		}) {
			list = append(list, "Container: "+c.name)
		}
	}
	out, _ := run("virsh", "list", "--name")
	for _, vm := range lines(out) {
		vm = strings.TrimSpace(vm)
		if vm == "" {
			continue
		}
		disks, _ := run("virsh", "domblklist", vm)
		for _, l := range lines(disks) {
			_, file, _ := strings.Cut(strings.TrimSpace(l), " ")
			if file = strings.TrimSpace(file); strings.HasPrefix(file, "/") && inside(unraid.OnThis(p.ID, file)) {
				list = append(list, "VM: "+vm)
				break
			}
		}
	}
	return list
}

// openFiles names the processes with an open file or working folder that is inside.
func openFiles(inside func(file string) bool) []string {
	names := []string{}
	procs, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range procs {
		if dir == "/proc/"+strconv.Itoa(os.Getpid()) {
			continue
		}
		open, _ := filepath.Glob(dir + "/fd/*")
		if slices.ContainsFunc(append(open, dir+"/cwd"), func(link string) bool {
			file, err := os.Readlink(link)
			return err == nil && inside(file)
		}) {
			name, _ := os.ReadFile(dir + "/comm")
			if s := strings.TrimSpace(string(name)); !slices.Contains(names, s) {
				names = append(names, s)
			}
		}
	}
	return names
}

type container struct {
	name   string
	mounts []mount
}

type mount struct{ source, propagation string }

// containers lists the running ones.
func containers() []container {
	out, err := run("docker", "ps", "-q")
	ids := lines(out)
	if err != nil || len(ids) == 0 {
		return nil
	}
	const format = "{{.Name}}{{range .Mounts}}|{{.Source}}>{{.Propagation}}{{end}}"
	// It fails when one has just stopped, and still lists the others.
	out, _ = run(append([]string{"docker", "inspect", "--format", format}, ids...)...)
	list := []container{}
	for _, l := range lines(out) {
		f := strings.Split(l, "|")
		c := container{name: strings.TrimPrefix(f[0], "/")}
		for _, m := range f[1:] {
			source, propagation, _ := strings.Cut(m, ">")
			c.mounts = append(c.mounts, mount{source, propagation})
		}
		list = append(list, c)
	}
	return list
}

// nested lists what is mounted, or is a subvolume or dataset, inside a folder of an
// item.
func (p Pool) nested(dir string, it *Item) ([]string, error) {
	list := []string{}
	add := func(path string) {
		if strings.HasPrefix(path, dir+"/") && !slices.Contains(list, path) {
			list = append(list, path)
		}
	}
	mounts, _ := os.ReadFile("/proc/self/mountinfo")
	for _, l := range lines(string(mounts)) {
		if f := strings.Split(l, " "); len(f) > 4 {
			add(unescape(f[4]))
		}
	}
	if p.FS == "btrfs" {
		_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() && path != dir && isSubvolume(path) {
				add(path)
				return filepath.SkipDir
			}
			return nil
		})
		return list, nil
	}
	// Those not mounted count too.
	out, err := run("zfs", "list", "-H", "-o", "mountpoint", "-r", p.dataset(it.Rel))
	for _, mnt := range lines(out) {
		add(mnt)
	}
	return list, err
}

// outsideLinks counts the files in a folder with hardlinks outside it: those links
// can't cross into a new subvolume or dataset, so they become copies.
func outsideLinks(dir string) int {
	type file struct{ links, inside uint64 }
	files := map[uint64]*file{}
	walkHere(dir, func(_ string, st *syscall.Stat_t) {
		if st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Nlink < 2 {
			return
		}
		if files[st.Ino] == nil {
			files[st.Ino] = &file{links: uint64(st.Nlink)}
		}
		files[st.Ino].inside++
	})
	n := 0
	for _, f := range files {
		if f.inside < f.links {
			n++
		}
	}
	return n
}

// walkHere goes through all that is in a folder, on the folder's own filesystem, as
// find -xdev does.
func walkHere(dir string, do func(path string, st *syscall.Stat_t)) {
	var top syscall.Stat_t
	if syscall.Lstat(dir, &top) != nil {
		return
	}
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		var st syscall.Stat_t
		if err != nil || path == dir || syscall.Lstat(path, &st) != nil {
			return nil
		}
		do(path, &st)
		if d.IsDir() && st.Dev != top.Dev {
			return filepath.SkipDir
		}
		return nil
	})
}
