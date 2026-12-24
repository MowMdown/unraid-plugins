package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// Converting a plain folder into a subvolume or dataset of the same name. btrfs: a new
// subvolume, filled with cp --reflink (no extra space). zfs: a new dataset, filled with
// cp (free space as big as the folder, unless the pool has block cloning). Then the
// folder becomes .<name>.old-<time>, kept until the user deletes it, and the new one
// takes its name. Runs as a task.

var zfsNameRe = regexp.MustCompile(`^[A-Za-z0-9_.: -]+$`)

func convert(q *request) (any, error) {
	kind, name := q.pool.kind(), q.name
	switch {
	case !q.isOne() || q.item.Recv || q.item.Mnt == "":
		return nil, errors.New("Unknown " + kind)
	case unraid.Stopping():
		return nil, errArrayStopping
	case name == "" || strings.Contains(name, "/") || name[0] == '.':
		return nil, errors.New("Bad folder name")
	}
	in := string(q.item.Mnt)
	folder, rel := in+"/"+name, name
	if q.rel != "" {
		rel = q.rel + "/" + name
	}
	st, err := os.Lstat(folder)
	switch {
	case err != nil || !st.IsDir() || q.items.get(rel) != nil || kinds(in)[folder] != "":
		return nil, fmt.Errorf("%s is not a plain folder", folder)
	case q.pool.FS == "zfs" && !zfsNameRe.MatchString(name):
		return nil, errors.New("zfs names take only letters, digits and _ . : - or space: rename the folder first")
	}
	inside, err := q.pool.nested(folder, q.item)
	if err != nil {
		return nil, err
	}
	if len(inside) > 0 {
		return nil, fmt.Errorf("%s holds other mounts, subvolumes or datasets (%s): move them out first.",
			folder, strings.Join(inside[:min(5, len(inside))], ", "))
	}
	if !q.task {
		list, risk := q.convertRisks(folder)
		if err := q.warn("Before converting "+name, list, risk); err != nil {
			return nil, err
		}
		return q.asTask("rel", "name"), nil
	}

	old := in + "/." + name + ".old-" + stamp()
	q.say("Converting %s into a %s", folder, kind)
	q.say("Checked: a plain folder, nothing mounted inside, %s is free", old)
	if err := q.roomFor(folder); err != nil {
		return nil, err
	}
	// The new one is made under a staging name; undo deletes it again.
	made := staging(in)
	tmp, remove := made, []string{"btrfs", "subvolume", "delete", made}
	if q.pool.FS == "zfs" {
		made = q.pool.dataset(q.rel) + "/" + path.Base(made)
		remove = []string{"zfs", "destroy", "-r", made}
		_, err := run("zfs", "create", made)
		if mounted, _ := zfsGet(made, "mounted"); err == nil && mounted != "yes" {
			err = errors.New("The new dataset is not mounted, nothing changed")
		}
		if err != nil {
			_, _ = run(remove...) // it can be there, only not mounted
			return nil, err
		}
		tmp, _ = zfsGet(made, "mountpoint")
	} else if _, err := run("btrfs", "subvolume", "create", tmp); err != nil {
		return nil, err
	}
	q.say("Created %s %s", kind, made)
	undo := func(why error) (any, error) {
		q.say("Undoing: deleting %s", made)
		_, _ = run(remove...)
		return nil, why
	}
	if err := q.copyInto(folder, tmp); err != nil {
		q.say("%v", err)
		return undo(errors.New("Copy failed, nothing changed"))
	}
	q.say("Setting owner and permissions from %s", folder)
	if err := like(tmp, folder); err != nil {
		return undo(fmt.Errorf("Cannot set owner and permissions, nothing changed: %w", err))
	}
	q.say("Renaming %s to %s", folder, old)
	if os.Rename(folder, old) != nil {
		return undo(fmt.Errorf("Cannot rename %s, nothing changed", folder))
	}
	q.say("Putting the new %s in its place", kind)
	if q.pool.FS == "zfs" {
		_, err = run("zfs", "rename", made, q.pool.dataset(rel))
	} else {
		err = os.Rename(tmp, folder)
	}
	if err != nil {
		q.say("Undoing: renaming %s back to %s", old, folder)
		if back := os.Rename(old, folder); back != nil {
			return undo(fmt.Errorf("Convert failed, and the folder is still at %s: %w", old, err))
		}
		return undo(fmt.Errorf("Convert failed, nothing changed: %w", err))
	}
	return message("Converted %s. The old folder is kept as %s: delete it when you are happy.", name, path.Base(old)), nil
}

// convertRisks: what the user should know first, and may go past.
func (q *request) convertRisks(folder string) (list []string, risk string) {
	list = q.pool.using(folder, true)
	if len(list) > 0 {
		risk = "Stop what uses it first: it keeps using the old folder. "
	}
	if n := outsideLinks(folder); n > 0 {
		has := " have"
		if n == 1 {
			has = " has"
		}
		list = append(list, counted(n, "file")+has+" hardlinks outside it")
		risk += "Those links become separate copies, and new ones (Sonarr, Radarr) fall back to copying, so it uses more space."
	}
	return list, strings.TrimSpace(risk)
}

// roomFor measures a folder, which can take a while.
func (q *request) roomFor(folder string) error {
	if q.pool.FS == "btrfs" {
		q.say("Space: reflink copy, no extra space needed")
		return nil
	}
	if q.pool.clonesBlocks() {
		q.say("Space: block cloning is on, no extra space needed")
		return nil
	}
	q.say("Space: measuring %s...", folder)
	out, err := output(long("du", "-sxB1", folder))
	if told.Err() != nil {
		return errStopping
	}
	needs, _, _ := strings.Cut(out, "\t")
	n, e := strconv.ParseInt(needs, 10, 64)
	if e != nil {
		return fmt.Errorf("Cannot measure %s, nothing changed: %w", folder, errors.Join(err, e))
	}
	free := available(q.pool.dataset(q.rel))
	q.say("Space: needs %.1f GB, %.1f GB free", float64(n)/1e9, float64(free)/1e9)
	if n > free {
		return errors.New("Not enough free space, nothing changed")
	}
	return nil
}

// clonesBlocks: zfs block cloning works on this pool, so copies take no space.
func (p Pool) clonesBlocks() bool {
	out, _ := run("zpool", "get", "-H", "-o", "value", "feature@block_cloning", p.Root)
	on, _ := os.ReadFile("/sys/module/zfs/parameters/zfs_bclone_enabled")
	feature := strings.TrimSpace(out)
	return (feature == "enabled" || feature == "active") && strings.TrimSpace(string(on)) == "1"
}

// copyInto copies what is in a folder into another, with a progress bar. cp -v prints a
// line per file: they are counted, and the bar is redrawn in place at most twice a
// second, instead of sending every name to the task window (thousands of messages stall
// the page).
func (q *request) copyInto(folder, to string) error {
	q.say("Counting files in %s...", folder)
	total := max(1, countFiles(folder))
	q.say("Copying %d files and folders from %s/ to %s/", total, folder, to)
	start, reflink := time.Now(), "--reflink=auto"
	if q.pool.FS == "btrfs" {
		reflink = "--reflink=always"
	}
	cmd := long("cp", "-av", reflink, folder+"/.", to+"/")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	wait, err := begin(cmd)
	if err != nil {
		return err
	}
	done, drawn := 0, time.Time{}
	for r := bufio.NewReader(out); ; {
		line, err := r.ReadString('\n')
		if strings.Contains(line, " -> ") {
			done++
			if time.Since(drawn) >= time.Second/2 {
				drawn = time.Now()
				fmt.Print(progress(done, total) + "\r")
			}
		}
		if err != nil {
			if err != io.EOF {
				_ = out.Close()
			}
			break
		}
	}
	if err := wait(); err != nil {
		fmt.Println()
		return err
	}
	fmt.Println(progress(total, total))
	q.say("Copied %d files and folders in %ds", countFiles(to), int(time.Since(start).Seconds()))
	return nil
}

func countFiles(dir string) int {
	n := 0
	walkHere(dir, func(string, *syscall.Stat_t) { n++ })
	return n
}

func progress(n, total int) string {
	n = min(n, total)
	percent := n * 100 / total
	full := percent * 40 / 100
	return fmt.Sprintf("[%s%s] %3d%%  %d/%d", strings.Repeat("#", full), strings.Repeat(".", 40-full), percent, n, total)
}
