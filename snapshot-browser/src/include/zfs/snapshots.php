<?php
// zfs: take, rename, delete and hold snapshots.

// The command that takes snapshot $snapshotName of all $relPaths at one moment.
function zfsSnapshotCommand($rootDataset, $relPaths, $snapshotName) { return ['zfs', 'snapshot', ...array_map(fn($relPath) => datasetName($rootDataset, $relPath)."@$snapshotName", $relPaths)]; }

function zfsRenameSnapshot($items, $rootDataset, $relPath, $snapshotName, $newName) { runOrFail(['zfs', 'rename', datasetName($rootDataset, $relPath)."@$snapshotName", datasetName($rootDataset, $relPath)."@$newName"]); }

// The command that deletes a snapshot; $snapshot is its entry in the listing.
function zfsDeleteCommand($rootDataset, $relPath, $snapshotName, $snapshot) { return ['zfs', 'destroy', datasetName($rootDataset, $relPath)."@$snapshotName"]; }

// Hold or release. Release removes every hold but the replication's, releasesent only those.
function zfsHold($items, $rootDataset, $relPath, $snapshotName, $command) {
  $dataset = datasetName($rootDataset, $relPath);
  if ($command == 'hold') runOrFail(['zfs', 'hold', HOLD_TAG, "$dataset@$snapshotName"]);
  else foreach ($items[$relPath]['snaps'][$snapshotName]['holds'] ?? [] as $tag)
    if ((zfsHoldTarget($tag) !== null) === ($command == 'releasesent')) runOrFail(['zfs', 'release', $tag, "$dataset@$snapshotName"]);
}

// List the holds on $snapshotNames: [snapshot, tag].
function zfsListSnapshotHolds($snapshotNames) {
  if (!$snapshotNames) return [];
  $holds = [];
  foreach (splitLines(runCommand(array_merge(['zfs', 'holds', '-H'], $snapshotNames))[1]) as $line) {
    [$snapshotName, $tag] = explode("\t", $line) + ['', ''];
    if (strpos($snapshotName, '@') !== false && $tag !== '') $holds[] = [$snapshotName, $tag];
  }
  return $holds;
}

// The target a replication hold is for, null for another tag.
function zfsHoldTarget($tag) { return preg_match('#^snapshot-browser:([^/]+/.+)$#', $tag, $match) ? $match[1] : null; }

// List the holds on the snapshots of $dataset and all in it.
function zfsListHolds($dataset) {
  $heldNames = [];
  foreach (splitLines(runCommand(['zfs', 'list', '-H', '-p', '-o', 'userrefs,name', '-t', 'snapshot', '-r', $dataset])[1]) as $line) {
    [$holdCount, $snapshotName] = explode("\t", $line, 2);
    if ((int)$holdCount > 0) $heldNames[] = $snapshotName;
  }
  return zfsListSnapshotHolds($heldNames);
}

// Release the replication holds in $dataset, all or only $server's ('.': pools here).
function zfsReleaseSent($dataset, $server = null) {
  foreach (zfsListHolds($dataset) as [$snapshotName, $tag]) {
    $target = zfsHoldTarget($tag);
    if ($target !== null && ($server === null || strpos($target, "$server/") === 0)) runCommand(['zfs', 'release', $tag, $snapshotName]);
  }
}

// Hold the newest snapshot shared with $target, then release the one before.
function zfsHoldBase($items, $pools, $pool, $relPath, $target) {
  $tag = "snapshot-browser:./$target";
  $snapshots = $items[$relPath]['snaps'] ?? [];
  $sharedNames = array_keys(array_filter($snapshots, fn($snapshot) => in_array($target, $snapshot['peers'] ?? [], true)));
  if (!$sharedNames) return;
  $baseName = (string)end($sharedNames);
  $dataset = datasetName($pools[$pool]['z'], $relPath);
  $isHeld = fn($snapshot) => in_array($tag, $snapshot['holds'] ?? [], true);
  if (!$isHeld($snapshots[$baseName])) runOrFail(['zfs', 'hold', $tag, "$dataset@$baseName"]);
  foreach ($snapshots as $snapshotName => $snapshot) if ((string)$snapshotName !== $baseName && $isHeld($snapshot)) runCommand(['zfs', 'release', $tag, "$dataset@$snapshotName"]);
}

// Release the bases that schedule $replication needed and none in $replications does.
function zfsReleaseBases($replication, $replications, $poolInfo) {
  ['pool' => $pool, 'rel' => $relPath, 'target' => $target] = $replication;
  if (parseRemoteTarget($target)) return;
  $rootDataset = $poolInfo['z'];
  foreach (zfsListHolds(datasetName($rootDataset, $relPath)) as [$snapshotName, $tag]) {
    if ($tag !== "snapshot-browser:./$target") continue;
    $itemPath = relativeName($rootDataset, explode('@', $snapshotName)[0]);
    $isStillNeeded = fn($replication) => $replication['target'] === $target && isReplicationOf($replication, $pool, $itemPath);
    if (!array_filter($replications, $isStillNeeded)) runCommand(['zfs', 'release', $tag, $snapshotName]);
  }
}
