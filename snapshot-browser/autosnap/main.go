// autosnap is the policy engine of snapshot-browser: it takes the scheduled
// autosnap_ snapshots that are due and prunes the ones past the counts of their
// policy. Cron runs it every 15 minutes, as it would sanoid:
//
//	autosnap [-n|--dry-run] [--job pool/name] [--quiet]
//
// Everything else of the plugin asks it, so the rules are only here. JSON goes
// in on stdin and comes out on stdout; an error goes to stderr, with exit code 1.
//
//	autosnap schedules                what schedules.json says, and the default policies
//	autosnap save                     checks {policies, jobs, repls} and saves it
//	autosnap policies <pool>          [rel...] => the policy each one goes by
//	autosnap times <period> <now>     [{name, taken}...] => when each autosnap was
//	                                  taken, and when the period <now> is in began
//	autosnap expired                  what is past its counts, see expireRequest
//	autosnap name <zfs|btrfs> <period>  the name for an autosnap taken now (plain text)
//	autosnap asleep <key> <pool>...   the pools' sleeping disks, and whether that
//	                                  was asked before with this key
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

var commands = map[string]func(args []string) (any, error){
	"schedules": func([]string) (any, error) { return allSchedules() },
	"save":      save,
	"policies":  policies,
	"times":     times,
	"expired":   expiredOf,
	"asleep":    asleep,
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		os.Exit(runMain(args))
	}
	if args[0] == "name" {
		if len(args) != 3 || !slices.Contains(periods, args[2]) {
			fatal(errors.New("usage: autosnap name <zfs|btrfs> <period>"))
		}
		fmt.Println(autosnapName(time.Now(), args[2], args[1]))
		return
	}
	command, ok := commands[args[0]]
	if !ok {
		fatal(fmt.Errorf("unknown command %s", args[0]))
	}
	answer, err := command(args[1:])
	if err != nil {
		fatal(err)
	}
	e := json.NewEncoder(os.Stdout)
	e.SetEscapeHTML(false)
	if err := e.Encode(answer); err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

func runMain(args []string) int {
	r := &runner{}
	f := flag.NewFlagSet("autosnap", flag.ExitOnError)
	f.BoolVar(&r.dry, "n", false, "the same as --dry-run")
	f.BoolVar(&r.dry, "dry-run", false, "say what would be done, change nothing")
	f.BoolVar(&r.quiet, "quiet", false, "no output but the log")
	f.StringVar(&r.only, "job", "", "one saved schedule (`pool/name`) now, even one that is off")
	_ = f.Parse(args)
	if f.NArg() > 0 {
		fatal(fmt.Errorf("unknown argument %s", f.Arg(0)))
	}
	return r.run()
}

func input(v any) error {
	if err := json.NewDecoder(os.Stdin).Decode(v); err != nil {
		return fmt.Errorf("bad input: %w", err)
	}
	return nil
}

func allSchedules() (any, error) {
	s, _ := loadSchedules()
	return struct {
		*Schedules
		Defaults Policies `json:"defaults"`
	}{s, defaultPolicies}, nil
}

func save([]string) (any, error) {
	var l lists
	if err := input(&l); err != nil {
		return nil, err
	}
	if err := saveSchedules(l); err != nil {
		return nil, err
	}
	return allSchedules()
}

// policies: rel => the policy of the schedule that covers it, off when that
// schedule is. One no schedule covers is left out.
func policies(args []string) (any, error) {
	var rels []string
	if len(args) != 1 {
		return nil, errors.New("usage: autosnap policies <pool>")
	}
	if err := input(&rels); err != nil {
		return nil, err
	}
	type policy struct {
		Name string `json:"name"`
		Keep Keep   `json:"keep"`
		Off  bool   `json:"off"`
	}
	s, _ := loadSchedules()
	of := map[string]policy{}
	for _, rel := range rels {
		if j := jobFor(s.Jobs, args[0], rel); j != nil {
			of[rel] = policy{j.Policy, j.Keep, !j.Enabled}
		}
	}
	return of, nil
}

func times(args []string) (any, error) {
	var snaps []Snap
	if len(args) != 2 || !slices.Contains(periods, args[0]) {
		return nil, errors.New("usage: autosnap times <period> <now>")
	}
	now, err := strconv.ParseInt(args[1], 10, 64)
	if err != nil {
		return nil, err
	}
	if err := input(&snaps); err != nil {
		return nil, err
	}
	taken := map[string]int64{}
	for _, s := range snaps {
		if _, t, ok := s.autosnap(); ok {
			taken[s.Name] = t
		}
	}
	return object{"since": periodStart(args[0], time.Unix(now, 0)), "times": taken}, nil
}

// expireRequest: which of Snaps are past the counts in Keep. Replication asks
// this for its copies.
type expireRequest struct {
	Keep  Keep `json:"keep"`
	Snaps []struct {
		Snap
		Kept bool `json:"kept"` // a base or held: never listed
	} `json:"snaps"`
	Period  string `json:"period"`   // only those of this period
	Short   bool   `json:"short"`    // only those with a short name, which sanoid never prunes
	InOrder bool   `json:"in_order"` // Snaps are oldest first, with no times
}

func expiredOf([]string) (any, error) {
	var q expireRequest
	if err := input(&q); err != nil {
		return nil, err
	}
	snaps := []Snap{}
	for _, s := range q.Snaps {
		s.held = s.Kept
		period, _, _ := s.autosnap()
		if (q.Period == "" || q.Period == period) && (!q.Short || shortRe.MatchString(s.Name)) {
			snaps = append(snaps, s.Snap)
		}
	}
	return expired(q.Keep, snaps, q.InOrder), nil
}

func asleep(args []string) (any, error) {
	if len(args) < 2 {
		return nil, errors.New("usage: autosnap asleep <key> <pool>...")
	}
	pools, disks := mountedPools(), []string{}
	for _, id := range args[1:] {
		if p, ok := findPool(pools, id); ok {
			disks = append(disks, p.sleeping()...)
		}
	}
	slices.Sort(disks)
	disks = slices.Compact(disks)
	return object{"disks": disks, "before": asleepBefore(args[0], len(disks) > 0)}, nil
}
