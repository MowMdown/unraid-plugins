package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Putting subvolumes, datasets and folders in place: where restored and swapped-out
// ones go, and the steps that get them there.

// nextTo is where "restore a copy next to it" puts one. A folder at the top of the
// pool becomes .<name>, so Unraid makes no share of it (rename it to share it);
// another folder <name>.restore; a file <name>.restore.<ext>.
func nextTo(path, top string, folder bool) string {
	dir, name := filepath.Split(path)
	if folder {
		if dir == top+"/" {
			return dir + "." + name
		}
		return path + ".restore"
	}
	if i := strings.LastIndex(name, "."); i > 0 {
		return dir + name[:i] + ".restore" + name[i:]
	}
	return path + ".restore"
}

// parents makes the missing folders above rel on a pool, each like the matching one
// in from (the pool's .snapshots). A remote server's copies don't carry that: with ""
// they are made as a share's folder.
func parents(top, rel, from string) error {
	parts := strings.Split(rel, "/")
	for i := range parts[:len(parts)-1] {
		sub := "/" + strings.Join(parts[:i+1], "/")
		other := ""
		if from != "" {
			other = from + sub
		}
		if err := makeFolder(top+sub, other); err != nil {
			return err
		}
	}
	return nil
}

// snapInto makes a writable btrfs snapshot of from, by way of a staging name.
func snapInto(from, to string) error {
	if exists(to) {
		return fmt.Errorf("%s already exists", filepath.Base(to))
	}
	tmp := staging(filepath.Dir(to))
	if _, err := run("btrfs", "subvolume", "snapshot", from, tmp); err != nil {
		return err
	}
	if os.Rename(tmp, to) == nil {
		return nil
	}
	_, _ = run("btrfs", "subvolume", "delete", tmp)
	return fmt.Errorf("Cannot move it into place at %s", to)
}

// tidy drops the empty folder .snapshots/<rel>, and empty ones above it.
func tidy(top, rel string) {
	for dir := top + "/" + store + "/" + rel; dir != top+"/"+store; dir = filepath.Dir(dir) {
		if syscall.Rmdir(dir) != nil {
			return
		}
	}
}
