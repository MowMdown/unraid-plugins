<?php
// Convert a plain folder into a subvolume/dataset of the same name.
// Included by actions.php, which has checked the pool and listed it ($items).
// btrfs: a new subvolume, filled with cp --reflink (no extra space). zfs: a
// new dataset, filled with cp (free space as big as the folder, unless the
// pool has block cloning). Then the folder becomes .<name>_old, kept until
// the user deletes it (the dot: Unraid makes no share of a top-level dot
// folder), and the new one takes its name. Runs as a task.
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
  $old = "$in/.{$name}_old";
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

  $kind = $fs == 'zfs' ? 'dataset' : 'subvolume';
  out("Converting $f into a $kind\n");
  out("Checked: a plain folder, nothing mounted inside, $old is free\n");
  // Free space, in the task: du can take a while on a big folder.
  if ($fs == 'btrfs') out("Space: reflink copy, no extra space needed\n");
  elseif (bclone($ds)) out("Space: block cloning is on, no extra space needed\n");
  else {
    out("Space: measuring $f...\n");
    [, $du] = run(['du', '-sxB1', $f]);
    $need = (int)$du; $free = (int)zprop($ds, 'available')[0];
    out(sprintf("Space: needs %.1f GB, %.1f GB free\n", $need / 1e9, $free / 1e9));
    if ($need > $free) fail('Not enough free space, nothing changed');
  }

  $st = stamp();
  if ($fs == 'zfs') {
    $tmpds = "$ds/{$name}_convert_$st";
    out("Creating dataset $tmpds\n");
    must(['zfs', 'create', $tmpds]);
    $tmp = zprop($tmpds, 'mountpoint')[0];
    $undo = function() use ($tmpds) { out("Undoing: destroying $tmpds\n"); run(['zfs', 'destroy', '-r', $tmpds]); };
  } else {
    $tmp = "$in/.$name.convert-$st";
    out("Creating subvolume $tmp\n");
    must(['btrfs', 'subvolume', 'create', $tmp]);
    $undo = function() use ($tmp) { out("Undoing: deleting $tmp\n"); run(['btrfs', 'subvolume', 'delete', $tmp]); };
  }
  out("Counting files in $f...\n");
  [, $dots] = run(['find', $f, '-xdev', '-mindepth', '1', '-printf', '.']);
  $total = max(1, strlen($dots)); unset($dots);
  out("Copying $total files and folders from $f/ to $tmp/\n");
  // cp -v prints a line per file: count them into one progress bar, redrawn
  // in place at most twice a second, instead of sending every name to the
  // task window (thousands of messages stall the page). Anything else cp
  // prints (errors) is passed through.
  $bar = function($n) use ($total) {
    $n = min($n, $total); $p = intdiv($n * 100, $total); $w = 40; $fill = intdiv($p * $w, 100);
    return sprintf("[%s%s] %3d%%  %d/%d", str_repeat('#', $fill), str_repeat('.', $w - $fill), $p, $n, $total);
  };
  $done = 0; $last = 0.0;
  $each = function($line) use (&$done, &$last, $bar) {
    // cp quotes names as '...', "..." (name has a ') or $'...' (both, or
    // control characters), so go by its error prefix instead of the quotes.
    if (strncmp($line, 'cp: ', 4) !== 0 && strpos($line, ' -> ') !== false) {
      $done++; $now = microtime(true);
      if ($now - $last < 0.5) return null;
      $last = $now;
      return $bar($done)."\r";
    }
    return $line;
  };
  $t0 = time();
  $rc = stream(['env', 'LC_ALL=C', 'cp', '-av', $fs == 'btrfs' ? '--reflink=always' : '--reflink=auto', "$f/.", "$tmp/"], $each);
  if ($rc != 0) { out("\n"); $undo(); fail('Copy failed, nothing changed'); }
  out($bar($total)."\n");
  [, $cnt] = run(['find', $tmp, '-xdev', '-mindepth', '1', '-printf', '.']);
  out(sprintf("Copied %d files and folders in %ds\n", strlen($cnt), time() - $t0));
  out("Setting owner and permissions from $f\n");
  foreach (['chown', 'chmod'] as $c) run([$c, "--reference=$f", $tmp]);
  out("Renaming $f to $old\n");
  if (!@rename($f, $old)) { $undo(); fail("Cannot rename $f, nothing changed"); }
  if ($fs == 'zfs') {
    out("Renaming dataset $tmpds to $ds/$name (mounts at $f)\n");
    [$rc, , $err] = run(['zfs', 'rename', $tmpds, "$ds/$name"]);
  } else {
    out("Renaming $tmp to $f\n");
    $rc = @rename($tmp, $f) ? 0 : 1; $err = "cannot rename $tmp";
  }
  if ($rc != 0) { out("Undoing: renaming $old back to $f\n"); @rename($old, $f); $undo(); fail('Convert failed, nothing changed: '.trim($err)); }
  reply(['msg' => "Converted $name. The old folder is kept as ".basename($old).': delete it when you are happy.']);
}
