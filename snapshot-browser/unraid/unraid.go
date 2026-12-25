// Package unraid holds everything the engine has to know about Unraid. Nothing outside it names a
// path of Unraid's, so a new version only changes this package.
package unraid

import (
	"crypto/md5"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Plugin is the name the plugin is installed under; next/build.sh sets another.
var Plugin = "snapshot-browser"

// Unraid runs from RAM: only the flash drive (/boot) outlives a reboot, and
// what is in /var and /usr is made again at each boot.

// Config is where a settings file is kept, on the flash drive.
func Config(file string) string { return "/boot/config/plugins/" + Plugin + "/" + file }

// Engine is where this program is installed.
func Engine() string { return "/usr/local/emhttp/plugins/" + Plugin + "/scripts/autosnap" }

// Run is where a file is kept that a reboot may take: locks and states.
func Run(name string) string { return "/var/run/snapshot-browser-" + name }

const (
	// Log is what the Log tab shows.
	Log = "/var/log/snapshot-browser-autosnap.log"

	stopping     = "/var/run/snapshot-browser.stopping"
	disksINI     = "/var/local/emhttp/disks.ini"
	varINI       = "/var/local/emhttp/var.ini"
	notifyScript = "/usr/local/emhttp/webGui/scripts/notify"
	dockerCFG    = "/boot/config/docker.cfg" // Settings > Docker
)

// Stopping says whether the array is stopping.
func Stopping() bool {
	_, err := os.Stat(stopping)
	return err == nil
}

// SetStopping notes that it is, or that it is started again.
func SetStopping(yes bool) error {
	if !yes {
		return os.Remove(stopping)
	}
	return os.WriteFile(stopping, nil, 0o644)
}

// TaskCommand is what a page gives Unraid's openPlugin to run a task in its
// window: a script of the plugin by its name, with args in one word.
func TaskCommand(args string) string { return "snapshot-browser-task " + args }

// AuthorizedKeys has the keys that may log in here. /root/.ssh points at the
// flash drive (config/ssh/root), so it outlives a reboot.
func AuthorizedKeys() string {
	if file := os.Getenv("SB_AUTH_KEYS"); file != "" {
		return file
	}
	return "/root/.ssh/authorized_keys"
}

var webSocket = "/var/run/nginx.socket"

// Publish sends a message to the open pages that listen to /sub/<channel>. The last one is kept
// for a page opened later.
func Publish(channel, message string) error {
	web, err := net.DialTimeout("unix", webSocket, time.Second)
	if err != nil {
		return err
	}
	defer web.Close()
	_ = web.SetDeadline(time.Now().Add(time.Second))
	_, err = fmt.Fprintf(web, "POST /pub/%s?buffer_length=1 HTTP/1.0\r\nHost: localhost\r\nContent-Length: %d\r\n\r\n%s", channel, len(message), message)
	if err == nil {
		_, err = web.Read(make([]byte, 512)) // it is in once there is an answer
	}
	return err
}

// ---- Notifications ----

// Message is how something ended. The engine logs it, and Heard makes a notification of it.
type Message struct {
	Key  string // what it is about: a failure shows once until that works again, "" for every time
	What string // in a few words, "" when it only has to be known that it works
	More string // about what, and why it failed or what came of it
	End  End
}

type End int

const (
	Worked End = iota
	Failed
	CutOff // failed, maybe because it was stopped: never more than a warning
)

// Heard shows a notification when m needs one. On a system that isn't Unraid it does nothing, nor
// for what fails while the array is not started.
func Heard(m Message) {
	if _, err := os.Stat(notifyScript); err != nil {
		return
	}
	note := Run(fmt.Sprintf("notified-%x", md5.Sum([]byte(m.Key))))
	if m.End == Worked {
		_ = os.Remove(note)
		if m.What != "" {
			notify("normal", m.What, m.More)
		}
		return
	}
	vars, err := os.ReadFile(varINI)
	if Stopping() || err == nil && !strings.Contains(string(vars), `fsState="Started"`) {
		return
	}
	level := "warning"
	if m.End == Failed {
		level = levelOf(m.More)
	}
	if m.Key != "" {
		// Again only when a warning becomes an alert.
		if was, _ := os.ReadFile(note); string(was) == level || string(was) == "alert" {
			return
		}
		_ = os.WriteFile(note, []byte(level), 0o644)
	}
	notify(level, m.What, m.More)
}

// awayRe matches a pool or server that is not there now, which is a warning. Any other failure is
// an alert.
var awayRe = regexp.MustCompile(`not mounted($| here| there)|pool offered by|[Tt]imed out|Connection (refused|reset|closed)|` +
	`No route to host|Network is (unreachable|down)|Host is down|Could not resolve|connection was lost|client_loop|` +
	`array is stopping|try again later`)

func levelOf(why string) string {
	for _, one := range strings.Split(why, "; ") {
		if !awayRe.MatchString(one) {
			return "alert"
		}
	}
	return "warning"
}

// notify doesn't wait for it. Unraid loses the second of two in one second, so they go one by one.
func notify(level, subject, description string) {
	plain := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	cmd := exec.Command("flock", Run("notify.lock"), "sh", "-c", `"$@"; sleep 1.1`, "sh", notifyScript, "-e", "Snapshot Browser",
		"-s", plain.Replace(subject), "-d", plain.Replace(description), "-i", level, "-l", "/Settings/SnapshotManager")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	_ = cmd.Start()
}

// LikeShare gives a folder the owner and mode of a share's, so that SMB users can
// write to it: nobody:users 777.
func LikeShare(dir string) {
	_ = os.Chmod(dir, 0o777)
	_ = os.Chown(dir, 99, 100)
}

// ---- Cron ----

// Unraid makes root's crontab of the *.cron files in the plugins' settings
// folders; update_cron does that again.
const crontab = "/etc/cron.d/root"

// UpdateCron puts changed .cron files in the crontab. With bash, as Unraid's script has no valid
// #! line to start it by.
func UpdateCron() error {
	if err := exec.Command("bash", "/usr/local/sbin/update_cron").Run(); err != nil {
		return fmt.Errorf("Saved, but the crontab could not be updated: %w", err)
	}
	return nil
}

// RestoreCron puts the plugin's lines back when the crontab lost them: another
// plugin or a script can rewrite it without the .cron files.
func RestoreCron() {
	_, err := os.Stat(Config(Plugin + ".cron"))
	if now, _ := os.ReadFile(crontab); err == nil && !strings.Contains(string(now), Engine()) {
		_ = UpdateCron()
	}
}

// Programs are the folders a plugin or the user may have installed one in, such
// as sanoid.
var Programs = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin"}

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

// OnThis gives a path in a user share as it is on one pool. Any other stays.
func OnThis(id, path string) string {
	path = strings.TrimRight(path, "/")
	if m := shareRe.FindStringSubmatch(path); m != nil {
		return Mountpoint(id) + "/" + m[1]
	}
	return path
}

// DriveName is how a pool shows as a target: a drive of Unassigned Devices by its
// own name.
func DriveName(id string) string { return strings.TrimPrefix(id, "disks/") }

// DockerFolder is where Docker keeps its images on a pool, "" when it doesn't use a folder there.
// A path in a user share counts for any pool.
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

// Drive gives the drive behind a device: sdb for sdb1, or the array disk in the slot of md1p1.
// "" for one that never spins down (nvme) or isn't known.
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
