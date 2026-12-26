<?php
// Shared by scripts/autosnap and scripts/autorepl: their options, log, lock
// and stopping, and pruning.
//   -n, --dry-run   say what would be done, change nothing
//   --job <name>    one saved schedule now, due or not, even one that is off
//                   (autorepl: source:<pool>/<name> target:<pool>, or
//                   source:<pool>/<name> remote:<server>/<pool>)
//   --cron          autorepl: that one is run by its own cron schedule
//   --quiet         no output but the log (cron)
define('SNAPSHOT_BROWSER_CLI', 1);
require_once __DIR__.'/lib.php';

const LOG = '/var/log/snapshot-browser-autosnap.log';
$dry = $quiet = $cron = false;
$repl = basename($argv[0]) == 'autorepl';
$only = null;
// A mistake must not pass for a run of cron: a script goes by the exit code.
for ($i = 1; $i < count($argv); $i++) {
  if ($argv[$i] === '-n' || $argv[$i] === '--dry-run') $dry = true;
  elseif ($argv[$i] === '--quiet') $quiet = true;
  elseif ($argv[$i] === '--cron' && $repl) $cron = true;
  elseif ($argv[$i] === '--job') $only = $repl ? repl_named($argv[++$i] ?? '', $argv[++$i] ?? '') : $argv[++$i] ?? '';
  elseif (strpos($argv[$i], '--job=') === 0 && !$repl) $only = substr($argv[$i], 6);
  elseif ($argv[$i] !== '--cron-file' || basename($argv[0]) != 'autosanoid') $only = '';
  if ($only === '') {
    fwrite(STDERR, 'Use --job '.($repl ? "source:POOL/DATASET target:POOL (or remote:SERVER/POOL)" : "'POOL/DATASET'")."\n");
    exit(1);
  }
}

function say($msg) {
  global $dry, $quiet;
  $line = date('Y-m-d H:i:s')." $msg\n";
  if (!$dry) @file_put_contents(LOG, $line, FILE_APPEND);
  if (!$quiet) echo $line;
}

// Cron throws away what PHP prints, so what ends a run early goes in the log.
$broke = false;
// Each script has its own: one that works must not clear what another's failure noted.
$run = 'run:'.basename($argv[0]);
set_exception_handler(function($e) { broke($e->getMessage()); exit(1); });
register_shutdown_function(function() {
  $e = error_get_last();
  if ($e && $e['type'] === E_ERROR) broke($e['message']);
  elseif (!$GLOBALS['broke']) ended($GLOBALS['run'], '');
});
function broke($why) {
  $GLOBALS['broke'] = true;
  say("ERROR $why");
  ended($GLOBALS['run'], 'Schedule Run', '', $why);
}

// ended notifies when what a run did failed ($why says how), but not when it was
// told to stop.
function ended($key, $what, $of = '', $why = null) {
  if ($GLOBALS['dry'] || stopping()) return;
  if ($why === null) notify_worked($key);
  else notify_failed($key, level_of($why), "$what Failed", failed_at($of, $why));
}

// skipped ends a run that did nothing: who asked for one schedule has to know,
// and it doesn't show that anything works again.
function skipped() {
  $GLOBALS['broke'] = true;
  exit($GLOBALS['only'] === null ? 0 : 1);
}

// start takes the lock $name, held until the script ends ($busy is said when
// another run has it), and makes signals stop it between steps, never in the
// middle of one. $wait: for that other run, instead of ending.
function start($name, $busy, $wait = false) {
  global $lock, $stop;
  $lock = open_lock($name);
  while (!$lock || !flock($lock, LOCK_EX | LOCK_NB)) {
    if (!$lock || !$wait) { say($busy); skipped(); }
    wait_for($name, 'waiting for the run that is still going');
  }
  $stop = false;
  if (function_exists('pcntl_async_signals')) {
    pcntl_async_signals(true);
    foreach ([SIGTERM, SIGINT, SIGHUP] as $sig) pcntl_signal($sig, function() { $GLOBALS['stop'] = true; });
  }
  if (stopping()) { say('the array is stopping; skipping'); skipped(); }
}
function open_lock($name) { return fopen("/var/run/$name.lock", 'c'); }
// wait_for waits until no run has the lock $name ($busy is said when one does).
function wait_for($name, $busy) {
  $other = fopen("/var/run/$name.lock", 'c');
  if (!$other) return;
  for ($said = false; !flock($other, LOCK_SH | LOCK_NB); sleep(1)) {
    if (stopping()) { say('stopping; skipping'); skipped(); }
    if (!$said) say($busy);
    $said = true;
  }
  fclose($other);
}
// stopping: the array is (event/stopping), or the plugin is being removed
// (SIGTERM). go_on is called before each step and ends the run then.
function stopping() { return !empty($GLOBALS['stop']) || file_exists(STOPPING); }
class Stopped extends Exception {}
function go_on() { if (stopping()) throw new Stopped('stopping, not finished'); }

// left_asleep: a quiet schedule leaves its pools alone while any of their
// disks sleep (never with --job, but that of cron). $key names it, so the log says so once per
// sleep.
function left_asleep($key, $label, $pools, $ids) {
  global $only, $cron;
  if ($only !== null && !$cron) return false;
  $disks = array_unique(array_merge(...array_map(fn($id) => sleeping($pools, $id), $ids)));
  $said = asleep_once($key, (bool)$disks);
  if ($disks && !$said) say("$label: skipped while ".implode(', ', $disks).' sleeps (quiet)');
  return (bool)$disks;
}

// prune deletes the snapshots of $rels on $pool that $expired names, given
// the snapshots of one and the names it must keep (replication bases and
// held ones). $items is the listing they are in. $source: the pool they are
// copies from, null for a pool's own. Returns how many went, and how many could
// not be deleted.
function prune($items, $rels, $pools, $pool, $expired, $label, $source = null) {
  global $dry;
  ['fs' => $fs, 'z' => $z] = $pools[$pool];
  if ($source === null) mark_received($items, $fs, "/mnt/$pool");
  else shares($items, [$source => $pools[$source]], $pool, $fs, "/mnt/$pool");
  $list = function() use (&$items, $rels, $expired) {
    $go = [];
    foreach ($rels as $rel) {
      $snaps = $items[$rel]['snaps'] ?? [];
      $keep = array_filter($snaps, fn($sn, $n) => !empty($sn['base']) || !empty($sn['holds'])
        || empty($sn['recv']) && base_for((string)$n), ARRAY_FILTER_USE_BOTH);
      foreach ($expired($snaps, $keep) as $snap) $go[] = [$rel, $snap];
    }
    return $go;
  };
  if (!$list()) return [0, 0];
  if ($source === null) find_bases($items, $rels, $pools, $pool);
  $pruned = $left = 0;
  foreach ($list() as [$rel, $snap]) {
    $of = label($pool, $rel);
    say("$label: prune ".($of === $label ? '' : "$of @ ").$snap);
    if ($dry) { $pruned++; continue; }
    go_on();
    [$rc, , $err] = run(delete_snap($fs, $z, $rel, $snap, $items[$rel]['snaps'][$snap]));
    if ($rc == 0) $pruned++;
    else {
      say("$label: prune $snap: ".trim($err));
      $left++;
    }
  }
  return [$pruned, $left];
}
// find_bases marks the bases of $rels that nothing on them says are one yet: sent
// by an older version, or the hold was released. All others are known by their name
// or hold (holds.php), so no other pool is read nor server asked.
function find_bases(&$items, $rels, $pools, $pool) {
  $fs = $pools[$pool]['fs'];
  $ask = [];
  $servers = false;
  foreach (schedules()['repls'] as $r) {
    $tag = base_tag($fs, $r['target']);
    foreach ($rels as $rel) {
      $snaps = $items[$rel]['snaps'] ?? [];
      if (!$snaps || !repl_covers($r, $pool, $rel)) continue;
      foreach ($snaps as $n => $sn) if (is_base($fs, (string)$n, $sn, $tag)) continue 2;
      if (remote_target($r['target'])) $servers = true;
      elseif (isset($pools[$r['target']])) $ask[$r['target']] = $pools[$r['target']];
    }
  }
  if ($ask) shares($items, $ask, $pool, $fs, "/mnt/$pool");
  if ($servers) remote_shares($items, $pool, $fs, "/mnt/$pool");
}
