package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
)

// ======== Rewrite ========

// Rewriting a zfs dataset: all its files are copied into a new one, <name>.rewrite, with the
// properties picked, as those only apply to what is written after a change. The old one is left
// as it is; a swap then trades their places.

const rewritten = ".rewrite"

func rewrite(q *request) (any, error) {
	if unraid.Stopping() {
		return nil, errArrayStopping
	}
	if q.pool.FS != "zfs" || !q.isOne() || q.rel == "" || q.item.Mnt == "" || q.item.Recv || q.item.Prev != "" {
		return nil, errors.New("Unknown dataset")
	}
	rel, to, live := q.rel, q.rel+rewritten, string(q.item.Mnt)
	if err := q.taken(to); err != nil {
		return nil, fmt.Errorf("%w: rename or delete it first", err)
	}
	if inside := q.items.inside(rel); len(inside) > 0 {
		return nil, fmt.Errorf("%s has child datasets (%s): they would not be in the copy. Move them out first.", rel, strings.Join(inside, ", "))
	}
	set, _, err := q.postedProps()
	if err != nil {
		return nil, err
	}
	ds := q.pool.dataset(rel)
	mine, _ := zfsGet(ds, "encryption")
	if above, _ := zfsGet(path.Dir(ds), "encryption"); mine != "off" && above == "off" {
		return nil, fmt.Errorf("%s is encrypted and %s is not, so the copy would not be encrypted", rel, path.Dir(ds))
	}
	if !q.task {
		const risk = "Data written to the current dataset during a rewrite will not transfer.\nStop all containers and/or VMs first."
		if err := q.warn(rel+" is in use", q.pool.using(live, false), risk); err != nil {
			return nil, err
		}
		return q.asTask("rel", "props"), nil
	}

	q.say("Rewriting %s into %s", rel, to)
	needs, err := rewriteNeeds(ds, set)
	if err != nil {
		return nil, err
	}
	if !q.room(needs, available(path.Dir(ds))) {
		return nil, errors.New("Not enough free space, nothing changed")
	}
	options, readonly, err := rewriteOptions(ds, set)
	if err != nil {
		return nil, err
	}
	// Copied from a snapshot, so that all of it is of one moment.
	snap := "rewrite_" + stamp()
	if _, err := run("zfs", "snapshot", ds+"@"+snap); err != nil {
		return nil, err
	}
	err = q.copyDataset(live+"/.zfs/snapshot/"+snap, ds, q.pool.dataset(to), options)
	_, kept := run("zfs", "destroy", ds+"@"+snap)
	if err != nil {
		return nil, fmt.Errorf("%w. %s is unchanged", err, rel)
	}
	left := ""
	if kept != nil {
		left += fmt.Sprintf(", but could not delete %s@%s", ds, snap)
	}
	if readonly {
		if _, err := run("zfs", "set", "readonly=on", q.pool.dataset(to)); err != nil {
			left += ", but could not make it read-only"
		}
	}
	return message("Rewrote %s into %s%s. %s is unchanged: use Swap on %s to put it in its place.", rel, to, left, rel, to), nil
}

// copyDataset copies a snapshot of ds into a new dataset, made under a staging name that goes again
// when something fails. The footer shows how much of the data is there, before compression.
func (q *request) copyDataset(from, ds, to string, options []string) (err error) {
	made := staging(path.Dir(to))
	data := func(ds string) int64 {
		value, _ := zfsGet(ds, "logicalreferenced")
		n, _ := strconv.ParseInt(value, 10, 64)
		return n
	}
	all := max(1, data(ds))
	ended := inFooter(func(done string) any {
		return object{"id": os.Getpid(), "at": time.Now().Unix(), "name": label(q.pool.ID, q.rel), "percent": min(99, data(made)*100/all), "done": done}
	})
	defer func() { ended(err) }()
	defer func() {
		if there, _ := zfsGet(made, "type"); err != nil && there != "" {
			q.say("Undoing: deleting %s", made)
			_, _ = run("zfs", "destroy", "-r", made)
		}
	}()
	argv := []string{"zfs", "create"}
	for _, option := range options {
		argv = append(argv, "-o", option)
	}
	_, err = run(append(argv, made)...)
	if mounted, _ := zfsGet(made, "mounted"); err == nil && mounted != "yes" {
		err = errors.New("The new dataset is not mounted")
	}
	if err != nil {
		return err
	}
	q.say("Created %s", made)
	q.say("Settings: %s", strings.Join(options, ", "))
	in, _ := zfsGet(made, "mountpoint")
	// Opening it mounts it: before that its files are not on its filesystem, and not counted.
	if _, err := os.ReadDir(from); err != nil {
		return fmt.Errorf("Cannot open the snapshot: %w", err)
	}
	if err := q.copyInto(from, in, "--reflink=never"); told.Err() != nil {
		return errors.New("Aborted")
	} else if err != nil {
		q.say("%v", err)
		return errors.New("Copy failed")
	}
	if err := like(in, from); err != nil {
		return fmt.Errorf("Cannot set owner and permissions: %w", err)
	}
	_, err = run("zfs", "rename", made, to)
	return err
}

// rewriteNeeds is the most the copy can take. Compressed in another way, that is its size
// without compression.
func rewriteNeeds(ds string, set map[string]string) (int64, error) {
	is, _ := zfsGet(ds, "compression")
	will, changes := set["compression"]
	if changes && will == "" {
		will, _ = zfsGet(path.Dir(ds), "compression")
	}
	size := "referenced"
	if changes && will != is && is != "off" {
		size = "logicalreferenced"
	}
	value, _ := zfsGet(ds, size)
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("Cannot read the size of %s, nothing changed", ds)
	}
	return n, nil
}

// rewriteOptions are the settings of ds with the changes in set ("": not set), name=value.
// readonly is apart: it is written to first.
func rewriteOptions(ds string, set map[string]string) (options []string, readonly bool, err error) {
	own, err := cloneOptions(ds)
	props := map[string]string{}
	for _, option := range own {
		if name, value, is := strings.Cut(option, "="); is {
			props[name] = value
		}
	}
	// These can only be set when it is made.
	for _, name := range []string{"casesensitivity", "normalization", "utf8only"} {
		props[name], _ = zfsGet(ds, name)
	}
	maps.Copy(props, set)
	readonly = props["readonly"] == "on"
	for _, name := range slices.Sorted(maps.Keys(props)) {
		if value := props[name]; name != "canmount" && name != "readonly" && value != "" && value != "-" {
			options = append(options, name+"="+value)
		}
	}
	return options, readonly, err
}

// swap, on zfs: a rewritten one takes the place of the one it was made from, which is set aside
// as by a rollback: Revert puts it back.
func swap(q *request) (any, error) {
	if err := mayDestroy(); err != nil {
		return nil, err
	}
	rel, is := strings.CutSuffix(q.rel, rewritten)
	if q.pool.FS != "zfs" || !is || !q.isOne() || q.item.Recv || q.item.Prev != "" {
		return nil, errors.New("Not a rewritten dataset")
	}
	old := q.items.get(rel)
	if old == nil || rel == "" || old.Recv || old.Prev != "" {
		return nil, fmt.Errorf("%s is not here to swap with", rel)
	}
	if err := q.items.notRolledBack(rel); err != nil {
		return nil, err
	}
	for _, it := range []*Item{old, q.item} {
		if inside := q.items.inside(it.Rel); len(inside) > 0 {
			return nil, fmt.Errorf("%s has child datasets (%s): move them out first.", it.Rel, strings.Join(inside, ", "))
		}
		if it.Mnt == "" {
			continue
		}
		// Not one to go past: what runs would keep using the old one.
		if using := q.pool.using(string(it.Mnt), true); len(using) > 0 {
			return nil, fmt.Errorf("%s is in use (%s). Stop Docker and VMs first.", it.Rel, strings.Join(using, ", "))
		}
	}
	// It goes in unmounted, and gets the mount settings of the place.
	live, in := q.pool.dataset(rel), q.pool.dataset(q.rel)
	canmount, _ := zfsGet(in, "canmount")
	mounted, _ := zfsGet(in, "mounted")
	back := func() {
		_, _ = run("zfs", "set", "canmount="+canmount, in)
		if mounted == "yes" {
			_, _ = run("zfs", "mount", in)
		}
	}
	_, _ = run("zfs", "set", "canmount=noauto", in)
	if mounted == "yes" {
		if _, err := run("zfs", "unmount", in); err != nil {
			back()
			return nil, fmt.Errorf("Cannot unmount %s, nothing changed: %w", q.rel, err)
		}
	}
	out := live + "_rollback_" + stamp()
	after, err := swapZFS(live, in, out, rel, false)
	if err != nil {
		back()
		return nil, err
	}
	if after != nil {
		return nil, after
	}
	return message("Swapped %s with %s. The old one is saved as %s: Revert puts it back, and deleting it keeps the new one.", rel, q.rel, path.Base(out)), nil
}
