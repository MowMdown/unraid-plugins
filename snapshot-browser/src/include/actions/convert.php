<?php
// Convert a plain folder into a subvolume/dataset of the same name.
// Included by actions.php, which has checked the pool and listed it ($items).
// btrfs: a new subvolume, filled with cp --reflink (no extra space, but where
// only some files have copy-on-write off). zfs: a
// new dataset, filled with cp (free space as big as the folder, unless the
// pool has block cloning). Then the folder becomes .<name>.old-<time>, kept until
// the user deletes it, and the new one takes its name. Runs as a task.
require_once __DIR__.'/../copy.php';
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
if (!copy_into($folder, $tmp, $fs == 'btrfs' ? 'always' : 'auto')) {
  if ($fs == 'zfs' || aborted()) $undo(why('Copy failed').', nothing changed');
  // Files with copy-on-write on and off: a real copy of what can't be shared.
  out("btrfs can't share all of its data, so it is copied\n");
  if (!fits($folder, disk_free_space($top) - (1 << 30))) $undo(why('Not enough free space').', nothing changed');
  if (!copy_into($folder, $tmp, 'auto')) $undo(why('Copy failed').', nothing changed');
}
out("Setting owner and permissions from $folder\n");
foreach (['chown', 'chmod'] as $c) {
  [$rc, , $err] = run([$c, "--reference=$folder", $tmp]);
  if ($rc != 0) $undo('Cannot set owner and permissions, nothing changed: '.trim($err));
}

if (aborted()) $undo('Aborted, nothing changed');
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
  if (!fits($folder, (int)zprop($ds, 'available')[0])) fail(why('Not enough free space').', nothing changed');
}
