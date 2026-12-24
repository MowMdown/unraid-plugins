<?php
// Subvolumes/datasets: create, rename, delete, quota; and delete a plain folder.
// Included by actions.php, which has checked the pool and listed it ($items).
switch ($cmd) {
case 'create':
  if (!valid_rel($new)) fail('Bad name');
  // A new subvolume may take an orphan's name: those snapshots become its own.
  if (isset($items[$new]) && empty($items[$new]['orphan'])) fail("$new already exists");
  // Left as made it belongs to root, and SMB users can't write to it.
  if ($fs == 'zfs') {
    must(['zfs', 'create', "$z/$new"]);
    if (zprop("$z/$new", 'mounted')[0] == 'yes') like_share(zprop("$z/$new", 'mountpoint')[0]);
  } else {
    if (file_exists("$top/$new")) fail("$top/$new already exists");
    if (!is_dir(dirname("$top/$new"))) fail('Parent folder does not exist');
    must(['btrfs', 'subvolume', 'create', "$top/$new"]);
    like_share("$top/$new");
  }
  break;

case 'rename':
  if (!$isItem || $rel === '') fail('Unknown item');
  if (!valid_rel($new)) fail('Bad name');
  if ($h = taken($items, $new)) fail($h);
  if ($fs == 'zfs') must(['zfs', 'rename', $ds, "$z/$new"]);
  else {
    if (file_exists("$top/$new")) fail("$top/$new already exists");
    if (!@rename($path, "$top/$new")) fail('Rename failed');
    // Keep its snapshots with it.
    if (is_dir("$top/.snapshots/$rel")) {
      if (strpos($new, '/') !== false) snapdir($top, dirname($new));
      if (!@rename("$top/.snapshots/$rel", "$top/.snapshots/$new")) fail("Renamed, but its snapshots could not be moved: they are still in $top/.snapshots/$rel");
    }
  }
  break;

case 'delete':
  if (!$isItem || $rel === '') fail('Unknown item');
  if ($fs == 'zfs') {
    // zfs snapshots belong to the dataset: destroying it would take them
    // too. Child datasets stop it as well.
    // What a rollback set aside goes with its snapshots (deleting it keeps the
    // rollback), and so does one fetched from a remote server.
    $prev = isset($items[$rel]['prev']) || isset($items[$rel]['fetched']);
    if ($items[$rel]['snaps'] && !$prev) fail("$rel contains snapshots: delete them first");
    foreach ($items as $k => $it) if (strpos((string)$k, "$rel/") === 0) fail("$rel contains $k: delete or move it first");
    if ($prev) {
      foreach ($items[$rel]['snaps'] as $n => $sn)
        if (in_array(null, array_map('sent_to', $sn['holds'] ?? []), true)) fail("$rel@$n is held: release it first");
      // A fetched one restored from is what that is a clone of. zfs would suggest -R, which destroys the clone too.
      foreach ($items[$rel]['snaps'] as $n => $sn) {
        $clones = zprop("$ds@$n", 'clones')[0];
        if ($clones !== '' && $clones !== '-')
          fail("$rel can't be deleted: ".str_replace(["$z/", ','], ['', ', '], $clones).' was made from it and still needs it');
      }
      release_sent($ds);
    }
    must(array_merge(['zfs', 'destroy'], $prev ? ['-r'] : [], [$ds]));
  } else {
    // btrfs snapshots in .snapshots/<rel> are subvolumes of their own and
    // stay (Import Subvolume brings it back from them). Only subvolumes
    // inside this one stop it: btrfs won't delete a subvolume holding them.
    $inside = [];
    foreach ($items as $k => $it) {
      if ($it['mnt'] && strpos((string)$k, "$rel/") === 0) $inside[] = $k;
      foreach ($it['snaps'] as $n => $sn) if (strpos($sn['path'], "$path/") === 0) $inside[] = ($k === '' ? $pool : $k)."@$n";
    }
    if ($inside) fail("$rel holds other subvolumes or snapshots (".implode(', ', $inside)."): move or delete them first.");
    must(['btrfs', 'subvolume', 'delete', $path]);
    tidy($top, $rel);
  }
  break;

case 'deletefolder':
  // With all that is in it, as a task unless it is empty.
  if (!settings()['destructive']) fail('Turn on Destructive mode first');
  $folder = plain_folder($items, $rel, $new, $fs, $ds);
  if (!TASK) {
    warn("$new is in use", in_use($folder, true), 'What uses it loses its files. Stop them first to be safe.');
    if (@rmdir($folder)) break;  // only an empty one
    task(['cmd' => 'deletefolder', 'pool' => $pool, 'rel' => $rel, 'name' => $new]);
  }
  out("Deleting $folder\n");
  // Never into another subvolume, dataset or mount, even one made since the check.
  $why = 'rm failed';
  $rc = stream(['rm', '-rf', '--one-file-system', '--', $folder], function($line) use (&$why) { $why = trim($line); return $line; });
  if ($rc != 0) fail("$folder is not deleted, or only in part: $why");
  reply(['msg' => "Deleted $folder"]);

case 'quota':
  // Turns on space accounting only (no limits); btrfs then rescans the pool.
  if ($fs != 'btrfs') fail('Only btrfs pools use quotas for sizes');
  must(['btrfs', 'quota', 'enable', $top]);
  break;
}
