<?php
// Backend for the pool Subvolumes tab and the file browser additions.
// POST cmd=... plus pool=... (or a path, which picks the pool); replies JSON.
// Every target is checked against a fresh listing of the pool first.
header('Content-Type: application/json');
require_once __DIR__.'/lib.php';
require_once __DIR__.'/checks.php';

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
if (in_array($cmd, ['schedules', 'saveschedules', 'runschedule', 'runrepl'])) require __DIR__.'/actions/schedules.php';
if (in_array($cmd, ['remotes', 'saveremotes', 'testremote', 'remotetargets', 'remotebases', 'remoteinv', 'restoreremote'])) require __DIR__.'/actions/remote.php';
// The file browser sends only a path; the pool tab sends its pool.
$pool = $_POST['pool'] ?? pool_of($pools, $_POST['path'] ?? '');
$kinds = $cmd == 'marks' ? child_kinds($_POST['path'] ?? '') : [];
if ($cmd == 'marks' && !isset($pools[$pool])) reply(['pool' => '', 'pools' => array_keys($pools), 'marks' => (object)$kinds, 'snapped' => [], 'snaps' => (object)[], 'ro' => []]);
if (!isset($pools[$pool])) fail("$pool is not a btrfs or zfs pool");
['fs' => $fs, 'z' => $z] = $pools[$pool];
$top = "/mnt/$pool";

$items = listing($top, $z, $fs, !in_array($cmd, ['history', 'versions', 'download', 'restore']));
// Copies replicated to other pools. One gone from here with copies left
// only there shows like a received one, to restore from them.
foreach (away($items, $pools, $pool, $fs) as $r => $l) {
  if (!isset($items[$r])) $items[$r] = ['used' => null, 'snaps' => [], 'mnt' => null, 'ro' => false, 'orphan' => true, 'recv' => true, 'mp' => "$top/$r"];
  $items[$r]['away'] = $l;
}
if (in_array($cmd, ['history', 'versions', 'download', 'restore', 'marks'])) require __DIR__.'/actions/browse.php';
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
  // Show folders: the plain folders right inside each one, to convert.
  $folders = [];
  if (!empty($_POST['folders'])) foreach ($items as $r => $it) {
    $r = (string)$r;
    if (!$it['mnt'] || !empty($it['recv']) || $r === '.snapshots') continue;
    $kinds = child_kinds($it['mnt']);
    foreach (scandir($it['mnt']) ?: [] as $e) {
      $k = $r === '' ? $e : "$r/$e";
      if ($e[0] == '.' || isset($items[$k]) || hidden($k, $set) || is_link($it['mnt']."/$e") || !is_dir($it['mnt']."/$e") || isset($kinds[$it['mnt']."/$e"])) continue;
      $folders[$r][] = $e;
    }
  }
  // Paired servers to replicate to (Remote tab).
  require_once __DIR__.'/remote.php';
  reply(['fs' => $fs, 'hidden' => $hid, 'remotes' => (object)remote_targets($fs), 'folders' => (object)$folders, 'items' => $items, 'targets' => $targets, 'store' => $store, 'quota' => $quota, 'destructive' => $set['destructive']]);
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
// A copy on another pool ("<snapshot>@<pool>", see away) to work from.
$aw = $items[$rel]['away'][$snap] ?? null;
if ($cmd == 'diff') require __DIR__.'/actions/diff.php';
$group = ['create' => 'subvol', 'rename' => 'subvol', 'delete' => 'subvol', 'quota' => 'subvol',
  'snapshot' => 'snapshot', 'snapshots' => 'snapshot', 'renamesnap' => 'snapshot', 'hold' => 'snapshot', 'release' => 'snapshot', 'releasesent' => 'snapshot', 'deletesnap' => 'snapshot', 'deletesnaps' => 'snapshot',
  'restorevol' => 'restore', 'rollback' => 'rollback', 'revert' => 'rollback', 'replicate' => 'replicate', 'convert' => 'convert'][$cmd] ?? null;
if (!$group) fail('Unknown command');
require __DIR__."/actions/$group.php";
reply(['ok' => true]);
