package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// Running commands, and being told to stop.

// told is done once this program is told to stop (SIGTERM): the array is
// stopping, the plugin is removed or the user stopped the task. Nothing is cut
// off by that but the commands that can take hours (see long).
var told, tell = context.WithCancel(context.Background())

var errStopping = errors.New("stopping, not finished")

// heedSignals makes a signal stop this program between two steps, never in one.
func heedSignals() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	// A closed task window is no reason to stop half way.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	go func() {
		for range signals {
			tell()
		}
	}()
}

func stopping() bool { return told.Err() != nil || unraid.Stopping() }

// goOn is asked before each step.
func goOn() error {
	if stopping() {
		return errStopping
	}
	return nil
}

// ---- Commands ----

// run runs a command and returns its output, or what it said went wrong.
func run(argv ...string) (string, error) {
	return output(exec.Command(argv[0], argv[1:]...))
}

func output(cmd *exec.Cmd) (string, error) {
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	if err == nil || errors.Is(err, exec.ErrWaitDelay) { // that: something it left running has its output open
		return out.String(), nil
	}
	return out.String(), failure(cmd, err, stderr.String(), out.String())
}

// failure is the first of what a command said that isn't empty, or else its name
// and exit code.
func failure(cmd *exec.Cmd, err error, said ...string) error {
	for _, s := range said {
		if s = strings.TrimSpace(s); s != "" {
			return errors.New(s)
		}
	}
	return fmt.Errorf("%s: %w", strings.Join(cmd.Args, " "), err)
}

// long is a command that is ended when this program is told to stop. Its error is
// then like any other, so what was begun can be undone.
func long(argv ...string) *exec.Cmd {
	cmd := exec.CommandContext(told, argv[0], argv[1:]...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second // then it is killed
	return cmd
}

// begin starts a command and gives the function that waits for it and says what
// went wrong, by what it wrote to stderr.
func begin(cmd *exec.Cmd) (wait func() error, err error) {
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() error {
		if err := cmd.Wait(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
			return failure(cmd, err, quietly(stderr.String()))
		}
		return nil
	}, nil
}

var chatter = regexp.MustCompile(`(?m)^At (subvol|snapshot) .*\n?`)

// quietly leaves out what btrfs send and receive write to stderr when all is well.
func quietly(said string) string { return strings.TrimSpace(chatter.ReplaceAllString(said, "")) }

// pipe runs send | receive.
func pipe(send, receive *exec.Cmd) error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	send.Stdout, receive.Stdin = w, r
	received, err := begin(receive)
	_ = r.Close()
	if err != nil {
		_ = w.Close()
		return err
	}
	sent, err := begin(send)
	_ = w.Close()
	if err == nil {
		err = sent()
	}
	// A receive that fails breaks the send too: its reason comes first.
	if e := received(); e != nil {
		return e
	}
	return err
}

func lines(out string) []string {
	return strings.FieldsFunc(out, func(r rune) bool { return r == '\n' })
}

// syslog says something in the server's log.
func syslog(format string, args ...any) {
	_, _ = run("logger", "-t", "snapshot-browser", "--", fmt.Sprintf(format, args...))
}

// ---- Files ----

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func isDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// lockFile takes a lock, held until it is closed or this program ends. how:
// syscall.LOCK_EX or LOCK_SH, with LOCK_NB to fail rather than wait.
func lockFile(name string, how int) (*os.File, error) {
	f, err := os.OpenFile(unraid.Run(name+".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	for {
		if err = syscall.Flock(int(f.Fd()), how); !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// staging is a name nobody else has, in dir: something is made under it, then
// renamed into place once complete. So nothing half done is ever at the final
// name, and nothing planted there can redirect it.
func staging(dir string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return dir + "/." + hex.EncodeToString(b)
}

// like gives a folder the owner and mode of another. false when that isn't there.
func like(dir, other string) bool {
	var st syscall.Stat_t
	if syscall.Stat(other, &st) != nil {
		return false
	}
	_ = os.Chown(dir, int(st.Uid), int(st.Gid))
	_ = syscall.Chmod(dir, st.Mode&0o7777)
	return true
}

// size writes a number of bytes as numfmt --to=iec does: 1.5G.
func size(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d", n)
	}
	f, unit := float64(n)/1024, 0
	for ; f >= 1024 && unit < 5; unit++ {
		f /= 1024
	}
	if f < 10 {
		return fmt.Sprintf("%.1f%c", math.Ceil(f*10)/10, "KMGTPE"[unit])
	}
	return fmt.Sprintf("%.0f%c", math.Ceil(f), "KMGTPE"[unit])
}

// counted(2, "snapshot") is "2 snapshots".
func counted(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// stamp is the time in the names given to what is made now.
func stamp() string { return time.Now().Format("20060102-150405") }
