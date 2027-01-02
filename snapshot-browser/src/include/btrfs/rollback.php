<?php
// btrfs: roll back or forward to a snapshot, and make writable copies of one.

// Roll $relPath back or forward to $snapshotName, or to $poolCopy, a copy on another pool.
function btrfsRollback($items, $pools, $pool, $relPath, $snapshotName, $poolCopy) {
  $rootPath = "/mnt/$pool";
  $subvolPath = "$rootPath/$relPath";
  $item = $items[$relPath];
  if ($relPath === '') failWithError('The top level of a btrfs pool cannot be rolled back');
  if ($nestedSubvols = listChildren($items, $relPath)) failWithError("$relPath has nested subvolumes (".implode(', ', $nestedSubvols)."): a rollback would lose them. Move them out first.");
  $actionText = btrfsIsAhead($item, $snapshotName) ? 'Fast-forwarded' : 'Rolled back';
  if ($poolCopy) {
    // From another pool: receive it first.
    if (!TASK) startTask(['cmd' => 'rollback', 'pool' => $pool, 'rel' => $relPath, 'snap' => $snapshotName]);
    $snapshotName = btrfsReceiveCopy($items, $pools, $pool, 'btrfs', $rootPath, $relPath, $poolCopy);
    $srcPath = btrfsSnapshotFolder($rootPath, $relPath)."/$snapshotName";
  } else $srcPath = $item['snaps'][$snapshotName]['path'];
  // Save what is there now, but not before a fast forward.
  $isOldSaved = empty($_POST['forward']) || !btrfsIsAhead($item, $snapshotName);
  return trim("$actionText $relPath to $snapshotName. ".btrfsReplaceSubvolume($subvolPath, $srcPath, $isOldSaved ? btrfsSnapshotFolder($rootPath, $relPath) : null));
}

// Whether $snapshotName is newer than what is live now, after a rollback.
function btrfsIsAhead($item, $snapshotName) { return !empty($item['snaps'][$snapshotName]['ahead']); }

// Replace the subvolume at $subvolPath with a writable copy of $srcPath, and save the old one in $snapshotFolder.
// Returns what to add to the message.
function btrfsReplaceSubvolume($subvolPath, $srcPath, $snapshotFolder) {
  $tempPath = makeTempPath(dirname($subvolPath));
  $deleteSubvol = fn($path) => runCommand(['btrfs', 'subvolume', 'delete', $path]);
  [$exitCode, , $errorText] = runCommand(['btrfs', 'subvolume', 'snapshot', $srcPath, $tempPath]);
  if ($exitCode != 0) failWithError('Rollback failed, nothing changed: '.trim($errorText));
  $oldPath = dirname($subvolPath).'/.'.basename($subvolPath).'.rollback-'.timeStamp();
  if (!@rename($subvolPath, $oldPath)) {
    $deleteSubvol($tempPath);
    failWithError("Cannot move $subvolPath aside");
  }
  if (!@rename($tempPath, $subvolPath)) {
    $isMovedBack = @rename($oldPath, $subvolPath);
    $deleteSubvol($tempPath);
    failWithError('Rollback failed, '.($isMovedBack ? 'nothing changed' : "and the subvolume is still at $oldPath"));
  }
  $savedText = '';
  if ($snapshotFolder !== null) {
    $snapshotName = 'rollback_'.timeStamp();
    [$exitCode, , $errorText] = runCommand(['btrfs', 'subvolume', 'snapshot', '-r', $oldPath, "$snapshotFolder/$snapshotName"]);
    if ($exitCode != 0) return "The version before could not be saved as a snapshot, so it is still at $oldPath (".trim($errorText).')';
    $savedText = "The version before is saved as $snapshotName.";
  }
  [$exitCode, , $errorText] = $deleteSubvol($oldPath);
  return $exitCode == 0 ? $savedText : trim("$savedText The old copy could not be deleted: $oldPath (".trim($errorText).')');
}

// Make a writable copy of $srcPath at $targetPath. Returns why not, or null.
function btrfsCopySnapshot($srcPath, $targetPath) {
  if (file_exists($targetPath) || is_link($targetPath)) return basename($targetPath).' already exists';
  $tempPath = makeTempPath(dirname($targetPath));
  [$exitCode, , $errorText] = runCommand(['btrfs', 'subvolume', 'snapshot', $srcPath, $tempPath]);
  if ($exitCode != 0) return trim($errorText);
  if (@rename($tempPath, $targetPath)) return null;
  runCommand(['btrfs', 'subvolume', 'delete', $tempPath]);
  return 'Cannot move it into place at '.$targetPath;
}

// Import Subvolume: make a writable copy of a received or deleted one.
function btrfsImportSubvolume($items, $pools, $pool, $relPath, $snapshotName, $poolCopy) {
  $rootPath = "/mnt/$pool";
  $subvolPath = "$rootPath/$relPath";
  // An empty folder can be left in its place.
  if (is_dir($subvolPath) && !is_link($subvolPath)) @rmdir($subvolPath);
  if (file_exists($subvolPath)) failWithError("$subvolPath already exists");
  // Receiving can take a while, so that runs as a task.
  if ($poolCopy && !TASK) startTask(['cmd' => 'restorevol', 'pool' => $pool, 'rel' => $relPath, 'snap' => $snapshotName]);
  $isRemoteCopy = findSrcServer($items[$relPath]['from'] ?? '') !== null;
  makeParentFolders($rootPath, $relPath, $isRemoteCopy ? null : "$rootPath/.snapshots");
  if ($poolCopy) $snapshotName = btrfsReceiveCopy($items, $pools, $pool, 'btrfs', $rootPath, $relPath, $poolCopy);
  if ($errorText = btrfsCopySnapshot("$rootPath/.snapshots/$relPath/$snapshotName", $subvolPath)) failWithError($errorText);
  return "Created $subvolPath from $snapshotName".($poolCopy ? " (copied back from {$poolCopy['pool']})" : '');
}

// Make a writable subvolume $targetPath from snapshot $srcPath.
function btrfsMakeWritable($srcPath, $targetPath) { if ($errorText = btrfsCopySnapshot($srcPath, $targetPath)) failWithError($errorText); }

// Receive $poolCopy, a snapshot on another btrfs pool, into this pool. Returns its name here.
function btrfsReceiveCopy($items, $pools, $pool, $fs, $rootPath, $relPath, $poolCopy) {
  markSharedSnapshots($items, $pools, $pool, $fs, $rootPath);
  $snapshotFolder = btrfsSnapshotFolder($rootPath, $relPath);
  $copyName = $poolCopy['name'];
  $parentPath = null;
  $smallestGap = null;
  foreach ($items[$relPath]['snaps'] as $targetSnapshotName => $snapshot) {
    $srcSnapshotName = $snapshot['as'][$poolCopy['pool']] ?? null;
    if ($srcSnapshotName === null) continue;
    // This pool already has this snapshot, under another name.
    if ($srcSnapshotName === $copyName) { printToTask("Using $snapshotFolder/$targetSnapshotName, this pool's copy of $copyName\n"); return $targetSnapshotName; }
    // Compare by the source pool's dates: the ones here are when each copy arrived.
    $timeGap = abs(($items[$relPath]['away']["$srcSnapshotName@{$poolCopy['pool']}"]['created'] ?? $snapshot['taken']) - $poolCopy['created']);
    if ($smallestGap === null || $timeGap < $smallestGap) { $smallestGap = $timeGap; $parentPath = dirname($poolCopy['path'])."/$srcSnapshotName"; }
  }
  if (file_exists("$snapshotFolder/$copyName")) failWithError("This pool already has a different snapshot named $copyName");
  printToTask("Receiving $copyName from {$poolCopy['pool']}".($parentPath ? ' (changes since '.basename($parentPath).')' : ' (full copy)')."...\n");
  // scripts/clean-incomplete deletes a marked copy that never finished, but not while this lock is held.
  $lock = fopen('/var/run/snapshot-browser-recv.lock', 'c');
  if ($lock) flock($lock, LOCK_SH);
  $markPath = "$snapshotFolder/.$copyName.receiving";
  if (@file_put_contents($markPath, '') === false) failWithError("Cannot mark $snapshotFolder/$copyName as receiving");
  $sendCommand = ['btrfs', 'send', '-q', ...($parentPath ? ['-p', $parentPath] : []), $poolCopy['path']];
  [$exitCode, $errorText] = runPipe($sendCommand, ['btrfs', 'receive', $snapshotFolder]);
  if ($exitCode != 0) {
    if (file_exists("$snapshotFolder/$copyName")) runCommand(['btrfs', 'subvolume', 'delete', "$snapshotFolder/$copyName"]);
    @unlink($markPath);
    failWithError("Could not receive $copyName from {$poolCopy['pool']}: $errorText");
  }
  runOrFail(['btrfs', 'filesystem', 'sync', $snapshotFolder]); // see btrfsKeepCopy in scripts/common
  @unlink($markPath);
  printToTask("Received $snapshotFolder/$copyName\n");
  return $copyName;
}
