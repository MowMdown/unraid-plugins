<?php
// Snapshots: take, rename, hold/release, delete.
// Included by actions.php, which has checked the pool and listed it ($items).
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
  $ok = fn($r) => isset($items[$r]) && empty($items[$r]['recv']) && !isset($items[$r]['prev']) && !($fs == 'btrfs' && $r == '.snapshots');
  $todo = [];
  $failed = [];
  foreach ($rels as $r) {
    $r = (string)$r;
    if (!$ok($r)) {
      if (isset($items[$r]['prev'])) $why = 'set aside by a rollback, not snapshotted';
      else $why = empty($items[$r]['recv']) ? 'unknown item' : 'received copy, not snapshotted';
      $failed[] = ($r === '' ? $pool : $r).": $why";
      continue;
    }
    $todo[$r] = 1;
    if (!empty($_POST['recursive']))
      foreach ($items as $k => $_) if ($k !== '' && ($r === '' || strpos($k, "$r/") === 0) && $ok($k)) $todo[$k] = 1;
  }
  $unknown = count($failed);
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
  reply(['ok' => true, 'failed' => $failed, 'count' => count($todo) - (count($failed) - $unknown)]);

case 'renamesnap':
  if (!$isSnap) fail('Unknown snapshot');
  if (!valid_snap($new)) fail('Bad snapshot name');
  if (isset($items[$rel]['snaps'][$new])) fail("$new already exists");
  if ($fs == 'zfs') must(['zfs', 'rename', "$ds@$snap", "$ds@$new"]);
  else {
    // The name is the hold, so another name would end it unnoticed.
    if (is_held_name($snap) && !is_held_name($new)) fail('This snapshot is held: release it first');
    rename_btrfs($items[$rel]['snaps'][$snap]['path'], $new);
  }
  break;

case 'hold':
case 'release':
case 'releasesent':
  // btrfs: by its name, see holds.php. zfs: Release removes every hold on it,
  // whoever put it there (the page names them first), but the replication's:
  // those go with releasesent.
  if (!$isSnap) fail('Unknown snapshot');
  if ($fs == 'btrfs') {
    if ($cmd == 'releasesent') fail('Only zfs has holds for replication');
    if (is_held_name($snap) === ($cmd == 'hold')) fail($cmd == 'hold' ? "$snap is already held" : "$snap is not held");
    $new = $cmd == 'hold' ? held_name($snap) : released_name($snap);
    if (isset($items[$rel]['snaps'][$new])) fail("$new already exists");
    rename_btrfs($items[$rel]['snaps'][$snap]['path'], $new);
  } elseif ($cmd == 'hold') must(['zfs', 'hold', HOLD_TAG, "$ds@$snap"]);
  else foreach ($items[$rel]['snaps'][$snap]['holds'] ?? [] as $t)
    if ((sent_to($t) !== null) === ($cmd == 'releasesent')) must(['zfs', 'release', $t, "$ds@$snap"]);
  break;

case 'deletesnap':
  if (!$isSnap) fail('Unknown snapshot');
  if ($h = $items[$rel]['snaps'][$snap]['holds'] ?? []) fail('This snapshot is '.held_why($h));
  must(delete_snap($fs, $z, $rel, $snap, $items[$rel]['snaps'][$snap]));
  if ($fs == 'btrfs' && !$isItem && count($items[$rel]['snaps']) == 1) tidy($top, $rel);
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
    [$rc, , $err] = run(delete_snap($fs, $z, $r, $s, $items[$r]['snaps'][$s]));
    if ($rc != 0) $failed[] = "$label: ".trim($err);
    else unset($items[$r]['snaps'][$s]);
  }
  foreach ($items as $r => $it) if (!$it['snaps'] && !empty($it['orphan'])) tidy($top, $r);
  reply(['ok' => true, 'failed' => $failed]);
}

function rename_btrfs($path, $new) {
  if (!@rename($path, dirname($path)."/$new")) fail('Rename failed');
}
