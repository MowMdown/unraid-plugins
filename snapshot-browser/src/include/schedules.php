<?php
// Schedules: snapshots (scripts/autosnap) and replications
// (scripts/autorepl), both run by cron every 15 minutes; a replication on a cron
// schedule of its own is run by that. Part of lib.php.
// A snapshot schedule names a subvolume/dataset and how many snapshots of
// each period to keep. Only snapshots named autosnap_<stamp>_<period> are
// ever taken or pruned, the names sanoid uses too, so manual snapshots are
// never touched; received copies are left to their replication schedule, and
// a replication base is never pruned.

const SCHEDULES = CONFIG.'/schedules.json';

const PERIODS = ['frequent', 'hourly', 'daily', 'weekly', 'monthly', 'yearly'];

// How often a replication schedule may run, or it has a cron schedule. script:
// only a script of the user runs it, with --job.
const EVERY = ['frequent', 'hourly', 'daily', 'weekly', 'monthly', 'script'];
function every_ok($every) { return in_array($every, EVERY, true) || is_string($every) && cron_ok($every); }
// every_period is what the autosnaps it takes are marked with.
function every_period($every) { return cron_ok($every) ? cron_period($every) : ($every === 'script' ? 'daily' : $every); }

// Default policies (autosnap_ keep counts), used until the user saves
// their own.
const POLICIES = [
  'default'  => ['frequent' => 0, 'hourly' => 24, 'daily' => 7,  'weekly' => 4, 'monthly' => 3,  'yearly' => 0],
  'frequent' => ['frequent' => 4, 'hourly' => 24, 'daily' => 7,  'weekly' => 0, 'monthly' => 0,  'yearly' => 0],
  'archive'  => ['frequent' => 0, 'hourly' => 0,  'daily' => 30, 'weekly' => 8, 'monthly' => 12, 'yearly' => 2],
];

function keep_counts($k) {
  $keep = [];
  // newest: how many are never pruned, of any period.
  foreach ([...PERIODS, 'newest'] as $p) $keep[$p] = max(0, min(10000, (int)($k[$p] ?? 0)));
  return $keep;
}

// ---- schedules.json ----

function policy_name_ok($n) {
  return preg_match('/^[A-Za-z0-9_.-]{1,32}$/D', $n) && !in_array($n, ['custom', 'mirror'], true);
}
// schedules returns:
//   policies  name => keep counts
//   jobs      the snapshot schedules. Each names a policy, or 'custom' with
//             its own counts; keep holds the counts that apply. gone: there
//             is no such policy, so nothing may be taken or pruned.
//   repls     the replication schedules (see repl_job)
function schedules() {
  $saved = read_json(SCHEDULES);
  $policies = [];
  foreach ((array)($saved['policies'] ?? POLICIES) as $n => $k) {
    if (!is_array($k) || !policy_name_ok((string)$n)) continue;
    $policies[$n] = keep_counts($k);
  }
  $jobs = [];
  foreach (array_filter((array)($saved['jobs'] ?? []), 'is_array') as $j) {
    $policy = (string)($j['policy'] ?? 'custom');
    $own = keep_counts($j['keep'] ?? []);
    $jobs[] = ['pool' => (string)($j['pool'] ?? ''), 'rel' => (string)($j['rel'] ?? ''),
      'enabled' => !empty($j['enabled']), 'recursive' => !empty($j['recursive']),
      'policy' => $policy, 'gone' => $policy !== 'custom' && !isset($policies[$policy]), 'own' => $own, 'keep' => $policy === 'custom' ? $own : $policies[$policy] ?? keep_counts([]),
      'quiet' => !empty($j['quiet'])];
  }
  $repls = array_map('repl_job', array_values(array_filter((array)($saved['repls'] ?? []), 'is_array')));
  return ['policies' => $policies, 'jobs' => $jobs, 'repls' => $repls];
}
// repl_job is a replication schedule as saved: source pool and rel, target
// (another pool here, or remote:<server>:<its pool>), how often, and dst,
// what the target keeps: 'mirror' (the copies of what the source still has)
// or a policy's counts for the received autosnaps.
function repl_job($r) {
  $dst = (string)($r['dst'] ?? 'mirror');
  return ['pool' => (string)($r['pool'] ?? ''), 'rel' => trim((string)($r['rel'] ?? ''), '/'),
    'target' => (string)($r['target'] ?? ''),
    'enabled' => !empty($r['enabled']), 'recursive' => !empty($r['recursive']), 'quiet' => !empty($r['quiet']),
    'every' => every_ok($r['every'] ?? '') ? $r['every'] : 'daily',
    'dst' => policy_name_ok($dst) ? $dst : 'mirror'];
}
// repl_key names a replication schedule: pool/rel>target.
function repl_key($r) { return label($r['pool'], $r['rel']).'>'.$r['target']; }
// repl_args names it for --job: source:<pool>/<rel>, then target:<pool> or
// remote:<server>/<pool>. repl_named gives the key for those two, '' for a mistake.
function repl_args($r) {
  $remote = remote_target($r['target']);
  return ['source:'.label($r['pool'], $r['rel']), $remote ? 'remote:'.implode('/', $remote) : "target:$r[target]"];
}
function repl_named($source, $target) {
  if (!preg_match('#^source:(.+)$#D', $source, $from) || !preg_match('#^(?:target:([^:]+)|remote:([^:/]+)/([^:]+))$#D', $target, $to)) return '';
  return "$from[1]>".($to[1] !== '' ? $to[1] : "remote:$to[2]:$to[3]");
}
// repl_lock is the name of the lock a run of $key holds, so it never runs twice
// at a time. repl_running: one does now.
function repl_lock($key) { return 'snapshot-browser-autorepl-'.md5($key); }
function repl_running($key) {
  $lock = @fopen('/var/run/'.repl_lock($key).'.lock', 'r');
  return $lock && !flock($lock, LOCK_SH | LOCK_NB);
}
// repl_cron_file writes the cron lines of the replications with a cron schedule.
function repl_cron_file() {
  $lines = [];
  foreach (schedules()['repls'] as $r) if ($r['enabled'] && cron_ok($r['every']))
    $lines[] = [$r['every'], 'autorepl --cron --job '.implode(' ', array_map('escapeshellarg', repl_args($r)))];
  return cron_file('replications', $lines);
}

// repl_covers: replication schedule $r sends $rel on $pool. Never the top of the
// pool: a whole pool ('') is all that is in it.
function repl_covers($r, $pool, $rel) {
  return $rel !== '' && $r['pool'] === $pool && ($r['rel'] === $rel || $r['recursive'] && ($r['rel'] === '' || strpos($rel, "$r[rel]/") === 0));
}

// save_schedules checks the lists from the Schedules tab and saves them.
function save_schedules($policies, $jobs, $repls) {
  $pol = [];
  foreach ((array)$policies as $n => $k) {
    if (!policy_name_ok((string)$n)) throw new RuntimeException("Bad policy name: $n");
    $pol[$n] = keep_counts((array)$k);
  }
  $jobs = array_map(fn($j) => job_checked((array)$j, $pol), array_values((array)$jobs));
  $repls = array_map(fn($r) => repl_checked((array)$r, $pol), array_values((array)$repls));
  $twice = fn($names) => array_key_first(array_filter(array_count_values($names), fn($n) => $n > 1));
  $n = $twice(array_map(fn($j) => label($j['pool'], $j['rel']), $jobs));
  if ($n !== null) throw new RuntimeException("$n has two schedules");
  $n = $twice(array_map(fn($r) => label($r['pool'], $r['rel']).' to '.$r['target'], $repls));
  if ($n !== null) throw new RuntimeException("$n is there twice");
  if (!save_json(SCHEDULES, ['policies' => $pol, 'jobs' => $jobs, 'repls' => $repls])) throw new RuntimeException('Cannot save schedules');
}
// job_checked and repl_checked return one schedule as it is saved, or throw
// what is wrong with it. $policies: the policies there are.
function job_checked($j, $policies) {
  $pool = (string)($j['pool'] ?? '');
  $rel = trim((string)($j['rel'] ?? ''), '/');
  $label = label($pool, $rel);
  if ($rel !== '' && !valid_rel($rel)) throw new RuntimeException("$label: ".NAME_RULE);
  if (!valid_pool($pool)) throw new RuntimeException("Bad schedule: $label");
  $policy = (string)($j['policy'] ?? 'custom');
  if ($policy !== 'custom' && !isset($policies[$policy])) throw new RuntimeException("$label uses policy $policy, which does not exist");
  $job = ['pool' => $pool, 'rel' => $rel, 'enabled' => !empty($j['enabled']), 'recursive' => !empty($j['recursive']),
    'quiet' => !empty($j['quiet']), 'policy' => $policy];
  if ($policy === 'custom') $job['keep'] = keep_counts((array)($j['keep'] ?? []));
  return $job;
}
function repl_checked($r, $policies) {
  $every = $r['every'] ?? '';
  $r = repl_job($r);
  $label = label($r['pool'], $r['rel']).' to '.$r['target'];
  $remote = remote_target($r['target']);
  $target = $remote ? remote_name_ok($remote[0]) && valid_pool($remote[1])
    : valid_pool($r['target']) && $r['target'] !== $r['pool'];
  if ($r['rel'] !== '' && !valid_rel($r['rel'])) throw new RuntimeException("$label: ".NAME_RULE);
  if (!valid_pool($r['pool']) || $r['rel'] === '' && !$r['recursive'] || !$target) throw new RuntimeException("Bad replication: $label");
  if ($r['every'] !== $every || cron_ok($every) && !cron_last($every, time())) throw new RuntimeException("Bad period for $label: ".(is_string($every) ? $every : ''));
  if ($r['dst'] !== 'mirror' && !isset($policies[$r['dst']]))
    throw new RuntimeException("$label keeps policy $r[dst] on the target, which does not exist");
  return $r;
}

// ---- What a schedule covers ----

// nested_in lists what is inside $rel in a listing and could be snapshotted
// or replicated: not received copies, what a rollback set aside, the .snapshots
// store or exclusions.
function nested_in($items, $rel, $settings) {
  $in = [];
  foreach ($items as $k => $it) {
    $k = (string)$k;
    if ($k === $rel || ($rel !== '' && strpos($k, "$rel/") !== 0) || $k === '.snapshots') continue;
    if (empty($it['recv']) && !isset($it['prev']) && !hidden($k, $settings)) $in[] = $k;
  }
  return $in;
}

// schedule_of: the snapshot schedule $rel on $pool goes by, on or off: its
// own, else the closest recursive one above it (null when none). Only that
// one snapshots and prunes it.
function schedule_of($jobs, $pool, $rel) {
  $best = null;
  foreach ($jobs as $j) {
    if ($j['pool'] !== $pool) continue;
    if ($j['rel'] === $rel) return $j;
    if (!$j['recursive'] || ($j['rel'] !== '' && strpos($rel, "$j[rel]/") !== 0)) continue;
    if ($best === null || strlen($j['rel']) > strlen($best['rel'])) $best = $j;
  }
  return $best;
}

// ---- Quiet schedules: leave sleeping disks alone ----

// sleeping lists the spun-down disks under pool $id, read without waking
// them. Solid-state devices never count.
function sleeping($pools, $id) {
  if (!isset($pools[$id])) return [];
  ['fs' => $fs, 'z' => $z] = $pools[$id];
  [, $out] = run($fs == 'zfs' ? ['zpool', 'status', '-P', '-L', explode('/', $z)[0]] : ['btrfs', 'filesystem', 'show', "/mnt/$id"]);
  preg_match_all($fs == 'zfs' ? '#\s(/dev/\S+)#' : '#\spath (/dev/\S+)#', $out, $m);
  $disks = @parse_ini_file('/var/local/emhttp/disks.ini', true) ?: [];
  $asleep = [];
  foreach (array_unique($m[1]) as $dev) {
    // sdb1, md1p1, nvme0n1p1 (also under /dev/mapper): the disk it is on.
    $disk = basename($dev);
    if (preg_match('/^md(\d+)(p\d+)?$/', $disk, $x)) $disk = $disks["disk$x[1]"]['device'] ?? '';
    $disk = preg_replace('/^(sd[a-z]+)\d*$/', '$1', $disk);
    if (preg_match('/^sd[a-z]+$/', $disk) && spun_down($disk, $disks)) $asleep[] = $disk;
  }
  return $asleep;
}
// spun_down asks Unraid's disks.ini about array and pool devices, and
// hdparm -C about the rest (Unassigned Devices).
function spun_down($disk, $disks) {
  if (trim((string)@file_get_contents("/sys/block/$disk/queue/rotational")) === '0') return false;
  foreach (array_reverse($disks) as $d) if (($d['device'] ?? '') === $disk) return ($d['spundown'] ?? '0') === '1';
  return strpos(run(['hdparm', '-C', "/dev/$disk"])[1], 'standby') !== false;
}

// asleep_once remembers which schedules were skipped for sleeping disks,
// so the log says so once per sleep rather than every 15 minutes: true
// when $key was already noted. $on false forgets it.
function asleep_once($key, $on) {
  $f = '/var/run/snapshot-browser.asleep';
  $l = array_values(array_filter(explode("\n", (string)@file_get_contents($f)), 'strlen'));
  $had = in_array($key, $l, true);
  if ($on && !$had) $l[] = $key;
  if (!$on && $had) $l = array_values(array_diff($l, [$key]));
  if ($on != $had) @file_put_contents($f, implode("\n", $l));
  return $had;
}

// ---- Autosnaps: names, what is due and what is past its count ----

// autosnap_parse returns [time, period] for an autosnap name, or null.
// On btrfs they are autosnap_YYYYMMDD-HHMMSS_<suffix> (SUFFIX: h, d...). On
// zfs they are named as sanoid does, so either can go on from the other's:
// autosnap_YYYY-MM-DD_HH:MM:SS_hourly, and _frequently for frequent.
// Legacy: older versions used the short ones on zfs too. They count the same
// until they are gone; a later version can drop that (and short_name).
// Sanoid's own cron job may run in UTC, and its names with it: $taken, when
// given, is used for those instead of the time in the name (on zfs a listing's
// taken is what zfs recorded, on copies too).
const SUFFIX = ['frequent' => 'f', 'hourly' => 'h', 'daily' => 'd', 'weekly' => 'w', 'monthly' => 'm', 'yearly' => 'y'];

// autosnap_name names one taken at $t (take_autosnap in scripts/common does too).
function autosnap_name($t, $period, $fs) {
  if ($fs == 'zfs') return 'autosnap_'.date('Y-m-d_H:i:s', $t).'_'.($period == 'frequent' ? 'frequently' : $period);
  return 'autosnap_'.date('Ymd-His', $t).'_'.SUFFIX[$period];
}

// short_name (legacy on zfs): an autosnap sanoid can't have taken, and never prunes.
function short_name($name) { return (bool)preg_match('/^autosnap_\d{8}-\d{6}_[a-z]$/', $name); }

function autosnap_parse($name, $taken = null) {
  // A base on btrfs counts as the autosnap it is.
  $name = unbased($name);
  if (!preg_match('/^autosnap_'.STAMP.'_([a-z]+)$/', $name, $m)) return null;
  $p = $m[2] == 'frequently' ? 'frequent' : $m[2];
  if (!in_array($p, PERIODS, true)) $p = array_search($p, SUFFIX, true);
  $t = $m[1][4] == '-' ? $taken ?? stamp_time($m[1]) : stamp_time($m[1]);
  return $t === null || $p === false ? null : [$t, $p];
}

// period_start is the start of the period holding $t (weeks start Monday).
function period_start($p, $t) {
  $day = strtotime(date('Y-m-d 00:00:00', $t));
  switch ($p) {
  case 'frequent': return $day + intdiv($t - $day, 900) * 900;
  case 'hourly':   return strtotime(date('Y-m-d H:00:00', $t));
  case 'daily':    return $day;
  case 'weekly':   return strtotime('-'.((date('N', $t) + 6) % 7).' days', $day);
  case 'monthly':  return strtotime(date('Y-m-01 00:00:00', $t));
  default:         return strtotime(date('Y-01-01 00:00:00', $t));
  }
}

// autosnap_times gives the autosnaps of a listing's $snaps: name => time.
function autosnap_times($snaps) {
  $times = [];
  foreach ($snaps as $n => $sn) if ($a = autosnap_parse((string)$n, $sn['taken'] ?? null)) $times[$n] = $a[0];
  return $times;
}

// autosnap_due lists the periods that need a snapshot now: kept (> 0)
// and none taken since the period started, one held since included.
function autosnap_due($keep, $snaps, $now) {
  $have = [];
  foreach ($snaps as $n => $sn) if ($a = autosnap_parse(own_name((string)$n), $sn['taken'] ?? null)) $have[$a[1]][] = $a[0];
  $due = [];
  foreach (PERIODS as $p) {
    if ($keep[$p] <= 0) continue;
    $start = period_start($p, $now);
    if (!array_filter($have[$p] ?? [], fn($t) => $t >= $start)) $due[] = $p;
  }
  return $due;
}

// clock_went_back: this hour comes for the second time, as daylight saving time
// ended. The names for it are taken.
function clock_went_back($now) { return date('I', $now) === '0' && date('I', $now - 3600) === '1'; }

// autosnap_expired lists the autosnaps past each period's keep count,
// oldest first, leaving out the newest ones it always keeps and the names in $protect. $times: name => time, or
// anything that puts them in order.
function autosnap_expired($keep, $times, $protect) {
  $by = [];
  $all = [];
  foreach ($times as $n => $t) if ($a = autosnap_parse((string)$n)) $all[$n] = $by[$a[1]][$n] = $t;
  arsort($all);
  $protect += array_fill_keys(array_slice(array_keys($all), 0, $keep['newest']), 1);
  $out = [];
  foreach (PERIODS as $p) {
    $of = $by[$p] ?? [];
    arsort($of);  // newest first
    $i = 0;
    foreach ($of as $n => $t) if ($i++ >= $keep[$p] && empty($protect[$n])) $out[$n] = $t;
  }
  asort($out);
  return array_keys($out);
}
