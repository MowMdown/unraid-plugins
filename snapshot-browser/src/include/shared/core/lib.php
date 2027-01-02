<?php
// What everything uses: tasks and replies, commands, pools and names, settings.
const CONFIG = '/boot/config/plugins/snapshot-browser';
const SCRIPTS = '/usr/local/emhttp/plugins/snapshot-browser/scripts';
// Exists while the array is stopping.
const STOPPING = '/var/run/snapshot-browser.stopping';

require_once __DIR__.'/paths.php';           // putting a subvolume or dataset in place
require_once __DIR__.'/notify.php';          // Unraid notifications
require_once __DIR__.'/footer.php';          // what is sent and received, in the footer
require_once __DIR__.'/../pools.php';        // what is on a pool
require_once __DIR__.'/../snapshots.php';    // held snapshots
require_once __DIR__.'/../schedules.php';    // snapshot and replication schedules
require_once __DIR__.'/../cron.php';         // the crontab, and the scripts it runs
require_once __DIR__.'/../replication.php';  // snapshots that pools and servers share
require_once __DIR__.'/../remotes.php';      // remote servers
// Both filesystems have the same jobs; the rest of theirs is loaded by actions.php.
require_once __DIR__.'/../../zfs/listing.php';
require_once __DIR__.'/../../zfs/snapshots.php';
require_once __DIR__.'/../../zfs/sanoid.php';
require_once __DIR__.'/../../btrfs/listing.php';
require_once __DIR__.'/../../btrfs/snapshots.php';

// Do a job the way the pool's filesystem does it: callFilesystem('zfs', 'Create', ...) calls zfsCreate.
function callFilesystem($fs, $job, ...$args) { return "$fs$job"(...$args); }

// ---- Replies and tasks ----

// A task runs outside the web request, and its output goes to the task window.
define('TASK', defined('SNAPSHOT_BROWSER_TASK'));

// Start an Unraid task that does $request.
function startTask($request) {
  sendReply(['task' => 'snapshot-browser-task '.rtrim(strtr(base64_encode(json_encode($request)), '+/', '-_'), '=')]);
}

// The task window shows it as HTML, so names are escaped.
function printToTask($text) {
  if (strpos($text, 'FAILED: ') === 0) $GLOBALS['sb_said'] = trim(substr($text, 8));  // for notifyTaskFailure
  publish('plugins', htmlspecialchars($text, ENT_QUOTES | ENT_SUBSTITUTE, 'UTF-8'), 1, false);
}

function sendReply($data) {
  // In a script, and while tryListPool runs, an error is an exception.
  if (defined('SNAPSHOT_BROWSER_CLI') || !empty($GLOBALS['sb_throw'])) {
    if (isset($data['error'])) throw new RuntimeException($data['error']);
    return;
  }
  // Names can hold bytes that aren't UTF-8.
  if (!TASK) { echo json_encode($data, JSON_INVALID_UTF8_SUBSTITUTE); exit; }
  if (isset($data['error'])) {
    printToTask("Error: {$data['error']}\n");
    notifyTaskFailure($data['error']);
    printToTask('_ERROR_');
    printToTask('_DONE_');
    exit(1);
  }
  if (isset($data['msg'])) printToTask($data['msg']."\n");
  printToTask('_DONE_');
  exit(0);
}

function failWithError($message) { sendReply(['error' => $message]); }

// ---- Commands ----

// Run a command without a shell: [exit code, output, errors]. $input is a line for it to read.
function runCommand(array $argv, $input = null) {
  $process = proc_open($argv, ($input === null ? [] : [['pipe', 'r']]) + [1 => ['pipe', 'w'], 2 => ['pipe', 'w']], $pipes);
  if (!is_resource($process)) return [1, '', 'cannot run '.$argv[0]];
  if ($input !== null) {
    fwrite($pipes[0], "$input\n");
    fclose($pipes[0]);
    unset($pipes[0]);
  }
  // Read both at once: a command stops when one of them is full.
  $outputs = [1 => '', 2 => ''];
  while ($pipes) {
    $readyPipes = $pipes;
    $none = null;
    if (!@stream_select($readyPipes, $none, $none, null)) continue;  // a signal came
    foreach ($readyPipes as $i => $pipe) {
      $outputs[$i] .= fread($pipe, 65536);
      if (feof($pipe)) { fclose($pipe); unset($pipes[$i]); }
    }
  }
  return [proc_close($process), $outputs[1], $outputs[2]];
}

// Run a command with its output in the task window. Returns the exit code.
// $onLine can change a line or drop it (null); $onTick is called at least every 2 seconds.
function streamCommand(array $argv, $onLine = null, $onTick = null) {
  $process = proc_open($argv, [1 => ['pipe', 'w'], 2 => ['redirect', 1]], $pipes);
  if (!is_resource($process)) return 127;
  $buffer = '';
  while (true) {
    $readyPipes = [$pipes[1]];
    $none = null;
    $hasOutput = @stream_select($readyPipes, $none, $none, $onTick ? 2 : null);
    if ($onTick) $onTick();
    if (!$hasOutput) continue;  // nothing yet, or a signal
    if (($chunk = fread($pipes[1], 8192)) === false || $chunk === '') break;
    $buffer .= $chunk;
    while (preg_match('/^([^\r\n]*)([\r\n])/', $buffer, $match)) {
      $buffer = substr($buffer, strlen($match[0]));
      if ($match[1] === '') continue;
      $text = $onLine ? $onLine($match[1].$match[2]) : $match[1].$match[2];
      if ($text !== null && $text !== '') printToTask($text);
    }
  }
  if ($buffer !== '') { $text = $onLine ? $onLine("$buffer\n") : "$buffer\n"; if ($text !== null && $text !== '') printToTask($text); }
  fclose($pipes[1]);
  return proc_close($process);
}

// Run a command, or fail with what it said. $isStreamed: show its output in the task window.
function runOrFail(array $argv, $isStreamed = false) {
  if (TASK && $isStreamed) {
    if (streamCommand($argv) != 0) failWithError($argv[0].' failed');
    return '';
  }
  [$exitCode, $output, $errorText] = runCommand($argv);
  if ($exitCode != 0) failWithError(trim($errorText ?: $output) ?: implode(' ', $argv).' failed');
  return $output;
}

// Run "a | b": [exit code, errors].
function runPipe(array $firstCommand, array $secondCommand) {
  $quoteCommand = fn($command) => implode(' ', array_map('escapeshellarg', $command));
  [$exitCode, , $errorText] = runCommand(['bash', '-c', 'set -o pipefail; '.$quoteCommand($firstCommand).' | '.$quoteCommand($secondCommand)]);
  return [$exitCode, trim($errorText)];
}

function splitLines($output) { return array_values(array_filter(explode("\n", $output), 'strlen')); }

// ---- Pools and names ----

// List the mounted btrfs and zfs pools and drives: name under /mnt => [fs, z: root dataset].
function listPools() {
  $pools = [];
  foreach (@file('/proc/mounts') ?: [] as $line) {
    [$device, $mountPath, $type, $options] = explode(' ', $line) + ['', '', '', ''];
    $mountPath = preg_replace_callback('/\\\\([0-7]{3})/', fn($match) => chr(octdec($match[1])), $mountPath);
    // Deeper mounts are bind mounts (Docker makes some), not a filesystem of their own.
    if (!preg_match('#^/mnt/([^/]+|(?:disks|remotes)/[^/]+)$#', $mountPath, $match) || isset($pools[$match[1]])) continue;
    if ($type == 'zfs' && strpos($device, '/') === false) $pools[$match[1]] = ['fs' => 'zfs', 'z' => $device];
    elseif ($type == 'btrfs' && preg_match('/(^|,)subvolid=5(,|$)/', $options))
      $pools[$match[1]] = ['fs' => 'btrfs', 'z' => null, 'src' => $device];
  }
  // A filesystem mounted twice is listed once, by its pool name.
  $seenPools = [];
  foreach ($pools as $pool => $poolInfo) {
    $key = $poolInfo['fs'].':'.($poolInfo['z'] ?? $poolInfo['src']);
    if (isset($seenPools[$key]) && strpos($pool, '/') !== false) { unset($pools[$pool]); continue; }
    if (isset($seenPools[$key])) unset($pools[$seenPools[$key]]);
    $seenPools[$key] = $pool;
  }
  return $pools;
}

// Find the pool a path is on.
function findPathPool($pools, $path) {
  $bestPool = '';
  foreach ($pools as $pool => $_)
    if (($path == "/mnt/$pool" || strpos($path, "/mnt/$pool/") === 0) && strlen($pool) > strlen($bestPool)) $bestPool = $pool;
  return $bestPool;
}

// "<pool>/<rel>" for messages, the same as a zfs dataset, and the way back.
function poolItemName($pool, $relPath) { return $relPath === '' ? $pool : "$pool/$relPath"; }
function datasetName($rootDataset, $relPath) { return poolItemName($rootDataset, $relPath); }
// "2 snapshots".
function formatCount($count, $word) { return "$count $word".($count == 1 ? '' : 's'); }
function relativeName($rootDataset, $dataset) { return $dataset === $rootDataset ? '' : substr($dataset, strlen($rootDataset) + 1); }

// No "..", and nothing in .snapshots.
const NAME_RULE = 'Only plain English letters, numbers, spaces and _ . : + - are allowed in names';
function isValidName($relPath) {
  if (!preg_match('#^[A-Za-z0-9_][A-Za-z0-9 _.:+-]*(/[A-Za-z0-9_][A-Za-z0-9 _.:+-]*)*$#D', $relPath)) return false;
  return !preg_match('#(^|/)\.\.?(/|$)#', $relPath) && !preg_match('#^\.snapshots(/|$)#', $relPath);
}

function isValidPool($pool) { return (bool)preg_match('#^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)?$#D', $pool); }
function isValidSnapshot($snapshotName) { return (bool)preg_match('/^[A-Za-z0-9_][A-Za-z0-9_.:+-]*$/D', $snapshotName); }

// Read the time in a snapshot name, this plugin's or sanoid's. null when there is none.
const STAMP = '(\d{8}-\d{6}|\d{4}-\d\d-\d\d_\d\d[-:]\d\d[-:]\d\d)';

function parseTimeStamp($text) {
  $digits = preg_replace('/\D/', '', $text);
  $time = strtotime(substr($digits, 0, 8).' '.substr($digits, 8, 2).':'.substr($digits, 10, 2).':'.substr($digits, 12, 2));
  return $time === false ? null : $time;
}

// When a snapshot was taken by its name, null for a name the plugin didn't give.
function timeFromName($snapshotName) {
  return preg_match('/^(autosnap|manual|rollback)_'.STAMP.'(_[a-z]+)?$/', btrfsPlainName($snapshotName), $match) ? parseTimeStamp($match[2]) : null;
}

function timeStamp() { return date('Ymd-His'); }

// ---- Settings, kept on the flash drive ----
const SETTINGS = CONFIG.'/settings.json';

function readSettings() {
  $saved = readJson(SETTINGS);
  $hiddenPatterns = array_filter(array_map('strval', (array)($saved['hide'] ?? [])), 'strlen');
  // sanoid_cron is also when the schedules run; '' is every 15 minutes, without sanoid.
  $sanoidPools = array_filter(array_map('strval', (array)($saved['sanoid'] ?? [])), 'isValidPool');
  $confPath = (string)($saved['sanoid_conf'] ?? '');
  $cronTime = (string)($saved['sanoid_cron'] ?? SANOID_CRON);
  return ['hide_docker' => (bool)($saved['hide_docker'] ?? true), 'hide' => array_values($hiddenPatterns),
    'destructive' => (bool)($saved['destructive'] ?? false), 'main' => (bool)($saved['main'] ?? true),
    'sanoid' => array_values($sanoidPools), 'sanoid_conf' => isSanoidPath($confPath) ? $confPath : SANOID_CONF,
    'sanoid_cron' => $cronTime === '' || isValidTimer($cronTime) ? $cronTime : SANOID_CRON];
}

function writeSettings($settings) { return writeJson(SETTINGS, $settings); }

// Docker's folder on this pool, from Unraid's settings: all in it is image layers.
function findDockerFolder($pool) {
  $config = @parse_ini_file('/boot/config/docker.cfg');
  $dockerPath = rtrim($config['DOCKER_IMAGE_FILE'] ?? '', '/');
  if ($dockerPath === '' || preg_match('/\.img$/', $dockerPath)) return null;
  if (preg_match('#^/mnt/(user0?|rootshare)/(.+)$#', $dockerPath, $match)) return $match[2];
  return strpos($dockerPath, "/mnt/$pool/") === 0 ? substr($dockerPath, strlen("/mnt/$pool/")) : null;
}

// Whether the tables leave out $relPath: Docker's layers (64 hex digits), or an exclusion.
function isHiddenItem($relPath, $settings) {
  if ($relPath === '' || $relPath === '.snapshots') return false;
  if ($settings['hide_docker']) {
    if (!empty($settings['docker']) && strpos($relPath, $settings['docker'].'/') === 0) return true;
    if (preg_match('/(^|\/)[0-9a-f]{64}(-init)?$/', $relPath)) return true;
  }
  foreach ($settings['hide'] as $pattern) if (fnmatch($pattern, $relPath)) return true;
  return false;
}

// Read a saved file, [] when there is none. A damaged one is an error, or the next save would wipe it.
function readJson($file) {
  if (!file_exists($file)) return [];
  $data = json_decode((string)@file_get_contents($file), true);
  if (!is_array($data)) throw new RuntimeException("$file is damaged: put back a copy of it, or delete it to start over");
  return $data;
}
// Save a file in one step.
function writeJson($file, $data) {
  @mkdir(dirname($file), 0755, true);
  $json = json_encode($data, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES);
  return $json !== false && @file_put_contents("$file.tmp", "$json\n") !== false && @rename("$file.tmp", $file);
}
// Read a list the page sends as JSON.
function parsePostedList($field) {
  $list = json_decode($_POST[$field] ?? '', true);
  return is_array($list) ? $list : failWithError("Bad request: no $field");
}

// A property for the page: its value ('' when not set here), the value in use, and the choices.
function makeProperty($name, $value, $currentValue, $options) {
  if (!in_array($value, $options, true)) $options[] = $value;
  return ['name' => $name, 'value' => $value, 'now' => $currentValue, 'options' => $options];
}

// Read the properties the page wants changed, checked.
function parsePostedProperties($properties) {
  $newValues = parsePostedList('props');
  $options = array_column($properties, 'options', 'name');
  foreach ($newValues as $propertyName => $value) if (!in_array($value, $options[$propertyName] ?? [], true)) failWithError("Bad value for $propertyName");
  return $newValues;
}
