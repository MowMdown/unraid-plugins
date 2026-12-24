package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// The pools here, and running commands. What is on a pool is in items.go.

// run runs a command and returns its output, or what it said went wrong.
func run(argv ...string) (string, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	if err == nil {
		return out.String(), nil
	}
	for _, said := range []string{stderr.String(), out.String()} {
		if said = strings.TrimSpace(said); said != "" {
			return out.String(), errors.New(said)
		}
	}
	return out.String(), fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
}

func lines(out string) []string {
	return strings.FieldsFunc(out, func(r rune) bool { return r == '\n' })
}

// ---- Pools ----

// Pool is a mounted btrfs or zfs filesystem: a pool, an array disk or a drive of
// Unassigned Devices. ID is Unraid's name for it ("cache", "disk2",
// "disks/recon").
type Pool struct {
	ID   string
	FS   string // btrfs or zfs
	Root string // zfs: its root dataset
	src  string
}

func (p Pool) top() string               { return unraid.Mountpoint(p.ID) }
func (p Pool) dataset(rel string) string { return label(p.Root, rel) }

// kind is what this filesystem calls the things that have snapshots.
func (p Pool) kind() string {
	if p.FS == "zfs" {
		return "dataset"
	}
	return "subvolume"
}

var (
	octalRe = regexp.MustCompile(`\\[0-7]{3}`)
	topRe   = regexp.MustCompile(`(^|,)subvolid=5(,|$)`)
)

// parsePools finds the pools in /proc/mounts: btrfs where its top level is mounted, zfs by a pool's root dataset, both
// only where Unraid mounts pools.
func parsePools(mounts string) []Pool {
	list := []Pool{}
	for _, l := range lines(mounts) {
		f := strings.Split(l, " ")
		if len(f) < 4 {
			continue
		}
		mnt := octalRe.ReplaceAllStringFunc(f[1], func(s string) string {
			n, _ := strconv.ParseUint(s[1:], 8, 8)
			return string([]byte{byte(n)})
		})
		id, ok := unraid.PoolID(mnt)
		if !ok || slices.ContainsFunc(list, func(p Pool) bool { return p.ID == id }) {
			continue
		}
		switch {
		case f[2] == "zfs" && !strings.Contains(f[0], "/"):
			list = append(list, Pool{ID: id, FS: "zfs", Root: f[0], src: f[0]})
		case f[2] == "btrfs" && topRe.MatchString(f[3]):
			list = append(list, Pool{ID: id, FS: "btrfs", src: f[0]})
		}
	}
	// One filesystem mounted twice counts once, under its pool's own name
	// rather than a drive path.
	once := []Pool{}
	for _, p := range list {
		i := slices.IndexFunc(once, func(o Pool) bool { return o.FS == p.FS && o.src == p.src })
		if i >= 0 && strings.Contains(p.ID, "/") {
			continue
		}
		if i >= 0 {
			once = slices.Delete(once, i, i+1)
		}
		once = append(once, p)
	}
	return once
}

func mountedPools() []Pool {
	mounts, _ := os.ReadFile("/proc/mounts")
	return parsePools(string(mounts))
}

func findPool(pools []Pool, id string) (Pool, bool) {
	i := slices.IndexFunc(pools, func(p Pool) bool { return p.ID == id })
	if i < 0 {
		return Pool{}, false
	}
	return pools[i], true
}

// poolOf finds the pool a path is on.
func poolOf(pools []Pool, path string) (Pool, bool) {
	var on Pool
	for _, p := range pools {
		if (path == p.top() || strings.HasPrefix(path, p.top()+"/")) && len(p.ID) > len(on.ID) {
			on = p
		}
	}
	return on, on.ID != ""
}

// targets lists the pools here that this one can replicate to: those of its kind.
func (p Pool) targets(pools []Pool) []string {
	list := []string{}
	for _, peer := range pools {
		if peer.FS == p.FS && peer.ID != p.ID {
			list = append(list, peer.ID)
		}
	}
	return list
}

// ---- Sleeping disks ----

var (
	btrfsDeviceRe = regexp.MustCompile(`\spath (/dev/\S+)`)
	zfsDeviceRe   = regexp.MustCompile(`\s(/dev/\S+)`)
)

// sleeping lists the spun-down disks under a pool, read without waking them.
func (p Pool) sleeping() []string {
	argv, find := []string{"btrfs", "filesystem", "show", p.top()}, btrfsDeviceRe
	if p.FS == "zfs" {
		argv, find = []string{"zpool", "status", "-P", "-L", p.Root}, zfsDeviceRe
	}
	out, _ := run(argv...)
	disks, asleep := unraid.ReadDisks(), []string{}
	for _, m := range find.FindAllStringSubmatch(out, -1) {
		drive := disks.Drive(filepath.Base(m[1]))
		if drive != "" && !slices.Contains(asleep, drive) && disks.Sleeping(drive) {
			asleep = append(asleep, drive)
		}
	}
	return asleep
}

// remoteBases asks scripts/remote-bases which snapshots of a pool are the base
// for the next send to a remote server. It knows the servers and their logins.
// A server that doesn't answer never holds up pruning: zfs has the last autosnap
// sent there held, and btrfs falls back to a full send.
func remoteBases(p Pool) (map[string][]string, error) {
	out, err := run(unraid.Script("remote-bases"), p.ID)
	if err != nil {
		return nil, err
	}
	bases := map[string][]string{}
	for _, m := range members(json.RawMessage(out)) {
		var names []string
		if err := json.Unmarshal(m.value, &names); err != nil {
			return nil, err
		}
		bases[m.name] = names
	}
	return bases, nil
}
