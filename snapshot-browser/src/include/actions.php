<?php
// What the pages post to: cmd=... with pool=... or a path that is on one; replies JSON.
// Every name is checked against a fresh listing of the pool.
header('Content-Type: application/json');
require_once __DIR__.'/shared/core/lib.php';
require_once __DIR__.'/shared/core/checks.php';
require_once __DIR__.'/shared/core/settings.php';
require_once __DIR__.'/shared/files.php';
require_once __DIR__.'/zfs/datasets.php';
require_once __DIR__.'/zfs/rollback.php';
require_once __DIR__.'/btrfs/subvolumes.php';
require_once __DIR__.'/btrfs/rollback.php';
// What goes wrong is shown on the page, and ends a task.
set_exception_handler(fn($error) => failWithError($error->getMessage()));

// The function that does each command. The first three need no pool.
const ACTIONS = [
  'pageSettings'  => ['pools', 'settings', 'destructive', 'onmain'],
  'pageSchedules' => ['schedules', 'saveschedules', 'runschedule', 'runrepl', 'sanoid', 'sanoidconf', 'savesanoidconf', 'sanoidpreview'],
  'pageRemotes'   => ['remotes', 'saveremotes', 'testremote', 'remotetargets', 'remotebases', 'remoteinv', 'restoreremote'],
  'pageMarks'     => ['marks'],
  'pageFiles'     => ['history', 'versions', 'download', 'restore'],
  'pageList'      => ['list'],
  'pageDiff'      => ['diff'],
  'pageManage'    => ['create', 'rename', 'props', 'setprops', 'delete', 'deletefolder', 'quota', 'rewrite'],
  'pageSnapshots' => ['snapshot', 'snapshots', 'renamesnap', 'hold', 'release', 'releasesent', 'deletesnap', 'deletesnaps'],
  'pageImport'    => ['restorevol'],
  'pageRollback'  => ['rollback', 'revert', 'swap'],
  'pageReplicate' => ['replicate'],
  'pageConvert'   => ['convert'],
];
function findPageFunction($command) {
  foreach (ACTIONS as $page => $commands) if (in_array($command, $commands, true)) return $page;
  failWithError('Unknown command');
}

$pools = listPools();
$command = $_POST['cmd'] ?? '';
$page = findPageFunction($command);
if (in_array($page, ['pageSettings', 'pageSchedules', 'pageRemotes'], true)) $page(['cmd' => $command, 'pools' => $pools]);

// The file browser sends only a path; the pool tab sends its pool.
$pool = $_POST['pool'] ?? findPathPool($pools, $_POST['path'] ?? '');
if (!isset($pools[$pool])) {
  if ($command != 'marks') failWithError("$pool is not a btrfs or zfs pool");
  $marks = (object)listChildTypes($_POST['path'] ?? '');
  sendReply(['pool' => '', 'pools' => array_keys($pools), 'marks' => $marks, 'snapped' => [], 'snaps' => (object)[], 'ro' => []]);
}
['fs' => $fs, 'z' => $rootDataset] = $pools[$pool];
$rootPath = "/mnt/$pool";

$items = listPool($rootPath, $rootDataset, $fs, !in_array($command, ACTIONS['pageFiles'], true));
// Copies on other pools of what this one has. History (here) leaves them out.
if ($fs == 'btrfs' && empty($_POST['here'])) {
  foreach (btrfsListCopies($items, $pools, $pool) as $itemPath => $copies) $items[$itemPath]['away'] = $copies;
}

// What most commands work on: a subvolume or dataset, a snapshot of it, and a new name.
$relPath = $_POST['rel'] ?? '';
$snapshotName = $_POST['snap'] ?? '';
$newName = trim($_POST['name'] ?? '');
// Names are inside the pool, but /mnt/<pool>/x and <pool>/x are taken too.
if (in_array($command, ['create', 'rename'])) $newName = preg_replace('#^(mnt/)?'.preg_quote($pool, '#').'/#', '', trim($newName, '/'));
$dataset = datasetName($rootDataset, $relPath);                      // zfs dataset
$subvolPath = $relPath === '' ? $rootPath : "$rootPath/$relPath";  // btrfs path
// An orphan (btrfs) has snapshots here but no subvolume.
$isItem = isset($items[$relPath]) && empty($items[$relPath]['orphan']);
$isSnap = $snapshotName !== '' && isset($items[$relPath]['snaps'][$snapshotName]);
// The same snapshot on another pool: "<snapshot>@<pool>".
$poolCopy = $items[$relPath]['away'][$snapshotName] ?? null;

$page(['cmd' => $command, 'pools' => $pools, 'pool' => $pool, 'fs' => $fs, 'z' => $rootDataset, 'top' => $rootPath,
  'items' => $items, 'rel' => $relPath, 'snap' => $snapshotName, 'new' => $newName, 'ds' => $dataset,
  'path' => $subvolPath, 'isItem' => $isItem, 'isSnap' => $isSnap, 'aw' => $poolCopy]);
sendReply(['ok' => true]);
