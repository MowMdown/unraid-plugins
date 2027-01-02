<?php
// btrfs, reading only: subvolumes, snapshots, sizes, copies on other pools, and what changed.

// List the subvolumes: path => [id, and what $options asks for: uuid, parent_uuid, received_uuid, otime].
// Without $strict a failure gives [].
function btrfsListSubvolumes($rootPath, $options = [], $strict = true) {
  $argv = array_merge(['btrfs', 'subvolume', 'list'], $options, [$rootPath]);
  [$exitCode, $output] = $strict ? [0, runOrFail($argv)] : runCommand($argv);
  $subvols = [];
  foreach ($exitCode == 0 ? splitLines($output) : [] as $line) {
    if (!preg_match('#^ID (\d+)(.*?) path (?:<FS_TREE>/)?(.+)$#', $line, $match)) continue;
    preg_match_all('/ (uuid|parent_uuid|received_uuid|otime) +(\S+(?: \d\d:\d\d:\d\d)?)/', $match[2], $fields);
    $subvols[$match[3]] = ['id' => (int)$match[1]] + array_combine($fields[1], $fields[2]);
  }
  return $subvols;
}

function btrfsListPool($rootPath, $rootDataset, $withSizes) {
  $totalBytes = @disk_total_space($rootPath);
  $freeBytes = @disk_free_space($rootPath);
  $items = ['' => ['used' => $totalBytes !== false && $freeBytes !== false ? (int)($totalBytes - $freeBytes) : null,
    'free' => $freeBytes !== false ? (int)$freeBytes : null, 'snaps' => [], 'mnt' => $rootPath, 'ro' => false]];
  $subvols = btrfsListSubvolumes($rootPath, ['-u', '-q', '-R']);
  $readUuids = fn($subvol) => array_map(fn($key) => ($subvol[$key] ?? '-') == '-' ? '' : $subvol[$key], ['uuid', 'parent_uuid', 'received_uuid']);
  $readOnlySubvols = btrfsListSubvolumes($rootPath, ['-r']);
  // Sizes are only known with quotas on.
  $sizes = $withSizes ? btrfsListSizes($rootPath) : [];
  foreach ($subvols as $path => $subvol) {
    if ($path == '.snapshots' || strpos($path, '.snapshots/') === 0) continue;
    $size = $sizes[$subvol['id']] ?? null;
    $items[$path] = ['used' => $size['referenced'] ?? null,
      'free' => $size && $freeBytes !== false ? (int)min($freeBytes, $size['left']) : null,
      'snaps' => [], 'mnt' => "$rootPath/$path", 'ro' => isset($readOnlySubvols[$path]), 'uuids' => $readUuids($subvol)];
  }
  // When each was created (otime, printed in local time).
  $snapshotSubvols = btrfsListSubvolumes($rootPath, ['-s']);
  $timeZone = trim(runOrFail(['date', '+%z']));
  // .snapshots/<rel>/<name> belongs to <rel>, .snapshots/.root/<name> to the top level.
  foreach ($subvols as $path => $subvol) {
    if (!preg_match('#^\.snapshots/(.+)/([^/]+)$#', $path, $match)) continue;
    $relPath = $match[1] == '.root' ? '' : $match[1];
    $snapshotName = $match[2];
    // Still being received: not shown yet.
    if (file_exists("$rootPath/.snapshots/$match[1]/.$snapshotName.receiving")) {
      $items['']['receiving'] = ($items['']['receiving'] ?? 0) + 1;
      continue;
    }
    $items[$relPath] ??= btrfsOrphanItem();
    $createdTime = isset($snapshotSubvols[$path]) ? strtotime($snapshotSubvols[$path]['otime']." $timeZone") : (int)@filectime("$rootPath/$path");
    // created is when it was made or arrived here, taken the time in its name.
    $items[$relPath]['snaps'][$snapshotName] = ['used' => $sizes[$subvol['id']]['exclusive'] ?? null, 'ro' => isset($readOnlySubvols[$path]),
      'created' => $createdTime, 'taken' => timeFromName($snapshotName) ?? $createdTime, 'path' => "$rootPath/$path", 'uuids' => $readUuids($subvol)];
    if (btrfsIsHeld($snapshotName)) $items[$relPath]['snaps'][$snapshotName]['holds'] = [HOLD_TAG];
  }
  foreach ($items as $relPath => &$item) {
    uasort($item['snaps'], fn($a, $b) => $a['taken'] <=> $b['taken']);
    if (!empty($item['orphan'])) {
      $srcName = btrfsReadSrc($rootPath, $relPath);
      if ($srcName !== '') $item['from'] = $srcName;
    }
    // After a Restore or Rollback, the snapshots taken after the one used are ahead of it.
    $liveUuid = $subvols[$relPath]['uuid'] ?? '';
    $parentUuid = $subvols[$relPath]['parent_uuid'] ?? '-';
    $isPastLive = false;
    foreach ($parentUuid == '-' ? [] : $item['snaps'] as $snapshotName => $snapshot) {
      $snapshotSubvol = $subvols[substr($snapshot['path'], strlen($rootPath) + 1)];
      if ($isPastLive && $snapshotSubvol['parent_uuid'] != $liveUuid) $item['snaps'][$snapshotName]['ahead'] = true;
      if ($snapshotSubvol['uuid'] == $parentUuid) $isPastLive = true;
    }
  }
  unset($item);
  return $items;
}

// The item for a name with only snapshots here.
function btrfsOrphanItem() { return ['used' => null, 'snaps' => [], 'mnt' => null, 'ro' => false, 'orphan' => true, 'recv' => true]; }

// Read where the copies in .snapshots/<rel> came from, '' when not noted.
function btrfsReadSrc($rootPath, $relPath) { return trim((string)@file_get_contents("$rootPath/.snapshots/$relPath/.snapshot-browser-from")); }

// Read the sizes from quotas: subvolume id => [referenced, exclusive, free up to its limit].
function btrfsListSizes($rootPath) {
  [$exitCode, $output] = runCommand(['btrfs', 'qgroup', 'show', '--raw', '-r', '-e', $rootPath]);
  $sizes = [];
  foreach ($exitCode == 0 ? splitLines($output) : [] as $line)
    if (preg_match('#^\s*0/(\d+)\s+(\d+)\s+(\d+)\s+(\d+|none)\s+(\d+|none)#', $line, $match)) {
      $freeUnderLimit = fn($limit, $used) => $limit == 'none' ? INF : max(0, $limit - $used);
      $sizes[(int)$match[1]] = ['referenced' => (int)$match[2], 'exclusive' => (int)$match[3],
        'left' => min($freeUnderLimit($match[4], $match[2]), $freeUnderLimit($match[5], $match[3]))];
    }
  return $sizes;
}

// Read the quota state: off, on, or counting while btrfs works out the sizes.
function btrfsQuotaState($rootPath) {
  [$exitCode] = runCommand(['btrfs', 'qgroup', 'show', $rootPath]);
  if ($exitCode != 0) return 'off';
  [$exitCode, $output] = runCommand(['btrfs', 'quota', 'rescan', '-s', $rootPath]);
  return $exitCode == 0 && stripos($output, 'rescan operation running') !== false ? 'counting' : 'on';
}

// List the ids of every subvolume: path => [uuid, received_uuid].
// A failure ends the run, or a base would look like it isn't shared and be pruned.
function btrfsListIds($rootPath) {
  return array_map(fn($subvol) => [$subvol['uuid'], $subvol['received_uuid']], btrfsListSubvolumes($rootPath, ['-u', '-R'], defined('SNAPSHOT_BROWSER_CLI')));
}

// Match snapshots with those on another pool, by received_uuid: btrfs sets it once a copy is whole.
function btrfsMatchSnapshots($rootPath, $rootDataset, $subvolIds) {
  $snapshotsByReceived = $snapshotsByUuid = [];
  foreach (btrfsListIds($rootPath) as $path => [$uuid, $receivedUuid]) {
    if (strpos($path, '.snapshots/') !== 0) continue;
    $snapshotFolder = dirname($path);
    $snapshotsByUuid[$snapshotFolder][$uuid] = basename($path);
    if ($receivedUuid != '-') $snapshotsByReceived[$snapshotFolder][$receivedUuid] = basename($path);
  }
  return function($relPath, $snapshotName) use ($subvolIds, $snapshotsByReceived, $snapshotsByUuid) {
    $snapshotFolder = ".snapshots/$relPath";
    [$uuid, $receivedUuid] = $subvolIds["$snapshotFolder/$snapshotName"] ?? ['', '-'];
    return $snapshotsByReceived[$snapshotFolder][$uuid] ?? ($receivedUuid == '-' ? null : $snapshotsByUuid[$snapshotFolder][$receivedUuid] ?? null);
  };
}

// Find the copies of this pool's snapshots on other btrfs pools, oldest first:
// rel => ["<snapshot>@<pool>" => [name, pool, created, path]].
function btrfsListCopies($items, $pools, $pool) {
  $poolCopies = [];
  foreach (listLocalTargets($pools, $pool) as $otherPool) {
    foreach (btrfsListSubvolumes("/mnt/$otherPool", ['-r', '-R'], false) as $listedPath => $subvol) {
      if (!preg_match('#^\.snapshots/(.+)/([^/]+)$#', $listedPath, $match)) continue;
      $relPath = $match[1] == '.root' ? '' : $match[1];
      if (!isset($items[$relPath])) continue;
      // One taken there counts only when its subvolume is here too.
      if ($subvol['received_uuid'] == '-' && ($relPath === '' || !$items[$relPath]['mnt'])) continue;
      // Pools can hold the same name from different pools of a remote server.
      $srcName = btrfsReadSrc("/mnt/$otherPool", $relPath);
      if (findSrcServer($srcName) !== null && $srcName != btrfsReadSrc("/mnt/$pool", $relPath)) continue;
      $snapshotPath = "/mnt/$otherPool/$listedPath";
      $poolCopies[$relPath]["$match[2]@$otherPool"] = ['name' => $match[2], 'pool' => $otherPool, 'path' => $snapshotPath,
        'created' => timeFromName($match[2]) ?? (int)@filectime($snapshotPath)];
    }
  }
  foreach ($poolCopies as &$copies) uasort($copies, fn($a, $b) => $a['created'] <=> $b['created']);
  return $poolCopies;
}

// Compare two snapshots: path => [A|M|D|R, old path], from the list of changes btrfs send makes.
// Entries pass through temporary names, so each is followed under its name at that point.
function btrfsDiff($oldSnapshotPath, $newSnapshotPath) {
  // receive stops at the end mark, so cat reads the rest or send would fail.
  $script = 'set -o pipefail
    btrfs send -q --no-data -p "$1" "$2" | { btrfs receive --dump; rc=$?; cat >/dev/null; exit $rc; }';
  [$exitCode, $output, $errorText] = runDiffCommand(['bash', '-c', $script, '-', $oldSnapshotPath, $newSnapshotPath]);
  if ($exitCode != 0) failWithError(trim($errorText) ?: 'btrfs send failed');
  $dumpRoot = './'.basename($newSnapshotPath);
  $toRelPath = fn($path) => strpos($path, "$dumpRoot/") === 0 ? substr($path, strlen($dumpRoot) + 1) : ($path === $dumpRoot ? '' : $path);
  $changes = $deletedPaths = [];
  for ($line = strtok($output, "\n"); $line !== false; $line = strtok("\n")) {
    if (strpos($line, 'utimes ') === 0) continue;
    $words = btrfsParseDump($line);
    if (count($words) < 2) continue;
    $path = $toRelPath($words[1]);
    switch ($words[0]) {
    case 'mkfile': case 'mkdir': case 'mknod': case 'mkfifo': case 'mksock': case 'symlink': case 'link':
      $changes[$path] = ['A'];
      break;
    case 'rename':
      $newPath = null;
      foreach (array_slice($words, 2) as $word) if (strpos($word, 'dest=') === 0) $newPath = $toRelPath(substr($word, 5));
      if ($newPath === null) break;
      $oldPath = findOldPath($changes, $path);
      unset($changes[$path]);
      foreach ($changes as $changedPath => $change) {
        if (strpos((string)$changedPath, "$path/") !== 0) continue;
        unset($changes[$changedPath]);
        $changes[$newPath.substr($changedPath, strlen($path))] = $change;
      }
      $changes[$newPath] = $oldPath === null ? ['A'] : ['R', $oldPath];
      break;
    case 'unlink': case 'rmdir':
      $oldPath = findOldPath($changes, $path);
      unset($changes[$path]);
      if ($oldPath !== null) $deletedPaths[$oldPath] = 1;
      break;
    case 'write': case 'update_extent': case 'clone': case 'truncate': case 'chmod': case 'chown': case 'fallocate':
      $changes[$path] ??= ['M'];
      break;
    }
  }
  // Moved away and back.
  foreach ($changes as $changedPath => $change) if ($change[0] == 'R' && $change[1] === (string)$changedPath) unset($changes[$changedPath]);
  return mergeDeletedFiles($changes, $deletedPaths, $oldSnapshotPath, $newSnapshotPath);
}

// Split a line of btrfs receive --dump into words, undoing its backslashes.
function btrfsParseDump($line) {
  preg_match_all('/(?:\\\\.|[^\s\\\\])+/s', $line, $words);
  $escapes = ['a' => "\x07", 'b' => "\x08", 'e' => "\x1b", 'f' => "\f", 'n' => "\n", 'r' => "\r", 't' => "\t", 'v' => "\v"];
  $decodeEscape = fn($match) => strlen($match[1]) == 3 ? chr(octdec($match[1])) : ($escapes[$match[1]] ?? $match[1]);
  return array_map(fn($word) => preg_replace_callback('/\\\\([0-7]{3}|.)/s', $decodeEscape, $word), $words[0]);
}

// The same for live data, which can't be sent: a dry run of rsync that changes nothing.
function btrfsDiffLive($snapshotPath, $livePath) {
  [$exitCode, $output, $errorText] = runDiffCommand(['rsync', '-anx8', '--delete', '--out-format=%i %n', "$livePath/", "$snapshotPath/"]);
  if ($exitCode != 0 && $exitCode != 24) failWithError(trim($errorText) ?: 'rsync failed'); // 24: a file went away meanwhile
  $changes = [];
  foreach (explode("\n", $output) as $line) {
    if (strpos($line, '*deleting') === 0) { $changes[rtrim(ltrim(substr($line, 9)), '/')] = ['D']; continue; }
    if (strlen($line) < 13) continue;
    $itemFlags = substr($line, 0, 11);
    $path = rtrim(substr($line, 12), '/');
    if ($path === '.') continue;
    if (strpos($itemFlags, '+++') !== false) $changes[$path] = ['A'];
    // A folder's date changes with what is in it, so only its owner or mode counts.
    elseif ($itemFlags[1] != 'd' || preg_match('/[pog]/', substr($itemFlags, 2))) $changes[$path] = ['M'];
  }
  return $changes;
}

// Find the name in the snapshot at $snapshotRoot of what is now at $path: it has the same inode.
function btrfsFindOldName($path, $snapshotRoot) {
  [$exitCode, $output] = runCommand(['btrfs', 'inspect-internal', 'inode-resolve', (string)@lstat($path)['ino'], $snapshotRoot]);
  if ($exitCode != 0) return null;
  // One line for each hard link, but a name can hold line ends too.
  $names = array_slice(explode("\n$snapshotRoot/", "\n".substr($output, 0, -1)), 1);
  foreach ($names as $name) if (isSameFile($path, "$snapshotRoot/$name")) return "/$name";
  return null;
}

// List the subvolumes in folder $folderPath (their inode is 256).
function btrfsListNested($folderPath, $dataset) {
  [, $output] = runCommand(['find', $folderPath, '-xdev', '-mindepth', '1', '-type', 'd', '-inum', '256']);
  return array_filter(explode("\n", trim($output)));
}

// List the disks the pool is on.
function btrfsListDisks($rootPath, $rootDataset) {
  preg_match_all('#\spath (/dev/\S+)#', runCommand(['btrfs', 'filesystem', 'show', $rootPath])[1], $match);
  return array_unique($match[1]);
}
