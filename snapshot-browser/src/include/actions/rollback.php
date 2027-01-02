<?php
// Roll a subvolume/dataset back (or forward) to one of its snapshots, revert
// a rollback, and swap in a rewritten dataset. Destructive mode only.
// Included by actions.php, which has checked the pool and listed it ($items).

if (!settings()['destructive']) fail('Turn on Destructive mode first');
if (file_exists(STOPPING)) fail('The array is stopping');

switch ($cmd) {
case 'rollback':
  if (!$isItem || (!$isSnap && !$aw)) fail('Unknown snapshot');
  $it = $items[$rel];
  if (!empty($it['recv'])) fail('This is a received copy: use '.($fs == 'zfs' ? 'Clone Dataset' : 'Import Subvolume').' instead');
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
    // A rollback saves what is there now, to fast forward back to. A fast
    // forward does not, once its popup has said so (forward).
    $save = empty($_POST['forward']) || !is_newer($it, $snap);
    $msg = trim("$done $label to $snap. ".roll_btrfs($path, $from, $save ? snapdir($top, $rel) : null));
  }
  reply(['msg' => $msg]);

case 'swap':
  // zfs: a rewritten dataset (<name>.rewrite) takes the place of <name>, which is set
  // aside as by a rollback: Revert puts it back.
  $live = preg_replace('/\.rewrite$/', '', $rel);
  if ($fs != 'zfs' || !$isItem || $live === $rel || !empty($items[$rel]['recv']) || isset($items[$rel]['prev'])) fail('Not a rewritten dataset');
  if (!isset($items[$live]) || !empty($items[$live]['recv']) || isset($items[$live]['prev'])) fail("$live is not here to swap with");
  not_rolled_back($items, $live);
  foreach ([$live, $rel] as $one)
    if ($inside = children($items, $one)) fail("$one has child datasets (".implode(', ', $inside)."): move them out first.");
  // Not one to go past: what runs would keep using the old one.
  foreach ([$live, $rel] as $one)
    if ($items[$one]['mnt'] && $using = in_use($items[$one]['mnt'], true))
      fail("$one is in use (".implode(', ', $using).'). Stop Docker and VMs first.');
  // It goes in unmounted, and gets the mount settings of the place.
  $own = ['canmount' => zprop($ds, 'canmount')];
  $mounted = zprop($ds, 'mounted')[0] == 'yes';
  $back = function($why) use ($ds, $own, $mounted) {
    slot($ds, $own);
    if ($mounted) run(['zfs', 'mount', $ds]);
    fail($why);
  };
  run(['zfs', 'set', 'canmount=noauto', $ds]);
  if ($mounted) {
    [$rc, , $err] = run(['zfs', 'unmount', $ds]);
    if ($rc != 0) $back("Cannot unmount $rel, nothing changed: ".trim($err));
  }
  $out = aside_of("$z/$live");
  if ($e = zswap("$z/$live", $ds, $out, $live)) $back($e);
  reply(['msg' => "Swapped $live with $rel. The old one is saved as ".basename($out).': Revert puts it back, and deleting it keeps the new one.']);

case 'revert':
  // zfs: what a rollback set aside (rel) becomes the live dataset again and
  // takes its older snapshots back (zswap); the one the rollback made then
  // goes, with the snapshots taken of it since. They trade names, by way of a
  // staging one.
  $live = $items[$rel]['prev'] ?? null;
  if ($fs != 'zfs' || $live === null) fail('Not a dataset from before a rollback');
  if (!isset($items[$live]) || !empty($items[$live]['recv']) || $live === '') fail("$live is not here to revert");
  if ($inside = children($items, $live)) fail("$live has child datasets (".implode(', ', $inside)."): a revert would lose them. Move them out first.");
  if ($items[$live]['mnt']) busy($items[$live]['mnt'], $live, REVERT_RISK, true);
  can_drop("$z/$live", $items[$live]['snaps'], $ds, $live);
  if (zprop("$z/$live", 'keystatus')[0] == 'available') {
    // After a swap it isn't a clone, and has its own key.
    if (strpos(zprop($ds, 'origin')[0], "$z/$live@") === 0) check_key("$z/$live", $live);
    elseif (zprop($ds, 'keystatus')[0] == 'unavailable') check_key($ds, $rel);
  }
  $tmp = stage_path(dirname($ds));
  must(['zfs', 'rename', $ds, $tmp]);
  if ($e = zswap("$z/$live", $tmp, $ds, $live)) {
    run(['zfs', 'rename', $tmp, $ds]);
    fail($e);
  }
  [$rc, , $err] = run(['zfs', 'destroy', '-r', $ds]);
  reply(['msg' => "Reverted $live.".($rc == 0 ? '' : ' The rolled back version could not be deleted, so it is still there as '.basename($ds).': '.trim($err))]);
}

// is_newer: $snap is ahead of the subvolume (btrfs, after a rollback; see
// listing), so going to it is a fast forward.
function is_newer($it, $snap) { return !empty($it['snaps'][$snap]['ahead']); }

// btrfs: a writable snapshot of $from is made under a staging name, the
// subvolume moves aside, the new one takes its place, then the old one is
// deleted, once saved in $dir as rollback_<time> ($dir null: not saved). Its
// snapshots, newer ones included, are kept. Returns what to add to the message.
function roll_btrfs($path, $from, $dir) {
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
    $back = @rename($old, $path);
    $drop($tmp);
    fail('Rollback failed, '.($back ? 'nothing changed' : "and the subvolume is still at $old"));
  }
  $saved = '';
  if ($dir !== null) {
    $name = 'rollback_'.stamp();
    [$rc, , $err] = run(['btrfs', 'subvolume', 'snapshot', '-r', $old, "$dir/$name"]);
    if ($rc != 0) return "The version before could not be saved as a snapshot, so it is still at $old (".trim($err).')';
    $saved = "The version before is saved as $name.";
  }
  [$rc, , $err] = $drop($old);
  return $rc == 0 ? $saved : trim("$saved The old copy could not be deleted: $old (".trim($err).')');
}

// zfs keeps newer snapshots by swapping datasets instead of zfs rollback: a
// clone of the snapshot is promoted (it takes the older snapshots) and takes
// the dataset's name; the dataset is set aside (see aside_of), with its
// newer snapshots, unmounted and tagged snapshot-browser:prev=<rel>. Revert
// puts it back; deleting it keeps the rollback. One at a time: no rollback
// while there is one set aside.
function roll_zfs($items, $z, $rel, $snap) {
  not_rolled_back($items, $rel);
  // Child datasets would go with the renamed one.
  if ($inside = children($items, $rel)) fail("$rel has child datasets (".implode(', ', $inside)."): move them out first.");
  $ds = "$z/$rel";
  if (zprop($ds, 'keystatus')[0] == 'available') check_key($ds, $rel);
  $tmp = stage_path(dirname($ds));
  $out = aside_of($ds);
  must(['zfs', 'clone', ...zclone_opts($ds), "$ds@$snap", $tmp]);
  if ($e = zswap($ds, $tmp, $out, $rel)) {
    run(['zfs', 'destroy', $tmp]);
    fail($e);
  }
  $newer = count(newer_than($items[$rel]['snaps'], $snap));
  return "Rolled back $rel to $snap. The version before is saved as ".basename($out)
    .($newer ? ' with the '.counted($newer, 'newer snapshot') : '').'.';
}
// can_drop stops a revert when the version it deletes ($ds, called $rel) could
// not be: a snapshot taken since the rollback is held or has clones. The older
// ones go back to the one set aside ($prev), a clone of the one rolled back to.
function can_drop($ds, $snaps, $prev, $rel) {
  [$origin, $at] = explode('@', zprop($prev, 'origin')[0]) + ['', ''];
  $since = $origin === $ds ? newer_than($snaps, $at) : array_map('strval', array_keys($snaps));
  $held = array_filter($since, fn($s) => !empty($snaps[$s]['holds']));
  if ($held) fail("A revert would delete $rel's snapshots taken since the rollback, but some are held: ".implode(', ', $held).'. Release them first.');
  foreach ($since as $s) {
    $clones = zprop("$ds@$s", 'clones')[0];
    if ($clones !== '' && $clones !== '-') fail("A revert would delete $rel's snapshot $s, but $clones was made from it. Delete that first.");
  }
}

// not_rolled_back stops when zfs dataset $rel still has what a
// rollback set aside: Revert only ever goes one back.
function not_rolled_back($items, $rel) {
  foreach ($items as $prev => $it)
    if (($it['prev'] ?? null) === $rel) fail("$rel is already rolled back. Revert it first, or delete ".basename((string)$prev).' to keep it as it is.');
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
