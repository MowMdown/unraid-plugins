<?php
// Files: History and Restore, the marks in the file browser, and Diff.

// ---- History and Restore ----

// History, versions, download and restore of a file or folder.
function pageFiles($request) {
  ['cmd' => $command, 'pool' => $pool, 'fs' => $fs, 'z' => $rootDataset, 'top' => $rootPath,
    'items' => $items, 'snap' => $snapshotName, 'path' => $path] = $request;
  $livePath = findLivePath($rootPath, $_POST['path'] ?? '');
  if ($command == 'history') sendReply(listDeleted($livePath, $items, $pool));

  if ($livePath === false) failWithError('Not a path on this pool');
  $kind = $fs == 'zfs' ? 'dataset' : 'subvolume';
  // What it is in: its own subvolume or dataset first, then the ones around that.
  $innerPaths = findParentItems($items, $livePath) ?: failWithError("Not inside a $kind");
  $parentItem = array_key_first($innerPaths);
  // The item of the picked snapshot, as two can have snapshots of the same name.
  $snapshotItem = $_POST['rel'] ?? (string)$parentItem;
  $isCopy = ($_POST['mode'] ?? '') == 'copy';
  // A whole one can only be copied from when it was a folder.
  $isWholeCopy = $command == 'restore' && $isCopy && $snapshotItem !== (string)$parentItem;
  if ($innerPaths[$parentItem] === '' && !$isWholeCopy) failWithError('Use the '.ucfirst($kind)."s tab for a whole $kind");

  if ($command == 'versions') {
    $currentVersion = readFileInfo($livePath);
    // Not for a folder: its time doesn't show what changed deeper in it.
    $isSame = fn($other) => $currentVersion && $other['type'] != 'd'
      && $other['type'] == $currentVersion['type'] && $other['size'] === $currentVersion['size'] && $other['mtime'] == $currentVersion['mtime'];
    $versions = [];
    [$found, $isLate] = listFileVersions($items, $innerPaths, $livePath, $fs, $pool);
    foreach ($found as [$relPath, $foundSnapshotName, $foundPath, $nextPath]) {
      $path = snapshotPath($items, $relPath, $foundSnapshotName, substr($foundPath, strlen($items[$relPath]['mnt'])));
      $version = readFileInfo($path);
      $poolCopy = $items[$relPath]['away'][$foundSnapshotName] ?? null;
      $versions[] = $version + [
        'rel' => (string)$relPath,
        'snap' => $foundSnapshotName,
        'name' => $poolCopy['name'] ?? $foundSnapshotName,
        'pool' => $poolCopy['pool'] ?? $pool,
        'path' => $path,
        'created' => snapshotTakenTime($items, $relPath, $foundSnapshotName),
        'same' => $isSame($version),
        // Its name then, if another.
        'was' => $foundPath === $livePath ? '' : $foundPath,
        // Its name after this snapshot, if renamed.
        'next' => $nextPath ?? '',
      ];
    }
    $versions = nameSnapshotItems($versions, $parentItem, $pool);
    sendReply(['path' => $livePath, 'current' => $currentVersion, 'versions' => $versions, 'late' => $isLate]);
  }

  if (!isset($innerPaths[$snapshotItem])) failWithError('Unknown snapshot');
  $innerPath = $innerPaths[$snapshotItem];
  // Before a rename it is at its old path in the snapshot.
  if (($oldPath = $_POST['was'] ?? '') !== '') {
    $mountPath = $items[$snapshotItem]['mnt'];
    if (strpos($oldPath, "$mountPath/") !== 0 || preg_match('#/\.{0,2}(/|$)|\0#D', $oldPath)) failWithError('Bad path');
    $innerPath = substr($oldPath, strlen($mountPath));
  }
  $srcPath = in_array($snapshotName, listRestorableSnapshots($items, $snapshotItem), true) ? snapshotPath($items, $snapshotItem, $snapshotName, $innerPath) : null;
  if ($srcPath === null) failWithError('Unknown snapshot');
  $version = readFileInfo($srcPath) ?? failWithError('Not in that snapshot');
  $isFolder = $version['type'] == 'd';

  if ($command == 'download') {
    if ($version['type'] != 'f' || is_link($srcPath)) failWithError('Only files can be downloaded');
    header('Content-Type: application/octet-stream');
    header('Content-Length: '.filesize($srcPath));
    header('Content-Disposition: attachment; filename="'.str_replace(['"', "\r", "\n"], '', basename($srcPath)).'"');
    readfile($srcPath);
    exit;
  }

  // copy: next to the original; replace: in its place.
  if (!$isCopy && ($_POST['mode'] ?? '') != 'replace') failWithError('Bad mode');
  $targetPath = $isCopy ? restoredCopyPath($livePath, $rootPath, $isFolder) : $livePath;
  if ($isCopy && (file_exists($targetPath) || is_link($targetPath))) failWithError(basename($targetPath).' already exists');
  if (!$isCopy && $isFolder) {
    if (file_exists($livePath) && !is_dir($livePath)) failWithError('A file is in the way');
    foreach ($items as $item) if ($item['mnt'] && strpos($item['mnt'], "$livePath/") === 0) failWithError("This folder holds another $kind; restore inside it instead");
  }
  if (!$isCopy && !$isFolder && is_dir($livePath) && !is_link($livePath)) failWithError('A folder is in the way');

  $isSnapshotFirst = !empty($_POST['first']);
  if (!TASK) startTask(['cmd' => 'restore', 'pool' => $pool, 'path' => $livePath, 'rel' => $snapshotItem, 'snap' => $snapshotName, 'was' => $oldPath, 'mode' => $_POST['mode'], 'first' => $isSnapshotFirst ? 1 : '']);

  // A snapshot of how it is now, of its own item. When that fails, nothing is replaced.
  if ($isSnapshotFirst && !$isCopy) {
    $name = 'manual_'.timeStamp();
    runOrFail($fs == 'zfs' ? zfsSnapshotCommand($rootDataset, [$parentItem], $name) : btrfsSnapshotCommand($rootPath, $parentItem, $name));
    printToTask("Took snapshot $name of ".($parentItem === '' ? $pool : $parentItem)."\n");
  }
  printToTask(($isCopy ? 'Copying' : 'Restoring')." $srcPath\n");
  restoreParentFolders($livePath, $items[$parentItem]['mnt'], fn($levels) => snapshotPath($items, $snapshotItem, $snapshotName, dirname($innerPath, $levels)));

  if (!$isCopy && $isFolder && (file_exists($livePath) || is_link($livePath))) {
    // Make the folder exactly as it was.
    runOrFail(['rsync', '-aHAX', '--delete', '--info=progress2', '--no-inc-recursive', "$srcPath/", "$livePath/"], true);
  } else restoreCopy($srcPath, $targetPath, !$isCopy);
  sendReply(['msg' => $isCopy ? "Restored as $targetPath" : "Restored $livePath from $snapshotName"]);
}

// List what the newest 50 snapshots of each item around a folder have that it lost, or all when it is gone itself.
// What was only renamed is left out.
function listDeleted($livePath, $items, $pool) {
  $isDeleted = $livePath !== false && !file_exists($livePath);
  $innerPaths = $livePath !== false && (is_dir($livePath) || $isDeleted) ? findParentItems($items, $livePath) : [];
  if (!$innerPaths) return ['entries' => [], 'gone' => false];
  $seenNames = ['.' => 1, '..' => 1];
  $entries = [];
  // The next newer version of that folder, by item and pool.
  $newerFolders = $isDeleted ? [] : [array_key_first($innerPaths) => [$pool => $livePath]];
  $laterFolders = []; // that folder for each entry
  foreach (listHistorySnapshots($items, $innerPaths, 50) as [$relPath, $snapshotName]) {
    $folderPath = snapshotPath($items, $relPath, $snapshotName, $innerPaths[$relPath]);
    if ($folderPath === null || is_link($folderPath) || !is_dir($folderPath)) continue;
    $snapshotPool = $items[$relPath]['away'][$snapshotName]['pool'] ?? $pool;
    foreach (scandir($folderPath) ?: [] as $name) {
      if (isset($seenNames[$name])) continue;
      $seenNames[$name] = 1;
      if (file_exists("$livePath/$name") || is_link("$livePath/$name")) continue;
      if (!$version = readFileInfo("$folderPath/$name")) continue;
      $entries[] = $version + ['name' => $name, 'rel' => (string)$relPath, 'snap' => $snapshotName, 'path' => "$folderPath/$name"];
      $laterFolders[] = $newerFolders[$relPath][$snapshotPool] ?? null;
    }
    $newerFolders[$relPath][$snapshotPool] = $folderPath;
  }
  if (!$isDeleted) $entries = removeRenamedEntries($entries, $laterFolders, $livePath);
  return ['entries' => nameSnapshotItems($entries, array_key_first($innerPaths), $pool), 'gone' => $isDeleted];
}

// Make the missing folders above $path as they were in the snapshot.
function restoreParentFolders($path, $mountPath, $snapshotFolderAt) {
  $missing = [];
  for ($folderPath = dirname($path); !file_exists($folderPath) && strpos($folderPath, "$mountPath/") === 0; $folderPath = dirname($folderPath)) array_unshift($missing, $folderPath);
  foreach ($missing as $i => $folderPath) {
    if (!@mkdir($folderPath)) failWithError("Cannot create $folderPath");
    copyPermissions($folderPath, $snapshotFolderAt(count($missing) - $i));
    printToTask("Created folder $folderPath\n");
  }
}

// Copy $srcPath to a hidden folder beside $targetPath, then move it into place.
function restoreCopy($srcPath, $targetPath, $isReplacing) {
  $folderPath = makeTempPath(dirname($targetPath));
  if (!@mkdir($folderPath, 0700)) failWithError('Cannot create a folder for the restored copy');
  $tempPath = "$folderPath/item";
  register_shutdown_function(function() use ($folderPath, $tempPath) {
    if (file_exists($tempPath)) runCommand(['rm', '-rf', $tempPath]);
    @rmdir($folderPath);
  });
  runOrFail(['cp', '-a', '-T', '--reflink=auto', $srcPath, $tempPath], true);
  $isTaken = !$isReplacing && (file_exists($targetPath) || is_link($targetPath));
  if ($isTaken || !@rename($tempPath, $targetPath)) failWithError("Cannot move it into place at $targetPath");
}

// ---- Snapshots a file can be in ----

// List the snapshots that can hold a path ($innerPaths, from findParentItems), newest first: [rel, snapshot].
// $maxCount of each item. A folder from before it was an item of its own is in those of the item around it.
function listHistorySnapshots($items, $innerPaths, $maxCount = null) {
  $snapshots = [];
  $childPath = null;
  foreach (array_keys($innerPaths) as $relPath) {
    $names = $childPath === null ? listRestorableSnapshots($items, $relPath) : listSnapshotsBeforeChild($items, $relPath, $childPath);
    foreach (array_slice($names, 0, $maxCount) as $snapshotName) $snapshots[] = [$relPath, $snapshotName];
    $childPath = $items[$relPath]['mnt'];
  }
  usort($snapshots, fn($a, $b) => snapshotTakenTime($items, ...$b) <=> snapshotTakenTime($items, ...$a));
  return $snapshots;
}

// When a snapshot, here or on another pool, was taken.
function snapshotTakenTime($items, $relPath, $snapshotName) {
  return $items[$relPath]['snaps'][$snapshotName]['taken'] ?? $items[$relPath]['away'][$snapshotName]['created'];
}

// List the snapshots of an item from when the one at $childPath was still a folder in it, newest first.
// Later ones have an empty folder there, or none.
function listSnapshotsBeforeChild($items, $relPath, $childPath) {
  $innerPath = substr($childPath, strlen($items[$relPath]['mnt']));
  // Whether anything is in that folder, null when it isn't there.
  $isFilled = function($snapshotName) use ($items, $relPath, $innerPath) {
    $folderPath = snapshotPath($items, $relPath, $snapshotName, $innerPath);
    return $folderPath !== null && is_dir($folderPath) && !is_link($folderPath) ? (new FilesystemIterator($folderPath))->valid() : null;
  };
  // Reading a snapshot can mean mounting it. So of those taken since the child was made, only look up to
  // the first with the empty folder: it can be made some time before it takes the folder's place.
  $childTime = (int)runCommand(['stat', '-c', '%W', $childPath])[1] ?: PHP_INT_MAX;
  $names = $laterNames = [];
  foreach (listRestorableSnapshots($items, $relPath) as $snapshotName) {
    if (snapshotTakenTime($items, $relPath, $snapshotName) > $childTime) array_unshift($laterNames, $snapshotName);
    else $names[] = $snapshotName;
  }
  foreach ($laterNames as $snapshotName) {
    if ($isFilled($snapshotName) === false) break;
    array_unshift($names, $snapshotName);
  }
  // All from the newest that has it on, as it may have had another name before.
  while ($names && !$isFilled($names[0])) array_shift($names);
  return $names;
}

// Add to each row the name of the item its snapshot is of ('of'), '' when all are of $parentItem.
function nameSnapshotItems($rows, $parentItem, $pool) {
  $otherRows = array_filter($rows, fn($row) => $row['rel'] !== (string)$parentItem);
  return array_map(fn($row) => $row + ['of' => $otherRows ? basename($row['rel'] === '' ? $pool : $row['rel']) : ''], $rows);
}

// ---- Older names of a file ----

// The most seconds to spend looking for older names.
const RENAME_SECS = 10;

// Follow a file back through its snapshots, also under older names: [[rel, snapshot, path, next path]...],
// as live paths, and whether time ran out. An older name is only looked up where $livePath is missing.
function listFileVersions($items, $innerPaths, $livePath, $fs, $pool) {
  $found = [];
  $endTime = microtime(true) + RENAME_SECS;
  $isLate = false;
  $currentPath = $livePath; // its path in the snapshot gone through last, a newer one
  // Where it was last found, by item and pool: inodes differ between them.
  $newerPaths = readFileInfo($livePath) ? [array_key_first($innerPaths) => [$pool => $livePath]] : [];
  $innerPathOf = fn($relPath, $path) => strpos($path, $items[$relPath]['mnt'].'/') === 0 ? substr($path, strlen($items[$relPath]['mnt'])) : null;
  $findInSnapshot = fn($relPath, $snapshotName, $livePath) => ($innerPath = $innerPathOf($relPath, $livePath)) !== null
    && ($path = snapshotPath($items, $relPath, $snapshotName, $innerPath)) !== null && readFileInfo($path) ? $path : null;
  foreach (listHistorySnapshots($items, $innerPaths) as [$relPath, $snapshotName]) {
    $snapshotPool = $items[$relPath]['away'][$snapshotName]['pool'] ?? $pool;
    $nextPath = null;
    $newerPath = $newerPaths[$relPath][$snapshotPool] ?? null;
    if (!$findInSnapshot($relPath, $snapshotName, $currentPath) && $newerPath !== null && ($innerPath = $innerPathOf($relPath, $currentPath)) !== null) {
      $snapshotRoot = snapshotPath($items, $relPath, $snapshotName, '');
      $secondsLeft = $endTime - microtime(true);
      if ($secondsLeft <= 0) $oldPath = false;
      elseif ($fs == 'btrfs') $oldPath = btrfsFindOldName($newerPath, $snapshotRoot);
      else $oldPath = zfsFindOldName($newerPath, $innerPath, $snapshotRoot, $items[$relPath]['snaps'][$snapshotName]['created'], $secondsLeft);
      if ($oldPath === false) $isLate = true;
      if ($oldPath) $oldPath = $items[$relPath]['mnt'].$oldPath;
      // It was made after this snapshot.
      if (!$oldPath || !$findInSnapshot($relPath, $snapshotName, $oldPath)) [$currentPath, $newerPaths] = [$livePath, []];
      else [$nextPath, $currentPath] = [$currentPath, $oldPath];
    }
    if ($path = $findInSnapshot($relPath, $snapshotName, $currentPath)) $newerPaths[$relPath][$snapshotPool] = $path;
    foreach (array_unique([$livePath, $currentPath]) as $path) {
      if ($findInSnapshot($relPath, $snapshotName, $path)) $found[] = [$relPath, $snapshotName, $path, $path === $currentPath ? $nextPath : null];
    }
  }
  return [$found, $isLate];
}

// Whether two paths are the same file: same inode, made at the same time.
function isSameFile($firstPath, $secondPath) {
  $files = explode("\n", runCommand(['stat', '-c', '%i %w', $firstPath, $secondPath])[1]);
  return count($files) == 3 && $files[0] === $files[1];
}

// Leave out the entries that are still in folder $livePath under another name.
// $laterFolders: the next newer version of the folder each is in.
function removeRenamedEntries($entries, $laterFolders, $livePath) {
  $readFolders = [];
  $readFolder = function($folderPath) use (&$readFolders) { return $readFolders[$folderPath] ??= listFolderFiles($folderPath); };
  $renamed = [];
  foreach ($entries as $i => $entry) {
    if ($laterFolders[$i] === null) continue;
    [$oldFiles] = $readFolder(dirname($entry['path']));
    $fileId = $oldFiles[$entry['name']] ?? null;
    if ($fileId === null) continue;
    foreach ($readFolder($laterFolders[$i])[1][$fileId] ?? [] as $name) {
      // A hard link that was there already.
      if (($oldFiles[$name] ?? null) === $fileId) continue;
      // Newest first, so the newer name is already known.
      if (isset($renamed[$name]) || readFileInfo("$livePath/$name")) $renamed[$entry['name']] = true;
    }
  }
  return array_values(array_filter($entries, fn($entry) => !isset($renamed[$entry['name']])));
}

// Read a folder: [name => file, file => names], a file being its inode and birth time.
function listFolderFiles($folderPath) {
  $statCommand = ['stat', '--printf', '%d\n%i %w\n%n\0'];
  $output = runCommand(['find', $folderPath, '-mindepth', '1', '-maxdepth', '1', '-exec', ...$statCommand, '{}', '+'])[1];
  $deviceId = (string)@stat($folderPath)['dev'];
  $files = $names = [];
  foreach (explode("\0", $output, -1) as $line) {
    [$fileDevice, $fileId, $path] = explode("\n", $line, 3);
    if ($fileDevice !== $deviceId) continue;
    $name = substr($path, strrpos($path, '/') + 1);
    $files[$name] = $fileId;
    $names[$fileId][] = $name;
  }
  return [$files, $names];
}

// ---- Marks ----

// The marks in the file browser, and what its Action menu offers.
function pageMarks($request) {
  ['pools' => $pools, 'pool' => $pool, 'fs' => $fs, 'top' => $rootPath,
    'items' => $items, 'rel' => $relPath] = $request;
  markSharedSnapshots($items, $pools, $pool, $fs, $rootPath);

  $marks = [];    // full path => kind
  $snapshotsByMount = [];    // mount => its snapshots, oldest first (Restore and History apply)
  $copiesByMount = [];     // mount => btrfs copies on other pools
  $readOnlyPaths = [];       // read-only paths, shown with a lock
  $relPathsByMount = [];     // mount => name in the pool, for Take snapshot and Replicate
  $setAsideByMount = [];     // mount => what a zfs rollback set aside, for Revert
  $receivedByPlace = []; // where one with only snapshots here would be => its ghost row

  if ($fs == 'btrfs' && is_dir("$rootPath/.snapshots")) $marks["$rootPath/.snapshots"] = 'store';
  foreach ($items as $relPath => $item) {
    $mountPath = $item['mnt'];
    foreach ($item['snaps'] as $snapshotName => $snapshot) {
      if (!$snapshot['path']) continue;
      $marks[$snapshot['path']] = 'snapshot';
      if (!empty($snapshot['ro'])) $readOnlyPaths[] = $snapshot['path'];
      if (!$mountPath) continue;
      $snapshotsByMount[$mountPath][] = ['name' => $snapshotName, 'path' => $snapshot['path'], 'used' => $snapshot['used'], 'created' => $snapshot['created'],
        'taken' => $snapshot['taken'], 'ahead' => !empty($snapshot['ahead'])];
    }
    if (!$mountPath) {
      // One fetched from a remote server shows where it came from, unless that is live.
      $fetchedName = $item['fetched'] ?? null;
      if ($fetchedName !== null) $placePath = isset($items[$fetchedName]) ? null : "$rootPath/$fetchedName";
      else $placePath = $fs == 'zfs' ? $item['mp'] ?? null : "$rootPath/$relPath";
      if ($placePath && !empty($item['recv']) && $item['snaps']) $receivedByPlace[$placePath] = snapshotsOnlyItem($relPath, $item, $pool, $placePath);
      continue;
    }
    if ($relPath !== '') $marks[$mountPath] = $fs == 'zfs' ? 'dataset' : 'subvolume';
    if (!empty($item['ro'])) $readOnlyPaths[] = $mountPath;
    if (!empty($item['away'])) $copiesByMount[$mountPath] = listPoolCopies($item);
    if (empty($item['recv']) && $relPath !== '.snapshots') $relPathsByMount[$mountPath] = $relPath;
  }
  foreach ($items as $relPath => $item) {
    $livePath = isset($item['prev']) ? $items[$item['prev']]['mnt'] ?? null : null;
    if ($livePath) $setAsideByMount[$livePath] ??= (string)$relPath;
  }

  sendReply([
    'pool' => $pool,
    'pools' => array_keys($pools),
    'fs' => $fs,
    'marks' => (object)($marks + listChildTypes($_POST['path'] ?? '')),
    'snapped' => array_keys($snapshotsByMount + $copiesByMount),
    'snaps' => (object)$snapshotsByMount,
    'away' => (object)$copiesByMount,
    'ro' => $readOnlyPaths,
    'rels' => (object)$relPathsByMount,
    'received' => (object)$receivedByPlace,
    'prev' => (object)$setAsideByMount,
    'destructive' => readSettings()['destructive'],
    'targets' => listLocalTargets($pools, $pool),
    'remotes' => (object)listRemoteTargets($fs),
  ]);
}

// List the copies on other pools, with the name of the same snapshot here.
function listPoolCopies($item) {
  $list = [];
  foreach ($item['away'] ?? [] as $key => $poolCopy) {
    $sameSnapshots = array_filter($item['snaps'], fn($snapshot) => ($snapshot['as'][$poolCopy['pool']] ?? null) === $poolCopy['name']);
    $list[] = ['key' => (string)$key, 'name' => $poolCopy['name'], 'pool' => $poolCopy['pool'], 'created' => $poolCopy['created'],
      'taken' => $poolCopy['created'], 'here' => array_key_first($sameSnapshots)];
  }
  return $list;
}
// One with only snapshots here, shown in the closest folder above its place that exists.
function snapshotsOnlyItem($relPath, $item, $pool, $placePath) {
  $folderPath = dirname($placePath);
  while (!is_dir($folderPath)) $folderPath = dirname($folderPath);
  $list = [];
  foreach ($item['snaps'] as $snapshotName => $snapshot)
    $list[] = ['key' => (string)$snapshotName, 'name' => $snapshotName, 'pool' => $pool, 'created' => $snapshot['created'], 'taken' => $snapshot['taken']];
  return ['rel' => $relPath, 'fetched' => $item['fetched'] ?? null, 'in' => $folderPath, 'snaps' => array_merge($list, listPoolCopies($item))];
}

// ---- Diff ----

// Diff: what changed between two snapshots, or since one (to = '').
function pageDiff($request) {
  ['fs' => $fs, 'items' => $items, 'rel' => $relPath, 'ds' => $dataset] = $request;
  $relPath = (string)($_POST['rel'] ?? '');
  $oldSnapshotName = (string)($_POST['from'] ?? '');
  $newSnapshotName = (string)($_POST['to'] ?? '');
  if (!isset($items[$relPath])) failWithError('No such '.($fs == 'zfs' ? 'dataset' : 'subvolume'));
  $snapshots = $items[$relPath]['snaps'];
  $livePath = $items[$relPath]['mnt'];
  if (!isset($snapshots[$oldSnapshotName]) || ($newSnapshotName !== '' && !isset($snapshots[$newSnapshotName]))) failWithError('Unknown snapshot');
  if ($oldSnapshotName === $newSnapshotName) failWithError('Pick two different snapshots');
  $oldPath = $snapshots[$oldSnapshotName]['path'];
  $newPath = $newSnapshotName === '' ? $livePath : $snapshots[$newSnapshotName]['path'];
  if (!$oldPath || !$newPath) failWithError('Not mounted, so its files cannot be compared');
  if (file_exists(STOPPING)) failWithError('The array is stopping');

  // Snapshots don't change, so each result is kept in RAM.
  $cacheFolder = '/var/run/snapshot-browser-diff';
  $isFrozen = $newSnapshotName !== '' && $snapshots[$oldSnapshotName]['ro'] && $snapshots[$newSnapshotName]['ro'];
  $ids = array_map(fn($name) => [$snapshots[$name]['created'] ?? '', $snapshots[$name]['guid'] ?? ''], [$oldSnapshotName, $newSnapshotName]);
  $cachePath = "$cacheFolder/".md5(json_encode([$oldPath, $newPath, $ids])).'.json';
  if ($isFrozen && ($json = @file_get_contents($cachePath))) {
    echo $json;
    exit;
  }

  if ($fs == 'zfs') $changes = zfsDiff("$dataset@$oldSnapshotName", $newSnapshotName === '' ? $dataset : "$dataset@$newSnapshotName", $livePath, $oldPath, $newPath);
  elseif ($isFrozen) $changes = btrfsDiff($oldPath, $newPath);
  else $changes = btrfsDiffLive($oldPath, $newPath);

  // Size and date from the newer side, or the older one for what is deleted.
  $list = [];
  foreach ($changes as $path => $change) {
    $path = (string)$path;
    if ($path === '') continue;
    $fileInfo = readFileInfo(($change[0] == 'D' ? $oldPath : $newPath)."/$path");
    // In a renamed folder: its old path, to restore the older version.
    if ($change[0] == 'M' && ($renamedFrom = findOldPath($changes, $path)) !== $path) $change[1] = $renamedFrom;
    $list[] = ['p' => $path, 's' => $change[0], 'o' => $change[1] ?? null, 't' => $fileInfo['type'] ?? 'f', 'z' => $fileInfo['size'] ?? null,
      'm' => $fileInfo['mtime'] ?? null];
  }
  // The page shows 20000.
  $reply = ['a' => $oldPath, 'b' => $newPath, 'live' => $livePath, 'total' => count($list), 'changes' => array_slice($list, 0, 20000)];
  $json = json_encode($reply, JSON_INVALID_UTF8_SUBSTITUTE);
  if ($isFrozen) {
    @mkdir($cacheFolder, 0700);
    // Moved into place whole, as another tab may read it.
    $tempPath = "$cacheFolder/".getmypid();
    if (@file_put_contents($tempPath, $json) !== false) @rename($tempPath, $cachePath);
    // Keep the last 20.
    $oldFiles = glob("$cacheFolder/*.json") ?: [];
    usort($oldFiles, fn($a, $b) => filemtime($b) <=> filemtime($a));
    foreach (array_slice($oldFiles, 20) as $filePath) @unlink($filePath);
  }
  echo $json;
  exit;
}

// Run a command that stops when the array does.
function runDiffCommand($argv) {
  $result = runCommand([SCRIPTS.'/diff-run', ...$argv]);
  if (file_exists(STOPPING)) failWithError('Stopped: the array is stopping');
  return $result;
}

// Add the deleted ($deletedPaths) to the changes. A path in both was replaced.
function mergeDeletedFiles($changes, $deletedPaths, $oldRoot, $newRoot) {
  foreach ($deletedPaths as $path => $_) {
    $path = (string)$path;
    if (!isset($changes[$path])) $changes[$path] = ['D'];
    elseif ($changes[$path][0] == 'A') {
      if (isFileUnchanged("$oldRoot/$path", "$newRoot/$path")) unset($changes[$path]); else $changes[$path] = ['M'];
    }
  }
  return $changes;
}
// Whether type, mode, owner, size and date match. For a folder not its size and date.
function isFileUnchanged($oldFile, $newFile) {
  $oldFile = @lstat($oldFile); $newFile = @lstat($newFile);
  if (!$oldFile || !$newFile) return false;
  $isFolder = ($oldFile['mode'] & 0170000) == 0040000;
  foreach ($isFolder ? ['mode', 'uid', 'gid'] : ['mode', 'uid', 'gid', 'size', 'mtime'] as $key) if ($oldFile[$key] != $newFile[$key]) return false;
  return true;
}
// The old path of $path, null when it or a folder above it is new.
function findOldPath($changes, $path) {
  for ($parentPath = $path, $restPath = ''; $parentPath !== ''; ) {
    if (($changes[$parentPath][0] ?? '') == 'A') return null;
    if (($changes[$parentPath][0] ?? '') == 'R') return $changes[$parentPath][1].$restPath;
    $slashPosition = strrpos($parentPath, '/');
    $restPath = '/'.substr($parentPath, $slashPosition === false ? 0 : $slashPosition + 1).$restPath;
    $parentPath = $slashPosition === false ? '' : substr($parentPath, 0, $slashPosition);
  }
  return $path;
}
