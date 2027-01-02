<?php
// zfs, reading only: datasets, snapshots, properties, and what changed.

// The properties on the page.
const ZFS_PROPS = ['compression', 'recordsize', 'atime', 'relatime', 'readonly', 'sync', 'primarycache', 'secondarycache', 'xattr', 'snapdir'];

function zfsListPool($rootPath, $rootDataset, $withSizes) {
  $items = [];
  $propertyNames = 'name,used,available,mountpoint,readonly,mounted,'
    .'snapshot-browser:from,snapshot-browser:prev,snapshot-browser:fetched,guid,'.implode(',', ZFS_PROPS);
  foreach (splitLines(runOrFail(['zfs', 'list', '-H', '-p', '-o', $propertyNames, '-t', 'filesystem', '-r', $rootDataset])) as $line) {
    $fields = explode("\t", $line);
    [$dataset, $usedBytes, $freeBytes, $mountPath, $readOnlyValue, $mountedValue, $srcName, $liveName, $fetchedName, $guid] = $fields + ['', '', '', '', '', '', '-', '-', '-', ''];
    $relPath = relativeName($rootDataset, $dataset);
    $absolutePath = $mountPath[0] == '/' ? $mountPath : null;
    $item = ['used' => (int)$usedBytes, 'free' => (int)$freeBytes, 'snaps' => [], 'ro' => $readOnlyValue == 'on',
      'from' => $srcName, 'mp' => $absolutePath, 'uuids' => [$guid],
      'props' => array_combine(ZFS_PROPS, array_pad(array_slice($fields, 10), count(ZFS_PROPS), '-'))];
    // A received one is often not mounted, and has nothing to browse.
    $item['mnt'] = $mountedValue == 'yes' ? $absolutePath : null;
    if ($liveName != '-') $item['prev'] = $liveName;
    // Received: tagged with its source, or on older copies read-only and not mounted.
    elseif ($relPath !== '' && ($srcName != '-' || ($readOnlyValue == 'on' && $mountedValue != 'yes'))) $item['recv'] = true;
    if ($fetchedName != '-') $item = ['recv' => true, 'fetched' => $fetchedName] + $item;
    $items[$relPath] = $item;
  }
  $heldNames = [];
  $propertyNames = 'name,used,creation,guid,userrefs';
  foreach (splitLines(runOrFail(['zfs', 'list', '-H', '-p', '-o', $propertyNames, '-s', 'createtxg', '-t', 'snapshot', '-r', $rootDataset])) as $line) {
    [$fullName, $usedBytes, $createdTime, $guid, $holdCount] = explode("\t", $line) + ['', '', '', '', ''];
    if ((int)$holdCount > 0) $heldNames[] = $fullName;
    [$dataset, $snapshotName] = explode('@', $fullName, 2);
    $relPath = relativeName($rootDataset, $dataset);
    if (!isset($items[$relPath])) continue;
    $mountPath = $items[$relPath]['mnt'];
    $items[$relPath]['snaps'][$snapshotName] = ['used' => (int)$usedBytes, 'created' => (int)$createdTime, 'taken' => (int)$createdTime,
      'ro' => true, 'guid' => $guid, 'uuids' => [$guid], 'path' => $mountPath ? "$mountPath/.zfs/snapshot/$snapshotName" : null];
  }
  foreach (zfsListSnapshotHolds($heldNames) as [$fullName, $tag]) {
    [$dataset, $snapshotName] = explode('@', $fullName, 2);
    $relPath = relativeName($rootDataset, $dataset);
    if (isset($items[$relPath]['snaps'][$snapshotName])) $items[$relPath]['snaps'][$snapshotName]['holds'][] = $tag;
  }
  return $items;
}

// List the ids of every snapshot: rel => [snapshot => guid]. A failure ends the run.
function zfsListIds($rootDataset) {
  $argv = ['zfs', 'list', '-H', '-p', '-o', 'name,guid', '-t', 'snapshot', '-r', $rootDataset];
  [$exitCode, $output] = defined('SNAPSHOT_BROWSER_CLI') ? [0, runOrFail($argv)] : runCommand($argv);
  $guids = [];
  foreach ($exitCode == 0 ? splitLines($output) : [] as $line)
    if (preg_match('/^([^@\t]+)@([^\t]+)\t(\d+)$/', $line, $match)) $guids[relativeName($rootDataset, $match[1])][$match[2]] = $match[3];
  return $guids;
}

// Match snapshots with those on another pool, by guid.
function zfsMatchSnapshots($rootPath, $rootDataset, $ids) {
  $snapshotsByGuid = array_map('array_flip', zfsListIds($rootDataset));
  return fn($relPath, $snapshotName, $snapshot) => isset($snapshotsByGuid[$relPath][$snapshot['guid'] ?? '']) ? $snapshotName : null;
}

// Read a property: [value, source].
function zfsGetProperty($dataset, $propertyName) {
  [$exitCode, $output] = runCommand(['zfs', 'get', '-H', '-p', '-o', 'value,source', $propertyName, $dataset]);
  return $exitCode == 0 ? explode("\t", trim($output)) + ['', ''] : ['', ''];
}

function zfsExists($dataset) { return zfsGetProperty($dataset, 'type')[0] !== ''; }

// Whether copies take no space on this pool.
function zfsIsSharingBlocks($rootDataset) {
  [, $featureState] = runCommand(['zpool', 'get', '-H', '-o', 'value', 'feature@block_cloning', explode('/', $rootDataset)[0]]);
  $moduleSetting = trim((string)@file_get_contents('/sys/module/zfs/parameters/zfs_bclone_enabled'));
  return in_array(trim($featureState), ['enabled', 'active']) && $moduleSetting === '1';
}

// Compare two snapshots: path => [A|M|D|R, old path], from zfs diff.
function zfsDiff($oldName, $newName, $mountPath, $oldPath, $newPath) {
  [$exitCode, $output, $errorText] = runDiffCommand(['zfs', 'diff', '-FH', $oldName, $newName]);
  if ($exitCode != 0) failWithError(trim($errorText) ?: 'zfs diff failed');
  $toRelPath = function($path) use ($mountPath) {
    $path = preg_replace_callback('/\\\\([0-7]{4})/', fn($match) => chr(octdec($match[1])), $path);
    return ltrim(substr($path, strlen(rtrim($mountPath, '/'))), '/');
  };
  $changes = $deletedPaths = [];
  foreach (explode("\n", $output) as $line) {
    $fields = explode("\t", $line);
    // A folder counts as changed when something in it came or went: left out.
    if (count($fields) < 3 || ($fields[0] == 'M' && $fields[1] == '/')) continue;
    if ($fields[0] == 'R') $changes[$toRelPath($fields[3] ?? $fields[2])] = ['R', $toRelPath($fields[2])];
    elseif ($fields[0] == '-') $deletedPaths[$toRelPath($fields[2])] = 1;
    else $changes[$toRelPath($fields[2])] = [$fields[0] == '+' ? 'A' : 'M'];
  }
  // zfs also lists files that were only touched.
  foreach ($changes as $path => $change) if ($change[0] == 'M' && isFileUnchanged("$oldPath/".findOldPath($changes, (string)$path), "$newPath/$path")) unset($changes[$path]);
  return mergeDeletedFiles($changes, $deletedPaths, $oldPath, $newPath);
}

// Find the name a file had in an older snapshot: first in its folder, then in all of them.
// false when that takes more than $maxSeconds.
function zfsFindOldName($path, $name, $snapshotRoot, $takenTime, $maxSeconds) {
  if ((int)runCommand(['stat', '-c', '%W', $path])[1] > $takenTime) return null; // made later
  return zfsFindNearby($path, $name, $snapshotRoot) ?? zfsFindFile($path, $snapshotRoot, [], $maxSeconds);
}

// Look in the folder it is in, under the name that folder had.
function zfsFindNearby($path, $name, $snapshotRoot) {
  $folderPath = dirname($name);
  if ($folderPath != '/' && !isSameFile(dirname($path), $snapshotRoot.$folderPath)) $folderPath = zfsFindNearby(dirname($path), $folderPath, $snapshotRoot);
  if ($folderPath === null) return null;
  $oldName = zfsFindFile($path, $snapshotRoot.$folderPath, ['-maxdepth', '1'], RENAME_SECS);
  return $oldName ? rtrim($folderPath, '/').$oldName : null;
}

// Look for the same file in all folders under $searchPath. Only folders are read.
function zfsFindFile($path, $searchPath, $depthOptions, $maxSeconds) {
  $findCommand = ['find', $searchPath, '-mindepth', '1', ...$depthOptions, '-xdev', '-inum', (string)@lstat($path)['ino'], '-print', '-quit'];
  [$exitCode, $output] = runCommand(['timeout', sprintf('%.1f', $maxSeconds), ...$findCommand]);
  if ($exitCode == 124) return false;
  $foundPath = substr($output, 0, -1);
  return $foundPath !== '' && isSameFile($path, $foundPath) ? substr($foundPath, strlen(rtrim($searchPath, '/'))) : null;
}

// List the datasets mounted inside folder $folderPath, or that would be.
function zfsListNested($folderPath, $dataset) {
  [, $output] = runCommand(['zfs', 'list', '-H', '-o', 'mountpoint', '-r', $dataset]);
  return array_filter(explode("\n", trim($output)), fn($path) => strpos($path, "$folderPath/") === 0);
}

// List the disks the pool is on.
function zfsListDisks($rootPath, $rootDataset) {
  preg_match_all('#\s(/dev/\S+)#', runCommand(['zpool', 'status', '-P', '-L', explode('/', $rootDataset)[0]])[1], $match);
  return array_unique($match[1]);
}
