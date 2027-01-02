<?php
// btrfs subvolumes: create, rename, delete, properties, and convert a folder.

function btrfsCreate($rootPath, $rootDataset, $newName) {
  if (file_exists("$rootPath/$newName")) failWithError("$rootPath/$newName already exists");
  if (!is_dir(dirname("$rootPath/$newName"))) failWithError('Parent folder does not exist');
  runOrFail(['btrfs', 'subvolume', 'create', "$rootPath/$newName"]);
  // It is root's when made, and SMB users couldn't write to it.
  setSharePermissions("$rootPath/$newName");
}

function btrfsRename($rootPath, $rootDataset, $relPath, $newName) {
  if (file_exists("$rootPath/$newName")) failWithError("$rootPath/$newName already exists");
  if (!@rename("$rootPath/$relPath", "$rootPath/$newName")) failWithError('Rename failed');
  // Its snapshots go with it.
  if (is_dir("$rootPath/.snapshots/$relPath")) {
    if (strpos($newName, '/') !== false) btrfsSnapshotFolder($rootPath, dirname($newName));
    if (!@rename("$rootPath/.snapshots/$relPath", "$rootPath/.snapshots/$newName")) failWithError("Renamed, but its snapshots could not be moved: they are still in $rootPath/.snapshots/$relPath");
  }
}

function btrfsDelete($items, $rootPath, $rootDataset, $relPath) {
  $subvolPath = "$rootPath/$relPath";
  $pool = substr($rootPath, strlen('/mnt/'));
  // Its snapshots stay in .snapshots. btrfs can't delete one with subvolumes in it.
  $nestedNames = [];
  foreach ($items as $itemPath => $item) {
    if ($item['mnt'] && strpos((string)$itemPath, "$relPath/") === 0) $nestedNames[] = $itemPath;
    foreach ($item['snaps'] as $snapshotName => $snapshot) if (strpos($snapshot['path'], "$subvolPath/") === 0) $nestedNames[] = ($itemPath === '' ? $pool : $itemPath)."@$snapshotName";
  }
  if ($nestedNames) failWithError("$relPath holds other subvolumes or snapshots (".implode(', ', $nestedNames)."): move or delete them first.");
  runOrFail(['btrfs', 'subvolume', 'delete', $subvolPath]);
  btrfsCleanFolders($rootPath, $relPath);
}

// ---- Properties ----

// List the properties the page can change.
function btrfsListProperties($items, $rootPath, $rootDataset, $relPath) {
  $subvolPath = $relPath === '' ? $rootPath : "$rootPath/$relPath";
  $compression = trim(str_replace('compression=', '', runOrFail(['btrfs', 'property', 'get', $subvolPath, 'compression'])));
  $flags = explode(' ', runOrFail(['lsattr', '-d', $subvolPath]))[0];
  preg_match('/compress(?:-force)?=([\w:-]+)/', runCommand(['findmnt', '-n', '-o', 'OPTIONS', '-T', $subvolPath])[1], $mountOption);
  $properties = [
    makeProperty('compression', $compression, $mountOption[1] ?? 'none', ['', 'zstd', 'lzo', 'zlib', 'none']),
    makeProperty('copy-on-write', strpos($flags, 'C') === false ? 'on' : 'off', '', ['on', 'off']),
  ];
  if ($relPath !== '') $properties[] = makeProperty('readonly', $items[$relPath]['ro'] ? 'on' : 'off', '', ['on', 'off']);
  return $properties;
}

// Change properties: read-only goes off first and on last. No compression without copy-on-write.
function btrfsSetProperties($rootPath, $rootDataset, $relPath, $newValues, $oldValues) {
  $subvolPath = $relPath === '' ? $rootPath : "$rootPath/$relPath";
  $allValues = $newValues + $oldValues;
  if ((isset($newValues['copy-on-write']) || isset($newValues['compression'])) && $allValues['copy-on-write'] == 'off' && $allValues['compression'] !== '')
    failWithError('btrfs does not compress without copy-on-write: set compression to mount default');
  $readOnlyValue = $newValues['readonly'] ?? '';
  if ($readOnlyValue == 'off') runOrFail(['btrfs', 'property', 'set', $subvolPath, 'ro', 'false']);
  $cowValue = $newValues['copy-on-write'] ?? '';
  if ($cowValue == 'on') runOrFail(['chattr', '-C', $subvolPath]);
  if (isset($newValues['compression'])) runOrFail(['btrfs', 'property', 'set', $subvolPath, 'compression', $newValues['compression']]);
  if ($cowValue == 'off') runOrFail(['chattr', '+C', $subvolPath]);
  if ($readOnlyValue == 'on') runOrFail(['btrfs', 'property', 'set', $subvolPath, 'ro', 'true']);
}

// Turn on sizes only, no limits; btrfs then rescans the pool.
function btrfsEnableQuota($rootPath) { runOrFail(['btrfs', 'quota', 'enable', $rootPath]); }

// ---- Convert ----

function btrfsConvertSpace($folderPath, $dataset) { printToTask("Space: reflink copy, no extra space needed\n"); }
function btrfsConvertStart($folderPath, $dataset) {
  $newPath = makeTempPath(dirname($folderPath));
  runOrFail(['btrfs', 'subvolume', 'create', $newPath]);
  // Only one with copy-on-write off too can share its data.
  if (strpos(explode(' ', runCommand(['lsattr', '-d', $folderPath])[1])[0], 'C') !== false) runCommand(['chattr', '+C', $newPath]);
  return [$newPath, $newPath, ['btrfs', 'subvolume', 'delete', $newPath]];
}
function btrfsConvertFinish($newPath, $folderPath, $dataset) { return @rename($newPath, $folderPath) ? null : "cannot rename $newPath"; }
