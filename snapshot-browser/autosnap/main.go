// autosnap is the engine of snapshot-browser: everything the plugin does. Cron runs its
// schedules, as it would sanoid, and the pages send it what is clicked and draw what it
// answers.
//
// For cron, and to run by hand:
//
//	autosnap [options]            takes the scheduled snapshots that are due, and prunes
//	                              those past the counts of their policy
//	autosnap replicate [options]  does the scheduled replications that are due
//	autosnap sanoid [options]     lets sanoid do the pools that are left to it
//
//	-n, --dry-run   say what would be done, change nothing
//	--job <name>    one saved schedule now, even one that is off: <pool>/<name>, and for
//	                a replication <pool>/<name>><target>
//	--quiet         no output but the log
//
// For the plugin itself:
//
//	autosnap request         answers a page: its fields, form-encoded, on stdin, and
//	                         JSON on stdout (request.go)
//	autosnap task <request>  does what takes long, in one of Unraid's task windows
//	autosnap serve <server>  answers a remote server that logs in here (serve.go)
//	autosnap install         writes what is kept outside the plugin's folders: the keys
//	                         of the servers that may log in, and the cron line for sanoid
//	autosnap remove          stops everything and takes those keys away again
//	autosnap start           the array was started
//	autosnap stop            the array is stopping: stops everything within 20 seconds
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

const stopWait = 20 * time.Second

func main() {
	args := os.Args[1:]
	command := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	heedSignals()
	if do, ok := map[string]func(*runner) int{"": (*runner).snapshots, "replicate": (*runner).replicate, "sanoid": (*runner).sanoid}[command]; ok {
		os.Exit(newRun(command, args).run(do))
	}
	if err := plugin(command, args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newRun(command string, args []string) *runner {
	r := &runner{out: os.Stdout}
	f := flag.NewFlagSet(strings.TrimSpace("autosnap "+command), flag.ExitOnError)
	f.BoolVar(&r.dry, "n", false, "the same as --dry-run")
	f.BoolVar(&r.dry, "dry-run", false, "say what would be done, change nothing")
	f.BoolVar(&r.quiet, "quiet", false, "no output but the log")
	if command != "sanoid" {
		f.StringVar(&r.only, "job", "", "one saved schedule now, even one that is off, by its `name`")
	}
	_ = f.Parse(args)
	if f.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unknown argument %s\n", f.Arg(0))
		os.Exit(2)
	}
	return r
}

// run does it. Cron throws away what is printed, so whatever ends it early goes in the log.
func (r *runner) run(do func(*runner) int) (code int) {
	defer func() {
		if wrong := recover(); wrong != nil {
			r.say("ERROR %v", wrong)
			code = 1
		}
	}()
	if err := checkSaved(); err != nil {
		r.say("ERROR %v", err)
		return 1
	}
	return do(r)
}

func plugin(command string, args []string) error {
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	switch command {
	case "request":
		form, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		return runRequest(string(form))
	case "task":
		if err := runTask(arg); err != nil {
			return fmt.Errorf("Error: %w", err)
		}
		return nil
	case "serve":
		if err := serve(arg, os.Getenv("SSH_ORIGINAL_COMMAND")); err != nil {
			return fmt.Errorf("snapshot-browser: %w", err)
		}
		return nil
	case "install":
		if err := checkSaved(); err != nil {
			return err
		}
		return errors.Join(syncAuthorizedKeys(loadRemotes().Accept), loadSettings().writeSanoidCron())
	case "remove":
		stopRuns(stopWait)
		return syncAuthorizedKeys(nil)
	case "start":
		arrayStarted()
		return nil
	case "stop":
		err := unraid.SetStopping(true)
		stopRuns(stopWait)
		return err
	}
	return fmt.Errorf("unknown command %s", command)
}
