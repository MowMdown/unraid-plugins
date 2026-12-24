package main

import "encoding/json"

// What is on a pool: its subvolumes or datasets, with their snapshots. zfs.go
// and btrfs.go read it; the schedules and the pages both go by it.

// Item is a subvolume or dataset, or on btrfs only the snapshots of one that
// isn't here (received, or it was deleted). The JSON is what the pages get.
type Item struct {
	Rel    string   `json:"-"` // its name on the pool, "" for the pool itself
	Mnt    nullable `json:"mnt"`
	RO     bool     `json:"ro"`
	Snaps  Snaps    `json:"snaps"`            // oldest first
	Recv   bool     `json:"recv,omitempty"`   // received by a replication, not the pool's own
	Orphan bool     `json:"orphan,omitempty"` // btrfs: only a .snapshots/<rel> folder, no subvolume
	// From is where a received one came from: <pool>/<rel>, or
	// <server>:<pool>/<rel> from a remote server.
	From    string `json:"from,omitempty"`
	Prev    string `json:"prev,omitempty"`    // zfs: the dataset a rollback swapped it out for
	Fetched string `json:"fetched,omitempty"` // zfs: the dataset whose snapshot it is, fetched from a remote server

	// Bytes, nil when not known. Free is what it can still grow by, within its
	// quota if it has one.
	Used      *int64  `json:"used"`
	Free      *int64  `json:"free"`
	Receiving int     `json:"receiving,omitempty"` // on the pool itself: copies not finished yet
	Away      Copies  `json:"away,omitempty"`
	Policy    *policy `json:"policy,omitempty"` // of the schedule that covers it
	LeftOut   bool    `json:"leftout,omitempty"`

	place nullable // zfs: its mountpoint, mounted or not
	id    string   // btrfs: the subvolume's
}

// Items are in the order the filesystem lists them. In JSON: rel => item.
type Items []*Item

// Snap is a snapshot of one.
type Snap struct {
	Name string   `json:"-"`
	Path nullable `json:"path"`
	RO   bool     `json:"ro"`
	Used *int64   `json:"used"` // what deleting it would free, nil when not known
	// Created is when it was made here, for a received copy when it arrived.
	// Taken is when the snapshot was that it copies: by its name, if this plugin
	// gave it. Both as the filesystem recorded them otherwise, 0 when not known.
	Created int64    `json:"created"`
	Taken   int64    `json:"taken"`
	Holds   []string `json:"holds,omitempty"` // the tags of a held one
	Ahead   bool     `json:"ahead,omitempty"` // btrfs: going to it is a fast forward
	Recv    bool     `json:"recv"`            // received by a replication
	// IDs are what a copy elsewhere is known by: the zfs guid, or the btrfs uuid
	// and the received_uuid of one received here.
	IDs []string `json:"ids,omitempty"`

	// Set by markShared: the other pools that have it too, its name there (a held
	// one has another), and those whose next replication builds on it.
	Peers []string          `json:"peers,omitempty"`
	As    map[string]string `json:"as,omitempty"`
	Base  []string          `json:"base,omitempty"`

	held bool   // not to be deleted
	id   string // btrfs: the subvolume's
}

// Snaps, in JSON: name => snapshot.
type Snaps []Snap

// nullable is a text that is null in JSON when it is empty: where something is
// that isn't mounted.
type nullable string

func (p nullable) MarshalJSON() ([]byte, error) {
	if p == "" {
		return []byte("null"), nil
	}
	return json.Marshal(string(p))
}

func (items Items) MarshalJSON() ([]byte, error) {
	return inOrder(items, func(it *Item) (string, any) { return it.Rel, it })
}

func (snaps Snaps) MarshalJSON() ([]byte, error) {
	return inOrder(snaps, func(s Snap) (string, any) { return s.Name, s })
}

func (items Items) get(rel string) *Item {
	for _, it := range items {
		if it.Rel == rel {
			return it
		}
	}
	return nil
}

func (p Pool) list() (Items, error) {
	if p.FS == "zfs" {
		return p.listZFS()
	}
	return p.listBtrfs()
}

// leftOut says whether schedules and replications pass one by when they do all
// that is in another: received copies (a snapshot would stop replication into
// them), what a rollback set aside, the snapshot store and exclusions.
func (it *Item) leftOut(set Settings) bool {
	return it.Recv || it.Prev != "" || it.Rel == store || set.hidden(it.Rel)
}

// covered lists what a schedule takes snapshots of: the one it names and, when
// recursive, everything inside that has no closer schedule.
func covered(items Items, j Job, jobs []Job, set Settings) []string {
	rels := []string{j.Rel}
	if !j.Recursive {
		return rels
	}
	for _, it := range items {
		if !within(it.Rel, j.Rel) || it.leftOut(set) {
			continue
		}
		if jobFor(jobs, j.Pool, it.Rel).Rel == j.Rel {
			rels = append(rels, it.Rel)
		}
	}
	return rels
}
