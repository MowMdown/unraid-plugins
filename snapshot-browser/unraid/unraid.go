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

// Unraid runs from RAM: only the flash drive (/boot) outlives a reboot.

// ConfigPath is where a settings file is kept, on the flash drive.
func ConfigPath(fileName string) string { return "/boot/config/plugins/" + Plugin + "/" + fileName }

// EnginePath is where this program is installed.
func EnginePath() string { return "/usr/local/emhttp/plugins/" + Plugin + "/scripts/autosnap" }

// RuntimePath is where a file is kept that a reboot may take: locks and states.
func RuntimePath(fileName string) string { return "/var/run/snapshot-browser-" + fileName }

const (
	// LogPath is what the Log tab shows.
	LogPath = "/var/log/snapshot-browser-autosnap.log"

	stoppingPath     = "/var/run/snapshot-browser.stopping"
	disksFilePath    = "/var/local/emhttp/disks.ini"
	stateFilePath    = "/var/local/emhttp/var.ini"
	notifyScriptPath = "/usr/local/emhttp/webGui/scripts/notify"
	dockerConfigPath = "/boot/config/docker.cfg" // Settings > Docker
)

// IsStopping says whether the array is stopping.
func IsStopping() bool {
	_, err := os.Stat(stoppingPath)
	return err == nil
}

// SetStopping notes that it is, or that it is started again.
func SetStopping(isStopping bool) error {
	if !isStopping {
		return os.Remove(stoppingPath)
	}
	return os.WriteFile(stoppingPath, nil, 0o644)
}

// TaskCommand is what a page gives Unraid's openPlugin to run a task, with args in one word.
func TaskCommand(arguments string) string { return "snapshot-browser-task " + arguments }

// The keys in AuthorizedKeysPath may log in here. /root/.ssh points at the flash drive, so it outlives a reboot.
func AuthorizedKeysPath() string {
	if keysPath := os.Getenv("SB_AUTH_KEYS"); keysPath != "" {
		return keysPath
	}
	return "/root/.ssh/authorized_keys"
}

var webSocketPath = "/var/run/nginx.socket"

// PublishMessage sends a message to the open pages on /sub/<channel>. A page opened later gets the last.
func PublishMessage(channel, message string) error {
	connection, err := net.DialTimeout("unix", webSocketPath, time.Second)
	if err != nil {
		return err
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(time.Second))
	_, err = fmt.Fprintf(connection, "POST /pub/%s?buffer_length=1 HTTP/1.0\r\nHost: localhost\r\nContent-Length: %d\r\n\r\n%s", channel, len(message), message)
	if err == nil {
		_, err = connection.Read(make([]byte, 512)) // it is in once there is an answer
	}
	return err
}

// ---- Notifications ----

// Message is how something ended. The engine logs it, and SendNotification makes a notification of it.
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
	Interrupted // failed, maybe because it was stopped: never more than a warning
)

// SendNotification shows one when the message needs it, nothing for a failure while the array is stopped.
func SendNotification(message Message) {
	if _, err := os.Stat(notifyScriptPath); err != nil {
		return
	}
	notePath := RuntimePath(fmt.Sprintf("notified-%x", md5.Sum([]byte(message.Key))))
	if message.End == Worked {
		_ = os.Remove(notePath)
		if message.What != "" {
			runNotifyScript("normal", message.What, message.More)
		}
		return
	}
	arrayState, err := os.ReadFile(stateFilePath)
	if IsStopping() || err == nil && !strings.Contains(string(arrayState), `fsState="Started"`) {
		return
	}
	level := "warning"
	if message.End == Failed {
		level = failureLevel(message.More)
	}
	if message.Key != "" {
		// Again only when a warning becomes an alert.
		if oldLevel, _ := os.ReadFile(notePath); string(oldLevel) == level || string(oldLevel) == "alert" {
			return
		}
		_ = os.WriteFile(notePath, []byte(level), 0o644)
	}
	runNotifyScript(level, message.What, message.More)
}

// awayPattern matches a pool or server that is not there now: a warning. Any other failure is an alert.
var awayPattern = regexp.MustCompile(`not mounted($| here| there)|pool offered by|[Tt]imed out|Connection (refused|reset|closed)|` +
	`No route to host|Network is (unreachable|down)|Host is down|Could not resolve|connection was lost|client_loop|` +
	`array is stopping|try again later`)

func failureLevel(reasonText string) string {
	for _, reason := range strings.Split(reasonText, "; ") {
		if !awayPattern.MatchString(reason) {
			return "alert"
		}
	}
	return "warning"
}

// runNotifyScript doesn't wait for it. Unraid loses the second of two in one second, so they go one by one.
func runNotifyScript(level, subject, description string) {
	htmlEscaper := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	command := exec.Command("flock", RuntimePath("notify.lock"), "sh", "-c", `"$@"; sleep 1.1`, "sh", notifyScriptPath, "-e", "Snapshot Browser",
		"-s", htmlEscaper.Replace(subject), "-d", htmlEscaper.Replace(description), "-i", level, "-l", "/Settings/SnapshotManager")
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	_ = command.Start()
}

// SetSharePermissions gives a folder a share's owner and mode, nobody:users 777, so SMB users can write.
func SetSharePermissions(folderPath string) {
	_ = os.Chmod(folderPath, 0o777)
	_ = os.Chown(folderPath, 99, 100)
}

// ---- Cron ----

// update_cron makes root's crontab of the *.cron files in the plugins' settings folders.
const crontabPath = "/etc/cron.d/root"

// UpdateCrontab runs that with bash, as Unraid's script has no valid #! line.
func UpdateCrontab() error {
	if err := exec.Command("bash", "/usr/local/sbin/update_cron").Run(); err != nil {
		return fmt.Errorf("Saved, but the crontab could not be updated: %w", err)
	}
	return nil
}

// RestoreCrontab puts the plugin's lines back when another plugin or a script dropped them.
func RestoreCrontab() {
	_, err := os.Stat(ConfigPath(Plugin + ".cron"))
	if crontabText, _ := os.ReadFile(crontabPath); err == nil && !strings.Contains(string(crontabText), EnginePath()) {
		_ = UpdateCrontab()
	}
}

// ProgramFolders are the folders a plugin or the user may have installed one in.
var ProgramFolders = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin"}

// ---- Pools ----

// Pools and array disks are mounted right under /mnt, and the drives of
// Unassigned Devices under /mnt/disks and /mnt/remotes.
var mountPattern = regexp.MustCompile(`^/mnt/([^/]+|(?:disks|remotes)/[^/]+)$`)

// FindPoolID names the pool mounted at a path: "cache", "disk2", "disks/usb". Not a bind mount.
func FindPoolID(mountPath string) (poolId string, ok bool) {
	if match := mountPattern.FindStringSubmatch(mountPath); match != nil {
		return match[1], true
	}
	return "", false
}

// MountPath is where the pool with that name is mounted.
func MountPath(poolId string) string { return "/mnt/" + poolId }

// IsPoolPath says whether a path is on a pool or a disk, not on a user share.
func IsPoolPath(itemPath string) bool {
	return strings.HasPrefix(itemPath, "/mnt/") && !userSharePattern.MatchString(itemPath)
}

var (
	userSharePattern   = regexp.MustCompile(`^/mnt/user0?(/|$)`)
	dockerImagePattern = regexp.MustCompile(`(?m)^\s*DOCKER_IMAGE_FILE\s*=\s*"?([^"\r\n]*)`)
	sharePathPattern   = regexp.MustCompile(`^/mnt/(?:user0?|rootshare)/(.+)$`)
)

// PoolPath gives a path in a user share as it is on one pool. Any other stays.
func PoolPath(poolId, itemPath string) string {
	itemPath = strings.TrimRight(itemPath, "/")
	if match := sharePathPattern.FindStringSubmatch(itemPath); match != nil {
		return MountPath(poolId) + "/" + match[1]
	}
	return itemPath
}

// DriveName is how a pool shows as a target.
func DriveName(poolId string) string { return strings.TrimPrefix(poolId, "disks/") }

// FindDockerFolder is where Docker keeps its images on a pool, "" when it doesn't use a folder there.
// A path in a user share counts for any pool.
func FindDockerFolder(poolId string) string {
	configText, _ := os.ReadFile(dockerConfigPath)
	return parseDockerFolder(string(configText), poolId)
}

func parseDockerFolder(configText, poolId string) string {
	match := dockerImagePattern.FindStringSubmatch(configText)
	if match == nil {
		return ""
	}
	folderPath := strings.TrimRight(strings.TrimSpace(match[1]), "/")
	if strings.HasSuffix(folderPath, ".img") {
		return ""
	}
	if match := sharePathPattern.FindStringSubmatch(folderPath); match != nil {
		return match[1]
	}
	if relPath, ok := strings.CutPrefix(folderPath, MountPath(poolId)+"/"); ok {
		return relPath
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
	raw, _ := os.ReadFile(disksFilePath)
	return parseDisks(string(raw))
}

func parseDisks(text string) Disks {
	disks := Disks{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			disks = append(disks, disk{strings.Trim(line[1:len(line)-1], `"`), map[string]string{}})
		} else if key, value, ok := strings.Cut(line, "="); ok && len(disks) > 0 {
			disks[len(disks)-1].values[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), `"`)
		}
	}
	return disks
}

var (
	arrayDevicePattern = regexp.MustCompile(`^md(\d+)(?:p\d+)?$`)
	driveDevicePattern = regexp.MustCompile(`^(sd[a-z]+)\d*$`)
)

// FindDrive gives the drive behind a device: sdb for sdb1. "" for one that never spins down or isn't
// known.
func (disks Disks) FindDrive(device string) string {
	if match := arrayDevicePattern.FindStringSubmatch(device); match != nil {
		device = ""
		for _, disk := range disks {
			if disk.name == "disk"+match[1] {
				device = disk.values["device"]
				break
			}
		}
	}
	if match := driveDevicePattern.FindStringSubmatch(device); match != nil {
		return match[1]
	}
	return ""
}

// IsSpunDown says whether a drive is spun down. hdparm is asked about Unassigned Devices.
func (disks Disks) IsSpunDown(drive string) bool {
	if rotational, _ := os.ReadFile("/sys/block/" + drive + "/queue/rotational"); strings.TrimSpace(string(rotational)) == "0" {
		return false
	}
	for i := len(disks) - 1; i >= 0; i-- {
		if disks[i].values["device"] == drive {
			return disks[i].values["spundown"] == "1"
		}
	}
	output, _ := exec.Command("hdparm", "-C", "/dev/"+drive).Output()
	return strings.Contains(string(output), "standby")
}
