package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mowmdown/unraid-plugins/snapshot-browser/unraid"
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
		"daily": "2026-11-01 00:00", "weekly": "2026-11-01 00:00", "monthly": "2026-11-01 00:00", "yearly": "2026-01-01 00:00"} {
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
	same(t, "the newest stay, of any period, and count", expired(Keep{Hourly: 1, Newest: 3}, h, false),
		[]string{"autosnap_20200101-000000_d", "autosnap_20261224-010000_h"})
	same(t, "a minimum, not extra", expired(Keep{Hourly: 3, Daily: 1, Newest: 2}, h, false), []string{"autosnap_20261224-010000_h"})
	same(t, "more than there are", expired(Keep{Newest: 99}, h, false), []string{})
	same(t, "the newest in the order given", expired(Keep{Newest: 1},
		named("autosnap_20261224-030000_h", "autosnap_20261224-010000_h"), true), []string{"autosnap_20261224-030000_h"})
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
	s := loadSchedules()
	if err := checkSaved(); err != nil || len(s.Jobs) != 0 || len(s.Policies) != 3 {
		t.Fatalf("no file: %v %v", s, err)
	}
	send := func(raw string) error {
		s := &Schedules{}
		if err := json.Unmarshal([]byte(raw), s); err != nil {
			t.Fatal(err)
		}
		return s.save()
	}
	if err := send(`{"policies":{"z":{"hourly":3,"newest":5},"a":{"daily":9}},
		"jobs":[{"pool":"cache","rel":"/app/","enabled":true,"policy":"z"},{"pool":"cache","rel":"","policy":"custom","keep":{"daily":2}}],
		"repls":[{"pool":"cache","rel":"app","target":"remote:nas:tank","every":"daily","dst":"a"}]}`); err != nil {
		t.Fatal(err)
	}
	s = loadSchedules()
	same(t, "policies, in their order", s.Policies, Policies{{"z", Keep{Hourly: 3, Newest: 5}}, {"a", Keep{Daily: 9}}})
	same(t, "jobs", s.Jobs, []Job{{Pool: "cache", Rel: "app", Enabled: true, Policy: "z", Keep: Keep{Hourly: 3, Newest: 5}},
		{Pool: "cache", Policy: "custom", Own: Keep{Daily: 2}, Keep: Keep{Daily: 2}}})
	same(t, "replications", s.Repls, []Repl{{Pool: "cache", Rel: "app", Target: "remote:nas:tank", Every: "daily", Dst: "a"}})

	before, _ := os.ReadFile(schedulesFile)
	for raw, want := range map[string]string{
		`{"policies":{"custom":{}}}`:                        "Bad policy name: custom",
		`{"jobs":[{"pool":"c","rel":"a","policy":"gone"}]}`: "c/a uses policy gone, which does not exist",
		`{"jobs":[{"pool":"c","rel":"../a"}]}`:              "c/../a: " + errBadName.Error(),
		`{"jobs":[{"pool":"c","rel":"a","policy":"custom"},{"pool":"c","rel":"a/","policy":"custom"}]}`:                        "c/a has two schedules",
		`{"repls":[{"pool":"c","rel":"a","target":"c"}]}`:                                                                      "Bad replication: c/a to c",
		`{"repls":[{"pool":"c","rel":"a","target":"d"}]}`:                                                                      "Bad period for c/a to d: ",
		`{"repls":[{"pool":"c","rel":"a","target":"d","every":"0 0 31 2 *"}]}`:                                                 "Bad period for c/a to d: 0 0 31 2 *",
		`{"repls":[{"pool":"c","rel":"a","target":"d","every":"0 25 * * *"}]}`:                                                 "Bad period for c/a to d: 0 25 * * *",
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
	s = loadSchedules()
	if err := checkSaved(); err != nil || len(s.Policies) != 0 || len(s.Jobs) != 1 || s.Jobs[0].Keep != (Keep{}) {
		t.Errorf("from PHP: %+v %v", s, err)
	}
	for _, damaged := range []string{`{"jobs":[`, ``, `{"jobs":"x"}`} {
		_ = os.WriteFile(schedulesFile, []byte(damaged), 0o644)
		if checkSaved() == nil {
			t.Errorf("not seen as damaged: %q", damaged)
		}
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
		Created: 200, Taken: 200, IDs: []string{"22"}, UUIDs: []string{"22"}, held: true})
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

	// One that was imported still says where its copies came from.
	same(t, "not received", app.From, "")
	b.all = append(b.all, subvol{path: "gone", uuid: "live", parent: "s3"})
	for _, it := range b.items() {
		if it.Rel == "gone" && (it.Recv || !it.Snaps[0].Recv || it.From != "box:cold/gone") {
			t.Error("imported is wrong")
		}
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

// ======== Remote servers ========

const aKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPrAjCKZabcdefghijklmnopqrstuvwxyz0123456789+/AB"

func TestKeys(t *testing.T) {
	same(t, "the key alone", parseKey(" "+aKey+"  snapshot-browser@tower.local\n"), aKey)
	for _, bad := range []string{"", "ssh-ed25519", "ssh-dss " + aKey[12:], `command="sh" ` + aKey, "ssh-ed25519 short"} {
		same(t, bad, parseKey(bad), "")
	}
	for pasted, want := range map[string]string{aKey + " snapshot-browser@tower.local": "tower", aKey: "", aKey + " me@my nas": "my-nas", aKey + " @--x": "x"} {
		same(t, "name", keyName(pasted), want)
	}
}

func TestAuthorizedKeys(t *testing.T) {
	mine := "# mine\nssh-rsa AAAA me\n"
	accept := []AcceptFrom{{Name: "box", Key: aKey, From: "192.0.2.0/24,!192.0.2.9", Enabled: true}, {Name: "off", Key: aKey},
		{Name: "bad", Key: aKey, From: `x" y`, Enabled: true}, {Name: `a" b`, Key: aKey, Enabled: true}}
	now := withKeys(mine, accept)
	line, _ := strings.CutPrefix(now, mine)
	if strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, " snapshot-browser@box\n") || !strings.HasPrefix(line, `command="/usr/local/emhttp/plugins/snapshot-browser/scripts/autosnap serve box",restrict,from="192.0.2.0/24,!192.0.2.9" `+aKey) {
		t.Errorf("ours:\n%s", line)
	}
	same(t, "again", withKeys(now+"after\n", accept), mine+"after\n"+line)
	same(t, "none any more", withKeys(now, nil), mine)
	same(t, "nothing left", withKeys(line, nil), "")
	old := "# BEGIN snapshot-browser paired servers (managed by the plugin: Snapshot Browser > Remote)\r\ncommand=\"x\" " + aKey + " snapshot-browser:box\r\n# END snapshot-browser paired servers\r\n"
	same(t, "of an older version, with Windows line endings", withKeys("ssh-rsa AAAA me\r\n"+old+"after\r\n", accept), "ssh-rsa AAAA me\nafter\n"+line)
}

func TestRemotesFile(t *testing.T) {
	r := parseRemotes([]byte(`{"servers":[{"name":"nas","key":"k","host":"192.0.2.2","port":2222},{"name":"in","key":"j"}],
		"send":[{"name":"nas","pools":{"tank":"zfs","disks/a":"btrfs"}},{"name":"in"},{"name":"gone"}],
		"accept":[{"name":"in","pools":["cache"],"enabled":true}]}`))
	same(t, "send", r.Send, []SendTo{{"nas", "192.0.2.2", 2222, byName[string]{"tank": "zfs", "disks/a": "btrfs"}}})
	same(t, "accept", r.Accept, []AcceptFrom{{Name: "in", Key: "j", Pools: []string{"cache"}, Enabled: true}})
	same(t, "targets", r.targets("btrfs"), byName[string]{"remote:nas:disks/a": "nas:a"})
	same(t, "nothing", len(parseRemotes(nil).Servers), 0)
}

// The pages show pools as people sort them, and PHP wrote an empty object as [].
func TestByName(t *testing.T) {
	var ids struct {
		IDs   copyIDs
		Pools byName[int]
	}
	same(t, "read", json.Unmarshal([]byte(`{"ids":{"b":"2","a":"1"},"pools":[]}`), &ids), nil)
	same(t, "in their order", ids.IDs, copyIDs{{"b", []string{"2"}}, {"a", []string{"1"}}})
	ids.Pools["disk10"], ids.Pools["disk2"] = 1, 2
	now, _ := json.Marshal(ids)
	same(t, "written", string(now), `{"IDs":{"b":"2","a":"1"},"Pools":{"disk2":2,"disk10":1}}`)
}

func TestSharedWith(t *testing.T) {
	here := Snaps{{Name: "a", IDs: []string{"1"}}, {Name: "b", IDs: []string{"2", "far"}}}
	// b came back from there: it arrived there first, but is the newest here.
	theirs := []known{{"bb", []string{"far"}}, {"x", []string{"9"}}, {"a", []string{"1"}}}
	same(t, "in the order they arrived there", sharedWith(here, theirs), []pair{{"b", "bb"}, {"a", "a"}})
	same(t, "one there twice", sharedWith(here, append(theirs, known{"b", []string{"2"}})), []pair{{"a", "a"}, {"b", "b"}})
}

// ======== Replication ========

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

func TestBaseNames(t *testing.T) {
	const a, b, c, d = "20261224-010000_h", "20261224-020000_h", "20261224-030000_h", "20261224-040000_d"
	one := "base_" + b + "_backup+my_pool"
	same(t, "its pools", baseFor(one), []string{"backup", "my_pool"})
	same(t, "its own name", ownName(one), "autosnap_"+b)
	held := "hold_" + b + "_backup+my_pool"
	same(t, "held", heldName(one), held)
	same(t, "held, its pools", baseFor(held), []string{"backup", "my_pool"})
	same(t, "held, its own name", ownName(held), "autosnap_"+b)
	same(t, "held, as a copy", unbased(held), "hold_"+b)
	same(t, "released", releasedName(held), one)
	same(t, "released, no base", releasedName("hold_"+b), "autosnap_"+b)
	same(t, "released, another", releasedName("hold_mine"), "mine")
	_, _, counts := Snap{Name: held}.autosnap()
	same(t, "a held one doesn't count", counts, false)
	same(t, "not one", len(baseFor("base_mine")), 0)
	period, _, _ := Snap{Name: one}.autosnap()
	same(t, "counts as the autosnap it is", period, "hourly")
	for name, pool := range map[string]string{"disks/usb": "usb", "remote:box:disks/usb": "usb", "remote:box:tank": "tank", "box/tank": "tank"} {
		same(t, name, poolName(name), pool)
	}
	// to is what the folder holds after one is sent.
	to := func(names []string, snap, before, pool string, targets int) []string {
		names = slices.Clone(names)
		for _, r := range newBase(names, snap, before, pool, targets) {
			names[slices.Index(names, r[0])] = r[1]
		}
		return names
	}
	auto := func(at string) string { return "autosnap_" + at }
	base := func(at, pools string) string { return "base_" + at + "_" + pools }
	all := []string{auto(a), auto(b), auto(c), auto(d)}
	x := to(all, auto(a), "", "backup", 1)
	same(t, "the first", x, []string{base(a, "backup"), auto(b), auto(c), auto(d)})
	x = to(x, auto(b), base(a, "backup"), "backup", 1)
	same(t, "the next", x, []string{auto(a), base(b, "backup"), auto(c), auto(d)})
	x = to(x, base(b, "backup"), "", "tank", 1)
	same(t, "a second pool", x, []string{auto(a), base(b, "backup+tank"), auto(c), auto(d)})
	x = to(x, auto(c), base(b, "backup+tank"), "backup", 1)
	same(t, "one goes on", x, []string{auto(a), base(b, "tank"), base(c, "backup"), auto(d)})
	x = to(all, auto(a), "", "backup", 2)
	x = to(x, auto(c), auto(a), "backup", 2)
	same(t, "two of one name", x, []string{base(a, "backup"), auto(b), base(c, "backup"), auto(d)})
	x = to(x, base(c, "backup"), base(a, "backup"), "backup", 2)
	same(t, "the other one too", x, []string{auto(a), auto(b), base(c, "backup"), auto(d)})
	x = to(x, auto(d), base(c, "backup"), "backup", 2)
	same(t, "and one ahead again", x, []string{auto(a), auto(b), base(c, "backup"), base(d, "backup")})
	x = to([]string{auto(b), "hold_" + a + "_backup"}, auto(b), base(a, "backup"), "backup", 1)
	same(t, "a held one before", x, []string{base(b, "backup"), "hold_" + a})
	x = to([]string{auto(b), "hold_" + a + "_backup+tank"}, auto(b), "hold_"+a+"_backup+tank", "backup", 1)
	same(t, "a held one for two", x, []string{base(b, "backup"), "hold_" + a + "_tank"})
	x = to([]string{base(b, "backup"), auto(c), "hold_" + a + "_backup"}, auto(c), "", "backup", 2)
	same(t, "the oldest stays, held or not", x, []string{auto(b), base(c, "backup"), "hold_" + a + "_backup"})
	same(t, "a manual one", len(newBase([]string{"mine"}, "mine", "", "backup", 1)), 0)
}

func TestClockWentBack(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip(err)
	}
	for at, want := range map[string]bool{"2026-11-01T05:30:00Z": false, "2026-11-01T06:30:00Z": true, "2026-11-01T07:30:00Z": false, "2026-03-08T07:30:00Z": false} {
		when, _ := time.Parse(time.RFC3339, at)
		same(t, at, clockWentBack(when.In(ny)), want)
	}
}

func TestHeldNames(t *testing.T) {
	for name, held := range map[string]string{"autosnap_20261224-010000_h": "hold_20261224-010000_h", "mine": "hold_mine", "autosnap_odd": "hold_autosnap_odd"} {
		same(t, "held", heldName(name), held)
		same(t, "released", ownName(held), name)
	}
	same(t, "never held", ownName("holder"), "holder")
}

// ======== Sanoid ========

func TestCron(t *testing.T) {
	for when, good := range map[string]bool{"*/15 * * * *": true, "0 1-5/2 1,15 * 0-7": true, "5 4 * * *": true, "* * * *": false,
		"60 * * * *": false, "5/2 * * * *": false, "*/0 * * * *": false, "5-1 * * * *": false, "* * * * mon": false, "* * * * 8": false, "* * * * *\n* * * * *": false} {
		same(t, when, cronOK(when), good)
	}
	for when, want := range map[string]string{"0 0 * * 7": "0 0 * * 0", "0 0 * * 5-7": "0 0 * * 0,5,6", "0 0 * * 1-7/3": "0 0 * * 0,1,4", "0 0 * * 1-5": "0 0 * * 1-5", "0 0 * * *": "0 0 * * *"} {
		same(t, when, cronDays(when), want)
	}
}

// Abort while files are counted: a count that is cut off is no reason to go on.
func TestCountStops(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	same(t, "counted", countFiles(dir), 3)
	defer func(ctx context.Context, stop context.CancelFunc) { told, tell = ctx, stop }(told, tell)
	told, tell = context.WithCancel(context.Background())
	tell()
	same(t, "told to stop", countFiles(dir), 0)
}

func TestCheckCron(t *testing.T) {
	for when, good := range map[string]bool{"* * * * *": false, "*/4 * * * *": false, "*/5 * * * *": true, "*/7 * * * *": false, "0 * * * *": true,
		"58,2 * * * *": false, "57,2 * * * *": true, "0-10 * * * *": false, "3 4 * * 7": true, "bad": false} {
		same(t, when, checkOK(when), good)
	}
	run := " " + unraid.Engine() + " --quiet >/dev/null 2>&1; " + unraid.Engine() + " replicate --quiet >/dev/null 2>&1 &\n"
	for when, want := range map[string]string{"": "*/15 * * * *", "*/5 * * * *": "*/5 * * * *", "0 4 * * 7": "0 4 * * 0"} {
		same(t, when, Settings{SanoidCron: when}.checkCron(), "# "+unraid.Plugin+" scheduled snapshots\n"+want+run)
	}
}

func TestCronLast(t *testing.T) {
	in(t, "America/New_York")
	now := at("2026-12-24 10:07") // a Thursday
	for when, want := range map[string][2]string{
		"0 */6 * * *":       {"2026-12-24 06:00", "hourly"},
		"*/20 * * * *":      {"2026-12-24 10:00", "frequent"},
		"7 10 * * *":        {"2026-12-24 10:07", "daily"},
		"8 10 * * *":        {"2026-12-23 10:08", "daily"},
		"30 2 * * 7":        {"2026-12-20 02:30", "weekly"},
		"0 3 * * 1-5":       {"2026-12-24 03:00", "daily"},
		"0 0 15 * *":        {"2026-12-15 00:00", "monthly"},
		"0 0 1 * 3":         {"2026-12-23 00:00", "daily"}, // either
		"0 0 1 1,7 *":       {"2026-07-01 00:00", "monthly"},
		"0 0 29 2 *":        {"2024-02-29 00:00", "monthly"},
		"15,45 22-23 * * *": {"2026-12-23 23:45", "frequent"},
	} {
		same(t, when, cronLast(when, now), at(want[0]).Unix())
		same(t, when, cronPeriod(when), want[1])
	}
	same(t, "by script", Repl{Every: "script"}.period(), "daily")
	same(t, "never", cronLast("0 0 31 2 *", now), int64(0))
}

func TestReplNames(t *testing.T) {
	for _, r := range []Repl{{Pool: "cache", Rel: "appdata", Target: "backup"}, {Pool: "disks/usb", Rel: "a b/c:d", Target: "disks/x"},
		{Pool: "cache", Rel: "appdata", Target: "remote:PlexRAID:cache"}, {Pool: "c", Rel: "x", Target: "remote:box:disks/usb"}} {
		same(t, r.key(), replNamed(r.args()[0], r.args()[1]), r.key())
		run := newRun("replicate", append(append([]string{"--cron", "--job"}, r.args()...), "--quiet"))
		same(t, "options", []any{run.only, run.cron, run.quiet, run.dry}, []any{r.key(), true, true, false})
	}
	same(t, "remote", Repl{Pool: "cache", Rel: "appdata", Target: "remote:PlexRAID:cache"}.args(), []string{"source:cache/appdata", "remote:PlexRAID/cache"})
	for _, bad := range [][2]string{{"cache/a", "target:b"}, {"source:a/b", ""}, {"source:a/b", "backup"}, {"target:b", "source:a/b"},
		{"source:a/b", "remote:box"}, {"source:", "target:x"}, {"source:a/b", "--quiet"}} {
		same(t, bad[0]+" "+bad[1], replNamed(bad[0], bad[1]), "")
	}
}

func TestWholePool(t *testing.T) {
	whole := Repl{Pool: "cache", Target: "backup", Recursive: true, Every: "daily", Dst: "mirror", Enabled: true}
	own := Repl{Pool: "cache", Rel: "media", Target: "backup", Every: "script", Dst: "mirror", Enabled: true}
	same(t, "key", replNamed(whole.args()[0], whole.args()[1]), "cache>backup")
	same(t, "saved", whole.check(Policies{}), nil)
	same(t, "never without what is in it", Repl{Pool: "cache", Target: "backup", Every: "daily", Dst: "mirror"}.check(Policies{}) != nil, true)
	same(t, "covers", []bool{whole.covers("cache", "", "backup"), whole.covers("cache", "a/b", "backup"), whole.covers("cache", "a", "other")}, []bool{false, true, false})
	s := &scheduled{runner: &runner{repls: []Repl{whole, own}, now: time.Now()}, Repl: whole, last: &replResult{}}
	same(t, "own row wins", []bool{s.closer("media"), s.closer("media/tv"), s.closer("appdata")}, []bool{true, false, false})
	s.repls[1].Enabled = false
	same(t, "own row off", s.closer("media"), false)
	due, _ := s.due(nil)
	s.last.Upto = time.Now().Unix()
	again, _ := s.due(nil)
	same(t, "due once a period", []bool{due, again}, []bool{true, false})
}

const sanoidText = `# a comment
[tank/app]
	use_template = production
	recursive = yes
	process_children_only = yes
[tank/app/db]
	hourly = 1
	hourly = 2
[tank/vm]
	use_template = production, quiet
	recursive = zfs
[tank/skip]
	use_template = production
	recursive = yes
[tank/skip/this]
	use_template = none
	skip_children = yes

[template_production]
	hourly = 36
	daily = 30
	monthly = 3
	yearly = 0
	autosnap = yes
	autoprune = yes
[template_quiet]
	autoprune = no
	daily = 5
[template_none]
	autosnap = no
	autoprune = no
`

func TestSanoidConf(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sanoid.conf")
	if err := os.WriteFile(file, []byte(sanoidText), 0o640); err != nil {
		t.Fatal(err)
	}
	same(t, "it is in order", checkConf(sanoidText, file), nil)
	got, err := sanoidPolicies(file, []string{"tank", "tank/app", "tank/app/db", "tank/app/x", "tank/vm", "tank/vm/a", "tank/skip/this", "tank/skip/this/in"})
	same(t, "error", err, nil)
	short := map[string]string{}
	for ds, p := range got {
		short[ds] = p.Name
		if p.Off {
			short[ds] += " off"
		}
		if !*p.Prune {
			short[ds] += " keeps all"
		}
	}
	same(t, "policies", short, map[string]string{"tank/app/db": "production", "tank/app/x": "production", "tank/vm": "production, quiet keeps all",
		"tank/vm/a": "production, quiet keeps all", "tank/skip/this": "none off keeps all"})
	same(t, "handed down, then its own", got["tank/app/db"].Keep, Keep{Hourly: 1, Daily: 30, Monthly: 3})
	same(t, "the last template wins", got["tank/vm"].Keep, Keep{Hourly: 36, Daily: 5, Monthly: 3})

	for text, want := range map[string]string{"[a]\nhuorly = 1\n": "[a] sets huorly, which sanoid does not know", "[a]\nuse_template = x\n": "[a] uses template x, but there is no [template_x]",
		"hourly = 1\n": "line 1 is not understood", "[a\n": "line 1 is not understood"} {
		if err := checkConf(text, file); err == nil || err.Error() != want {
			t.Errorf("%q: %v", text, err)
		}
	}
	link := filepath.Join(t.TempDir(), "sanoid.conf")
	_ = os.Symlink(file, link)
	same(t, "written", writeConf(link, "[b]\n"), nil)
	now, _ := os.ReadFile(file)
	st, _ := os.Stat(file)
	same(t, "through the link, with its mode", string(now)+st.Mode().String(), "[b]\n-rw-r-----")
}

func TestSanoidSaid(t *testing.T) {
	same(t, "said", sanoidSaid("INFO: taking snapshots...\ntaking snapshot tank/a@autosnap_x_hourly\nINFO: pruning tank/a@autosnap_y_daily ... \nINFO: cache expired - updating from zfs list. /var/cache/\nWARN: hm\n"),
		"tank/a: take autosnap_x_hourly\ntank/a: prune autosnap_y_daily\nWARN: hm")
}

func TestNatural(t *testing.T) {
	for _, c := range [][2]string{{"disk2", "disk10"}, {"a", "B"}, {"disk", "disk1"}, {"x01", "x2"}, {"a/b", "a/c"}} {
		if natural(c[0], c[1]) >= 0 || natural(c[1], c[0]) <= 0 {
			t.Errorf("%s comes before %s", c[0], c[1])
		}
	}
	same(t, "case aside", natural("Disk1", "disk01"), 0)
}

func TestSize(t *testing.T) {
	for n, want := range map[int64]string{0: "0B", 131: "131B", 1000: "1.0KB", 1540: "1.6KB", 69e6: "69MB", 540e6: "540MB", 2650e6: "2.7GB"} {
		if got := size(n); got != want {
			t.Errorf("size(%d) = %s, want %s", n, got, want)
		}
	}
}
