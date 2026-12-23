<?php
// Marks for the file browser: what is a dataset, subvolume or snapshot in
// the folder shown, and what its Action menu offers there.
// Included by actions.php, which has checked the pool and listed it ($items).
shares($items, $pools, $pool, $fs, $top);

$marks = [];    // full path => kind
$snaps = [];    // mount => its snapshots, oldest first (Restore and History apply)
$away = [];     // mount => btrfs copies on other pools
$ro = [];       // read-only paths, shown with a lock
$rels = [];     // mount => name in the pool, for Take snapshot and Replicate
$at = [];       // mount => the snapshot it was made from (newer = Fast forward)
$prev = [];     // mount => what a zfs rollback set aside, for Revert
$received = []; // where a received one would be => its ghost row, with Restore

if ($fs == 'btrfs' && is_dir("$top/.snapshots")) $marks["$top/.snapshots"] = 'store';
foreach ($items as $rel => $it) {
  $mnt = $it['mnt'];
  foreach ($it['snaps'] as $n => $sn) {
    if (!$sn['path']) continue;
    $marks[$sn['path']] = 'snapshot';
    if (!empty($sn['ro'])) $ro[] = $sn['path'];
    if (!$mnt) continue;
    $snaps[$mnt][] = ['name' => $n, 'path' => $sn['path'], 'used' => $sn['used'], 'created' => $sn['created'],
      'taken' => $sn['taken']];
  }
  if (!$mnt) {
    // Fetched: where it is of, unless that is live (then: on the pool tab).
    $of = $it['fetched'] ?? null;
    if ($of !== null) $place = isset($items[$of]) ? null : "$top/$of";
    else $place = $fs == 'zfs' ? $it['mp'] ?? null : "$top/$rel";
    if ($place && !empty($it['recv']) && $it['snaps']) $received[$place] = ghost($rel, $it, $pool, $place);
    continue;
  }
  if ($rel !== '') $marks[$mnt] = $fs == 'zfs' ? 'dataset' : 'subvolume';
  if (!empty($it['ro'])) $ro[] = $mnt;
  if (!empty($it['away'])) $away[$mnt] = copies_away($it);
  if (empty($it['recv']) && $rel !== '.snapshots') $rels[$mnt] = $rel;
  if (isset($it['at'])) $at[$mnt] = $it['at'];
}
foreach ($items as $rel => $it) {
  $live = isset($it['prev']) ? $items[$it['prev']]['mnt'] ?? null : null;
  if ($live) $prev[$live] ??= (string)$rel;
}

reply([
  'pool' => $pool,
  'pools' => array_keys($pools),
  'fs' => $fs,
  'marks' => (object)($marks + child_kinds($_POST['path'] ?? '')),
  'snapped' => array_keys($snaps + $away),
  'snaps' => (object)$snaps,
  'away' => (object)$away,
  'ro' => $ro,
  'rels' => (object)$rels,
  'received' => (object)$received,
  'at' => (object)$at,
  'prev' => (object)$prev,
  'destructive' => settings()['destructive'],
  'targets' => local_targets($pools, $pool),
  'remotes' => (object)remote_targets($fs),
]);

// copies_away: the copies of $it on other pools, for the snapshot pickers.
// here is this pool's name for the same snapshot, when it has one.
function copies_away($it) {
  $list = [];
  foreach ($it['away'] ?? [] as $key => $copy) {
    $here = array_filter($it['snaps'], fn($sn) => ($sn['as'][$copy['pool']] ?? null) === $copy['name']);
    $list[] = ['key' => (string)$key, 'name' => $copy['name'], 'pool' => $copy['pool'], 'created' => $copy['created'],
      'taken' => $copy['created'], 'here' => array_key_first($here)];
  }
  return $list;
}
// ghost: a received subvolume/dataset with nothing writable at $place, its
// place. in is the folder that shows it: the one it would be in, or the closest
// above that is there. Copies from a remote server are in a folder of that
// server's name, which is often only there once something is restored.
function ghost($rel, $it, $pool, $place) {
  $in = dirname($place);
  while (!is_dir($in)) $in = dirname($in);
  $peers = $list = [];
  foreach ($it['snaps'] as $n => $sn) {
    foreach ($sn['peers'] ?? [] as $peer) $peers["$peer/$rel"] = 1;
    $list[] = ['key' => (string)$n, 'name' => $n, 'pool' => $pool, 'created' => $sn['created'], 'taken' => $sn['taken']];
  }
  $from = empty($it['from']) ? array_keys($peers) : [$it['from']];
  return ['rel' => $rel, 'fetched' => $it['fetched'] ?? null, 'in' => $in, 'from' => $from, 'snaps' => array_merge($list, copies_away($it))];
}
