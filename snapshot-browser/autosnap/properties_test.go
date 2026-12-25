package main

import (
	"os"
	"strings"
	"testing"
)

// fakeCommands puts scripts in the PATH that log how they were run.
func fakeCommands(t *testing.T, scripts map[string]string) (did func() string) {
	dir := t.TempDir()
	log := dir + "/log"
	for name, script := range scripts {
		if err := os.WriteFile(dir+"/"+name, []byte("#!/bin/bash\n[ \"$1$2\" = propertyget ] || [ \"$1\" = get ] || [ \"$1\" = status ] || echo \"${0##*/} $*\" >>"+log+"\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return func() string {
		raw, _ := os.ReadFile(log)
		os.Remove(log)
		return strings.ReplaceAll(strings.TrimSpace(string(raw)), "\n", ";")
	}
}

// What "zfs get" says of OpenZFS 2.4 (shortened).
const zfsHelp = `The following properties are supported:

	PROPERTY              EDIT  INHERIT   VALUES

	available               NO       NO   <size>
	atime                  YES      YES   on | off
	compression            YES      YES   on | off | lzjb | gzip | gzip-[1-9] | zle | lz4 | zstd | zstd-[1-19] | zstd-fast | zstd-fast-[1-10,20]
	readonly               YES      YES   on | off
	recordsize             YES      YES   512 to 16M, power of 2
	relatime               YES      YES   on | off
	secondarycache         YES      YES   all | none | metadata
	snapdir                YES      YES   disabled | hidden | visible
`

func TestZFSProperties(t *testing.T) {
	did := fakeCommands(t, map[string]string{
		"zfs": `if [ "$*" = get ]; then echo "$HELP" >&2; exit 2; fi
[ "$1" != get ] || printf "compression\tlz4\tinherited from t\nrecordsize\t1M\tlocal\natime\t$ATIME\tlocal\nrelatime\ton\tdefault\nreadonly\toff\tdefault\nsecondarycache\tall\tdefault\nsnapdir\thidden\tdefault\n"`,
		"zpool": `if [ "$1" = get ]; then printf "feature@zstd_compress\t$FEATURE\nfeature@large_blocks\t$FEATURE\n"; exit; fi
printf '\tNAME\tSTATE\n\tcache       ONLINE       0     0     0\n\t  sdg1    ONLINE       0     0     0\n'
[ -z "$L2ARC" ] || printf '\tcache\n\t  sdh1    ONLINE       0     0     0\n'`,
	})
	t.Setenv("HELP", zfsHelp)
	for _, one := range []struct {
		atime, feature, l2arc string
		root                  bool
		want                  string
	}{
		{"off", "active", "", false, "compression=[ on off lzjb gzip zle lz4 zstd zstd-fast] recordsize=1M[ 4K 8K 16K 32K 64K 128K 256K 512K 1M 2M 4M 8M 16M] atime=off[ on off] readonly=[ on off] snapdir=[ hidden visible]"},
		{"off", "disabled", "", true, "compression=[ on off lzjb gzip zle lz4] recordsize=1M[4K 8K 16K 32K 64K 128K 1M] atime=off[on off] snapdir=[ hidden visible]"},
		{"on", "disabled", "yes", true, "compression=[ on off lzjb gzip zle lz4] recordsize=1M[4K 8K 16K 32K 64K 128K 1M] atime=on[on off] relatime=[ on off] secondarycache=[ all none metadata] snapdir=[ hidden visible]"},
	} {
		t.Setenv("ATIME", one.atime)
		t.Setenv("FEATURE", one.feature)
		t.Setenv("L2ARC", one.l2arc)
		props, err := zfsProperties("cache/a", one.root)
		got := []string{}
		for _, p := range props {
			got = append(got, p.Name+"="+p.Value+"["+strings.Join(p.Options, " ")+"]")
		}
		if s := strings.Join(got, " "); err != nil || s != one.want {
			t.Errorf("%v\n got %s\nwant %s", err, s, one.want)
		}
	}
	did()
	if err := setZFS("t/a", map[string]string{"atime": "off", "compression": "zstd", "recordsize": ""}); err != nil {
		t.Error(err)
	}
	if got, want := did(), "zfs set compression=zstd atime=off t/a;zfs inherit recordsize t/a"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestBtrfsProperties(t *testing.T) {
	did := fakeCommands(t, map[string]string{
		"btrfs":   `[ "$2" != get ] || echo compression=zstd`,
		"lsattr":  `echo "---------------C------ $2"`,
		"chattr":  "",
		"findmnt": "echo rw,noatime,compress=zstd:3,ssd",
	})
	props, err := btrfsProperties("/p", false, true)
	if err != nil || len(props) != 3 || props[0].Value != "zstd" || props[0].Now != "zstd:3" || props[1].Value != "off" || props[2].Value != "on" {
		t.Errorf("%v %+v", err, props)
	}
	did()
	was := map[string]string{"compression": "zstd", "copy-on-write": "on", "readonly": "off"}
	if setBtrfs("/p", map[string]string{"copy-on-write": "off"}, was) == nil || did() != "" {
		t.Error("compression without copy-on-write was accepted")
	}
	for _, one := range []struct {
		set  map[string]string
		want string
	}{
		{map[string]string{"copy-on-write": "off", "compression": "", "readonly": "on"},
			"btrfs property set /p compression ;chattr +C /p;btrfs property set /p ro true"},
		{map[string]string{"copy-on-write": "on", "compression": "zstd", "readonly": "off"},
			"btrfs property set /p ro false;chattr -C /p;btrfs property set /p compression zstd"},
	} {
		if err := setBtrfs("/p", one.set, was); err != nil {
			t.Error(err)
		}
		if got := did(); got != one.want {
			t.Errorf("got %s, want %s", got, one.want)
		}
	}
}
