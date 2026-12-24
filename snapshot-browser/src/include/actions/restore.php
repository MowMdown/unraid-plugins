<?php
// Import Subvolume, Clone Dataset: a received or deleted one, as a new one.
// Included by actions.php, which has checked the pool and listed it ($items).
switch ($cmd) {
case 'restorevol':
  // Make a writable copy of a received (or deleted) subvolume/dataset from one
  // of its snapshots. The received snapshots are left alone, so replication
  // into them keeps working.
  if (empty($items[$rel]['recv'])) fail($fs == 'zfs' ? 'Not a received dataset' : 'Not a received or deleted subvolume');
  if (!$isSnap && !$aw) fail('Unknown snapshot');
  if ($fs == 'zfs') {
    $new = trim($new, '/');
    if (!valid_rel($new)) fail('Bad name');
    if ($h = taken($items, $new)) fail($h);
    must(['zfs', 'clone', '-p', '-o', 'readonly=off', '-o', 'canmount=on', "$ds@$snap", "$z/$new"]);
    reply(['msg' => "Created $z/$new from $snap"]);
  }
  // Restoring the subvolume around it left an empty folder in its place.
  if (is_dir($path) && !is_link($path)) @rmdir($path);
  if (file_exists($path)) fail("$path already exists");
  // From a copy on another pool it is received first, which can take a while:
  // that runs as a task.
  if ($aw && !TASK) task(['cmd' => 'restorevol', 'pool' => $pool, 'rel' => $rel, 'snap' => $snap]);
  $remote = server_of($items[$rel]['from'] ?? '') !== null;
  parents($top, $rel, $remote ? null : "$top/.snapshots");
  if ($aw) $snap = pull($items, $pools, $pool, $fs, $top, $rel, $aw);
  if ($e = snap_into("$top/.snapshots/$rel/$snap", $path)) fail($e);
  reply(['msg' => "Created $path from $snap".($aw ? " (copied back from {$aw['pool']})" : '')]);
}
