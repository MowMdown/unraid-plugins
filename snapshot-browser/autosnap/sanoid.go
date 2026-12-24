package main

import (
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// Sanoid: a zfs pool can leave taking and pruning its snapshots to sanoid, which the
// user installs and autosnap sanoid runs. Snapshot schedules then skip that pool, and its
// table shows what sanoid.conf keeps. That file is only written by its editor on the
// Schedules tab. Received copies stay with their replication schedule, as on any pool.

const (
	sanoidConfFile = "/etc/sanoid/sanoid.conf"
	sanoidCron     = "*/15 * * * *"

	// The settings sanoid 2.3 knows, for when its own list (sanoid.defaults.conf, beside
	// sanoid.conf) can't be read.
	sanoidKeys = "path recursive use_template process_children_only skip_children pre_snapshot_script " +
		"post_snapshot_script pre_pruning_script pruning_script script_timeout " +
		"no_inconsistent_snapshot force_post_snapshot_script frequent_period autoprune frequently " +
		"hourly daily weekly monthly yearly prune_defer autosnap hourly_min daily_hour daily_min " +
		"weekly_wday weekly_hour weekly_min monthly_mday monthly_hour monthly_min yearly_mon " +
		"yearly_mday yearly_hour yearly_min monitor monitor_dont_warn monitor_dont_crit " +
		"frequently_warn frequently_crit hourly_warn hourly_crit daily_warn daily_crit weekly_warn " +
		"weekly_crit monthly_warn monthly_crit yearly_warn yearly_crit capacity_warn capacity_crit"
)

// sanoidDefaults are the values it comes with, for then too.
var sanoidDefaults = section{"hourly": "48", "daily": "90", "monthly": "6", "autosnap": "yes", "autoprune": "yes"}

// sanoidConfOK: a path sanoid.conf can be read from. Sanoid takes a folder (--configdir),
// so the file always has this name.
func sanoidConfOK(file string) bool {
	return filepath.IsAbs(file) && filepath.Clean(file) == file && filepath.Base(file) == "sanoid.conf" &&
		!strings.ContainsAny(file, "\x00\n")
}

// ---- When it runs ----

var cronPartRe = regexp.MustCompile(`^(?:\*|(\d{1,2})(?:-(\d{1,2}))?)(?:/(\d{1,2}))?$`)

// cronPart is one of a field: * or from-to (to is from for a single one), each step.
type cronPart struct {
	all            bool
	from, to, step int
}

func cronParts(field string) ([]cronPart, bool) {
	list := []cronPart{}
	for _, text := range strings.Split(field, ",") {
		m := cronPartRe.FindStringSubmatch(text)
		if m == nil || m[3] != "" && m[1] != "" && m[2] == "" { // 5/2: a step needs a range
			return nil, false
		}
		number := func(s string, none int) int {
			if n, err := strconv.Atoi(s); err == nil {
				return n
			}
			return none
		}
		p := cronPart{all: m[1] == "", from: number(m[1], 0), step: number(m[3], 1)}
		p.to = number(m[2], p.from)
		if p.step < 1 || p.to < p.from {
			return nil, false
		}
		list = append(list, p)
	}
	return list, true
}

// cronOK: five fields of numbers, * / - and , (cronOk in schedules.js is the same).
// Strict, as one bad line could cost the server its whole crontab.
func cronOK(when string) bool {
	fields := strings.Split(when, " ")
	limits := [][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	if len(fields) != len(limits) {
		return false
	}
	for i, f := range fields {
		parts, good := cronParts(f)
		if !good || slices.ContainsFunc(parts, func(p cronPart) bool { return !p.all && (p.from < limits[i][0] || p.to > limits[i][1]) }) {
			return false
		}
	}
	return true
}

// cronDays gives it with Sunday as 0 only: not every cron takes 7, least of all in a range
// (5-7 becomes 0,5,6).
func cronDays(when string) string {
	fields := strings.Split(when, " ")
	parts, _ := cronParts(fields[4])
	if !slices.ContainsFunc(parts, func(p cronPart) bool { return !p.all && p.to == 7 }) {
		return when
	}
	days := []string{}
	for _, p := range parts {
		if p.all {
			p.to = 6
		}
		for d := p.from; d <= p.to; d += p.step {
			if day := strconv.Itoa(d % 7); !slices.Contains(days, day) {
				days = append(days, day)
			}
		}
	}
	sort.Strings(days)
	fields[4] = strings.Join(days, ",")
	return strings.Join(fields, " ")
}

// writeSanoidCron writes the cron line that runs sanoid, there only while a pool is left to
// it and there is a cron schedule.
func (s Settings) writeSanoidCron() error {
	file := unraid.Config("sanoid.cron")
	if len(s.Sanoid) == 0 || s.SanoidCron == "" {
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	line := fmt.Sprintf("# %s runs sanoid\n%s %s sanoid --quiet >/dev/null 2>&1\n", unraid.Plugin, cronDays(s.SanoidCron), unraid.Engine())
	return os.WriteFile(file, []byte(line), 0o644)
}

// ---- sanoid.conf ----

// section is one of the file: setting => value. As in sanoid, the first of two equal
// settings counts.
type section map[string]string

type conf []namedSection

type namedSection struct {
	name string
	section
}

func (c conf) get(name string) (section, bool) {
	for _, s := range c {
		if s.name == name {
			return s.section, true
		}
	}
	return nil, false
}

var (
	lineEndRe = regexp.MustCompile(`\r\n|\r|\n`)
	sectionRe = regexp.MustCompile(`^\[\s*(.+?)\s*\]$`)
	settingRe = regexp.MustCompile(`^([^=]+?)\s*=\s*(.*)$`)
)

func parseConf(text string) (conf, error) {
	c := conf{}
	var in section
	for i, l := range lineEndRe.Split(text, -1) {
		l = strings.TrimSpace(l)
		if l == "" || l[0] == '#' || l[0] == ';' {
			continue
		}
		if m := sectionRe.FindStringSubmatch(l); m != nil {
			var there bool
			if in, there = c.get(m[1]); !there {
				in = section{}
				c = append(c, namedSection{m[1], in})
			}
		} else if m := settingRe.FindStringSubmatch(l); m != nil && in != nil {
			if _, there := in[m[1]]; !there {
				in[m[1]] = m[2]
			}
		} else {
			return nil, fmt.Errorf("line %d is not understood", i+1)
		}
	}
	return c, nil
}

// defaultsBeside is the [template_default] of the sanoid.defaults.conf beside a
// sanoid.conf, nil when there is none.
func defaultsBeside(file string) section {
	raw, _ := os.ReadFile(filepath.Dir(file) + "/sanoid.defaults.conf")
	c, _ := parseConf(string(raw))
	s, _ := c.get("template_default")
	return s
}

var commaRe = regexp.MustCompile(`\s*,\s*`)

func (s section) templates() []string {
	return slices.DeleteFunc(commaRe.Split(strings.TrimSpace(s["use_template"]), -1), func(t string) bool { return t == "" })
}

// checkConf says what would stop sanoid from running with this as its sanoid.conf: a line
// it can't read, or a setting it doesn't know.
func checkConf(text, file string) error {
	known := defaultsBeside(file)
	if known == nil {
		known = section{}
		for _, key := range strings.Fields(sanoidKeys) {
			known[key] = ""
		}
	}
	c, err := parseConf(text)
	if err != nil {
		return err
	}
	for _, s := range c {
		for key := range s.section {
			if _, ok := known[key]; !ok {
				return fmt.Errorf("[%s] sets %s, which sanoid does not know", s.name, key)
			}
		}
		for _, t := range s.templates() {
			if _, ok := c.get("template_" + t); !ok {
				return fmt.Errorf("[%s] uses template %s, but there is no [template_%s]", s.name, t, t)
			}
		}
	}
	return nil
}

func readConf(file string) (string, error) {
	st, err := os.Stat(file)
	switch {
	case err != nil || !st.Mode().IsRegular():
		return "", fmt.Errorf("%s is not there", file)
	case st.Size() > 1<<20:
		return "", fmt.Errorf("%s is too big", file)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("%s cannot be read", file)
	}
	return string(raw), nil
}

// writeConf replaces the file all at once, as sanoid may read it any minute. A link stays
// one: the file it leads to is replaced.
func writeConf(file, text string) error {
	real, err := filepath.EvalSymlinks(file)
	var st syscall.Stat_t
	if err == nil {
		err = syscall.Stat(real, &st)
	}
	tmp := real + ".snapshot-browser"
	if err == nil {
		err = os.WriteFile(tmp, []byte(text), 0o600)
	}
	if err == nil {
		_ = os.Chown(tmp, int(st.Uid), int(st.Gid))
		_ = os.Chmod(tmp, os.FileMode(st.Mode&0o777))
		if err = os.Rename(tmp, real); err != nil {
			_ = os.Remove(tmp)
		}
	}
	if err != nil {
		return fmt.Errorf("Cannot save %s: %w", file, err)
	}
	return nil
}

func yes(v string) bool {
	return slices.Contains([]string{"1", "true", "yes", "on"}, strings.ToLower(v))
}

// sanoidPolicies gives what sanoid.conf says of datasets (full names, those there are).
// One it leaves alone is not in it.
func sanoidPolicies(file string, datasets []string) (map[string]*policy, error) {
	text, err := readConf(file)
	if err != nil {
		return nil, err
	}
	c, err := parseConf(text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	defaults := defaultsBeside(file)
	if defaults == nil {
		defaults = sanoidDefaults
	}
	return c.resolve(defaults, datasets), nil
}

// covers is what applies to a dataset.
type covers struct {
	set          section
	template     string // the ones used
	childrenOnly bool
	withParent   bool // taken with its parent's (recursive = zfs), whatever autosnap says
	taken        bool
}

// resolve does what sanoid's own init does: sections in order, each from the defaults, its
// templates and its own values, then handed down to what is inside it. A later section for
// one of those changes only what it sets.
func (c conf) resolve(defaults section, datasets []string) map[string]*policy {
	// Not taken from a template, nor handed down.
	plain := func(to, from section) {
		for key, value := range from {
			switch key {
			case "use_template", "recursive", "skip_children", "process_children_only", "path":
			default:
				to[key] = value
			}
		}
	}
	base, _ := c.get("template_default")
	of := map[string]covers{}
	for _, s := range c {
		if strings.HasPrefix(s.name, "template_") {
			continue
		}
		path := s.name
		if s.section["path"] != "" {
			path = s.section["path"]
		}
		was, known := of[path]
		now := covers{set: section{}, template: was.template, childrenOnly: was.childrenOnly, withParent: was.withParent}
		if known {
			plain(now.set, was.set)
		} else {
			plain(now.set, defaults)
			plain(now.set, base)
			only, set := base["process_children_only"]
			if !set {
				only = defaults["process_children_only"]
			}
			now.childrenOnly = yes(only)
		}
		used := s.templates()
		for _, t := range used {
			template, _ := c.get("template_" + t)
			plain(now.set, template)
			if only, set := template["process_children_only"]; set {
				now.childrenOnly = yes(only)
			}
		}
		plain(now.set, s.section)
		if len(used) > 0 {
			now.template = strings.Join(used, ", ")
		}
		now.taken = now.withParent || yes(now.set["autosnap"])
		if only, set := s.section["process_children_only"]; set {
			now.childrenOnly = yes(only)
		}
		of[path] = now

		recursive := s.section["recursive"]
		zfs := strings.Contains(strings.ToLower(recursive), "zfs")
		skip := !zfs && yes(s.section["skip_children"])
		if !zfs && !skip && !yes(recursive) {
			continue
		}
		for _, ds := range datasets {
			if !strings.HasPrefix(ds, path+"/") {
				continue
			}
			if skip {
				delete(of, ds)
				continue
			}
			in := now
			in.withParent, in.childrenOnly = zfs && now.taken, of[ds].childrenOnly
			of[ds] = in
		}
	}
	policies := map[string]*policy{}
	for _, ds := range datasets {
		now, known := of[ds]
		if !known || now.childrenOnly {
			continue
		}
		prune := yes(now.set["autoprune"])
		var keep Keep
		for _, p := range periods {
			key := p
			if p == "frequent" {
				key = "frequently"
			}
			n, _ := strconv.Atoi(now.set[key])
			*keep.count(p) = max(0, n)
		}
		name := now.template
		if name == "" {
			name = "sanoid.conf"
		}
		policies[ds] = &policy{Name: name, Keep: keep, Off: !now.taken && !prune, Prune: &prune, By: "sanoid"}
	}
	return policies
}

// strays are the mounted zfs pools not picked that a sanoid.conf covers too. Sanoid and the
// schedules here would both prune them.
func strays(file string, picked []string, pools []Pool) error {
	list := []string{}
	for _, p := range pools {
		if p.FS != "zfs" || slices.Contains(picked, p.ID) {
			continue
		}
		out, err := run("zfs", "list", "-H", "-o", "name", "-t", "filesystem,volume", "-r", p.Root)
		if err != nil {
			return err
		}
		policies, err := sanoidPolicies(file, lines(out))
		if err != nil {
			return err
		}
		for _, one := range policies {
			if !one.Off {
				list = append(list, p.ID)
				break
			}
		}
	}
	if len(list) > 0 {
		return strayPools(list)
	}
	return nil
}

type strayPools []string

func (s strayPools) Error() string { return "also covers " + strings.Join(s, ", ") }

// addSanoid gives each item sanoid takes snapshots of its policy. A sanoid.conf that can't
// be read shows on the Schedules tab.
func (p Pool) addSanoid(items Items, file string) {
	names := []string{}
	for _, it := range items {
		names = append(names, p.dataset(it.Rel))
	}
	policies, _ := sanoidPolicies(file, names)
	for _, it := range items {
		if !it.Recv && it.Prev == "" {
			it.Policy = policies[p.dataset(it.Rel)]
		}
	}
}

// ---- Running it ----

func sanoidProgram() (string, error) {
	for _, dir := range unraid.Programs {
		if st, err := os.Stat(dir + "/sanoid"); err == nil && st.Mode()&0o111 != 0 && !st.IsDir() {
			return dir + "/sanoid", nil
		}
	}
	return "", errors.New("sanoid is not installed")
}

// askSanoid asks it what a run now would do. With --readonly it changes nothing and runs no
// scripts; its cache and locks go in a folder of their own, so a run of sanoid itself never
// meets them. said is also what it said when it failed.
func askSanoid(file string) (said string, err error) {
	program, err := sanoidProgram()
	if err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp("", "snapshot-browser-sanoid.")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	cmd := long(program, "--configdir", filepath.Dir(file), "--cache-dir", tmp+"/cache", "--run-dir", tmp+"/run",
		"--take-snapshots", "--prune-snapshots", "--readonly", "--verbose")
	late := time.AfterFunc(time.Minute, func() { _ = cmd.Process.Kill() })
	out, err := cmd.CombinedOutput()
	if !late.Stop() {
		out = append(out, "\nsanoid took more than a minute and was stopped"...)
	}
	if said = sanoidSaid(string(out)); said == "" {
		said = "Nothing to take or prune now"
	}
	return said, err
}

// runSanoid lets it take and prune what is due.
func runSanoid(file string) (said string, err error) {
	program, err := sanoidProgram()
	if err != nil {
		return "", err
	}
	out, err := exec.Command(program, "--configdir", filepath.Dir(file), "--cron", "--verbose").CombinedOutput()
	return sanoidSaid(string(out)), err
}

var (
	takingRe  = regexp.MustCompile(`^taking snapshot ([^@]+)@(\S+)(.*)$`)
	pruningRe = regexp.MustCompile(`^INFO: pruning ([^@\s]+)@(\S+)`)
	ownNoteRe = regexp.MustCompile(`^INFO: (taking|pruning) snapshots|^INFO: .*cache`)
)

// sanoidSaid puts what sanoid printed as a run here says it, leaving out its notes on its
// own cache.
func sanoidSaid(out string) string {
	said := []string{}
	for _, l := range lines(out) {
		l = strings.TrimSpace(l)
		if m := takingRe.FindStringSubmatch(l); m != nil {
			said = append(said, m[1]+": take "+m[2]+m[3])
		} else if m := pruningRe.FindStringSubmatch(l); m != nil {
			said = append(said, m[1]+": prune "+m[2])
		} else if l != "" && !ownNoteRe.MatchString(l) {
			said = append(said, l)
		}
	}
	return strings.Join(said, "\n")
}

// sanoid is a run of it by cron, if it is installed and a zfs pool is left to it.
func (r *runner) sanoid() int {
	set, pools := loadSettings(), mountedPools()
	_, err := sanoidProgram()
	if err != nil || !slices.ContainsFunc(pools, set.bySanoid) {
		return 0
	}
	done, ok := r.start("autosanoid", "sanoid is still running; skipping")
	if !ok {
		return 0
	}
	defer done()
	if err := strays(set.SanoidConf, set.Sanoid, pools); err != nil {
		if also := (strayPools)(nil); errors.As(err, &also) {
			err = fmt.Errorf("not run: %s %w, which snapshot-browser manages", set.SanoidConf, err)
		}
		r.say("sanoid: ERROR %v", err)
		return 1
	}
	do := runSanoid
	if r.dry {
		do = askSanoid
	}
	said, err := do(set.SanoidConf)
	for _, l := range lines(said) {
		r.say("sanoid: %s", l)
	}
	if err != nil {
		r.say("sanoid: ERROR %v", err)
		return 1
	}
	if !r.quiet {
		r.say("sanoid: ok")
	}
	return 0
}

// ---- The Schedules tab ----

// setSanoid: which zfs pools leave their snapshots to sanoid, where its sanoid.conf is, and
// when it runs. One that isn't mounted now stays as it was.
func setSanoid(q *request) (any, error) {
	set := loadSettings()
	was := set.Sanoid
	set.Sanoid = []string{}
	if err := q.read("pools", &set.Sanoid); err != nil {
		return nil, err
	}
	if set.SanoidConf = strings.TrimSpace(q.Get("conf")); set.SanoidConf == "" {
		set.SanoidConf = sanoidConfFile
	}
	set.SanoidCron = strings.Join(strings.Fields(q.Get("cron")), " ")
	if !sanoidConfOK(set.SanoidConf) {
		return nil, errors.New("Give the full path of a file named sanoid.conf")
	}
	if set.SanoidCron != "" && !cronOK(set.SanoidCron) {
		return nil, errors.New("Give the cron schedule as five fields of numbers, * / - and , such as " + sanoidCron)
	}
	more := false
	for _, id := range set.Sanoid {
		p, mounted := findPool(q.pools, id)
		if mounted && p.FS != "zfs" || !mounted && !slices.Contains(was, id) {
			return nil, fmt.Errorf("%s is not a zfs pool", id)
		}
		more = more || !slices.Contains(was, id)
	}
	// Not without one: then nothing would take its snapshots.
	if _, err := readConf(set.SanoidConf); more && err != nil {
		return nil, fmt.Errorf("%w. Set up sanoid first", err)
	}
	if len(set.Sanoid) > 0 {
		if err := strays(set.SanoidConf, set.Sanoid, q.pools); err != nil {
			if also := (strayPools)(nil); errors.As(err, &also) {
				err = fmt.Errorf("%s %w. Set it to sanoid too, or take it out of the file", set.SanoidConf, err)
			}
			return nil, err
		}
	}
	if err := set.save(); err != nil {
		return nil, err
	}
	if err := set.writeSanoidCron(); err != nil {
		return nil, fmt.Errorf("Cannot save the cron schedule: %w", err)
	}
	unraid.UpdateCron()
	// Back here: our own pruning keeps the bases, so their holds go.
	for _, id := range was {
		if p, mounted := findPool(q.pools, id); mounted && !slices.Contains(set.Sanoid, id) {
			releaseSent(p.Root, ".")
		}
	}
	return ok, nil
}

// The editor of sanoid.conf. md5 is of the text it was opened with, so a change made
// elsewhere since is not lost.
type confAnswer struct {
	Text string `json:"text"`
	MD5  string `json:"md5"`
	Path string `json:"path"`
}

func confText(file, text string) confAnswer {
	sum := md5.Sum([]byte(text))
	return confAnswer{text, hex.EncodeToString(sum[:]), file}
}

func sanoidConf(*request) (any, error) {
	file := loadSettings().SanoidConf
	text, err := readConf(file)
	if err != nil {
		return nil, err
	}
	return confText(file, text), nil
}

func saveSanoidConf(q *request) (any, error) {
	file := loadSettings().SanoidConf
	text, err := readConf(file)
	if err == nil && confText(file, text).MD5 != q.Get("was") {
		return nil, fmt.Errorf("%s was changed since you opened it. Copy your changes, then open it again", file)
	}
	text = strings.TrimRight(lineEndRe.ReplaceAllString(q.Get("text"), "\n"), " \t\n\x00\x0b") + "\n"
	if err == nil {
		err = checkConf(text, file)
	}
	if err == nil {
		err = writeConf(file, text)
	}
	if err != nil {
		return nil, fmt.Errorf("Not saved: %w", err)
	}
	return confText(file, text), nil
}

// ranAnswer is what a run said.
type ranAnswer struct {
	OK  bool   `json:"ok"`
	Out string `json:"out"`
}

func previewSanoid(*request) (any, error) {
	said, err := askSanoid(loadSettings().SanoidConf)
	if said == "" && err != nil {
		return nil, err
	}
	return ranAnswer{err == nil, said}, nil
}
