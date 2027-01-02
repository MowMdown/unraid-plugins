<?php
// btrfs: take, rename, delete and hold snapshots, and the .snapshots folder they are in.

// The command that takes snapshot $snapshotName of $relPath.
function btrfsSnapshotCommand($rootPath, $relPath, $snapshotName, $isReadOnly = true) {
  return ['btrfs', 'subvolume', 'snapshot', ...($isReadOnly ? ['-r'] : []), $relPath === '' ? $rootPath : "$rootPath/$relPath", btrfsSnapshotFolder($rootPath, $relPath)."/$snapshotName"];
}

function btrfsRenameSnapshot($items, $rootDataset, $relPath, $snapshotName, $newName) {
  // The name is the hold, so another name would end it.
  if (btrfsIsHeld($snapshotName) && !btrfsIsHeld($newName)) failWithError('This snapshot is held: release it first');
  btrfsRenamePath($items[$relPath]['snaps'][$snapshotName]['path'], $newName);
}
function btrfsRenamePath($path, $newName) {
  if (!@rename($path, dirname($path)."/$newName")) failWithError('Rename failed');
}

// The command that deletes a snapshot; $snapshot is its entry in the listing.
function btrfsDeleteCommand($rootDataset, $relPath, $snapshotName, $snapshot) { return ['btrfs', 'subvolume', 'delete', $snapshot['path']]; }

// Hold or release a snapshot: btrfs has no holds, so its name says it.
function btrfsHold($items, $rootDataset, $relPath, $snapshotName, $command) {
  if ($command == 'releasesent') failWithError('Only zfs has holds for replication');
  if (btrfsIsHeld($snapshotName) === ($command == 'hold')) failWithError($command == 'hold' ? "$snapshotName is already held" : "$snapshotName is not held");
  $newName = $command == 'hold' ? btrfsHeldName($snapshotName) : btrfsReleasedName($snapshotName);
  if (isset($items[$relPath]['snaps'][$newName])) failWithError("$newName already exists");
  btrfsRenamePath($items[$relPath]['snaps'][$snapshotName]['path'], $newName);
}

// ---- The .snapshots folder ----

// Make .snapshots, as a subvolume so that snapshots of the top level leave it out.
function btrfsSnapshotRoot($rootPath) {
  if (!is_dir("$rootPath/.snapshots")) runOrFail(['btrfs', 'subvolume', 'create', "$rootPath/.snapshots"]);
  return "$rootPath/.snapshots";
}

// Make the folder .snapshots/<rel>, each part with the owner and mode of the live one.
function btrfsSnapshotFolder($rootPath, $relPath) {
  $folderPath = btrfsSnapshotRoot($rootPath);
  foreach ($relPath === '' ? ['.root'] : explode('/', $relPath) as $i => $part) {
    $folderPath .= "/$part";
    if (is_dir($folderPath)) continue;
    if (!@mkdir($folderPath, 0755)) failWithError("Cannot create $folderPath");
    $srcPath = $relPath === '' ? $rootPath : $rootPath.'/'.implode('/', array_slice(explode('/', $relPath), 0, $i + 1));
    copyPermissions($folderPath, $srcPath);
  }
  return $folderPath;
}

// Delete .snapshots/<rel> and the folders above it once they are empty.
function btrfsCleanFolders($rootPath, $relPath) {
  $folderPath = "$rootPath/.snapshots/$relPath";
  $noteName = '.snapshot-browser-from';
  if (array_diff(@scandir($folderPath) ?: [], ['.', '..']) == [2 => $noteName] && !file_exists("$rootPath/$relPath")) @unlink("$folderPath/$noteName");
  for (; $folderPath != "$rootPath/.snapshots" && is_dir($folderPath) && @rmdir($folderPath); $folderPath = dirname($folderPath));
}

// The name of a snapshot while held, after that, and without the hold or the base.
function btrfsHeldName($snapshotName) {
  return btrfsBaseName('hold_'.preg_replace('/^autosnap_(?='.STAMP.'_[a-z]+$)/', '', btrfsPlainName($snapshotName)), btrfsListBasePools($snapshotName));
}

function btrfsReleasedName($snapshotName) { return btrfsBaseName(btrfsPlainName($snapshotName), btrfsListBasePools($snapshotName)); }

function btrfsPlainName($snapshotName) {
  $snapshotName = btrfsUnbasedName($snapshotName);
  if (!btrfsIsHeld($snapshotName)) return $snapshotName;
  $plainName = substr($snapshotName, strlen('hold_'));
  return preg_match('/^'.STAMP.'_[a-z]+$/', $plainName) ? "autosnap_$plainName" : $plainName;
}

function btrfsIsHeld($snapshotName) { return (bool)preg_match('/^hold_[A-Za-z0-9_]/', $snapshotName); }

// The pools a name says it is the base for, the name without them, and with $pools.
function btrfsListBasePools($snapshotName) { return preg_match('/^(?:base|hold)_'.STAMP.'_[a-z]+_(.+)$/D', $snapshotName, $match) ? explode('+', $match[2]) : []; }

function btrfsUnbasedName($snapshotName) {
  if (!preg_match('/^(base|hold)_('.STAMP.'_[a-z]+)_.+$/D', $snapshotName, $match)) return $snapshotName;
  return ($match[1] == 'base' ? 'autosnap' : 'hold')."_$match[2]";
}

function btrfsBaseName($snapshotName, $pools) {
  $plainName = btrfsUnbasedName($snapshotName);
  return $pools ? preg_replace('/^autosnap_/', 'base_', $plainName).'_'.implode('+', $pools) : $plainName;
}

// Release the bases that schedule $replication needed and none in $replications does.
function btrfsReleaseBases($replication, $replications, $poolInfo) {
  $tag = baseTag('btrfs', $replication['target']);
  foreach (btrfsListSubvolumes("/mnt/$replication[pool]", ['-r'], false) as $path => $_) {
    if (!preg_match('#^\.snapshots/(.+)/([^/]+)$#', $path, $match) || !in_array($tag, btrfsListBasePools($match[2]), true)) continue;
    [, $relPath, $snapshotName] = $match;
    $isStillNeeded = fn($otherReplication) => baseTag('btrfs', $otherReplication['target']) === $tag && isReplicationOf($otherReplication, $replication['pool'], $relPath);
    if (!isReplicationOf($replication, $replication['pool'], $relPath) || array_filter($replications, $isStillNeeded)) continue;
    $snapshotFolder = "/mnt/$replication[pool]/.snapshots/$relPath";
    $newName = btrfsBaseName($snapshotName, array_values(array_diff(btrfsListBasePools($snapshotName), [$tag])));
    if (!file_exists("$snapshotFolder/$newName")) @rename("$snapshotFolder/$snapshotName", "$snapshotFolder/$newName");
  }
}
