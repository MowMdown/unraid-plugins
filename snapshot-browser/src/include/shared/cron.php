<?php
// Cron: schedules in cron's format, the plugin's crontab lines, and what autosnap, autorepl and
// autosanoid share while they run.

// ---- Cron schedules ----

// Minute, hour, day, month and weekday (0 and 7 are Sunday).
const CRON_LIMITS = [[0, 59], [0, 23], [1, 31], [1, 12], [0, 7]];

// Whether $when is five good fields. Strict, as one bad line can cost the whole crontab.
// cronOk in schedules.js is the same.
function isValidCron($when) {
  $fields = explode(' ', $when);
  if (count($fields) != 5) return false;
  foreach (CRON_LIMITS as $i => [$min, $max]) {
    foreach (explode(',', $fields[$i]) as $part) {
      if (!preg_match('#^(?:\*|(\d{1,2})(?:-(\d{1,2}))?)(?:/(\d{1,2}))?$#D', $part, $match, PREG_UNMATCHED_AS_NULL)) return false;
      [, $first, $last, $step] = $match + [null, null, null, null];
      if ($first !== null && ($first < $min || ($last ?? $first) > $max || ($last ?? $first) < $first)) return false;
      if ($step !== null && ($step < 1 || ($first !== null && $last === null))) return false;
    }
  }
  return true;
}

// Write Sunday as 0: not every cron takes 7.
function fixCronSunday($when) {
  $fields = explode(' ', $when);
  if (strpos(preg_replace('#/\d+#', '', $fields[4]), '7') === false) return $when;
  $days = [];
  foreach (explode(',', $fields[4]) as $part) {
    [$range, $step] = explode('/', $part) + [1 => 1];
    [$first, $last] = $range == '*' ? [0, 6] : explode('-', $range) + [1 => $range];
    for ($day = (int)$first; $day <= (int)$last; $day += (int)$step) $days[$day % 7] = $day % 7;
  }
  sort($days);
  $fields[4] = implode(',', $days);
  return implode(' ', $fields);
}

// List the times each field stands for.
function listCronTimes($when) {
  $times = [];
  foreach (explode(' ', fixCronSunday($when)) as $i => $field) {
    $values = [];
    foreach (explode(',', $field) as $part) {
      [$range, $step] = explode('/', $part) + [1 => 1];
      [$first, $last] = $range == '*' ? CRON_LIMITS[$i] : explode('-', $range) + [1 => $range];
      for ($value = (int)$first; $value <= (int)$last; $value += (int)$step) $values[$value] = $value;
    }
    sort($values);
    $times[] = $values;
  }
  return $times;
}

// At least 5 minutes between two runs. tooOften in schedules.js is the same.
function isValidTimer($when) {
  if (!isValidCron($when)) return false;
  $minutes = listCronTimes($when)[0];
  foreach ($minutes as $i => $minute) if (($minutes[$i + 1] ?? $minutes[0] + 60) - $minute < 5) return false;
  return true;
}

// The last time it came before $beforeTime, 0 when it never does.
function lastCronTime($when, $beforeTime) {
  [$minutes, $hours, $dates, $months, $weekdays] = listCronTimes($when);
  $fields = explode(' ', $when);
  // With both a day and a weekday, cron takes either.
  $isEitherEnough = $fields[2][0] != '*' && $fields[4][0] != '*';
  [$year, $startMonth, $startDay] = array_map('intval', explode('-', date('Y-n-j', $beforeTime)));
  for ($daysBack = 0; $daysBack <= 8 * 366; $daysBack++) {  // February 29 can be 8 years apart
    [$month, $date, $weekday] = array_map('intval', explode(' ', date('n j w', mktime(12, 0, 0, $startMonth, $startDay - $daysBack, $year))));
    $isOnDate = in_array($date, $dates, true);
    $isOnDay = in_array($weekday, $weekdays, true);
    if (!in_array($month, $months, true) || !($isOnDate && $isOnDay || $isEitherEnough && ($isOnDate || $isOnDay))) continue;
    foreach (array_reverse($hours) as $hour)
      foreach (array_reverse($minutes) as $minute)
        if (($time = mktime($hour, $minute, 0, $startMonth, $startDay - $daysBack, $year)) <= $beforeTime) return $time;
  }
  return 0;
}

// The period closest to how often it comes.
function cronPeriod($when) {
  [$minutes, $hours, $dates, , $weekdays] = listCronTimes($when);
  $fields = explode(' ', $when);
  if (count($minutes) > 1) return 'frequent';
  if (count($hours) > 1) return 'hourly';
  if (count($weekdays) == 1 && $fields[2] == '*') return 'weekly';
  if (count($dates) == 1 && $fields[4] == '*') return 'monthly';
  return 'daily';
}

// Write the crontab line of the schedules: snapshots, then replications in the background,
// as cron skips a line that is still running.
function writeScheduleCron() {
  $when = fixCronSunday(readSettings()['sanoid_cron'] ?: SANOID_CRON);
  [$snapshotCommand, $replicationCommand] = array_map(fn($script) => SCRIPTS."/$script --quiet >/dev/null 2>&1", ['autosnap', 'autorepl']);
  $text = "# snapshot-browser scheduled snapshots\n$when $snapshotCommand; $replicationCommand &\n";
  return @file_put_contents(CONFIG.'/snapshot-browser.cron', $text) === strlen($text);
}

// Write $name.cron, or delete it when there are no $lines.
function writeCronFile($name, $lines) {
  $filePath = CONFIG."/$name.cron";
  if (!$lines) return !file_exists($filePath) || @unlink($filePath);
  $text = "# snapshot-browser runs $name\n";
  foreach ($lines as [$when, $script]) $text .= fixCronSunday($when).' '.SCRIPTS."/$script --quiet >/dev/null 2>&1\n";
  return @file_put_contents($filePath, $text) === strlen($text);
}

// Write the lines of replications with a cron schedule of their own.
function writeReplicationCron() {
  $lines = [];
  foreach (readSchedules()['repls'] as $replication) if ($replication['enabled'] && isValidCron($replication['every']))
    $lines[] = [$replication['every'], 'autorepl --cron --job '.implode(' ', array_map('escapeshellarg', replicationArguments($replication)))];
  return writeCronFile('replications', $lines);
}

// Put them in the crontab. Unraid's script can only be started with bash.
function updateCrontab() {
  if (runCommand(['bash', '/usr/local/sbin/update_cron'])[0] != 0) failWithError('Saved, but the crontab could not be updated');
}

// ---- A run ----

const LOG = '/var/log/snapshot-browser-autosnap.log';

// Start a scheduled script: read its options and log what ends it early.
// --dry-run changes nothing, --quiet only logs, --job runs one schedule even when not due or off.
function beginRun() {
  global $argv, $isDryRun, $isQuiet, $isCronRun, $onlyJob, $hasFailed, $runKey;
  define('SNAPSHOT_BROWSER_CLI', 1);
  $isDryRun = $isQuiet = $isCronRun = false;
  $isReplication = basename($argv[0]) == 'autorepl';
  $onlyJob = null;
  // A wrong option must fail, as scripts go by the exit code.
  for ($i = 1; $i < count($argv); $i++) {
    if ($argv[$i] === '-n' || $argv[$i] === '--dry-run') $isDryRun = true;
    elseif ($argv[$i] === '--quiet') $isQuiet = true;
    elseif ($argv[$i] === '--cron' && $isReplication) $isCronRun = true;
    elseif ($argv[$i] === '--job') $onlyJob = $isReplication ? parseReplicationArguments($argv[++$i] ?? '', $argv[++$i] ?? '') : $argv[++$i] ?? '';
    elseif (strpos($argv[$i], '--job=') === 0 && !$isReplication) $onlyJob = substr($argv[$i], 6);
    elseif ($argv[$i] !== '--cron-file' || basename($argv[0]) != 'autosanoid') $onlyJob = '';
    if ($onlyJob === '') {
      fwrite(STDERR, 'Use --job '.($isReplication ? "source:POOL/DATASET target:POOL (or remote:SERVER/POOL)" : "'POOL/DATASET'")."\n");
      exit(1);
    }
  }

  // Cron throws away what PHP prints.
  $hasFailed = false;
  // Each script clears only its own failure.
  $runKey = 'run:'.basename($argv[0]);
  set_exception_handler(function($error) { logRunFailure($error->getMessage()); exit(1); });
  register_shutdown_function(function() {
    $error = error_get_last();
    if ($error && $error['type'] === E_ERROR) logRunFailure($error['message']);
    elseif (!$GLOBALS['hasFailed']) reportRunResult($GLOBALS['runKey'], '');
  });
}

function writeLogLine($message) {
  global $isDryRun, $isQuiet;
  $line = date('Y-m-d H:i:s')." $message\n";
  if (!$isDryRun) @file_put_contents(LOG, $line, FILE_APPEND);
  if (!$isQuiet) echo $line;
}

function logRunFailure($reason) {
  $GLOBALS['hasFailed'] = true;
  writeLogLine("ERROR $reason");
  reportRunResult($GLOBALS['runKey'], 'Schedule Run', '', $reason);
}

// Notify when something failed, but not when it was told to stop.
function reportRunResult($key, $taskName, $itemName = '', $reason = null) {
  if ($GLOBALS['isDryRun'] || isStopping()) return;
  if ($reason === null) clearFailure($key);
  else notifyFailure($key, failureLevel($reason), "$taskName Failed", failureText($itemName, $reason));
}

// End a run that did nothing. With --job that is a failure.
function exitSkippedRun() {
  $GLOBALS['hasFailed'] = true;
  exit($GLOBALS['onlyJob'] === null ? 0 : 1);
}

// Take the lock $name until the script ends, and stop between steps on a signal.
// $isWaiting: wait for the other run instead of ending.
function takeRunLock($name, $busyMessage, $isWaiting = false) {
  global $lock, $isStopRequested;
  $lock = openLockFile($name);
  while (!$lock || !flock($lock, LOCK_EX | LOCK_NB)) {
    if (!$lock || !$isWaiting) { writeLogLine($busyMessage); exitSkippedRun(); }
    waitForLock($name, 'waiting for the run that is still going');
  }
  $isStopRequested = false;
  if (function_exists('pcntl_async_signals')) {
    pcntl_async_signals(true);
    foreach ([SIGTERM, SIGINT, SIGHUP] as $signal) pcntl_signal($signal, function() { $GLOBALS['isStopRequested'] = true; });
  }
  if (isStopping()) { writeLogLine('the array is stopping; skipping'); exitSkippedRun(); }
}
function openLockFile($name) { return fopen("/var/run/$name.lock", 'c'); }
// Wait until no run has the lock $name.
function waitForLock($name, $busyMessage) {
  $otherLock = fopen("/var/run/$name.lock", 'c');
  if (!$otherLock) return;
  for ($isLogged = false; !flock($otherLock, LOCK_SH | LOCK_NB); sleep(1)) {
    if (isStopping()) { writeLogLine('stopping; skipping'); exitSkippedRun(); }
    if (!$isLogged) writeLogLine($busyMessage);
    $isLogged = true;
  }
  fclose($otherLock);
}
// Whether the array is stopping, or the script was told to.
function isStopping() { return !empty($GLOBALS['isStopRequested']) || file_exists(STOPPING); }
class Stopped extends Exception {}
function checkStopRequest() { if (isStopping()) throw new Stopped('stopping, not finished'); }

// Whether a quiet schedule is skipped because a disk sleeps. $key: it is logged once per sleep.
function skipSleepingPools($key, $label, $pools, $poolNames) {
  global $onlyJob, $isCronRun;
  if ($onlyJob !== null && !$isCronRun) return false;
  $disks = array_unique(array_merge(...array_map(fn($pool) => listSleepingDisks($pools, $pool), $poolNames)));
  $isLogged = recordSleepingDisks($key, (bool)$disks);
  if ($disks && !$isLogged) writeLogLine("$label: skipped while ".implode(', ', $disks).' sleeps (quiet)');
  return (bool)$disks;
}

// Delete the snapshots $pickExpired picks, but no bases or held ones: [deleted, failed].
// $srcPool: the pool they are copies from.
function pruneSnapshots($items, $relPaths, $pools, $pool, $pickExpired, $label, $srcPool = null) {
  global $isDryRun;
  ['fs' => $fs, 'z' => $rootDataset] = $pools[$pool];
  if ($srcPool === null) markReceivedSnapshots($items, $fs, "/mnt/$pool");
  else markSharedSnapshots($items, [$srcPool => $pools[$srcPool]], $pool, $fs, "/mnt/$pool");
  $listPrunable = function() use (&$items, $relPaths, $pickExpired) {
    $prunable = [];
    foreach ($relPaths as $relPath) {
      $snapshots = $items[$relPath]['snaps'] ?? [];
      $kept = array_filter($snapshots, fn($snapshot, $name) => !empty($snapshot['base']) || !empty($snapshot['holds'])
        || empty($snapshot['recv']) && btrfsListBasePools((string)$name), ARRAY_FILTER_USE_BOTH);
      foreach ($pickExpired($snapshots, $kept) as $snapshotName) $prunable[] = [$relPath, $snapshotName];
    }
    return $prunable;
  };
  if (!$listPrunable()) return [0, 0];
  if ($srcPool === null) markMissingBases($items, $relPaths, $pools, $pool);
  $prunedCount = $failedCount = 0;
  foreach ($listPrunable() as [$relPath, $snapshotName]) {
    $itemName = poolItemName($pool, $relPath);
    writeLogLine("$label: prune ".($itemName === $label ? '' : "$itemName @ ").$snapshotName);
    if ($isDryRun) { $prunedCount++; continue; }
    checkStopRequest();
    [$exitCode, , $errorText] = runCommand(callFilesystem($fs, 'DeleteCommand', $rootDataset, $relPath, $snapshotName, $items[$relPath]['snaps'][$snapshotName]));
    if ($exitCode == 0) $prunedCount++;
    else {
      writeLogLine("$label: prune $snapshotName: ".trim($errorText));
      $failedCount++;
    }
  }
  return [$prunedCount, $failedCount];
}
// Mark the bases that no name or hold shows yet, by asking the other pools and servers.
function markMissingBases(&$items, $relPaths, $pools, $pool) {
  $fs = $pools[$pool]['fs'];
  $poolsToAsk = [];
  $hasServers = false;
  foreach (readSchedules()['repls'] as $replication) {
    $tag = baseTag($fs, $replication['target']);
    foreach ($relPaths as $relPath) {
      $snapshots = $items[$relPath]['snaps'] ?? [];
      if (!$snapshots || !isReplicationOf($replication, $pool, $relPath)) continue;
      foreach ($snapshots as $snapshotName => $snapshot) if (isBaseSnapshot($fs, (string)$snapshotName, $snapshot, $tag)) continue 2;
      if (parseRemoteTarget($replication['target'])) $hasServers = true;
      elseif (isset($pools[$replication['target']])) $poolsToAsk[$replication['target']] = $pools[$replication['target']];
    }
  }
  if ($poolsToAsk) markSharedSnapshots($items, $poolsToAsk, $pool, $fs, "/mnt/$pool");
  if ($hasServers) markRemoteBases($items, $pool, $fs, "/mnt/$pool");
}
