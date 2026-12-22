<?php
// Convert a plain folder into a subvolume/dataset of the same name.
// Included by actions.php, which has checked the pool and listed it ($items).
// btrfs: a new subvolume, filled with cp --reflink (no extra space). zfs: a
// new dataset, filled with cp (free space as big as the folder, unless the
// pool has block cloning). Then the folder becomes <name>.prev (.<name>.prev
// at the top of the pool: Unraid makes no share of a dot folder), kept until
// the user deletes it, and the new one takes its name. Runs as a task.
$kind = $fs == 'zfs' ? 'dataset' : 'subvolume';
$name = $new;
if (!$isItem || !empty($items[$rel]['recv']) || !$items[$rel]['mnt']) fail("Unknown $kind");
if (file_exists(STOPPING)) fail('The array is stopping');
if ($name === '' || strpos($name, '/') !== false || $name[0] == '.') fail('Bad folder name');
$parent = $items[$rel]['mnt'];
$folder = "$parent/$name";
$child = $rel === '' ? $name : "$rel/$name";
if (is_link($folder) || !is_dir($folder) || isset($items[$child]) || isset(child_kinds($parent)[$folder])) fail("$folder is not a plain folder");
if ($fs == 'zfs' && !preg_match('/^[A-Za-z0-9_.: -]+$/', $name)) fail('zfs names take only letters, digits and _ . : - or space: rename the folder first');
if ($inside = nested($folder, $fs, $fs == 'zfs' ? $ds : null))
  fail("$folder holds other mounts, subvolumes or datasets (".implode(', ', array_slice($inside, 0, 5))."): move them out first.");
$old = prev_of($folder, $top, fn($p) => file_exists($p) || is_link($p));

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
  $delete = ['btrfs', 'subvolume', 'delete', $tmp];
}
out("Created $kind $new\n");
$undo = function($why) use ($new, $delete) {
  out("Undoing: deleting $new\n");
  run($delete);
  fail($why);
};

if (!copy_into($folder, $tmp, $fs)) $undo('Copy failed, nothing changed');
out("Setting owner and permissions from $folder\n");
foreach (['chown', 'chmod'] as $c) run([$c, "--reference=$folder", $tmp]);

out("Renaming $folder to $old\n");
if (!@rename($folder, $old)) $undo("Cannot rename $folder, nothing changed");
out("Putting the new $kind in its place\n");
if ($fs == 'zfs') [$rc, , $err] = run(['zfs', 'rename', $new, "$ds/$name"]);
else [$rc, $err] = @rename($tmp, $folder) ? [0, ''] : [1, "cannot rename $tmp"];
if ($rc != 0) {
  out("Undoing: renaming $old back to $folder\n");
  @rename($old, $folder);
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
  out("Space: measuring $folder...\n");
  [, $du] = run(['du', '-sxB1', $folder]);
  $need = (int)$du;
  $free = (int)zprop($ds, 'available')[0];
  out(sprintf("Space: needs %.1f GB, %.1f GB free\n", $need / 1e9, $free / 1e9));
  if ($need > $free) fail('Not enough free space, nothing changed');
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
