# snapshot-browser

Unraid 7.4.0+ plugin for btrfs and zfs pools. Native Unraid UI, no daemon.

## Subvolumes / Datasets tab (Main → pool)

Pools and btrfs/zfs array disks get the tab; for Unassigned Devices drives
(`/mnt/disks/...`) use the Snapshot Browser.

- Datasets (zfs) or subvolumes (btrfs) as a collapsible tree, with snapshots
- Add and rename; take and rename snapshots
- zfs: **Hold** a snapshot (the pin; held ones show orange) so nothing deletes
  it, not Prune, schedules or `zfs destroy`, until it is released. btrfs has no
  holds.
- **Destructive mode** (switch above the table, off by default) shows Delete,
  and on each snapshot **Rollback**: zfs `zfs rollback` (newer snapshots are
  deleted, held ones block it); btrfs swaps the subvolume for a writable copy
  of the snapshot and keeps all snapshots. A btrfs subvolume made from one of
  its snapshots (Restore, Rollback) gets **Fast forward** on newer ones, e.g.
  newer replications received since the restore. Changes since are lost.
- Replicate to another pool of the same type, incrementally after the first run:
  - zfs: `pool/name@autosnap_<time>` → `target/name@autosnap_<time>` (read-only, not mounted)
  - btrfs: `pool/.snapshots/name/autosnap_<time>` → `target/.snapshots/name/autosnap_<time>`
  - copies keep their names, as btrfs and zfs receive them
- Snapshots (take, or Snapshot for the selection) can include nested
  subvolumes / child datasets; received copies are never snapshotted
- Snapshots are grouped by day; each day expands on its own. Scheduled ones
  show their interval (Hourly, Daily, ...)
- The Replication column shows where a snapshot went (`→ backup/appdata`) or
  came from (`← cache/appdata`); the newest shared one, the **replication
  base**, is blue with a link icon, and Prune keeps it unless you tick *Also
  delete replication bases*
- Snapshots received from another pool show as a ghost row with **Restore**,
  which makes a writable subvolume (btrfs) or a clone (zfs) from one of them

## Snapshot Browser (Settings → User Utilities)

Every btrfs/zfs pool and drive, Unassigned Devices included, in one tree:
each pool is a collapsible row, with the same actions as the pool tab, and
Snapshot / Prune work across pools (**Snapshot Browser** tab). **Exclusions**
on the Schedules tab leave out Docker image layers (everything inside the
Docker directory from Settings → Docker, and any folder named with 64 hex
digits) plus any name patterns you add, from both the tree and recursive
schedules.

### Schedules tab

Scheduled `autosnap_YYYYMMDD-HHMMSS_<period>` (period `f`, `h`, `d`, `w`, `m` or `y`) snapshots, sanoid style. One cron
check every 15 minutes (`scripts/autosnap`, installed via the plugin's .cron
file) takes what is due for each enabled schedule and prunes the oldest past
its keep counts: frequent (15 min), hourly, daily, weekly, monthly, yearly.
Schedules are set per subvolume/dataset (optionally recursive) and use a named
policy (default, frequent, archive, your own) or custom counts. Only
`autosnap_` snapshots are deleted by them, and the replication base is always
kept. Targets that snapmgr also schedules are skipped. A **Quiet** policy
skips a pool while any of its hard drives is spun down (read without waking
it), and takes what is due once it is awake.

**Scheduled replication** (same tab): source subvolume/dataset → target pool of
the same kind, every 15 minutes, hourly, daily or weekly, optionally
recursive. A second cron check (`scripts/autorepl`, its own lock, so a long
send never holds up snapshots) runs each one once its period has begun and
sends the source's new autosnaps, under the same names. The target's **Prune
policy** keeps the copies the source still has (Mirror source) or its own
counts per period; a snapshot schedule on the target never prunes received
copies. The shared replication base is never deleted on either end, nor is a
held snapshot. **Quiet** replications wait while either end's hard drives
sleep, then send everything since the last one. Each section has its own
Apply and Reset. Log (its own tab):
`/var/log/snapshot-browser-autosnap.log`; config:
`/boot/config/plugins/snapshot-browser/schedules.json` (kept on uninstall).
Run by hand: `scripts/autosnap [--dry-run] [--job pool/name]`,
`scripts/autorepl [--dry-run] [--job 'pool/name>target']`.

## File browser

- Datasets, subvolumes and snapshots get their own icons
- **View snapshots**, **Take snapshot**, **Replicate** (Action menu on a
  dataset/subvolume); **Manage snapshots** on a pool's or drive's own folder
  opens the Snapshot Browser there; in Destructive mode also **Roll back** and
  **Fast forward**
- **Restore** (Action menu on a file or folder): pick a snapshot version, then
  restore a copy next to it or replace the current one
- **History** (Action menu on a file): every snapshot version as gray rows under
  the file, to download or restore; pick it again to hide them
- Deleted files and folders still in a snapshot show as gray rows where they
  were, and can be restored in place (newest 50 snapshots checked); a deleted
  folder opens its copy in the snapshot
- Subvolumes/datasets replicated in from another pool show as ghost rows with
  **Restore**

Restores and replicates run as Unraid background tasks, so they can't time out.

## Array stop and unfinished copies

Stopping the array never waits on this plugin for more than 20 seconds: no new
scheduled or replication runs start, running ones stop (autosnap between
steps; replication kills its send/receive and deletes the half-received copy),
and anything still going after 20 seconds is killed. Removing the plugin does
the same. While a btrfs copy is received (replication, or a restore or
rollback from another pool), a marker `.<name>.receiving` sits beside it in
`/mnt/<pool>/.snapshots/<subvolume>/`, removed once it is done; until then it
is hidden from the tree and never used as a replication base. A marked copy
left unfinished by a crash or power loss (still writable) is deleted before
the next replication and at array start; nothing unmarked is touched.

btrfs snapshots live in `/mnt/<pool>/.snapshots/<subvolume>/<name>`, the same
layout snapmgr uses. Snapshots of the top level go in
`.snapshots/.root/<name>`.

## Install

Community Applications, or Plugins → Install Plugin with
`https://raw.githubusercontent.com/mowmdown/unraid-plugins/main/snapshot-browser.plg`

## Build

From the repo root: `./lint.sh snapshot-browser` checks the PHP, shell scripts, page JavaScript and XML. `./build.sh snapshot-browser --local` builds the package; `./build.sh snapshot-browser` also publishes a GitHub release tagged `snapshot-browser-<version>`, versioned by date with the next free letter (2026.12.15, 2026.12.15a, ...), and adds its notes to the top of the .plg's CHANGES.

GitHub Actions (`.github/workflows/snapshot-browser.yml`) lints every pull request that touches this folder. When one merges to main and anything in this folder changed since the last release, it publishes a release. Run the workflow by hand from the Actions tab to release without changes.

MIT license (see LICENSE).
