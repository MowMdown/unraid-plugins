<?php
// Restoring from snapshots on other pools of this server too, and getting one
// back from there. Part of lib.php; remote servers are in remote.php.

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
function pull($pool, $top, $rel, $aw) {
  $items = listing($pool, 'shared', 'away');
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
