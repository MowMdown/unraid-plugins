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
    $hide = $set + ['docker' => docker_dir($id)];
    $rels = [];
    // A pool that cannot be listed is marked bad, with nothing to schedule,
    // so the others can still be edited.
    $its = try_listing("/mnt/$id", $p['z'], $p['fs'], false);
    foreach ($its ?? [] as $k => $it) {
      $k = (string)$k;
      if ($k === '.snapshots' || !empty($it['recv']) || isset($it['prev']) || is_making($k) || hidden($k, $hide)) continue;
      $rels[] = $k;
    }
    sort($rels, SORT_NATURAL | SORT_FLAG_CASE);
    $can[$id] = ['fs' => $p['fs'], 'rels' => $rels, 'bad' => $its === null];
  }
  $wrong = null;  // why sanoid.conf can't be used
  try { sanoid_policies([]); }
  catch (RuntimeException $e) { $wrong = $e->getMessage(); }
  uksort($can, fn($a, $b) => strnatcasecmp(basename($a), basename($b)));
  $log = @file('/var/log/snapshot-browser-autosnap.log', FILE_IGNORE_NEW_LINES) ?: [];
  // Replication results (scripts/autorepl), and those running now.
  $replstate = @json_decode(@file_get_contents('/var/run/snapshot-browser-autorepl.json'), true) ?: [];
  $running = array_values(array_filter(array_map('repl_key', schedules()['repls']), 'repl_running'));
  reply(schedules() + ['pools' => (object)$can,
    'defaults' => array_map('keep_counts', POLICIES), 'settings' => $set, 'log' => array_slice($log, -200),
    // Left to sanoid, which isn't there to run. With no timer it is run by the user, from anywhere.
    'sanoidgone' => $set['sanoid'] && $set['sanoid_cron'] !== '' && !sanoid_bin(),
    'sanoidwrong' => $wrong, 'replstate' => (object)$replstate, 'replrunning' => $running,
    // Remote servers' pools by kind: remote:<server>:<pool> => <server>/<pool>.
    'remotes' => ['btrfs' => (object)remote_targets('btrfs'), 'zfs' => (object)remote_targets('zfs')]]);
}
if ($cmd == 'saveschedules') {
  $lists = array_map('posted', ['policies', 'jobs', 'repls']);
  $was = schedules()['repls'];
  try { save_schedules(...$lists); } catch (RuntimeException $e) { fail($e->getMessage()); }
  release_bases($was, schedules()['repls'], $pools);
  if (!repl_cron_file()) fail('Cannot save the cron schedules');
  update_cron();
  reply(['ok' => true] + schedules());
}
if ($cmd == 'sanoid') {
  // Which zfs pools leave their snapshots to sanoid, where its sanoid.conf is,
  // and when it and the scheduled snapshots and replications run. One that isn't
  // mounted now stays as it was.
  $set = settings();
  $conf = trim((string)($_POST['conf'] ?? '')) ?: SANOID_CONF;
  if (!sanoid_conf_ok($conf)) fail('Give the full path of a file named sanoid.conf');
  $cron = preg_replace('/\s+/', ' ', trim((string)($_POST['cron'] ?? '')));
  if ($cron !== '' && !cron_ok($cron)) fail('Give the cron schedule as five fields of numbers, * / - and , such as '.SANOID_CRON);
  if ($cron !== '' && !check_ok($cron)) fail('Cannot be less than 5 minutes');
  $picked = array_filter(posted('pools'), 'is_string');
  foreach ($picked as $id) {
    if (isset($pools[$id]) ? $pools[$id]['fs'] != 'zfs' : !in_array($id, $set['sanoid'], true)) fail("$id is not a zfs pool");
  }
  // Not without one: then nothing would take its snapshots.
  if (array_diff($picked, $set['sanoid']) && !is_readable($conf)) fail("$conf is not there. Set up sanoid first");
  if ($picked) {
    try { $strays = sanoid_strays($conf, $picked, $pools); }
    catch (RuntimeException $e) { fail($e->getMessage()); }
    if ($strays) fail("$conf also covers ".implode(', ', $strays).'. Set it to sanoid too, or take it out of the file');
  }
  if (!save_settings(['sanoid' => array_values(array_unique($picked)), 'sanoid_conf' => $conf, 'sanoid_cron' => $cron] + $set)) fail('Cannot save settings');
  if (!check_cron_file() || !sanoid_cron_file()) fail('Cannot save the cron schedule');
  update_cron();
  reply(['ok' => true]);
}
if ($cmd == 'sanoidconf' || $cmd == 'savesanoidconf') {
  // The editor of sanoid.conf (the saved path). was: the md5 of the text it was
  // opened with, so a change made elsewhere since is not lost.
  $conf = settings()['sanoid_conf'];
  try {
    $text = sanoid_read($conf);
    if ($cmd == 'savesanoidconf') {
      if (md5($text) !== ($_POST['was'] ?? '')) fail("$conf was changed since you opened it. Copy your changes, then open it again");
      $text = rtrim(str_replace(["\r\n", "\r"], "\n", (string)($_POST['text'] ?? '')))."\n";
      sanoid_check($text, $conf);
      sanoid_write($conf, $text);
    }
  } catch (RuntimeException $e) { fail(($cmd == 'savesanoidconf' ? 'Not saved: ' : '').$e->getMessage()); }
  reply(['text' => $text, 'md5' => md5($text), 'path' => $conf]);
}
if ($cmd == 'sanoidpreview') {
  try { [$rc, $out] = sanoid_preview(settings()['sanoid_conf']); }
  catch (RuntimeException $e) { fail($e->getMessage()); }
  reply(['ok' => $rc == 0, 'out' => $out]);
}
if ($cmd == 'runschedule') {
  // Run now (or preview) one saved schedule; replies with what it did.
  $job = (string)($_POST['job'] ?? '');
  if (!in_array($job, array_map(fn($j) => label($j['pool'], $j['rel']), schedules()['jobs']), true)) fail("No saved schedule $job");
  foreach (settings()['sanoid'] as $id)
    if (by_sanoid($id, $pools) && ($job === $id || strpos($job, "$id/") === 0)) fail("sanoid takes the snapshots of $id");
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
  $repls = array_column(array_map(fn($r) => [repl_key($r), $r], schedules()['repls']), 1, 0);
  if (!isset($repls[$job])) fail("No saved replication $job");
  if (file_exists(STOPPING)) fail('The array is stopping');
  $argv = [SCRIPTS.'/autorepl', '--job', ...repl_args($repls[$job])];
  if (!empty($_POST['dry'])) {
    [$rc, $out, $err] = run([...$argv, '--dry-run']);
    reply(['ok' => $rc == 0, 'out' => trim($out."\n".$err)]);
  }
  exec('setsid '.implode(' ', array_map('escapeshellarg', $argv)).' --quiet >/dev/null 2>&1 &');
  reply(['ok' => true]);
}
