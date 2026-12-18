<?php
// Backend for the pool Subvolumes tab and the file browser additions.
// POST cmd=... plus pool=... (or a path, which picks the pool); replies JSON.
// Every target is checked against a fresh listing of the pool first.
header('Content-Type: application/json');
require_once __DIR__.'/lib.php';

$pools = pools();
$cmd = $_POST['cmd'] ?? '';
if ($cmd == 'pools') {
  // Every btrfs/zfs mount, by name: pools and drives (Unassigned Devices
  // under disks/) together, as the table shows them.
  $ids = array_keys($pools);
  usort($ids, fn($a, $b) => strnatcasecmp(basename($a), basename($b)));
  reply(['pools' => $ids, 'settings' => settings()]);
}
if ($cmd == 'settings') {
  $set = ['hide_docker' => !empty($_POST['hide_docker']), 'hide' => array_values(array_filter(array_map('trim', explode("\n", $_POST['hide'] ?? '')), 'strlen'))] + settings();
  if (!save_settings($set)) fail('Cannot save settings');
  reply(['ok' => true, 'settings' => $set]);
}
if ($cmd == 'destructive') {
  // Destructive mode: Rollback shows on snapshots, and is allowed.
  $set = ['destructive' => !empty($_POST['on'])] + settings();
  if (!save_settings($set)) fail('Cannot save settings');
  reply(['ok' => true, 'destructive' => $set['destructive']]);
}
if ($cmd == 'schedules') {
  // The Schedules tab: policies and jobs, what can be scheduled on each
  // pool (not received copies or excluded ones), what snapmgr already
  // schedules, the exclusions and the end of the log.
  $set = settings();
  $can = [];
  foreach ($pools as $id => $p) {
    $rels = [];
    foreach (listing("/mnt/$id", $p['z'], $p['fs']) as $k => $it) {
      $k = (string)$k;
      if ($k === '.snapshots' || !empty($it['recv']) || hidden($k, $set)) continue;
      $rels[] = $k;
    }
    sort($rels, SORT_NATURAL | SORT_FLAG_CASE);
    $can[$id] = ['fs' => $p['fs'], 'rels' => $rels];
  }
  uksort($can, fn($a, $b) => strnatcasecmp(basename($a), basename($b)));
  $log = @file('/var/log/snapshot-browser-autosnap.log', FILE_IGNORE_NEW_LINES) ?: [];
  // Replication results (scripts/autorepl), and the one running now.
  $replstate = @json_decode(@file_get_contents('/var/run/snapshot-browser-autorepl.json'), true) ?: [];
  $running = '';
  if (($l = @fopen('/var/run/snapshot-browser-autorepl.lock', 'r')) && !flock($l, LOCK_SH | LOCK_NB)) $running = trim((string)@file_get_contents('/var/run/snapshot-browser-autorepl.running'));
  reply(schedules() + ['pools' => (object)$can, 'snapmgr' => array_keys(snapmgr_jobs($pools)),
    'defaults' => array_map('keep_counts', POLICIES), 'settings' => $set, 'log' => array_slice($log, -200),
    'replstate' => (object)$replstate, 'replrunning' => $running]);
}
if ($cmd == 'saveschedules') {
  try {
    save_schedules(json_decode($_POST['policies'] ?? '{}', true) ?: [], json_decode($_POST['jobs'] ?? '[]', true) ?: [], json_decode($_POST['repls'] ?? '[]', true) ?: []);
  } catch (RuntimeException $e) { fail($e->getMessage()); }
  reply(['ok' => true] + schedules());
}
if ($cmd == 'runschedule') {
  // Run now (or preview) one saved schedule; replies with what it did.
  $job = (string)($_POST['job'] ?? '');
  if (!preg_match('#^[A-Za-z0-9_.-]+(/[A-Za-z0-9_. -]+)*$#', $job)) fail('Bad schedule');
  if (file_exists(STOPPING)) fail('The array is stopping');
  $argv = [__DIR__.'/../scripts/autosnap', '--job', $job];
  if (!empty($_POST['dry'])) $argv[] = '--dry-run';
  [$rc, $out, $err] = run($argv);
  reply(['ok' => $rc == 0, 'out' => trim($out."\n".$err)]);
}
if ($cmd == 'runrepl') {
  // Preview a saved replication schedule (waits for the answer), or start
  // it now in the background: a send can take hours.
  $job = (string)($_POST['job'] ?? '');
  if (!preg_match('#^[A-Za-z0-9_.-]+(/[A-Za-z0-9_. -]+)*>[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)?$#', $job)) fail('Bad replication');
  if (file_exists(STOPPING)) fail('The array is stopping');
  $script = __DIR__.'/../scripts/autorepl';
  if (!empty($_POST['dry'])) {
    [$rc, $out, $err] = run([$script, '--job', $job, '--dry-run']);
    reply(['ok' => $rc == 0, 'out' => trim($out."\n".$err)]);
  }
  exec('setsid '.escapeshellarg($script).' --quiet --job '.escapeshellarg($job).' >/dev/null 2>&1 &');
  reply(['ok' => true]);
}
// The file browser sends only a path; the pool tab sends its pool.
$pool = $_POST['pool'] ?? pool_of($pools, $_POST['path'] ?? '');
$kinds = $cmd == 'marks' ? child_kinds($_POST['path'] ?? '') : [];
if ($cmd == 'marks' && !isset($pools[$pool])) reply(['pool' => '', 'pools' => array_keys($pools), 'marks' => (object)$kinds, 'snapped' => [], 'snaps' => (object)[], 'ro' => []]);
if (!isset($pools[$pool])) fail("$pool is not a btrfs or zfs pool");
['fs' => $fs, 'z' => $z] = $pools[$pool];
$top = "/mnt/$pool";

$items = listing($top, $z, $fs);
// Copies replicated to other pools. One gone from here with copies left
// only there shows like a received one, to restore from them.
foreach (away($items, $pools, $pool, $fs) as $r => $l) {
  if (!isset($items[$r])) $items[$r] = ['used' => null, 'snaps' => [], 'mnt' => null, 'ro' => false, 'orphan' => true, 'recv' => true, 'mp' => "$top/$r"];
  $items[$r]['away'] = $l;
}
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
      $i['created'] = ($aw ?? $items[$crel]['snaps'][$s])['created'];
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
    $dest = "$live.restore_".($items[$crel]['away'][$snap]['name'] ?? $snap);
    if (file_exists($dest)) fail(basename($dest).' already exists');
  } elseif ($mode == 'replace') {
    if ($si['type'] == 'd') {
      if (file_exists($live) && !is_dir($live)) fail('A file is in the way');
      foreach ($items as $it) if ($it['mnt'] && strpos($it['mnt'], "$live/") === 0) fail("This folder holds another $kind; restore inside it instead");
    } elseif (is_dir($live) && !is_link($live)) fail('A folder is in the way');
  } else fail('Bad mode');

  // Checks passed: the work runs as an Unraid task.
  if (!TASK) task(['cmd' => 'restore', 'pool' => $pool, 'path' => $live, 'snap' => $snap, 'mode' => $mode]);

  out(($mode == 'copy' ? 'Copying' : 'Restoring')." $src\n");
  // Recreate missing folders above it as they were in the snapshot.
  $mnt = $items[$crel]['mnt'];
  $miss = [];
  for ($d = dirname($live); !file_exists($d) && strpos($d, "$mnt/") === 0; $d = dirname($d)) array_unshift($miss, $d);
  foreach ($miss as $d) {
    if (!@mkdir($d)) fail("Cannot create $d");
    $st = @stat(snappath($items, $crel, $snap, substr($d, strlen($mnt))));
    if ($st) { chmod($d, $st['mode'] & 07777); chown($d, $st['uid']); chgrp($d, $st['gid']); }
    out("Created folder $d\n");
  }
  if ($mode == 'copy') {
    must(['cp', '-a', '--reflink=auto', $src, $dest], true);
    reply(['msg' => 'Restored as '.$dest]);
  }
  if ($si['type'] == 'd') {
    // Make the folder match the snapshot exactly.
    must(['rsync', '-aHAX', '--delete', '--info=progress2', '--no-inc-recursive', "$src/", "$live/"], true);
  } else {
    // Copy beside it, then swap in one step. The copy goes into a new private
    // folder, so nothing already in the share can stand in for it.
    $dir = dirname($live).'/.restoring-'.bin2hex(random_bytes(8));
    if (!@mkdir($dir, 0700)) fail('Cannot create a folder for the restored copy');
    $tmp = "$dir/file";
    register_shutdown_function(function() use ($dir, $tmp) { @unlink($tmp); @rmdir($dir); });
    must(['cp', '-a', '-T', '--reflink=auto', $src, $tmp], true);
    if (!@rename($tmp, $live)) fail('Replace failed');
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
  // Destructive mode adds Roll back / Fast forward to the Action menu; at
  // is the snapshot a btrfs subvolume was made from (newer = fast forward).
  $at = [];
  foreach ($items as $it) if ($it['mnt'] && isset($it['at'])) $at[$it['mnt']] = $it['at'];
  reply(['destructive' => settings()['destructive'], 'at' => (object)$at, 'pool' => $pool, 'pools' => array_keys($pools), 'fs' => $fs, 'rels' => (object)$rels, 'targets' => $targets, 'received' => (object)$recv, 'marks' => (object)($marks + $kinds), 'snapped' => $snapped, 'snaps' => (object)$snaps, 'away' => (object)$away, 'ro' => $ro]);
}
if ($cmd == 'list') {
  $targets = array_keys(array_filter($pools, fn($p, $n) => $p['fs'] == $fs && $n != $pool, ARRAY_FILTER_USE_BOTH));
  // btrfs .snapshots is a subvolume too; shown, but only to browse.
  $store = $fs == 'btrfs' && is_dir("$top/.snapshots") ? "$top/.snapshots" : null;
  $quota = $fs == 'btrfs' ? quota_state($top) : null;
  // Leave out what the settings hide; their snapshots go with them.
  $set = settings() + ['docker' => docker_dir($pool)];
  $hid = 0;
  foreach (array_keys($items) as $r) if (hidden((string)$r, $set)) { unset($items[$r]); $hid++; }
  shares($items, $pools, $pool, $fs, $top);
  reply(['fs' => $fs, 'hidden' => $hid, 'items' => $items, 'targets' => $targets, 'store' => $store, 'quota' => $quota, 'destructive' => $set['destructive']]);
}

$rel = $_POST['rel'] ?? '';
$snap = $_POST['snap'] ?? '';
$new = trim($_POST['name'] ?? '');
// Names are relative to the pool; also take "/mnt/<pool>/x", "/<pool>/x" or "<pool>/x".
if (in_array($cmd, ['create', 'rename'])) {
  $new = trim($new, '/');
  foreach (["mnt/$pool/", "$pool/"] as $pre) if (strpos($new, $pre) === 0) { $new = substr($new, strlen($pre)); break; }
}
$ds = $rel === '' ? $z : "$z/$rel";                 // zfs dataset
$path = $rel === '' ? $top : "$top/$rel";            // btrfs path
// An orphan (btrfs snapshots with no subvolume here) only has snapshots.
$isItem = isset($items[$rel]) && empty($items[$rel]['orphan']);
$isSnap = isset($items[$rel]) && $snap !== '' && isset($items[$rel]['snaps'][$snap]);
// held says why a name is taken: a subvolume, or a .snapshots folder.
function held($items, $n) {
  if (!isset($items[$n])) return null;
  return empty($items[$n]['orphan']) ? "$n already exists" : ".snapshots/$n already exists";
}
// tidy drops an orphan's .snapshots folder (and empty ones above it)
// once its last snapshot is gone.
function tidy($top, $items, $rel) {
  if (empty($items[$rel]['orphan'])) return;
  for ($d = "$top/.snapshots/$rel"; $d != "$top/.snapshots" && is_dir($d) && @rmdir($d); $d = dirname($d));
}

// A copy on another pool ("<snapshot>@<pool>", see away) to work from.
$aw = $items[$rel]['away'][$snap] ?? null;
switch ($cmd) {
case 'create':
  if (!valid_rel($new)) fail('Bad name');
  // A new subvolume may take an orphan's name: those snapshots become its own.
  if (isset($items[$new]) && empty($items[$new]['orphan'])) fail("$new already exists");
  if ($fs == 'zfs') must(['zfs', 'create', "$z/$new"]);
  else {
    if (file_exists("$top/$new")) fail("$top/$new already exists");
    if (!is_dir(dirname("$top/$new"))) fail('Parent folder does not exist');
    must(['btrfs', 'subvolume', 'create', "$top/$new"]);
  }
  break;

case 'rename':
  if (!$isItem || $rel === '') fail('Unknown item');
  if (!valid_rel($new)) fail('Bad name');
  if ($h = held($items, $new)) fail($h);
  if ($fs == 'zfs') must(['zfs', 'rename', $ds, "$z/$new"]);
  else {
    if (file_exists("$top/$new")) fail("$top/$new already exists");
    if (!@rename($path, "$top/$new")) fail('Rename failed');
    // Keep its snapshots with it.
    if (is_dir("$top/.snapshots/$rel")) {
      if (strpos($new, '/') !== false) snapdir($top, dirname($new));
      @rename("$top/.snapshots/$rel", "$top/.snapshots/$new");
    }
  }
  break;

case 'delete':
  if (!$isItem || $rel === '') fail('Unknown item');
  if ($fs == 'zfs') {
    // zfs snapshots belong to the dataset: destroying it would take them
    // too. Child datasets stop it as well.
    if ($items[$rel]['snaps']) fail("$rel contains snapshots: delete them first");
    foreach ($items as $k => $it) if (strpos((string)$k, "$rel/") === 0) fail("$rel contains $k: delete or move it first");
    must(['zfs', 'destroy', $ds]);
  } else {
    // btrfs snapshots in .snapshots/<rel> are subvolumes of their own and
    // stay (Restore brings the subvolume back from them). Only subvolumes
    // inside this one stop it: btrfs won't delete a subvolume holding them.
    $inside = [];
    foreach ($items as $k => $it) {
      if ($it['mnt'] && strpos((string)$k, "$rel/") === 0) $inside[] = $k;
      foreach ($it['snaps'] as $n => $sn) if (strpos($sn['path'], "$path/") === 0) $inside[] = ($k === '' ? $pool : $k)."@$n";
    }
    if ($inside) fail("$rel holds other subvolumes or snapshots (".implode(', ', $inside)."): move or delete them first.");
    must(['btrfs', 'subvolume', 'delete', $path]);
    // Drop its now-empty folder in .snapshots (and empty ones above it).
    for ($d = "$top/.snapshots/$rel"; $d != "$top/.snapshots" && is_dir($d) && @rmdir($d); $d = dirname($d));
  }
  break;

case 'snapshot':
case 'snapshots':
  // rel, or rels as JSON [rel, ...]: all get the same name and options.
  // recursive also takes everything nested inside (zfs child datasets,
  // btrfs nested subvolumes), except received copies, which a new
  // snapshot would stop taking incremental replication. zfs takes them
  // all in one atomic command; btrfs one by one (it has no recursive
  // snapshot). Failures are reported and the rest still go.
  $rels = $cmd == 'snapshot' ? [$rel] : json_decode($_POST['rels'] ?? '', true);
  if (!is_array($rels) || !$rels) fail('Nothing selected');
  $name = $new !== '' ? $new : 'manual_'.stamp();
  if (!valid_snap($name)) fail('Bad snapshot name');
  $ok = fn($r) => isset($items[$r]) && empty($items[$r]['recv']) && !($fs == 'btrfs' && $r == '.snapshots');
  $todo = [];
  $failed = [];
  foreach ($rels as $r) {
    $r = (string)$r;
    if (!$ok($r)) { $failed[] = ($r === '' ? $pool : $r).': '.(!empty($items[$r]['recv']) ? 'received copy, not snapshotted' : 'unknown item'); continue; }
    $todo[$r] = 1;
    if (!empty($_POST['recursive']))
      foreach ($items as $k => $_) if ($k !== '' && ($r === '' || strpos($k, "$r/") === 0) && $ok($k)) $todo[$k] = 1;
  }
  $names = [];
  foreach (array_keys($todo) as $r) {
    $r = (string)$r;
    $label = $r === '' ? $pool : $r;
    if (isset($items[$r]['snaps'][$name])) { $failed[] = "$label: $name already exists"; continue; }
    if ($fs == 'zfs') { $names[] = ($r === '' ? $z : "$z/$r")."@$name"; continue; }
    // The top level goes in .snapshots/.root; its snapshot skips nested subvolumes.
    $argv = ['btrfs', 'subvolume', 'snapshot'];
    if (!empty($_POST['readonly'])) $argv[] = '-r';
    array_push($argv, $r === '' ? $top : "$top/$r", snapdir($top, $r)."/$name");
    [$rc, , $err] = run($argv);
    if ($rc != 0) $failed[] = "$label: ".trim($err);
  }
  if ($names) {
    [$rc, , $err] = run(array_merge(['zfs', 'snapshot'], $names));
    if ($rc != 0) $failed[] = trim($err);
  }
  if ($cmd == 'snapshot' && $failed && count($todo) <= 1) fail(implode("\n", $failed));
  reply(['ok' => true, 'failed' => $failed, 'count' => count($todo) - count($failed)]);

case 'restorevol':
  // Make a writable copy of a received (or deleted) subvolume/dataset
  // from one of its snapshots, on this pool. The received snapshots are
  // left alone, so replication into them keeps working.
  if (empty($items[$rel]['recv'])) fail('Not a received '.($fs == 'zfs' ? 'dataset' : 'subvolume'));
  // From a copy on another pool it is received first, which can take a
  // while: that runs as a task.
  if (!$isSnap && !$aw) fail('Unknown snapshot');
  if ($fs == 'zfs') {
    $new = trim($new, '/');
    if (!valid_rel($new)) fail('Bad name');
    if ($h = held($items, $new)) fail($h);
    if (!$aw) {
      must(['zfs', 'clone', '-p', '-o', 'readonly=off', '-o', 'canmount=on', "$ds@$snap", "$z/$new"]);
      reply(['msg' => "Created $z/$new from $snap"]);
    }
    if (!TASK) task(['cmd' => 'restorevol', 'pool' => $pool, 'rel' => $rel, 'snap' => $snap, 'name' => $new]);
    out("Receiving {$aw['ds']}@{$aw['name']} from {$aw['pool']}...\n");
    if (strpos($new, '/') !== false) must(['zfs', 'create', '-p', "$z/".dirname($new)]);
    [$rc, $err] = pipe(['zfs', 'send', "{$aw['ds']}@{$aw['name']}"], ['zfs', 'recv', "$z/$new"]);
    if ($rc != 0) fail("Could not receive it: $err");
    reply(['msg' => "Created $z/$new from {$aw['name']} on {$aw['pool']}"]);
  }
  if (file_exists($path)) fail("$path already exists");
  if ($aw && !TASK) task(['cmd' => 'restorevol', 'pool' => $pool, 'rel' => $rel, 'snap' => $snap]);
  // Missing folders above it are made like snapdir does, from the snapshot's.
  $parts = explode('/', $rel);
  for ($i = 1, $d = $top; $i < count($parts); $i++) {
    $d .= '/'.$parts[$i - 1];
    if (!is_dir($d) && !@mkdir($d, 0755)) fail("Cannot create $d");
  }
  if ($aw) {
    $snap = pull($items, $pools, $pool, $fs, $top, $rel, $aw);
    $src = snapdir($top, $rel)."/$snap";
  } else $src = $items[$rel]['snaps'][$snap]['path'];
  must(['btrfs', 'subvolume', 'snapshot', $src, $path]);
  reply(['msg' => "Created $path from $snap".($aw ? " (copied back from {$aw['pool']})" : '')]);

case 'quota':
  // Turns on space accounting only (no limits); btrfs then rescans the pool.
  if ($fs != 'btrfs') fail('Only btrfs pools use quotas for sizes');
  must(['btrfs', 'quota', 'enable', $top]);
  break;

case 'renamesnap':
  if (!$isSnap) fail('Unknown snapshot');
  if (!valid_snap($new)) fail('Bad snapshot name');
  if (isset($items[$rel]['snaps'][$new])) fail("$new already exists");
  if ($fs == 'zfs') must(['zfs', 'rename', "$ds@$snap", "$ds@$new"]);
  else {
    $old = $items[$rel]['snaps'][$snap]['path'];
    if (!@rename($old, dirname($old)."/$new")) fail('Rename failed');
  }
  break;

case 'hold':
case 'release':
  // zfs only: a held snapshot can't be destroyed. Release removes every
  // hold on it, whoever put it there (the page names them first).
  if ($fs != 'zfs') fail('Only zfs snapshots can be held');
  if (!$isSnap) fail('Unknown snapshot');
  if ($cmd == 'hold') must(['zfs', 'hold', HOLD_TAG, "$ds@$snap"]);
  else foreach ($items[$rel]['snaps'][$snap]['holds'] ?? [] as $t) must(['zfs', 'release', $t, "$ds@$snap"]);
  break;

case 'rollback':
  // Destructive mode only. zfs: zfs rollback, which destroys the newer
  // snapshots (-r). btrfs: the subvolume is moved aside, a writable
  // snapshot of the snapshot takes its place, then the old one is deleted;
  // its snapshots, newer ones included, are kept. To a btrfs copy on
  // another pool: it is received here first (a task), then the same.
  if (!settings()['destructive']) fail('Turn on Destructive mode first');
  if (!$isItem || (!$isSnap && !$aw)) fail('Unknown snapshot');
  if ($aw && $fs == 'zfs') fail('zfs rolls back only to its own snapshots. Restore the copy on '.$aw['pool'].' as a new dataset instead.');
  if (!empty($items[$rel]['recv'])) fail('This is a received copy: use Restore instead');
  if (file_exists(STOPPING)) fail('The array is stopping');
  $label = $rel === '' ? $pool : $rel;
  $names = array_keys($items[$rel]['snaps']);
  $newer = array_slice($names, array_search($snap, $names, true) + 1);
  if ($fs == 'zfs') {
    $pinned = array_values(array_filter($newer, fn($s) => !empty($items[$rel]['snaps'][$s]['holds'])));
    if ($pinned) fail('Newer snapshots are held: '.implode(', ', $pinned).'. Release them first.');
    must(array_merge(['zfs', 'rollback'], $newer ? ['-r'] : [], ["$ds@$snap"]));
    reply(['msg' => "Rolled back $label to $snap".($newer ? ' and deleted '.count($newer).' newer snapshot'.(count($newer) > 1 ? 's' : '') : '')]);
  }
  if ($rel === '') fail('The top level of a btrfs pool cannot be rolled back');
  // Newer than the snapshot it was made from: a fast forward.
  $at = $items[$rel]['at'] ?? null;
  // (false, when one is not in the list, would compare as 0.)
  $to = array_search($snap, $names, true); $from = $at === null ? false : array_search($at, $names, true);
  $done = $to !== false && $from !== false && $to > $from ? 'Fast-forwarded' : 'Rolled back';
  $nested = array_values(array_filter(array_map('strval', array_keys($items)), fn($k) => strpos($k, "$rel/") === 0 && empty($items[$k]['orphan'])));
  if ($nested) fail("$label has nested subvolumes (".implode(', ', $nested)."): a rollback would lose them. Move them out first.");
  if ($aw) {
    if (!TASK) task(['cmd' => 'rollback', 'pool' => $pool, 'rel' => $rel, 'snap' => $snap]);
    $snap = pull($items, $pools, $pool, $fs, $top, $rel, $aw);
    $items[$rel]['snaps'][$snap] = ['path' => snapdir($top, $rel)."/$snap"];
    $done = 'Rolled back';
  }
  $old = dirname($path).'/.'.basename($path).'.rollback-'.stamp();
  if (!@rename($path, $old)) fail("Cannot move $path aside");
  [$rc, , $err] = run(['btrfs', 'subvolume', 'snapshot', $items[$rel]['snaps'][$snap]['path'], $path]);
  if ($rc != 0) { @rename($old, $path); fail('Rollback failed, nothing changed: '.trim($err)); }
  [$rc, , $err] = run(['btrfs', 'subvolume', 'delete', $old]);
  if ($rc != 0) reply(['msg' => "$done $label to $snap, but the old copy could not be deleted: $old (".trim($err).')']);
  reply(['msg' => "$done $label to $snap"]);

case 'deletesnap':
  if (!$isSnap) fail('Unknown snapshot');
  if (!empty($items[$rel]['snaps'][$snap]['holds'])) fail('This snapshot is held: release it first');
  if ($fs == 'zfs') must(['zfs', 'destroy', "$ds@$snap"]);
  else {
    must(['btrfs', 'subvolume', 'delete', $items[$rel]['snaps'][$snap]['path']]);
    if (count($items[$rel]['snaps']) == 1) tidy($top, $items, $rel);
  }
  break;

case 'deletesnaps':
  // Batch delete: list is JSON [{rel, snap}, ...]. Each one is checked
  // against the listing; failures are reported and the rest still go.
  $list = json_decode($_POST['list'] ?? '', true);
  if (!is_array($list) || !$list) fail('Nothing selected');
  $failed = [];
  foreach ($list as $x) {
    $r = (string)($x['rel'] ?? ''); $s = (string)($x['snap'] ?? '');
    $label = ($r === '' ? $pool : $r)." @ $s";
    if (!isset($items[$r]['snaps'][$s])) { $failed[] = "$label: unknown snapshot"; continue; }
    if (!empty($items[$r]['snaps'][$s]['holds'])) { $failed[] = "$label: held, release it first"; continue; }
    $argv = $fs == 'zfs' ? ['zfs', 'destroy', ($r === '' ? $z : "$z/$r")."@$s"] : ['btrfs', 'subvolume', 'delete', $items[$r]['snaps'][$s]['path']];
    [$rc, , $err] = run($argv);
    if ($rc != 0) $failed[] = "$label: ".trim($err);
    else unset($items[$r]['snaps'][$s]);
  }
  foreach ($items as $r => $it) if (!$it['snaps']) tidy($top, $items, $r);
  reply(['ok' => true, 'failed' => $failed]);

case 'replicate':
  if (!$isItem || $rel === '') fail('Pick a dataset or subvolume, not the pool root');
  if (file_exists(STOPPING)) fail('The array is stopping');
  if (!empty($items[$rel]['recv'])) fail('This is a received copy; replicate from where it came from');
  $target = $_POST['target'] ?? '';
  if (($pools[$target]['fs'] ?? '') != $fs || $target == $pool) fail("$target is not a $fs pool");
  // zfs works on dataset names, btrfs on paths under /mnt.
  $args = $fs == 'zfs' ? [$fs, $z, $rel, $pools[$target]['z']] : [$fs, $pool, $rel, $target];
  // An autosnap it takes is marked with the period of this pair's
  // replication schedule, daily when there is none.
  $every = 'daily';
  foreach (schedules()['repls'] as $r) if ($r['pool'] === $pool && $r['rel'] === $rel && $r['target'] === $target) $every = $r['every'];
  $args[] = SUFFIX[$every];
  if (!TASK) task(['cmd' => 'replicate', 'pool' => $pool, 'rel' => $rel, 'target' => $target]);
  must(array_merge([REPLICATE], $args), true);
  reply(['msg' => "Replicated $rel to $target"]);

default:
  fail('Unknown command');
}
reply(['ok' => true]);
