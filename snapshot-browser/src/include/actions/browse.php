<?php
// File browser: history rows, versions, download, restore, marks.
// Included by actions.php, which has checked the pool and listed it ($items).
if ($cmd == 'history') {
  // Entries of a folder that are gone now but still in a snapshot.
  // Newest snapshots first, at most 50, so each name shows its latest copy.
  $live = livepath($top, $_POST['path'] ?? '');
  $gone = $live !== false && !file_exists($live);
  $c = $live !== false && (is_dir($live) || $gone) ? container($items, $live) : null;
  if (!$c) reply(['entries' => [], 'gone' => false]);
  [$crel, $inner] = $c;
  $seen = [];
  $entries = [];
  foreach (array_slice(snapkeys($items, $crel, $fs), 0, 50) as $s) {
    $sd = snappath($items, $crel, $s, $inner);
    if ($sd === null || is_link($sd) || !is_dir($sd)) continue;
    foreach (scandir($sd) ?: [] as $e) {
      if ($e == '.' || $e == '..' || isset($seen[$e])) continue;
      $seen[$e] = 1;
      if (file_exists("$live/$e") || is_link("$live/$e")) continue;
      $i = info("$sd/$e");
      if (!$i) continue;
      $entries[] = $i + ['name' => $e, 'snap' => $s, 'path' => "$sd/$e"];
    }
  }
  reply(['entries' => $entries, 'gone' => $gone]);
}

if (in_array($cmd, ['versions', 'download', 'restore'])) {
  $live = livepath($top, $_POST['path'] ?? '');
  if ($live === false) fail('Not a path on this pool');
  $c = container($items, $live);
  if (!$c) fail('Not inside a '.($fs == 'zfs' ? 'dataset' : 'subvolume'));
  [$crel, $inner] = $c;
  if ($inner === '') fail($fs == 'zfs' ? 'Use the Datasets tab for a whole dataset' : 'Use the Subvolumes tab for a whole subvolume');

  if ($cmd == 'versions') {
    $cur = info($live);
    $vers = [];
    foreach (snapkeys($items, $crel, $fs) as $s) {
      $sp = snappath($items, $crel, $s, $inner);
      $i = $sp === null ? null : info($sp);
      if (!$i) continue;
      $aw = $items[$crel]['away'][$s] ?? null;
      $i['snap'] = $s;
      $i['name'] = $aw['name'] ?? $s;
      $i['pool'] = $aw['pool'] ?? $pool;
      $i['path'] = $sp;
      $i['created'] = $aw['created'] ?? $items[$crel]['snaps'][$s]['taken'];
      $i['same'] = $cur && $i['type'] == $cur['type'] && $i['size'] === $cur['size'] && $i['mtime'] == $cur['mtime'];
      $vers[] = $i;
    }
    reply(['path' => $live, 'current' => $cur, 'versions' => $vers]);
  }

  $snap = $_POST['snap'] ?? '';
  $src = in_array($snap, snapkeys($items, $crel, $fs), true) ? snappath($items, $crel, $snap, $inner) : null;
  if ($src === null) fail('Unknown snapshot');
  $si = info($src);
  if (!$si) fail('Not in that snapshot');

  if ($cmd == 'download') {
    if ($si['type'] != 'f' || is_link($src)) fail('Only files can be downloaded');
    header('Content-Type: application/octet-stream');
    header('Content-Length: '.filesize($src));
    header('Content-Disposition: attachment; filename="'.str_replace(['"', "\r", "\n"], '', basename($live)).'"');
    readfile($src);
    exit;
  }

  // restore: mode=copy puts it next to the original; mode=replace overwrites
  // the original.
  $mode = $_POST['mode'] ?? '';
  $kind = $fs == 'zfs' ? 'dataset' : 'subvolume';
  if ($mode == 'copy') {
    $dest = next_to($live, $top, $si['type'] == 'd');
    if (file_exists($dest) || is_link($dest)) fail(basename($dest).' already exists');
  } elseif ($mode == 'replace') {
    if ($si['type'] == 'd') {
      if (file_exists($live) && !is_dir($live)) fail('A file is in the way');
      foreach ($items as $it) if ($it['mnt'] && strpos($it['mnt'], "$live/") === 0) fail("This folder holds another $kind; restore inside it instead");
    } elseif (is_dir($live) && !is_link($live)) fail('A folder is in the way');
  } else fail('Bad mode');

  // Checks passed: the work runs as an Unraid task.
  if (!TASK) task(['cmd' => 'restore', 'pool' => $pool, 'path' => $live, 'snap' => $snap, 'mode' => $mode, 'first' => empty($_POST['first']) ? '' : 1]);

  // first: a snapshot of how it is now, before anything is replaced. When
  // that fails, nothing is.
  if ($mode == 'replace' && !empty($_POST['first'])) {
    $name = 'manual_'.stamp();
    must($fs == 'zfs' ? ['zfs', 'snapshot', ($crel === '' ? $z : "$z/$crel")."@$name"]
      : ['btrfs', 'subvolume', 'snapshot', '-r', $items[$crel]['mnt'], snapdir($top, $crel)."/$name"]);
    out("Took snapshot $name of ".($crel === '' ? $pool : $crel)."\n");
  }
  out(($mode == 'copy' ? 'Copying' : 'Restoring')." $src\n");
  // Recreate missing folders above it as they were in the snapshot.
  $mnt = $items[$crel]['mnt'];
  $miss = [];
  for ($d = dirname($live); !file_exists($d) && strpos($d, "$mnt/") === 0; $d = dirname($d)) array_unshift($miss, $d);
  foreach ($miss as $d) {
    if (!@mkdir($d)) fail("Cannot create $d");
    like($d, snappath($items, $crel, $snap, substr($d, strlen($mnt))));
    out("Created folder $d\n");
  }
  // A copy is made in a new private folder (.<hex>, 0700) beside it, then
  // moved into place in one step. Only a folder that is still there is
  // synced in place instead.
  $inplace = $mode == 'replace' && $si['type'] == 'd' && (file_exists($live) || is_link($live));
  if (!$inplace) {
    $dir = stage_path(dirname($live));
    if (!@mkdir($dir, 0700)) fail('Cannot create a folder for the restored copy');
    $tmp = "$dir/item";
    register_shutdown_function(function() use ($dir, $tmp) { if (file_exists($tmp)) run(['rm', '-rf', $tmp]); @rmdir($dir); });
  }
  if ($mode == 'copy') {
    must(['cp', '-a', '-T', '--reflink=auto', $src, $tmp], true);
    if (file_exists($dest) || is_link($dest) || !@rename($tmp, $dest)) fail('Cannot move it into place at '.$dest);
    reply(['msg' => 'Restored as '.$dest]);
  }
  if ($inplace) {
    // Make the folder match the snapshot exactly.
    must(['rsync', '-aHAX', '--delete', '--info=progress2', '--no-inc-recursive', "$src/", "$live/"], true);
  } else {
    // A file, or a deleted folder: copied whole, then swapped in.
    must(['cp', '-a', '-T', '--reflink=auto', $src, $tmp], true);
    if (!@rename($tmp, $live)) fail('Cannot move it into place at '.$live);
  }
  reply(['msg' => "Restored $live from $snap"]);
}

if ($cmd == 'marks') {
  // Full path => kind, for the file browser.
  $marks = [];
  if ($fs == 'btrfs' && is_dir("$top/.snapshots")) $marks["$top/.snapshots"] = 'store';
  foreach ($items as $rel => $it) {
    if ($rel !== '' && $it['mnt']) $marks[$it['mnt']] = $fs == 'zfs' ? 'dataset' : 'subvolume';
    foreach ($it['snaps'] as $sn) if ($sn['path']) $marks[$sn['path']] = 'snapshot';
  }
  // Subvolumes/datasets with snapshots (where Restore and history apply),
  // with their snapshots, oldest first.
  $snaps = [];
  foreach ($items as $it) {
    if (!$it['snaps'] || !$it['mnt']) continue;
    foreach ($it['snaps'] as $n => $sn) if ($sn['path']) $snaps[$it['mnt']][] = ['name' => $n, 'path' => $sn['path'], 'used' => $sn['used'], 'created' => $sn['created'], 'taken' => $sn['taken']];
  }
  // btrfs copies on other pools of each subvolume here, for History,
  // Restore and Roll back: key ("<snapshot>@<pool>"), name, pool, created,
  // and here: this pool's name for the same snapshot, when it has one.
  shares($items, $pools, $pool, $fs, $top);
  $away = [];
  $here = fn($it, $a) => array_key_first(array_filter($it['snaps'], fn($sn) => ($sn['as'][$a['pool']] ?? null) === $a['name']));
  $keyed = fn($it) => array_values(array_map(fn($k, $a) => ['key' => (string)$k, 'name' => $a['name'], 'pool' => $a['pool'], 'created' => $a['created'], 'taken' => $a['created'], 'here' => $here($it, $a)], array_keys($it['away'] ?? []), $it['away'] ?? []));
  if ($fs == 'btrfs') foreach ($items as $it) if ($it['mnt'] && !empty($it['away'])) $away[$it['mnt']] = $keyed($it);
  $snapped = array_values(array_unique(array_merge(array_keys($snaps), array_keys($away))));
  // Read-only datasets, subvolumes and snapshots get a lock in the browser.
  $ro = [];
  foreach ($items as $it) {
    if (!empty($it['ro']) && $it['mnt']) $ro[] = $it['mnt'];
    foreach ($it['snaps'] as $sn) if (!empty($sn['ro']) && $sn['path']) $ro[] = $sn['path'];
  }
  // Received subvolumes/datasets with nothing writable at their place,
  // shown as ghost rows with Restore: where it would be => details.
  $recv = [];
  foreach ($items as $rel => $it) {
    if (empty($it['recv']) || (!$it['snaps'] && empty($it['away']))) continue;
    $at = $fs == 'zfs' ? ($it['mp'] ?? null) : "$top/$rel";
    if (!$at || $it['mnt']) continue;
    $from = [];
    $list = [];
    foreach ($it['snaps'] as $n => $sn) {
      foreach ($sn['peers'] ?? [] as $q) $from["$q/$rel"] = 1;
      $list[] = ['key' => (string)$n, 'name' => $n, 'pool' => $pool, 'created' => $sn['created'], 'taken' => $sn['taken']];
    }
    $recv[$at] = ['rel' => $rel, 'from' => array_keys($from), 'snaps' => array_merge($list, $keyed($it)), 'gone' => !$it['snaps']];
  }
  // Where each subvolume/dataset is => its name in the pool, for the
  // Action menu's Take snapshot and Replicate (received copies left out).
  $rels = [];
  foreach ($items as $rel => $it) if ($it['mnt'] && empty($it['recv']) && empty($it['store']) && $rel !== '.snapshots') $rels[$it['mnt']] = $rel;
  $targets = array_keys(array_filter($pools, fn($p, $n) => $p['fs'] == $fs && $n != $pool, ARRAY_FILTER_USE_BOTH));
  require_once dirname(__DIR__).'/remote.php';
  // Destructive mode adds Roll back / Fast forward to the Action menu; at
  // is the snapshot a btrfs subvolume was made from (newer = fast forward).
  $at = [];
  foreach ($items as $it) if ($it['mnt'] && isset($it['at'])) $at[$it['mnt']] = $it['at'];
  // zfs rollbacks' .prev datasets, by the live dataset they revert.
  $prevs = [];
  foreach ($items as $k => $it) if (isset($it['prev']) && !empty($items[$it['prev']]['mnt'])) $prevs[$items[$it['prev']]['mnt']][] = (string)$k;
  reply(['destructive' => settings()['destructive'], 'at' => (object)$at, 'prevs' => (object)$prevs, 'pool' => $pool, 'pools' => array_keys($pools), 'fs' => $fs, 'rels' => (object)$rels, 'targets' => $targets, 'remotes' => (object)remote_targets($fs), 'received' => (object)$recv, 'marks' => (object)($marks + $kinds), 'snapped' => $snapped, 'snaps' => (object)$snaps, 'away' => (object)$away, 'ro' => $ro]);
}
