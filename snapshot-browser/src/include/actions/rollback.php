<?php
// Roll a subvolume/dataset back (or forward) to one of its snapshots, and
// revert a zfs rollback. Destructive mode only.
// Included by actions.php, which has checked the pool and listed it ($items).

// A rollback from the Remote tab's restore popup ($remoteRoll) warns there
// instead of needing Destructive mode.
if (!settings()['destructive'] && empty($remoteRoll)) fail('Turn on Destructive mode first');
if (file_exists(STOPPING)) fail('The array is stopping');

switch ($cmd) {
case 'rollback':
  if (!$isItem || (!$isSnap && !$aw)) fail('Unknown snapshot');
  $it = $items[$rel];
  if ($aw && $fs == 'zfs') fail("zfs rolls back only to its own snapshots. Restore the copy on $aw[pool] as a new dataset instead.");
  if (!empty($it['recv'])) fail('This is a received copy: use Restore instead');
  if (isset($it['prev'])) fail('Revert it first');
  $label = $rel === '' ? $pool : $rel;
  if ($it['mnt']) busy($it['mnt'], $label, ROLLBACK_RISK, $rel !== '');
  if ($fs == 'zfs' && $rel === '') $msg = roll_zfs_root($ds, $snap, $it['snaps'], $label);
  elseif ($fs == 'zfs') $msg = roll_zfs($items, $z, $rel, $snap);
  elseif ($rel === '') fail('The top level of a btrfs pool cannot be rolled back');
  else {
    if ($inside = children($items, $rel)) fail("$label has nested subvolumes (".implode(', ', $inside)."): a rollback would lose them. Move them out first.");
    $done = is_newer($it, $snap) ? 'Fast-forwarded' : 'Rolled back';
    if ($aw) {
      // To a copy on another pool: it is received here first.
      if (!TASK) task(['cmd' => 'rollback', 'pool' => $pool, 'rel' => $rel, 'snap' => $snap]);
      $snap = pull($items, $pools, $pool, $fs, $top, $rel, $aw);
      $from = snapdir($top, $rel)."/$snap";
    } else $from = $it['snaps'][$snap]['path'];
    $msg = "$done $label to $snap".roll_btrfs($path, $from);
  }
  reply(['msg' => $msg]);

case 'revert':
  // zfs: a .prev (rel) becomes the live dataset again, and the live one a
  // .prev in its place. The .prev moves to a staging name first, so the live
  // one can take its name.
  $live = $items[$rel]['prev'] ?? null;
  if ($fs != 'zfs' || $live === null) fail('Not a dataset from before a rollback');
  if (!isset($items[$live]) || !empty($items[$live]['recv']) || $live === '') fail("$live is not here to revert");
  if ($items[$live]['mnt']) busy($items[$live]['mnt'], $live, REVERT_RISK, true);
  $tmp = stage_path(dirname($ds));
  must(['zfs', 'rename', $ds, $tmp]);
  $out = prev_of("$z/$live", $z, 'ds_exists');
  if ($e = zswap("$z/$live", $tmp, $out, $live)) {
    run(['zfs', 'rename', $tmp, $ds]);
    fail($e);
  }
  reply(['msg' => "Reverted $live. What it was is kept as ".basename($out).'.']);
}

// is_newer: $snap is newer than the one the subvolume was made from (btrfs,
// after a rollback), so going to it is a fast forward.
function is_newer($it, $snap) {
  $order = array_map('strval', array_keys($it['snaps']));
  $to = array_search($snap, $order, true);
  $at = array_search($it['at'] ?? null, $order, true);
  // (false, when one is not in the list, would compare as 0.)
  return $to !== false && $at !== false && $to > $at;
}

// btrfs: a writable snapshot of $from is made under a staging name, the
// subvolume moves aside, the new one takes its place, then the old one is
// deleted. Its snapshots, newer ones included, are kept. Returns what to add
// to the message.
function roll_btrfs($path, $from) {
  $tmp = stage_path(dirname($path));
  $drop = fn($p) => run(['btrfs', 'subvolume', 'delete', $p]);
  [$rc, , $err] = run(['btrfs', 'subvolume', 'snapshot', $from, $tmp]);
  if ($rc != 0) fail('Rollback failed, nothing changed: '.trim($err));
  $old = dirname($path).'/.'.basename($path).'.rollback-'.stamp();
  if (!@rename($path, $old)) {
    $drop($tmp);
    fail("Cannot move $path aside");
  }
  if (!@rename($tmp, $path)) {
    @rename($old, $path);
    $drop($tmp);
    fail('Rollback failed, nothing changed');
  }
  [$rc, , $err] = $drop($old);
  return $rc == 0 ? '' : ", but the old copy could not be deleted: $old (".trim($err).')';
}

// zfs keeps newer snapshots by swapping datasets instead of zfs rollback: a
// clone of the snapshot is promoted (it takes the older snapshots) and takes
// the dataset's name; the dataset becomes <name>.prev (see prev_of), with its
// newer snapshots, unmounted and tagged snapshot-browser:prev=<rel>. Revert
// trades the two again; deleting the .prev keeps the rollback.
function roll_zfs($items, $z, $rel, $snap) {
  // Child datasets would go with the renamed one.
  if ($inside = children($items, $rel)) fail("$rel has child datasets (".implode(', ', $inside)."): move them out first.");
  $ds = "$z/$rel";
  $tmp = stage_path(dirname($ds));
  $out = prev_of($ds, $z, 'ds_exists');
  must(['zfs', 'clone', ...zclone_opts($ds), "$ds@$snap", $tmp]);
  [$rc, , $err] = run(['zfs', 'promote', $tmp]);
  if ($rc != 0) {
    run(['zfs', 'destroy', $tmp]);
    fail('Rollback failed, nothing changed: '.trim($err));
  }
  if ($e = zswap($ds, $tmp, $out, $rel)) {
    // Give the snapshots back and drop the clone.
    run(['zfs', 'promote', $ds]);
    run(['zfs', 'destroy', $tmp]);
    fail($e);
  }
  $newer = count(newer_than($items[$rel]['snaps'], $snap));
  return "Rolled back $rel to $snap. What it was is kept as ".basename($out)
    .($newer ? ' with the '.counted($newer, 'newer snapshot') : '').'.';
}
// The pool's root dataset can't be renamed: it uses zfs rollback, which
// destroys the newer snapshots (-r).
function roll_zfs_root($ds, $snap, $snaps, $label) {
  $newer = newer_than($snaps, $snap);
  $held = array_filter($newer, fn($s) => !empty($snaps[$s]['holds']));
  if ($held) fail('Newer snapshots are held: '.implode(', ', $held).'. Release them first.');
  must(['zfs', 'rollback', ...($newer ? ['-r'] : []), "$ds@$snap"]);
  return "Rolled back $label to $snap".($newer ? ' and deleted '.counted(count($newer), 'newer snapshot') : '');
}
function newer_than($snaps, $snap) {
  $order = array_map('strval', array_keys($snaps));
  return array_slice($order, array_search($snap, $order, true) + 1);
}
