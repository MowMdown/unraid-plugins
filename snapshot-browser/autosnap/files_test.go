package main

import (
	"os"
	"testing"
	"time"
)

// Hard links stand for a file in the snapshots: the same inode and birth time.
func TestRemoveRenamed(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"old", "new", "live"} {
		_ = os.Mkdir(root+"/"+name, 0o755)
	}
	makeFile := func(filePath string, linkPaths ...string) {
		if err := os.WriteFile(root+"/"+filePath, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, linkPath := range linkPaths {
			if err := os.Link(root+"/"+filePath, root+"/"+linkPath); err != nil {
				t.Fatal(err)
			}
		}
	}
	makeFile("old/Renamed", "new/renamed", "live/renamed")
	makeFile("old/twice", "new/twice2", "live/twice3")
	makeFile("old/deleted")
	makeFile("old/Readded")
	makeFile("live/readded")
	makeFile("old/renamed then deleted", "new/gone")
	makeFile("old/link", "old/link2", "new/link2", "live/link2")
	goneFiles := []goneFile{}
	for _, gone := range [][3]string{{"twice2", "new", "live"}, {"gone", "new", "live"}, {"Renamed", "old", "new"}, {"twice", "old", "new"},
		{"deleted", "old", "new"}, {"Readded", "old", "live"}, {"renamed then deleted", "old", "new"}, {"link", "old", "new"}, {"unknown", "old", ""}} {
		newerFolder := gone[2]
		if newerFolder != "" {
			newerFolder = root + "/" + newerFolder
		}
		goneFiles = append(goneFiles, goneFile{Name: gone[0], Path: root + "/" + gone[1] + "/" + gone[0], newerFolder: newerFolder})
	}
	names := []string{}
	for _, gone := range removeRenamed(goneFiles, root+"/live") {
		names = append(names, gone.Name)
	}
	checkSame(t, "deleted", names, []string{"gone", "deleted", "Readded", "renamed then deleted", "link", "unknown"})
}

// A folder of app that became an item of its own (app/child) after the snapshot "same", which both have.
func TestHistoryFromBeforeChild(t *testing.T) {
	root := t.TempDir()
	for _, folder := range []string{"app/child", "p/gone", "p/same/child", "p/moved", "p/late/child", "c/same"} {
		_ = os.MkdirAll(root+"/"+folder, 0o755)
	}
	for _, file := range []string{"app/child/file", "app/child/new", "p/same/child/file", "p/same/child/deleted", "c/same/file", "c/same/new"} {
		if err := os.WriteFile(root+"/"+file, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Unix()
	makeItem := func(relPath, snapshotFolder string, takenTimes ...int64) *Item {
		names := []string{"gone", "same", "moved", "late"}
		if len(takenTimes) == 1 {
			names = []string{"same"}
		}
		item := &Item{Rel: relPath, Mnt: nullableText(root + "/" + relPath)}
		for i, name := range names {
			item.Snaps = append(item.Snaps, Snapshot{Name: name, Path: nullableText(root + "/" + snapshotFolder + "/" + name), Taken: takenTimes[i]})
		}
		return item
	}
	// The child was made just before "same" and took the folder's place after "moved", when nothing was there.
	parent, child := makeItem("app", "p", now-9, now+10, now+20, now+30), makeItem("app/child", "c", now+40)
	req := &request{pool: Pool{ID: "tank", FS: "zfs"}, items: Items{parent, child}}
	listFound := func(name string) []string {
		found := []string{}
		files, _ := req.findOlderNames(req.items.findPathItems(root + "/app/child/" + name))
		for _, file := range files {
			found = append(found, file.item.Rel+"@"+file.key)
		}
		return found
	}
	checkSame(t, "in both", listFound("file"), []string{"app/child@same", "app@same"})
	checkSame(t, "deleted before", listFound("deleted"), []string{"app@same"})
	checkSame(t, "made since", listFound("new"), []string{"app/child@same"})
	before := listSnapshotsBeforeChild(req.pool.listSrcSnapshots(parent), parent, child)
	checkSame(t, "newest before", before[0].key, "same")
}
