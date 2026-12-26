package main

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// ======== Properties ========

// The wrench on a subvolume or dataset: the properties with a set of values. Destructive
// mode only.

var onOff = []string{"on", "off"}

// The zfs ones. What each can be is up to zfs (zfsChoices).
var (
	zfsSettable = []string{"compression", "recordsize", "atime", "relatime", "readonly", "sync", "primarycache", "secondarycache", "xattr", "snapdir"}
	recordsizes = []string{"4K", "8K", "16K", "32K", "64K", "128K", "256K", "512K", "1M", "2M", "4M", "8M", "16M"}

	choicesRe  = regexp.MustCompile(`(?m)^\s*(\w+)\s+YES\s+YES\s+(.+)$`)
	upToRe     = regexp.MustCompile(` to (\w+)`)
	cacheDevRe = regexp.MustCompile(`(?m)^\tcache\s*$`)
	compressRe = regexp.MustCompile(`compress(?:-force)?=([\w:-]+)`)
)

// property is one for the page: its value, "" when not set here (then Now is what it is), and
// what it can be.
type property struct {
	Name    string   `json:"name"`
	Value   string   `json:"value"`
	Now     string   `json:"now"`
	Options []string `json:"options"`
}

func newProperty(name, value, now string, options ...string) property {
	if !slices.Contains(options, value) {
		options = append(slices.Clone(options), value)
	}
	return property{name, value, now, options}
}

func (q *request) properties() ([]property, error) {
	switch {
	case !q.isOne() || q.item.Recv || q.item.Prev != "":
		return nil, errUnknownItem
	case q.pool.FS == "zfs":
		return zfsProperties(q.pool.dataset(q.rel), q.rel == "")
	}
	return btrfsProperties(string(q.item.Mnt), q.rel == "", q.item.RO)
}

func propsOf(q *request) (any, error) {
	if err := mayDestroy(); err != nil {
		return nil, err
	}
	props, err := q.properties()
	return object{"props": props}, err
}

func setProps(q *request) (any, error) {
	if err := mayDestroy(); err != nil {
		return nil, err
	}
	set, was, err := q.postedProps()
	if err != nil {
		return nil, err
	}
	if q.pool.FS == "zfs" {
		return ok, setZFS(q.pool.dataset(q.rel), set)
	}
	return ok, setBtrfs(string(q.item.Mnt), set, was)
}

// postedProps reads the ones to change, checked, and gives what all were.
func (q *request) postedProps() (set, was map[string]string, err error) {
	props, err := q.properties()
	if err == nil {
		err = q.read("props", &set)
	}
	if err != nil {
		return nil, nil, err
	}
	was = map[string]string{}
	for _, p := range props {
		was[p.Name] = p.Value
	}
	for name, value := range set {
		if !slices.ContainsFunc(props, func(p property) bool { return p.Name == name && slices.Contains(p.Options, value) }) {
			return nil, nil, fmt.Errorf("Bad value for %s", name)
		}
	}
	return set, was, nil
}

// zfsChoices: property => what it can be, as "zfs get" alone lists them, of those the pool can use.
func zfsChoices(pool string) map[string][]string {
	said := ""
	if _, err := run("zfs", "get"); err != nil { // it says so as an error
		said = err.Error()
	}
	features, _ := run("zpool", "get", "-H", "-o", "property,value", "feature@zstd_compress,feature@large_blocks", pool)
	lacks := func(feature string) bool { return strings.Contains(features, "feature@"+feature+"\tdisabled") }
	can := map[string][]string{}
	for _, m := range choicesRe.FindAllStringSubmatch(said, -1) {
		if m[1] == "recordsize" { // 512 to 16M, power of 2
			most := "128K"
			if to := upToRe.FindStringSubmatch(m[2]); to != nil && !lacks("large_blocks") {
				most = to[1]
			}
			can[m[1]] = recordsizes[:max(0, slices.Index(recordsizes, most))+1]
			continue
		}
		for _, v := range strings.Split(strings.TrimSpace(m[2]), " | ") {
			// Without the ranges, such as gzip-[1-9].
			if !strings.Contains(v, "[") && !(strings.HasPrefix(v, "zstd") && lacks("zstd_compress")) {
				can[m[1]] = append(can[m[1]], v)
			}
		}
	}
	// Not disabled: the snapshots are opened through .zfs.
	can["snapdir"] = []string{"hidden", "visible"}
	// Only for a cache device.
	if status, _ := run("zpool", "status", pool); !cacheDevRe.MatchString(status) {
		delete(can, "secondarycache")
	}
	return can
}

func zfsProperties(ds string, root bool) ([]property, error) {
	pool, _, _ := strings.Cut(ds, "/")
	can := zfsChoices(pool)
	if root { // everything on the pool would be
		delete(can, "readonly")
	}
	out, err := run("zfs", "get", "-H", "-o", "property,value,source", strings.Join(zfsSettable, ","), ds)
	props := []property{}
	for _, l := range lines(out) {
		f := append(strings.Split(l, "\t"), "", "")
		if f[0] == "atime" && f[1] == "off" { // it is about atime
			delete(can, "relatime")
		}
		if f[1] == "-" || can[f[0]] == nil {
			continue
		}
		value, options := "", slices.Concat([]string{""}, can[f[0]])
		if f[2] == "local" {
			value = f[1]
			if root { // it inherits from nothing, so once set it only gets another value
				options = options[1:]
			}
		}
		props = append(props, newProperty(f[0], value, f[1], options...))
	}
	return props, err
}

func setZFS(ds string, set map[string]string) error {
	values, inherit := []string{"zfs", "set"}, []string{}
	for _, name := range zfsSettable {
		if value, ok := set[name]; ok && value != "" {
			values = append(values, name+"="+value)
		} else if ok {
			inherit = append(inherit, name)
		}
	}
	if len(values) > 2 {
		if _, err := run(append(values, ds)...); err != nil {
			return err
		}
	}
	for _, name := range inherit {
		if _, err := run("zfs", "inherit", name, ds); err != nil {
			return err
		}
	}
	return nil
}

func btrfsProperties(path string, root, ro bool) ([]property, error) {
	compression, err := run("btrfs", "property", "get", path, "compression")
	if err != nil {
		return nil, err
	}
	flags, err := run("lsattr", "-d", path)
	if err != nil {
		return nil, err
	}
	flags, _, _ = strings.Cut(flags, " ")
	mount := "none"
	options, _ := run("findmnt", "-n", "-o", "OPTIONS", "-T", path)
	if m := compressRe.FindStringSubmatch(options); m != nil {
		mount = m[1]
	}
	is := func(on bool) string {
		if on {
			return "on"
		}
		return "off"
	}
	props := []property{
		newProperty("compression", strings.TrimPrefix(strings.TrimSpace(compression), "compression="), mount, "", "zstd", "lzo", "zlib", "none"),
		newProperty("copy-on-write", is(!strings.Contains(flags, "C")), "", onOff...),
	}
	if !root {
		props = append(props, newProperty("readonly", is(ro), "", onOff...))
	}
	return props, nil
}

// setBtrfs: nothing else can be changed while it is read-only, and btrfs takes no compression
// where copy-on-write is off.
func setBtrfs(path string, set, was map[string]string) error {
	compression, compress := set["compression"]
	cow, ro := set["copy-on-write"], set["readonly"]
	after := func(name string) string {
		if value, ok := set[name]; ok {
			return value
		}
		return was[name]
	}
	if (compress || cow != "") && after("copy-on-write") == "off" && after("compression") != "" {
		return errors.New("btrfs does not compress without copy-on-write: set compression to mount default")
	}
	for _, step := range []struct {
		do   bool
		argv []string
	}{
		{ro == "off", []string{"btrfs", "property", "set", path, "ro", "false"}},
		{cow == "on", []string{"chattr", "-C", path}},
		{compress, []string{"btrfs", "property", "set", path, "compression", compression}},
		{cow == "off", []string{"chattr", "+C", path}},
		{ro == "on", []string{"btrfs", "property", "set", path, "ro", "true"}},
	} {
		if step.do {
			if _, err := run(step.argv...); err != nil {
				return err
			}
		}
	}
	return nil
}
