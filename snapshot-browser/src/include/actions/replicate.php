<?php
// Replicate a subvolume/dataset to another pool (runs as a task).
// Included by actions.php, which has checked the pool and listed it ($items).
switch ($cmd) {
case 'replicate':
  if (!$isItem || $rel === '') fail('Pick a dataset or subvolume, not the pool root');
  if (file_exists(STOPPING)) fail('The array is stopping');
  if (!empty($items[$rel]['recv'])) fail('This is a received copy; replicate from where it came from');
  $target = $_POST['target'] ?? '';
  if (($pools[$target]['fs'] ?? '') != $fs || $target == $pool) fail("$target is not a $fs pool");
  // zfs works on dataset names, btrfs on paths under /mnt.
  $args = $fs == 'zfs' ? [$fs, $z, $rel, $pools[$target]['z']] : [$fs, $pool, $rel, $target];
  // An autosnap it takes is marked with the period of this pair's
  // replication schedule, daily when there is none.
  $every = 'daily';
  foreach (schedules()['repls'] as $r) if ($r['pool'] === $pool && $r['rel'] === $rel && $r['target'] === $target) $every = $r['every'];
  $args[] = SUFFIX[$every];
  if (!TASK) task(['cmd' => 'replicate', 'pool' => $pool, 'rel' => $rel, 'target' => $target]);
  must(array_merge([REPLICATE], $args), true);
  reply(['msg' => "Replicated $rel to $target"]);
}
