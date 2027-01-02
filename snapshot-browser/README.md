# snapshot-browser

Unraid 7.0.0+ plugin for btrfs and zfs pools. Native Unraid UI, no daemon.

## Subvolumes / Datasets tab (Main → pool)

Pools and btrfs/zfs array disks get the tab; for Unassigned Devices drives
(`/mnt/disks/...`) use the Snapshot Browser.

- Datasets (zfs) or subvolumes (btrfs) as a collapsible tree, with snapshots
- **+Add Dataset** / **+Add Subvolume** (one **+Add Dataset/Subvol** button where
  both kinds of pools are listed) above the table. New ones get the
  owner and permissions of an Unraid share (nobody:users, 777)
- The pencil renames a subvolume or dataset. With Destructive mode on it is a wrench,
  which changes the properties too: on btrfs compression, copy-on-write and
  readonly; on zfs those with a set of values, such as compression, recordsize,
  atime and sync (*inherit* unsets one). The pool has them too, but no rename or
  readonly
- **Rewrite** a zfs dataset (in the wrench): copies all files
  into a new `<name>.rewrite` with the old one's settings and the ones picked, so they apply
  to what is there already, such as a new compression or recordsize. It copies from a
  snapshot, in the task window, after checking the free space
  - the old one is left as it is, with its snapshots, which are not copied
  - what is written to the old one meanwhile is not in the copy, so stop what uses it
  - one with datasets inside it can't be rewritten
  - **Swap** on the new one puts it in the old one's place. Stop the Docker and VM services
    first: it refuses while anything uses either of them. The old one is kept, unmounted:
    Revert puts it back (and deletes the new one), deleting it keeps the new one
  - recursive schedules leave out `<name>.rewrite` until it is swapped in
  - to replication the new one is another source: it is sent in full. On another pool here,
    rename the old copy first (`zfs rename`), as it has the same name
- Take and rename snapshots
- Point at the icon of a subvolume or snapshot to see its UUID, its parent's and
  the one it was received from (on zfs its GUID, a dataset's
  properties and the tags of a held snapshot).
- **Hold** a snapshot (the pin; held ones show orange) so Prune, schedules and
  Delete leave it alone until it is released.
  - zfs: a `zfs hold` tagged `snapshot-browser:manual`, so `zfs destroy` refuses
    it too
  - btrfs has no holds, so it is renamed: `autosnap_<time>_h` becomes
    `hold_<time>_h`, any other `<name>` becomes `hold_<name>`, and Release gives
    the old name back. A replication base keeps its pool: `base_<time>_h_<pool>`
    becomes `hold_<time>_h_<pool>`, until a newer one was sent there. Only this plugin goes by it: `btrfs subvolume delete`
    still works. A held one takes none of the policy's counts, and once released
    the schedule prunes it as any other. One not replicated yet isn't sent while
    held. Deleting the subvolume leaves it, and Import Subvolume can use it
- **Destructive mode** (switch above the table, off by default) shows the wrench,
  and Delete, also for the plain folders of Show folders (with all that is in them),
  and on each snapshot **Rollback**. zfs keeps what the dataset was as
  `<name>_rollback_<time>` beside it (not mounted, so it isn't a share),
  with its newer snapshots, and **Revert** puts it back and deletes the rolled
  back version, with the snapshots taken of it since. There is one rollback at
  a time: revert it, or delete that one to keep it, before the next. A dataset encrypted with a key of its own is unlocked
  again from its key file, or asks for its passphrase, which isn't saved;
  only a pool's root dataset uses `zfs rollback`, which deletes the newer
  snapshots (held ones block it). btrfs swaps the subvolume for a writable copy
  of the snapshot, keeps all snapshots and saves what it was as a new one,
  `rollback_<time>`, which schedules never prune. A btrfs subvolume made from
  one of its snapshots (Restore, Rollback) gets **Fast forward** on newer ones:
  the `rollback_<time>`, which undoes the rollback, or newer replications
  received since the restore. Snapshots taken of it since are rolled back to. A
  fast forward doesn't save what was there.
- Replicate to another pool of the same type, incrementally after the first run:
  - zfs: `pool/name@autosnap_<time>` → `target/name@autosnap_<time>` (read-only, not mounted)
  - btrfs: `pool/.snapshots/name/autosnap_<time>` → `target/.snapshots/name/autosnap_<time>`
  - copies keep their names, as btrfs and zfs receive them
  - **Replicate** on a subvolume/dataset takes a new autosnap and sends it.
    Snapshots you took yourself stay out of replication; the same icon on a
    snapshot's row sends that one, and schedules never prune it on the target
- Under the number of snapshots, the Snapshots column shows what the schedule's
  policy keeps: `24H 7D 4W 3M` is 24 hourly, 7 daily, 4 weekly and 3 monthly
  (F is frequent, Y yearly, N number); dimmed when that schedule is off
- Snapshots (take, or Snapshot for the selection) can include nested
  subvolumes / child datasets; received copies are never snapshotted
- Ticking a subvolume/dataset ticks its snapshots too, not those of others
  inside it. **Prune** deletes the ticked snapshots only: untick one to keep it
- Snapshots are grouped by day in the current week (from Sunday), then by month
  for this year, by quarter for last year and by year before that; each group
  expands on its own. Scheduled ones show their interval (Hourly, Daily, ...)
- The Replication column shows where a snapshot went (`→ backup/appdata`) or
  came from (`← cache/appdata`); the newest shared one, the **replication
  base**, is blue with a link icon, and Prune keeps it unless you tick *Also
  delete replication bases*
- Snapshots received from another pool or server, or left by a deleted btrfs
  subvolume, show as a ghost row with **Import Subvolume** (btrfs) or
  **Clone Dataset** (zfs), which makes a writable one from one of them. The row
  is only on the pools that hold such snapshots

## Snapshot Browser (Settings → User Utilities)

Every btrfs/zfs pool and drive, Unassigned Devices included, in one tree:
each pool is a collapsible row, with the same actions as the pool tab, and
Snapshot / Prune work across pools (**Snapshot Browser** tab). **Exclusions**
on the Schedules tab leave out Docker image layers (everything inside the
Docker directory from Settings → Docker, and any folder named with 64 hex
digits) plus any name patterns you add, from both the tree and recursive
schedules.

### On the Main page

Under each pool's disks, **Datasets and snapshots** (btrfs: **Subvolumes and
snapshots**) opens that pool's tree, with the same icons on its rows as in the
Snapshot Browser and, beside the line, **Add Dataset** (btrfs: **Add
Subvolume**). The Snapshot Browser's Show folders, Relative and Destructive mode
count here too: folders have Convert, and Destructive mode adds the wrench, Delete (folders
too), Rollback and Revert. The icon beside the line opens the Snapshot Browser, for ticking
several rows at once. It starts collapsed, and nothing is read from a pool
until you open it. Used and Free show as bars or text, as Unraid's own rows do
(Display Settings). Free is what the dataset or subvolume can still grow by,
within its quota if it has one; btrfs needs quotas on for sizes. **Show on
Main** above the Snapshot Browser's table turns it off. A boot pool doesn't
have it.

The array has one such line below its last disk, when it has btrfs or zfs
disks. It lists each of those as a pool, collapsed: a disk is read when you
open it. With both kinds of disks the button is **Add Dataset/Subvol**; you pick
the disk in the popup. Finding its replicated copies also looks at the other
disks and pools of its kind.

### Diff tab

Shows what changed in a subvolume/dataset between two of its snapshots, or
since one (**Live**): only the added, modified, deleted and renamed paths, as a
tree. Pick a date and one of its snapshots on each side. A date starts at its
first snapshot under From and its last one under To, so all of that day is in.
Only those two are compared: what changed and changed back between them, or came
and went, doesn't show.
Files can be downloaded, and entries restored, from either side. It uses
`zfs diff` and `btrfs send --no-data`; Live on btrfs compares every file's
size, date and owner (an `rsync` dry run), which takes longer.

### Schedules tab

Scheduled `autosnap_` snapshots. On zfs they are named as sanoid does,
`autosnap_YYYY-MM-DD_HH:MM:SS_hourly` (or `_frequently`, `_daily`, `_weekly`,
`_monthly`, `_yearly`); on btrfs `autosnap_YYYYMMDD-HHMMSS_<period>` (period `f`,
`h`, `d`, `w`, `m` or `y`). Zfs ones with a short name, from older versions, still
count and are pruned the same. One cron check, every 15 minutes or on the cron
schedule under Policy Engine (`scripts/autosnap`), takes what is due for each
enabled schedule and prunes the oldest past its keep counts: frequent (every time
the check runs), hourly, daily, weekly, monthly, yearly. Schedules are set per
subvolume/dataset (optionally recursive; the closest schedule wins, on or off) and
use a named policy (default, frequent, archive, your own) or custom counts.
**Number** N never prunes the newest N autosnaps, of any kind and whatever the other
counts are (a minimum, not N extra; 0 is off). Only `autosnap_` snapshots are
pruned by them, and the replication base is always kept. A **Quiet** schedule skips
a pool while any of its hard drives is spun down (read without waking it), and takes
what is due once it is awake.

**Coming from sanoid and syncoid**: sanoid's snapshots
(`autosnap_YYYY-MM-DD_HH:MM:SS_hourly`, `_frequently` and so on) count as this
plugin's own, so a schedule goes on from them and prunes them by its policy.
Turn sanoid off first, or both will prune. Syncoid's (`syncoid_<host>_<time>`)
show as Syncoid and can be the replication base, but no schedule sends or
deletes them: delete them yourself once syncoid no longer runs.

**Policy Engine** has the cron schedule of that check, which sanoid runs on too.
Runs are at least 5 minutes apart, and nothing is taken more often than that.
Empty is every 15 minutes, without sanoid.

**Running alongside sanoid** (same section, zfs pools only): set a pool's snapshots
to be managed by sanoid and this plugin's schedules skip it, so the two never prune
the same snapshots. Install sanoid yourself; `scripts/autosnap sanoid` then runs it
on that cron schedule, or not at all with it empty, for a script of your own to do
it. If sanoid is removed, a yellow triangle by the pool says it won't run. It isn't
run while `sanoid.conf` also covers a pool this plugin manages. The Snapshots column
then shows what `sanoid.conf` keeps (default `/etc/sanoid/sanoid.conf`). Edit opens
that file, and saves it only if sanoid could read it, and Preview asks sanoid what a
run now would do (`--readonly`). Replication still sends sanoid's autosnaps and
prunes its targets, so leave replicated copies out of `sanoid.conf`. Held snapshots
can't be deleted by sanoid. That includes the last one sent by a scheduled
replication, to a remote server or (`snapshot-browser:./<pool>`) another pool here,
as the next send builds on it. Without sanoid it is held too, so it is still there
after the other pool was away; deleting the replication schedule to that pool
releases it. btrfs has no holds: there `autosnap_<time>_d` becomes
`base_<time>_d_<pool>` once it was sent to that pool or a server's, and gets its
name back when a newer one was. It is never pruned, and counts as the autosnap it
is. One that is the base for two ends in `_<pool>+<pool>`; targets with pools of the
same name keep the oldest and the newest of theirs. A copy keeps its `autosnap_`
name.

**Scheduled replication** (same tab): source subvolume/dataset → target pool of the
same kind, frequently (at every check), hourly, daily, weekly, monthly or on a cron
schedule of your own, optionally recursive (a child with its own enabled row to that
target goes by that one). A whole pool as the source sends everything in it, each to
its own name, but not files at the top of the pool. The same cron check runs it
(`scripts/autosnap replicate`) after the snapshots are taken, in the background and
with its own lock, so a long send never holds up snapshots. Each one runs once its
period has begun and sends the source's new autosnaps, under the same names; one
that is pruned while it waits to be sent is skipped. One on its own cron schedule is
a cron job of its own (`replications.cron`), which waits for no check and no other
replication; like one started by hand or by a script, it runs the snapshot check
itself first, so what is due gets sent. Snapshots are sent oldest first. With no new
autosnap it takes one, marked with its own period (for a cron schedule the closest,
for user script daily). Manual snapshots are not sent: use the Replicate icon on
their row. One still running at its next time is left to finish. Weeks start on
Sunday. The target's **Prune policy** keeps the copies the source still has (Mirror
source) or its own counts per period; a snapshot schedule on the target never prunes
received copies. The shared replication base is never deleted on either end, nor is
a held snapshot. Only the source's snapshot schedule prunes the source: with none,
or one that is off, its autosnaps stay. Removing the schedule of a source that is
still replicated warns first. **Quiet** replications wait while either end's hard
drives sleep, then send everything since the last one. Each section has its own
Apply and Reset. Log (its own tab): `/var/log/snapshot-browser-autosnap.log`;
config: `/boot/config/plugins/snapshot-browser/schedules.json` (kept on uninstall).
Run by hand: `scripts/autosnap [--dry-run] [--job pool/name]`, `scripts/autosnap
sanoid [--dry-run]`, `scripts/autosnap replicate [--dry-run] [--job source:pool/name
target:pool]`, with `remote:server/pool` for a target on a remote server and
`source:pool` for a whole pool. With `--job` a replication waits while that same one
is still running, and exits with 0 only when everything was sent and pruned; a
mistake in the call exits with 1. One with send interval **user script** runs only
that way, from a script of your own; the terminal icon by it shows the command.

### Remote tab: remote servers

Replicate to another Unraid server you own that runs this plugin, over SSH.

- **This server** shows its SSH public key (made on first use, kept in
  `/boot/config/plugins/snapshot-browser/ssh/`). It ends in
  `snapshot-browser@<hostname>`, the name other servers know it by.
- **Remote Servers**: paste each other server's key, with its host and SSH
  port as this server reaches it (no host: only accepted from). A server is
  named by its key (`snapshot-browser@tower` is tower); this server's
  own key is refused. Removing a server, or changing its host or port,
  forgets its SSH host key (for a reinstalled server).
- **Send to**: tick the servers to replicate to. The plug icon tests the
  login and fetches the pools that server offers (**Receives on**); each
  shows in Replicate under **Remote Servers** as `server/pool` for sources of
  the same kind (btrfs to btrfs, zfs to zfs).
- **Accept from**: tick the servers allowed to send here, the pools or disks
  each may send to and, optionally, the hosts it may connect from
  (comma separated; `*` and CIDR work). Its key
  goes into root's authorized_keys locked down: one forced command
  (`scripts/autosnap serve <name>`), `restrict` (no shell, pty or forwarding)
  and `from=` when hosts are set. That command only receives onto the ticked
  pools and sends back the copies that server sent.
- Copies are received natively, under the sending server's name, apart from
  the receiving server's own shares and snapshots: btrfs
  `/mnt/<pool>/.snapshots/<server>/<rel>/<snapshot>`, zfs `<pool>/<server>/<rel>`
  (read-only, unmounted; `<pool>/<server>` has canmount=off, so no share
  appears), tagged with where they came from (`<server>:<pool>/<rel>`). The
  receiving server's Snapshot Browser shows them like any received copy, as
  `<server>/<rel>`, with `← server` in the Replication column; the sending
  server shows `→ server` on the newest snapshot sent. The tooltip gives the
  full `server:pool/rel`. The newest copy received from a server is its
  replication base on both ends. Incremental after the first; encrypted zfs
  datasets are sent raw, to a pool here too. A copy counts only once the size and sha256 the receiver got
  match what was sent; anything cut off is taken away. A copy only goes where
  that same source's copies are, or where nothing is yet: never next to a
  share of the receiving server's own (it would become that share's
  snapshot) nor among copies of something else. One replication of a source
  to a target runs at a time.
- **Restore from remote servers**: **Restore Snapshot** next to a server
  opens a popup with what it received from this one (source, date, snapshot,
  the replication base marked) and the pool here to fetch it into, of the
  same kind. On btrfs only the changes since the newest earlier snapshot both
  ends still have are sent. It restores to where there is none, or as a copy next
  to the live one, or only fetches the snapshot; it never replaces live data.
  On btrfs a fetched one is among the subvolume's snapshots, to roll back to; on
  zfs it is a full copy in an unmounted dataset of its own,
  `<name>_<snapshot>`, shown as a **Fetched** row, to restore from.
- **Logins**: all requests to a server share one SSH login, which closes after
  10 minutes without any (or when the array stops). Pages go by the servers'
  last answer; **Refresh** asks them again, as does the first page opened after
  a replication. Pruning only asks when nothing here says yet which
  snapshot is the base.
- **Syslog**: a server says what others ask of it, as
  `snapshot-browser: tower: refresh snapshots`. The `sshd-session` lines
  around it are sshd's own; with `LogLevel VERBOSE` it writes two per request.
  At the end of its `sshd_config`, `Match Address <the other server>` with
  `LogLevel INFO` under it leaves only the logins.
- **Footer**: on every page of Unraid, what is being sent to a remote server or
  received from one, with its size and speed, and how far a rewrite is.
- **Notifications**: Unraid shows one for each snapshot received here, and when a
  scheduled snapshot, a replication, a receive or a task fails: a warning when a
  pool or server is not there or a receive was cut off, an alert for the rest. A
  schedule that keeps failing gives one until it works again.
- **Scheduled replication** (Schedules tab) can target `server/pool` too, with
  the same Mirror source or retention policy pruning as a local target. The
  copies there are pruned through the same forced command, which deletes only
  copies that server sent and never its newest one. The
  receiving server's own schedules leave received copies alone.
- **Replication base**: the newest snapshot both servers have, found at each send
  by comparing the two servers' snapshots by zfs guid or btrfs uuid
  (received_uuid on the copy), never by name. The hold or name here that keeps it
  from being pruned doesn't decide what is sent.
  Both servers need the same plugin version.
- **A server that is off** never holds up pruning here. zfs: the last autosnap
  sent is held (`snapshot-browser:<server>/<pool>`, the lock by its name) until
  the next one is sent, so the base outlives any schedule; unticking the server
  releases it, and so does the lock. btrfs: it keeps its `base_` name until then.
- **When no base is left**, the next replication sends a full copy by itself.
  btrfs puts it with the other copies. zfs can't receive one on top of an
  existing copy, so the old copy is renamed aside on the other server
  (`<rel>.old-<time>`) and kept until you delete it there.

## File browser

- Datasets, subvolumes and snapshots get their own icons
- **View snapshots**, **Take snapshot**, **Replicate** (Action menu on a
  dataset/subvolume); **Manage snapshots** on a pool's or drive's own folder
  opens the Snapshot Browser there; in Destructive mode also **Roll back** and
  **Fast forward**
- **Restore** (Action menu on a file or folder): pick a snapshot version, then
  restore a copy next to it or replace the current one. Replace takes a
  snapshot first unless you untick it, and stops when that fails
- **History** (Action menu on a file): its earlier versions as gray rows
  under the file, to download or restore; pick it again to hide them. Each
  version (by size and modified time) shows once, from the newest snapshot that
  has it; those the same as the file now are left out. Only snapshots on the
  file's own pool count; **Restore** also lists copies on other btrfs pools
- Both follow a file or folder back through renames and moves, and show the
  name it had then. History lists each rename under the version it led to
  (`renamed: old -> new`, or `moved from: folder`; hover for the whole path).
  Not when it moved to another subvolume or dataset, nor when a program saved it
  as a new file after the rename; looking stops after 10 seconds
- With **Show deleted** ticked (above the path; off at first, remembered in the
  browser), deleted files and folders still in a snapshot show as gray rows where
  they were, and can be restored in place (newest 50 snapshots of each dataset or
  subvolume checked); a deleted folder opens its copy in the snapshot. One that
  was only renamed in its folder is not listed: its older versions are under the
  new name
- A dataset or subvolume that was a plain folder before: History, Restore and the
  gray rows also use the snapshots of the ones around it, from when it was still a
  folder there, and name the dataset of each snapshot
- The same ghost rows as in the Snapshot Browser, with **Import Subvolume** or
  **Clone Dataset**, in the folder they would be in; one from a remote server
  shows as `<server>/<rel>`

Restores and replicates run as Unraid background tasks, so they can't time out.

## Array stop and unfinished copies

Stopping the array never waits on this plugin for more than 20 seconds: no new
scheduled or replication runs start, running ones stop (autosnap between
steps; replication kills its send/receive and deletes the half-received copy),
and anything still going after 20 seconds is killed. Removing the plugin does
the same. While a btrfs copy is received (replication, or a restore or
rollback from another pool), a marker `.<name>.receiving` sits beside it in
`/mnt/<pool>/.snapshots/<subvolume>/`, removed once the copy is complete and on
disk; until then it is hidden from the tree and never used as a replication
base. A copy that still has its marker after a crash or power loss is deleted
before the next replication and at array start; nothing unmarked is touched.

btrfs snapshots live in `/mnt/<pool>/.snapshots/<subvolume>/<name>`. Snapshots of the top level go in
`.snapshots/.root/<name>`.

## Install

Community Applications, or Plugins → Install Plugin with
`https://raw.githubusercontent.com/mowmdown/unraid-plugins/main/snapshot-browser.plg`

## Build

Where things are, in `src/`:

| | |
| --- | --- |
| `*.page` | the tabs, as Unraid finds them: markup and help text only (`SnapshotManagerAdditions` adds to Unraid's footer, file browser and Main page) |
| `javascript/`, `styles/` | one file for each page; `common.js` and `dialogs.js` are shared, and `footer.js` shows on every page of Unraid what is being sent to a remote server or received from one |
| `include/` | the pool tables, loading the scripts and styles, and `actions.php`, which passes what a page posts on to the engine and gives it the answer |
| `scripts/autosnap` | the engine, built from `autosnap/` (below) |
| `scripts/snapshot-browser-task` | shows what the engine says in one of Unraid's task windows |
| `event/` | array start and stop: they call the engine |

### The engine

`autosnap/` is a Go program with no dependencies, built as one static file. It does
everything: the pages only send it what is clicked, draw its answer and save their
fields in its settings files. Cron runs it, as it would sanoid. Another interface needs
only `autosnap request`: a page's fields, form-encoded, on stdin, and JSON on stdout.

| | |
| --- | --- |
| `main.go` | the command line, what the pages ask, the pool tables and the file browser |
| `common.go` | what the others build on: the settings, what is on a pool, putting things in place, JSON, running commands, and array start and stop |
| `snapshots.go` | the policies (what is due, what has expired), the Schedules tab and its file, the scheduled run, and take, rename, hold, release and delete |
| `replicate.go` | one replication, the scheduled ones, and pruning the target |
| `remote.go` | remote servers: the list, ssh keys and logins, sending there and fetching back, and what one that logs in here may do |
| `pools.go` | finding the pools |
| `actions.go` | the buttons that create, rename and delete, Rollback, Convert, and what is in use |
| `files.go` | History, Restore and Diff |
| `properties.go` | the properties of a subvolume or dataset |
| `cron.go` | when things run |
| `btrfs.go`, `zfs.go` | listing a pool, holds, receiving: what the files below build on |
| `btrfs_*.go`, `zfs_*.go` | the part of `actions.go`, `snapshots.go`, `files.go` and so on that only btrfs or only zfs needs |
| `zfs_rewrite.go`, `zfs_sanoid.go` | rewriting a dataset, and leaving a pool to sanoid |

`unraid/` is all it knows of Unraid: the paths for settings, log and locks, cron, where
pools are mounted, shares, Docker's folder, which disks sleep, task windows, and when the
array stops. Nothing in `autosnap/` names a path of Unraid's, so a new Unraid only
changes that folder.

`go test ./...` in this folder runs the tests.

Its commands, for cron and to run by hand:

```
autosnap [options]            takes the scheduled snapshots that are due, and prunes
                              those past the counts of their policy
autosnap replicate [options]  does the scheduled replications that are due
autosnap sanoid [options]     lets sanoid do the pools that are left to it

-n, --dry-run   say what would be done, change nothing
--job <name>    one saved schedule now, even one that is off: <pool>/<name>, and for
                a replication source:<pool>/<name> target:<pool>, or
                source:<pool>/<name> remote:<server>/<pool>
--cron          replicate: that --job is run by its own cron schedule
--quiet         no output but the log
```

And for the plugin itself:

```
autosnap request         answers a page
autosnap task <request>  does what takes long, in one of Unraid's task windows
autosnap serve <server>  answers a remote server that logs in here
autosnap install         writes what is kept outside the plugin's folders: the keys
                         of the servers that may log in, and the cron lines for
                         sanoid and custom replications
autosnap remove          stops everything and takes those keys away again
autosnap start           the array was started
autosnap stop            the array is stopping: stops everything within 20 seconds
```

What a remote server can ask of `serve`, each argument URL-encoded. Two servers can be a
version apart, so these and their answers only change together with `protocol`:

```
info                                          who we are, the pools offered
list      <pool> <rel>                        the received snapshots of one, with ids
recv      <pool> <rel> <snap> <fs> <parent|-> <from> [aside]  receive a send
                                              stream (stdin). aside: zfs, a full
                                              copy to take the old one's place
commit    <pool> <rel> <snap> <size> <sha256> keep it, if it all arrived
get       <pool> <rel> <snap> [<parent>]      send one back (stdout)
delete    <pool> <rel> <snap>                 prune one, never the newest or a held one
inventory [refresh|prune|restore]             every copy this server sent here
```

`<rel>` is the sender's own name for it. Copies land under the sender's name, in
`.snapshots/<server>/<rel>/<snap>` on btrfs and `<pool>/<server>/<rel>@<snap>` on zfs,
tagged with where they came from (`.snapshot-browser-from`, or the property
`snapshot-browser:from`).

### snapshot-browser-next

Every push to the `next` branch builds a plugin of its own, snapshot-browser-next
(`next/build.sh`, `.github/workflows/snapshot-browser-next.yml`), and puts it on
one prerelease in place of the build before. Install it with
`https://github.com/mowmdown/unraid-plugins/releases/download/snapshot-browser-next/snapshot-browser-next.plg`.
Its version is the build's number and commit (`00012-7eba796`), or only the
commit when built locally. It has its own
settings, which start as a copy of snapshot-browser's, and can't be installed
together with it, as both would prune the same snapshots.

### Releases

From the repo root: `./lint.sh snapshot-browser` checks the Go, PHP, shell scripts, page JavaScript and XML. Building needs Go. `./build.sh snapshot-browser --local` builds the package; `./build.sh snapshot-browser` also publishes a GitHub release tagged `snapshot-browser-<version>`, versioned by date with the next free letter (2026.12.15, 2026.12.15a, ...), and adds its notes to the top of the .plg's CHANGES.

GitHub Actions (`.github/workflows/snapshot-browser.yml`) lints every pull request that touches this folder. When one merges to main and anything in this folder changed since the last release, it publishes a release. Run the workflow by hand from the Actions tab to release without changes.

Copyright (C) 2026 MowMdown. Licensed under the GNU General Public License, version 3 only (GPL-3.0-only); see [LICENSE](../LICENSE).
