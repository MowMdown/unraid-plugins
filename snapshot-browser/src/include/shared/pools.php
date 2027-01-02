<?php
// The pools: what is on them, the pool tables and their actions, Convert, and copying a folder.

// ---- Listing ----

// List a pool: rel => item, '' being the pool itself. Sizes are null when not known.
// used, free, mnt (null: not mounted), ro, uuids, from: <pool>/<rel> or <server>:<pool>/<rel>
// snaps: oldest first, name => [used, created, taken, ro, path, holds, guid (zfs), ahead (btrfs)]
// recv: received by a replication; orphan: btrfs snapshots without their subvolume
// prev: the dataset a zfs rollback replaced; fetched: the one a remote snapshot is of
function listPool($rootPath, $rootDataset, $fs, $withSizes = true) {
  return callFilesystem($fs, 'ListPool', $rootPath, $rootDataset, $withSizes);
}
// The same, but null when it can't be listed instead of ending the request.
function tryListPool($rootPath, $rootDataset, $fs, $withSizes = true) {
  $GLOBALS['sb_throw'] = true;
  try { return listPool($rootPath, $rootDataset, $fs, $withSizes); }
  catch (RuntimeException) { return null; }
  finally { $GLOBALS['sb_throw'] = false; }
}

// The remote server in a from, null for a pool here.
function findSrcServer($srcName) { return preg_match('#^([^/:]+):#', $srcName, $match) ? $match[1] : null; }

// List the subvolumes or datasets inside $relPath.
function listChildren($items, $relPath) {
  $isInside = fn($itemPath) => strpos($itemPath, "$relPath/") === 0 && empty($items[$itemPath]['orphan']);
  return array_values(array_filter(array_map('strval', array_keys($items)), $isInside));
}

// ---- Paths ----

// Find the subvolumes or datasets a path is in, the deepest first: rel => path in it.
function findParentItems($items, $path) {
  $innerPaths = [];
  foreach ($items as $relPath => $item) {
    $mountPath = $item['mnt'];
    if ($mountPath && ($path == $mountPath || strpos($path, "$mountPath/") === 0)) $innerPaths[$relPath] = substr($path, strlen($mountPath));
  }
  uasort($innerPaths, fn($a, $b) => strlen($a) <=> strlen($b));
  return $innerPaths;
}

// The path of $innerPath in a snapshot, here or on another pool.
function snapshotPath($items, $relPath, $snapshotName, $innerPath) {
  $path = $items[$relPath]['snaps'][$snapshotName]['path'] ?? $items[$relPath]['away'][$snapshotName]['path'] ?? null;
  if ($path === null || $innerPath === '') return $path;
  // A link must not lead out of the snapshot.
  $realRoot = realpath($path);
  $realFolder = realpath(dirname($path.$innerPath));
  if ($realRoot === false || $realFolder === false) return null;
  return $realFolder === $realRoot || strpos($realFolder, rtrim($realRoot, '/').'/') === 0 ? $path.$innerPath : null;
}

// Resolve a path on this pool, also of something deleted. false when it is outside, or in a snapshot.
function findLivePath($rootPath, $path) {
  if ($path === '' || strpos($path, "\0") !== false) return false;
  $missingParts = [];
  for ($currentPath = $path; ($realPath = realpath($currentPath)) === false; $currentPath = dirname($currentPath)) {
    $name = basename($currentPath);
    if ($name === '' || $name == '.' || $name == '..' || $currentPath == dirname($currentPath)) return false;
    array_unshift($missingParts, $name);
  }
  if ($missingParts) $realPath = rtrim($realPath, '/').'/'.implode('/', $missingParts);
  if ($realPath === false || ($realPath != $rootPath && strpos($realPath, "$rootPath/") !== 0)) return false;
  if (preg_match('#/\.zfs(/|$)#', $realPath) || preg_match('#^'.preg_quote($rootPath, '#').'/\.snapshots(/|$)#', $realPath)) return false;
  return $realPath;
}

function readFileInfo($path) {
  $fileInfo = @lstat($path);
  if (!$fileInfo) return null;
  $isFolder = is_dir($path) && !is_link($path);
  return ['type' => $isFolder ? 'd' : 'f', 'size' => $isFolder ? null : $fileInfo['size'], 'mtime' => $fileInfo['mtime']];
}

// Find the subvolumes (inode 256) and datasets (another device) right in a folder.
function listChildTypes($folderPath) {
  $realFolder = realpath($folderPath);
  if ($realFolder === false || !is_dir($realFolder) || !preg_match('#^/mnt/#', $realFolder) || preg_match('#^/mnt/user0?(/|$)#', $realFolder)) return [];
  [$exitCode, $fsType] = runCommand(['stat', '-f', '-c', '%T', $realFolder]);
  $fsType = trim($fsType);
  if ($exitCode != 0 || !in_array($fsType, ['btrfs', 'zfs'])) return [];
  $deviceId = @stat($realFolder)['dev'];
  $types = [];
  foreach (scandir($realFolder) ?: [] as $name) {
    if ($name == '.' || $name == '..' || $name == '.zfs' || is_link("$realFolder/$name") || !is_dir("$realFolder/$name")) continue;
    $fileInfo = @stat("$realFolder/$name");
    if (!$fileInfo) continue;
    if ($fsType == 'btrfs' && $fileInfo['ino'] == 256) $types["$realFolder/$name"] = 'subvolume';
    if ($fsType == 'zfs' && $fileInfo['dev'] != $deviceId) $types["$realFolder/$name"] = 'dataset';
  }
  return $types;
}

// ---- The pool tables ----

function pageList($request) {
  ['pools' => $pools, 'pool' => $pool, 'fs' => $fs, 'top' => $rootPath, 'items' => $items] = $request;
  // Leave out what the settings hide.
  $settings = readSettings() + ['docker' => findDockerFolder($pool)];
  $count = count($items);
  $items = array_filter($items, fn($itemPath) => !isHiddenItem((string)$itemPath, $settings), ARRAY_FILTER_USE_KEY);
  $hiddenCount = $count - count($items);
  markSharedSnapshots($items, $pools, $pool, $fs, $rootPath);
  addPolicies($items, $pools, $pool);

  sendReply([
    'fs' => $fs,
    'items' => $items,
    'hidden' => $hiddenCount,
    'folders' => (object)(empty($_POST['folders']) ? [] : listPlainFolders($items, $settings)),
    // Shown, but only to browse.
    'store' => $fs == 'btrfs' && is_dir("$rootPath/.snapshots") ? "$rootPath/.snapshots" : null,
    'quota' => $fs == 'btrfs' ? btrfsQuotaState($rootPath) : null,
    'destructive' => $settings['destructive'],
    // Where Replicate can send to.
    'targets' => listLocalTargets($pools, $pool),
    'remotes' => (object)listRemoteTargets($fs),
  ]);
}

// Give each item the policy of its snapshot schedule, or sanoid's.
function addPolicies(&$items, $pools, $pool) {
  $rootDataset = $pools[$pool]['z'];
  $jobs = $sanoidPolicies = [];
  if (isSanoidPool($pool, $pools)) {
    try { $sanoidPolicies = readSanoidPolicies(array_map(fn($relPath) => datasetName($rootDataset, (string)$relPath), array_keys($items))); }
    catch (RuntimeException) { return; }
  } else $jobs = readSchedules()['jobs'];
  foreach ($items as $relPath => &$item) {
    if ($relPath === '.snapshots' || !empty($item['recv']) || isset($item['prev'])) continue;
    $name = datasetName($rootDataset, (string)$relPath);
    if (isset($sanoidPolicies[$name])) $item['policy'] = $sanoidPolicies[$name];
    $job = findSchedule($jobs, $pool, (string)$relPath);
    if ($job) $item['policy'] = ['name' => $job['policy'], 'keep' => $job['keep'], 'off' => !$job['enabled']];
  }
}

// List the plain folders in each item: rel => names.
function listPlainFolders($items, $settings) {
  $folders = [];
  foreach ($items as $relPath => $item) {
    if (!$item['mnt'] || !empty($item['recv']) || $relPath === '.snapshots') continue;
    $childTypes = listChildTypes($item['mnt']);
    foreach (scandir($item['mnt']) ?: [] as $name) {
      $folderPath = "$item[mnt]/$name";
      $childPath = $relPath === '' ? $name : "$relPath/$name";
      if ($name[0] == '.' || isset($items[$childPath]) || isHiddenItem($childPath, $settings) || is_link($folderPath) || !is_dir($folderPath) || isset($childTypes[$folderPath])) continue;
      $folders[$relPath][] = $name;
    }
  }
  return $folders;
}

// ---- Changing them ----

// Create, rename, change, delete and rewrite, and delete a plain folder.
function pageManage($request) {
  ['cmd' => $command, 'pool' => $pool, 'fs' => $fs, 'z' => $rootDataset, 'top' => $rootPath, 'items' => $items,
    'rel' => $relPath, 'new' => $newName, 'ds' => $dataset, 'isItem' => $isItem] = $request;
  switch ($command) {
  case 'create':
    if (!isValidName($newName)) failWithError(NAME_RULE);
    // It may take an orphan's name, and gets its snapshots.
    if (isset($items[$newName]) && empty($items[$newName]['orphan'])) failWithError("$newName already exists");
    callFilesystem($fs, 'Create', $rootPath, $rootDataset, $newName);
    break;

  case 'rename':
    if (!$isItem || $relPath === '') failWithError('Unknown item');
    if (!isValidName($newName)) failWithError(NAME_RULE);
    if ($conflict = findNameConflict($items, $newName)) failWithError($conflict);
    callFilesystem($fs, 'Rename', $rootPath, $rootDataset, $relPath, $newName);
    break;

  case 'props':
  case 'setprops':
    if (!readSettings()['destructive']) failWithError('Turn on Destructive mode first');
    if (!$isItem || !empty($items[$relPath]['recv']) || isset($items[$relPath]['prev'])) failWithError('Unknown item');
    $properties = callFilesystem($fs, 'ListProperties', $items, $rootPath, $rootDataset, $relPath);
    if ($command == 'props') sendReply(['props' => $properties]);
    $newValues = parsePostedProperties($properties);
    callFilesystem($fs, 'SetProperties', $rootPath, $rootDataset, $relPath, $newValues, array_column($properties, 'value', 'name'));
    break;

  case 'delete':
    if (!$isItem || $relPath === '') failWithError('Unknown item');
    callFilesystem($fs, 'Delete', $items, $rootPath, $rootDataset, $relPath);
    break;

  case 'deletefolder':
    // An empty one goes at once, others in a task.
    if (!readSettings()['destructive']) failWithError('Turn on Destructive mode first');
    $folderPath = checkPlainFolder($items, $relPath, $newName, $fs, $dataset);
    if (!TASK) {
      warnUser("$newName is in use", listPathUsers($folderPath, true), 'What uses it loses its files. Stop them first to be safe.');
      if (@rmdir($folderPath)) break;  // only an empty one
      startTask(['cmd' => 'deletefolder', 'pool' => $pool, 'rel' => $relPath, 'name' => $newName]);
    }
    printToTask("Deleting $folderPath\n");
    // It never goes into another filesystem.
    $reason = 'rm failed';
    $exitCode = streamCommand(['rm', '-rf', '--one-file-system', '--', $folderPath], function($line) use (&$reason) { $reason = trim($line); return $line; });
    if ($exitCode != 0) failWithError("$folderPath is not deleted, or only in part: $reason");
    sendReply(['msg' => "Deleted $folderPath"]);

  case 'quota':
    if ($fs != 'btrfs') failWithError('Only btrfs pools use quotas for sizes');
    btrfsEnableQuota($rootPath);
    break;

  case 'rewrite':
    if (file_exists(STOPPING)) failWithError('The array is stopping');
    if ($fs != 'zfs') failWithError('Unknown dataset');
    sendReply(['msg' => zfsRewrite($items, $pool, $rootDataset, $relPath)]);
  }
}

// Say why a name can't be used, or null.
function findNameConflict($items, $name) {
  if (!isset($items[$name])) return null;
  return empty($items[$name]['orphan']) ? "$name already exists" : ".snapshots/$name already exists";
}

// ---- Convert ----

// Convert a plain folder into a subvolume or dataset of the same name, as a task.
// The folder is kept as .<name>.old-<time>.
function pageConvert($request) {
  ['pool' => $pool, 'fs' => $fs, 'top' => $rootPath, 'items' => $items,
    'rel' => $relPath, 'new' => $newItem, 'ds' => $dataset] = $request;
  $kind = $fs == 'zfs' ? 'dataset' : 'subvolume';
  $name = $newItem;
  $folderPath = checkPlainFolder($items, $relPath, $name, $fs, $dataset);
  $parentPath = dirname($folderPath);
  if ($fs == 'zfs' && !preg_match('/^[A-Za-z0-9_.: -]+$/', $name)) failWithError('zfs names take only letters, digits and _ . : - or space: rename the folder first');
  $oldPath = "$parentPath/.$name.old-".timeStamp();

  if (!TASK) {
    warnUser("Before converting $name", ...listConvertRisks($folderPath));
    startTask(['cmd' => 'convert', 'pool' => $pool, 'rel' => $relPath, 'name' => $name]);
  }

  printToTask("Converting $folderPath into a $kind\n");
  printToTask("Checked: a plain folder, nothing mounted inside, $oldPath is free\n");
  callFilesystem($fs, 'ConvertSpace', $folderPath, $dataset);

  // Made under a hidden name, which undo deletes again.
  [$newItem, $tempPath, $deleteCommand] = callFilesystem($fs, 'ConvertStart', $folderPath, $dataset);
  printToTask("Created $kind $newItem\n");
  $undo = function($reason) use ($newItem, $deleteCommand) {
    printToTask("Undoing: deleting $newItem\n");
    runCommand($deleteCommand);
    failWithError($reason);
  };

  if (!is_dir($tempPath)) $undo("The new $kind is not mounted, nothing changed");
  if (!copyFolder($folderPath, $tempPath, $fs == 'btrfs' ? 'always' : 'auto')) {
    if ($fs == 'zfs' || isTaskAborted()) $undo(copyFailureReason('Copy failed').', nothing changed');
    // btrfs can't share files with and without copy-on-write.
    printToTask("btrfs can't share all of its data, so it is copied\n");
    if (!isFolderFitting($folderPath, disk_free_space($rootPath) - (1 << 30))) $undo(copyFailureReason('Not enough free space').', nothing changed');
    if (!copyFolder($folderPath, $tempPath, 'auto')) $undo(copyFailureReason('Copy failed').', nothing changed');
  }
  printToTask("Setting owner and permissions from $folderPath\n");
  foreach (['chown', 'chmod'] as $program) {
    [$exitCode, , $errorText] = runCommand([$program, "--reference=$folderPath", $tempPath]);
    if ($exitCode != 0) $undo('Cannot set owner and permissions, nothing changed: '.trim($errorText));
  }

  if (isTaskAborted()) $undo('Aborted, nothing changed');
  printToTask("Renaming $folderPath to $oldPath\n");
  if (!@rename($folderPath, $oldPath)) $undo("Cannot rename $folderPath, nothing changed");
  printToTask("Putting the new $kind in its place\n");
  if (($errorText = callFilesystem($fs, 'ConvertFinish', $newItem, $folderPath, $dataset)) !== null) {
    printToTask("Undoing: renaming $oldPath back to $folderPath\n");
    if (!@rename($oldPath, $folderPath)) $undo("Convert failed, and the folder is still at $oldPath: ".trim($errorText));
    $undo('Convert failed, nothing changed: '.trim($errorText));
  }
  sendReply(['msg' => "Converted $name. The old folder is kept as ".basename($oldPath).': delete it when you are happy.']);
}

// What can go wrong with it, and what to do about that.
function listConvertRisks($folderPath) {
  $warnings = listPathUsers($folderPath, true);
  $advice = $warnings ? ['Stop what uses it first: it keeps using the old folder.'] : [];
  if ($linkCount = countOutsideLinks($folderPath)) {
    $warnings[] = formatCount($linkCount, 'file').($linkCount == 1 ? ' has' : ' have').' hardlinks outside it';
    $advice[] = 'Those links become separate copies, and new ones (Sonarr, Radarr) fall back to copying, so it uses more space.';
  }
  return [$warnings, implode(' ', $advice)];
}

// ---- Copying a folder, in a task: for Convert and Rewrite ----

// Whether Abort was pressed, and the reason to give for that or for $failed.
function isTaskAborted() { return !empty($GLOBALS['sb_aborted']); }
function copyFailureReason($failed) { return isTaskAborted() ? 'Aborted' : $failed; }

// Whether a real copy of $folderPath fits in $freeBytes bytes.
function isFolderFitting($folderPath, $freeBytes) {
  printToTask("Space: measuring $folderPath...\n");
  $neededBytes = (int)runCommand(['du', '-sxB1', $folderPath])[1];
  return !isTaskAborted() && hasFreeSpace($neededBytes, $freeBytes);
}
function hasFreeSpace($neededBytes, $freeBytes) {
  [$unitBytes, $unitName] = $GLOBALS['fs'] == 'zfs' ? [1 << 30, 'GiB'] : [1e9, 'GB'];  // as the table shows them
  printToTask(sprintf("Space: needs %.1f %s, %.1f %s free\n", $neededBytes / $unitBytes, $unitName, $freeBytes / $unitBytes, $unitName));
  return $neededBytes <= $freeBytes;
}

// Copy what is in $folderPath to $targetPath with a progress bar. $reflinkMode: always, auto or never share data.
// Returns whether all of it was copied.
function copyFolder($folderPath, $targetPath, $reflinkMode, $onTick = null) {
  printToTask("Counting files in $folderPath...\n");
  $totalCount = max(1, countFiles($folderPath));
  if (isTaskAborted()) return false;
  printToTask("Copying $totalCount files and folders from $folderPath/ to $targetPath/\n");
  $startTime = time();
  $doneCount = 0;
  $lastDrawTime = 0.0;
  $onLine = function($line) use (&$doneCount, &$lastDrawTime, $totalCount) {
    // Errors start with "cp: ". The page can't take a line for every file, so those are counted.
    if (strncmp($line, 'cp: ', 4) === 0 || strpos($line, ' -> ') === false) return $line;
    $doneCount++;
    $now = microtime(true);
    if ($now - $lastDrawTime < 0.5) return null;
    $lastDrawTime = $now;
    return progressBar($doneCount, $totalCount)."\r";
  };
  if (streamCommand(['env', 'LC_ALL=C', 'cp', '-av', "--reflink=$reflinkMode", "$folderPath/.", "$targetPath/"], $onLine, $onTick) != 0) {
    printToTask("\n");
    return false;
  }
  printToTask(progressBar($totalCount, $totalCount)."\n");
  $copiedCount = countFiles($targetPath);
  if (isTaskAborted()) return false;
  printToTask(sprintf("Copied %d files and folders in %ds\n", $copiedCount, time() - $startTime));
  return true;
}
function countFiles($folderPath) {
  [, $dots] = runCommand(['find', $folderPath, '-xdev', '-mindepth', '1', '-printf', '.']);
  return strlen($dots);
}
function progressBar($doneCount, $totalCount) {
  $doneCount = min($doneCount, $totalCount);
  $percent = intdiv($doneCount * 100, $totalCount);
  $bar = str_pad(str_repeat('#', intdiv($percent * 40, 100)), 40, '.');
  return sprintf('[%s] %3d%%  %d/%d', $bar, $percent, $doneCount, $totalCount);
}
