# snapshot-browser

Unraid 7.4.0+ plugin for btrfs and zfs pools. Native Unraid UI, no daemon.

## Subvolumes / Datasets tab (Main → pool)

Pools and btrfs/zfs array disks get the tab; Unassigned Devices drives
(`/mnt/disks/...`) work in the file browser.

- Datasets (zfs) or subvolumes (btrfs) as a collapsible tree, with snapshots
- Add, rename, delete; take, rename and delete snapshots
- Replicate to another pool of the same type, incrementally after the first run:
  - zfs: `pool/name@repl_<time>` → `target/name` (read-only, not mounted)
  - btrfs: `pool/.snapshots/name/repl_<time>` → `target/.snapshots/name/`

## File browser

- Datasets, subvolumes and snapshots get their own icons
- **View snapshots** (Action menu on a dataset/subvolume): browse any snapshot
- **Restore** (Action menu on a file or folder): pick a snapshot version, then
  restore a copy next to it or replace the current one
- **History** (Action menu on a file): every snapshot version as gray rows under
  the file, to download or restore; pick it again to hide them
- Deleted files and folders still in a snapshot show as gray rows where they
  were, and can be browsed and restored in place (newest 50 snapshots checked)

Restores and replicates run as Unraid background tasks, so they can't time out.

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
