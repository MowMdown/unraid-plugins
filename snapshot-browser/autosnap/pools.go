package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// ======== The pools ========

// Pool is a mounted btrfs or zfs filesystem. ID is Unraid's name: "cache", "disk2", "disks/usb".
type Pool struct {
	ID          string
	FS          string // btrfs or zfs
	RootDataset string // zfs: its root dataset
	device      string
}

func (p Pool) rootPath() string                  { return unraid.MountPath(p.ID) }
func (p Pool) datasetName(relPath string) string { return poolItemName(p.RootDataset, relPath) }

// itemKind is what this filesystem calls the things that have snapshots.
func (p Pool) itemKind() string {
	if p.FS == "zfs" {
		return "dataset"
	}
	return "subvolume"
}

var (
	octalPattern     = regexp.MustCompile(`\\[0-7]{3}`)
	rootSizesPattern = regexp.MustCompile(`(^|,)subvolid=5(,|$)`)
)

// parsePools finds the pools in /proc/mounts: btrfs where its top level is mounted, zfs by its
// root dataset, both only where Unraid mounts pools.
func parsePools(mounts string) []Pool {
	pools := []Pool{}
	for _, line := range splitLines(mounts) {
		fields := strings.Split(line, " ")
		if len(fields) < 4 {
			continue
		}
		poolId, ok := unraid.FindPoolID(unescapePath(fields[1]))
		if !ok || slices.ContainsFunc(pools, func(pool Pool) bool { return pool.ID == poolId }) {
			continue
		}
		switch {
		case fields[2] == "zfs" && !strings.Contains(fields[0], "/"):
			pools = append(pools, Pool{ID: poolId, FS: "zfs", RootDataset: fields[0], device: fields[0]})
		case fields[2] == "btrfs" && rootSizesPattern.MatchString(fields[3]):
			pools = append(pools, Pool{ID: poolId, FS: "btrfs", device: fields[0]})
		}
	}
	// One mounted twice counts once, under its pool's own name rather than a drive path.
	uniquePools := []Pool{}
	for _, pool := range pools {
		i := slices.IndexFunc(uniquePools, func(otherPool Pool) bool { return otherPool.FS == pool.FS && otherPool.device == pool.device })
		if i >= 0 && strings.Contains(pool.ID, "/") {
			continue
		}
		if i >= 0 {
			uniquePools = slices.Delete(uniquePools, i, i+1)
		}
		uniquePools = append(uniquePools, pool)
	}
	return uniquePools
}

// unescapePath reads a path as /proc has it: \040 for a space.
func unescapePath(path string) string {
	return octalPattern.ReplaceAllStringFunc(path, func(escaped string) string {
		charCode, _ := strconv.ParseUint(escaped[1:], 8, 8)
		return string([]byte{byte(charCode)})
	})
}

func listPools() []Pool {
	mounts, _ := os.ReadFile("/proc/mounts")
	return parsePools(string(mounts))
}

func findPool(pools []Pool, poolId string) (Pool, bool) {
	i := slices.IndexFunc(pools, func(pool Pool) bool { return pool.ID == poolId })
	if i < 0 {
		return Pool{}, false
	}
	return pools[i], true
}

// findPathPool finds the pool a path is on.
func findPathPool(pools []Pool, itemPath string) (Pool, bool) {
	var bestPool Pool
	for _, pool := range pools {
		if (itemPath == pool.rootPath() || strings.HasPrefix(itemPath, pool.rootPath()+"/")) && len(pool.ID) > len(bestPool.ID) {
			bestPool = pool
		}
	}
	return bestPool, bestPool.ID != ""
}

// listLocalTargets lists the pools here that this one can replicate to.
func (p Pool) listLocalTargets(pools []Pool) []string {
	poolIds := []string{}
	for _, otherPool := range pools {
		if otherPool.FS == p.FS && otherPool.ID != p.ID {
			poolIds = append(poolIds, otherPool.ID)
		}
	}
	return poolIds
}

// ---- Sleeping disks ----

// listSleepingDisks lists the spun-down disks under a pool, read without waking them.
func (p Pool) listSleepingDisks() []string {
	commandLine, diskPattern := []string{"btrfs", "filesystem", "show", p.rootPath()}, btrfsDevicePattern
	if p.FS == "zfs" {
		commandLine, diskPattern = []string{"zpool", "status", "-P", "-L", p.RootDataset}, zfsDevicePattern
	}
	output, _ := runCommand(commandLine...)
	disks, sleepingDisks := unraid.ReadDisks(), []string{}
	for _, match := range diskPattern.FindAllStringSubmatch(output, -1) {
		drive := disks.FindDrive(filepath.Base(match[1]))
		if drive != "" && !slices.Contains(sleepingDisks, drive) && disks.IsSpunDown(drive) {
			sleepingDisks = append(sleepingDisks, drive)
		}
	}
	return sleepingDisks
}

const storeName = ".snapshots" // the subvolume of a pool that has its snapshots

func addSnapshotId(namesById map[string]map[string]string, relPath, snapshotId, snapshotName string) {
	if namesById[relPath] == nil {
		namesById[relPath] = map[string]string{}
	}
	namesById[relPath][snapshotId] = snapshotName
}
