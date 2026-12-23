<?php
// Schedules tab: list, save, run now / preview.
// Included by actions.php before any pool is picked.
if ($cmd == 'schedules') {
  // The Schedules tab: policies and jobs, what can be scheduled on each
  // pool (not received copies or excluded ones), the exclusions and the
  // end of the log.
  $set = settings();
  $can = [];
  foreach ($pools as $id => $p) {
    $rels = [];
    // A pool that cannot be listed is marked bad, with nothing to schedule,
    // so the others can still be edited.
    $its = try_listing("/mnt/$id", $p['z'], $p['fs'], false);
    foreach ($its ?? [] as $k => $it) {
      $k = (string)$k;
      if ($k === '.snapshots' || !empty($it['recv']) || isset($it['prev']) || hidden($k, $set)) continue;
      $rels[] = $k;
    }
    sort($rels, SORT_NATURAL | SORT_FLAG_CASE);
    $can[$id] = ['fs' => $p['fs'], 'rels' => $rels, 'bad' => $its === null];
  }
  uksort($can, fn($a, $b) => strnatcasecmp(basename($a), basename($b)));
  $log = @file('/var/log/snapshot-browser-autosnap.log', FILE_IGNORE_NEW_LINES) ?: [];
  // Replication results (scripts/autorepl), and the one running now.
  $replstate = @json_decode(@file_get_contents('/var/run/snapshot-browser-autorepl.json'), true) ?: [];
  $running = '';
  $lock = @fopen('/var/run/snapshot-browser-autorepl.lock', 'r');
  if ($lock && !flock($lock, LOCK_SH | LOCK_NB))
    $running = trim((string)@file_get_contents('/var/run/snapshot-browser-autorepl.running'));
  reply(schedules() + ['pools' => (object)$can,
    'defaults' => array_map('keep_counts', POLICIES), 'settings' => $set, 'log' => array_slice($log, -200),
    'replstate' => (object)$replstate, 'replrunning' => $running,
    // Remote servers' pools by kind: remote:<server>:<pool> => <server>/<pool>.
    'remotes' => ['btrfs' => (object)remote_targets('btrfs'), 'zfs' => (object)remote_targets('zfs')]]);
}
if ($cmd == 'saveschedules') {
  $lists = array_map(fn($k) => json_decode($_POST[$k] ?? '[]', true) ?: [], ['policies', 'jobs', 'repls']);
  try { save_schedules(...$lists); } catch (RuntimeException $e) { fail($e->getMessage()); }
  reply(['ok' => true] + schedules());
}
if ($cmd == 'runschedule') {
  // Run now (or preview) one saved schedule; replies with what it did.
  $job = (string)($_POST['job'] ?? '');
  if (!in_array($job, array_map(fn($j) => label($j['pool'], $j['rel']), schedules()['jobs']), true)) fail("No saved schedule $job");
  if (file_exists(STOPPING)) fail('The array is stopping');
  $argv = [SCRIPTS.'/autosnap', '--job', $job];
  if (!empty($_POST['dry'])) $argv[] = '--dry-run';
  [$rc, $out, $err] = run($argv);
  reply(['ok' => $rc == 0, 'out' => trim($out."\n".$err)]);
}
if ($cmd == 'runrepl') {
  // Preview a saved replication schedule (waits for the answer), or start
  // it now in the background: a send can take hours.
  $job = (string)($_POST['job'] ?? '');
  if (!in_array($job, array_map('repl_key', schedules()['repls']), true)) fail("No saved replication $job");
  if (file_exists(STOPPING)) fail('The array is stopping');
  $script = SCRIPTS.'/autorepl';
  if (!empty($_POST['dry'])) {
    [$rc, $out, $err] = run([$script, '--job', $job, '--dry-run']);
    reply(['ok' => $rc == 0, 'out' => trim($out."\n".$err)]);
  }
  exec('setsid '.escapeshellarg($script).' --quiet --job '.escapeshellarg($job).' >/dev/null 2>&1 &');
  reply(['ok' => true]);
}
