<?php
// Roll a subvolume/dataset back (or forward) to one of its snapshots.
// Included by actions.php, which has checked the pool and listed it ($items).

// zfs keeps newer snapshots by swapping datasets instead of zfs rollback:
// a clone of the snapshot is promoted (it takes the older snapshots) and
// takes the dataset's name; the dataset becomes <name>.prev (see prev_of), with
// its newer snapshots, unmounted and tagged snapshot-browser:prev=<rel>.
// Revert trades the two again; deleting the .prev keeps the rollback.
// The pool's root dataset can't be renamed: it still uses zfs rollback.

switch ($cmd) {
case 'rollback':
  // Destructive mode only. zfs: see zswap above; the pool root uses zfs
  // rollback, which destroys the newer snapshots (-r). btrfs: the
  // subvolume is moved aside, a writable snapshot of the snapshot takes its
  // place, then the old one is deleted; its snapshots, newer ones included,
  // are kept. To a btrfs copy on another pool: it is received here first
  // (a task), then the same.
  // A rollback from the Remote tab's restore popup warns there instead.
  if (!settings()['destructive'] && empty($remoteRoll)) fail('Turn on Destructive mode first');
  if (!$isItem || (!$isSnap && !$aw)) fail('Unknown snapshot');
  if ($aw && $fs == 'zfs') fail('zfs rolls back only to its own snapshots. Restore the copy on '.$aw['pool'].' as a new dataset instead.');
  if (!empty($items[$rel]['recv'])) fail('This is a received copy: use Restore instead');
  if (isset($items[$rel]['prev'])) fail('Revert it first');
  if (file_exists(STOPPING)) fail('The array is stopping');
  $label = $rel === '' ? $pool : $rel;
  if ($items[$rel]['mnt']) busy($items[$rel]['mnt'], $label, 'Rolling back while they run can crash them, and what they write during it can be lost.', $rel !== '');
  $names = array_keys($items[$rel]['snaps']);
  $newer = array_slice($names, array_search($snap, $names, true) + 1);
  if ($fs == 'zfs' && $rel === '') {
    $pinned = array_values(array_filter($newer, fn($s) => !empty($items[$rel]['snaps'][$s]['holds'])));
    if ($pinned) fail('Newer snapshots are held: '.implode(', ', $pinned).'. Release them first.');
    must(array_merge(['zfs', 'rollback'], $newer ? ['-r'] : [], ["$ds@$snap"]));
    reply(['msg' => "Rolled back $label to $snap".($newer ? ' and deleted '.count($newer).' newer snapshot'.(count($newer) > 1 ? 's' : '') : '')]);
  }
  if ($fs == 'zfs') {
    // Child datasets would go with the renamed one.
    $kids = array_values(array_filter(array_map('strval', array_keys($items)), fn($k) => strpos($k, "$rel/") === 0));
    if ($kids) fail("$label has child datasets (".implode(', ', $kids)."): move them out first.");
    $tmp = stage_path(dirname($ds)); $out = prev_of($ds, $z, fn($n) => zprop($n, 'type')[0] !== '');
    must(array_merge(['zfs', 'clone'], zclone_opts($ds), ["$ds@$snap", $tmp]));
    [$rc, , $err] = run(['zfs', 'promote', $tmp]);
    if ($rc != 0) { run(['zfs', 'destroy', $tmp]); fail('Rollback failed, nothing changed: '.trim($err)); }
    if ($e = zswap($ds, $tmp, $out, $rel)) {
      // Give the snapshots back and drop the clone.
      run(['zfs', 'promote', $ds]); run(['zfs', 'destroy', $tmp]);
      fail($e);
    }
    reply(['msg' => "Rolled back $label to $snap. What it was is kept as ".basename($out).($newer ? ' with the '.count($newer).' newer snapshot'.(count($newer) > 1 ? 's' : '') : '').'.']);
  }
  if ($rel === '') fail('The top level of a btrfs pool cannot be rolled back');
  // Newer than the snapshot it was made from: a fast forward.
  $at = $items[$rel]['at'] ?? null;
  // (false, when one is not in the list, would compare as 0.)
  $to = array_search($snap, $names, true); $from = $at === null ? false : array_search($at, $names, true);
  $done = $to !== false && $from !== false && $to > $from ? 'Fast-forwarded' : 'Rolled back';
  $nested = array_values(array_filter(array_map('strval', array_keys($items)), fn($k) => strpos($k, "$rel/") === 0 && empty($items[$k]['orphan'])));
  if ($nested) fail("$label has nested subvolumes (".implode(', ', $nested)."): a rollback would lose them. Move them out first.");
  if ($aw) {
    if (!TASK) task(['cmd' => 'rollback', 'pool' => $pool, 'rel' => $rel, 'snap' => $snap]);
    $snap = pull($items, $pools, $pool, $fs, $top, $rel, $aw);
    $items[$rel]['snaps'][$snap] = ['path' => snapdir($top, $rel)."/$snap"];
    $done = 'Rolled back';
  }
  // The new one is made under a staging name first, then swapped in.
  $tmp = stage_path(dirname($path));
  [$rc, , $err] = run(['btrfs', 'subvolume', 'snapshot', $items[$rel]['snaps'][$snap]['path'], $tmp]);
  if ($rc != 0) fail('Rollback failed, nothing changed: '.trim($err));
  $old = dirname($path).'/.'.basename($path).'.rollback-'.stamp();
  if (!@rename($path, $old)) { run(['btrfs', 'subvolume', 'delete', $tmp]); fail("Cannot move $path aside"); }
  if (!@rename($tmp, $path)) { @rename($old, $path); run(['btrfs', 'subvolume', 'delete', $tmp]); fail('Rollback failed, nothing changed'); }
  [$rc, , $err] = run(['btrfs', 'subvolume', 'delete', $old]);
  if ($rc != 0) reply(['msg' => "$done $label to $snap, but the old copy could not be deleted: $old (".trim($err).')']);
  reply(['msg' => "$done $label to $snap"]);

case 'revert':
  // zfs: make a .prev (rel) the live dataset again; the live one becomes
  // a .prev in its place. The .prev moves to a staging name first, so the
  // live one can take its name.
  if (!settings()['destructive']) fail('Turn on Destructive mode first');
  $live = $items[$rel]['prev'] ?? null;
  if ($fs != 'zfs' || $live === null) fail('Not a dataset from before a rollback');
  if (!isset($items[$live]) || !empty($items[$live]['recv']) || $live === '') fail("$live is not here to revert");
  if (file_exists(STOPPING)) fail('The array is stopping');
  if ($items[$live]['mnt']) busy($items[$live]['mnt'], $live, 'Reverting while they run can crash them, and what they write during it can be lost.', true);
  $tmp = stage_path(dirname($ds));
  must(['zfs', 'rename', $ds, $tmp]);
  $out = prev_of("$z/$live", $z, fn($n) => zprop($n, 'type')[0] !== '');
  if ($e = zswap("$z/$live", $tmp, $out, $live)) { run(['zfs', 'rename', $tmp, $ds]); fail($e); }
  reply(['msg' => "Reverted $live. What it was is kept as ".basename($out).'.']);
}
