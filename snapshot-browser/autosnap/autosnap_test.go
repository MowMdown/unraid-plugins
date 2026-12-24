package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func in(t *testing.T, zone string) {
	t.Helper()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Skip(err)
	}
	was := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = was })
}

func at(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
	if err != nil {
		panic(err)
	}
	return t
}

func named(names ...string) []Snap {
	list := []Snap{}
	for _, n := range names {
		list = append(list, Snap{Name: n})
	}
	return list
}

func same(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %v\nwant %v", what, got, want)
	}
}

func TestNames(t *testing.T) {
	in(t, "America/New_York")
	now := at("2026-12-23 19:00")
	same(t, "zfs", autosnapName(now, "frequent", "zfs"), "autosnap_2026-12-23_19:00:00_frequently")
	same(t, "btrfs", autosnapName(now, "monthly", "btrfs"), "autosnap_20261223-190000_m")
	for _, fs := range []string{"zfs", "btrfs"} {
		for _, p := range periods {
			period, taken, ok := Snap{Name: autosnapName(now, p, fs)}.autosnap()
			if !ok || period != p || taken != now.Unix() {
				t.Errorf("%s %s reads back as %s %d %v", fs, p, period, taken, ok)
			}
		}
	}
	for _, n := range []string{"manual_20261223-190000", "hold_20261223-190000_h", "autosnap_20261223-190000",
		"autosnap_20261223-190000_x", "autosnap_20261323-190000_h", "syncoid_tower_2026-12-23:19:00:00"} {
		if _, _, ok := (Snap{Name: n}).autosnap(); ok {
			t.Errorf("%s is no autosnap", n)
		}
	}
	// Sanoid in UTC: the filesystem's time counts, not the one in the name.
	_, taken, _ := Snap{Name: "autosnap_2026-12-24_00:00:00_daily", Taken: now.Unix()}.autosnap()
	same(t, "sanoid in UTC", taken, now.Unix())
	same(t, "held", ownName("hold_20261223-190000_h"), "autosnap_20261223-190000_h")
	same(t, "held, another", ownName("hold_mine"), "mine")
}

func TestPeriodStart(t *testing.T) {
	in(t, "America/New_York")
	now := at("2026-11-01 15:50") // a Sunday, the day the clocks go back
	for period, want := range map[string]string{"frequent": "2026-11-01 15:45", "hourly": "2026-11-01 15:00",
		"daily": "2026-11-01 00:00", "weekly": "2026-10-26 00:00", "monthly": "2026-11-01 00:00", "yearly": "2026-01-01 00:00"} {
		same(t, period, periodStart(period, now), at(want).Unix())
	}
}

func TestDue(t *testing.T) {
	in(t, "UTC")
	keep := Keep{Hourly: 2, Daily: 1, Weekly: 1}
	now := at("2026-12-24 10:05")
	same(t, "none yet", due(keep, nil, now), []string{"hourly", "daily", "weekly"})
	same(t, "one still counts", due(keep, named("autosnap_20261224-100000_h", "autosnap_20261223-100000_d",
		"autosnap_20261221-000000_w"), now), []string{"daily"})
	same(t, "a held one counts", due(Keep{Hourly: 1}, named("hold_20261224-100000_h"), now), []string{})
	same(t, "nothing kept", due(Keep{}, nil, now), []string{})
}

func TestExpired(t *testing.T) {
	in(t, "UTC")
	h := named("autosnap_20261224-010000_h", "autosnap_20261224-020000_h", "autosnap_20261224-030000_h",
		"autosnap_20261224-040000_h", "manual_20200101-000000", "hold_20200101-000000_h", "autosnap_20200101-000000_d")
	same(t, "oldest first, the rest left alone", expired(Keep{Hourly: 2, Daily: 1}, h, false),
		[]string{"autosnap_20261224-010000_h", "autosnap_20261224-020000_h"})
	same(t, "a count of 0", expired(Keep{Hourly: 9}, h, false), []string{"autosnap_20200101-000000_d"})
	h[0].base, h[3].held = true, true
	same(t, "bases and held ones stay, and count", expired(Keep{Hourly: 1, Daily: 1}, h, false),
		[]string{"autosnap_20261224-020000_h", "autosnap_20261224-030000_h"})
	h[1].recv = true
	same(t, "received ones stay", expired(Keep{Hourly: 1, Daily: 1}, h, false), []string{"autosnap_20261224-030000_h"})
	same(t, "in the order given", expired(Keep{Hourly: 1},
		named("autosnap_20261224-030000_h", "autosnap_20261224-010000_h"), true), []string{"autosnap_20261224-030000_h"})
}

func TestJobFor(t *testing.T) {
	jobs := []Job{{Pool: "p", Rel: "", Recursive: true}, {Pool: "p", Rel: "a", Recursive: true}, {Pool: "p", Rel: "a/b"}, {Pool: "q", Rel: "x"}}
	for rel, want := range map[string]string{"": "", "z": "", "a": "a", "a/c": "a", "ab": "", "a/b": "a/b", "a/b/c": "a"} {
		same(t, "p/"+rel, jobFor(jobs, "p", rel).Rel, want)
	}
	if j := jobFor(jobs, "q", "x/y"); j != nil {
		t.Errorf("q/x/y has %v", j)
	}
}

func TestCovered(t *testing.T) {
	items := Items{{Rel: ""}, {Rel: "a"}, {Rel: "a/b"}, {Rel: "a/copy", Recv: true}, {Rel: "a/old", Prev: true},
		{Rel: "a/" + strings.Repeat("0f", 32)}, {Rel: "a/tmp/x"}, {Rel: "a/own"}, {Rel: "b"}}
	jobs := []Job{{Pool: "p", Rel: "a", Recursive: true}, {Pool: "p", Rel: "a/own", Enabled: false}}
	set := parseSettings([]byte(`{"hide":["*/tmp/*"]}`))
	same(t, "recursive", covered(items, jobs[0], jobs, set), []string{"a", "a/b"})
	same(t, "Docker layers shown", len(covered(items, jobs[0], jobs, parseSettings([]byte(`{"hide_docker":false}`)))), 4)
}

func TestGlob(t *testing.T) {
	for _, c := range []struct {
		pattern, name string
		match         bool
	}{{"a/*", "a/b/c", true}, {"*db", "app/db", true}, {"a?c", "abc", true}, {"a.c", "abc", false}, {"[a-c]", "b", true},
		{"[!a]", "a", false}, {"[!a]", "b", true}, {"[]a]", "]", true}, {"[a", "[a", true}, {`\*`, "*", true}, {`\*`, "x", false}, {"a", "ab", false}} {
		if re := globRe(c.pattern); re.MatchString(c.name) != c.match {
			t.Errorf("%s with %s: want %v", c.pattern, c.name, c.match)
		}
	}
}

func TestSchedulesFile(t *testing.T) {
	schedulesFile = filepath.Join(t.TempDir(), "sub", "schedules.json")
	s, err := loadSchedules()
	if err != nil || len(s.Jobs) != 0 || len(s.Policies) != 3 {
		t.Fatalf("no file: %v %v", s, err)
	}
	send := func(raw string) error {
		var l lists
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			t.Fatal(err)
		}
		return saveSchedules(l)
	}
	if err := send(`{"policies":{"z":{"hourly":"3"},"a":{"daily":99999}},
		"jobs":[{"pool":"cache","rel":"/app/","enabled":1,"policy":"z"},{"pool":"cache","rel":"","policy":"custom","keep":{"daily":2}}],
		"repls":[{"pool":"cache","rel":"app","target":"remote:nas:tank","every":"never","dst":"a"}]}`); err != nil {
		t.Fatal(err)
	}
	if s, err = loadSchedules(); err != nil {
		t.Fatal(err)
	}
	same(t, "policies, in their order", s.Policies, Policies{{"z", Keep{Hourly: 3}}, {"a", Keep{Daily: 10000}}})
	same(t, "jobs", s.Jobs, []Job{{Pool: "cache", Rel: "app", Enabled: true, Policy: "z", Keep: Keep{Hourly: 3}},
		{Pool: "cache", Policy: "custom", Own: Keep{Daily: 2}, Keep: Keep{Daily: 2}}})
	same(t, "replications", s.Repls, []Repl{{Pool: "cache", Rel: "app", Target: "remote:nas:tank", Every: "daily", Dst: "a"}})

	before, _ := os.ReadFile(schedulesFile)
	for raw, want := range map[string]string{
		`{"policies":{"custom":{}}}`:                                                                       "Bad policy name: custom",
		`{"jobs":[{"pool":"c","rel":"a","policy":"gone"}]}`:                                                "c/a uses policy gone, which does not exist",
		`{"jobs":[{"pool":"c","rel":"../a"}]}`:                                                             "Bad schedule: c/../a",
		`{"jobs":[{"pool":"c","rel":"a"},{"pool":"c","rel":"a/"}]}`:                                        "c/a has two schedules",
		`{"repls":[{"pool":"c","rel":"a","target":"c"}]}`:                                                  "Bad replication: c/a to c",
		`{"repls":[{"pool":"c","rel":"a","target":"d","dst":"gone"}]}`:                                     "c/a to d keeps policy gone on the target, which does not exist",
		`{"repls":[{"pool":"c","rel":"a","target":"d"},{"pool":"c","rel":"a","target":"d","quiet":true}]}`: "c/a to d is there twice",
	} {
		if err := send(raw); err == nil || err.Error() != want {
			t.Errorf("%s:\n got %v\nwant %s", raw, err, want)
		}
	}
	after, _ := os.ReadFile(schedulesFile)
	same(t, "a refused save changes nothing", string(after), string(before))

	// As PHP wrote an empty object, and a list with a gap.
	_ = os.WriteFile(schedulesFile, []byte(`{"policies":[],"jobs":{"1":{"pool":"c","rel":"a","policy":"gone"}}}`), 0o644)
	s, err = loadSchedules()
	if err != nil || len(s.Policies) != 0 || len(s.Jobs) != 1 || s.Jobs[0].Keep != (Keep{}) {
		t.Errorf("from PHP: %+v %v", s, err)
	}
	// Cut short: nothing to run by, and it says so.
	_ = os.WriteFile(schedulesFile, []byte(`{"jobs":[`), 0o644)
	if s, err = loadSchedules(); err == nil || len(s.Jobs) != 0 {
		t.Errorf("a broken file: %v %v", s, err)
	}
}

func TestParsePools(t *testing.T) {
	got := parsePools(`proc /proc proc rw 0 0
tank /mnt/tank zfs rw 0 0
tank/app /mnt/tank/app zfs rw 0 0
/dev/sdb1 /mnt/disks/usb\040one btrfs rw,subvolid=5,subvol=/ 0 0
/dev/sdc1 /mnt/cache btrfs rw,subvolid=256,subvol=/x 0 0
/dev/sdd1 /mnt/disks/pool btrfs rw,subvolid=5,subvol=/ 0 0
/dev/sdd1 /mnt/pool btrfs rw,subvolid=5,subvol=/ 0 0
/dev/sdd1 /mnt/pool/system/docker btrfs rw,subvolid=5,subvol=/ 0 0
`)
	same(t, "pools", got, []Pool{{"tank", "zfs", "tank", "tank"}, {"disks/usb one", "btrfs", "", "/dev/sdb1"}, {"pool", "btrfs", "", "/dev/sdd1"}})
}

func TestParseZFS(t *testing.T) {
	items := parseZFS("tank", "tank\toff\tyes\t-\t-\t-\ntank/app\toff\tyes\t-\t-\t-\ntank/copy\ton\tno\t-\t-\t-\n"+
		"tank/tagged\toff\tyes\tcold/x\t-\t-\ntank/app_rollback\toff\tno\t-\tapp\t-\ntank/got\toff\tyes\t-\t-\tapp\n",
		"tank/app@one\t100\t11\t0\ntank/app@two\t200\t22\t1\ntank/copy@one\t100\t33\t0\n")
	var recv, prev []string
	for _, it := range items {
		if it.Recv {
			recv = append(recv, it.Rel)
		}
		if it.Prev {
			prev = append(prev, it.Rel)
		}
	}
	same(t, "received", recv, []string{"copy", "tagged", "got"})
	same(t, "set aside", prev, []string{"app_rollback"})
	same(t, "snapshots", items.get("app").Snaps, []Snap{{Name: "one", Taken: 100, guid: "11"}, {Name: "two", Taken: 200, guid: "22", held: true}})
}

const btrfsHere = `ID 256 gen 9 top level 5 received_uuid -                                    uuid aaaa path .snapshots
ID 257 gen 9 top level 5 received_uuid -                                    uuid bbbb path my app
ID 258 gen 9 top level 256 received_uuid -                                    uuid s1 path .snapshots/my app/autosnap_20261224-010000_h
ID 259 gen 9 top level 256 received_uuid -                                    uuid s2 path .snapshots/my app/autosnap_20261224-020000_h
ID 260 gen 9 top level 256 received_uuid far1                                 uuid s3 path .snapshots/gone/autosnap_20261224-020000_h
ID 261 gen 9 top level 256 received_uuid -                                    uuid s4 path .snapshots/my app/half
ID 262 gen 9 top level 256 received_uuid -                                    uuid s5 path .snapshots/.root/hold_x
`

func TestBtrfs(t *testing.T) {
	here := parseSubvols(btrfsHere)
	items := arrangeBtrfs(here, func(path string) int64 { return int64(len(path)) },
		func(dir, name string) bool { return name == "half" })
	rels := []string{}
	for _, it := range items {
		rels = append(rels, it.Rel)
	}
	same(t, "items", rels, []string{"", "my app", "gone"})
	same(t, "snapshots", len(items.get("my app").Snaps), 2)
	if !items.get("").Snaps[0].held || !items.get("gone").Recv || !items.get("gone").Snaps[0].recv {
		t.Error("held or received is not seen")
	}
	// The other pool has a copy of the first, under another name, and the
	// source of the one received here.
	shared := sharedBtrfs(here, []subvol{{path: ".snapshots/my app/renamed", uuid: "t1", received: "s1"},
		{path: ".snapshots/other/x", uuid: "t2", received: "s2"}, {path: ".snapshots/gone/y", uuid: "far1", received: "-"}})
	same(t, "a copy there", shared("my app", items.get("my app").Snaps[0]), true)
	same(t, "a copy of another subvolume", shared("my app", items.get("my app").Snaps[1]), false)
	same(t, "from there", shared("gone", items.get("gone").Snaps[0]), true)
}
