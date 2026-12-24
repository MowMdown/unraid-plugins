<?php
// Snapshots that several pools of this server have, by replication: which
// ones, the bases for the next send, and getting a copy back from another
// pool. Part of lib.php; remote servers are in remote.php.

// btrfs_ids: every subvolume on $top by path => [uuid, received_uuid].
// A script that can't list them stops: it would prune a base as not shared.
function btrfs_ids($top) {
  return array_map(fn($sv) => [$sv['uuid'], $sv['received_uuid']], btrfs_subvols($top, ['-u', '-R'], defined('SNAPSHOT_BROWSER_CLI')));
}
// zfs_guids: rel => [snapshot => guid] for every snapshot on $z. A script stops
// when it can't list them, as in btrfs_ids.
function zfs_guids($z) {
  $argv = ['zfs', 'list', '-H', '-p', '-o', 'name,guid', '-t', 'snapshot', '-r', $z];
  [$rc, $out] = defined('SNAPSHOT_BROWSER_CLI') ? [0, must($argv)] : run($argv);
  $guids = [];
  foreach ($rc == 0 ? lines($out) : [] as $l)
    if (preg_match('/^([^@\t]+)@([^\t]+)\t(\d+)$/', $l, $m)) $guids[rel_of($z, $m[1])][$m[2]] = $m[3];
  return $guids;
}

// shares marks replicated snapshots in $items (a listing of $pool):
//   recv   true on the side that received it
//   peers  [pools] of the same kind that have it too
//   as     [pool => its name there] (a renamed or, on btrfs, held
//          one has another name)
//   base   [pools] it is the replication base for: the newest one shared
//          with that pool, which scripts/replicate sends changes from
// It is the same snapshot by zfs guid or btrfs uuid, whatever its name.
// Only $pools are looked at. Remote servers are not asked here: remote_shares
// (bases.php) does.
function shares(&$items, $pools, $pool, $fs, $top) {
  $ids = mark_received($items, $fs, $top);
  foreach ($pools as $peer => $p) {
    if ($peer == $pool || $p['fs'] != $fs) continue;
    $same = $fs == 'zfs' ? zfs_same($p['z']) : btrfs_same("/mnt/$peer", $ids);
    foreach ($items as $rel => &$it) {
      if ($rel === '' || isset($it['fetched'])) continue;
      $base = null;
      foreach ($it['snaps'] as $n => &$sn) {  // oldest first: the last match is the base
        $as = $same($rel, $n, $sn);
        if ($as === null) continue;
        $sn['peers'][] = $peer;
        $sn['as'][$peer] = $as;
        $base = $n;
      }
      unset($sn);
      if ($base !== null) $it['snaps'][$base]['base'][] = $peer;
    }
    unset($it);
  }
  // The newest copy received from a remote server is what its next send
  // builds on, and remote-serve never prunes it: a base here too.
  foreach ($items as &$it) {
    $server = server_of($it['from'] ?? '');
    if (empty($it['recv']) || !$it['snaps'] || $server === null) continue;
    $it['snaps'][array_key_last($it['snaps'])]['base'][] = $server;
  }
  unset($it);
}
// mark_received sets recv alone, which reads no other pool. Returns btrfs_ids.
function mark_received(&$items, $fs, $top) {
  $ids = $fs == 'btrfs' ? btrfs_ids($top) : [];
  foreach ($items as $rel => &$it) {
    if ($rel === '') continue;
    foreach ($it['snaps'] as $n => &$sn)
      $sn['recv'] = $fs == 'zfs' ? !empty($it['recv']) : ($ids[".snapshots/$rel/$n"][1] ?? '-') != '-';
    unset($sn);
  }
  return $ids;
}
// zfs_same and btrfs_same return a function that finds a snapshot (rel, name
// and entry of a listing) on another pool: its name there, or null.
function zfs_same($z) {
  $there = array_map('array_flip', zfs_guids($z));
  return fn($rel, $n, $sn) => isset($there[$rel][$sn['guid'] ?? '']) ? $n : null;
}
// btrfs: a copy counts only once fully received (btrfs sets its
// received_uuid at the very end). One sent from here has our uuid as its
// received_uuid; for one received here, ours is its uuid.
function btrfs_same($top, $ids) {
  $sent = $source = [];
  foreach (btrfs_ids($top) as $path => [$uuid, $received]) {
    if (strpos($path, '.snapshots/') !== 0) continue;
    $dir = dirname($path);
    $source[$dir][$uuid] = basename($path);
    if ($received != '-') $sent[$dir][$received] = basename($path);
  }
  return function($rel, $n) use ($ids, $sent, $source) {
    $dir = ".snapshots/$rel";
    [$uuid, $received] = $ids["$dir/$n"] ?? ['', '-'];
    return $sent[$dir][$uuid] ?? ($received == '-' ? null : $source[$dir][$received] ?? null);
  };
}

// local_targets: the pools here that $pool can replicate to, of its kind.
function local_targets($pools, $pool) {
  $same = array_filter($pools, fn($p) => $p['fs'] == $pools[$pool]['fs']);
  return array_keys(array_diff_key($same, [$pool => 1]));
}

// away finds more snapshots of a btrfs pool's subvolumes on the other btrfs
// pools (replicated copies, mostly), so Restore, History and Roll back can use
// them too: rel => ["<snapshot>@<pool>" => [name, pool, created, path]], oldest
// first. Names this pool also has are listed too, so a restore can still read
// the other pool's copy. One with no snapshots here nor a subvolume is left
// out: it is restored on the pool that has them.
function away($items, $pools, $pool) {
  $away = [];
  foreach (local_targets($pools, $pool) as $peer) {
    foreach (btrfs_subvols("/mnt/$peer", ['-r', '-R'], false) as $p => $sv) {
      if (!preg_match('#^\.snapshots/(.+)/([^/]+)$#', $p, $m)) continue;
      $rel = $m[1] == '.root' ? '' : $m[1];
      if (!isset($items[$rel])) continue;
      // Ones taken there are of a subvolume there: used only when it is here too.
      if ($sv['received_uuid'] == '-' && ($rel === '' || !$items[$rel]['mnt'])) continue;
      // Two pools can hold the same name from different pools of a remote server.
      $from = btrfs_from("/mnt/$peer", $rel);
      if (server_of($from) !== null && $from != btrfs_from("/mnt/$pool", $rel)) continue;
      $path = "/mnt/$peer/$p";
      $away[$rel]["$m[2]@$peer"] = ['name' => $m[2], 'pool' => $peer, 'path' => $path,
        'created' => named_time($m[2]) ?? (int)@filectime($path)];
    }
  }
  foreach ($away as &$copies) uasort($copies, fn($a, $b) => $a['created'] <=> $b['created']);
  return $away;
}

// snapkeys: every snapshot of $rel to restore from, newest first: this
// pool's and copies on other pools.
function snapkeys($items, $rel) {
  // By when each was taken: a received copy is created when it arrives.
  $all = array_map(fn($sn) => $sn['taken'], $items[$rel]['snaps']);
  $all += array_map(fn($a) => $a['created'], $items[$rel]['away'] ?? []);
  arsort($all);
  return array_map('strval', array_keys($all));
}

// pull receives a btrfs copy from another pool into this pool's
// .snapshots/<rel>, as changes since a snapshot both pools have when
// there is one, and returns its name here. It is then a snapshot like
// the others (and a base for the next replication), under its own name,
// as btrfs receives it (a received copy can't be moved to another folder,
// nor take another name here).
function pull($items, $pools, $pool, $fs, $top, $rel, $aw) {
  shares($items, $pools, $pool, $fs, $top);
  $dir = snapdir($top, $rel);
  $n = $aw['name'];
  $parent = null;
  $gap = null;
  foreach ($items[$rel]['snaps'] as $s => $sn) {
    $there = $sn['as'][$aw['pool']] ?? null;
    if ($there === null) continue;
    // This pool already has this very snapshot, under another name.
    if ($there === $n) { out("Using $dir/$s, this pool's copy of $n\n"); return $s; }
    // When each was taken, as the other pool dates them: copies here were
    // created when they arrived, so a batch of them would look equally close.
    $d = abs(($items[$rel]['away']["$there@{$aw['pool']}"]['created'] ?? $sn['taken']) - $aw['created']);
    if ($gap === null || $d < $gap) { $gap = $d; $parent = dirname($aw['path'])."/$there"; }
  }
  if (file_exists("$dir/$n")) fail("This pool already has a different snapshot named $n");
  out("Receiving $n from {$aw['pool']}".($parent ? ' (changes since '.basename($parent).')' : ' (full copy)')."...\n");
  // Marked while it is received: scripts/clean-incomplete takes away a
  // marked copy that never finished. The receive lock, held shared, keeps
  // that cleanup off it meanwhile.
  $lock = fopen('/var/run/snapshot-browser-recv.lock', 'c');
  if ($lock) flock($lock, LOCK_SH);
  $mark = "$dir/.$n.receiving";
  if (@file_put_contents($mark, '') === false) fail("Cannot mark $dir/$n as receiving");
  $send = ['btrfs', 'send', '-q', ...($parent ? ['-p', $parent] : []), $aw['path']];
  [$rc, $err] = pipe($send, ['btrfs', 'receive', $dir]);
  if ($rc != 0) {
    if (file_exists("$dir/$n")) run(['btrfs', 'subvolume', 'delete', "$dir/$n"]);
    @unlink($mark);
    fail("Could not receive $n from {$aw['pool']}: $err");
  }
  must(['btrfs', 'filesystem', 'sync', $dir]); // see keep_copy in scripts/common
  @unlink($mark);
  out("Received $dir/$n\n");
  return $n;
}
