<?php
// zfs: roll back to a snapshot, revert that, and swap in a rewritten dataset.

// Roll $relPath, or the pool's root dataset, back to $snapshotName.
function zfsRollback($items, $pools, $pool, $relPath, $snapshotName, $poolCopy) {
  $rootDataset = $pools[$pool]['z'];
  return $relPath === '' ? zfsRollbackRoot($rootDataset, $snapshotName, $items['']['snaps'], $pool) : zfsRollbackDataset($items, $rootDataset, $relPath, $snapshotName);
}

// Swap: <name>.rewrite takes the place of <name>, which is set aside for Revert.
function zfsSwap($items, $rootDataset, $relPath) {
  $dataset = "$rootDataset/$relPath";
  $liveRelPath = preg_replace('/\.rewrite$/', '', $relPath);
  if (!isset($items[$relPath]) || $liveRelPath === $relPath || !empty($items[$relPath]['recv']) || isset($items[$relPath]['prev'])) failWithError('Not a rewritten dataset');
  if (!isset($items[$liveRelPath]) || !empty($items[$liveRelPath]['recv']) || isset($items[$liveRelPath]['prev'])) failWithError("$liveRelPath is not here to swap with");
  zfsCheckRollback($items, $liveRelPath);
  foreach ([$liveRelPath, $relPath] as $itemPath)
    if ($childDatasets = listChildren($items, $itemPath)) failWithError("$itemPath has child datasets (".implode(', ', $childDatasets)."): move them out first.");
  // No way past this: what runs would keep using the old one.
  foreach ([$liveRelPath, $relPath] as $itemPath)
    if ($items[$itemPath]['mnt'] && $pathUsers = listPathUsers($items[$itemPath]['mnt'], true))
      failWithError("$itemPath is in use (".implode(', ', $pathUsers).'). Stop Docker and VMs first.');
  // Unmounted first, it gets the mount settings of its new place.
  $mountSettings = ['canmount' => zfsGetProperty($dataset, 'canmount')];
  $isMounted = zfsGetProperty($dataset, 'mounted')[0] == 'yes';
  $undo = function($reason) use ($dataset, $mountSettings, $isMounted) {
    zfsSetMountpoint($dataset, $mountSettings);
    if ($isMounted) runCommand(['zfs', 'mount', $dataset]);
    failWithError($reason);
  };
  runCommand(['zfs', 'set', 'canmount=noauto', $dataset]);
  if ($isMounted) {
    [$exitCode, , $commandError] = runCommand(['zfs', 'unmount', $dataset]);
    if ($exitCode != 0) $undo("Cannot unmount $relPath, nothing changed: ".trim($commandError));
  }
  $asideDataset = zfsAsideName("$rootDataset/$liveRelPath");
  if ($errorText = zfsSwapDatasets("$rootDataset/$liveRelPath", $dataset, $asideDataset, $liveRelPath)) $undo($errorText);
  return "Swapped $liveRelPath with $relPath. The old one is saved as ".basename($asideDataset).': Revert puts it back, and deleting it keeps the new one.';
}

// Revert: what a rollback set aside becomes live again, and the one it made is deleted.
function zfsRevert($items, $rootDataset, $relPath) {
  $dataset = "$rootDataset/$relPath";
  $liveRelPath = $items[$relPath]['prev'] ?? null;
  if ($liveRelPath === null) failWithError('Not a dataset from before a rollback');
  if (!isset($items[$liveRelPath]) || !empty($items[$liveRelPath]['recv']) || $liveRelPath === '') failWithError("$liveRelPath is not here to revert");
  if ($childDatasets = listChildren($items, $liveRelPath)) failWithError("$liveRelPath has child datasets (".implode(', ', $childDatasets)."): a revert would lose them. Move them out first.");
  if ($items[$liveRelPath]['mnt']) warnPathUsed($items[$liveRelPath]['mnt'], $liveRelPath, REVERT_RISK, true);
  zfsCheckRevert("$rootDataset/$liveRelPath", $items[$liveRelPath]['snaps'], $dataset, $liveRelPath);
  if (zfsGetProperty("$rootDataset/$liveRelPath", 'keystatus')[0] == 'available') {
    // After a swap it isn't a clone, and has its own key.
    $isClone = strpos(zfsGetProperty($dataset, 'origin')[0], "$rootDataset/$liveRelPath@") === 0;
    if ($isClone) zfsCheckKey("$rootDataset/$liveRelPath", $liveRelPath);
    elseif (zfsGetProperty($dataset, 'keystatus')[0] == 'unavailable') zfsCheckKey($dataset, $relPath);
  }
  $tempDataset = makeTempPath(dirname($dataset));
  runOrFail(['zfs', 'rename', $dataset, $tempDataset]);
  if ($errorText = zfsSwapDatasets("$rootDataset/$liveRelPath", $tempDataset, $dataset, $liveRelPath)) {
    runCommand(['zfs', 'rename', $tempDataset, $dataset]);
    failWithError($errorText);
  }
  [$exitCode, , $commandError] = runCommand(['zfs', 'destroy', '-r', $dataset]);
  return "Reverted $liveRelPath.".($exitCode == 0 ? '' : ' The rolled back version could not be deleted, so it is still there as '.basename($dataset).': '.trim($commandError));
}

// Roll back with a clone that takes the dataset's place, so newer snapshots are kept.
// The old dataset is set aside for Revert, one at a time.
function zfsRollbackDataset($items, $rootDataset, $relPath, $snapshotName) {
  zfsCheckRollback($items, $relPath);
  // Child datasets would go with it.
  if ($childDatasets = listChildren($items, $relPath)) failWithError("$relPath has child datasets (".implode(', ', $childDatasets)."): move them out first.");
  $dataset = "$rootDataset/$relPath";
  if (zfsGetProperty($dataset, 'keystatus')[0] == 'available') zfsCheckKey($dataset, $relPath);
  $tempDataset = makeTempPath(dirname($dataset));
  $asideDataset = zfsAsideName($dataset);
  runOrFail(['zfs', 'clone', ...zfsListCloneOptions($dataset), "$dataset@$snapshotName", $tempDataset]);
  if ($errorText = zfsSwapDatasets($dataset, $tempDataset, $asideDataset, $relPath)) {
    runCommand(['zfs', 'destroy', $tempDataset]);
    failWithError($errorText);
  }
  $newerCount = count(zfsListNewerSnapshots($items[$relPath]['snaps'], $snapshotName));
  return "Rolled back $relPath to $snapshotName. The version before is saved as ".basename($asideDataset)
    .($newerCount ? ' with the '.formatCount($newerCount, 'newer snapshot') : '').'.';
}

// The root dataset can't be renamed, so this is zfs rollback and deletes newer snapshots.
function zfsRollbackRoot($dataset, $snapshotName, $snapshots, $label) {
  $newerNames = zfsListNewerSnapshots($snapshots, $snapshotName);
  $heldNames = array_filter($newerNames, fn($name) => !empty($snapshots[$name]['holds']));
  if ($heldNames) failWithError('Newer snapshots are held: '.implode(', ', $heldNames).'. Release them first.');
  runOrFail(['zfs', 'rollback', ...($newerNames ? ['-r'] : []), "$dataset@$snapshotName"]);
  return "Rolled back $label to $snapshotName".($newerNames ? ' and deleted '.formatCount(count($newerNames), 'newer snapshot') : '');
}

// Stop when Revert could not delete the version made by the rollback: held, or cloned.
function zfsCheckRevert($dataset, $snapshots, $asideDataset, $relPath) {
  [$originDataset, $originSnapshotName] = explode('@', zfsGetProperty($asideDataset, 'origin')[0]) + ['', ''];
  $newerNames = $originDataset === $dataset ? zfsListNewerSnapshots($snapshots, $originSnapshotName) : array_map('strval', array_keys($snapshots));
  $heldNames = array_filter($newerNames, fn($name) => !empty($snapshots[$name]['holds']));
  if ($heldNames) failWithError("A revert would delete $relPath's snapshots taken since the rollback, but some are held: ".implode(', ', $heldNames).'. Release them first.');
  foreach ($newerNames as $name) {
    $clones = zfsGetProperty("$dataset@$name", 'clones')[0];
    if ($clones !== '' && $clones !== '-') failWithError("A revert would delete $relPath's snapshot $name, but $clones was made from it. Delete that first.");
  }
}

// Stop when it is already rolled back: Revert only goes one back.
function zfsCheckRollback($items, $relPath) {
  foreach ($items as $asideName => $item)
    if (($item['prev'] ?? null) === $relPath) failWithError("$relPath is already rolled back. Revert it first, or delete ".basename((string)$asideName).' to keep it as it is.');
}

function zfsListNewerSnapshots($snapshots, $snapshotName) {
  $names = array_map('strval', array_keys($snapshots));
  return array_slice($names, array_search($snapshotName, $names, true) + 1);
}

// Beside it and not mounted, so Unraid makes no share of it.
function zfsAsideName($dataset) { return "{$dataset}_rollback_".timeStamp(); }

// Put mount settings on $dataset: set the local ones, inherit the others.
// canmount is always set, or it would not mount at the next array start.
function zfsSetMountpoint($dataset, $mountSettings) {
  foreach ($mountSettings as $propertyName => [$value, $valueSrc])
    runCommand($valueSrc == 'local' || $propertyName == 'canmount' ? ['zfs', 'set', "$propertyName=$value", $dataset] : ['zfs', 'inherit', $propertyName, $dataset]);
}

// Load the key of $dataset, with the passphrase if one was typed. ['-n'] only tries it.
function zfsLoadKey($dataset, $options = []) {
  $passphrase = strtok($_POST['passphrase'] ?? '', "\r\n");
  if ($passphrase !== false) return runCommand(['zfs', 'load-key', ...$options, '-L', 'prompt', $dataset], $passphrase);
  if (zfsGetProperty($dataset, 'keylocation')[0] == 'prompt') return [1, '', 'it needs its passphrase'];
  return runCommand(['zfs', 'load-key', ...$options, $dataset]);
}

// Stop when $dataset has a key of its own that can't be loaded again: a promote moves the key, and zfs unloads it.
// The page asks for a passphrase and sends the command again.
function zfsCheckKey($dataset, $relPath) {
  if (zfsGetProperty($dataset, 'encryptionroot')[0] !== $dataset) return;
  [$exitCode, , $errorText] = zfsLoadKey($dataset, ['-n']);
  if ($exitCode == 0) return;
  if (zfsGetProperty($dataset, 'keyformat')[0] == 'raw') failWithError("The encryption key of $relPath cannot be loaded, nothing changed: ".trim($errorText));
  sendReply(['locked' => $relPath, 'wrong' => ($_POST['passphrase'] ?? '') !== '']);
}

// Put $newDataset in the place of $liveDataset, which becomes $asideDataset. Undoes what it did when a step fails.
function zfsSwapDatasets($liveDataset, $newDataset, $asideDataset, $relPath) {
  $mountSettings = ['canmount' => zfsGetProperty($liveDataset, 'canmount'), 'mountpoint' => zfsGetProperty($liveDataset, 'mountpoint')];
  if (in_array('', array_column($mountSettings, 0), true)) return 'Cannot read its mount settings, nothing changed';
  $isMounted = zfsGetProperty($liveDataset, 'mounted')[0] == 'yes';
  // From a rollback: it takes the older snapshots, and gives them back when a step fails.
  $isClone = strpos(zfsGetProperty($newDataset, 'origin')[0], "$liveDataset@") === 0;
  $isKeyLoaded = zfsGetProperty($liveDataset, 'keystatus')[0] == 'available';
  if ($isClone) {
    [$exitCode, , $errorText] = runCommand(['zfs', 'promote', $newDataset]);
    if ($exitCode != 0) return 'Cannot promote it, nothing changed: '.trim($errorText);
    // One still loaded from before a rollback can be out of date.
    if ($isKeyLoaded) runCommand(['zfs', 'unload-key', $newDataset]);
  }
  if ($isKeyLoaded && zfsGetProperty($newDataset, 'keystatus')[0] == 'unavailable') {
    [$exitCode, , $errorText] = zfsLoadKey($newDataset);
    if ($exitCode != 0) {
      if ($isClone) runCommand(['zfs', 'promote', $liveDataset]);
      return 'Cannot load its encryption key, nothing changed: '.trim($errorText);
    }
  }
  $remount = function() use ($liveDataset, $mountSettings, $isMounted, $isClone) {
    if ($isClone) runCommand(['zfs', 'promote', $liveDataset]);
    zfsSetMountpoint($liveDataset, $mountSettings);
    if ($isMounted) runCommand(['zfs', 'mount', $liveDataset]);
  };
  runCommand(['zfs', 'set', 'canmount=noauto', $liveDataset]);
  if ($isMounted) {
    [$exitCode, , $errorText] = runCommand(['zfs', 'unmount', ...(empty($_POST['force']) ? [] : ['-f']), $liveDataset]);
    if ($exitCode != 0) {
      $remount();
      return 'Cannot unmount it, nothing changed: '.trim($errorText);
    }
  }
  [$exitCode, , $errorText] = runCommand(['zfs', 'rename', $liveDataset, $asideDataset]);
  if ($exitCode != 0) {
    $remount();
    return 'Cannot rename it, nothing changed: '.trim($errorText);
  }
  [$exitCode, , $errorText] = runCommand(['zfs', 'rename', $newDataset, $liveDataset]);
  if ($exitCode != 0) {
    runCommand(['zfs', 'rename', $asideDataset, $liveDataset]);
    $remount();
    return 'Revert failed, nothing changed: '.trim($errorText);
  }
  runCommand(['zfs', 'inherit', 'snapshot-browser:prev', $liveDataset]);
  zfsSetMountpoint($liveDataset, $mountSettings);
  $isMountNeeded = $isMounted && $mountSettings['canmount'][0] != 'off';
  if ($isMountNeeded) [, , $errorText] = runCommand(['zfs', 'mount', $liveDataset]);
  runOrFail(['zfs', 'set', "snapshot-browser:prev=$relPath", $asideDataset]);
  // The swap is done, so this is not undone.
  if ($isMountNeeded && zfsGetProperty($liveDataset, 'mounted')[0] != 'yes')
    failWithError("$relPath is swapped, but the new version could not be mounted: ".trim($errorText).'. The version before is still there as '.basename($asideDataset));
  return '';
}

// Options for a clone with the settings of $dataset. The mount settings come with the swap.
function zfsListCloneOptions($dataset) {
  $options = ['-o', 'canmount=noauto'];
  $skippedNames = ['mountpoint', 'canmount', 'keylocation', 'keyformat', 'pbkdf2iters', 'encryption'];
  $properties = runOrFail(['zfs', 'get', '-H', '-p', '-s', 'local,received', '-o', 'property,value', 'all', $dataset]);
  foreach (array_filter(explode("\n", trim($properties))) as $line) {
    [$propertyName, $value] = explode("\t", $line) + ['', ''];
    if (in_array($propertyName, $skippedNames) || strpos($propertyName, 'snapshot-browser:') === 0) continue;
    // Given as 0, which zfs doesn't take.
    if (in_array($propertyName, ['quota', 'refquota']) && $value === '0') $value = 'none';
    array_push($options, '-o', "$propertyName=$value");
  }
  return $options;
}

// Make a writable dataset $targetDataset from snapshot $srcSnapshotName.
function zfsMakeWritable($srcSnapshotName, $targetDataset) { runOrFail(['zfs', 'clone', '-p', '-o', 'readonly=off', '-o', 'canmount=on', $srcSnapshotName, $targetDataset]); }

// Clone Dataset: make a writable copy of a received one.
function zfsCloneDataset($items, $rootDataset, $relPath, $snapshotName, $newName) {
  $newName = trim($newName, '/');
  if (!isValidName($newName)) failWithError(NAME_RULE);
  if ($conflict = findNameConflict($items, $newName)) failWithError($conflict);
  zfsMakeWritable("$rootDataset/$relPath@$snapshotName", "$rootDataset/$newName");
  return "Created $rootDataset/$newName from $snapshotName";
}
