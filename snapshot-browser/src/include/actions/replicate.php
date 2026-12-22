<?php
// Replicate a subvolume/dataset to another pool, or a paired server
// (runs as a task).
// Included by actions.php, which has checked the pool and listed it ($items).
switch ($cmd) {
case 'replicate':
  if (!$isItem || $rel === '') fail('Pick a dataset or subvolume, not the pool root');
  if (file_exists(STOPPING)) fail('The array is stopping');
  if (!empty($items[$rel]['recv'])) fail('This is a received copy; replicate from where it came from');
  // One snapshot picked to be sent (a manual one, say), not a received copy.
  if ($snap !== '' && (!$isSnap || empty($items[$rel]['snaps'][$snap]['ro']))) fail('Pick a read-only snapshot');
  $target = $_POST['target'] ?? '';
  $every = 'daily';
  foreach (schedules()['repls'] as $r) if ($r['pool'] === $pool && $r['rel'] === $rel && $r['target'] === $target) $every = $r['every'];
  // remote:<server>:<its pool>: a paired server (include/remote.php).
  if (strpos($target, 'remote:') === 0) {
    require_once dirname(__DIR__).'/remote.php';
    [, $server, $rpool] = explode(':', $target, 3) + ['', '', ''];
    $d = remote_send($server) ?? fail("No paired server $server");
    if (!preg_match('#^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)?$#', $rpool)) fail('Pick a pool on '.$server);
    try { own_key(); } catch (RuntimeException $e) { fail($e->getMessage()); }
    if (!TASK) task(['cmd' => 'replicate', 'pool' => $pool, 'rel' => $rel, 'target' => $target, 'snap' => $snap]);
    must([REPLICATE.'-remote', $fs, $pool, $fs == 'zfs' ? $z : '-', $rel, $d['name'], $d['host'], (string)$d['port'], $rpool, SUFFIX[$every], $snap], true);
    reply(['msg' => "Replicated $rel".($snap === '' ? '' : "@$snap")." to $server/$rpool"]);
  }
  if (($pools[$target]['fs'] ?? '') != $fs || $target == $pool) fail("$target is not a $fs pool");
  // zfs works on dataset names, btrfs on paths under /mnt.
  $args = $fs == 'zfs' ? [$fs, $z, $rel, $pools[$target]['z']] : [$fs, $pool, $rel, $target];
  // An autosnap it takes is marked with the period of this pair's
  // replication schedule ($every), daily when there is none.
  array_push($args, SUFFIX[$every], $snap);
  if (!TASK) task(['cmd' => 'replicate', 'pool' => $pool, 'rel' => $rel, 'target' => $target, 'snap' => $snap]);
  must(array_merge([REPLICATE], $args), true);
  reply(['msg' => "Replicated $rel".($snap === '' ? '' : "@$snap")." to $target"]);
}
