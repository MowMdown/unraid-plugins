package main

import (
	"errors"
	"regexp"
	"strings"
)

var compressPattern = regexp.MustCompile(`compress(?:-force)?=([\w:-]+)`)

func btrfsListProperties(subvolPath string, isRoot, isReadOnly bool) ([]property, error) {
	compression, err := runCommand("btrfs", "property", "get", subvolPath, "compression")
	if err != nil {
		return nil, err
	}
	attributes, err := runCommand("lsattr", "-d", subvolPath)
	if err != nil {
		return nil, err
	}
	attributes, _, _ = strings.Cut(attributes, " ")
	mountOptions := "none"
	options, _ := runCommand("findmnt", "-n", "-o", "OPTIONS", "-T", subvolPath)
	if match := compressPattern.FindStringSubmatch(options); match != nil {
		mountOptions = match[1]
	}
	isOnText := func(isOn bool) string {
		if isOn {
			return "on"
		}
		return "off"
	}
	properties := []property{
		makeProperty("compression", strings.TrimPrefix(strings.TrimSpace(compression), "compression="), mountOptions, "", "zstd", "lzo", "zlib", "none"),
		makeProperty("copy-on-write", isOnText(!strings.Contains(attributes, "C")), "", onOff...),
	}
	if !isRoot {
		properties = append(properties, makeProperty("readonly", isOnText(isReadOnly), "", onOff...))
	}
	return properties, nil
}

// btrfsSetProperties: nothing else can change while it is read-only, nor compression without copy-on-write.
func btrfsSetProperties(subvolPath string, newValues, oldValues map[string]string) error {
	compression, isCompressed := newValues["compression"]
	cowValue, readOnlyValue := newValues["copy-on-write"], newValues["readonly"]
	currentValue := func(propertyName string) string {
		if value, ok := newValues[propertyName]; ok {
			return value
		}
		return oldValues[propertyName]
	}
	if (isCompressed || cowValue != "") && currentValue("copy-on-write") == "off" && currentValue("compression") != "" {
		return errors.New("btrfs does not compress without copy-on-write: set compression to mount default")
	}
	for _, step := range []struct {
		do   bool
		argv []string
	}{
		{readOnlyValue == "off", []string{"btrfs", "property", "set", subvolPath, "ro", "false"}},
		{cowValue == "on", []string{"chattr", "-C", subvolPath}},
		{isCompressed, []string{"btrfs", "property", "set", subvolPath, "compression", compression}},
		{cowValue == "off", []string{"chattr", "+C", subvolPath}},
		{readOnlyValue == "on", []string{"btrfs", "property", "set", subvolPath, "ro", "true"}},
	} {
		if step.do {
			if _, err := runCommand(step.argv...); err != nil {
				return err
			}
		}
	}
	return nil
}
