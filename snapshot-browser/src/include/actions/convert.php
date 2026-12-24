<?php
// Convert a plain folder into a subvolume/dataset of the same name.
// Included by actions.php, which has checked the pool and listed it ($items).
// btrfs: a new subvolume, filled with cp --reflink (no extra space, but where
// only some files have copy-on-write off). zfs: a
// new dataset, filled with cp (free space as big as the folder, unless the
// pool has block cloning). Then the folder becomes .<name>.old-<time>, kept until
// the user deletes it, and the new one takes its name. Runs as a task.
$kind = $fs == 'zfs' ? 'dataset' : 'subvolume';
$name = $new;
$folder = plain_folder($items, $rel, $name, $fs, $ds);
$parent = dirname($folder);
if ($fs == 'zfs' && !preg_match('/^[A-Za-z0-9_.: -]+$/', $name)) fail('zfs names take only letters, digits and _ . : - or space: rename the folder first');
$old = "$parent/.$name.old-".stamp();

if (!TASK) {
  warn("Before converting $name", ...convert_risks($folder));
  task(['cmd' => 'convert', 'pool' => $pool, 'rel' => $rel, 'name' => $name]);
}

out("Converting $folder into a $kind\n");
out("Checked: a plain folder, nothing mounted inside, $old is free\n");
check_space($folder, $fs, $ds);

// The new one is made under a staging name; undo deletes it again.
if ($fs == 'zfs') {
  $new = "$ds/".basename(stage_path(''));
  must(['zfs', 'create', $new]);
  $tmp = zprop($new, 'mountpoint')[0];
  $delete = ['zfs', 'destroy', '-r', $new];
} else {
  $new = $tmp = stage_path($parent);
  must(['btrfs', 'subvolume', 'create', $tmp]);
  // Copy-on-write off: only the same can share its data.
  if (strpos(explode(' ', run(['lsattr', '-d', $folder])[1])[0], 'C') !== false) run(['chattr', '+C', $tmp]);
  $delete = ['btrfs', 'subvolume', 'delete', $tmp];
}
out("Created $kind $new\n");
$undo = function($why) use ($new, $delete) {
  out("Undoing: deleting $new\n");
  run($delete);
  fail($why);
};

if (!is_dir($tmp)) $undo("The new $kind is not mounted, nothing changed");
if (!copy_into($folder, $tmp, $fs)) {
  if ($fs == 'zfs') $undo('Copy failed, nothing changed');
  // Files with copy-on-write on and off: a real copy of what can't be shared.
  out("btrfs can't share all of its data, so it is copied\n");
  if (!fits($folder, disk_free_space($top) - (1 << 30))) $undo('Not enough free space to convert, free up space first.');
  if (!copy_into($folder, $tmp, 'any')) $undo('Copy failed, nothing changed');
}
out("Setting owner and permissions from $folder\n");
foreach (['chown', 'chmod'] as $c) {
  [$rc, , $err] = run([$c, "--reference=$folder", $tmp]);
  if ($rc != 0) $undo('Cannot set owner and permissions, nothing changed: '.trim($err));
}

out("Renaming $folder to $old\n");
if (!@rename($folder, $old)) $undo("Cannot rename $folder, nothing changed");
out("Putting the new $kind in its place\n");
if ($fs == 'zfs') [$rc, , $err] = run(['zfs', 'rename', $new, "$ds/$name"]);
else [$rc, $err] = @rename($tmp, $folder) ? [0, ''] : [1, "cannot rename $tmp"];
if ($rc != 0) {
  out("Undoing: renaming $old back to $folder\n");
  if (!@rename($old, $folder)) $undo("Convert failed, and the folder is still at $old: ".trim($err));
  $undo('Convert failed, nothing changed: '.trim($err));
}
reply(['msg' => "Converted $name. The old folder is kept as ".basename($old).': delete it when you are happy.']);

// convert_risks: what the user should know first, and may go past:
// [what could go wrong, what to do about it], for warn.
function convert_risks($folder) {
  $list = in_use($folder, true);
  $risk = $list ? ['Stop what uses it first: it keeps using the old folder.'] : [];
  if ($n = outside_links($folder)) {
    $list[] = counted($n, 'file').($n == 1 ? ' has' : ' have').' hardlinks outside it';
    $risk[] = 'Those links become separate copies, and new ones (Sonarr, Radarr) fall back to copying, so it uses more space.';
  }
  return [$list, implode(' ', $risk)];
}

// check_space runs in the task: du can take a while on a big folder.
function check_space($folder, $fs, $ds) {
  if ($fs == 'btrfs') { out("Space: reflink copy, no extra space needed\n"); return; }
  if (bclone($ds)) { out("Space: block cloning is on, no extra space needed\n"); return; }
  if (!fits($folder, (int)zprop($ds, 'available')[0])) fail('Not enough free space, nothing changed');
}
// fits: a real copy of $folder takes no more than $free bytes.
function fits($folder, $free) {
  out("Space: measuring $folder...\n");
  $need = (int)run(['du', '-sxB1', $folder])[1];
  out(sprintf("Space: needs %.1f GB, %.1f GB free\n", $need / 1e9, $free / 1e9));
  return $need <= $free;
}

// copy_into copies what is in $folder into $dest, with a progress bar. cp -v
// prints a line per file: they are counted, and the bar is redrawn in place at
// most twice a second, instead of sending every name to the task window
// (thousands of messages stall the page).
function copy_into($folder, $dest, $fs) {
  out("Counting files in $folder...\n");
  $total = max(1, count_files($folder));
  out("Copying $total files and folders from $folder/ to $dest/\n");
  $start = time();
  $done = 0;
  $drawn = 0.0;
  $each = function($line) use (&$done, &$drawn, $total) {
    // Anything else cp prints (errors) is passed through. It quotes names as
    // '...', "..." (name has a ') or $'...' (both, or control characters), so
    // go by its error prefix instead of the quotes.
    if (strncmp($line, 'cp: ', 4) === 0 || strpos($line, ' -> ') === false) return $line;
    $done++;
    $now = microtime(true);
    if ($now - $drawn < 0.5) return null;
    $drawn = $now;
    return progress($done, $total)."\r";
  };
  $reflink = $fs == 'btrfs' ? '--reflink=always' : '--reflink=auto';
  if (stream(['env', 'LC_ALL=C', 'cp', '-av', $reflink, "$folder/.", "$dest/"], $each) != 0) {
    out("\n");
    return false;
  }
  out(progress($total, $total)."\n");
  out(sprintf("Copied %d files and folders in %ds\n", count_files($dest), time() - $start));
  return true;
}
function count_files($dir) {
  [, $dots] = run(['find', $dir, '-xdev', '-mindepth', '1', '-printf', '.']);
  return strlen($dots);
}
function progress($n, $total) {
  $n = min($n, $total);
  $percent = intdiv($n * 100, $total);
  $bar = str_pad(str_repeat('#', intdiv($percent * 40, 100)), 40, '.');
  return sprintf('[%s] %3d%%  %d/%d', $bar, $percent, $n, $total);
}
