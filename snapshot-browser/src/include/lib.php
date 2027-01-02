<?php
// Shared by actions.php (the web backend) and the scripts: running commands,
// replying, pools, names and settings, and the files below. Defines
// functions and constants only.
const CONFIG = '/boot/config/plugins/snapshot-browser';
const SCRIPTS = '/usr/local/emhttp/plugins/snapshot-browser/scripts';
// Set while the array is stopping (event/stopping), cleared once started.
const STOPPING = '/var/run/snapshot-browser.stopping';

require_once __DIR__.'/moving.php';     // what is sent and received, in the footer
require_once __DIR__.'/notify.php';     // Unraid notifications
require_once __DIR__.'/listing.php';    // what is on a pool
require_once __DIR__.'/copies.php';     // snapshots that pools share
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
function out($s) {
  if (strpos($s, 'FAILED: ') === 0) $GLOBALS['sb_said'] = trim(substr($s, 8));  // for notify_task
  publish('plugins', htmlspecialchars($s, ENT_QUOTES | ENT_SUBSTITUTE, 'UTF-8'), 1, false);
}

function reply($data) {
  // From the command line (scripts/autosnap), or while try_listing runs, an
  // error is an exception.
  if (defined('SNAPSHOT_BROWSER_CLI') || !empty($GLOBALS['sb_throw'])) {
    if (isset($data['error'])) throw new RuntimeException($data['error']);
    return;
  }
  // File names can hold bytes that aren't UTF-8.
  if (!TASK) { echo json_encode($data, JSON_INVALID_UTF8_SUBSTITUTE); exit; }
  if (isset($data['error'])) {
    out("Error: {$data['error']}\n");
    notify_task($data['error']);
    out('_ERROR_');
    out('_DONE_');
    exit(1);
  }
  if (isset($data['msg'])) out($data['msg']."\n");
  out('_DONE_');
  exit(0);
}

function fail($msg) { reply(['error' => $msg]); }

// ---- Commands ----

// run executes argv without a shell; returns [exit code, stdout, stderr]. $input,
// if given, is a line for it to read.
function run(array $argv, $input = null) {
  $p = proc_open($argv, ($input === null ? [] : [['pipe', 'r']]) + [1 => ['pipe', 'w'], 2 => ['pipe', 'w']], $pipes);
  if (!is_resource($p)) return [1, '', 'cannot run '.$argv[0]];
  if ($input !== null) {
    fwrite($pipes[0], "$input\n");
    fclose($pipes[0]);
    unset($pipes[0]);
  }
  // Both as they come: a command that fills one while the other is read to its
  // end would never finish.
  $said = [1 => '', 2 => ''];
  while ($pipes) {
    $ready = $pipes;
    $none = null;
    if (!@stream_select($ready, $none, $none, null)) continue;  // a signal came
    foreach ($ready as $i => $pipe) {
      $said[$i] .= fread($pipe, 65536);
      if (feof($pipe)) { fclose($pipe); unset($pipes[$i]); }
    }
  }
  return [proc_close($p), $said[1], $said[2]];
}

// stream runs argv with its output (stdout and stderr) going to the task
// window, and returns its exit code. Whole lines are sent; a progress update
// (rsync starts it with \r) is sent ending in \r, which the window redraws
// in place. $each, if given, gets each line (with its ending) and returns
// what to send instead, or null to send nothing. $tick, if given, is called at
// least every 2 seconds.
function stream(array $argv, $each = null, $tick = null) {
  $p = proc_open($argv, [1 => ['pipe', 'w'], 2 => ['redirect', 1]], $pipes);
  if (!is_resource($p)) return 127;
  $buf = '';
  while (true) {
    $ready = [$pipes[1]];
    $none = null;
    $came = @stream_select($ready, $none, $none, $tick ? 2 : null);
    if ($tick) $tick();
    if (!$came) continue;  // nothing yet, or a signal
    if (($c = fread($pipes[1], 8192)) === false || $c === '') break;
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
// dataset], found from /proc/mounts, not Unraid's pool list, so pools, array
// disks and Unassigned Devices drives all count. The id is the mountpoint
// under /mnt ("cache", "disk2", "disks/usb"). btrfs counts only where its
// top level (subvolid=5) is mounted; zfs only a pool's root dataset.
function pools() {
  $res = [];
  foreach (@file('/proc/mounts') ?: [] as $l) {
    [$src, $mnt, $type, $opts] = explode(' ', $l) + ['', '', '', ''];
    $mnt = preg_replace_callback('/\\\\([0-7]{3})/', fn($m) => chr(octdec($m[1])), $mnt);
    // Only /mnt/<pool or disk> and /mnt/disks|remotes/<drive>: deeper
    // mounts are bind mounts of a folder (Docker's btrfs driver makes one
    // of its folder in system/docker), not a filesystem of their own.
    if (!preg_match('#^/mnt/([^/]+|(?:disks|remotes)/[^/]+)$#', $mnt, $m) || isset($res[$m[1]])) continue;
    if ($type == 'zfs' && strpos($src, '/') === false) $res[$m[1]] = ['fs' => 'zfs', 'z' => $src];
    elseif ($type == 'btrfs' && preg_match('/(^|,)subvolid=5(,|$)/', $opts))
      $res[$m[1]] = ['fs' => 'btrfs', 'z' => null, 'src' => $src];
  }
  // One filesystem mounted twice (same device, same zfs pool) shows once,
  // under its pool's own name rather than a drive path.
  $seen = [];
  foreach ($res as $id => $p) {
    $key = $p['fs'].':'.($p['z'] ?? $p['src']);
    if (isset($seen[$key]) && strpos($id, '/') !== false) { unset($res[$id]); continue; }
    if (isset($seen[$key])) unset($res[$seen[$key]]);
    $seen[$key] = $id;
  }
  return $res;
}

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
const NAME_RULE = 'Only plain English letters, numbers, spaces and _ . : + - are allowed in names';
function valid_rel($rel) {
  if (!preg_match('#^[A-Za-z0-9_][A-Za-z0-9 _.:+-]*(/[A-Za-z0-9_][A-Za-z0-9 _.:+-]*)*$#D', $rel)) return false;
  return !preg_match('#(^|/)\.\.?(/|$)#', $rel) && !preg_match('#^\.snapshots(/|$)#', $rel);
}

// valid_pool: a pool's id (see pools), as in schedules and requests.
function valid_pool($id) { return (bool)preg_match('#^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)?$#D', $id); }
function valid_snap($s) { return (bool)preg_match('/^[A-Za-z0-9_][A-Za-z0-9_.:+-]*$/D', $s); }

// stamp_time reads the time in a snapshot name: YYYYMMDD-HHMMSS (what
// this plugin writes), or sanoid's YYYY-MM-DD_HH:MM:SS (dashes too). null if it is neither.
const STAMP = '(\d{8}-\d{6}|\d{4}-\d\d-\d\d_\d\d[-:]\d\d[-:]\d\d)';

function stamp_time($s) {
  $d = preg_replace('/\D/', '', $s);
  $t = strtotime(substr($d, 0, 8).' '.substr($d, 8, 2).':'.substr($d, 10, 2).':'.substr($d, 12, 2));
  return $t === false ? null : $t;
}

// named_time is when a snapshot was taken by its name, for the names this
// plugin gives (autosnap_, manual_, rollback_), held or not; null for others.
function named_time($name) {
  return preg_match('/^(autosnap|manual|rollback)_'.STAMP.'(_[a-z]+)?$/', own_name($name), $m) ? stamp_time($m[2]) : null;
}

// stamp is the time part of the names this plugin writes now.
function stamp() { return date('Ymd-His'); }

// ---- Settings, kept on the flash drive ----
// Which subvolumes/datasets the pool tables leave out, and Destructive mode.
// Docker's image layers (64 hex digits, maybe -init; btrfs and zfs storage
// drivers make one per layer) are hidden by default.
const SETTINGS = CONFIG.'/settings.json';

function settings() {
  $s = read_json(SETTINGS);
  $hide = array_filter(array_map('strval', (array)($s['hide'] ?? [])), 'strlen');
  // sanoid: the pools whose snapshots sanoid takes, its sanoid.conf, and when
  // it and this plugin's schedules run ('': sanoid not from here, those every 15 minutes).
  $sanoid = array_filter(array_map('strval', (array)($s['sanoid'] ?? [])), 'valid_pool');
  $conf = (string)($s['sanoid_conf'] ?? '');
  $cron = (string)($s['sanoid_cron'] ?? SANOID_CRON);
  return ['hide_docker' => (bool)($s['hide_docker'] ?? true), 'hide' => array_values($hide),
    'destructive' => (bool)($s['destructive'] ?? false), 'main' => (bool)($s['main'] ?? true),
    'sanoid' => array_values($sanoid), 'sanoid_conf' => sanoid_conf_ok($conf) ? $conf : SANOID_CONF,
    'sanoid_cron' => $cron === '' || check_ok($cron) ? $cron : SANOID_CRON];
}

function save_settings($set) { return save_json(SETTINGS, $set); }

// docker_dir is Docker's folder (directory mode) relative to pool $pool,
// from Unraid's Docker settings: everything under it is image layers
// (docker/btrfs/subvolumes/*, zfs datasets, ...). A /mnt/user/<share>
// path counts for any pool, since the share may live on any of them.
function docker_dir($pool) {
  $cfg = @parse_ini_file('/boot/config/docker.cfg');
  $d = rtrim($cfg['DOCKER_IMAGE_FILE'] ?? '', '/');
  if ($d === '' || preg_match('/\.img$/', $d)) return null;
  if (preg_match('#^/mnt/(user0?|rootshare)/(.+)$#', $d, $m)) return $m[2];
  return strpos($d, "/mnt/$pool/") === 0 ? substr($d, strlen("/mnt/$pool/")) : null;
}

// hidden says whether a pool table leaves out rel: * in a pattern matches
// anything, / included, and a pattern matches the whole name.
function hidden($rel, $set) {
  if ($rel === '' || $rel === '.snapshots') return false;
  if ($set['hide_docker']) {
    if (!empty($set['docker']) && strpos($rel, $set['docker'].'/') === 0) return true;
    if (preg_match('/(^|\/)[0-9a-f]{64}(-init)?$/', $rel)) return true;
  }
  foreach ($set['hide'] as $p) if (fnmatch($p, $rel)) return true;
  return false;
}

// read_json gives what save_json saved, [] when there is no file yet. One that
// can't be read is an error, not "nothing saved": the next save would wipe it.
function read_json($file) {
  if (!file_exists($file)) return [];
  $data = json_decode((string)@file_get_contents($file), true);
  if (!is_array($data)) throw new RuntimeException("$file is damaged: put back a copy of it, or delete it to start over");
  return $data;
}
// save_json writes $data to $file in one step; false when it can't.
function save_json($file, $data) {
  @mkdir(dirname($file), 0755, true);
  $json = json_encode($data, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES);
  return $json !== false && @file_put_contents("$file.tmp", "$json\n") !== false && @rename("$file.tmp", $file);
}
// posted reads a list the page sends as JSON.
function posted($field) {
  $list = json_decode($_POST[$field] ?? '', true);
  return is_array($list) ? $list : fail("Bad request: no $field");
}
