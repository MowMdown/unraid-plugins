<?php
// Snapshots: take, rename, hold, delete, roll back, and import received ones.

// ---- Holds ----

// A held snapshot isn't deleted until released. On btrfs its name says it (hold_, base_), on zfs a tag:
// snapshot-browser:manual, or :<server>/<pool> on a base, with ./<pool> for a pool here.
const HOLD_TAG = 'snapshot-browser:manual';

// What marks a base of $target: the pool in its name on btrfs, the tag of its hold on zfs.
function baseTag($fs, $target) {
  [$server, $pool] = parseRemoteTarget($target) ?? ['.', $target];
  return $fs == 'btrfs' ? basename($pool) : "snapshot-browser:$server/$pool";
}
function isBaseSnapshot($fs, $snapshotName, $snapshot, $tag) { return in_array($tag, $fs == 'btrfs' ? btrfsListBasePools($snapshotName) : $snapshot['holds'] ?? [], true); }

// Release the bases that no replication schedule needs any more.
function releaseBases($oldReplications, $newReplications, $pools) {
  foreach ($oldReplications as $replication) {
    $fs = $pools[$replication['pool']]['fs'] ?? null;
    if ($fs) callFilesystem($fs, 'ReleaseBases', $replication, $newReplications, $pools[$replication['pool']]);
  }
}
// Count the targets with a pool of this name, for btrfsMarkBase in scripts/common.
function countSameTargets($pool, $relPath, $target) {
  $sameTargets = [$target => 1];
  foreach (readSchedules()['repls'] as $replication)
    if (isReplicationOf($replication, $pool, $relPath) && baseTag('btrfs', $replication['target']) === baseTag('btrfs', $target)) $sameTargets[$replication['target']] = 1;
  return count($sameTargets);
}
// Say why a held snapshot can't be deleted.
function holdReason($tags) {
  $targets = array_filter(array_map('zfsHoldTarget', $tags));
  $targets = preg_replace('#^\./#', '', $targets);
  return $targets ? 'held as the last one sent to '.implode(', ', $targets).': release that first' : 'held: release it first';
}

// ---- What the pages ask ----

// Take, rename, hold, release and delete snapshots.
function pageSnapshots($request) {
  ['cmd' => $command, 'pool' => $pool, 'fs' => $fs, 'z' => $rootDataset, 'top' => $rootPath, 'items' => $items,
    'rel' => $relPath, 'snap' => $snapshotName, 'new' => $newName, 'isItem' => $isItem, 'isSnap' => $isSnap] = $request;
  switch ($command) {
  case 'snapshot':
  case 'snapshots':
    // One or more, and with recursive all inside them. What fails is reported, and the rest still go.
    $relPaths = $command == 'snapshot' ? [$relPath] : json_decode($_POST['rels'] ?? '', true);
    if (!is_array($relPaths) || !$relPaths) failWithError('Nothing selected');
    $name = $newName !== '' ? $newName : 'manual_'.timeStamp();
    if (!isValidSnapshot($name)) failWithError('Bad snapshot name');
    $isAllowed = fn($itemPath) => isset($items[$itemPath]) && empty($items[$itemPath]['recv']) && !isset($items[$itemPath]['prev']) && !($fs == 'btrfs' && $itemPath == '.snapshots');
    $pickedPaths = [];
    $failed = [];
    foreach ($relPaths as $itemPath) {
      $itemPath = (string)$itemPath;
      if (!$isAllowed($itemPath)) {
        if (isset($items[$itemPath]['prev'])) $reason = 'set aside by a rollback, not snapshotted';
        else $reason = empty($items[$itemPath]['recv']) ? 'unknown item' : 'received copy, not snapshotted';
        $failed[] = ($itemPath === '' ? $pool : $itemPath).": $reason";
        continue;
      }
      $pickedPaths[$itemPath] = 1;
      if (!empty($_POST['recursive']))
        foreach ($items as $childPath => $_) if ($childPath !== '' && ($itemPath === '' || strpos($childPath, "$itemPath/") === 0) && $isAllowed($childPath)) $pickedPaths[$childPath] = 1;
    }
    $unknownCount = count($failed);
    $zfsPaths = [];
    foreach (array_keys($pickedPaths) as $itemPath) {
      $itemPath = (string)$itemPath;
      $label = $itemPath === '' ? $pool : $itemPath;
      if (isset($items[$itemPath]['snaps'][$name])) { $failed[] = "$label: $name already exists"; continue; }
      if ($fs == 'zfs') { $zfsPaths[] = $itemPath; continue; }
      [$exitCode, , $errorText] = runCommand(btrfsSnapshotCommand($rootPath, $itemPath, $name, !empty($_POST['readonly'])));
      if ($exitCode != 0) $failed[] = "$label: ".trim($errorText);
    }
    if ($zfsPaths) {
      [$exitCode, , $errorText] = runCommand(zfsSnapshotCommand($rootDataset, $zfsPaths, $name));
      if ($exitCode != 0) $failed[] = trim($errorText);
    }
    if ($command == 'snapshot' && $failed && count($pickedPaths) <= 1) failWithError(implode("\n", $failed));
    sendReply(['ok' => true, 'failed' => $failed, 'count' => count($pickedPaths) - (count($failed) - $unknownCount)]);

  case 'renamesnap':
    if (!$isSnap) failWithError('Unknown snapshot');
    if (!isValidSnapshot($newName)) failWithError('Bad snapshot name');
    if (isset($items[$relPath]['snaps'][$newName])) failWithError("$newName already exists");
    callFilesystem($fs, 'RenameSnapshot', $items, $rootDataset, $relPath, $snapshotName, $newName);
    break;

  case 'hold':
  case 'release':
  case 'releasesent':
    if (!$isSnap) failWithError('Unknown snapshot');
    callFilesystem($fs, 'Hold', $items, $rootDataset, $relPath, $snapshotName, $command);
    break;

  case 'deletesnap':
    if (!$isSnap) failWithError('Unknown snapshot');
    if ($holds = $items[$relPath]['snaps'][$snapshotName]['holds'] ?? []) failWithError('This snapshot is '.holdReason($holds));
    runOrFail(callFilesystem($fs, 'DeleteCommand', $rootDataset, $relPath, $snapshotName, $items[$relPath]['snaps'][$snapshotName]));
    if ($fs == 'btrfs' && !$isItem && count($items[$relPath]['snaps']) == 1) btrfsCleanFolders($rootPath, $relPath);
    break;

  case 'deletesnaps':
    $list = json_decode($_POST['list'] ?? '', true);
    if (!is_array($list) || !$list) failWithError('Nothing selected');
    $failed = [];
    foreach ($list as $selected) {
      $itemPath = (string)($selected['rel'] ?? ''); $selectedName = (string)($selected['snap'] ?? '');
      $label = ($itemPath === '' ? $pool : $itemPath)." @ $selectedName";
      if (!isset($items[$itemPath]['snaps'][$selectedName])) { $failed[] = "$label: unknown snapshot"; continue; }
      if ($holds = $items[$itemPath]['snaps'][$selectedName]['holds'] ?? []) { $failed[] = "$label: ".holdReason($holds); continue; }
      [$exitCode, , $errorText] = runCommand(callFilesystem($fs, 'DeleteCommand', $rootDataset, $itemPath, $selectedName, $items[$itemPath]['snaps'][$selectedName]));
      if ($exitCode != 0) $failed[] = "$label: ".trim($errorText);
      else unset($items[$itemPath]['snaps'][$selectedName]);
    }
    foreach ($items as $itemPath => $item) if (!$item['snaps'] && !empty($item['orphan'])) btrfsCleanFolders($rootPath, $itemPath);
    sendReply(['ok' => true, 'failed' => $failed]);
  }
}

// Roll back or forward to a snapshot, revert that, and swap in a rewritten dataset.
function pageRollback($request) {
  ['cmd' => $command, 'pools' => $pools, 'pool' => $pool, 'fs' => $fs, 'z' => $rootDataset, 'items' => $items,
    'rel' => $relPath, 'snap' => $snapshotName, 'isItem' => $isItem, 'isSnap' => $isSnap, 'aw' => $poolCopy] = $request;
  if (!readSettings()['destructive']) failWithError('Turn on Destructive mode first');
  if (file_exists(STOPPING)) failWithError('The array is stopping');

  switch ($command) {
  case 'rollback':
    if (!$isItem || (!$isSnap && !$poolCopy)) failWithError('Unknown snapshot');
    $item = $items[$relPath];
    if (!empty($item['recv'])) failWithError('This is a received copy: use '.($fs == 'zfs' ? 'Clone Dataset' : 'Import Subvolume').' instead');
    if (isset($item['prev'])) failWithError('Revert it first');
    $label = $relPath === '' ? $pool : $relPath;
    if ($item['mnt']) warnPathUsed($item['mnt'], $label, ROLLBACK_RISK, $relPath !== '');
    sendReply(['msg' => callFilesystem($fs, 'Rollback', $items, $pools, $pool, $relPath, $snapshotName, $poolCopy)]);

  case 'swap':
    if ($fs != 'zfs') failWithError('Not a rewritten dataset');
    sendReply(['msg' => zfsSwap($items, $rootDataset, $relPath)]);

  case 'revert':
    if ($fs != 'zfs') failWithError('Not a dataset from before a rollback');
    sendReply(['msg' => zfsRevert($items, $rootDataset, $relPath)]);
  }
}

// Import Subvolume, Clone Dataset: make a writable copy of a received or deleted one.
function pageImport($request) {
  ['cmd' => $command, 'pools' => $pools, 'pool' => $pool, 'fs' => $fs, 'z' => $rootDataset, 'items' => $items,
    'rel' => $relPath, 'snap' => $snapshotName, 'new' => $newName, 'isSnap' => $isSnap, 'aw' => $poolCopy] = $request;
  switch ($command) {
  case 'restorevol':
    if (empty($items[$relPath]['recv'])) failWithError($fs == 'zfs' ? 'Not a received dataset' : 'Not a received or deleted subvolume');
    if (!$isSnap && !$poolCopy) failWithError('Unknown snapshot');
    sendReply(['msg' => $fs == 'zfs' ? zfsCloneDataset($items, $rootDataset, $relPath, $snapshotName, $newName) : btrfsImportSubvolume($items, $pools, $pool, $relPath, $snapshotName, $poolCopy)]);
  }
}
