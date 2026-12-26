<?php
// Rewrite a zfs dataset: copy all its files into a new one, <name>.rewrite, with the
// properties picked, as those only apply to what is written after a change. The old one
// is left as it is; swap (rollback.php) trades their places. Runs as a task.
// Included by actions.php, which has checked the pool and listed it ($items).
require_once __DIR__.'/../copy.php';
require_once __DIR__.'/subvol.php';

if (file_exists(STOPPING)) fail('The array is stopping');
$live = $items[$rel]['mnt'] ?? null;
if ($fs != 'zfs' || !$isItem || $rel === '' || !$live || !empty($items[$rel]['recv']) || isset($items[$rel]['prev'])) fail('Unknown dataset');
$new = "$rel.rewrite";
if ($h = taken($items, $new)) fail("$h: rename or delete it first");
if ($inside = children($items, $rel)) fail("$rel has child datasets (".implode(', ', $inside).'): they would not be in the copy. Move them out first.');
$set = posted_props(zfs_props($ds, false));
$above = dirname($ds);
if (zprop($ds, 'encryption')[0] != 'off' && zprop($above, 'encryption')[0] == 'off')
  fail("$rel is encrypted and $above is not, so the copy would not be encrypted");
if (!TASK) {
  warn("$rel is in use", in_use($live), "Data written to the current dataset during a rewrite will not transfer.\nStop all containers and/or VMs first.");
  task(['cmd' => 'rewrite', 'pool' => $pool, 'rel' => $rel, 'props' => $_POST['props']]);
}

out("Rewriting $rel into $new\n");
if (!room(rewrite_needs($ds, $above, $set), (int)zprop($above, 'available')[0])) fail('Not enough free space, nothing changed');
$props = rewrite_props($ds, $set);
// It is written to first.
$ro = ($props['readonly'] ?? '') == 'on';
unset($props['readonly']);

// Copied from a snapshot, so that all of it is of one moment. Both that and the new one, made
// under a staging name, go again when something fails.
$snap = "$ds@rewrite_".stamp();
$made = stage_path($above);
// The footer: how much of the data is there, before compression.
$all = max(1, (int)zprop($ds, 'logicalreferenced')[0]);
$told = 0;
$tell = function($done = null) use ($made, $all, $pool, $rel, &$told) {
  if (!$done && microtime(true) - $told < 2) return;
  $told = microtime(true);
  $percent = min(99, intdiv((int)zprop($made, 'logicalreferenced')[0] * 100, $all));
  say_footer(['id' => getmypid(), 'name' => label($pool, $rel), 'percent' => $percent] + ($done ? ['done' => $done] : []));
};
$undo = function($why) use ($snap, $made, $rel, $tell) {
  $tell('failed');
  out("Undoing: deleting $made and $snap\n");
  if (ds_exists($made)) run(['zfs', 'destroy', '-r', $made]);
  run(['zfs', 'destroy', $snap]);
  fail("$why. $rel is unchanged");
};
must(['zfs', 'snapshot', $snap]);
$opts = [];
foreach ($props as $p => $v) array_push($opts, '-o', "$p=$v");
[$rc, , $err] = run(['zfs', 'create', ...$opts, $made]);
if ($rc != 0 || zprop($made, 'mounted')[0] != 'yes') $undo('The new dataset could not be made or mounted: '.trim($err));
out("Created $made\nSettings: ".implode(', ', array_diff($opts, ['-o']))."\n");
$from = "$live/.zfs/snapshot/".explode('@', $snap)[1];
$to = zprop($made, 'mountpoint')[0];
// Opening it mounts it: before that its files are not on its filesystem, and not counted.
if (!@scandir($from)) $undo("Cannot open the snapshot at $from");
if (!copy_into($from, $to, 'never', $tell)) $undo(why('Copy failed'));
like($to, $from);
[$rc, , $err] = run(['zfs', 'rename', $made, "$z/$new"]);
if ($rc != 0) $undo('Cannot rename it: '.trim($err));
// It is there: nothing to undo any more.
$tell('ok');
$left = '';
if (run(['zfs', 'destroy', $snap])[0] != 0) $left .= ", but could not delete $snap";
if ($ro && run(['zfs', 'set', 'readonly=on', "$z/$new"])[0] != 0) $left .= ', but could not make it read-only';
reply(['msg' => "Rewrote $rel into $new$left. $rel is unchanged: use Swap on $new to put it in its place."]);

// rewrite_needs: the most the copy can take. Compressed in another way, that is its size
// without compression.
function rewrite_needs($ds, $above, $set) {
  $is = zprop($ds, 'compression')[0];
  $will = $set['compression'] ?? $is;
  if ($will === '') $will = zprop($above, 'compression')[0];
  $size = zprop($ds, $will == $is || $is == 'off' ? 'referenced' : 'logicalreferenced')[0];
  if (!is_numeric($size)) fail("Cannot read the size of $ds, nothing changed");
  return (int)$size;
}
// rewrite_props: the settings of $ds with the changes in $set. '' in $set: not set.
function rewrite_props($ds, $set) {
  $props = [];
  foreach (zclone_opts($ds) as $o) if ($o != '-o') { [$p, $v] = explode('=', $o, 2); $props[$p] = $v; }
  // These can only be set when it is made.
  foreach (['casesensitivity', 'normalization', 'utf8only'] as $p) $props[$p] = zprop($ds, $p)[0];
  unset($props['canmount']);
  return array_filter($set + $props, fn($v) => $v !== '' && $v !== '-');
}
