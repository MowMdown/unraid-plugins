<?php
// Shared by scripts/autosnap and scripts/autorepl: their options, log, lock
// and stopping, and pruning.
//   -n, --dry-run   say what would be done, change nothing
//   --job <name>    one saved schedule now, due or not, even one that is off
//   --quiet         no output but the log (cron)
define('SNAPSHOT_BROWSER_CLI', 1);
require_once __DIR__.'/lib.php';

const LOG = '/var/log/snapshot-browser-autosnap.log';
$opt = getopt('n', ['dry-run', 'job:', 'quiet']);
$dry = isset($opt['n']) || isset($opt['dry-run']);
$only = $opt['job'] ?? null;
$quiet = isset($opt['quiet']);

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

// skipped ends a run that did nothing: who asked for one schedule has to know.
function skipped() { exit($GLOBALS['only'] === null ? 0 : 1); }

// start takes the lock $name, held until the script ends ($busy is said when
// another run has it), and makes signals stop it between steps, never in the
// middle of one. $wait: for that other run, instead of ending.
function start($name, $busy, $wait = false) {
  global $lock, $stop;
  $lock = fopen("/var/run/$name.lock", 'c');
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
// disks sleep (never with --job). $key names it, so the log says so once per
// sleep.
function left_asleep($key, $label, $pools, $ids) {
  global $only;
  if ($only !== null) return false;
  $disks = array_unique(array_merge(...array_map(fn($id) => sleeping($pools, $id), $ids)));
  $said = asleep_once($key, (bool)$disks);
  if ($disks && !$said) say("$label: skipped while ".implode(', ', $disks).' sleeps (quiet)');
  return (bool)$disks;
}

// prune deletes the snapshots of $rels on $pool that $expired names, given
// the snapshots of one and the names it must keep (replication bases and
// held ones). $items is the listing they are in. Returns how many went.
function prune($items, $rels, $pools, $pool, $expired, $label) {
  global $dry;
  ['fs' => $fs, 'z' => $z] = $pools[$pool];
  shares($items, $pools, $pool, $fs, "/mnt/$pool");
  $list = function() use (&$items, $rels, $expired) {
    $go = [];
    foreach ($rels as $rel) {
      $snaps = $items[$rel]['snaps'] ?? [];
      $keep = array_filter($snaps, fn($sn) => !empty($sn['base']) || !empty($sn['holds']));
      foreach ($expired($snaps, $keep) as $snap) $go[] = [$rel, $snap];
    }
    return $go;
  };
  // Remote servers are asked for their bases only when there is something to
  // prune. One that is off never holds it up: zfs has the last autosnap sent
  // there held, and btrfs falls back to a full send.
  if (!$list()) return 0;
  remote_shares($items, $pool, $fs, "/mnt/$pool");
  $pruned = 0;
  foreach ($list() as [$rel, $snap]) {
    $of = label($pool, $rel);
    say("$label: prune ".($of === $label ? '' : "$of @ ").$snap);
    if ($dry) { $pruned++; continue; }
    go_on();
    [$rc, , $err] = run(delete_snap($fs, $z, $rel, $snap, $items[$rel]['snaps'][$snap]));
    if ($rc == 0) $pruned++;
    else say("$label: prune $snap: ".trim($err));
  }
  return $pruned;
}
