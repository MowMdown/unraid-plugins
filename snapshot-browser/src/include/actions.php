<?php
// Backend of the pages and the file browser additions. POST cmd=... plus
// pool=... (or a path, which picks the pool); replies JSON. Every target is
// checked against a fresh listing of the pool first.
header('Content-Type: application/json');
require_once __DIR__.'/lib.php';
require_once __DIR__.'/checks.php';
// Whatever goes wrong is said on the page, and ends the task window.
set_exception_handler(fn($e) => fail($e->getMessage()));

// Which file in actions/ does a command. Those of settings, schedules and
// remote need no pool; a file that returns goes on here.
const ACTIONS = [
  'settings'  => ['pools', 'settings', 'destructive', 'onmain'],
  'schedules' => ['schedules', 'saveschedules', 'runschedule', 'runrepl', 'sanoid', 'sanoidconf', 'savesanoidconf', 'sanoidpreview'],
  'remote'    => ['remotes', 'saveremotes', 'testremote', 'remotetargets', 'remotebases', 'remoteinv', 'restoreremote'],
  'marks'     => ['marks'],
  'browse'    => ['history', 'versions', 'download', 'restore'],
  'list'      => ['list'],
  'diff'      => ['diff'],
  'subvol'    => ['create', 'rename', 'props', 'setprops', 'delete', 'deletefolder', 'quota'],
  'snapshot'  => ['snapshot', 'snapshots', 'renamesnap', 'hold', 'release', 'releasesent', 'deletesnap', 'deletesnaps'],
  'restore'   => ['restorevol'],
  'rollback'  => ['rollback', 'revert', 'swap'],
  'replicate' => ['replicate'],
  'convert'   => ['convert'],
  'rewrite'   => ['rewrite'],
];
function action_file($cmd) {
  foreach (ACTIONS as $file => $cmds) if (in_array($cmd, $cmds, true)) return __DIR__."/actions/$file.php";
  fail('Unknown command');
}

$pools = pools();
$cmd = $_POST['cmd'] ?? '';
$file = action_file($cmd);
if (in_array(basename($file, '.php'), ['settings', 'schedules', 'remote'], true)) require $file;

// The file browser sends only a path; the pool tab sends its pool.
$pool = $_POST['pool'] ?? pool_of($pools, $_POST['path'] ?? '');
if (!isset($pools[$pool])) {
  if ($cmd != 'marks') fail("$pool is not a btrfs or zfs pool");
  $marks = (object)child_kinds($_POST['path'] ?? '');
  reply(['pool' => '', 'pools' => array_keys($pools), 'marks' => $marks, 'snapped' => [], 'snaps' => (object)[], 'ro' => []]);
}
['fs' => $fs, 'z' => $z] = $pools[$pool];
$top = "/mnt/$pool";

$items = listing($top, $z, $fs, !in_array($cmd, ACTIONS['browse'], true));
// Copies on other pools of what this one has. History (here) leaves them out.
if ($fs == 'btrfs' && empty($_POST['here'])) {
  foreach (away($items, $pools, $pool) as $r => $copies) $items[$r]['away'] = $copies;
}

// What most commands work on: rel (a subvolume or dataset), one of its
// snapshots, and a new name.
$rel = $_POST['rel'] ?? '';
$snap = $_POST['snap'] ?? '';
$new = trim($_POST['name'] ?? '');
// Names are relative to the pool; also take "/mnt/<pool>/x", "/<pool>/x" or "<pool>/x".
if (in_array($cmd, ['create', 'rename'])) $new = preg_replace('#^(mnt/)?'.preg_quote($pool, '#').'/#', '', trim($new, '/'));
$ds = zname($z, $rel);                      // zfs dataset
$path = $rel === '' ? $top : "$top/$rel";  // btrfs path
// An orphan (btrfs snapshots with no subvolume here) only has snapshots.
$isItem = isset($items[$rel]) && empty($items[$rel]['orphan']);
$isSnap = $snap !== '' && isset($items[$rel]['snaps'][$snap]);
// A copy on another pool ("<snapshot>@<pool>", see away) to work from.
$aw = $items[$rel]['away'][$snap] ?? null;

require $file;
reply(['ok' => true]);

// taken says why a name can't be used: a subvolume, or a .snapshots folder.
function taken($items, $n) {
  if (!isset($items[$n])) return null;
  return empty($items[$n]['orphan']) ? "$n already exists" : ".snapshots/$n already exists";
}
