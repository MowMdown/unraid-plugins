package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// arrayStarted lets the scheduled runs go again, after taking away the copies left
// unfinished by a crash or power loss.
func arrayStarted() {
	_ = unraid.SetStopping(false)
	unraid.RestoreCron()
	tops := []string{}
	for _, p := range mountedPools() {
		if p.FS == "btrfs" {
			tops = append(tops, p.top())
		}
	}
	cleanIncomplete(tops...)
}

// stopRuns stops all that this program has going, so the pools can unmount: runs, sends,
// receives for remote servers, and tasks. Each gets a SIGTERM and stops between two
// steps, or takes back the copy it was sending. What is still going after wait is
// killed, with all it started, so this never holds up stopping the array for longer.
func stopRuns(wait time.Duration) {
	// The logins kept open to remote servers close last, once nothing uses them.
	defer closeLogins()
	ours := []int{}
	for _, p := range processes() {
		if p.ours {
			ours = append(ours, p.pid)
			_ = syscall.Kill(p.pid, syscall.SIGTERM)
		}
	}
	for end := time.Now().Add(wait); ; time.Sleep(200 * time.Millisecond) {
		now := processes()
		left := slices.DeleteFunc(slices.Clone(now), func(p process) bool {
			// One a page asks for now ends by itself: it finds the array stopping.
			return !p.ours || p.request && !slices.Contains(ours, p.pid)
		})
		if len(left) == 0 {
			return
		}
		if time.Now().Before(end) {
			continue
		}
		syslog("something still going after %s; killing it", wait)
		kill := []int{}
		for _, p := range left {
			kill = append(kill, p.pid)
		}
		// Listed before anything ends: what loses its parent isn't found under it.
		for i := 0; i < len(kill); i++ {
			for _, p := range now {
				if p.parent == kill[i] && !slices.Contains(kill, p.pid) {
					kill = append(kill, p.pid)
				}
			}
		}
		for _, pid := range kill {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		return
	}
}

type process struct {
	pid, parent int
	ours        bool // it runs this program, and isn't this one
	request     bool // for a page
}

func processes() []process {
	list := []process{}
	me, _ := os.Stat("/proc/self/exe")
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range dirs {
		stat, err := os.ReadFile(dir + "/stat")
		// <pid> (<name>) <state> <parent>, and a name can have spaces and brackets.
		after := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
		if err != nil || len(after) < 2 || after[0] == "Z" {
			continue
		}
		p := process{}
		p.pid, _ = strconv.Atoi(filepath.Base(dir))
		p.parent, _ = strconv.Atoi(after[1])
		if exe, err := os.Stat(dir + "/exe"); err == nil && me != nil && p.pid != os.Getpid() {
			args, _ := os.ReadFile(dir + "/cmdline")
			words := strings.Split(string(args), "\x00")
			p.ours, p.request = os.SameFile(exe, me), len(words) > 1 && words[1] == "request"
		}
		list = append(list, p)
	}
	return list
}
