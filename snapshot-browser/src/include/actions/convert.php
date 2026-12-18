<?php
// Convert a plain folder into a subvolume/dataset of the same name.
// Included by actions.php, which has checked the pool and listed it ($items).
// btrfs: a new subvolume, filled with cp --reflink (no extra space). zfs: a
// new dataset, filled with cp (free space as big as the folder, unless the
// pool has block cloning). Then the folder becomes <name>_old, kept until
// the user deletes it, and the new one takes its name. Runs as a task.
switch ($cmd) {
case 'convert':
  if (!$isItem || !empty($items[$rel]['recv']) || !$items[$rel]['mnt']) fail('Unknown '.($fs == 'zfs' ? 'dataset' : 'subvolume'));
  if (file_exists(STOPPING)) fail('The array is stopping');
  $in = $items[$rel]['mnt'];
  $name = $new;
  if ($name === '' || strpos($name, '/') !== false || $name[0] == '.') fail('Bad folder name');
  $f = "$in/$name";
  $kid = $rel === '' ? $name : "$rel/$name";
  if (is_link($f) || !is_dir($f) || isset($items[$kid]) || isset(child_kinds($in)[$f])) fail("$f is not a plain folder");
  if ($fs == 'zfs' && !preg_match('/^[A-Za-z0-9_.: -]+$/', $name)) fail('zfs names take only letters, digits and _ . : - or space: rename the folder first');
  $old = "{$f}_old";
  if (file_exists($old)) fail("$old already exists: delete or rename it first");
  if ($n = nested($f, $fs, $fs == 'zfs' ? $ds : null)) fail("$f holds other mounts, subvolumes or datasets (".implode(', ', array_slice($n, 0, 5))."): move them out first.");
  // Hard checks done; the rest the user may go past.
  if (!TASK) {
    $list = in_use($f, true); $risk = [];
    if ($list) $risk[] = 'Stop what uses it first: it keeps using the old folder.';
    if ($nl = outside_links($f)) {
      $list[] = "$nl file".($nl == 1 ? ' has hardlinks' : 's have hardlinks').' outside it';
      $risk[] = 'Those links become separate copies, and new ones (Sonarr, Radarr) fall back to copying, so it uses more space.';
    }
    warn("Before converting $name", $list, implode(' ', $risk));
  }
  if (!TASK) task(['cmd' => 'convert', 'pool' => $pool, 'rel' => $rel, 'name' => $name]);
  // Free space, in the task: du can take a while on a big folder.
  if ($fs == 'zfs' && !bclone($ds)) {
    out("Checking free space...\n");
    [, $du] = run(['du', '-sxB1', $f]);
    $need = (int)$du; $free = (int)zprop($ds, 'available')[0];
    if ($need > $free) fail(sprintf('Needs %.1f GB free to copy it, only %.1f GB free', $need / 1e9, $free / 1e9));
  }

  $st = stamp();
  if ($fs == 'zfs') {
    $tmpds = "$ds/{$name}_convert_$st";
    must(['zfs', 'create', $tmpds]);
    $tmp = zprop($tmpds, 'mountpoint')[0];
    $undo = fn() => run(['zfs', 'destroy', '-r', $tmpds]);
  } else {
    $tmp = "$in/.$name.convert-$st";
    must(['btrfs', 'subvolume', 'create', $tmp]);
    $undo = fn() => run(['btrfs', 'subvolume', 'delete', $tmp]);
  }
  out("Copying $f into the new ".($fs == 'zfs' ? 'dataset' : 'subvolume')."...\n");
  [$rc, , $err] = run(['cp', '-a', $fs == 'btrfs' ? '--reflink=always' : '--reflink=auto', "$f/.", "$tmp/"]);
  if ($rc != 0) { $undo(); fail('Copy failed, nothing changed: '.trim($err)); }
  foreach (['chown', 'chmod'] as $c) run([$c, "--reference=$f", $tmp]);
  if (!@rename($f, $old)) { $undo(); fail("Cannot rename $f, nothing changed"); }
  if ($fs == 'zfs') [$rc, , $err] = run(['zfs', 'rename', $tmpds, "$ds/$name"]);
  else { $rc = @rename($tmp, $f) ? 0 : 1; $err = "cannot rename $tmp"; }
  if ($rc != 0) { @rename($old, $f); $undo(); fail('Convert failed, nothing changed: '.trim($err)); }
  reply(['msg' => "Converted $name. The old folder is kept as ".basename($old).': delete it when you are happy.']);
}
