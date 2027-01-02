<?php
// Schedules: snapshots, replications and their policies.
// Only autosnap_ snapshots are taken or pruned, never manual ones, copies or bases.

const SCHEDULES = CONFIG.'/schedules.json';

const PERIODS = ['frequent', 'hourly', 'daily', 'weekly', 'monthly', 'yearly'];

// How often a replication may run; script is only by --job.
const EVERY = ['frequent', 'hourly', 'daily', 'weekly', 'monthly', 'script'];
function isValidInterval($every) { return in_array($every, EVERY, true) || is_string($every) && isValidCron($every); }
// The period its autosnaps are named after.
function intervalPeriod($every) { return isValidCron($every) ? cronPeriod($every) : ($every === 'script' ? 'daily' : $every); }

// Until the user saves their own.
const POLICIES = [
  'default'  => ['frequent' => 0, 'hourly' => 24, 'daily' => 7,  'weekly' => 4, 'monthly' => 3,  'yearly' => 0],
  'frequent' => ['frequent' => 4, 'hourly' => 24, 'daily' => 7,  'weekly' => 0, 'monthly' => 0,  'yearly' => 0],
  'archive'  => ['frequent' => 0, 'hourly' => 0,  'daily' => 30, 'weekly' => 8, 'monthly' => 12, 'yearly' => 2],
];

function parseKeepCounts($counts) {
  $keepCounts = [];
  // Never pruned, of any period.
  foreach ([...PERIODS, 'newest'] as $period) $keepCounts[$period] = max(0, min(10000, (int)($counts[$period] ?? 0)));
  return $keepCounts;
}

// ---- schedules.json ----

function isPolicyName($name) {
  return preg_match('/^[A-Za-z0-9_.-]{1,32}$/D', $name) && !in_array($name, ['custom', 'mirror'], true);
}
// Read policies, jobs (snapshots) and repls (replications).
// keep: the counts that apply; gone: its policy doesn't exist, so nothing is taken or pruned.
function readSchedules() {
  $saved = readJson(SCHEDULES);
  $policies = [];
  foreach ((array)($saved['policies'] ?? POLICIES) as $name => $counts) {
    if (!is_array($counts) || !isPolicyName((string)$name)) continue;
    $policies[$name] = parseKeepCounts($counts);
  }
  $jobs = [];
  foreach (array_filter((array)($saved['jobs'] ?? []), 'is_array') as $job) {
    $policy = (string)($job['policy'] ?? 'custom');
    $customCounts = parseKeepCounts($job['keep'] ?? []);
    $jobs[] = ['pool' => (string)($job['pool'] ?? ''), 'rel' => (string)($job['rel'] ?? ''),
      'enabled' => !empty($job['enabled']), 'recursive' => !empty($job['recursive']),
      'policy' => $policy, 'gone' => $policy !== 'custom' && !isset($policies[$policy]), 'own' => $customCounts, 'keep' => $policy === 'custom' ? $customCounts : $policies[$policy] ?? parseKeepCounts([]),
      'quiet' => !empty($job['quiet'])];
  }
  $replications = array_map('parseReplication', array_values(array_filter((array)($saved['repls'] ?? []), 'is_array')));
  return ['policies' => $policies, 'jobs' => $jobs, 'repls' => $replications];
}
// Read a replication. target: a pool, or remote:<server>:<pool>; dst: what it keeps, mirror or a policy.
function parseReplication($saved) {
  $targetPolicy = (string)($saved['dst'] ?? 'mirror');
  return ['pool' => (string)($saved['pool'] ?? ''), 'rel' => trim((string)($saved['rel'] ?? ''), '/'),
    'target' => (string)($saved['target'] ?? ''),
    'enabled' => !empty($saved['enabled']), 'recursive' => !empty($saved['recursive']), 'quiet' => !empty($saved['quiet']),
    'every' => isValidInterval($saved['every'] ?? '') ? $saved['every'] : 'daily',
    'dst' => isPolicyName($targetPolicy) ? $targetPolicy : 'mirror'];
}
// Its name: pool/rel>target.
function replicationKey($replication) { return poolItemName($replication['pool'], $replication['rel']).'>'.$replication['target']; }
// The options for --job, and the name of a replication from those.
function replicationArguments($replication) {
  $remote = parseRemoteTarget($replication['target']);
  return ['source:'.poolItemName($replication['pool'], $replication['rel']), $remote ? 'remote:'.implode('/', $remote) : "target:$replication[target]"];
}
function parseReplicationArguments($srcArgument, $targetArgument) {
  if (!preg_match('#^source:(.+)$#D', $srcArgument, $srcMatch) || !preg_match('#^(?:target:([^:]+)|remote:([^:/]+)/([^:]+))$#D', $targetArgument, $targetMatch)) return '';
  return "$srcMatch[1]>".($targetMatch[1] !== '' ? $targetMatch[1] : "remote:$targetMatch[2]:$targetMatch[3]");
}
// The lock of a run, so it never runs twice at a time.
function replicationLock($key) { return 'snapshot-browser-autorepl-'.md5($key); }
function isReplicationRunning($key) {
  $lock = @fopen('/var/run/'.replicationLock($key).'.lock', 'r');
  return $lock && !flock($lock, LOCK_SH | LOCK_NB);
}

// Whether a replication sends $relPath. The top of a pool stands for all in it.
function isReplicationOf($replication, $pool, $relPath) {
  return $relPath !== '' && $replication['pool'] === $pool && ($replication['rel'] === $relPath || $replication['recursive'] && ($replication['rel'] === '' || strpos($relPath, "$replication[rel]/") === 0));
}

// Check and save the lists of the Schedules tab.
function saveSchedules($policies, $jobs, $replications) {
  $checkedPolicies = [];
  foreach ((array)$policies as $name => $counts) {
    if (!isPolicyName((string)$name)) throw new RuntimeException("Bad policy name: $name");
    $checkedPolicies[$name] = parseKeepCounts((array)$counts);
  }
  $jobs = array_map(fn($job) => checkSnapshotJob((array)$job, $checkedPolicies), array_values((array)$jobs));
  $replications = array_map(fn($replication) => checkReplication((array)$replication, $checkedPolicies), array_values((array)$replications));
  $findDuplicate = fn($names) => array_key_first(array_filter(array_count_values($names), fn($count) => $count > 1));
  $name = $findDuplicate(array_map(fn($job) => poolItemName($job['pool'], $job['rel']), $jobs));
  if ($name !== null) throw new RuntimeException("$name has two schedules");
  $name = $findDuplicate(array_map(fn($replication) => poolItemName($replication['pool'], $replication['rel']).' to '.$replication['target'], $replications));
  if ($name !== null) throw new RuntimeException("$name is there twice");
  if (!writeJson(SCHEDULES, ['policies' => $checkedPolicies, 'jobs' => $jobs, 'repls' => $replications])) throw new RuntimeException('Cannot save schedules');
}
// Check one schedule. Throws what is wrong with it.
function checkSnapshotJob($saved, $policies) {
  $pool = (string)($saved['pool'] ?? '');
  $relPath = trim((string)($saved['rel'] ?? ''), '/');
  $label = poolItemName($pool, $relPath);
  if ($relPath !== '' && !isValidName($relPath)) throw new RuntimeException("$label: ".NAME_RULE);
  if (!isValidPool($pool)) throw new RuntimeException("Bad schedule: $label");
  $policy = (string)($saved['policy'] ?? 'custom');
  if ($policy !== 'custom' && !isset($policies[$policy])) throw new RuntimeException("$label uses policy $policy, which does not exist");
  $job = ['pool' => $pool, 'rel' => $relPath, 'enabled' => !empty($saved['enabled']), 'recursive' => !empty($saved['recursive']),
    'quiet' => !empty($saved['quiet']), 'policy' => $policy];
  if ($policy === 'custom') $job['keep'] = parseKeepCounts((array)($saved['keep'] ?? []));
  return $job;
}
function checkReplication($replication, $policies) {
  $every = $replication['every'] ?? '';
  $replication = parseReplication($replication);
  $label = poolItemName($replication['pool'], $replication['rel']).' to '.$replication['target'];
  $remote = parseRemoteTarget($replication['target']);
  $isTargetValid = $remote ? isServerName($remote[0]) && isValidPool($remote[1])
    : isValidPool($replication['target']) && $replication['target'] !== $replication['pool'];
  if ($replication['rel'] !== '' && !isValidName($replication['rel'])) throw new RuntimeException("$label: ".NAME_RULE);
  if (!isValidPool($replication['pool']) || $replication['rel'] === '' && !$replication['recursive'] || !$isTargetValid) throw new RuntimeException("Bad replication: $label");
  if ($replication['every'] !== $every || isValidCron($every) && !lastCronTime($every, time())) throw new RuntimeException("Bad period for $label: ".(is_string($every) ? $every : ''));
  if ($replication['dst'] !== 'mirror' && !isset($policies[$replication['dst']]))
    throw new RuntimeException("$label keeps policy $replication[dst] on the target, which does not exist");
  return $replication;
}

// ---- What a schedule covers ----

// List what is inside $relPath and can be snapshotted or replicated.
function listSchedulableItems($items, $relPath, $settings) {
  $itemPaths = [];
  foreach ($items as $itemPath => $item) {
    $itemPath = (string)$itemPath;
    if ($itemPath === $relPath || ($relPath !== '' && strpos($itemPath, "$relPath/") !== 0) || $itemPath === '.snapshots') continue;
    if (empty($item['recv']) && !isset($item['prev']) && !isUnfinished($itemPath) && !isHiddenItem($itemPath, $settings)) $itemPaths[] = $itemPath;
  }
  return $itemPaths;
}

// Find the schedule $relPath goes by: its own, or the closest recursive one above it.
function findSchedule($jobs, $pool, $relPath) {
  $bestJob = null;
  foreach ($jobs as $job) {
    if ($job['pool'] !== $pool) continue;
    if ($job['rel'] === $relPath) return $job;
    if (!$job['recursive'] || ($job['rel'] !== '' && strpos($relPath, "$job[rel]/") !== 0)) continue;
    if ($bestJob === null || strlen($job['rel']) > strlen($bestJob['rel'])) $bestJob = $job;
  }
  return $bestJob;
}

// ---- Quiet schedules: leave sleeping disks alone ----

// List the sleeping disks of a pool without waking them.
function listSleepingDisks($pools, $pool) {
  if (!isset($pools[$pool])) return [];
  ['fs' => $fs, 'z' => $rootDataset] = $pools[$pool];
  $disks = @parse_ini_file('/var/local/emhttp/disks.ini', true) ?: [];
  $sleepingDisks = [];
  foreach (callFilesystem($fs, 'ListDisks', "/mnt/$pool", $rootDataset) as $device) {
    // The disk a partition is on.
    $disk = basename($device);
    if (preg_match('/^md(\d+)(p\d+)?$/', $disk, $match)) $disk = $disks["disk$match[1]"]['device'] ?? '';
    $disk = preg_replace('/^(sd[a-z]+)\d*$/', '$1', $disk);
    if (preg_match('/^sd[a-z]+$/', $disk) && isSpunDown($disk, $disks)) $sleepingDisks[] = $disk;
  }
  return $sleepingDisks;
}
// Unraid knows about array and pool disks, hdparm about the others.
function isSpunDown($disk, $disks) {
  if (trim((string)@file_get_contents("/sys/block/$disk/queue/rotational")) === '0') return false;
  foreach (array_reverse($disks) as $diskInfo) if (($diskInfo['device'] ?? '') === $disk) return ($diskInfo['spundown'] ?? '0') === '1';
  return strpos(runCommand(['hdparm', '-C', "/dev/$disk"])[1], 'standby') !== false;
}

// Note that a schedule was skipped for sleeping disks. Returns whether it was noted already.
function recordSleepingDisks($key, $isAsleep) {
  $filePath = '/var/run/snapshot-browser.asleep';
  $keys = array_values(array_filter(explode("\n", (string)@file_get_contents($filePath)), 'strlen'));
  $wasNoted = in_array($key, $keys, true);
  if ($isAsleep && !$wasNoted) $keys[] = $key;
  if (!$isAsleep && $wasNoted) $keys = array_values(array_diff($keys, [$key]));
  if ($isAsleep != $wasNoted) @file_put_contents($filePath, implode("\n", $keys));
  return $wasNoted;
}

// ---- Autosnaps: names, what is due and what is past its count ----

// Read an autosnap name: [time, period], or null. On zfs they are named as sanoid does.
// Legacy: older versions used the short names there too. $taken: sanoid's names can be in UTC.
const SUFFIX = ['frequent' => 'f', 'hourly' => 'h', 'daily' => 'd', 'weekly' => 'w', 'monthly' => 'm', 'yearly' => 'y'];

// takeAutosnap in scripts/common gives the same names.
function autosnapName($time, $period, $fs) {
  if ($fs == 'zfs') return 'autosnap_'.date('Y-m-d_H:i:s', $time).'_'.($period == 'frequent' ? 'frequently' : $period);
  return 'autosnap_'.date('Ymd-His', $time).'_'.SUFFIX[$period];
}

function parseAutosnapName($name, $takenTime = null) {
  // A base on btrfs counts as the autosnap it is.
  $name = btrfsUnbasedName($name);
  if (!preg_match('/^autosnap_'.STAMP.'_([a-z]+)$/', $name, $match)) return null;
  $period = $match[2] == 'frequently' ? 'frequent' : $match[2];
  if (!in_array($period, PERIODS, true)) $period = array_search($period, SUFFIX, true);
  $time = $match[1][4] == '-' ? $takenTime ?? parseTimeStamp($match[1]) : parseTimeStamp($match[1]);
  return $time === null || $period === false ? null : [$time, $period];
}

// When the period $time is in began (weeks start on Sunday).
function periodStart($period, $time) {
  $dayStart = strtotime(date('Y-m-d 00:00:00', $time));
  switch ($period) {
  case 'frequent': return lastCronTime(readSettings()['sanoid_cron'] ?: SANOID_CRON, $time);
  case 'hourly':   return strtotime(date('Y-m-d H:00:00', $time));
  case 'daily':    return $dayStart;
  case 'weekly':   return strtotime('-'.date('w', $time).' days', $dayStart);
  case 'monthly':  return strtotime(date('Y-m-01 00:00:00', $time));
  default:         return strtotime(date('Y-01-01 00:00:00', $time));
  }
}

// The times of the autosnaps: name => time.
function listAutosnapTimes($snapshots) {
  $times = [];
  foreach ($snapshots as $snapshotName => $snapshot) if ($parsed = parseAutosnapName((string)$snapshotName, $snapshot['taken'] ?? null)) $times[$snapshotName] = $parsed[0];
  return $times;
}

// List the periods that need a snapshot now.
function listDuePeriods($keepCounts, $snapshots, $now) {
  $timesByPeriod = [];
  foreach ($snapshots as $snapshotName => $snapshot) if ($parsed = parseAutosnapName(btrfsPlainName((string)$snapshotName), $snapshot['taken'] ?? null)) $timesByPeriod[$parsed[1]][] = $parsed[0];
  $duePeriods = [];
  foreach (PERIODS as $period) {
    if ($keepCounts[$period] <= 0) continue;
    $startTime = periodStart($period, $now);
    if (!array_filter($timesByPeriod[$period] ?? [], fn($time) => $time >= $startTime)) $duePeriods[] = $period;
  }
  return $duePeriods;
}

// Whether this hour comes a second time, as daylight saving time ended.
function isRepeatedHour($now) { return date('I', $now) === '0' && date('I', $now - 3600) === '1'; }

// List the autosnaps past the counts to keep, oldest first.
function listExpiredSnapshots($keepCounts, $times, $protected) {
  $timesByPeriod = [];
  $allTimes = [];
  foreach ($times as $snapshotName => $time) if ($parsed = parseAutosnapName((string)$snapshotName)) $allTimes[$snapshotName] = $timesByPeriod[$parsed[1]][$snapshotName] = $time;
  arsort($allTimes);
  $protected += array_fill_keys(array_slice(array_keys($allTimes), 0, $keepCounts['newest']), 1);
  $expired = [];
  foreach (PERIODS as $period) {
    $periodTimes = $timesByPeriod[$period] ?? [];
    arsort($periodTimes);  // newest first
    $i = 0;
    foreach ($periodTimes as $snapshotName => $time) if ($i++ >= $keepCounts[$period] && empty($protected[$snapshotName])) $expired[$snapshotName] = $time;
  }
  asort($expired);
  return array_keys($expired);
}

// ---- The Schedules tab ----

// The Schedules tab: list, save, run now and preview, and sanoid.
function pageSchedules($request) {
  ['cmd' => $command, 'pools' => $pools] = $request;
  if ($command == 'schedules') {
    $settings = readSettings();
    $choices = [];
    foreach ($pools as $pool => $poolInfo) {
      $hideRules = $settings + ['docker' => findDockerFolder($pool)];
      $relPaths = [];
      // One that can't be listed shows as bad, and the others can still be edited.
      $items = tryListPool("/mnt/$pool", $poolInfo['z'], $poolInfo['fs'], false);
      foreach ($items ?? [] as $itemPath => $item) {
        $itemPath = (string)$itemPath;
        if ($itemPath === '.snapshots' || !empty($item['recv']) || isset($item['prev']) || isUnfinished($itemPath) || isHiddenItem($itemPath, $hideRules)) continue;
        $relPaths[] = $itemPath;
      }
      sort($relPaths, SORT_NATURAL | SORT_FLAG_CASE);
      $choices[$pool] = ['fs' => $poolInfo['fs'], 'rels' => $relPaths, 'bad' => $items === null];
    }
    $sanoidError = null;  // why sanoid.conf can't be used
    try { readSanoidPolicies([]); }
    catch (RuntimeException $error) { $sanoidError = $error->getMessage(); }
    uksort($choices, fn($a, $b) => strnatcasecmp(basename($a), basename($b)));
    $logLines = @file('/var/log/snapshot-browser-autosnap.log', FILE_IGNORE_NEW_LINES) ?: [];
    $replicationState = @json_decode(@file_get_contents('/var/run/snapshot-browser-autorepl.json'), true) ?: [];
    $running = array_values(array_filter(array_map('replicationKey', readSchedules()['repls']), 'isReplicationRunning'));
    sendReply(readSchedules() + ['pools' => (object)$choices,
      'defaults' => array_map('parseKeepCounts', POLICIES), 'settings' => $settings, 'log' => array_slice($logLines, -200),
      // Its pools would get no snapshots.
      'sanoidgone' => $settings['sanoid'] && $settings['sanoid_cron'] !== '' && !findSanoid(),
      'sanoidwrong' => $sanoidError, 'replstate' => (object)$replicationState, 'replrunning' => $running,
      'remotes' => ['btrfs' => (object)listRemoteTargets('btrfs'), 'zfs' => (object)listRemoteTargets('zfs')]]);
  }
  if ($command == 'saveschedules') {
    $postedLists = array_map('parsePostedList', ['policies', 'jobs', 'repls']);
    $oldReplications = readSchedules()['repls'];
    try { saveSchedules(...$postedLists); } catch (RuntimeException $error) { failWithError($error->getMessage()); }
    releaseBases($oldReplications, readSchedules()['repls'], $pools);
    if (!writeReplicationCron()) failWithError('Cannot save the cron schedules');
    updateCrontab();
    sendReply(['ok' => true] + readSchedules());
  }
  if ($command == 'sanoid') {
    // The pools left to sanoid, its sanoid.conf and when it runs.
    $settings = readSettings();
    $confPath = trim((string)($_POST['conf'] ?? '')) ?: SANOID_CONF;
    if (!isSanoidPath($confPath)) failWithError('Give the full path of a file named sanoid.conf');
    $cronTime = preg_replace('/\s+/', ' ', trim((string)($_POST['cron'] ?? '')));
    if ($cronTime !== '' && !isValidCron($cronTime)) failWithError('Give the cron schedule as five fields of numbers, * / - and , such as '.SANOID_CRON);
    if ($cronTime !== '' && !isValidTimer($cronTime)) failWithError('Cannot be less than 5 minutes');
    $pickedPools = array_filter(parsePostedList('pools'), 'is_string');
    foreach ($pickedPools as $pool) {
      if (isset($pools[$pool]) ? $pools[$pool]['fs'] != 'zfs' : !in_array($pool, $settings['sanoid'], true)) failWithError("$pool is not a zfs pool");
    }
    // Without the file nothing would take their snapshots.
    if (array_diff($pickedPools, $settings['sanoid']) && !is_readable($confPath)) failWithError("$confPath is not there. Set up sanoid first");
    if ($pickedPools) {
      try { $extraPools = listExtraPools($confPath, $pickedPools, $pools); }
      catch (RuntimeException $error) { failWithError($error->getMessage()); }
      if ($extraPools) failWithError("$confPath also covers ".implode(', ', $extraPools).'. Set it to sanoid too, or take it out of the file');
    }
    if (!writeSettings(['sanoid' => array_values(array_unique($pickedPools)), 'sanoid_conf' => $confPath, 'sanoid_cron' => $cronTime] + $settings)) failWithError('Cannot save settings');
    if (!writeScheduleCron() || !writeSanoidCron()) failWithError('Cannot save the cron schedule');
    updateCrontab();
    sendReply(['ok' => true]);
  }
  if ($command == 'sanoidconf' || $command == 'savesanoidconf') {
    // was: what the text was when opened, so a change made since isn't lost.
    $confPath = readSettings()['sanoid_conf'];
    try {
      $text = readSanoidConfig($confPath);
      if ($command == 'savesanoidconf') {
        if (md5($text) !== ($_POST['was'] ?? '')) failWithError("$confPath was changed since you opened it. Copy your changes, then open it again");
        $text = rtrim(str_replace(["\r\n", "\r"], "\n", (string)($_POST['text'] ?? '')))."\n";
        checkSanoidConfig($text, $confPath);
        writeSanoidConfig($confPath, $text);
      }
    } catch (RuntimeException $error) { failWithError(($command == 'savesanoidconf' ? 'Not saved: ' : '').$error->getMessage()); }
    sendReply(['text' => $text, 'md5' => md5($text), 'path' => $confPath]);
  }
  if ($command == 'sanoidpreview') {
    try { [$exitCode, $output] = previewSanoid(readSettings()['sanoid_conf']); }
    catch (RuntimeException $error) { failWithError($error->getMessage()); }
    sendReply(['ok' => $exitCode == 0, 'out' => $output]);
  }
  if ($command == 'runschedule') {
    $jobName = (string)($_POST['job'] ?? '');
    if (!in_array($jobName, array_map(fn($job) => poolItemName($job['pool'], $job['rel']), readSchedules()['jobs']), true)) failWithError("No saved schedule $jobName");
    foreach (readSettings()['sanoid'] as $pool)
      if (isSanoidPool($pool, $pools) && ($jobName === $pool || strpos($jobName, "$pool/") === 0)) failWithError("sanoid takes the snapshots of $pool");
    if (file_exists(STOPPING)) failWithError('The array is stopping');
    $argv = [SCRIPTS.'/autosnap', '--job', $jobName];
    if (!empty($_POST['dry'])) $argv[] = '--dry-run';
    [$exitCode, $output, $errorText] = runCommand($argv);
    sendReply(['ok' => $exitCode == 0, 'out' => trim($output."\n".$errorText)]);
  }
  if ($command == 'runrepl') {
    // In the background, as a send can take hours.
    $jobName = (string)($_POST['job'] ?? '');
    $replications = array_column(array_map(fn($replication) => [replicationKey($replication), $replication], readSchedules()['repls']), 1, 0);
    if (!isset($replications[$jobName])) failWithError("No saved replication $jobName");
    if (file_exists(STOPPING)) failWithError('The array is stopping');
    $argv = [SCRIPTS.'/autorepl', '--job', ...replicationArguments($replications[$jobName])];
    if (!empty($_POST['dry'])) {
      [$exitCode, $output, $errorText] = runCommand([...$argv, '--dry-run']);
      sendReply(['ok' => $exitCode == 0, 'out' => trim($output."\n".$errorText)]);
    }
    exec('setsid '.implode(' ', array_map('escapeshellarg', $argv)).' --quiet >/dev/null 2>&1 &');
    sendReply(['ok' => true]);
  }
}
