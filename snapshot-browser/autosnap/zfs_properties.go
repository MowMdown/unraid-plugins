package main

import (
	"regexp"
	"slices"
	"strings"
)

// What each can be is up to zfs (zfsListChoices).
var (
	zfsSettableProperties = []string{"compression", "recordsize", "atime", "relatime", "readonly", "sync", "primarycache", "secondarycache", "xattr", "snapdir"}
	recordsizes           = []string{"4K", "8K", "16K", "32K", "64K", "128K", "256K", "512K", "1M", "2M", "4M", "8M", "16M"}
	choicesPattern        = regexp.MustCompile(`(?m)^\s*(\w+)\s+YES\s+YES\s+(.+)$`)
	upToPattern           = regexp.MustCompile(` to (\w+)`)
	cacheDevicePattern    = regexp.MustCompile(`(?m)^\tcache\s*$`)
)

// zfsListChoices: property => what it can be, as "zfs get" alone lists them, of those the pool can use.
func zfsListChoices(pool string) map[string][]string {
	output := ""
	if _, err := runCommand("zfs", "get"); err != nil { // it says so as an error
		output = err.Error()
	}
	featureStates, _ := runCommand("zpool", "get", "-H", "-o", "property,value", "feature@zstd_compress,feature@large_blocks", pool)
	isFeatureOff := func(feature string) bool { return strings.Contains(featureStates, "feature@"+feature+"\tdisabled") }
	choices := map[string][]string{}
	for _, match := range choicesPattern.FindAllStringSubmatch(output, -1) {
		if match[1] == "recordsize" { // 512 to 16M, power of 2
			maxSize := "128K"
			if match := upToPattern.FindStringSubmatch(match[2]); match != nil && !isFeatureOff("large_blocks") {
				maxSize = match[1]
			}
			choices[match[1]] = recordsizes[:max(0, slices.Index(recordsizes, maxSize))+1]
			continue
		}
		for _, value := range strings.Split(strings.TrimSpace(match[2]), " | ") {
			// Without the ranges, such as gzip-[1-9].
			if !strings.Contains(value, "[") && !(strings.HasPrefix(value, "zstd") && isFeatureOff("zstd_compress")) {
				choices[match[1]] = append(choices[match[1]], value)
			}
		}
	}
	// Not disabled: the snapshots are opened through .zfs.
	choices["snapdir"] = []string{"hidden", "visible"}
	// Only for a cache device.
	if status, _ := runCommand("zpool", "status", pool); !cacheDevicePattern.MatchString(status) {
		delete(choices, "secondarycache")
	}
	return choices
}

func zfsListProperties(dataset string, isRoot bool) ([]property, error) {
	pool, _, _ := strings.Cut(dataset, "/")
	choices := zfsListChoices(pool)
	if isRoot { // everything on the pool would be
		delete(choices, "readonly")
	}
	output, err := runCommand("zfs", "get", "-H", "-o", "property,value,source", strings.Join(zfsSettableProperties, ","), dataset)
	properties := []property{}
	for _, line := range splitLines(output) {
		fields := append(strings.Split(line, "\t"), "", "")
		if fields[0] == "atime" && fields[1] == "off" { // it is about atime
			delete(choices, "relatime")
		}
		if fields[1] == "-" || choices[fields[0]] == nil {
			continue
		}
		value, options := "", slices.Concat([]string{""}, choices[fields[0]])
		if fields[2] == "local" {
			value = fields[1]
			if isRoot { // it inherits from nothing, so once set it only gets another value
				options = options[1:]
			}
		}
		properties = append(properties, makeProperty(fields[0], value, fields[1], options...))
	}
	return properties, err
}

func zfsSetProperties(dataset string, newValues map[string]string) error {
	values, inheritedNames := []string{"zfs", "set"}, []string{}
	for _, name := range zfsSettableProperties {
		if value, ok := newValues[name]; ok && value != "" {
			values = append(values, name+"="+value)
		} else if ok {
			inheritedNames = append(inheritedNames, name)
		}
	}
	if len(values) > 2 {
		if _, err := runCommand(append(values, dataset)...); err != nil {
			return err
		}
	}
	for _, name := range inheritedNames {
		if _, err := runCommand("zfs", "inherit", name, dataset); err != nil {
			return err
		}
	}
	return nil
}
