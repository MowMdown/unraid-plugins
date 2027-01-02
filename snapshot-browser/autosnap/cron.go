package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// ======== When things run ========

var cronPartPattern = regexp.MustCompile(`^(?:\*|(\d{1,2})(?:-(\d{1,2}))?)(?:/(\d{1,2}))?$`)

// cronPart is one of a field: * or from-to (to is from for a single one), each step.
type cronPart struct {
	isAll             bool
	first, last, step int
}

func parseCronField(field string) ([]cronPart, bool) {
	parts := []cronPart{}
	for _, text := range strings.Split(field, ",") {
		match := cronPartPattern.FindStringSubmatch(text)
		if match == nil || match[3] != "" && match[1] != "" && match[2] == "" { // 5/2: a step needs a range
			return nil, false
		}
		parseNumber := func(text string, defaultValue int) int {
			if count, err := strconv.Atoi(text); err == nil {
				return count
			}
			return defaultValue
		}
		part := cronPart{isAll: match[1] == "", first: parseNumber(match[1], 0), step: parseNumber(match[3], 1)}
		part.last = parseNumber(match[2], part.first)
		if part.step < 1 || part.last < part.first {
			return nil, false
		}
		parts = append(parts, part)
	}
	return parts, true
}

// cronLimits: minute, hour, day, month and weekday (0 and 7 are Sunday).
var cronLimits = [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}

// isValidCron: five fields of numbers, * / - and , (cronOk in schedules.js is the same).
// Strict, as one bad line could cost the server its whole crontab.
func isValidCron(cronTime string) bool {
	fields := strings.Split(cronTime, " ")
	if len(fields) != len(cronLimits) {
		return false
	}
	for i, field := range fields {
		parts, isValid := parseCronField(field)
		if !isValid || slices.ContainsFunc(parts, func(part cronPart) bool {
			return !part.isAll && (part.first < cronLimits[i][0] || part.last > cronLimits[i][1])
		}) {
			return false
		}
	}
	return true
}

// fixCronSunday gives it with Sunday as 0 only, as not every cron takes 7 (5-7 becomes 0,5,6).
func fixCronSunday(cronTime string) string {
	fields := strings.Split(cronTime, " ")
	parts, _ := parseCronField(fields[4])
	if !slices.ContainsFunc(parts, func(part cronPart) bool { return !part.isAll && part.last == 7 }) {
		return cronTime
	}
	days := []string{}
	for _, part := range parts {
		if part.isAll {
			part.last = 6
		}
		for day := part.first; day <= part.last; day += part.step {
			if day := strconv.Itoa(day % 7); !slices.Contains(days, day) {
				days = append(days, day)
			}
		}
	}
	sort.Strings(days)
	fields[4] = strings.Join(days, ",")
	return strings.Join(fields, " ")
}

// listCronTimes lists what each field of a good one stands for.
func listCronTimes(cronTime string) (times [5][]int) {
	for i, field := range strings.Split(fixCronSunday(cronTime), " ") {
		parts, _ := parseCronField(field)
		for count := cronLimits[i][0]; count <= cronLimits[i][1]; count++ {
			if slices.ContainsFunc(parts, func(part cronPart) bool {
				if part.isAll {
					part.first, part.last = cronLimits[i][0], cronLimits[i][1]
				}
				return count >= part.first && count <= part.last && (count-part.first)%part.step == 0
			}) {
				times[i] = append(times[i], count)
			}
		}
	}
	return times
}

// isValidTimer: 5 minutes or more between two runs (tooOften in schedules.js is the same).
func isValidTimer(cronTime string) bool {
	if !isValidCron(cronTime) {
		return false
	}
	minutes := listCronTimes(cronTime)[0]
	for i, minute := range append(minutes[1:], minutes[0]+60) {
		if minute-minutes[i] < 5 {
			return false
		}
	}
	return true
}

// lastCronTime is the last time it came, up to beforeTime; 0 when it never does (February 31).
func lastCronTime(cronTime string, beforeTime time.Time) int64 {
	times, fields := listCronTimes(cronTime), strings.Split(cronTime, " ")
	// With both a day and a weekday, cron takes either.
	isEitherEnough := fields[2][0] != '*' && fields[4][0] != '*'
	year, month, dayNumber := beforeTime.Date()
	for daysBack := range 8*366 + 1 { // February 29 can be 8 years apart
		date := time.Date(year, month, dayNumber-daysBack, 12, 0, 0, 0, beforeTime.Location())
		isOnDate, isOnWeekday := slices.Contains(times[2], date.Day()), slices.Contains(times[4], int(date.Weekday()))
		if !slices.Contains(times[3], int(date.Month())) || !(isOnDate && isOnWeekday || isEitherEnough && (isOnDate || isOnWeekday)) {
			continue
		}
		for _, hour := range slices.Backward(times[1]) {
			for _, minute := range slices.Backward(times[0]) {
				if cronTime := time.Date(year, month, dayNumber-daysBack, hour, minute, 0, 0, beforeTime.Location()); !cronTime.After(beforeTime) {
					return cronTime.Unix()
				}
			}
		}
	}
	return 0
}

// cronPeriod is the period closest to how often it comes.
func cronPeriod(cronTime string) string {
	times, fields := listCronTimes(cronTime), strings.Split(cronTime, " ")
	switch {
	case len(times[0]) > 1:
		return "frequent"
	case len(times[1]) > 1:
		return "hourly"
	case len(times[4]) == 1 && fields[2] == "*":
		return "weekly"
	case len(times[2]) == 1 && fields[4] == "*":
		return "monthly"
	}
	return "daily"
}

// writeScheduleCron writes the cron line of the scheduled snapshots, then replications.
func (s Settings) writeScheduleCron() error {
	return os.WriteFile(unraid.ConfigPath(unraid.Plugin+".cron"), []byte(s.scheduleCronLine()), 0o644)
}

// scheduleCronLine is that line: on the cron schedule of Policy Engine, every 15 minutes without one.
// Replication goes on in the background, as a long send must not hold up snapshots.
func (s Settings) scheduleCronLine() string {
	return fmt.Sprintf("# %s scheduled snapshots\n%s %s --quiet >/dev/null 2>&1; %[3]s replicate --quiet >/dev/null 2>&1 &\n",
		unraid.Plugin, fixCronSunday(cmp.Or(s.SanoidCron, sanoidCronFile)), unraid.EnginePath())
}

func cronLine(cronTime, command string) string {
	return fmt.Sprintf("%s %s %s --quiet >/dev/null 2>&1\n", fixCronSunday(cronTime), unraid.EnginePath(), command)
}

// writeCronFile writes <name>.cron, or removes it when there are no lines.
func writeCronFile(name string, lines []string) error {
	filePath := unraid.ConfigPath(name + ".cron")
	if len(lines) == 0 {
		if err := os.Remove(filePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return os.WriteFile(filePath, []byte("# "+unraid.Plugin+" runs "+name+"\n"+strings.Join(lines, "")), 0o644)
}
