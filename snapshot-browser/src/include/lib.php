<?php
// Shared by actions.php (the web backend) and the scripts: running commands,
// replying, pools, names and settings, and the files below. Defines
// functions and constants only.
const CONFIG = '/boot/config/plugins/snapshot-browser';
const SCRIPTS = '/usr/local/emhttp/plugins/snapshot-browser/scripts';
// Set while the array is stopping (event/stopping), cleared once started.
const STOPPING = '/var/run/snapshot-browser.stopping';

require_once __DIR__.'/listing.php';    // what is on a pool
require_once __DIR__.'/copies.php';     // copies on other pools
require_once __DIR__.'/renames.php';    // older names of a file
require_once __DIR__.'/place.php';      // putting a subvolume or dataset in place
require_once __DIR__.'/sanoid.php';     // pools whose snapshots sanoid takes
require_once __DIR__.'/holds.php';      // held snapshots
require_once __DIR__.'/schedules.php';  // snapshot and replication schedules
require_once __DIR__.'/remote.php';     // remote servers
require_once __DIR__.'/ssh.php';        // logging in to them, and their keys here
require_once __DIR__.'/bases.php';      // replication bases on them

// ---- Replies and tasks ----

// Restores and replicates run as Unraid tasks (scripts/snapshot-browser-task):
// output goes to the task window and the process lives outside the web request.
define('TASK', defined('SNAPSHOT_BROWSER_TASK'));

// task hands $args to an Unraid task (base64url JSON: no spaces, no '=').
function task($args) {
  reply(['task' => 'snapshot-browser-task '.rtrim(strtr(base64_encode(json_encode($args)), '+/', '-_'), '=')]);
}

// The task window inserts what it gets as HTML, and file names end up in it.
function out($s) { publish('plugins', htmlspecialchars($s, ENT_QUOTES | ENT_SUBSTITUTE, 'UTF-8'), 1, false); }

function reply($data) {
  // From the command line (scripts/autorepl) an error is an exception.
  if (defined('SNAPSHOT_BROWSER_CLI')) {
    if (isset($data['error'])) throw new RuntimeException($data['error']);
    return;
  }
  if (!TASK) { echo json_encode($data); exit; }
  if (isset($data['error'])) { out("Error: {$data['error']}\n"); out('_ERROR_'); out('_DONE_'); exit(1); }
  if (isset($data['msg'])) out($data['msg']."\n");
  out('_DONE_');
  exit(0);
}

function fail($msg) { reply(['error' => $msg]); }

// ---- Commands ----

// run executes argv without a shell, with $in as its input if given; returns
// [exit code, stdout, stderr].
function run(array $argv, $in = null) {
  $p = @proc_open($argv, ($in === null ? [] : [['pipe', 'r']]) + [1 => ['pipe', 'w'], 2 => ['pipe', 'w']], $pipes);
  if (!is_resource($p)) return [1, '', 'cannot run '.$argv[0]];
  if ($in !== null) { @fwrite($pipes[0], $in); fclose($pipes[0]); }
  $out = stream_get_contents($pipes[1]);
  $err = stream_get_contents($pipes[2]);
  fclose($pipes[1]); fclose($pipes[2]);
  return [proc_close($p), $out, $err];
}

// stream runs argv with its output (stdout and stderr) going to the task
// window, and returns its exit code. Whole lines are sent; a progress update
// (rsync starts it with \r) is sent ending in \r, which the window redraws
// in place. $each, if given, gets each line (with its ending) and returns
// what to send instead, or null to send nothing.
function stream(array $argv, $each = null) {
  $p = proc_open($argv, [1 => ['pipe', 'w'], 2 => ['redirect', 1]], $pipes);
  if (!is_resource($p)) return 127;
  $buf = '';
  while (($c = fread($pipes[1], 8192)) !== false && $c !== '') {
    $buf .= $c;
    while (preg_match('/^([^\r\n]*)([\r\n])/', $buf, $m)) {
      $buf = substr($buf, strlen($m[0]));
      if ($m[1] === '') continue;
      $s = $each ? $each($m[1].$m[2]) : $m[1].$m[2];
      if ($s !== null && $s !== '') out($s);
    }
  }
  if ($buf !== '') { $s = $each ? $each("$buf\n") : "$buf\n"; if ($s !== null && $s !== '') out($s); }
  fclose($pipes[1]);
  return proc_close($p);
}

// must runs argv or fails; $stream sends its output to the task window.
function must(array $argv, $stream = false) {
  if (TASK && $stream) {
    if (stream($argv) != 0) fail($argv[0].' failed');
    return '';
  }
  [$rc, $out, $err] = run($argv);
  if ($rc != 0) fail(trim($err ?: $out) ?: implode(' ', $argv).' failed');
  return $out;
}

// pipe runs "a | b"; returns [exit code, stderr].
function pipe(array $a, array $b) {
  $q = fn($v) => implode(' ', array_map('escapeshellarg', $v));
  [$rc, , $err] = run(['bash', '-c', 'set -o pipefail; '.$q($a).' | '.$q($b)]);
  return [$rc, trim($err)];
}

// lines splits a command's output, without the empty ones.
function lines($out) { return array_values(array_filter(explode("\n", $out), 'strlen')); }

// ---- Pools and names ----

// pools returns mounted btrfs/zfs filesystems as id => [fs, z: the zfs root
// dataset]: pools, array disks and Unassigned Devices drives all count. The id is
// the mountpoint under /mnt ("cache", "disk2", "disks/recon").
function pools() { return engine_or_fail(['pools']); }

// pool_of finds the filesystem id holding an absolute path (deepest mount wins).
function pool_of($pools, $path) {
  $best = '';
  foreach ($pools as $id => $_)
    if (($path == "/mnt/$id" || strpos($path, "/mnt/$id/") === 0) && strlen($id) > strlen($best)) $best = $id;
  return $best;
}

// label names <rel> on a pool for messages, zname its zfs dataset, and rel_of
// is the other way round (rel '' is the pool itself).
function label($pool, $rel) { return $rel === '' ? $pool : "$pool/$rel"; }
function zname($z, $rel) { return label($z, $rel); }
// counted(2, 'snapshot') is "2 snapshots".
function counted($n, $word) { return "$n $word".($n == 1 ? '' : 's'); }
function rel_of($z, $ds) { return $ds === $z ? '' : substr($ds, strlen($z) + 1); }

// A relative name: path segments, no "..", nothing under a snapshot folder.
function valid_rel($rel) {
  if (!preg_match('#^[A-Za-z0-9_][A-Za-z0-9 _.:+-]*(/[A-Za-z0-9_][A-Za-z0-9 _.:+-]*)*$#', $rel)) return false;
  return !preg_match('#(^|/)\.\.?(/|$)#', $rel) && !preg_match('#^\.snapshots(/|$)#', $rel);
}

// valid_pool: a pool's id (see pools), as in schedules and requests.
function valid_pool($id) { return (bool)preg_match('#^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)?$#', $id); }
function valid_snap($s) { return (bool)preg_match('/^[A-Za-z0-9_][A-Za-z0-9_.:+-]*$/', $s); }

// STAMP matches the time in a snapshot name: YYYYMMDD-HHMMSS (what this plugin
// writes), or sanoid's YYYY-MM-DD_HH:MM:SS (dashes too).
const STAMP = '(\d{8}-\d{6}|\d{4}-\d\d-\d\d_\d\d[-:]\d\d[-:]\d\d)';

// stamp is the time part of the names this plugin writes now.
function stamp() { return date('Ymd-His'); }

// ---- Settings, kept on the flash drive ----
// Which subvolumes/datasets the pool tables leave out, and Destructive mode.
// Docker's image layers (64 hex digits, maybe -init; btrfs and zfs storage
// drivers make one per layer) are hidden by default.
const SETTINGS = CONFIG.'/settings.json';

function settings() {
  $s = @json_decode(@file_get_contents(SETTINGS), true);
  $hide = array_filter(array_map('strval', (array)($s['hide'] ?? [])), 'strlen');
  // sanoid: the pools whose snapshots sanoid takes, its sanoid.conf, and when
  // it runs ('': not from here).
  $sanoid = array_filter(array_map('strval', (array)($s['sanoid'] ?? [])), 'valid_pool');
  $conf = (string)($s['sanoid_conf'] ?? '');
  $cron = (string)($s['sanoid_cron'] ?? SANOID_CRON);
  return ['hide_docker' => (bool)($s['hide_docker'] ?? true), 'hide' => array_values($hide),
    'destructive' => (bool)($s['destructive'] ?? false), 'main' => (bool)($s['main'] ?? true),
    'sanoid' => array_values($sanoid), 'sanoid_conf' => sanoid_conf_ok($conf) ? $conf : SANOID_CONF,
    'sanoid_cron' => $cron === '' || cron_ok($cron) ? $cron : SANOID_CRON];
}

function save_settings($set) { return save_json(SETTINGS, $set); }

// save_json writes $data to $file in one step; false when it can't.
function save_json($file, $data) {
  @mkdir(dirname($file), 0755, true);
  $json = json_encode($data, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES)."\n";
  return @file_put_contents("$file.tmp", $json) !== false && @rename("$file.tmp", $file);
}
