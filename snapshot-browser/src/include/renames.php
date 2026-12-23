<?php
// What a file or folder was called in older snapshots. Part of lib.php.

// The seconds that looking for older names may take in all. After that a file is
// only found under the names known by then. There is no limit on snapshots: only
// one where the name is gone takes a look, which is once for each rename.
const RENAME_SECS = 10;

// trail follows what is at $inner in $own back through its snapshots. Returns
// [found, late]: found is [snapshot, its path in it, next] for each, newest
// first, where next is the path it had in the snapshot after that, if it was
// renamed in between (or null); late is whether time ran out.
// Whatever is at $inner itself always counts, also when a program or the user
// put another file there. Only where nothing is there is the name looked up
// that the file had before.
function trail($items, $own, $inner, $fs, $pool) {
  $found = [];
  $until = microtime(true) + RENAME_SECS;
  $late = false;
  $at = $inner; // its path in the snapshot gone through last, a newer one
  // Where it was last found on each pool: a btrfs copy has inodes of its own.
  $live = $items[$own]['mnt'].$inner;
  $seen = info($live) ? [$pool => $live] : [];
  $in = fn($s, $name) => ($p = snappath($items, $own, $s, $name)) !== null && info($p) ? $p : null;
  foreach (snapkeys($items, $own) as $s) {
    $on = $items[$own]['away'][$s]['pool'] ?? $pool;
    $next = null;
    if (!$in($s, $at) && isset($seen[$on])) {
      $root = snappath($items, $own, $s, '');
      $left = $until - microtime(true);
      if ($left <= 0) $old = false;
      elseif ($fs == 'btrfs') $old = btrfs_name($seen[$on], $root);
      else $old = zfs_name($seen[$on], $at, $root, $items[$own]['snaps'][$s]['created'], $left);
      if ($old === false) $late = true;
      // Not in this snapshot: made after it, so it isn't in older ones.
      if (!$old || !$in($s, $old)) [$at, $seen] = [$inner, []];
      else [$next, $at] = [$at, $old];
    }
    if ($p = $in($s, $at)) $seen[$on] = $p;
    foreach (array_unique([$inner, $at]) as $name) {
      if ($in($s, $name)) $found[] = [$s, $name, $name === $at ? $next : null];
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
