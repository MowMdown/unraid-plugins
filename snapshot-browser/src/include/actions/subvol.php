<?php
// Subvolumes/datasets: create, rename, delete, quota.
// Included by actions.php, which has checked the pool and listed it ($items).
switch ($cmd) {
case 'create':
  if (!valid_rel($new)) fail('Bad name');
  // A new subvolume may take an orphan's name: those snapshots become its own.
  if (isset($items[$new]) && empty($items[$new]['orphan'])) fail("$new already exists");
  if ($fs == 'zfs') must(['zfs', 'create', "$z/$new"]);
  else {
    if (file_exists("$top/$new")) fail("$top/$new already exists");
    if (!is_dir(dirname("$top/$new"))) fail('Parent folder does not exist');
    must(['btrfs', 'subvolume', 'create', "$top/$new"]);
  }
  break;

case 'rename':
  if (!$isItem || $rel === '') fail('Unknown item');
  if (!valid_rel($new)) fail('Bad name');
  if ($h = held($items, $new)) fail($h);
  if ($fs == 'zfs') must(['zfs', 'rename', $ds, "$z/$new"]);
  else {
    if (file_exists("$top/$new")) fail("$top/$new already exists");
    if (!@rename($path, "$top/$new")) fail('Rename failed');
    // Keep its snapshots with it.
    if (is_dir("$top/.snapshots/$rel")) {
      if (strpos($new, '/') !== false) snapdir($top, dirname($new));
      @rename("$top/.snapshots/$rel", "$top/.snapshots/$new");
    }
  }
  break;

case 'delete':
  if (!$isItem || $rel === '') fail('Unknown item');
  if ($fs == 'zfs') {
    // zfs snapshots belong to the dataset: destroying it would take them
    // too. Child datasets stop it as well.
    // What a rollback swapped out goes with its snapshots: deleting it
    // keeps the rollback.
    $prev = isset($items[$rel]['prev']);
    if ($items[$rel]['snaps'] && !$prev) fail("$rel contains snapshots: delete them first");
    foreach ($items as $k => $it) if (strpos((string)$k, "$rel/") === 0) fail("$rel contains $k: delete or move it first");
    if ($prev) {
      foreach ($items[$rel]['snaps'] as $n => $sn)
        if (count($sn['holds'] ?? []) > count(sent_holds($sn['holds'] ?? []))) fail("$rel@$n is held: release it first");
      release_sent($ds);
    }
    must(array_merge(['zfs', 'destroy'], $prev ? ['-r'] : [], [$ds]));
  } else {
    // btrfs snapshots in .snapshots/<rel> are subvolumes of their own and
    // stay (Restore brings the subvolume back from them). Only subvolumes
    // inside this one stop it: btrfs won't delete a subvolume holding them.
    $inside = [];
    foreach ($items as $k => $it) {
      if ($it['mnt'] && strpos((string)$k, "$rel/") === 0) $inside[] = $k;
      foreach ($it['snaps'] as $n => $sn) if (strpos($sn['path'], "$path/") === 0) $inside[] = ($k === '' ? $pool : $k)."@$n";
    }
    if ($inside) fail("$rel holds other subvolumes or snapshots (".implode(', ', $inside)."): move or delete them first.");
    must(['btrfs', 'subvolume', 'delete', $path]);
    // Drop its now-empty folder in .snapshots (and empty ones above it).
    for ($d = "$top/.snapshots/$rel"; $d != "$top/.snapshots" && is_dir($d) && @rmdir($d); $d = dirname($d));
  }
  break;

case 'quota':
  // Turns on space accounting only (no limits); btrfs then rescans the pool.
  if ($fs != 'btrfs') fail('Only btrfs pools use quotas for sizes');
  must(['btrfs', 'quota', 'enable', $top]);
  break;
}
