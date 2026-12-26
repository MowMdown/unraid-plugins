<?php
// Subvolumes/datasets: create, rename, properties, delete, quota; and delete a plain folder.
// Included by actions.php, which has checked the pool and listed it ($items).

const RECORDSIZES = ['4K', '8K', '16K', '32K', '64K', '128K', '256K', '512K', '1M', '2M', '4M', '8M', '16M'];
switch ($cmd) {
case 'create':
  if (!valid_rel($new)) fail(NAME_RULE);
  // A new subvolume may take an orphan's name: those snapshots become its own.
  if (isset($items[$new]) && empty($items[$new]['orphan'])) fail("$new already exists");
  // Left as made it belongs to root, and SMB users can't write to it.
  if ($fs == 'zfs') {
    must(['zfs', 'create', "$z/$new"]);
    if (zprop("$z/$new", 'mounted')[0] == 'yes') like_share(zprop("$z/$new", 'mountpoint')[0]);
  } else {
    if (file_exists("$top/$new")) fail("$top/$new already exists");
    if (!is_dir(dirname("$top/$new"))) fail('Parent folder does not exist');
    must(['btrfs', 'subvolume', 'create', "$top/$new"]);
    like_share("$top/$new");
  }
  break;

case 'rename':
  if (!$isItem || $rel === '') fail('Unknown item');
  if (!valid_rel($new)) fail(NAME_RULE);
  if ($h = taken($items, $new)) fail($h);
  if ($fs == 'zfs') must(['zfs', 'rename', $ds, "$z/$new"]);
  else {
    if (file_exists("$top/$new")) fail("$top/$new already exists");
    if (!@rename($path, "$top/$new")) fail('Rename failed');
    // Keep its snapshots with it.
    if (is_dir("$top/.snapshots/$rel")) {
      if (strpos($new, '/') !== false) snapdir($top, dirname($new));
      if (!@rename("$top/.snapshots/$rel", "$top/.snapshots/$new")) fail("Renamed, but its snapshots could not be moved: they are still in $top/.snapshots/$rel");
    }
  }
  break;

case 'props':
case 'setprops':
  if (!settings()['destructive']) fail('Turn on Destructive mode first');
  if (!$isItem || !empty($items[$rel]['recv']) || isset($items[$rel]['prev'])) fail('Unknown item');
  $props = $fs == 'zfs' ? zfs_props($ds, $rel === '') : btrfs_props($path, $rel === '', $items[$rel]['ro']);
  if ($cmd == 'props') reply(['props' => $props]);
  $set = posted_props($props);
  $fs == 'zfs' ? set_zfs_props($ds, $set) : set_btrfs_props($path, $set, array_column($props, 'value', 'name'));
  break;

case 'delete':
  if (!$isItem || $rel === '') fail('Unknown item');
  if ($fs == 'zfs') {
    // zfs snapshots belong to the dataset: destroying it would take them
    // too. Child datasets stop it as well.
    // What a rollback set aside goes with its snapshots (deleting it keeps the
    // rollback), and so does one fetched from a remote server.
    $prev = isset($items[$rel]['prev']) || isset($items[$rel]['fetched']);
    if ($items[$rel]['snaps'] && !$prev) fail("$rel contains snapshots: delete them first");
    foreach ($items as $k => $it) if (strpos((string)$k, "$rel/") === 0) fail("$rel contains $k: delete or move it first");
    if ($prev) {
      foreach ($items[$rel]['snaps'] as $n => $sn)
        if (in_array(null, array_map('sent_to', $sn['holds'] ?? []), true)) fail("$rel@$n is held: release it first");
      // A fetched one restored from is what that is a clone of. zfs would suggest -R, which destroys the clone too.
      foreach ($items[$rel]['snaps'] as $n => $sn) {
        $clones = zprop("$ds@$n", 'clones')[0];
        if ($clones !== '' && $clones !== '-')
          fail("$rel can't be deleted: ".str_replace(["$z/", ','], ['', ', '], $clones).' was made from it and still needs it');
      }
      release_sent($ds);
    }
    must(array_merge(['zfs', 'destroy'], $prev ? ['-r'] : [], [$ds]));
  } else {
    // btrfs snapshots in .snapshots/<rel> are subvolumes of their own and
    // stay (Import Subvolume brings it back from them). Only subvolumes
    // inside this one stop it: btrfs won't delete a subvolume holding them.
    $inside = [];
    foreach ($items as $k => $it) {
      if ($it['mnt'] && strpos((string)$k, "$rel/") === 0) $inside[] = $k;
      foreach ($it['snaps'] as $n => $sn) if (strpos($sn['path'], "$path/") === 0) $inside[] = ($k === '' ? $pool : $k)."@$n";
    }
    if ($inside) fail("$rel holds other subvolumes or snapshots (".implode(', ', $inside)."): move or delete them first.");
    must(['btrfs', 'subvolume', 'delete', $path]);
    tidy($top, $rel);
  }
  break;

case 'deletefolder':
  // With all that is in it, as a task unless it is empty.
  if (!settings()['destructive']) fail('Turn on Destructive mode first');
  $folder = plain_folder($items, $rel, $new, $fs, $ds);
  if (!TASK) {
    warn("$new is in use", in_use($folder, true), 'What uses it loses its files. Stop them first to be safe.');
    if (@rmdir($folder)) break;  // only an empty one
    task(['cmd' => 'deletefolder', 'pool' => $pool, 'rel' => $rel, 'name' => $new]);
  }
  out("Deleting $folder\n");
  // Never into another subvolume, dataset or mount, even one made since the check.
  $why = 'rm failed';
  $rc = stream(['rm', '-rf', '--one-file-system', '--', $folder], function($line) use (&$why) { $why = trim($line); return $line; });
  if ($rc != 0) fail("$folder is not deleted, or only in part: $why");
  reply(['msg' => "Deleted $folder"]);

case 'quota':
  // Turns on space accounting only (no limits); btrfs then rescans the pool.
  if ($fs != 'btrfs') fail('Only btrfs pools use quotas for sizes');
  must(['btrfs', 'quota', 'enable', $top]);
  break;
}

// prop is one for the page: its value, '' when not set here (then $now is what it is), and
// what it can be.
function prop($name, $value, $now, $options) {
  if (!in_array($value, $options, true)) $options[] = $value;
  return ['name' => $name, 'value' => $value, 'now' => $now, 'options' => $options];
}

// zfs_choices: property => what it can be, as "zfs get" alone lists them, of those the
// pool can use.
function zfs_choices($pool) {
  [, $out, $err] = run(['zfs', 'get']);
  [, $features] = run(['zpool', 'get', '-H', '-o', 'property,value', 'feature@zstd_compress,feature@large_blocks', $pool]);
  $lacks = fn($feature) => strpos($features, "feature@$feature\tdisabled") !== false;
  $can = [];
  foreach (lines("$out\n$err") as $l) {
    if (!preg_match('/^\s*(\w+)\s+YES\s+YES\s+(.+)$/', $l, $m)) continue;
    [, $p, $values] = $m;
    if ($p == 'recordsize') {  // 512 to 16M, power of 2
      $max = $lacks('large_blocks') || !preg_match('/ to (\w+)/', $values, $m) ? '128K' : $m[1];
      $can[$p] = array_slice(RECORDSIZES, 0, (int)array_search($max, RECORDSIZES) + 1);
    // Without the ranges, such as gzip-[1-9].
    } else $can[$p] = array_values(array_filter(explode(' | ', trim($values)), fn($v) => strpos($v, '[') === false));
  }
  if ($lacks('zstd_compress')) $can['compression'] = array_values(array_filter($can['compression'] ?? [], fn($v) => strpos($v, 'zstd') !== 0));
  // Not disabled: the snapshots are opened through .zfs.
  $can['snapdir'] = ['hidden', 'visible'];
  // Only for a cache device.
  if (!preg_match('/^\tcache\s*$/m', run(['zpool', 'status', $pool])[1])) unset($can['secondarycache']);
  return $can;
}
// posted_props reads the ones to change, checked: name => value.
function posted_props($props) {
  $set = posted('props');
  $options = array_column($props, 'options', 'name');
  foreach ($set as $p => $v) if (!in_array($v, $options[$p] ?? [], true)) fail("Bad value for $p");
  return $set;
}

function zfs_props($ds, $root) {
  $can = zfs_choices(explode('/', $ds)[0]);
  if ($root) unset($can['readonly']);  // everything on the pool would be
  $props = [];
  $out = must(['zfs', 'get', '-H', '-o', 'property,value,source', implode(',', ZFS_PROPS), $ds]);
  foreach (lines($out) as $l) {
    [$p, $v, $from] = explode("\t", $l);
    if ($p == 'atime' && $v == 'off') unset($can['relatime']);  // it is about atime
    if ($v === '-' || !isset($can[$p])) continue;
    // The pool inherits from nothing, so once set it only gets another value.
    $unset = $root && $from == 'local' ? [] : [''];
    $props[] = prop($p, $from == 'local' ? $v : '', $v, array_merge($unset, $can[$p]));
  }
  return $props;
}
function set_zfs_props($ds, $set) {
  $values = array_filter($set, 'strlen');
  if ($values) must(array_merge(['zfs', 'set'], array_map(fn($p, $v) => "$p=$v", array_keys($values), $values), [$ds]));
  foreach (array_diff_key($set, $values) as $p => $v) must(['zfs', 'inherit', $p, $ds]);
}

function btrfs_props($path, $root, $ro) {
  $compression = trim(str_replace('compression=', '', must(['btrfs', 'property', 'get', $path, 'compression'])));
  $flags = explode(' ', must(['lsattr', '-d', $path]))[0];
  preg_match('/compress(?:-force)?=([\w:-]+)/', run(['findmnt', '-n', '-o', 'OPTIONS', '-T', $path])[1], $mount);
  $props = [
    prop('compression', $compression, $mount[1] ?? 'none', ['', 'zstd', 'lzo', 'zlib', 'none']),
    prop('copy-on-write', strpos($flags, 'C') === false ? 'on' : 'off', '', ['on', 'off']),
  ];
  if (!$root) $props[] = prop('readonly', $ro ? 'on' : 'off', '', ['on', 'off']);
  return $props;
}
// set_btrfs_props: nothing else can be changed while it is read-only, and btrfs takes no
// compression where copy-on-write is off.
function set_btrfs_props($path, $set, $was) {
  $is = $set + $was;
  if ((isset($set['copy-on-write']) || isset($set['compression'])) && $is['copy-on-write'] == 'off' && $is['compression'] !== '')
    fail('btrfs does not compress without copy-on-write: set compression to mount default');
  $ro = $set['readonly'] ?? '';
  if ($ro == 'off') must(['btrfs', 'property', 'set', $path, 'ro', 'false']);
  $cow = $set['copy-on-write'] ?? '';
  if ($cow == 'on') must(['chattr', '-C', $path]);
  if (isset($set['compression'])) must(['btrfs', 'property', 'set', $path, 'compression', $set['compression']]);
  if ($cow == 'off') must(['chattr', '+C', $path]);
  if ($ro == 'on') must(['btrfs', 'property', 'set', $path, 'ro', 'true']);
}
