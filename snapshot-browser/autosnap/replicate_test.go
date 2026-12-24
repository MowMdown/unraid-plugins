package main

import "testing"

func TestBase(t *testing.T) {
	here := []known{{"a", []string{"1"}}, {"b", []string{"2"}}, {"hold_c", []string{"3"}}, {"d", []string{"4", "far"}}}
	for _, c := range []struct {
		what   string
		theirs []known
		want   [2]string
	}{
		{"none", nil, [2]string{}},
		{"nothing shared", []known{{"a", []string{"9"}}}, [2]string{}},
		{"the newest of theirs, renamed here", []known{{"a", []string{"1"}}, {"c", []string{"x", "3"}}, {"z", []string{"9"}}}, [2]string{"hold_c", "c"}},
		{"by what it was received as here", []known{{"q", []string{"far"}}}, [2]string{"d", "q"}},
	} {
		base, there := findBase(here, c.theirs)
		same(t, c.what, [2]string{base, there}, c.want)
	}
}

func TestPick(t *testing.T) {
	here := []known{{"autosnap_1", []string{"1"}}, {"manual", []string{"2"}}, {"autosnap_2", []string{"3"}}, {"mine", []string{"4"}}, {"autosnap_3", []string{"5"}}}
	pick := func(fs, base, want string, theirs ...known) ([]string, string) {
		r := &replication{from: Pool{ID: "p", FS: fs}, rel: "x", to: &here2{}, base: base, want: want}
		list, err := r.pick(here, theirs)
		if err != nil {
			return list, err.Error()
		}
		return list, ""
	}
	first := known{"autosnap_1", []string{"x", "1"}}
	list, _ := pick("btrfs", "", "")
	same(t, "all autosnaps at first", list, []string{"autosnap_1", "autosnap_2", "autosnap_3"})
	list, _ = pick("btrfs", "autosnap_1", "", first)
	same(t, "those after the base", list, []string{"autosnap_2", "autosnap_3"})
	list, _ = pick("zfs", "autosnap_1", "mine", first)
	same(t, "the picked one in its place", list, []string{"autosnap_2", "mine", "autosnap_3"})
	third := known{"autosnap_3", []string{"5"}}
	list, _ = pick("btrfs", "autosnap_3", "mine", third)
	same(t, "one older than the base", list, []string{"mine"})
	_, err := pick("zfs", "autosnap_3", "mine", third)
	same(t, "one older than the base, zfs", err, "there already has the newer snapshot autosnap_3, and zfs only takes snapshots newer than the ones it has: mine can't be sent any more")
	_, err = pick("btrfs", "autosnap_1", "autosnap_1", first)
	same(t, "one it has", err, errHasIt.Error())
	_, err = pick("btrfs", "autosnap_1", "gone", first)
	same(t, "one that is gone", err, "no read-only snapshot gone of p/x")
}

type here2 struct{ target }

func (*here2) name() string { return "there" }

func TestMirrored(t *testing.T) {
	copies := named("autosnap_20261224-010000_h", "manual", "autosnap_20261224-020000_h", "autosnap_20261224-030000_h", "autosnap_20261224-040000_h")
	copies[3].Base = []string{"p"}
	still := func(names ...string) func(Snap) bool {
		return func(s Snap) bool {
			for _, n := range names {
				if n == s.Name {
					return true
				}
			}
			return false
		}
	}
	same(t, "those the source lost, but the base", mirrored(copies, still("autosnap_20261224-040000_h")),
		[]string{"autosnap_20261224-010000_h", "autosnap_20261224-020000_h"})
	same(t, "a source with none of them", len(mirrored(copies, still())), 0)
}

func TestHeldNames(t *testing.T) {
	for name, held := range map[string]string{"autosnap_20261224-010000_h": "hold_20261224-010000_h", "mine": "hold_mine", "autosnap_odd": "hold_autosnap_odd"} {
		same(t, "held", heldName(name), held)
		same(t, "released", ownName(held), name)
	}
	same(t, "never held", ownName("holder"), "holder")
}
