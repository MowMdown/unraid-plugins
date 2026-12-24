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
	h[0].Base, h[3].held = []string{"cold"}, true
	same(t, "bases and held ones stay, and count", expired(Keep{Hourly: 1, Daily: 1}, h, false),
		[]string{"autosnap_20261224-020000_h", "autosnap_20261224-030000_h"})
	h[1].Recv = true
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
	items := Items{{Rel: ""}, {Rel: "a"}, {Rel: "a/b"}, {Rel: "a/copy", Recv: true}, {Rel: "a/old", Prev: "a"},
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
		s := &Schedules{}
		if err := json.Unmarshal([]byte(raw), s); err != nil {
			t.Fatal(err)
		}
		return s.save()
	}
	if err := send(`{"policies":{"z":{"hourly":3},"a":{"daily":9}},
		"jobs":[{"pool":"cache","rel":"/app/","enabled":true,"policy":"z"},{"pool":"cache","rel":"","policy":"custom","keep":{"daily":2}}],
		"repls":[{"pool":"cache","rel":"app","target":"remote:nas:tank","every":"daily","dst":"a"}]}`); err != nil {
		t.Fatal(err)
	}
	if s, err = loadSchedules(); err != nil {
		t.Fatal(err)
	}
	same(t, "policies, in their order", s.Policies, Policies{{"z", Keep{Hourly: 3}}, {"a", Keep{Daily: 9}}})
	same(t, "jobs", s.Jobs, []Job{{Pool: "cache", Rel: "app", Enabled: true, Policy: "z", Keep: Keep{Hourly: 3}},
		{Pool: "cache", Policy: "custom", Own: Keep{Daily: 2}, Keep: Keep{Daily: 2}}})
	same(t, "replications", s.Repls, []Repl{{Pool: "cache", Rel: "app", Target: "remote:nas:tank", Every: "daily", Dst: "a"}})

	before, _ := os.ReadFile(schedulesFile)
	for raw, want := range map[string]string{
		`{"policies":{"custom":{}}}`:                        "Bad policy name: custom",
		`{"jobs":[{"pool":"c","rel":"a","policy":"gone"}]}`: "c/a uses policy gone, which does not exist",
		`{"jobs":[{"pool":"c","rel":"../a"}]}`:              "Bad schedule: c/../a",
		`{"jobs":[{"pool":"c","rel":"a","policy":"custom"},{"pool":"c","rel":"a/","policy":"custom"}]}`:                        "c/a has two schedules",
		`{"repls":[{"pool":"c","rel":"a","target":"c"}]}`:                                                                      "Bad replication: c/a to c",
		`{"repls":[{"pool":"c","rel":"a","target":"d"}]}`:                                                                      "Bad period for c/a to d: ",
		`{"repls":[{"pool":"c","rel":"a","target":"d","every":"daily","dst":"gone"}]}`:                                         "c/a to d keeps policy gone on the target, which does not exist",
		`{"repls":[{"pool":"c","rel":"a","target":"d","every":"daily"},{"pool":"c","rel":"a","target":"d","every":"weekly"}]}`: "c/a to d is there twice",
	} {
		if err := send(raw); err == nil || err.Error() != want {
			t.Errorf("%s:\n got %v\nwant %s", raw, err, want)
		}
	}
	after, _ := os.ReadFile(schedulesFile)
	same(t, "a refused save changes nothing", string(after), string(before))

	// As PHP wrote it: an empty object as a list, and no counts but custom ones.
	_ = os.WriteFile(schedulesFile, []byte(`{"policies":[],"jobs":[{"pool":"c","rel":"a","policy":"gone"}]}`), 0o644)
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

const (
	zfsDatasets = "tank\t9\t90\t/mnt/tank\toff\tyes\t-\t-\t-\n" +
		"tank/app\t5\t90\t/mnt/tank/app\toff\tyes\t-\t-\t-\n" +
		"tank/copy\t5\t90\t/mnt/tank/copy\ton\tno\t-\t-\t-\n" +
		"tank/tagged\t5\t90\tnone\toff\tyes\tcold/x\t-\t-\n" +
		"tank/app_rollback\t5\t90\t/mnt/tank/app_rollback\toff\tno\t-\tapp\t-\n" +
		"tank/got\t5\t90\t/mnt/tank/got\toff\tyes\t-\t-\tapp\n"
	zfsSnaps = "tank/app@one\t1\t100\t11\t0\ntank/app@two\t2\t200\t22\t1\ntank/copy@one\t1\t100\t33\t0\n"
)

func TestParseZFS(t *testing.T) {
	items := parseZFS("tank", zfsDatasets, zfsSnaps)
	var recv, prev []string
	for _, it := range items {
		if it.Recv {
			recv = append(recv, it.Rel)
		}
		if it.Prev != "" {
			prev = append(prev, it.Rel)
		}
	}
	same(t, "received", recv, []string{"copy", "tagged", "got"})
	same(t, "set aside", prev, []string{"app_rollback"})
	app, small := items.get("app"), int64(2)
	same(t, "a snapshot", app.Snaps[1], Snap{Name: "two", Path: "/mnt/tank/app/.zfs/snapshot/two", RO: true, Used: &small,
		Created: 200, Taken: 200, IDs: []string{"22"}, held: true})
	copied := items.get("copy")
	if copied.Mnt != "" || copied.place != "/mnt/tank/copy" || copied.Snaps[0].Path != "" || items.get("tagged").Mnt != "" {
		t.Error("one that isn't mounted has a path")
	}

	// All of tank/app is on the pool cold as well, but not what a dry run adds.
	app.Snaps = append(app.Snaps, Snap{Name: "dry"})
	markOn(items, "cold", func(rel string, s Snap) (string, bool) { return "there", rel == "app" })
	same(t, "bases", []int{len(app.Snaps[0].Base), len(app.Snaps[1].Base), len(app.Snaps[2].Base)}, []int{0, 1, 0})
	same(t, "peers", app.Snaps[0].Peers, []string{"cold"})
}

const btrfsHere = `ID 256 gen 9 top level 5 parent_uuid - received_uuid -                                    uuid aaaa path .snapshots
ID 257 gen 9 top level 5 parent_uuid s1 received_uuid -                                    uuid bbbb path my app
ID 258 gen 9 top level 256 parent_uuid old received_uuid -                                    uuid s1 path .snapshots/my app/autosnap_20261224-010000_h
ID 259 gen 9 top level 256 parent_uuid old received_uuid -                                    uuid s2 path .snapshots/my app/autosnap_20261224-020000_h
ID 263 gen 9 top level 256 parent_uuid bbbb received_uuid -                                    uuid s6 path .snapshots/my app/autosnap_20261224-030000_h
ID 260 gen 9 top level 256 parent_uuid - received_uuid far1                                 uuid s3 path .snapshots/gone/autosnap_20261224-020000_h
ID 261 gen 9 top level 256 parent_uuid - received_uuid -                                    uuid s4 path .snapshots/my app/half
ID 262 gen 9 top level 256 parent_uuid - received_uuid -                                    uuid s5 path .snapshots/.root/hold_x
`

func TestBtrfs(t *testing.T) {
	b := btrfsPool{top: "/mnt/p", all: parseSubvols(btrfsHere), ro: map[string]bool{".snapshots/my app/autosnap_20261224-010000_h": true},
		receiving: func(sv subvol) bool { return strings.HasSuffix(sv.path, "/half") },
		from:      func(rel string) string { return "box:cold/" + rel }}
	items := b.items()
	rels := []string{}
	for _, it := range items {
		rels = append(rels, it.Rel)
	}
	same(t, "items", rels, []string{"", "my app", "gone"})
	root, app, gone := items[0], items[1], items[2]
	same(t, "still receiving", root.Receiving, 1)
	same(t, "held", root.Snaps[0].Holds, []string{manualHold})
	same(t, "fast forward", []bool{app.Snaps[0].Ahead, app.Snaps[1].Ahead, app.Snaps[2].Ahead}, []bool{false, true, false})
	if !app.Snaps[0].RO || app.Snaps[1].RO || app.Recv || !gone.Recv || !gone.Orphan || !gone.Snaps[0].Recv || gone.From != "box:cold/gone" {
		t.Error("read-only or received is wrong")
	}

	setSizes(items, 700, 300, "qgroupid  rfer excl max_rfer max_excl\n-------- ---- ---- -------- --------\n0/257 100 40 150 none\n0/258 90 8 none none\n")
	same(t, "sizes", []int64{*root.Used, *root.Free, *app.Used, *app.Free, *app.Snaps[0].Used}, []int64{700, 300, 100, 50, 8})
	same(t, "not counted", app.Snaps[1].Used, (*int64)(nil))

	// The other pool has a copy of the first, under another name, and the
	// source of the one received here.
	there := btrfsFinder([]subvol{{path: ".snapshots/my app/renamed", uuid: "t1", received: "s1"},
		{path: ".snapshots/other/x", uuid: "t2", received: "s2"}, {path: ".snapshots/gone/y", uuid: "far1"}})
	for _, c := range []struct {
		it   *Item
		i    int
		name string
	}{{app, 0, "renamed"}, {app, 1, ""}, {gone, 0, "y"}} {
		if name, ok := there(c.it.Rel, c.it.Snaps[c.i]); name != c.name || ok != (c.name != "") {
			t.Errorf("%s there: %q, want %q", c.it.Snaps[c.i].Name, name, c.name)
		}
	}
}

// The pages get lists in their order, and null for what isn't there.
func TestItemsJSON(t *testing.T) {
	got, err := json.Marshal(Items{{Rel: "b", Snaps: Snaps{{Name: "2"}, {Name: "1"}}}, {Rel: "a"}})
	same(t, "error", err, nil)
	snap := `{"path":null,"ro":false,"used":null,"created":0,"taken":0,"recv":false}`
	same(t, "JSON", string(got), `{"b":{"mnt":null,"ro":false,"snaps":{"2":`+snap+`,"1":`+snap+`},"used":null,"free":null},`+
		`"a":{"mnt":null,"ro":false,"snaps":{},"used":null,"free":null}}`)
}
