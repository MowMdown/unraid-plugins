<?php
// File browser: what is only in history, versions of a file, download and
// restore. Included by actions.php, which has checked the pool and listed it
// ($items).
$live = livepath($top, $_POST['path'] ?? '');
if ($cmd == 'history') reply(deleted_in($live, $items));

if ($live === false) fail('Not a path on this pool');
$kind = $fs == 'zfs' ? 'dataset' : 'subvolume';
// The subvolume/dataset it is in (own), and where in that (inner).
[$own, $inner] = container($items, $live) ?? fail("Not inside a $kind");
if ($inner === '') fail('Use the '.ucfirst($kind)."s tab for a whole $kind");

if ($cmd == 'versions') {
  $now = info($live);
  // Never said of a folder: its time doesn't change with what is deeper in it.
  $same = fn($v) => $now && $v['type'] != 'd'
    && $v['type'] == $now['type'] && $v['size'] === $now['size'] && $v['mtime'] == $now['mtime'];
  $versions = [];
  [$found, $late] = trail($items, $own, $inner, $fs, $pool);
  foreach ($found as [$s, $name, $next]) {
    $path = snappath($items, $own, $s, $name);
    $version = info($path);
    $away = $items[$own]['away'][$s] ?? null;
    $versions[] = $version + [
      'snap' => $s,
      'name' => $away['name'] ?? $s,
      'pool' => $away['pool'] ?? $pool,
      'path' => $path,
      'created' => $away['created'] ?? $items[$own]['snaps'][$s]['taken'],
      'same' => $same($version),
      // Where it was then, when it had another name.
      'was' => $name === $inner ? '' : $items[$own]['mnt'].$name,
      // Where it went after this snapshot, when it was renamed then.
      'next' => $next === null ? '' : $items[$own]['mnt'].$next,
    ];
  }
  reply(['path' => $live, 'current' => $now, 'versions' => $versions, 'late' => $late]);
}

// A version from before it was renamed is at its old path in the snapshot.
if (($was = $_POST['was'] ?? '') !== '') {
  $mnt = $items[$own]['mnt'];
  if (strpos($was, "$mnt/") !== 0 || preg_match('#/\.{0,2}(/|$)|\0#D', $was)) fail('Bad path');
  $inner = substr($was, strlen($mnt));
}
$src = in_array($snap, snapkeys($items, $own), true) ? snappath($items, $own, $snap, $inner) : null;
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
$copy = ($_POST['mode'] ?? '') == 'copy';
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
if (!TASK) task(['cmd' => 'restore', 'pool' => $pool, 'path' => $live, 'snap' => $snap, 'was' => $was, 'mode' => $_POST['mode'], 'first' => $first ? 1 : '']);

// first: a snapshot of how it is now, before anything is replaced. When that
// fails, nothing is.
if ($first && !$copy) {
  $name = 'manual_'.stamp();
  if ($fs == 'zfs') must(['zfs', 'snapshot', zname($z, $own)."@$name"]);
  else must(['btrfs', 'subvolume', 'snapshot', '-r', $items[$own]['mnt'], snapdir($top, $own)."/$name"]);
  out("Took snapshot $name of ".($own === '' ? $pool : $own)."\n");
}
out(($copy ? 'Copying' : 'Restoring')." $src\n");
folders_above($live, $items[$own]['mnt'], fn($up) => snappath($items, $own, $snap, dirname($inner, $up)));

if (!$copy && $folder && (file_exists($live) || is_link($live))) {
  // A folder that is still there is made to match the snapshot exactly.
  must(['rsync', '-aHAX', '--delete', '--info=progress2', '--no-inc-recursive', "$src/", "$live/"], true);
} else place_copy($src, $dest, !$copy);
reply(['msg' => $copy ? "Restored as $dest" : "Restored $live from $snap"]);

// deleted_in: what is in a snapshot of folder $live but not there any more,
// or all of it when the folder itself is gone. The newest 50 snapshots, newest
// first, so each name shows its latest copy.
function deleted_in($live, $items) {
  $gone = $live !== false && !file_exists($live);
  $in = $live !== false && (is_dir($live) || $gone) ? container($items, $live) : null;
  if (!$in) return ['entries' => [], 'gone' => false];
  [$own, $inner] = $in;
  $seen = ['.' => 1, '..' => 1];
  $entries = [];
  foreach (array_slice(snapkeys($items, $own), 0, 50) as $s) {
    $dir = snappath($items, $own, $s, $inner);
    if ($dir === null || is_link($dir) || !is_dir($dir)) continue;
    foreach (scandir($dir) ?: [] as $e) {
      if (isset($seen[$e])) continue;
      $seen[$e] = 1;
      if (file_exists("$live/$e") || is_link("$live/$e")) continue;
      if ($version = info("$dir/$e")) $entries[] = $version + ['name' => $e, 'snap' => $s, 'path' => "$dir/$e"];
    }
  }
  return ['entries' => $entries, 'gone' => $gone];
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
