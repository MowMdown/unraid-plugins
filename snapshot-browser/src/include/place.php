<?php
// Putting subvolumes, datasets and folders in place: where restored and
// swapped-out ones go, and the steps that get them there. Part of lib.php.

// store returns the btrfs snapshot folder at the top level, creating it
// as a subvolume so snapshots of the top level skip it.
function store($top) {
  if (!is_dir("$top/.snapshots")) must(['btrfs', 'subvolume', 'create', "$top/.snapshots"]);
  return "$top/.snapshots";
}

// snapdir makes .snapshots/<rel> (or .snapshots/.root for the top level).
// Each folder it creates takes the owner, group and mode of the matching
// folder in the live tree, so .snapshots/restic looks like restic.
function snapdir($top, $rel) {
  $dir = store($top);
  foreach ($rel === '' ? ['.root'] : explode('/', $rel) as $i => $part) {
    $dir .= "/$part";
    if (is_dir($dir)) continue;
    if (!@mkdir($dir, 0755)) fail("Cannot create $dir");
    $src = $rel === '' ? $top : $top.'/'.implode('/', array_slice(explode('/', $rel), 0, $i + 1));
    like($dir, $src);
  }
  return $dir;
}

// tidy drops the empty folder .snapshots/<rel>, and empty ones above it. The
// note of where its copies came from goes with the last one, unless a
// subvolume made from them is still there.
function tidy($top, $rel) {
  $d = "$top/.snapshots/$rel";
  $note = '.snapshot-browser-from';
  if (array_diff(@scandir($d) ?: [], ['.', '..']) == [2 => $note] && !file_exists("$top/$rel")) @unlink("$d/$note");
  for (; $d != "$top/.snapshots" && is_dir($d) && @rmdir($d); $d = dirname($d));
}

// like gives folder $dir the mode, owner and group of $src (if it is there).
function like($dir, $src) {
  $st = @stat($src);
  if ($st) { chmod($dir, $st['mode'] & 07777); chown($dir, $st['uid']); chgrp($dir, $st['gid']); }
}

// like_share gives folder $dir the mode, owner and group Unraid gives a share's.
function like_share($dir) { chmod($dir, 0777); chown($dir, 'nobody'); chgrp($dir, 'users'); }

// parents makes the missing folders above $top/$rel, each like the matching
// one in $store (a pool's .snapshots). A remote server's copies don't carry
// that: with no $store they are made as Unraid makes a share's folder.
function parents($top, $rel, $store) {
  $sub = '';
  foreach (array_slice(explode('/', $rel), 0, -1) as $part) {
    $sub .= "/$part";
    if (is_dir("$top$sub")) continue;
    if (!@mkdir("$top$sub", 0755)) fail("Cannot create $top$sub");
    if ($store !== null) like("$top$sub", "$store$sub");
    else like_share("$top$sub");
  }
}

// A restore is made under a fresh hidden name, .<16 hex digits>, beside
// where it goes, and renamed into place once complete: nothing half done is
// ever at the final name, and nothing planted there can redirect it.
function stage_path($dir) { return "$dir/.".bin2hex(random_bytes(8)); }
// is_making: such a one, or a rewritten one that has not taken its place yet. Recursive
// schedules leave them out.
function is_making($rel) { return (bool)preg_match('/((^|\/)\.[0-9a-f]{16}|\.rewrite)$/', $rel); }

// next_to: where "restore a copy next to it" puts $path. A folder at the
// top of the pool becomes .<name>, so Unraid makes no share of it (rename
// it to share it); another folder <name>.restore; a file <name>.restore.<ext>.
function next_to($path, $top, $dir) {
  if ($dir) return dirname($path) == $top ? "$top/.".basename($path) : "$path.restore";
  $b = basename($path); $i = strrpos($b, '.');
  return dirname($path).'/'.($i ? substr($b, 0, $i).'.restore'.substr($b, $i) : "$b.restore");
}

// aside_of: what a zfs rollback calls the dataset it replaces:
// <name>_rollback_<time> beside it. Not mounted, so Unraid makes no share of it.
function aside_of($ds) { return "{$ds}_rollback_".stamp(); }

// snap_into makes a writable btrfs snapshot of $src at $dest by way of a
// staging name; returns why not, or null.
function snap_into($src, $dest) {
  if (file_exists($dest) || is_link($dest)) return basename($dest).' already exists';
  $tmp = stage_path(dirname($dest));
  [$rc, , $err] = run(['btrfs', 'subvolume', 'snapshot', $src, $tmp]);
  if ($rc != 0) return trim($err);
  if (@rename($tmp, $dest)) return null;
  run(['btrfs', 'subvolume', 'delete', $tmp]);
  return 'Cannot move it into place at '.$dest;
}

// ---- zfs ----

// zprop reads one property of $ds: [value, source].
function zprop($ds, $p) {
  [$rc, $out] = run(['zfs', 'get', '-H', '-p', '-o', 'value,source', $p, $ds]);
  return $rc == 0 ? explode("\t", trim($out)) + ['', ''] : ['', ''];
}
function ds_exists($ds) { return zprop($ds, 'type')[0] !== ''; }

// slot puts the mount settings of a dataset's place (canmount, mountpoint
// as they were on the live one) on $ds: local values are set, others
// inherited. canmount is always set: zfs refuses to inherit it, and left at
// noauto the dataset would not mount at the next array start.
function slot($ds, $slot) {
  foreach ($slot as $p => [$v, $src])
    run($src == 'local' || $p == 'canmount' ? ['zfs', 'set', "$p=$v", $ds] : ['zfs', 'inherit', $p, $ds]);
}

// zswap swaps $in (unmounted) into the place of the live dataset $live;
// $live becomes $out, unmounted and tagged with $rel. Undoes what it did
// when a step fails.
function zswap($live, $in, $out, $rel) {
  $slot = ['canmount' => zprop($live, 'canmount'), 'mountpoint' => zprop($live, 'mountpoint')];
  if (in_array('', array_column($slot, 0), true)) return 'Cannot read its mount settings, nothing changed';
  // Only what was mounted is unmounted, and mounted again.
  $mounted = zprop($live, 'mounted')[0] == 'yes';
  $remount = function() use ($live, $slot, $mounted) {
    slot($live, $slot);
    if ($mounted) run(['zfs', 'mount', $live]);
  };
  run(['zfs', 'set', 'canmount=noauto', $live]);
  if ($mounted) {
    [$rc, , $err] = run(['zfs', 'unmount', ...(empty($_POST['force']) ? [] : ['-f']), $live]);
    if ($rc != 0) {
      $remount();
      return 'Cannot unmount it, nothing changed: '.trim($err);
    }
  }
  [$rc, , $err] = run(['zfs', 'rename', $live, $out]);
  if ($rc != 0) {
    $remount();
    return 'Cannot rename it, nothing changed: '.trim($err);
  }
  [$rc, , $err] = run(['zfs', 'rename', $in, $live]);
  if ($rc != 0) {
    run(['zfs', 'rename', $out, $live]);
    $remount();
    return 'Revert failed, nothing changed: '.trim($err);
  }
  // Coming back from a rollback: it is a clone of the one going out, so it
  // takes its older snapshots back.
  if (strpos(zprop($live, 'origin')[0], "$out@") === 0) run(['zfs', 'promote', $live]);
  run(['zfs', 'inherit', 'snapshot-browser:prev', $live]);
  slot($live, $slot);
  $mount = $mounted && $slot['canmount'][0] != 'off';
  if ($mount) [, , $err] = run(['zfs', 'mount', $live]);
  must(['zfs', 'set', "snapshot-browser:prev=$rel", $out]);
  // The swap itself is done, so this is not one to undo. (Setting its
  // mountpoint can have mounted it already.)
  if ($mount && zprop($live, 'mounted')[0] != 'yes')
    fail("$rel is swapped, but the new version could not be mounted: ".trim($err).'. The version before is still there as '.basename($out));
  return '';
}

// zclone_opts: options for a clone that takes $ds's place: its own settings
// (compression, quota, ...), unmounted; mount settings come with the swap
// (zswap), encryption ones with the clone.
function zclone_opts($ds) {
  $opt = ['-o', 'canmount=noauto'];
  $not = ['mountpoint', 'canmount', 'keylocation', 'keyformat', 'pbkdf2iters', 'encryption'];
  $props = must(['zfs', 'get', '-H', '-p', '-s', 'local,received', '-o', 'property,value', 'all', $ds]);
  foreach (array_filter(explode("\n", trim($props))) as $l) {
    [$p, $v] = explode("\t", $l) + ['', ''];
    if (in_array($p, $not) || strpos($p, 'snapshot-browser:') === 0) continue;
    // get -p gives none as 0, which zfs doesn't take back.
    if (in_array($p, ['quota', 'refquota']) && $v === '0') $v = 'none';
    array_push($opt, '-o', "$p=$v");
  }
  return $opt;
}
