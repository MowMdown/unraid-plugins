<?php
// Replication: which snapshots pools and servers share, and the bases to send changes from.

// ---- Pools here ----

// Mark the snapshots shared with other pools here, whatever their names:
// recv: received; peers: pools that have it; as: its name there; base: pools it is the base for.
function markSharedSnapshots(&$items, $pools, $pool, $fs, $rootPath) {
  $subvolIds = markReceivedSnapshots($items, $fs, $rootPath);
  foreach ($pools as $otherPool => $poolInfo) {
    if ($otherPool == $pool || $poolInfo['fs'] != $fs) continue;
    $findSame = callFilesystem($fs, 'MatchSnapshots', "/mnt/$otherPool", $poolInfo['z'], $subvolIds);
    foreach ($items as $relPath => &$item) {
      if ($relPath === '' || isset($item['fetched'])) continue;
      $baseName = null;
      foreach ($item['snaps'] as $snapshotName => &$snapshot) {  // oldest first: the last match is the base
        $otherName = $findSame($relPath, $snapshotName, $snapshot);
        if ($otherName === null) continue;
        $snapshot['peers'][] = $otherPool;
        $snapshot['as'][$otherPool] = $otherName;
        $baseName = $snapshotName;
      }
      unset($snapshot);
      if ($baseName !== null) $item['snaps'][$baseName]['base'][] = $otherPool;
    }
    unset($item);
  }
  // A remote server builds its next send on the newest copy it sent.
  foreach ($items as &$item) {
    $server = findSrcServer($item['from'] ?? '');
    if (empty($item['recv']) || !$item['snaps'] || $server === null) continue;
    $item['snaps'][array_key_last($item['snaps'])]['base'][] = $server;
  }
  unset($item);
}
// Mark only the received ones, which reads no other pool.
function markReceivedSnapshots(&$items, $fs, $rootPath) {
  $subvolIds = $fs == 'btrfs' ? btrfsListIds($rootPath) : [];
  foreach ($items as $relPath => &$item) {
    if ($relPath === '') continue;
    foreach ($item['snaps'] as $snapshotName => &$snapshot)
      $snapshot['recv'] = $fs == 'zfs' ? !empty($item['recv']) : ($subvolIds[".snapshots/$relPath/$snapshotName"][1] ?? '-') != '-';
    unset($snapshot);
  }
  return $subvolIds;
}

// List the pools here that $pool can replicate to.
function listLocalTargets($pools, $pool) {
  $sameFsPools = array_filter($pools, fn($poolInfo) => $poolInfo['fs'] == $pools[$pool]['fs']);
  return array_keys(array_diff_key($sameFsPools, [$pool => 1]));
}

// List every snapshot to restore from, newest first, also on other pools.
function listRestorableSnapshots($items, $relPath) {
  // By when it was taken, as a copy is created when it arrives.
  $times = array_map(fn($snapshot) => $snapshot['taken'], $items[$relPath]['snaps']);
  $times += array_map(fn($poolCopy) => $poolCopy['created'], $items[$relPath]['away'] ?? []);
  arsort($times);
  return array_map('strval', array_keys($times));
}

// ---- Remote servers ----

// List the ids each snapshot can have on a remote server: its uuid, or the one it was received with.
function listSnapshotIds($snapshots, $fs, $rootPath, $subvolIds = []) {
  if ($fs == 'zfs') $readIds = fn($snapshot) => array_filter([(string)($snapshot['guid'] ?? '')], 'strlen');
  else $readIds = fn($snapshot) => array_values(array_diff($subvolIds[substr((string)($snapshot['path'] ?? ''), strlen($rootPath) + 1)] ?? [], ['-']));
  return array_map($readIds, $snapshots);
}
// Match the snapshots here with those on a server: name here => name there.
// In the order they arrived there, so the last one is the base.
function matchRemoteSnapshots($localIds, $remoteIds) {
  $namesById = [];  // id => name here
  foreach ($localIds as $snapshotName => $ids) foreach ($ids as $snapshotId) $namesById[$snapshotId] = $snapshotName;
  $matches = [];
  foreach ($remoteIds as $snapshotName => $snapshotId) {
    if (!isset($namesById[$snapshotId])) continue;
    unset($matches[$namesById[$snapshotId]]);
    $matches[$namesById[$snapshotId]] = (string)$snapshotName;
  }
  return $matches;
}
// Ask each server for its copies: copies [source => [server/pool => [snapshot => id]]], and unknown.
// An answer is used again for a minute.
function fetchRemoteCopies($reason) {
  $remoteCopies = $GLOBALS['sb_remote_copies'] ?? null;
  if ($remoteCopies && time() - $remoteCopies['time'] < 60) return $remoteCopies;
  $remoteCopies = ['copies' => [], 'unknown' => []];
  $askedTime = time();
  $sendList = readRemotes()['send'];
  foreach ($sendList as $server) {
    // It never offered a pool, so nothing was sent.
    if (!$server['pools']) continue;
    $fsNames = array_values(array_unique($server['pools']));
    [$inventory, $errorText] = askRemote($server, ['inventory', $reason], 5);
    if ($errorText === null && ($inventory['protocol'] ?? 0) != REMOTE_PROTOCOL) $errorText = 'it '.OTHER_VERSION;
    if ($errorText !== null) {
      $remoteCopies['unknown'][$server['name']] = [$errorText, $fsNames];
      continue;
    }
    if (!empty($inventory['missing']))
      $remoteCopies['unknown'][$server['name']] = [implode(', ', $inventory['missing']).' is not mounted there', ['btrfs', 'zfs']];
    foreach ($inventory['pools'] ?? [] as $remotePool => $remoteInfo)
      foreach ($remoteInfo['copies'] ?? [] as $copy) $remoteCopies['copies'][$copy['from']]["$server[name]/$remotePool"] = (array)($copy['ids'] ?? []);
  }
  $remoteCopies['time'] = time();
  if (!$remoteCopies['unknown']) writeJson(REMOTE_COPIES, ['asked' => $askedTime, 'send' => $sendList] + $remoteCopies);
  return $GLOBALS['sb_remote_copies'] = $remoteCopies;
}
// The last whole answer, so opening a page asks nobody. null when something was sent since.
const REMOTE_COPIES = '/var/run/snapshot-browser-remote-copies.json';
const REMOTE_SENT = '/var/run/snapshot-browser-remote-sent';
function readRemoteCopies() {
  $remoteCopies = @json_decode((string)@file_get_contents(REMOTE_COPIES), true);
  if (!is_array($remoteCopies) || $remoteCopies['send'] != readRemotes()['send']) return null;
  clearstatcache();
  return $remoteCopies['asked'] > (int)@filemtime(REMOTE_SENT) ? $remoteCopies : null;
}
function forgetRemoteCopies() { unset($GLOBALS['sb_remote_copies']); }
// Mark the bases on remote servers. Returns the servers that couldn't be asked, and why.
function markRemoteBases(&$items, $pool, $fs, $rootPath, $remoteCopies = null) {
  $remoteCopies ??= fetchRemoteCopies('prune');
  $subvolIds = $fs == 'btrfs' && $remoteCopies['copies'] ? btrfsListIds($rootPath) : [];
  foreach ($remoteCopies['copies'] as $srcName => $idsByTarget) {
    if (strpos((string)$srcName, "$pool/") !== 0) continue;
    $relPath = substr($srcName, strlen($pool) + 1);
    if (empty($items[$relPath]['snaps'])) continue;
    $localIds = listSnapshotIds($items[$relPath]['snaps'], $fs, $rootPath, $subvolIds);
    foreach ($idsByTarget as $target => $remoteIds) {
      $snapshotName = array_key_last(matchRemoteSnapshots($localIds, $remoteIds));
      if ($snapshotName === null) continue;
      $items[$relPath]['snaps'][$snapshotName]['base'][] = $target;
      $items[$relPath]['snaps'][$snapshotName]['remote'][] = $target;
    }
  }
  return array_map(fn($entry) => $entry[0], array_filter($remoteCopies['unknown'], fn($entry) => in_array($fs, $entry[1], true)));
}

// ---- Replicate ----

// Replicate to another pool or a remote server, as a task.
function pageReplicate($request) {
  ['pools' => $pools, 'pool' => $pool, 'fs' => $fs, 'z' => $rootDataset, 'top' => $rootPath, 'items' => $items,
    'rel' => $relPath, 'snap' => $snapshotName, 'isItem' => $isItem, 'isSnap' => $isSnap] = $request;
  if (!$isItem || $relPath === '') failWithError('Pick a dataset or subvolume, not the pool root');
  if (file_exists(STOPPING)) failWithError('The array is stopping');
  if (!empty($items[$relPath]['recv'])) failWithError('This is a received copy; replicate from where it came from');
  if ($snapshotName !== '' && (!$isSnap || empty($items[$relPath]['snaps'][$snapshotName]['ro']))) failWithError('Pick a read-only snapshot');

  // A snapshot taken for this gets the period of the replication schedule, else daily.
  $target = $_POST['target'] ?? '';
  $suffix = SUFFIX['daily'];
  foreach (readSchedules()['repls'] as $replication)
    if ($replication['pool'] === $pool && $replication['rel'] === $relPath && $replication['target'] === $target) $suffix = SUFFIX[intervalPeriod($replication['every'])];

  if ($remoteParts = parseRemoteTarget($target)) {
    [$serverName, $remotePool] = $remoteParts;
    $server = findSendServer($serverName) ?? failWithError("No remote server $serverName");
    if (!isValidPool($remotePool)) failWithError("Pick a pool on $serverName");
    try { localPublicKey(); } catch (RuntimeException $error) { failWithError($error->getMessage()); }
    $argv = ['replicate-remote', $fs, $pool, $rootDataset ?? '-', $relPath, $server['name'], $server['host'], (string)$server['port'], $remotePool, $suffix, $snapshotName];
  } else {
    if (($pools[$target]['fs'] ?? '') != $fs || $target == $pool) failWithError("$target is not a $fs pool");
    $argv = $fs == 'zfs' ? ['replicate', $fs, $rootDataset, $relPath, $pools[$target]['z'], $suffix, $snapshotName] : ['replicate', $fs, $pool, $relPath, $target, $suffix, $snapshotName];
  }
  if (!TASK) startTask(['cmd' => 'replicate', 'pool' => $pool, 'rel' => $relPath, 'target' => $target, 'snap' => $snapshotName]);
  $argv[0] = SCRIPTS."/$argv[0]";
  putenv('SB_SAME='.countSameTargets($pool, $relPath, $target));
  runOrFail($argv, true);
  // The other scripts keep the base themselves.
  if (!$remoteParts && $fs == 'zfs') {
    $items = listPool($rootPath, $rootDataset, $fs, false);
    markSharedSnapshots($items, [$target => $pools[$target]], $pool, $fs, $rootPath);
    zfsHoldBase($items, $pools, $pool, $relPath, $target);
  }
  sendReply(['msg' => "Replicated $relPath".($snapshotName === '' ? '' : "@$snapshotName").' to '.($remoteParts ? "$serverName/$remotePool" : $target)]);
}
