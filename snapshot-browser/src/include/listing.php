<?php
// What is on a pool, for the buttons, the files and replication, and where a path
// is in it. The engine reads the pools (scripts/autosnap, see schedules.php); the
// tables and the file browser show its answer as it is (actions/list.php and
// marks.php). Part of lib.php.

// listing returns rel => item, rel '' being the pool itself. An item has:
//   mnt     where it is mounted, or null
//   ro      read-only
//   snaps   its snapshots, oldest first: name => [created, taken, ro, path, ids
//           (the zfs guid; the btrfs uuid, and received_uuid if it has one),
//           recv, holds (the tags of a held one, see holds.php), and on btrfs
//           ahead: going to it is a fast forward]
//   recv    received by a replication, not one of this pool's own
//   orphan  btrfs: only a .snapshots/<rel> folder, no subvolume <rel> here
//   from    where a received one came from: <pool>/<rel>, or
//           <server>:<pool>/<rel> from a remote server
//   prev    zfs: the dataset a rollback swapped it out for
//   fetched zfs: the dataset whose snapshot it is, fetched from a remote
//           server as <rel>_<snapshot>
//   leftout schedules pass it by when they do all that is in another: any of
//           those above, the .snapshots store or excluded
// Those that aren't so for one are not set. $with asks for more:
//   shared  in snaps, for a snapshot that other pools here have too: peers
//           [pools], as [pool => its name there], and base [pools] whose next
//           replication builds on it
//   away    btrfs: in items, the snapshots of it on other pools, oldest first:
//           "<snapshot>@<pool>" => [name, pool, created, path]
function listing($pool, ...$with) {
  return engine_or_fail(['items', (string)$pool, ...$with]);
}
// try_listing is listing for a page that shows many pools: null for one that
// cannot be listed.
function try_listing($pool) {
  try { return engine(['items', (string)$pool]); }
  catch (RuntimeException $e) { return null; }
}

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

// ---- Paths ----

// container finds the deepest subvolume/dataset holding $path: [rel, path inside it].
function container($items, $path) {
  $best = null;
  foreach ($items as $rel => $it) {
    $m = $it['mnt'];
    if (!$m || ($path != $m && strpos($path, "$m/") !== 0)) continue;
    if ($best === null || strlen($m) > strlen($items[$best]['mnt'])) $best = $rel;
  }
  return $best === null ? null : [$best, substr($path, strlen($items[$best]['mnt']))];
}

// snappath is where $inner lives inside snapshot $snap of $rel.
// $snap may be a copy on another pool (a key of its away); null if unknown.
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
