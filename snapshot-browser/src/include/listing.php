<?php
// What is on a pool: its subvolumes/datasets with their snapshots, and where
// a path is in them. Part of lib.php.

// listing returns rel => item, rel '' being the pool itself. An item has:
//   used    bytes, or null when not known
//   free    bytes it can still grow by, within its quota if it has one; null
//           when not known (btrfs: quotas off)
//   mnt     where it is mounted, or null
//   ro      read-only
//   uuids   btrfs: its uuid, its parent's and the one it was received from ('' for
//           none); zfs: its guid. Snapshots have them too
//   snaps   its snapshots, oldest first: name => [used, created, taken, ro,
//           path, holds (the tags of a held one, see holds.php), on zfs
//           guid, and on btrfs ahead: going to it is a fast forward]
//   recv    received by a replication, not one of this pool's own
//   orphan  btrfs: only a .snapshots/<rel> folder, no subvolume <rel> here
//   from    where a received one came from: <pool>/<rel>, or
//           <server>:<pool>/<rel> from a remote server
//   prev    zfs: the dataset a rollback swapped it out for
//   fetched zfs: the dataset whose snapshot it is, fetched from a remote
//           server as <rel>_<snapshot>
// $sizes false leaves out the btrfs sizes, for callers that never show them.
function listing($top, $z, $fs, $sizes = true) {
  return $fs == 'zfs' ? zfs_listing($z) : btrfs_listing($top, $sizes);
}
// try_listing is listing for a page that shows many pools: one that cannot
// be listed gives null instead of ending the request with its error.
function try_listing($top, $z, $fs, $sizes = true) {
  $GLOBALS['sb_throw'] = true;
  try { return listing($top, $z, $fs, $sizes); }
  catch (RuntimeException) { return null; }
  finally { $GLOBALS['sb_throw'] = false; }
}

// ---- zfs ----

// The zfs properties on the page. What each can be is up to zfs (zfs_choices in subvol.php).
const ZFS_PROPS = ['compression', 'recordsize', 'atime', 'relatime', 'readonly', 'sync', 'primarycache', 'secondarycache', 'xattr', 'snapdir'];

function zfs_listing($z) {
  $items = [];
  $props = 'name,used,available,mountpoint,readonly,mounted,'
    .'snapshot-browser:from,snapshot-browser:prev,snapshot-browser:fetched,guid,'.implode(',', ZFS_PROPS);
  foreach (lines(must(['zfs', 'list', '-H', '-p', '-o', $props, '-t', 'filesystem', '-r', $z])) as $l) {
    $f = explode("\t", $l);
    [$ds, $used, $free, $mnt, $ro, $mounted, $from, $prev, $fetched, $guid] = $f + ['', '', '', '', '', '', '-', '-', '-', ''];
    $rel = rel_of($z, $ds);
    $path = $mnt[0] == '/' ? $mnt : null;
    $it = ['used' => (int)$used, 'free' => (int)$free, 'snaps' => [], 'ro' => $ro == 'on',
      'from' => $from, 'mp' => $path, 'uuids' => [$guid],
      'props' => array_combine(ZFS_PROPS, array_pad(array_slice($f, 10), count(ZFS_PROPS), '-'))];
    // A received dataset is often not mounted (replicate uses recv -u): it
    // and its snapshots are listed, with nothing to browse.
    $it['mnt'] = $mounted == 'yes' ? $path : null;
    if ($prev != '-') $it['prev'] = $prev;
    // Received: tagged with its source, or (older copies) read-only and not
    // mounted.
    elseif ($rel !== '' && ($from != '-' || ($ro == 'on' && $mounted != 'yes'))) $it['recv'] = true;
    if ($fetched != '-') $it = ['recv' => true, 'fetched' => $fetched] + $it;
    $items[$rel] = $it;
  }
  $held = [];
  $props = 'name,used,creation,guid,userrefs';
  foreach (lines(must(['zfs', 'list', '-H', '-p', '-o', $props, '-s', 'createtxg', '-t', 'snapshot', '-r', $z])) as $l) {
    [$name, $used, $created, $guid, $refs] = explode("\t", $l) + ['', '', '', '', ''];
    if ((int)$refs > 0) $held[] = $name;
    [$ds, $snap] = explode('@', $name, 2);
    $rel = rel_of($z, $ds);
    if (!isset($items[$rel])) continue;
    $mnt = $items[$rel]['mnt'];
    // zfs snapshots are always read-only.
    $items[$rel]['snaps'][$snap] = ['used' => (int)$used, 'created' => (int)$created, 'taken' => (int)$created,
      'ro' => true, 'guid' => $guid, 'uuids' => [$guid], 'path' => $mnt ? "$mnt/.zfs/snapshot/$snap" : null];
  }
  // Held snapshots get holds => [tags]: zfs won't destroy them.
  foreach (hold_tags($held) as [$name, $tag]) {
    [$ds, $snap] = explode('@', $name, 2);
    $rel = rel_of($z, $ds);
    if (isset($items[$rel]['snaps'][$snap])) $items[$rel]['snaps'][$snap]['holds'][] = $tag;
  }
  return $items;
}

// ---- btrfs ----

// btrfs_subvols runs btrfs subvolume list with $opts and returns path =>
// [id, and what $opts asked for: uuid, parent_uuid, received_uuid ('-' when
// it has none), otime]. $strict false gives [] instead of failing.
function btrfs_subvols($top, $opts = [], $strict = true) {
  $argv = array_merge(['btrfs', 'subvolume', 'list'], $opts, [$top]);
  [$rc, $out] = $strict ? [0, must($argv)] : run($argv);
  $subvols = [];
  foreach ($rc == 0 ? lines($out) : [] as $l) {
    if (!preg_match('#^ID (\d+)(.*?) path (?:<FS_TREE>/)?(.+)$#', $l, $m)) continue;
    preg_match_all('/ (uuid|parent_uuid|received_uuid|otime) +(\S+(?: \d\d:\d\d:\d\d)?)/', $m[2], $f);
    $subvols[$m[3]] = ['id' => (int)$m[1]] + array_combine($f[1], $f[2]);
  }
  return $subvols;
}

function btrfs_listing($top, $sizes) {
  // The pool row shows the whole filesystem's used space, as zfs does.
  $total = @disk_total_space($top);
  $free = @disk_free_space($top);
  $items = ['' => ['used' => $total !== false && $free !== false ? (int)($total - $free) : null,
    'free' => $free !== false ? (int)$free : null, 'snaps' => [], 'mnt' => $top, 'ro' => false]];
  $all = btrfs_subvols($top, ['-u', '-q', '-R']);
  $uuids = fn($sv) => array_map(fn($k) => ($sv[$k] ?? '-') == '-' ? '' : $sv[$k], ['uuid', 'parent_uuid', 'received_uuid']);
  $ro = btrfs_subvols($top, ['-r']);
  // Sizes come from qgroups, which exist only with quotas on: what a
  // subvolume holds, and what deleting a snapshot would free, as zfs shows.
  $sized = $sizes ? qgroups($top) : [];
  foreach ($all as $p => $sv) {
    if ($p == '.snapshots' || strpos($p, '.snapshots/') === 0) continue;
    $size = $sized[$sv['id']] ?? null;
    $items[$p] = ['used' => $size['referenced'] ?? null,
      'free' => $size && $free !== false ? (int)min($free, $size['left']) : null,
      'snaps' => [], 'mnt' => "$top/$p", 'ro' => isset($ro[$p]), 'uuids' => $uuids($sv)];
  }
  // When each was created (otime, printed in local time).
  $made = btrfs_subvols($top, ['-s']);
  $tz = trim(must(['date', '+%z']));
  // .snapshots/<rel>/<name> belongs to <rel>, .snapshots/.root/<name> to the
  // top level.
  foreach ($all as $p => $sv) {
    if (!preg_match('#^\.snapshots/(.+)/([^/]+)$#', $p, $m)) continue;
    $rel = $m[1] == '.root' ? '' : $m[1];
    $name = $m[2];
    // Marked while it is received (scripts/clean-incomplete): shown once done.
    if (file_exists("$top/.snapshots/$m[1]/.$name.receiving")) {
      $items['']['receiving'] = ($items['']['receiving'] ?? 0) + 1;
      continue;
    }
    $items[$rel] ??= orphan();
    $created = isset($made[$p]) ? strtotime($made[$p]['otime']." $tz") : (int)@filectime("$top/$p");
    // A received copy was created when it arrived; taken is when the
    // snapshot it copies was (the time in its name).
    $items[$rel]['snaps'][$name] = ['used' => $sized[$sv['id']]['exclusive'] ?? null, 'ro' => isset($ro[$p]),
      'created' => $created, 'taken' => named_time($name) ?? $created, 'path' => "$top/$p", 'uuids' => $uuids($sv)];
    if (is_held_name($name)) $items[$rel]['snaps'][$name]['holds'] = [HOLD_TAG];
  }
  foreach ($items as $rel => &$it) {
    uasort($it['snaps'], fn($a, $b) => $a['taken'] <=> $b['taken']);
    if (!empty($it['orphan'])) {
      $from = btrfs_from($top, $rel);
      if ($from !== '') $it['from'] = $from;
    }
    // Made from one of its own snapshots (Restore, Rollback): the newer ones
    // are ahead of it, except those taken of it since.
    $id = $all[$rel]['uuid'] ?? '';
    $parent = $all[$rel]['parent_uuid'] ?? '-';
    $past = false;
    foreach ($parent == '-' ? [] : $it['snaps'] as $name => $sn) {
      $its = $all[substr($sn['path'], strlen($top) + 1)];
      if ($past && $its['parent_uuid'] != $id) $it['snaps'][$name]['ahead'] = true;
      if ($its['uuid'] == $parent) $past = true;
    }
  }
  unset($it);
  return $items;
}
// orphan is the item for a name with only snapshots here: received ones, or
// those of a deleted subvolume.
function orphan() { return ['used' => null, 'snaps' => [], 'mnt' => null, 'ro' => false, 'orphan' => true, 'recv' => true]; }

// btrfs_from: where the copies in .snapshots/<rel> came from ('' when that was
// never noted), as zfs keeps in snapshot-browser:from.
function btrfs_from($top, $rel) { return trim((string)@file_get_contents("$top/.snapshots/$rel/.snapshot-browser-from")); }
// server_of: the remote server in a from, null when it is a pool here.
function server_of($from) { return preg_match('#^([^/:]+):#', $from, $m) ? $m[1] : null; }

// children: the subvolumes/datasets inside $rel, at any depth.
function children($items, $rel) {
  $inside = fn($k) => strpos($k, "$rel/") === 0 && empty($items[$k]['orphan']);
  return array_values(array_filter(array_map('strval', array_keys($items)), $inside));
}

// delete_snap: the command that deletes snapshot $snap of $rel, $sn being it in
// the listing.
function delete_snap($fs, $z, $rel, $snap, $sn) {
  return $fs == 'zfs' ? ['zfs', 'destroy', zname($z, $rel)."@$snap"] : ['btrfs', 'subvolume', 'delete', $sn['path']];
}

// qgroups maps subvolume id => [referenced, exclusive, left] bytes, empty when
// quotas are off; left is up to its limit, INF without one. This only reads
// them: snapshot-browser never sets a limit.
function qgroups($top) {
  [$rc, $out] = run(['btrfs', 'qgroup', 'show', '--raw', '-r', '-e', $top]);
  $sizes = [];
  foreach ($rc == 0 ? lines($out) : [] as $l)
    if (preg_match('#^\s*0/(\d+)\s+(\d+)\s+(\d+)\s+(\d+|none)\s+(\d+|none)#', $l, $m)) {
      $left = fn($limit, $used) => $limit == 'none' ? INF : max(0, $limit - $used);
      $sizes[(int)$m[1]] = ['referenced' => (int)$m[2], 'exclusive' => (int)$m[3],
        'left' => min($left($m[4], $m[2]), $left($m[5], $m[3]))];
    }
  return $sizes;
}
// quota_state is 'off', 'on', or 'counting' while btrfs rescans after quotas
// are turned on (sizes are incomplete until it finishes).
function quota_state($top) {
  [$rc] = run(['btrfs', 'qgroup', 'show', $top]);
  if ($rc != 0) return 'off';
  [$rc, $out] = run(['btrfs', 'quota', 'rescan', '-s', $top]);
  return $rc == 0 && stripos($out, 'rescan operation running') !== false ? 'counting' : 'on';
}

// ---- Paths ----

// containers finds the subvolumes/datasets holding $path, the deepest first:
// rel => path inside it.
function containers($items, $path) {
  $in = [];
  foreach ($items as $rel => $it) {
    $m = $it['mnt'];
    if ($m && ($path == $m || strpos($path, "$m/") === 0)) $in[$rel] = substr($path, strlen($m));
  }
  uasort($in, fn($a, $b) => strlen($a) <=> strlen($b));
  return $in;
}

// history_snaps: the snapshots that can hold what containers found ($in), newest
// first, as [rel, snapshot]; at most $max of each subvolume/dataset. What was a
// plain folder before it got one of its own is still in the snapshots of the one
// around it.
function history_snaps($items, $in, $max = null) {
  $all = [];
  $child = null;
  foreach (array_keys($in) as $rel) {
    $snaps = $child === null ? snapkeys($items, $rel) : snaps_before($items, $rel, $child);
    foreach (array_slice($snaps, 0, $max) as $s) $all[] = [$rel, $s];
    $child = $items[$rel]['mnt'];
  }
  usort($all, fn($a, $b) => taken_at($items, ...$b) <=> taken_at($items, ...$a));
  return $all;
}
// taken_at is when a snapshot of $rel, or a copy on another pool, was taken.
function taken_at($items, $rel, $s) { return $items[$rel]['snaps'][$s]['taken'] ?? $items[$rel]['away'][$s]['created']; }

// snaps_before: the snapshots of $rel from when the subvolume/dataset mounted at
// $child was still a folder in it, newest first. Later ones have an empty folder
// there, or none.
function snaps_before($items, $rel, $child) {
  $inner = substr($child, strlen($items[$rel]['mnt']));
  // Whether there is anything in that folder; null when it isn't there.
  $filled = function($s) use ($items, $rel, $inner) {
    $dir = snappath($items, $rel, $s, $inner);
    return $dir !== null && is_dir($dir) && !is_link($dir) ? (new FilesystemIterator($dir))->valid() : null;
  };
  // Reading a snapshot can mean mounting it, so not all are looked at: of those
  // taken since $child was made, only up to the first with the empty folder. It can
  // be made some time before it takes the folder's place.
  $made = (int)run(['stat', '-c', '%W', $child])[1] ?: PHP_INT_MAX;
  $snaps = $since = [];
  foreach (snapkeys($items, $rel) as $s) {
    if (taken_at($items, $rel, $s) > $made) array_unshift($since, $s);
    else $snaps[] = $s;
  }
  foreach ($since as $s) {
    if ($filled($s) === false) break;
    array_unshift($snaps, $s);
  }
  // From the newest that has it on, all: it may have had another name before.
  while ($snaps && !$filled($snaps[0])) array_shift($snaps);
  return $snaps;
}

// snappath is where $inner lives inside snapshot $snap of $rel.
// $snap may be a copy on another pool (a key of away()); null if unknown.
function snappath($items, $rel, $snap, $inner) {
  $p = $items[$rel]['snaps'][$snap]['path'] ?? $items[$rel]['away'][$snap]['path'] ?? null;
  if ($p === null || $inner === '') return $p;
  // A folder in the snapshot can be a symlink to somewhere else: the folder
  // holding the item must really be inside the snapshot. The item itself is
  // left unresolved, so a symlink is still restored as a symlink.
  $root = realpath($p);
  $dir = realpath(dirname($p.$inner));
  if ($root === false || $dir === false) return null;
  return $dir === $root || strpos($dir, rtrim($root, '/').'/') === 0 ? $p.$inner : null;
}

// A path on this pool, outside snapshot folders. It (and folders above
// it) may be gone: the nearest existing folder is resolved, the rest kept.
function livepath($top, $p) {
  if ($p === '' || strpos($p, "\0") !== false) return false;
  $rest = [];
  for ($cur = $p; ($r = realpath($cur)) === false; $cur = dirname($cur)) {
    $b = basename($cur);
    if ($b === '' || $b == '.' || $b == '..' || $cur == dirname($cur)) return false;
    array_unshift($rest, $b);
  }
  if ($rest) $r = rtrim($r, '/').'/'.implode('/', $rest);
  if ($r === false || ($r != $top && strpos($r, "$top/") !== 0)) return false;
  if (preg_match('#/\.zfs(/|$)#', $r) || preg_match('#^'.preg_quote($top, '#').'/\.snapshots(/|$)#', $r)) return false;
  return $r;
}

function info($p) {
  $st = @lstat($p);
  if (!$st) return null;
  $dir = is_dir($p) && !is_link($p);
  return ['type' => $dir ? 'd' : 'f', 'size' => $dir ? null : $st['size'], 'mtime' => $st['mtime']];
}

// child_kinds checks the folders directly inside $dir: a btrfs subvolume
// root is inode 256, a zfs dataset is a mountpoint (another device). This
// marks them even where the drive itself isn't recognized.
function child_kinds($dir) {
  $d = realpath($dir);
  if ($d === false || !is_dir($d) || !preg_match('#^/mnt/#', $d) || preg_match('#^/mnt/user0?(/|$)#', $d)) return [];
  [$rc, $type] = run(['stat', '-f', '-c', '%T', $d]);
  $type = trim($type);
  if ($rc != 0 || !in_array($type, ['btrfs', 'zfs'])) return [];
  $dev = @stat($d)['dev'];
  $res = [];
  foreach (scandir($d) ?: [] as $e) {
    if ($e == '.' || $e == '..' || $e == '.zfs' || is_link("$d/$e") || !is_dir("$d/$e")) continue;
    $st = @stat("$d/$e");
    if (!$st) continue;
    if ($type == 'btrfs' && $st['ino'] == 256) $res["$d/$e"] = 'subvolume';
    if ($type == 'zfs' && $st['dev'] != $dev) $res["$d/$e"] = 'dataset';
  }
  return $res;
}
