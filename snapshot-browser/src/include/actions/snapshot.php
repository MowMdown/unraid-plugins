<?php
// Snapshots: take, rename, hold/release, delete.
// Included by actions.php, which has checked the pool and listed it ($items).
// tidy drops an orphan's .snapshots folder (and empty ones above it)
// once its last snapshot is gone.
function tidy($top, $items, $rel) {
  if (empty($items[$rel]['orphan'])) return;
  for ($d = "$top/.snapshots/$rel"; $d != "$top/.snapshots" && is_dir($d) && @rmdir($d); $d = dirname($d));
}

switch ($cmd) {
case 'snapshot':
case 'snapshots':
  // rel, or rels as JSON [rel, ...]: all get the same name and options.
  // recursive also takes everything nested inside (zfs child datasets,
  // btrfs nested subvolumes), except received copies, which a new
  // snapshot would stop taking incremental replication. zfs takes them
  // all in one atomic command; btrfs one by one (it has no recursive
  // snapshot). Failures are reported and the rest still go.
  $rels = $cmd == 'snapshot' ? [$rel] : json_decode($_POST['rels'] ?? '', true);
  if (!is_array($rels) || !$rels) fail('Nothing selected');
  $name = $new !== '' ? $new : 'manual_'.stamp();
  if (!valid_snap($name)) fail('Bad snapshot name');
  $ok = fn($r) => isset($items[$r]) && empty($items[$r]['recv']) && !($fs == 'btrfs' && $r == '.snapshots');
  $todo = [];
  $failed = [];
  foreach ($rels as $r) {
    $r = (string)$r;
    if (!$ok($r)) { $failed[] = ($r === '' ? $pool : $r).': '.(!empty($items[$r]['recv']) ? 'received copy, not snapshotted' : 'unknown item'); continue; }
    $todo[$r] = 1;
    if (!empty($_POST['recursive']))
      foreach ($items as $k => $_) if ($k !== '' && ($r === '' || strpos($k, "$r/") === 0) && $ok($k)) $todo[$k] = 1;
  }
  $names = [];
  foreach (array_keys($todo) as $r) {
    $r = (string)$r;
    $label = $r === '' ? $pool : $r;
    if (isset($items[$r]['snaps'][$name])) { $failed[] = "$label: $name already exists"; continue; }
    if ($fs == 'zfs') { $names[] = ($r === '' ? $z : "$z/$r")."@$name"; continue; }
    // The top level goes in .snapshots/.root; its snapshot skips nested subvolumes.
    $argv = ['btrfs', 'subvolume', 'snapshot'];
    if (!empty($_POST['readonly'])) $argv[] = '-r';
    array_push($argv, $r === '' ? $top : "$top/$r", snapdir($top, $r)."/$name");
    [$rc, , $err] = run($argv);
    if ($rc != 0) $failed[] = "$label: ".trim($err);
  }
  if ($names) {
    [$rc, , $err] = run(array_merge(['zfs', 'snapshot'], $names));
    if ($rc != 0) $failed[] = trim($err);
  }
  if ($cmd == 'snapshot' && $failed && count($todo) <= 1) fail(implode("\n", $failed));
  reply(['ok' => true, 'failed' => $failed, 'count' => count($todo) - count($failed)]);

case 'renamesnap':
  if (!$isSnap) fail('Unknown snapshot');
  if (!valid_snap($new)) fail('Bad snapshot name');
  if (isset($items[$rel]['snaps'][$new])) fail("$new already exists");
  if ($fs == 'zfs') must(['zfs', 'rename', "$ds@$snap", "$ds@$new"]);
  else {
    $old = $items[$rel]['snaps'][$snap]['path'];
    if (!@rename($old, dirname($old)."/$new")) fail('Rename failed');
  }
  break;

case 'hold':
case 'release':
case 'releasesent':
  // zfs only: a held snapshot can't be destroyed. Release removes every
  // hold on it, whoever put it there (the page names them first), but the
  // replication's: those go with releasesent.
  if ($fs != 'zfs') fail('Only zfs snapshots can be held');
  if (!$isSnap) fail('Unknown snapshot');
  if ($cmd == 'hold') must(['zfs', 'hold', HOLD_TAG, "$ds@$snap"]);
  else foreach ($items[$rel]['snaps'][$snap]['holds'] ?? [] as $t)
    if ((bool)sent_holds([$t]) === ($cmd == 'releasesent')) must(['zfs', 'release', $t, "$ds@$snap"]);
  break;

case 'deletesnap':
  if (!$isSnap) fail('Unknown snapshot');
  if ($h = $items[$rel]['snaps'][$snap]['holds'] ?? []) fail('This snapshot is '.held_why($h));
  if ($fs == 'zfs') must(['zfs', 'destroy', "$ds@$snap"]);
  else {
    must(['btrfs', 'subvolume', 'delete', $items[$rel]['snaps'][$snap]['path']]);
    if (count($items[$rel]['snaps']) == 1) tidy($top, $items, $rel);
  }
  break;

case 'deletesnaps':
  // Batch delete: list is JSON [{rel, snap}, ...]. Each one is checked
  // against the listing; failures are reported and the rest still go.
  $list = json_decode($_POST['list'] ?? '', true);
  if (!is_array($list) || !$list) fail('Nothing selected');
  $failed = [];
  foreach ($list as $x) {
    $r = (string)($x['rel'] ?? ''); $s = (string)($x['snap'] ?? '');
    $label = ($r === '' ? $pool : $r)." @ $s";
    if (!isset($items[$r]['snaps'][$s])) { $failed[] = "$label: unknown snapshot"; continue; }
    if ($h = $items[$r]['snaps'][$s]['holds'] ?? []) { $failed[] = "$label: ".held_why($h); continue; }
    $argv = $fs == 'zfs' ? ['zfs', 'destroy', ($r === '' ? $z : "$z/$r")."@$s"] : ['btrfs', 'subvolume', 'delete', $items[$r]['snaps'][$s]['path']];
    [$rc, , $err] = run($argv);
    if ($rc != 0) $failed[] = "$label: ".trim($err);
    else unset($items[$r]['snaps'][$s]);
  }
  foreach ($items as $r => $it) if (!$it['snaps']) tidy($top, $items, $r);
  reply(['ok' => true, 'failed' => $failed]);
}
