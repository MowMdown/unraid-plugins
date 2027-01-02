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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// A zfs pool can leave taking and pruning its snapshots to sanoid; snapshot schedules then skip it.

const (
	sanoidConfigFile = "/etc/sanoid/sanoid.conf"
	sanoidCronFile   = "*/15 * * * *"

	// The settings sanoid 2.3 knows, for when its sanoid.defaults.conf can't be read.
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
var sanoidDefaults = sanoidSection{"hourly": "48", "daily": "90", "monthly": "6", "autosnap": "yes", "autoprune": "yes"}

// isSanoidPath: sanoid takes a folder (--configdir), so the file always has this name.
func isSanoidPath(filePath string) bool {
	return filepath.IsAbs(filePath) && filepath.Clean(filePath) == filePath && filepath.Base(filePath) == "sanoid.conf" &&
		!strings.ContainsAny(filePath, "\x00\n")
}

// ---- sanoid.conf ----

// section is setting => value. As in sanoid, the first of two equal settings counts.
type sanoidSection map[string]string

type sanoidConfig []namedSection

type namedSection struct {
	name string
	sanoidSection
}

func (c sanoidConfig) findSection(name string) (sanoidSection, bool) {
	for _, section := range c {
		if section.name == name {
			return section.sanoidSection, true
		}
	}
	return nil, false
}

var (
	lineEndPattern = regexp.MustCompile(`\r\n|\r|\n`)
	sectionPattern = regexp.MustCompile(`^\[\s*(.+?)\s*\]$`)
	settingPattern = regexp.MustCompile(`^([^=]+?)\s*=\s*(.*)$`)
)

func parseSanoidConfig(text string) (sanoidConfig, error) {
	config := sanoidConfig{}
	var section sanoidSection
	for i, line := range lineEndPattern.Split(text, -1) {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if match := sectionPattern.FindStringSubmatch(line); match != nil {
			var isThere bool
			if section, isThere = config.findSection(match[1]); !isThere {
				section = sanoidSection{}
				config = append(config, namedSection{match[1], section})
			}
		} else if match := settingPattern.FindStringSubmatch(line); match != nil && section != nil {
			if _, isThere := section[match[1]]; !isThere {
				section[match[1]] = match[2]
			}
		} else {
			return nil, fmt.Errorf("line %d is not understood", i+1)
		}
	}
	return config, nil
}

// readSanoidDefaults is the [template_default] of the sanoid.defaults.conf beside a sanoid.conf.
func readSanoidDefaults(filePath string) sanoidSection {
	raw, _ := os.ReadFile(filepath.Dir(filePath) + "/sanoid.defaults.conf")
	config, _ := parseSanoidConfig(string(raw))
	section, _ := config.findSection("template_default")
	return section
}

var commaPattern = regexp.MustCompile(`\s*,\s*`)

func (s sanoidSection) listTemplates() []string {
	return slices.DeleteFunc(commaPattern.Split(strings.TrimSpace(s["use_template"]), -1), func(templateName string) bool { return templateName == "" })
}

// checkSanoidConfig says what would stop sanoid from running with this: a bad line or an unknown setting.
func checkSanoidConfig(text, filePath string) error {
	knownKeys := readSanoidDefaults(filePath)
	if knownKeys == nil {
		knownKeys = sanoidSection{}
		for _, key := range strings.Fields(sanoidKeys) {
			knownKeys[key] = ""
		}
	}
	config, err := parseSanoidConfig(text)
	if err != nil {
		return err
	}
	for _, section := range config {
		for key := range section.sanoidSection {
			if _, ok := knownKeys[key]; !ok {
				return fmt.Errorf("[%s] sets %s, which sanoid does not know", section.name, key)
			}
		}
		for _, templateName := range section.listTemplates() {
			if _, ok := config.findSection("template_" + templateName); !ok {
				return fmt.Errorf("[%s] uses template %s, but there is no [template_%s]", section.name, templateName, templateName)
			}
		}
	}
	return nil
}

func readSanoidConfig(filePath string) (string, error) {
	info, err := os.Stat(filePath)
	switch {
	case err != nil || !info.Mode().IsRegular():
		return "", fmt.Errorf("%s is not there", filePath)
	case info.Size() > 1<<20:
		return "", fmt.Errorf("%s is too big", filePath)
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return "", fmt.Errorf("%s cannot be read", filePath)
	}
	return string(raw), nil
}

// writeSanoidConfig replaces the file at once, as sanoid may read it any minute. A link stays one.
func writeSanoidConfig(filePath, text string) error {
	realPath, err := filepath.EvalSymlinks(filePath)
	var info syscall.Stat_t
	if err == nil {
		err = syscall.Stat(realPath, &info)
	}
	tempPath := realPath + ".snapshot-browser"
	if err == nil {
		err = os.WriteFile(tempPath, []byte(text), 0o600)
	}
	if err == nil {
		_ = os.Chown(tempPath, int(info.Uid), int(info.Gid))
		_ = os.Chmod(tempPath, os.FileMode(info.Mode&0o777))
		if err = os.Rename(tempPath, realPath); err != nil {
			_ = os.Remove(tempPath)
		}
	}
	if err != nil {
		return fmt.Errorf("Cannot save %s: %w", filePath, err)
	}
	return nil
}

func isYes(value string) bool {
	return slices.Contains([]string{"1", "true", "yes", "on"}, strings.ToLower(value))
}

// readSanoidPolicies gives what sanoid.conf says of datasets, those it leaves alone left out.
func readSanoidPolicies(filePath string, datasets []string) (map[string]*itemPolicy, error) {
	text, err := readSanoidConfig(filePath)
	if err != nil {
		return nil, err
	}
	config, err := parseSanoidConfig(text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filePath, err)
	}
	defaults := readSanoidDefaults(filePath)
	if defaults == nil {
		defaults = sanoidDefaults
	}
	return config.resolvePolicies(defaults, datasets), nil
}

// sanoidCoverage is what applies to a dataset.
type sanoidCoverage struct {
	values         sanoidSection
	template       string // the ones used
	isChildrenOnly bool
	isWithParent   bool // taken with its parent's (recursive = zfs), whatever autosnap says
	isTaken        bool
}

// resolvePolicies does what sanoid's own init does: sections in order, each from the defaults, its
// templates and its own values, then handed down to what is inside it.
func (c sanoidConfig) resolvePolicies(defaults sanoidSection, datasets []string) map[string]*itemPolicy {
	// Not taken from a template, nor handed down.
	copyValues := func(target, src sanoidSection) {
		for key, value := range src {
			switch key {
			case "use_template", "recursive", "skip_children", "process_children_only", "path":
			default:
				target[key] = value
			}
		}
	}
	parentValues, _ := c.findSection("template_default")
	coverageByDataset := map[string]sanoidCoverage{}
	for _, section := range c {
		if strings.HasPrefix(section.name, "template_") {
			continue
		}
		itemPath := section.name
		if section.sanoidSection["path"] != "" {
			itemPath = section.sanoidSection["path"]
		}
		oldCoverage, isKnown := coverageByDataset[itemPath]
		coverage := sanoidCoverage{values: sanoidSection{}, template: oldCoverage.template, isChildrenOnly: oldCoverage.isChildrenOnly, isWithParent: oldCoverage.isWithParent}
		if isKnown {
			copyValues(coverage.values, oldCoverage.values)
		} else {
			copyValues(coverage.values, defaults)
			copyValues(coverage.values, parentValues)
			childrenOnlyValue, isChildrenOnly := parentValues["process_children_only"]
			if !isChildrenOnly {
				childrenOnlyValue = defaults["process_children_only"]
			}
			coverage.isChildrenOnly = isYes(childrenOnlyValue)
		}
		usedTemplates := section.listTemplates()
		for _, templateName := range usedTemplates {
			template, _ := c.findSection("template_" + templateName)
			copyValues(coverage.values, template)
			if childrenOnlyValue, isChildrenOnly := template["process_children_only"]; isChildrenOnly {
				coverage.isChildrenOnly = isYes(childrenOnlyValue)
			}
		}
		copyValues(coverage.values, section.sanoidSection)
		if len(usedTemplates) > 0 {
			coverage.template = strings.Join(usedTemplates, ", ")
		}
		coverage.isTaken = coverage.isWithParent || isYes(coverage.values["autosnap"])
		if childrenOnlyValue, isChildrenOnly := section.sanoidSection["process_children_only"]; isChildrenOnly {
			coverage.isChildrenOnly = isYes(childrenOnlyValue)
		}
		coverageByDataset[itemPath] = coverage

		recursiveValue := section.sanoidSection["recursive"]
		isZfsRecursive := strings.Contains(strings.ToLower(recursiveValue), "zfs")
		isSkippingParent := !isZfsRecursive && isYes(section.sanoidSection["skip_children"])
		if !isZfsRecursive && !isSkippingParent && !isYes(recursiveValue) {
			continue
		}
		for _, dataset := range datasets {
			if !strings.HasPrefix(dataset, itemPath+"/") {
				continue
			}
			if isSkippingParent {
				delete(coverageByDataset, dataset)
				continue
			}
			childCoverage := coverage
			childCoverage.isWithParent, childCoverage.isChildrenOnly = isZfsRecursive && coverage.isTaken, coverageByDataset[dataset].isChildrenOnly
			coverageByDataset[dataset] = childCoverage
		}
	}
	policies := map[string]*itemPolicy{}
	for _, dataset := range datasets {
		coverage, isKnown := coverageByDataset[dataset]
		if !isKnown || coverage.isChildrenOnly {
			continue
		}
		isPruned := isYes(coverage.values["autoprune"])
		var keep Keep
		for _, period := range periods {
			key := period
			if period == "frequent" {
				key = "frequently"
			}
			count, _ := strconv.Atoi(coverage.values[key])
			*keep.periodCount(period) = max(0, count)
		}
		name := coverage.template
		if name == "" {
			name = "sanoid.conf"
		}
		policies[dataset] = &itemPolicy{Name: name, Keep: keep, Off: !coverage.isTaken && !isPruned, Prune: &isPruned, By: "sanoid"}
	}
	return policies
}

// checkExtraPools are the zfs pools not picked that a sanoid.conf covers too: both would prune them.
func checkExtraPools(filePath string, pickedPools []string, pools []Pool) error {
	poolNames := []string{}
	for _, pool := range pools {
		if pool.FS != "zfs" || slices.Contains(pickedPools, pool.ID) {
			continue
		}
		output, err := runCommand("zfs", "list", "-H", "-o", "name", "-t", "filesystem,volume", "-r", pool.RootDataset)
		if err != nil {
			return err
		}
		policies, err := readSanoidPolicies(filePath, splitLines(output))
		if err != nil {
			return err
		}
		for _, policy := range policies {
			if !policy.Off {
				poolNames = append(poolNames, pool.ID)
				break
			}
		}
	}
	if len(poolNames) > 0 {
		return extraPools(poolNames)
	}
	return nil
}

type extraPools []string

func (s extraPools) Error() string { return "also covers " + strings.Join(s, ", ") }

// addSanoidPolicies gives each item sanoid takes snapshots of its policy.
func (p Pool) addSanoidPolicies(items Items, filePath string) {
	names := []string{}
	for _, item := range items {
		names = append(names, p.datasetName(item.Rel))
	}
	policies, _ := readSanoidPolicies(filePath, names)
	for _, item := range items {
		if !item.Recv && item.Prev == "" {
			item.Policy = policies[p.datasetName(item.Rel)]
		}
	}
}

// ---- Running it ----

// writeSanoidCron writes sanoid's cron line, there only while a pool is left to it.
func (s Settings) writeSanoidCron() error {
	if len(s.Sanoid) == 0 || s.SanoidCron == "" {
		return writeCronFile("sanoid", nil)
	}
	return writeCronFile("sanoid", []string{cronLine(s.SanoidCron, "sanoid")})
}

func findSanoid() (string, error) {
	for _, folderPath := range unraid.ProgramFolders {
		if info, err := os.Stat(folderPath + "/sanoid"); err == nil && info.Mode()&0o111 != 0 && !info.IsDir() {
			return folderPath + "/sanoid", nil
		}
	}
	return "", errors.New("sanoid is not installed")
}

// askSanoid asks what a run now would do: --readonly, with a cache and locks of its own.
// outputText is also what it said when it failed.
func askSanoid(filePath string) (outputText string, err error) {
	sanoidPath, err := findSanoid()
	if err != nil {
		return "", err
	}
	tempPath, err := os.MkdirTemp("", "snapshot-browser-sanoid.")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tempPath)
	command := longCommand(sanoidPath, "--configdir", filepath.Dir(filePath), "--cache-dir", tempPath+"/cache", "--run-dir", tempPath+"/run",
		"--take-snapshots", "--prune-snapshots", "--readonly", "--verbose")
	timeout := time.AfterFunc(time.Minute, func() { _ = command.Process.Kill() })
	output, err := command.CombinedOutput()
	if !timeout.Stop() {
		output = append(output, "\nsanoid took more than a minute and was stopped"...)
	}
	if outputText = formatSanoidOutput(string(output)); outputText == "" {
		outputText = "Nothing to take or prune now"
	}
	return outputText, err
}

// runSanoid lets it take and prune what is due.
func runSanoid(filePath string) (report string, err error) {
	sanoidPath, err := findSanoid()
	if err != nil {
		return "", err
	}
	output, err := exec.Command(sanoidPath, "--configdir", filepath.Dir(filePath), "--cron", "--verbose").CombinedOutput()
	return formatSanoidOutput(string(output)), err
}

var (
	takingPattern  = regexp.MustCompile(`^taking snapshot ([^@]+)@(\S+)(.*)$`)
	pruningPattern = regexp.MustCompile(`^INFO: pruning ([^@\s]+)@(\S+)`)
	ownNotePattern = regexp.MustCompile(`^INFO: (taking|pruning) snapshots|^INFO: .*cache`)
)

// formatSanoidOutput puts what sanoid printed as a run here says it.
func formatSanoidOutput(output string) string {
	outputs := []string{}
	for _, line := range splitLines(output) {
		line = strings.TrimSpace(line)
		if match := takingPattern.FindStringSubmatch(line); match != nil {
			outputs = append(outputs, match[1]+": take "+match[2]+match[3])
		} else if match := pruningPattern.FindStringSubmatch(line); match != nil {
			outputs = append(outputs, match[1]+": prune "+match[2])
		} else if line != "" && !ownNotePattern.MatchString(line) {
			outputs = append(outputs, line)
		}
	}
	return strings.Join(outputs, "\n")
}

// runSanoidPools is a run of it by cron, if it is installed and a zfs pool is left to it.
func (r *runner) runSanoidPools() int {
	settings, pools := readSettings(), listPools()
	_, err := findSanoid()
	if err != nil || !slices.ContainsFunc(pools, settings.isSanoidPool) {
		return 0
	}
	releaseLock, ok := r.takeRunLock("autosanoid", "sanoid is still running; skipping")
	if !ok {
		r.isSkipped = true
		return 0
	}
	defer releaseLock()
	if err := checkExtraPools(settings.SanoidConf, settings.Sanoid, pools); err != nil {
		if extra := (extraPools)(nil); errors.As(err, &extra) {
			err = fmt.Errorf("not run: %s %w, which snapshot-browser manages", settings.SanoidConf, err)
		}
		r.writeLogLine("sanoid: ERROR %v", err)
		r.reportRunResult("sanoid", "Sanoid", "", err)
		return 1
	}
	runMode := runSanoid
	if r.isDryRun {
		runMode = askSanoid
	}
	output, err := runMode(settings.SanoidConf)
	for _, line := range splitLines(output) {
		r.writeLogLine("sanoid: %s", line)
	}
	if err != nil {
		r.writeLogLine("sanoid: ERROR %v", err)
		r.reportRunResult("sanoid", "Sanoid", "", err)
		return 1
	}
	r.reportRunResult("sanoid", "", "", nil)
	if !r.isQuiet {
		r.writeLogLine("sanoid: ok")
	}
	return 0
}

// ---- The Schedules tab ----

// saveSanoidSettings: which zfs pools are left to sanoid, its sanoid.conf, and when all this runs.
// A pool that isn't mounted now stays as it was.
func saveSanoidSettings(req *request) (any, error) {
	settings := readSettings()
	oldPools := settings.Sanoid
	settings.Sanoid = []string{}
	if err := req.readFields("pools", &settings.Sanoid); err != nil {
		return nil, err
	}
	if settings.SanoidConf = strings.TrimSpace(req.Get("conf")); settings.SanoidConf == "" {
		settings.SanoidConf = sanoidConfigFile
	}
	settings.SanoidCron = strings.Join(strings.Fields(req.Get("cron")), " ")
	if !isSanoidPath(settings.SanoidConf) {
		return nil, errors.New("Give the full path of a file named sanoid.conf")
	}
	if settings.SanoidCron != "" && !isValidCron(settings.SanoidCron) {
		return nil, errors.New("Give the cron schedule as five fields of numbers, * / - and , such as " + sanoidCronFile)
	}
	if settings.SanoidCron != "" && !isValidTimer(settings.SanoidCron) {
		return nil, errors.New("Cannot be less than 5 minutes")
	}
	isMore := false
	for _, poolId := range settings.Sanoid {
		pool, isMounted := findPool(req.pools, poolId)
		if isMounted && pool.FS != "zfs" || !isMounted && !slices.Contains(oldPools, poolId) {
			return nil, fmt.Errorf("%s is not a zfs pool", poolId)
		}
		isMore = isMore || !slices.Contains(oldPools, poolId)
	}
	// Not without one: then nothing would take its snapshots.
	if _, err := readSanoidConfig(settings.SanoidConf); isMore && err != nil {
		return nil, fmt.Errorf("%w. Set up sanoid first", err)
	}
	if len(settings.Sanoid) > 0 {
		if err := checkExtraPools(settings.SanoidConf, settings.Sanoid, req.pools); err != nil {
			if extra := (extraPools)(nil); errors.As(err, &extra) {
				err = fmt.Errorf("%s %w. Set it to sanoid too, or take it out of the file", settings.SanoidConf, err)
			}
			return nil, err
		}
	}
	if err := settings.writeSettings(); err != nil {
		return nil, err
	}
	if err := errors.Join(settings.writeScheduleCron(), settings.writeSanoidCron()); err != nil {
		return nil, fmt.Errorf("Cannot save the cron schedule: %w", err)
	}
	if err := unraid.UpdateCrontab(); err != nil {
		return nil, err
	}
	return okReply, nil
}

// md5 is of the text the editor was opened with, so a change made elsewhere since is not lost.
type sanoidConfigAnswer struct {
	Text string `json:"text"`
	MD5  string `json:"md5"`
	Path string `json:"path"`
}

func sanoidConfigReply(filePath, text string) sanoidConfigAnswer {
	checksum := md5.Sum([]byte(text))
	return sanoidConfigAnswer{text, hex.EncodeToString(checksum[:]), filePath}
}

func showSanoidConfig(*request) (any, error) {
	filePath := readSettings().SanoidConf
	text, err := readSanoidConfig(filePath)
	if err != nil {
		return nil, err
	}
	return sanoidConfigReply(filePath, text), nil
}

func saveSanoidConfig(req *request) (any, error) {
	filePath := readSettings().SanoidConf
	text, err := readSanoidConfig(filePath)
	if err == nil && sanoidConfigReply(filePath, text).MD5 != req.Get("was") {
		return nil, fmt.Errorf("%s was changed since you opened it. Copy your changes, then open it again", filePath)
	}
	text = strings.TrimRight(lineEndPattern.ReplaceAllString(req.Get("text"), "\n"), " \t\n\x00\x0b") + "\n"
	if err == nil {
		err = checkSanoidConfig(text, filePath)
	}
	if err == nil {
		err = writeSanoidConfig(filePath, text)
	}
	if err != nil {
		return nil, fmt.Errorf("Not saved: %w", err)
	}
	return sanoidConfigReply(filePath, text), nil
}

type ranAnswer struct {
	OK  bool   `json:"ok"`
	Out string `json:"out"`
}

func previewSanoidRun(*request) (any, error) {
	output, err := askSanoid(readSettings().SanoidConf)
	if output == "" && err != nil {
		return nil, err
	}
	return ranAnswer{err == nil, output}, nil
}
