// Package unraid holds everything the engine has to know about Unraid: where
// the plugin may keep things, where pools are mounted, which disks sleep and
// when the array stops. Nothing outside it names a path of Unraid's, so a new
// Unraid version, or another system, only changes this package.
package unraid

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// Plugin is the name the plugin is installed under; next/build.sh sets another.
var Plugin = "snapshot-browser"

// Unraid runs from RAM: only the flash drive (/boot) outlives a reboot, and
// what is in /var and /usr is made again at each boot.

// Config is where a settings file is kept, on the flash drive.
func Config(file string) string { return "/boot/config/plugins/" + Plugin + "/" + file }

// Script is one of the plugin's own scripts.
func Script(name string) string { return "/usr/local/emhttp/plugins/" + Plugin + "/scripts/" + name }

const (
	// Log is what the Schedules log shows. scripts/autorepl writes to it too.
	Log = "/var/log/snapshot-browser-autosnap.log"
	// Lock is held during a run. scripts/autorepl waits for it.
	Lock = "/var/run/snapshot-browser-autosnap.lock"
	// Asleep lists the schedules last skipped because disks were asleep.
	Asleep = "/var/run/snapshot-browser.asleep"

	stopping = "/var/run/snapshot-browser.stopping"
	disksINI = "/var/local/emhttp/disks.ini"

	dockerCFG = "/boot/config/docker.cfg" // Settings > Docker
)

// Stopping says whether the array is stopping: event/stopping makes that file,
// and event/started takes it away.
func Stopping() bool {
	_, err := os.Stat(stopping)
	return err == nil
}

// ---- Pools ----

// Pools and array disks are mounted right under /mnt, and the drives of
// Unassigned Devices under /mnt/disks and /mnt/remotes.
var mountRe = regexp.MustCompile(`^/mnt/([^/]+|(?:disks|remotes)/[^/]+)$`)

// PoolID names the pool mounted at a path: "cache", "disk2", "disks/usb". ok is
// false for any other mount, such as a bind mount of a folder.
func PoolID(mountpoint string) (id string, ok bool) {
	if m := mountRe.FindStringSubmatch(mountpoint); m != nil {
		return m[1], true
	}
	return "", false
}

// Mountpoint is where the pool with that name is mounted.
func Mountpoint(id string) string { return "/mnt/" + id }

// OnPool says whether a path is on a pool or a disk, not on a user share.
func OnPool(path string) bool {
	return strings.HasPrefix(path, "/mnt/") && !userRe.MatchString(path)
}

var (
	userRe   = regexp.MustCompile(`^/mnt/user0?(/|$)`)
	dockerRe = regexp.MustCompile(`(?m)^\s*DOCKER_IMAGE_FILE\s*=\s*"?([^"\r\n]*)`)
	shareRe  = regexp.MustCompile(`^/mnt/(?:user0?|rootshare)/(.+)$`)
)

// DockerFolder is where Docker keeps its images on a pool, when it is set to use
// a folder: everything in it is image layers. A path in a user share counts for
// any pool, since the share may be on any of them. "" when there is none.
func DockerFolder(id string) string {
	raw, _ := os.ReadFile(dockerCFG)
	return dockerFolder(string(raw), id)
}

func dockerFolder(cfg, id string) string {
	m := dockerRe.FindStringSubmatch(cfg)
	if m == nil {
		return ""
	}
	dir := strings.TrimRight(strings.TrimSpace(m[1]), "/")
	if strings.HasSuffix(dir, ".img") {
		return ""
	}
	if m := shareRe.FindStringSubmatch(dir); m != nil {
		return m[1]
	}
	if rel, ok := strings.CutPrefix(dir, Mountpoint(id)+"/"); ok {
		return rel
	}
	return ""
}

// ---- Disks ----

// Disks is what Unraid says of the array's and the pools' disks.
type Disks []disk

type disk struct {
	name   string // disk1, cache
	values map[string]string
}

// ReadDisks reads their state, which wakes none of them.
func ReadDisks() Disks {
	raw, _ := os.ReadFile(disksINI)
	return parseDisks(string(raw))
}

func parseDisks(text string) Disks {
	disks := Disks{}
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "[") && strings.HasSuffix(l, "]") {
			disks = append(disks, disk{strings.Trim(l[1:len(l)-1], `"`), map[string]string{}})
		} else if k, v, ok := strings.Cut(l, "="); ok && len(disks) > 0 {
			disks[len(disks)-1].values[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return disks
}

var (
	arrayRe = regexp.MustCompile(`^md(\d+)(?:p\d+)?$`)
	driveRe = regexp.MustCompile(`^(sd[a-z]+)\d*$`)
)

// Drive gives the drive behind a device: sdb for sdb1, and for an array disk,
// which is mounted as md1p1, the one Unraid has in that slot. "" for one that
// never spins down (nvme) or isn't known.
func (disks Disks) Drive(device string) string {
	if m := arrayRe.FindStringSubmatch(device); m != nil {
		device = ""
		for _, d := range disks {
			if d.name == "disk"+m[1] {
				device = d.values["device"]
				break
			}
		}
	}
	if m := driveRe.FindStringSubmatch(device); m != nil {
		return m[1]
	}
	return ""
}

// Sleeping says whether a drive is spun down. Unraid knows for its own disks;
// hdparm is asked about the rest (Unassigned Devices). An SSD never is.
func (disks Disks) Sleeping(drive string) bool {
	if turns, _ := os.ReadFile("/sys/block/" + drive + "/queue/rotational"); strings.TrimSpace(string(turns)) == "0" {
		return false
	}
	for i := len(disks) - 1; i >= 0; i-- {
		if disks[i].values["device"] == drive {
			return disks[i].values["spundown"] == "1"
		}
	}
	out, _ := exec.Command("hdparm", "-C", "/dev/"+drive).Output()
	return strings.Contains(string(out), "standby")
}
