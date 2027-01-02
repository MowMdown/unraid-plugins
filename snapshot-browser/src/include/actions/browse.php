<?php
// File browser: what is only in history, versions of a file, download and
// restore. Included by actions.php, which has checked the pool and listed it
// ($items).
$live = livepath($top, $_POST['path'] ?? '');
if ($cmd == 'history') reply(deleted_in($live, $items, $pool));

if ($live === false) fail('Not a path on this pool');
$kind = $fs == 'zfs' ? 'dataset' : 'subvolume';
// The subvolumes/datasets it is in: its own first, then the ones around that.
$in = containers($items, $live) ?: fail("Not inside a $kind");
$own = array_key_first($in);
// The one whose snapshot was picked: two can have a snapshot of the same name.
$rel = $_POST['rel'] ?? (string)$own;
// From when all of it was a folder, it can be copied next to it.
$copy = ($_POST['mode'] ?? '') == 'copy';
$whole = $cmd == 'restore' && $copy && $rel !== (string)$own;
if ($in[$own] === '' && !$whole) fail('Use the '.ucfirst($kind)."s tab for a whole $kind");

if ($cmd == 'versions') {
  $now = info($live);
  // Never said of a folder: its time doesn't change with what is deeper in it.
  $same = fn($v) => $now && $v['type'] != 'd'
    && $v['type'] == $now['type'] && $v['size'] === $now['size'] && $v['mtime'] == $now['mtime'];
  $versions = [];
  [$found, $late] = trail($items, $in, $live, $fs, $pool);
  foreach ($found as [$rel, $s, $name, $next]) {
    $path = snappath($items, $rel, $s, substr($name, strlen($items[$rel]['mnt'])));
    $version = info($path);
    $away = $items[$rel]['away'][$s] ?? null;
    $versions[] = $version + [
      'rel' => (string)$rel,
      'snap' => $s,
      'name' => $away['name'] ?? $s,
      'pool' => $away['pool'] ?? $pool,
      'path' => $path,
      'created' => taken_at($items, $rel, $s),
      'same' => $same($version),
      // Where it was then, when it had another name.
      'was' => $name === $live ? '' : $name,
      // Where it went after this snapshot, when it was renamed then.
      'next' => $next ?? '',
    ];
  }
  reply(['path' => $live, 'current' => $now, 'versions' => name_items($versions, $own, $pool), 'late' => $late]);
}

if (!isset($in[$rel])) fail('Unknown snapshot');
$inner = $in[$rel];
// A version from before it was renamed is at its old path in the snapshot.
if (($was = $_POST['was'] ?? '') !== '') {
  $mnt = $items[$rel]['mnt'];
  if (strpos($was, "$mnt/") !== 0 || preg_match('#/\.{0,2}(/|$)|\0#D', $was)) fail('Bad path');
  $inner = substr($was, strlen($mnt));
}
$src = in_array($snap, snapkeys($items, $rel), true) ? snappath($items, $rel, $snap, $inner) : null;
if ($src === null) fail('Unknown snapshot');
$version = info($src) ?? fail('Not in that snapshot');
$folder = $version['type'] == 'd';

if ($cmd == 'download') {
  if ($version['type'] != 'f' || is_link($src)) fail('Only files can be downloaded');
  header('Content-Type: application/octet-stream');
  header('Content-Length: '.filesize($src));
  header('Content-Disposition: attachment; filename="'.str_replace(['"', "\r", "\n"], '', basename($src)).'"');
  readfile($src);
  exit;
}

// restore: mode copy puts it next to the original, replace in its place.
if (!$copy && ($_POST['mode'] ?? '') != 'replace') fail('Bad mode');
$dest = $copy ? next_to($live, $top, $folder) : $live;
if ($copy && (file_exists($dest) || is_link($dest))) fail(basename($dest).' already exists');
if (!$copy && $folder) {
  if (file_exists($live) && !is_dir($live)) fail('A file is in the way');
  foreach ($items as $it) if ($it['mnt'] && strpos($it['mnt'], "$live/") === 0) fail("This folder holds another $kind; restore inside it instead");
}
if (!$copy && !$folder && is_dir($live) && !is_link($live)) fail('A folder is in the way');

// Checks passed: the work runs as an Unraid task.
$first = !empty($_POST['first']);
if (!TASK) task(['cmd' => 'restore', 'pool' => $pool, 'path' => $live, 'rel' => $rel, 'snap' => $snap, 'was' => $was, 'mode' => $_POST['mode'], 'first' => $first ? 1 : '']);

// first: a snapshot of how it is now, always of its own subvolume/dataset, before
// anything is replaced. When that fails, nothing is.
if ($first && !$copy) {
  $name = 'manual_'.stamp();
  if ($fs == 'zfs') must(['zfs', 'snapshot', zname($z, $own)."@$name"]);
  else must(['btrfs', 'subvolume', 'snapshot', '-r', $items[$own]['mnt'], snapdir($top, $own)."/$name"]);
  out("Took snapshot $name of ".($own === '' ? $pool : $own)."\n");
}
out(($copy ? 'Copying' : 'Restoring')." $src\n");
folders_above($live, $items[$own]['mnt'], fn($up) => snappath($items, $rel, $snap, dirname($inner, $up)));

if (!$copy && $folder && (file_exists($live) || is_link($live))) {
  // A folder that is still there is made to match the snapshot exactly.
  must(['rsync', '-aHAX', '--delete', '--info=progress2', '--no-inc-recursive', "$src/", "$live/"], true);
} else place_copy($src, $dest, !$copy);
reply(['msg' => $copy ? "Restored as $dest" : "Restored $live from $snap"]);

// name_items gives each row the name of the subvolume/dataset its snapshot is of
// (of), or '' for all when that is $own, the item's own one, everywhere.
function name_items($rows, $own, $pool) {
  $mixed = array_filter($rows, fn($row) => $row['rel'] !== (string)$own);
  return array_map(fn($row) => $row + ['of' => $mixed ? basename(label($pool, $row['rel'])) : ''], $rows);
}

// deleted_in: what is in a snapshot of folder $live but not there any more,
// or all of it when the folder itself is gone. The newest 50 snapshots of each
// subvolume/dataset it is in, newest first, so each name shows its latest copy.
// What only has another name in the folder now is not deleted, so it is left out.
function deleted_in($live, $items, $pool) {
  $gone = $live !== false && !file_exists($live);
  $in = $live !== false && (is_dir($live) || $gone) ? containers($items, $live) : [];
  if (!$in) return ['entries' => [], 'gone' => false];
  $seen = ['.' => 1, '..' => 1];
  $entries = [];
  // The folder in the next newer snapshot of the same one and on the same pool, or
  // as it is now.
  $newer = $gone ? [] : [array_key_first($in) => [$pool => $live]];
  $later = []; // that folder for each entry
  foreach (history_snaps($items, $in, 50) as [$rel, $s]) {
    $dir = snappath($items, $rel, $s, $in[$rel]);
    if ($dir === null || is_link($dir) || !is_dir($dir)) continue;
    $on = $items[$rel]['away'][$s]['pool'] ?? $pool;
    foreach (scandir($dir) ?: [] as $e) {
      if (isset($seen[$e])) continue;
      $seen[$e] = 1;
      if (file_exists("$live/$e") || is_link("$live/$e")) continue;
      if (!$version = info("$dir/$e")) continue;
      $entries[] = $version + ['name' => $e, 'rel' => (string)$rel, 'snap' => $s, 'path' => "$dir/$e"];
      $later[] = $newer[$rel][$on] ?? null;
    }
    $newer[$rel][$on] = $dir;
  }
  if (!$gone) $entries = not_renamed($entries, $later, $live);
  return ['entries' => name_items($entries, array_key_first($in), $pool), 'gone' => $gone];
}

// folders_above makes the missing folders above $path, up to $mnt, as they
// were in the snapshot ($in_snapshot gives the folder so many levels above the
// item in it).
function folders_above($path, $mnt, $in_snapshot) {
  $missing = [];
  for ($d = dirname($path); !file_exists($d) && strpos($d, "$mnt/") === 0; $d = dirname($d)) array_unshift($missing, $d);
  foreach ($missing as $i => $d) {
    if (!@mkdir($d)) fail("Cannot create $d");
    like($d, $in_snapshot(count($missing) - $i));
    out("Created folder $d\n");
  }
}

// place_copy copies $src into a new private folder (.<hex>, 0700) beside
// $dest, then moves it into place in one step.
function place_copy($src, $dest, $replace) {
  $dir = stage_path(dirname($dest));
  if (!@mkdir($dir, 0700)) fail('Cannot create a folder for the restored copy');
  $tmp = "$dir/item";
  register_shutdown_function(function() use ($dir, $tmp) {
    if (file_exists($tmp)) run(['rm', '-rf', $tmp]);
    @rmdir($dir);
  });
  must(['cp', '-a', '-T', '--reflink=auto', $src, $tmp], true);
  $taken = !$replace && (file_exists($dest) || is_link($dest));
  if ($taken || !@rename($tmp, $dest)) fail("Cannot move it into place at $dest");
}
