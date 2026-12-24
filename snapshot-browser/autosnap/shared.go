package main

import (
	"regexp"
	"sort"
)

// Snapshots that several pools here have, by replication. Remote servers are
// asked by include/bases.php.

// markShared marks, for every other pool of the same kind here, the snapshots
// that pool has too, and the newest of them: the next replication builds on it
// (scripts/replicate). It is the same one by zfs guid or btrfs uuid, whatever
// its name.
func markShared(items Items, p Pool, pools []Pool) {
	for _, peer := range pools {
		if peer.ID == p.ID || peer.FS != p.FS {
			continue
		}
		markOn(items, peer.ID, peer.finder())
	}
	// The newest copy from a remote server is what its next send builds on, and
	// scripts/remote-serve never prunes it: a base too.
	for _, it := range items {
		if server := serverOf(it.From); it.Recv && server != "" && len(it.Snaps) > 0 {
			last := &it.Snaps[len(it.Snaps)-1]
			last.Base = append(last.Base, server)
		}
	}
}

func markOn(items Items, peer string, there func(rel string, s Snap) (string, bool)) {
	for _, it := range items {
		if it.Rel == "" || it.Fetched != "" {
			continue
		}
		var base *Snap
		for i := range it.Snaps {
			s := &it.Snaps[i]
			if len(s.IDs) == 0 { // one a dry run would have taken
				continue
			}
			name, ok := there(it.Rel, *s)
			if !ok {
				continue
			}
			if s.As == nil {
				s.As = map[string]string{}
			}
			s.Peers, s.As[peer] = append(s.Peers, peer), name
			base = s
		}
		if base != nil {
			base.Base = append(base.Base, peer)
		}
	}
}

// finder gives a function that finds a snapshot of another pool on this one:
// its name here.
func (p Pool) finder() func(rel string, s Snap) (string, bool) {
	if p.FS == "zfs" {
		guids := p.guids()
		return func(rel string, s Snap) (string, bool) {
			name, ok := guids[rel][s.IDs[0]]
			return name, ok
		}
	}
	all, _ := p.subvols("-u", "-R")
	return btrfsFinder(all)
}

// btrfsFinder: a copy counts once it is fully received, which is when btrfs
// sets its received_uuid. One sent from there has the uuid it has there as its
// received_uuid here; for one received there, that is its uuid here.
func btrfsFinder(all []subvol) func(rel string, s Snap) (string, bool) {
	sent, source := map[string]map[string]string{}, map[string]map[string]string{}
	for _, sv := range all {
		if rel, name, ok := sv.split(); ok {
			add(source, rel, sv.uuid, name)
			if sv.received != "" {
				add(sent, rel, sv.received, name)
			}
		}
	}
	return func(rel string, s Snap) (string, bool) {
		name, ok := sent[rel][s.IDs[0]]
		if !ok && len(s.IDs) > 1 {
			name, ok = source[rel][s.IDs[1]]
		}
		return name, ok
	}
}

var serverRe = regexp.MustCompile(`^([^/:]+):`)

// serverOf: the remote server in an Item's From, "" when it is a pool here.
func serverOf(from string) string {
	if m := serverRe.FindStringSubmatch(from); m != nil {
		return m[1]
	}
	return ""
}

// Copy is a snapshot on another btrfs pool of what this one has. Restore,
// History and Roll back can use it too. Its key is <name>@<pool>.
type Copy struct {
	Name    string   `json:"name"`
	Pool    string   `json:"pool"`
	Path    nullable `json:"path"`
	Created int64    `json:"created"`
}

func (c Copy) key() string { return c.Name + "@" + c.Pool }

// Copies are oldest first. In JSON: key => copy.
type Copies []Copy

func (copies Copies) MarshalJSON() ([]byte, error) {
	return inOrder(copies, func(c Copy) (string, any) { return c.key(), c })
}

// findAway fills in Away. Names this pool also has are listed too, so a restore
// can still read the other pool's copy. One with neither snapshots nor a
// subvolume here is left out: it is restored on the pool that has them.
func (p Pool) findAway(items Items, pools []Pool) {
	by := map[string]*Item{}
	for _, it := range items {
		by[it.Rel] = it
	}
	for _, peer := range pools {
		if p.FS != "btrfs" || peer.FS != p.FS || peer.ID == p.ID {
			continue
		}
		all, _ := peer.subvols("-r", "-R")
		theirs := map[string]bool{} // rel => came there from elsewhere than here
		for _, sv := range all {
			rel, name, ok := sv.split()
			it := by[rel]
			// Ones taken there are of a subvolume there: used only when it is here too.
			if !ok || it == nil || sv.received == "" && (rel == "" || it.Mnt == "") {
				continue
			}
			// Two pools can hold the same name from different pools of a remote server.
			other, known := theirs[rel]
			if !known {
				from := peer.from(rel)
				other = serverOf(from) != "" && from != p.from(rel)
				theirs[rel] = other
			}
			if other {
				continue
			}
			c := Copy{Name: name, Pool: peer.ID, Path: nullable(peer.top() + "/" + sv.path)}
			if c.Created, ok = namedTime(name); !ok {
				c.Created = changed(string(c.Path))
			}
			it.Away = append(it.Away, c)
		}
	}
	for _, it := range items {
		sort.SliceStable(it.Away, func(i, j int) bool { return it.Away[i].Created < it.Away[j].Created })
	}
}
