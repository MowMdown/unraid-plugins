package main

import (
	"bufio"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// The Diff tab: what changed in a subvolume or dataset between two of its snapshots, or
// since one (to is "", the live data). Only reads.

type diffAnswer struct {
	A       string     `json:"a"`
	B       string     `json:"b"`
	Live    nullable   `json:"live"`
	Total   int        `json:"total"`
	Changes []diffLine `json:"changes"`
}

type diffLine struct {
	Path string   `json:"p"`
	Kind string   `json:"s"` // A, M, D or R
	Old  nullable `json:"o"`
	Type string   `json:"t"`
	Size *int64   `json:"z"`
	Time *int64   `json:"m"`
}

const maxChanges = 20000 // that a page lists

func diff(q *request) (any, error) {
	from, to := q.Get("from"), q.Get("to")
	if q.item == nil {
		return nil, errors.New("No such " + q.pool.kind())
	}
	old, now := q.item.Snaps.get(from), q.item.Snaps.get(to)
	switch {
	case old == nil || now == nil && to != "":
		return nil, errUnknownSnapshot
	case from == to:
		return nil, errors.New("Pick two different snapshots")
	}
	d := &differ{a: string(old.Path), b: string(q.item.Mnt), changes: map[string]change{}, gone: map[string]bool{}}
	if now != nil {
		d.b = string(now.Path)
	}
	if d.a == "" || d.b == "" {
		return nil, errors.New("Not mounted, so its files cannot be compared")
	}
	// Snapshots do not change: a pair is worked out once and kept in RAM.
	frozen, cache := now != nil && old.RO && now.RO, ""
	if frozen {
		id := md5.Sum([]byte(fmt.Sprint(d.a, "\n", d.b, "\n", old.Created, old.IDs, now.Created, now.IDs)))
		cache = unraid.Run("diff") + "/" + hex.EncodeToString(id[:]) + ".json"
		if raw, err := os.ReadFile(cache); err == nil && json.Valid(raw) {
			return json.RawMessage(raw), nil
		}
	}
	var err error
	switch {
	case q.pool.FS == "zfs":
		ds := q.pool.dataset(q.rel)
		until := ds
		if now != nil {
			until += "@" + to
		}
		err = d.zfs(ds+"@"+from, until, string(q.item.Mnt))
	case frozen:
		err = d.btrfs()
	default:
		err = d.rsync()
	}
	if err != nil {
		return nil, err
	}
	answer := d.answer(q.item.Mnt)
	if frozen {
		keepAnswer(cache, answer)
	}
	return answer, nil
}

// keepAnswer moves it into place whole, so another tab never reads half of it. The last 20
// stay.
func keepAnswer(cache string, a diffAnswer) {
	dir := filepath.Dir(cache)
	raw, err := json.Marshal(a)
	if err != nil || os.MkdirAll(dir, 0o700) != nil {
		return
	}
	tmp := dir + "/" + strconv.Itoa(os.Getpid())
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, cache)
	}
	files, _ := filepath.Glob(dir + "/*.json")
	made := map[string]int64{}
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			made[f] = st.ModTime().UnixNano()
		}
	}
	sort.Slice(files, func(i, j int) bool { return made[files[i]] > made[files[j]] })
	for _, f := range files[min(20, len(files)):] {
		_ = os.Remove(f)
	}
}

// change is what happened to a path: Added, Modified, Deleted or Renamed.
type change struct {
	kind byte
	old  string // R: its old path
}

// differ works out the changes from a to b, two folders. Paths are inside them.
type differ struct {
	a, b    string
	changes map[string]change
	gone    map[string]bool // what went, by its old path
}

func (d *differ) answer(live nullable) diffAnswer {
	d.merge()
	delete(d.changes, "")
	paths := []string{}
	for p := range d.changes {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	answer := diffAnswer{d.a, d.b, live, len(paths), []diffLine{}}
	for _, p := range paths[:min(maxChanges, len(paths))] {
		c := d.changes[p]
		line := diffLine{Path: p, Kind: string(c.kind), Old: nullable(c.old), Type: "f"}
		// Size and date from the newer side, or the older one for what is gone.
		in := d.b
		if c.kind == 'D' {
			in = d.a
		}
		if i := infoOf(in + "/" + p); i != nil {
			line.Type, line.Size, line.Time = i.Type, i.Size, &i.MTime
		}
		// Inside a renamed folder: its old path, to restore the older version.
		if was, _ := d.origin(p); c.kind == 'M' && was != p {
			line.Old = nullable(was)
		}
		answer.Changes = append(answer.Changes, line)
	}
	return answer
}

// merge puts in what is gone, by its old path, with the rest, by its new one. A path in
// both was replaced: modified, unless it is the same.
func (d *differ) merge() {
	for p := range d.gone {
		c, there := d.changes[p]
		switch {
		case !there:
			d.changes[p] = change{kind: 'D'}
		case c.kind == 'A' && looksSame(d.a+"/"+p, d.b+"/"+p):
			delete(d.changes, p)
		case c.kind == 'A':
			d.changes[p] = change{kind: 'M'}
		}
	}
	d.gone = nil
}

// looksSame: type, mode, owner, size and date all match (a folder's size and date follow
// its entries, so those do not count).
func looksSame(a, b string) bool {
	var x, y syscall.Stat_t
	if syscall.Lstat(a, &x) != nil || syscall.Lstat(b, &y) != nil || x.Mode != y.Mode || x.Uid != y.Uid || x.Gid != y.Gid {
		return false
	}
	return x.Mode&syscall.S_IFMT == syscall.S_IFDIR || x.Size == y.Size && x.Mtim.Sec == y.Mtim.Sec
}

// origin gives the old path of one: it, or a folder above it, may be renamed, or new:
// then there is none.
func (d *differ) origin(p string) (old string, was bool) {
	for x, rest := p, ""; x != ""; {
		switch c := d.changes[x]; c.kind {
		case 'A':
			return "", false
		case 'R':
			return c.old + rest, true
		}
		i := strings.LastIndex(x, "/")
		rest = "/" + x[i+1:] + rest
		x = x[:max(i, 0)]
	}
	return p, true
}

var zfsOctalRe = regexp.MustCompile(`\\0[0-7]{3}`)

// zfs reads zfs diff -FH: "<M|+|-|R>\t<type>\t<path>[\t<new path>]", odd bytes as \0ooo.
func (d *differ) zfs(from, to, mnt string) error {
	out, err := run("zfs", "diff", "-FH", from, to)
	if err != nil {
		return err
	}
	in := func(p string) string {
		p = zfsOctalRe.ReplaceAllStringFunc(p, func(s string) string { return unescape(`\` + s[2:]) })
		return strings.TrimLeft(strings.TrimPrefix(p, strings.TrimSuffix(mnt, "/")), "/")
	}
	for _, l := range lines(out) {
		f := strings.Split(l, "\t")
		// A folder is "modified" when an entry in it came or went: left out.
		if len(f) < 3 || f[0] == "M" && f[1] == "/" {
			continue
		}
		switch f[0] {
		case "R":
			d.changes[in(f[len(f)-1])] = change{'R', in(f[2])}
		case "-":
			d.gone[in(f[2])] = true
		case "+":
			d.changes[in(f[2])] = change{kind: 'A'}
		default:
			d.changes[in(f[2])] = change{kind: 'M'}
		}
	}
	// zfs also lists files that were only touched (a chown to the same owner).
	for p, c := range d.changes {
		if old, _ := d.origin(p); c.kind == 'M' && looksSame(d.a+"/"+old, d.b+"/"+p) {
			delete(d.changes, p)
		}
	}
	return nil
}

// btrfs lists the changes by btrfs send --no-data, as commands without file contents.
// They run in order, and entries pass through temporary names, so changes has each one
// under the name it has at that point.
func (d *differ) btrfs() error {
	send, dump := long("btrfs", "send", "-q", "--no-data", "-p", d.a, d.b), long("btrfs", "receive", "--dump")
	stream, err := send.StdoutPipe()
	if err != nil {
		return err
	}
	in, err := dump.StdinPipe()
	if err != nil {
		return err
	}
	out, err := dump.StdoutPipe()
	if err != nil {
		return err
	}
	dumped, err := begin(dump)
	if err != nil {
		return err
	}
	sent, err := begin(send)
	if err != nil {
		_ = in.Close()
		_ = dumped()
		return err
	}
	done := make(chan error)
	go func() {
		// receive leaves at the end mark; the rest is read too, or send breaks.
		_, _ = io.Copy(in, stream)
		_ = in.Close()
		_, _ = io.Copy(io.Discard, stream)
		done <- sent()
	}()
	r := bufio.NewReader(out)
	for {
		line, err := r.ReadString('\n')
		if words := dumpWords(strings.TrimSuffix(line, "\n")); len(words) > 1 {
			d.command(words)
		}
		if err != nil {
			break
		}
	}
	err = <-done
	if e := dumped(); err == nil {
		err = e
	}
	// Moved away and back.
	for p, c := range d.changes {
		if c.kind == 'R' && c.old == p {
			delete(d.changes, p)
		}
	}
	return err
}

func (d *differ) command(words []string) {
	root := "./" + filepath.Base(d.b)
	in := func(p string) string {
		if p == root {
			return ""
		}
		return strings.TrimPrefix(p, root+"/")
	}
	p := in(words[1])
	switch words[0] {
	case "mkfile", "mkdir", "mknod", "mkfifo", "mksock", "symlink", "link":
		d.changes[p] = change{kind: 'A'}
	case "rename":
		for _, w := range words[2:] {
			if to, ok := strings.CutPrefix(w, "dest="); ok {
				d.moved(p, in(to))
				return
			}
		}
	case "unlink", "rmdir":
		old, was := d.origin(p)
		delete(d.changes, p)
		if was {
			d.gone[old] = true
		}
	case "write", "update_extent", "clone", "truncate", "chmod", "chown", "fallocate":
		if _, there := d.changes[p]; !there {
			d.changes[p] = change{kind: 'M'}
		}
	}
}

func (d *differ) moved(p, to string) {
	old, was := d.origin(p)
	delete(d.changes, p)
	inside := map[string]change{}
	for x, c := range d.changes {
		if rest, ok := strings.CutPrefix(x, p+"/"); ok {
			inside[to+"/"+rest] = c
			delete(d.changes, x)
		}
	}
	for x, c := range inside {
		d.changes[x] = c
	}
	if was {
		d.changes[to] = change{'R', old}
	} else {
		d.changes[to] = change{kind: 'A'}
	}
}

var (
	wordRe   = regexp.MustCompile(`(?s)(?:\\.|[^\s\\])+`)
	escapeRe = regexp.MustCompile(`(?s)\\([0-7]{3}|.)`)
	escapes  = map[string]string{"a": "\a", "b": "\b", "e": "\x1b", "f": "\f", "n": "\n", "r": "\r", "t": "\t", "v": "\v"}
)

// dumpWords splits a line of btrfs receive --dump at its spaces; in a path they (and other
// odd bytes) are escaped with a backslash.
func dumpWords(line string) []string {
	words := wordRe.FindAllString(line, -1)
	for i, w := range words {
		words[i] = escapeRe.ReplaceAllStringFunc(w, func(s string) string {
			if len(s) == 4 {
				return unescape(s)
			}
			if c, ok := escapes[s[1:]]; ok {
				return c
			}
			return s[1:]
		})
	}
	return words
}

// rsync: live data (or a writable snapshot) cannot be sent, so a dry run of rsync compares
// every file's size, date and owner. It changes nothing.
func (d *differ) rsync() error {
	cmd := long("rsync", "-anx8", "--delete", "--out-format=%i %n", d.b+"/", d.a+"/")
	out, err := output(cmd)
	if err != nil && cmd.ProcessState.ExitCode() != 24 { // 24: a file went away meanwhile
		return err
	}
	for _, l := range lines(out) {
		if p, ok := strings.CutPrefix(l, "*deleting"); ok {
			d.changes[strings.TrimSuffix(strings.TrimLeft(p, " "), "/")] = change{kind: 'D'}
			continue
		}
		if len(l) < 13 {
			continue
		}
		how, p := l[:11], strings.TrimSuffix(l[12:], "/")
		switch {
		case p == ".":
		case strings.Contains(how, "+++"):
			d.changes[p] = change{kind: 'A'}
		// A folder's date changes with its entries: only its owner or mode counts.
		case how[1] != 'd' || strings.ContainsAny(how[2:], "pog"):
			d.changes[p] = change{kind: 'M'}
		}
	}
	return nil
}
