<?php
// What a file or folder was called in older snapshots. Part of lib.php.

// The seconds that looking for older names may take in all. After that a file is
// only found under the names known by then. There is no limit on snapshots: only
// one where the name is gone takes a look, which is once for each rename.
const RENAME_SECS = 10;

// trail follows what is at $live back through the snapshots of all it is in ($in,
// see containers). Returns [found, late]: found is [rel, snapshot, path, next] for
// each, newest first, where path is the live path of the place it had then, and
// next the one it had in the snapshot after that, if it was renamed in between (or
// null); late is whether time ran out.
// Whatever is at $live itself always counts, also when a program or the user
// put another file there. Only where nothing is there is the name looked up
// that the file had before.
function trail($items, $in, $live, $fs, $pool) {
  $found = [];
  $until = microtime(true) + RENAME_SECS;
  $late = false;
  $at = $live; // its place in the snapshot gone through last, a newer one
  // Where it was last found, for each subvolume/dataset and pool: a file has
  // another inode in each.
  $seen = info($live) ? [array_key_first($in) => [$pool => $live]] : [];
  $inside = fn($rel, $name) => strpos($name, $items[$rel]['mnt'].'/') === 0
    ? substr($name, strlen($items[$rel]['mnt'])) : null;
  $has = fn($rel, $s, $name) => ($inner = $inside($rel, $name)) !== null
    && ($p = snappath($items, $rel, $s, $inner)) !== null && info($p) ? $p : null;
  foreach (history_snaps($items, $in) as [$rel, $s]) {
    $on = $items[$rel]['away'][$s]['pool'] ?? $pool;
    $next = null;
    if (!$has($rel, $s, $at) && isset($seen[$rel][$on]) && ($inner = $inside($rel, $at)) !== null) {
      $root = snappath($items, $rel, $s, '');
      $left = $until - microtime(true);
      if ($left <= 0) $old = false;
      elseif ($fs == 'btrfs') $old = btrfs_name($seen[$rel][$on], $root);
      else $old = zfs_name($seen[$rel][$on], $inner, $root, $items[$rel]['snaps'][$s]['created'], $left);
      if ($old === false) $late = true;
      if ($old) $old = $items[$rel]['mnt'].$old;
      // Not in this snapshot: made after it, so it isn't in older ones.
      if (!$old || !$has($rel, $s, $old)) [$at, $seen] = [$live, []];
      else [$next, $at] = [$at, $old];
    }
    if ($p = $has($rel, $s, $at)) $seen[$rel][$on] = $p;
    foreach (array_unique([$live, $at]) as $name) {
      if ($has($rel, $s, $name)) $found[] = [$rel, $s, $name, $name === $at ? $next : null];
    }
  }
  return [$found, $late];
}

// same_file: whether two paths are the same file (or folder) at two times. A new
// file can get the inode number of one that is gone, but not when it was made.
function same_file($a, $b) {
  $files = explode("\n", run(['stat', '-c', '%i %w', $a, $b])[1]);
  return count($files) == 3 && $files[0] === $files[1];
}

// btrfs_name: the path in the snapshot at $root of what is now at $path. A file
// keeps its inode in every snapshot of its subvolume, and btrfs finds the name.
function btrfs_name($path, $root) {
  [$rc, $out] = run(['btrfs', 'inspect-internal', 'inode-resolve', (string)@lstat($path)['ino'], $root]);
  if ($rc != 0) return null;
  // One line for each hard link, but a name can hold line ends too.
  $names = array_slice(explode("\n$root/", "\n".substr($out, 0, -1)), 1);
  foreach ($names as $name) if (same_file($path, "$root/$name")) return "/$name";
  return null;
}

// zfs_name: the same for a dataset, where $path is $name in a newer snapshot or
// now, and the older one was taken at $taken. zfs can't look up a name, so this
// lists folders: first the one it is in, then all of them. false when that takes
// more than $secs. (zfs diff finds it too, but takes far longer.)
function zfs_name($path, $name, $root, $taken, $secs) {
  if ((int)run(['stat', '-c', '%W', $path])[1] > $taken) return null; // made later
  return zfs_near($path, $name, $root) ?? find_file($path, $root, [], $secs);
}
// zfs_near looks in the folder it is in, under the name that folder had: enough
// unless something was moved to another folder.
function zfs_near($path, $name, $root) {
  $dir = dirname($name);
  if ($dir != '/' && !same_file(dirname($path), $root.$dir)) $dir = zfs_near(dirname($path), $dir, $root);
  if ($dir === null) return null;
  $old = find_file($path, $root.$dir, ['-maxdepth', '1'], RENAME_SECS);
  return $old ? rtrim($dir, '/').$old : null;
}
// find_file: where the file at $path is under the folder $in, or false when that
// takes more than $secs. Only folders are read, not the files in them.
function find_file($path, $in, $depth, $secs) {
  $find = ['find', $in, '-mindepth', '1', ...$depth, '-xdev', '-inum', (string)@lstat($path)['ino'], '-print', '-quit'];
  [$rc, $out] = run(['timeout', sprintf('%.1f', $secs), ...$find]);
  if ($rc == 124) return false;
  $old = substr($out, 0, -1);
  return $old !== '' && same_file($path, $old) ? substr($old, strlen(rtrim($in, '/'))) : null;
}

// not_renamed: the entries of deleted_in without those that are still in the
// folder $live under another name. $later has for each the folder in the next
// newer snapshot (or $live), where a renamed one has its new name. That one may
// be renamed again later, or saved as a new file, so each step is looked at.
function not_renamed($entries, $later, $live) {
  $read = [];
  $in = function($dir) use (&$read) { return $read[$dir] ??= files_in($dir); };
  $renamed = [];
  foreach ($entries as $i => $entry) {
    if ($later[$i] === null) continue;
    [$then] = $in(dirname($entry['path']));
    $file = $then[$entry['name']] ?? null;
    if ($file === null) continue;
    foreach ($in($later[$i])[1][$file] ?? [] as $name) {
      // A hard link that was there already: this name of it is deleted.
      if (($then[$name] ?? null) === $file) continue;
      // Newest first, so what happened to the newer name is known.
      if (isset($renamed[$name]) || info("$live/$name")) $renamed[$entry['name']] = true;
    }
  }
  return array_values(array_filter($entries, fn($entry) => !isset($renamed[$entry['name']])));
}

// files_in: what is in a folder, as [name => file, file => names], where file is
// its inode and birth time (see same_file). Without subvolumes and datasets:
// those have inode numbers of their own.
function files_in($dir) {
  $stat = ['stat', '--printf', '%d\n%i %w\n%n\0'];
  $out = run(['find', $dir, '-mindepth', '1', '-maxdepth', '1', '-exec', ...$stat, '{}', '+'])[1];
  $dev = (string)@stat($dir)['dev'];
  $files = $names = [];
  foreach (explode("\0", $out, -1) as $line) {
    [$on, $file, $path] = explode("\n", $line, 3);
    if ($on !== $dev) continue;
    $name = substr($path, strrpos($path, '/') + 1);
    $files[$name] = $file;
    $names[$file][] = $name;
  }
  return [$files, $names];
}
