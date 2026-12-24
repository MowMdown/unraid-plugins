package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCron(t *testing.T) {
	for when, good := range map[string]bool{"*/15 * * * *": true, "0 1-5/2 1,15 * 0-7": true, "5 4 * * *": true, "* * * *": false,
		"60 * * * *": false, "5/2 * * * *": false, "*/0 * * * *": false, "5-1 * * * *": false, "* * * * mon": false, "* * * * 8": false, "* * * * *\n* * * * *": false} {
		same(t, when, cronOK(when), good)
	}
	for when, want := range map[string]string{"0 0 * * 7": "0 0 * * 0", "0 0 * * 5-7": "0 0 * * 0,5,6", "0 0 * * 1-7/3": "0 0 * * 0,1,4", "0 0 * * 1-5": "0 0 * * 1-5", "0 0 * * *": "0 0 * * *"} {
		same(t, when, cronDays(when), want)
	}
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
