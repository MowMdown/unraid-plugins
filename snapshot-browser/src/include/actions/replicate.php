<?php
// Replicate a subvolume/dataset to another pool, or a remote server
// (runs as a task).
// Included by actions.php, which has checked the pool and listed it ($items).
if (!$isItem || $rel === '') fail('Pick a dataset or subvolume, not the pool root');
if (file_exists(STOPPING)) fail('The array is stopping');
if (!empty($items[$rel]['recv'])) fail('This is a received copy; replicate from where it came from');
// snap: one snapshot picked to be sent (a manual one, say).
if ($snap !== '' && (!$isSnap || empty($items[$rel]['snaps'][$snap]['ro']))) fail('Pick a read-only snapshot');

// An autosnap the script takes is marked with the period of this pair's
// replication schedule, daily when there is none.
$target = $_POST['target'] ?? '';
$suffix = SUFFIX['daily'];
foreach (schedules()['repls'] as $r)
  if ($r['pool'] === $pool && $r['rel'] === $rel && $r['target'] === $target) $suffix = SUFFIX[every_period($r['every'])];

if ($remote = remote_target($target)) {
  [$server, $rpool] = $remote;
  $d = remote_send($server) ?? fail("No remote server $server");
  if (!valid_pool($rpool)) fail("Pick a pool on $server");
  try { own_key(); } catch (RuntimeException $e) { fail($e->getMessage()); }
  $argv = ['replicate-remote', $fs, $pool, $z ?? '-', $rel, $d['name'], $d['host'], (string)$d['port'], $rpool, $suffix, $snap];
} else {
  if (($pools[$target]['fs'] ?? '') != $fs || $target == $pool) fail("$target is not a $fs pool");
  // zfs works on dataset names, btrfs on paths under /mnt.
  $argv = $fs == 'zfs' ? ['replicate', $fs, $z, $rel, $pools[$target]['z'], $suffix, $snap] : ['replicate', $fs, $pool, $rel, $target, $suffix, $snap];
}
if (!TASK) task(['cmd' => 'replicate', 'pool' => $pool, 'rel' => $rel, 'target' => $target, 'snap' => $snap]);
$argv[0] = SCRIPTS."/$argv[0]";
putenv('SB_SAME='.same_name($pool, $rel, $target));
must($argv, true);
// The other scripts keep the base themselves.
if (!$remote && $fs == 'zfs') {
  $items = listing($top, $z, $fs, false);
  shares($items, [$target => $pools[$target]], $pool, $fs, $top);
  hold_base($items, $pools, $pool, $rel, $target);
}
reply(['msg' => "Replicated $rel".($snap === '' ? '' : "@$snap").' to '.($remote ? "$server/$rpool" : $target)]);
