<?php
// Restore a received or deleted subvolume/dataset as a new one.
// Included by actions.php, which has checked the pool and listed it ($items).
switch ($cmd) {
case 'restorevol':
  // Make a writable copy of a received (or deleted) subvolume/dataset
  // from one of its snapshots, on this pool. The received snapshots are
  // left alone, so replication into them keeps working.
  if (empty($items[$rel]['recv'])) fail('Not a received '.($fs == 'zfs' ? 'dataset' : 'subvolume'));
  // From a copy on another pool it is received first, which can take a
  // while: that runs as a task.
  if (!$isSnap && !$aw) fail('Unknown snapshot');
  if ($fs == 'zfs') {
    $new = trim($new, '/');
    if (!valid_rel($new)) fail('Bad name');
    if ($h = held($items, $new)) fail($h);
    if (!$aw) {
      must(['zfs', 'clone', '-p', '-o', 'readonly=off', '-o', 'canmount=on', "$ds@$snap", "$z/$new"]);
      reply(['msg' => "Created $z/$new from $snap"]);
    }
    if (!TASK) task(['cmd' => 'restorevol', 'pool' => $pool, 'rel' => $rel, 'snap' => $snap, 'name' => $new]);
    out("Receiving {$aw['ds']}@{$aw['name']} from {$aw['pool']}...\n");
    if (strpos($new, '/') !== false) must(['zfs', 'create', '-p', "$z/".dirname($new)]);
    [$rc, $err] = pipe(['zfs', 'send', "{$aw['ds']}@{$aw['name']}"], ['zfs', 'recv', "$z/$new"]);
    if ($rc != 0) fail("Could not receive it: $err");
    reply(['msg' => "Created $z/$new from {$aw['name']} on {$aw['pool']}"]);
  }
  if (file_exists($path)) fail("$path already exists");
  if ($aw && !TASK) task(['cmd' => 'restorevol', 'pool' => $pool, 'rel' => $rel, 'snap' => $snap]);
  // Missing folders above it are made like snapdir does, from the snapshot's.
  $parts = explode('/', $rel);
  for ($i = 1, $d = $top; $i < count($parts); $i++) {
    $d .= '/'.$parts[$i - 1];
    if (!is_dir($d) && !@mkdir($d, 0755)) fail("Cannot create $d");
  }
  if ($aw) {
    $snap = pull($items, $pools, $pool, $fs, $top, $rel, $aw);
    $src = snapdir($top, $rel)."/$snap";
  } else $src = $items[$rel]['snaps'][$snap]['path'];
  must(['btrfs', 'subvolume', 'snapshot', $src, $path]);
  reply(['msg' => "Created $path from $snap".($aw ? " (copied back from {$aw['pool']})" : '')]);
}
