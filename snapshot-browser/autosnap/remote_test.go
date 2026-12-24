package main

import (
	"encoding/json"
	"strings"
	"testing"
)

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
	accept := []AcceptFrom{{Name: "box", Key: aKey, From: "10.0.0.0/8,!10.0.0.9", Enabled: true}, {Name: "off", Key: aKey},
		{Name: "bad", Key: aKey, From: `x" y`, Enabled: true}, {Name: `a" b`, Key: aKey, Enabled: true}}
	now := withKeys(mine, accept)
	block, _ := strings.CutPrefix(now, mine)
	l := lines(block)
	if len(l) != 3 || l[0] != authBegin || l[2] != authEnd || !strings.HasPrefix(l[1], `command="/usr/local/emhttp/plugins/snapshot-browser/scripts/autosnap serve box",restrict,from="10.0.0.0/8,!10.0.0.9" `+aKey) {
		t.Errorf("block:\n%s", block)
	}
	same(t, "again", withKeys(now+"after\n", accept), mine+"after\n"+block)
	same(t, "none any more", withKeys(now, nil), mine)
	same(t, "nothing left", withKeys(block, nil), "")
}

func TestRemotesFile(t *testing.T) {
	r := parseRemotes([]byte(`{"servers":[{"name":"nas","key":"k","host":"10.0.0.2","port":2222},{"name":"in","key":"j"}],
		"send":[{"name":"nas","pools":{"tank":"zfs","disks/a":"btrfs"}},{"name":"in"},{"name":"gone"}],
		"accept":[{"name":"in","pools":["cache"],"enabled":true}]}`))
	same(t, "send", r.Send, []SendTo{{"nas", "10.0.0.2", 2222, byName[string]{"tank": "zfs", "disks/a": "btrfs"}}})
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
