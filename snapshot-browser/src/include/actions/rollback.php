<?php
// Roll a subvolume/dataset back (or forward) to one of its snapshots.
// Included by actions.php, which has checked the pool and listed it ($items).

// zfs keeps newer snapshots by swapping datasets instead of zfs rollback:
// a clone of the snapshot is promoted (it takes the older snapshots) and
// takes the dataset's name; the dataset becomes <name>_prev_<stamp>, with
// its newer snapshots, unmounted and tagged snapshot-browser:prev=<rel>.
// Swap back trades the two again; deleting the _prev keeps the rollback.
// The pool's root dataset can't be renamed: it still uses zfs rollback.

// slot puts the mount settings of a dataset's place (canmount, mountpoint
// as they were on the live one) on $ds: local values are set, others inherited.
function slot($ds, $slot) {
  foreach ($slot as $p => [$v, $src]) run($src == 'local' ? ['zfs', 'set', "$p=$v", $ds] : ['zfs', 'inherit', $p, $ds]);
}
// zswap swaps $in (unmounted) into the place of the live dataset $live;
// $live becomes $out, unmounted and tagged with $rel. Undoes what it did
// when a step fails.
function zswap($live, $in, $out, $rel) {
  $slot = ['canmount' => zprop($live, 'canmount'), 'mountpoint' => zprop($live, 'mountpoint')];
  run(['zfs', 'set', 'canmount=noauto', $live]);
  [$rc, , $err] = run(array_merge(['zfs', 'unmount'], empty($_POST['force']) ? [] : ['-f'], [$live]));
  if ($rc != 0) { slot($live, $slot); run(['zfs', 'mount', $live]); return 'Cannot unmount it, nothing changed: '.trim($err); }
  [$rc, , $err] = run(['zfs', 'rename', $live, $out]);
  if ($rc != 0) { slot($live, $slot); run(['zfs', 'mount', $live]); return 'Cannot rename it, nothing changed: '.trim($err); }
  [$rc, , $err] = run(['zfs', 'rename', $in, $live]);
  if ($rc != 0) { run(['zfs', 'rename', $out, $live]); slot($live, $slot); run(['zfs', 'mount', $live]); return 'Swap failed, nothing changed: '.trim($err); }
  // Coming back from a _prev: it is a clone of the one going out, so it
  // takes its older snapshots back.
  if (strpos(zprop($live, 'origin')[0], "$out@") === 0) run(['zfs', 'promote', $live]);
  run(['zfs', 'inherit', 'snapshot-browser:prev', $live]);
  slot($live, $slot);
  if ($slot['canmount'][0] != 'off') run(['zfs', 'mount', $live]);
  run(['zfs', 'set', "snapshot-browser:prev=$rel", $out]);
  return '';
}

switch ($cmd) {
case 'rollback':
  // Destructive mode only. zfs: see zswap above; the pool root uses zfs
  // rollback, which destroys the newer snapshots (-r). btrfs: the
  // subvolume is moved aside, a writable snapshot of the snapshot takes its
  // place, then the old one is deleted; its snapshots, newer ones included,
  // are kept. To a btrfs copy on another pool: it is received here first
  // (a task), then the same.
  if (!settings()['destructive']) fail('Turn on Destructive mode first');
  if (!$isItem || (!$isSnap && !$aw)) fail('Unknown snapshot');
  if ($aw && $fs == 'zfs') fail('zfs rolls back only to its own snapshots. Restore the copy on '.$aw['pool'].' as a new dataset instead.');
  if (!empty($items[$rel]['recv'])) fail('This is a received copy: use Restore instead');
  if (isset($items[$rel]['prev'])) fail('Swap it back first');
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
    $st = stamp();
    $tmp = "{$ds}_rollback_$st"; $out = "{$ds}_prev_$st";
    // The clone gets the dataset's own settings (compression, quota, ...);
    // mount settings come with the swap, encryption ones with the clone.
    $opt = ['-o', 'canmount=noauto'];
    [, $props] = run(['zfs', 'get', '-H', '-p', '-s', 'local', '-o', 'property,value', 'all', $ds]);
    foreach (array_filter(explode("\n", trim($props))) as $l) {
      [$p, $v] = explode("\t", $l) + ['', ''];
      if (in_array($p, ['mountpoint', 'canmount', 'keylocation', 'keyformat', 'pbkdf2iters', 'encryption']) || strpos($p, 'snapshot-browser:') === 0) continue;
      array_push($opt, '-o', "$p=$v");
    }
    must(array_merge(['zfs', 'clone'], $opt, ["$ds@$snap", $tmp]));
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
  $old = dirname($path).'/.'.basename($path).'.rollback-'.stamp();
  if (!@rename($path, $old)) fail("Cannot move $path aside");
  [$rc, , $err] = run(['btrfs', 'subvolume', 'snapshot', $items[$rel]['snaps'][$snap]['path'], $path]);
  if ($rc != 0) { @rename($old, $path); fail('Rollback failed, nothing changed: '.trim($err)); }
  [$rc, , $err] = run(['btrfs', 'subvolume', 'delete', $old]);
  if ($rc != 0) reply(['msg' => "$done $label to $snap, but the old copy could not be deleted: $old (".trim($err).')']);
  reply(['msg' => "$done $label to $snap"]);

case 'swapback':
  // zfs: make a _prev (rel) the live dataset again; the live one becomes
  // a _prev in its place.
  if (!settings()['destructive']) fail('Turn on Destructive mode first');
  $live = $items[$rel]['prev'] ?? null;
  if ($fs != 'zfs' || $live === null) fail('Not a dataset from before a rollback');
  if (!isset($items[$live]) || !empty($items[$live]['recv']) || $live === '') fail("$live is not here to swap with");
  if (file_exists(STOPPING)) fail('The array is stopping');
  if ($items[$live]['mnt']) busy($items[$live]['mnt'], $live, 'Swapping while they run can crash them, and what they write during it can be lost.', true);
  $out = "$z/{$live}_prev_".stamp();
  if ($e = zswap("$z/$live", $ds, $out, $live)) fail($e);
  reply(['msg' => "Swapped $live back. What it was is kept as ".basename($out).'.']);
}
