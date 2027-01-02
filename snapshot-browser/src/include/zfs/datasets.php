<?php
// zfs datasets: create, rename, delete, properties, convert a folder, and rewrite.

const RECORDSIZES = ['4K', '8K', '16K', '32K', '64K', '128K', '256K', '512K', '1M', '2M', '4M', '8M', '16M'];

function zfsCreate($rootPath, $rootDataset, $newName) {
  runOrFail(['zfs', 'create', "$rootDataset/$newName"]);
  // It is root's when made, and SMB users couldn't write to it.
  if (zfsGetProperty("$rootDataset/$newName", 'mounted')[0] == 'yes') setSharePermissions(zfsGetProperty("$rootDataset/$newName", 'mountpoint')[0]);
}

function zfsRename($rootPath, $rootDataset, $relPath, $newName) { runOrFail(['zfs', 'rename', "$rootDataset/$relPath", "$rootDataset/$newName"]); }

function zfsDelete($items, $rootPath, $rootDataset, $relPath) {
  $dataset = "$rootDataset/$relPath";
  // zfs would delete its snapshots too. Only one set aside by a rollback, or fetched, goes with them.
  $isSetAside = isset($items[$relPath]['prev']) || isset($items[$relPath]['fetched']);
  if ($items[$relPath]['snaps'] && !$isSetAside) failWithError("$relPath contains snapshots: delete them first");
  foreach ($items as $childPath => $item) if (strpos((string)$childPath, "$relPath/") === 0) failWithError("$relPath contains $childPath: delete or move it first");
  if ($isSetAside) {
    foreach ($items[$relPath]['snaps'] as $snapshotName => $snapshot)
      if (in_array(null, array_map('zfsHoldTarget', $snapshot['holds'] ?? []), true)) failWithError("$relPath@$snapshotName is held: release it first");
    // One restored from it is a clone and needs it. zfs would suggest -R, which deletes the clone too.
    foreach ($items[$relPath]['snaps'] as $snapshotName => $snapshot) {
      $clones = zfsGetProperty("$dataset@$snapshotName", 'clones')[0];
      if ($clones !== '' && $clones !== '-')
        failWithError("$relPath can't be deleted: ".str_replace(["$rootDataset/", ','], ['', ', '], $clones).' was made from it and still needs it');
    }
    zfsReleaseSent($dataset);
  }
  runOrFail(array_merge(['zfs', 'destroy'], $isSetAside ? ['-r'] : [], [$dataset]));
}

// ---- Properties ----

// List what each property can be on this pool: property => values.
function zfsListChoices($pool) {
  [, $output, $errorText] = runCommand(['zfs', 'get']);
  [, $features] = runCommand(['zpool', 'get', '-H', '-o', 'property,value', 'feature@zstd_compress,feature@large_blocks', $pool]);
  $isFeatureOff = fn($feature) => strpos($features, "feature@$feature\tdisabled") !== false;
  $choices = [];
  foreach (splitLines("$output\n$errorText") as $line) {
    if (!preg_match('/^\s*(\w+)\s+YES\s+YES\s+(.+)$/', $line, $match)) continue;
    [, $propertyName, $values] = $match;
    if ($propertyName == 'recordsize') {  // 512 to 16M, power of 2
      $maxSize = $isFeatureOff('large_blocks') || !preg_match('/ to (\w+)/', $values, $match) ? '128K' : $match[1];
      $choices[$propertyName] = array_slice(RECORDSIZES, 0, (int)array_search($maxSize, RECORDSIZES) + 1);
    // Without ranges, such as gzip-[1-9].
    } else $choices[$propertyName] = array_values(array_filter(explode(' | ', trim($values)), fn($value) => strpos($value, '[') === false));
  }
  if ($isFeatureOff('zstd_compress')) $choices['compression'] = array_values(array_filter($choices['compression'] ?? [], fn($value) => strpos($value, 'zstd') !== 0));
  // Not disabled, as the snapshots are opened through .zfs.
  $choices['snapdir'] = ['hidden', 'visible'];
  if (!preg_match('/^\tcache\s*$/m', runCommand(['zpool', 'status', $pool])[1])) unset($choices['secondarycache']);
  return $choices;
}

// List the properties the page can change.
function zfsListProperties($items, $rootPath, $rootDataset, $relPath) {
  $dataset = datasetName($rootDataset, $relPath);
  $isRoot = $relPath === '';
  $choices = zfsListChoices(explode('/', $dataset)[0]);
  if ($isRoot) unset($choices['readonly']);  // everything on the pool would be
  $properties = [];
  $output = runOrFail(['zfs', 'get', '-H', '-o', 'property,value,source', implode(',', ZFS_PROPS), $dataset]);
  foreach (splitLines($output) as $line) {
    [$propertyName, $value, $valueSrc] = explode("\t", $line);
    if ($propertyName == 'atime' && $value == 'off') unset($choices['relatime']);  // it is about atime
    if ($value === '-' || !isset($choices[$propertyName])) continue;
    // The pool inherits from nothing.
    $emptyChoice = $isRoot && $valueSrc == 'local' ? [] : [''];
    $properties[] = makeProperty($propertyName, $valueSrc == 'local' ? $value : '', $value, array_merge($emptyChoice, $choices[$propertyName]));
  }
  return $properties;
}

function zfsSetProperties($rootPath, $rootDataset, $relPath, $newValues, $oldValues) {
  $dataset = datasetName($rootDataset, $relPath);
  $values = array_filter($newValues, 'strlen');
  if ($values) runOrFail(array_merge(['zfs', 'set'], array_map(fn($propertyName, $value) => "$propertyName=$value", array_keys($values), $values), [$dataset]));
  foreach (array_diff_key($newValues, $values) as $propertyName => $value) runOrFail(['zfs', 'inherit', $propertyName, $dataset]);
}

// ---- Convert ----

// Stop when the copy won't fit.
function zfsConvertSpace($folderPath, $dataset) {
  if (zfsIsSharingBlocks($dataset)) { printToTask("Space: block cloning is on, no extra space needed\n"); return; }
  if (!isFolderFitting($folderPath, (int)zfsGetProperty($dataset, 'available')[0])) failWithError(copyFailureReason('Not enough free space').', nothing changed');
}
// Make the new dataset: [name, folder, command to delete it].
function zfsConvertStart($folderPath, $dataset) {
  $newDataset = "$dataset/".basename(makeTempPath(''));
  runOrFail(['zfs', 'create', $newDataset]);
  return [$newDataset, zfsGetProperty($newDataset, 'mountpoint')[0], ['zfs', 'destroy', '-r', $newDataset]];
}
// Give it the name of the folder. Returns why not, or null.
function zfsConvertFinish($newDataset, $folderPath, $dataset) {
  [$exitCode, , $errorText] = runCommand(['zfs', 'rename', $newDataset, "$dataset/".basename($folderPath)]);
  return $exitCode == 0 ? null : $errorText;
}

// ---- Rewrite ----

// Copy a dataset into <name>.rewrite with new properties, which only apply to newly written data.
// Runs as a task; zfsSwap puts it in place.
function zfsRewrite($items, $pool, $rootDataset, $relPath) {
  $dataset = "$rootDataset/$relPath";
  $livePath = $items[$relPath]['mnt'] ?? null;
  if ($relPath === '' || !$livePath || !empty($items[$relPath]['recv']) || isset($items[$relPath]['prev'])) failWithError('Unknown dataset');
  $newName = "$relPath.rewrite";
  if ($conflict = findNameConflict($items, $newName)) failWithError("$conflict: rename or delete it first");
  if ($childDatasets = listChildren($items, $relPath)) failWithError("$relPath has child datasets (".implode(', ', $childDatasets).'): they would not be in the copy. Move them out first.');
  $newValues = parsePostedProperties(zfsListProperties($items, null, $rootDataset, $relPath));
  $parentDataset = dirname($dataset);
  if (zfsGetProperty($dataset, 'encryption')[0] != 'off' && zfsGetProperty($parentDataset, 'encryption')[0] == 'off')
    failWithError("$relPath is encrypted and $parentDataset is not, so the copy would not be encrypted");
  if (!TASK) {
    warnUser("$relPath is in use", listPathUsers($livePath), "Data written to the current dataset during a rewrite will not transfer.\nStop all containers and/or VMs first.");
    startTask(['cmd' => 'rewrite', 'pool' => $pool, 'rel' => $relPath, 'props' => $_POST['props']]);
  }

  printToTask("Rewriting $relPath into $newName\n");
  if (!hasFreeSpace(zfsRewriteSize($dataset, $parentDataset, $newValues), (int)zfsGetProperty($parentDataset, 'available')[0])) failWithError('Not enough free space, nothing changed');
  $properties = zfsRewriteProperties($dataset, $newValues);
  // Not yet: it is written to first.
  $isReadOnly = ($properties['readonly'] ?? '') == 'on';
  unset($properties['readonly']);

  // Copy from a snapshot, so all of it is of one moment.
  $snapshotName = "$dataset@rewrite_".timeStamp();
  $tempDataset = makeTempPath($parentDataset);
  // For the footer: how much there is, before compression.
  $totalBytes = max(1, (int)zfsGetProperty($dataset, 'logicalreferenced')[0]);
  $lastUpdate = 0;
  $showProgress = function($result = null) use ($tempDataset, $totalBytes, $pool, $relPath, &$lastUpdate) {
    if (!$result && microtime(true) - $lastUpdate < 2) return;
    $lastUpdate = microtime(true);
    $percent = min(99, intdiv((int)zfsGetProperty($tempDataset, 'logicalreferenced')[0] * 100, $totalBytes));
    sendToFooter(['id' => getmypid(), 'name' => poolItemName($pool, $relPath), 'percent' => $percent] + ($result ? ['done' => $result] : []));
  };
  $undo = function($reason) use ($snapshotName, $tempDataset, $relPath, $showProgress) {
    $showProgress('failed');
    printToTask("Undoing: deleting $tempDataset and $snapshotName\n");
    if (zfsExists($tempDataset)) runCommand(['zfs', 'destroy', '-r', $tempDataset]);
    runCommand(['zfs', 'destroy', $snapshotName]);
    failWithError("$reason. $relPath is unchanged");
  };
  runOrFail(['zfs', 'snapshot', $snapshotName]);
  $options = [];
  foreach ($properties as $propertyName => $value) array_push($options, '-o', "$propertyName=$value");
  [$exitCode, , $errorText] = runCommand(['zfs', 'create', ...$options, $tempDataset]);
  if ($exitCode != 0 || zfsGetProperty($tempDataset, 'mounted')[0] != 'yes') $undo('The new dataset could not be made or mounted: '.trim($errorText));
  printToTask("Created $tempDataset\nSettings: ".implode(', ', array_diff($options, ['-o']))."\n");
  $srcPath = "$livePath/.zfs/snapshot/".explode('@', $snapshotName)[1];
  $targetPath = zfsGetProperty($tempDataset, 'mountpoint')[0];
  // Opening the snapshot mounts it.
  if (!@scandir($srcPath)) $undo("Cannot open the snapshot at $srcPath");
  if (!copyFolder($srcPath, $targetPath, 'never', $showProgress)) $undo(copyFailureReason('Copy failed'));
  copyPermissions($targetPath, $srcPath);
  [$exitCode, , $errorText] = runCommand(['zfs', 'rename', $tempDataset, "$rootDataset/$newName"]);
  if ($exitCode != 0) $undo('Cannot rename it: '.trim($errorText));
  // Done, nothing to undo any more.
  $showProgress('ok');
  $warningText = '';
  if (runCommand(['zfs', 'destroy', $snapshotName])[0] != 0) $warningText .= ", but could not delete $snapshotName";
  if ($isReadOnly && runCommand(['zfs', 'set', 'readonly=on', "$rootDataset/$newName"])[0] != 0) $warningText .= ', but could not make it read-only';
  return "Rewrote $relPath into $newName$warningText. $relPath is unchanged: use Swap on $newName to put it in its place.";
}
// The most the copy can take: without compression when that changes.
function zfsRewriteSize($dataset, $parentDataset, $newValues) {
  $oldCompression = zfsGetProperty($dataset, 'compression')[0];
  $newCompression = $newValues['compression'] ?? $oldCompression;
  if ($newCompression === '') $newCompression = zfsGetProperty($parentDataset, 'compression')[0];
  $sizeBytes = zfsGetProperty($dataset, $newCompression == $oldCompression || $oldCompression == 'off' ? 'referenced' : 'logicalreferenced')[0];
  if (!is_numeric($sizeBytes)) failWithError("Cannot read the size of $dataset, nothing changed");
  return (int)$sizeBytes;
}
// The settings of $dataset with the changes in $newValues; '' is not set.
function zfsRewriteProperties($dataset, $newValues) {
  $properties = [];
  foreach (zfsListCloneOptions($dataset) as $option) if ($option != '-o') { [$propertyName, $value] = explode('=', $option, 2); $properties[$propertyName] = $value; }
  // Can only be set when it is made.
  foreach (['casesensitivity', 'normalization', 'utf8only'] as $propertyName) $properties[$propertyName] = zfsGetProperty($dataset, $propertyName)[0];
  unset($properties['canmount']);
  return array_filter($newValues + $properties, fn($value) => $value !== '' && $value !== '-');
}
