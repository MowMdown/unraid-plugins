<?php
// The pool tables: one pool's subvolumes/datasets and snapshots.
// Included by actions.php, which has checked the pool and listed it ($items).

// Leave out what the settings hide; their snapshots go with them.
$set = settings() + ['docker' => docker_dir($pool)];
$count = count($items);
$items = array_filter($items, fn($r) => !hidden((string)$r, $set), ARRAY_FILTER_USE_KEY);
$hiddenCount = $count - count($items);
shares($items, $pools, $pool, $fs, $top);
policies($items, $pools, $pool);

reply([
  'fs' => $fs,
  'items' => $items,
  'hidden' => $hiddenCount,
  'folders' => (object)(empty($_POST['folders']) ? [] : plain_folders($items, $set)),
  // btrfs .snapshots is a subvolume too; shown, but only to browse.
  'store' => $fs == 'btrfs' && is_dir("$top/.snapshots") ? "$top/.snapshots" : null,
  'quota' => $fs == 'btrfs' ? quota_state($top) : null,
  'destructive' => $set['destructive'],
  // Where Replicate can send to: pools here, and on remote servers.
  'targets' => local_targets($pools, $pool),
  'remotes' => (object)remote_targets($fs),
]);

// policies gives each item a snapshot schedule covers its policy: the name, the
// counts it keeps, and off when that schedule is off. Received copies, what a
// rollback set aside and .snapshots are never covered. On a pool left to sanoid
// it is what sanoid.conf says; one that can't be read shows on the Schedules tab.
function policies(&$items, $pools, $pool) {
  $z = $pools[$pool]['z'];
  $jobs = $sanoid = [];
  if (by_sanoid($pool, $pools)) {
    try { $sanoid = sanoid_policies(array_map(fn($rel) => zname($z, (string)$rel), array_keys($items))); }
    catch (RuntimeException $e) { return; }
  } else $jobs = schedules()['jobs'];
  foreach ($items as $rel => &$it) {
    if ($rel === '.snapshots' || !empty($it['recv']) || isset($it['prev'])) continue;
    $name = zname($z, (string)$rel);
    if (isset($sanoid[$name])) $it['policy'] = $sanoid[$name];
    $job = schedule_of($jobs, $pool, (string)$rel);
    if ($job) $it['policy'] = ['name' => $job['policy'], 'keep' => $job['keep'], 'off' => !$job['enabled']];
  }
}

// plain_folders (Show folders): rel => the plain folders right inside it, to
// convert.
function plain_folders($items, $set) {
  $folders = [];
  foreach ($items as $rel => $it) {
    if (!$it['mnt'] || !empty($it['recv']) || $rel === '.snapshots') continue;
    $kinds = child_kinds($it['mnt']);
    foreach (scandir($it['mnt']) ?: [] as $e) {
      $dir = "$it[mnt]/$e";
      $k = $rel === '' ? $e : "$rel/$e";
      if ($e[0] == '.' || isset($items[$k]) || hidden($k, $set) || is_link($dir) || !is_dir($dir) || isset($kinds[$dir])) continue;
      $folders[$rel][] = $e;
    }
  }
  return $folders;
}
