<?php
// Remote servers: both run this plugin, and the source server logs in to the target over ssh.
// Its key may only run scripts/remote-serve there, for the pools picked for it.

const REMOTES = CONFIG.'/remotes.json';

// ---- remotes.json ----

// Read the servers: servers [name, key, host, port], send [name, host, port, pools it offered],
// accept [name, key, pools, from, enabled].
function readRemotes() {
  $saved = readJson(REMOTES);
  $listRows = fn($list) => array_filter((array)($saved[$list] ?? []), 'is_array');
  $servers = [];
  // Older files have no server list.
  foreach (isset($saved['servers']) ? $listRows('servers') : array_merge($listRows('send'), $listRows('accept')) as $row) {
    $name = (string)($row['name'] ?? '');
    if ($name === '') continue;
    $servers[$name] ??= ['name' => $name, 'key' => '', 'host' => '', 'port' => 22];
    if (($row['key'] ?? '') !== '') $servers[$name]['key'] = (string)$row['key'];
    if (($row['host'] ?? '') === '') continue;
    $servers[$name]['host'] = (string)$row['host'];
    $servers[$name]['port'] = (int)($row['port'] ?? 22) ?: 22;
  }
  $sendList = $acceptList = [];
  foreach ($listRows('send') as $row) {
    $server = $servers[(string)($row['name'] ?? '')] ?? null;
    if (!$server || $server['host'] === '') continue;
    ['name' => $name, 'host' => $host, 'port' => $port] = $server;
    $sendList[] = ['name' => $name, 'host' => $host, 'port' => $port, 'pools' => validOfferedPools($row['pools'] ?? [])];
  }
  foreach ($listRows('accept') as $acceptRow) {
    $server = $servers[(string)($acceptRow['name'] ?? '')] ?? null;
    if (!$server) continue;
    // The first version had one pool.
    $pools = $acceptRow['pools'] ?? (isset($acceptRow['pool']) ? [$acceptRow['pool']] : []);
    $acceptList[] = ['name' => $server['name'], 'key' => $server['key'], 'pools' => uniquePoolIds($pools),
      'from' => (string)($acceptRow['from'] ?? ''), 'enabled' => !empty($acceptRow['enabled'])];
  }
  return ['servers' => array_values($servers), 'send' => $sendList, 'accept' => $acceptList];
}
// Keep the btrfs and zfs ones of pool => fs.
function validOfferedPools($pools) {
  return array_filter(array_map('strval', (array)$pools), fn($fs) => in_array($fs, ['btrfs', 'zfs'], true));
}
function uniquePoolIds($pools) { return array_values(array_unique(array_map('strval', (array)$pools))); }
function findSendServer($name) {
  foreach (readRemotes()['send'] as $server) if ($server['name'] === $name) return $server;
  return null;
}
function findAcceptedServer($name) {
  foreach (readRemotes()['accept'] as $server) if ($server['name'] === $name) return $server;
  return null;
}

// Run $callback while no other change to the file can happen.
function withRemotesLock($callback) {
  $lock = fopen('/var/run/snapshot-browser-remotes.lock', 'c');
  if ($lock) flock($lock, LOCK_EX);
  try { return $callback(); } finally { if ($lock) fclose($lock); }
}
// Save them; send and accept only name the server.
function writeRemotes($remotes) {
  $saved = ['servers' => [], 'send' => [], 'accept' => []];
  $pickFields = fn($row, ...$fields) => array_intersect_key($row, array_flip($fields));
  foreach ($remotes['servers'] as $server) $saved['servers'][] = $pickFields($server, 'name', 'key', 'host', 'port');
  foreach ($remotes['send'] as $sendServer) $saved['send'][] = ['name' => $sendServer['name'], 'pools' => (object)$sendServer['pools']];
  foreach ($remotes['accept'] as $acceptServer) $saved['accept'][] = $pickFields($acceptServer, 'name', 'pools', 'from', 'enabled');
  return writeJson(REMOTES, $saved);
}
// Check and save the lists of the Remote tab, then update authorized_keys. Throws what is wrong.
function saveRemotes($servers, $send, $accept, $pools) {
  return withRemotesLock(function() use ($servers, $send, $accept, $pools) {
    $oldRemotes = readRemotes();
    $newRemotes = ['servers' => checkServers((array)$servers, $oldRemotes)];
    $newRemotes['send'] = checkSendList((array)$send, $newRemotes['servers'], $oldRemotes);
    $newRemotes['accept'] = checkAcceptList((array)$accept, $newRemotes['servers'], $oldRemotes, $pools);
    if (!writeRemotes($newRemotes)) throw new RuntimeException('Cannot save the remote servers');
    // Forget the host key of a server that is gone or has another address.
    $formatAddress = fn($server) => $server ? "$server[host]:$server[port]" : '';
    $serversByName = array_column($newRemotes['servers'], null, 'name');
    foreach ($oldRemotes['servers'] as $server) {
      if ($server['host'] === '' || $formatAddress($serversByName[$server['name']] ?? null) === $formatAddress($server)) continue;
      forgetHostKey($server['host'], $server['port']);
    }
    // One no longer sent to needs no holds.
    foreach (array_diff(array_column($oldRemotes['send'], 'name'), array_column($newRemotes['send'], 'name')) as $name)
      foreach ($pools as $poolInfo) if ($poolInfo['fs'] == 'zfs') zfsReleaseSent($poolInfo['z'], $name);
    if (!syncAuthorizedKeys($newRemotes['accept'])) throw new RuntimeException('Saved, but cannot update '.AUTH_KEYS);
    return $newRemotes;
  });
}
// Check the servers; each is named by the comment of its key.
function checkServers($rows, $oldRemotes) {
  $namesByKey = [];  // key => name
  foreach ($oldRemotes['servers'] as $server) if ($key = parsePublicKey($server['key'])) $namesByKey[$key] = $server['name'];
  $localKey = parsePublicKey(localPublicKey());
  $servers = $takenNames = [];
  $check = function($isOk, $problem) { if (!$isOk) throw new RuntimeException($problem); };
  foreach (array_values($rows) as $i => $row) {
    $rowLabel = 'Server '.($i + 1);
    $pastedKey = (string)($row['key'] ?? '');
    $key = parsePublicKey($pastedKey);
    $check($key, "$rowLabel: the key is not an SSH public key (paste the whole line from the other server's Remote tab, "
      .'ssh-ed25519 AAAA... snapshot-browser@name)');
    $check($key !== $localKey, "$rowLabel: that is this server's own key. Paste the key shown on the other server's Remote tab");
    $check(!isset($takenNames[$key]), "$rowLabel: the same key as ".($takenNames[$key] ?? ''));
    $name = nameFromKey($pastedKey) ?: ($namesByKey[$key] ?? '');
    $check($name !== '', "$rowLabel: the key has no name at its end (snapshot-browser@name): paste the whole line");
    $check(isServerName($name), "$rowLabel: cannot name a server $name (letters, digits, - and _)");
    $check(!in_array($name, $takenNames, true), "Two servers are named $name: each server's key must end in its own name");
    $host = trim((string)($row['host'] ?? ''));
    $port = (int)($row['port'] ?? 22) ?: 22;
    $check($host === '' || isValidHost($host), "Bad host for $name: $host");
    $check($port >= 1 && $port <= 65535, "Bad SSH port for $name");
    $takenNames[$key] = $name;
    $servers[] = ['name' => $name, 'key' => $key, 'host' => $host, 'port' => $port];
  }
  return $servers;
}
// Check the lists of Send and Accept, which give a server by its row.
function checkSendList($rows, $servers, $oldRemotes) {
  $knownPools = array_column($oldRemotes['send'], 'pools', 'name');
  $sendList = [];
  foreach ($rows as $row) {
    $server = is_numeric($row) ? $servers[(int)$row] ?? null : null;
    if (!$server || isset($sendList[$server['name']])) continue;
    ['name' => $name, 'host' => $host, 'port' => $port] = $server;
    if ($host === '') throw new RuntimeException("Give $name a host to send to it");
    // Keep what it offered until the next login.
    $sendList[$name] = ['name' => $name, 'host' => $host, 'port' => $port, 'pools' => $knownPools[$name] ?? []];
  }
  return array_values($sendList);
}
function checkAcceptList($rows, $servers, $oldRemotes, $pools) {
  $oldPools = array_column($oldRemotes['accept'], 'pools', 'name');
  $acceptList = $seenNames = [];
  foreach ($rows as $row) {
    $server = is_numeric($row['server'] ?? '') ? $servers[(int)$row['server']] ?? null : null;
    if (!$server || isset($seenNames[$server['name']])) continue;
    $name = $server['name'];
    $seenNames[$name] = 1;
    $isEnabled = !empty($row['enabled']);
    $pickedPools = uniquePoolIds($row['pools'] ?? []);
    if (!$isEnabled && !$pickedPools) continue;
    if (!$pickedPools) throw new RuntimeException("Pick at least one pool or disk for $name to receive on");
    // A pool saved before may be unplugged now.
    $unknownPools = array_diff($pickedPools, array_keys($pools), $oldPools[$name] ?? []);
    if ($unknownPools) throw new RuntimeException(reset($unknownPools).' is not a btrfs or zfs pool or disk here');
    $allowedHosts = preg_replace('/\s+/', '', (string)($row['from'] ?? ''));
    if (!isValidFrom($allowedHosts))
      throw new RuntimeException("Bad host list for $name: $allowedHosts (hosts or IPs, comma separated; * and CIDR allowed)");
    $acceptList[] = ['name' => $name, 'key' => $server['key'], 'pools' => $pickedPools, 'from' => $allowedHosts, 'enabled' => $isEnabled];
  }
  return $acceptList;
}
// Save the pools a server offers this one.
function saveOfferedPools($name, $offeredPools) {
  $offeredPools = validOfferedPools($offeredPools);
  withRemotesLock(function() use ($name, $offeredPools) {
    $remotes = readRemotes();
    $index = array_search($name, array_column($remotes['send'], 'name'), true);
    if ($index === false || $remotes['send'][$index]['pools'] == $offeredPools) return;
    $remotes['send'][$index]['pools'] = $offeredPools;
    writeRemotes($remotes);
  });
}
// ---- Targets ----

// Split remote:<server>:<pool> into [server, pool], null for a pool here.
function parseRemoteTarget($target) { return preg_match('/^remote:([^:]+):([^:]+)$/', (string)$target, $match) ? [$match[1], $match[2]] : null; }
// List the remote pools a $fs source can go to.
function listRemoteTargets($fs) {
  $targets = [];
  foreach (readRemotes()['send'] as $server)
    foreach (array_keys($server['pools'], $fs, true) as $pool) $targets["remote:$server[name]:$pool"] = "$server[name]:".preg_replace('#^disks/#', '', $pool);
  return $targets;
}

// ---- SSH: keys, who may log in here, and requests to the others ----

const SSH_DIR = CONFIG.'/ssh';
const SSH_KEY = SSH_DIR.'/id_ed25519';
const KNOWN_HOSTS = SSH_DIR.'/known_hosts';
// All requests to a server share one login for 10 minutes, on a socket of our own.
// scripts/remote-ssh has the same; scripts/stop-runs closes them.
const SHARED_LOGIN = ['ControlMaster=auto', 'ControlPersist=10m', 'ControlPath=/var/run/snapshot-browser-ssh-%C'];
// Must be the same on both servers.
const REMOTE_PROTOCOL = 4;
const OTHER_VERSION = 'runs a different version of the plugin; update both';
// A link to the flash on Unraid, so it survives a reboot.
define('AUTH_KEYS', getenv('SB_AUTH_KEYS') ?: '/root/.ssh/authorized_keys');

// ---- Names, hosts and keys ----

function isServerName($name) { return (bool)preg_match('/^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$/D', $name); }
const KEY_TYPES = ['ssh-ed25519', 'ssh-rsa', 'ecdsa-sha2-nistp256', 'ecdsa-sha2-nistp384', 'ecdsa-sha2-nistp521',
  'sk-ssh-ed25519@openssh.com'];
function isValidHost($host) { return (bool)preg_match('/^[A-Za-z0-9][A-Za-z0-9.:-]{0,252}$/', $host); }
// Hosts, addresses and patterns a key may log in from.
function isValidFrom($allowedHosts) { return $allowedHosts === '' || (bool)preg_match('#^!?[A-Za-z0-9.:*?/-]+(,!?[A-Za-z0-9.:*?/-]+)*$#', $allowedHosts); }

// Check a public key and drop its comment and options. null when it isn't one.
function parsePublicKey($text) {
  $fields = preg_split('/\s+/', trim((string)$text));
  if (count($fields) < 2 || !in_array($fields[0], KEY_TYPES, true) || !preg_match('#^[A-Za-z0-9+/]{60,}={0,3}$#', $fields[1])) return null;
  return "$fields[0] $fields[1]";
}

// The server name in a key's comment, snapshot-browser@<name>.
function nameFromKey($text) {
  $fields = preg_split('/\s+/', trim((string)$text), 3);
  $comment = trim($fields[2] ?? '');
  if ($comment === '') return '';
  $comment = substr($comment, strrpos($comment, '@') === false ? 0 : strrpos($comment, '@') + 1);
  $comment = preg_replace('/[^A-Za-z0-9_-]+/', '-', explode('.', $comment)[0]);
  return substr(ltrim($comment, '-_'), 0, 32);
}

// ---- authorized_keys ----

// How a line of ours ends.
const OUR_KEY = '/ snapshot-browser[@:](\S+)$/D';
// Put the enabled servers in authorized_keys, keep all other lines, and log out the ones that changed.
function syncAuthorizedKeys($acceptList = null) {
  // Not readable is not empty: root's other keys would be lost.
  $oldText = file_exists(AUTH_KEYS) ? @file_get_contents(AUTH_KEYS) : '';
  if ($oldText === false) return false;
  $keptLines = $oldLines = [];
  foreach (preg_split('/\r?\n/', rtrim($oldText)) as $line) {
    if (preg_match(OUR_KEY, $line)) $oldLines[] = $line;
    // From older versions.
    elseif ($line !== '' && !preg_match('/^# (BEGIN|END) snapshot-browser paired servers/', $line)) $keptLines[] = $line;
  }
  $newLines = array_filter(array_map('authorizedKeyLine', $acceptList ?? readRemotes()['accept']));
  $keptLines = [...$keptLines, ...array_values($newLines)];
  $newText = $keptLines ? implode("\n", $keptLines)."\n" : '';
  if ($newText === $oldText) return true;
  // Keep it a link to the flash.
  $filePath = is_link(AUTH_KEYS) ? (realpath(AUTH_KEYS) ?: AUTH_KEYS) : AUTH_KEYS;
  $folderPath = dirname($filePath);
  if (!is_dir($folderPath) && !@mkdir($folderPath, 0700, true)) return false;
  $tempPath = $filePath.'.sb.tmp';
  if (@file_put_contents($tempPath, $newText) === false) return false;
  @chmod($tempPath, 0600);
  if (!@rename($tempPath, $filePath)) return false;
  // Only now, so a new login goes by the new lines.
  $removedNames = array_map(fn($line) => preg_match(OUR_KEY, $line, $match) ? $match[1] : '', array_diff($oldLines, $newLines));
  closeLogins(array_filter($removedNames, 'strlen'));
  return true;
}

// ---- Open logins ----

// The sshd process of each login is noted, with its start time as a pid can be used again.
const LOGINS = '/var/run/snapshot-browser-remote-login-';

// A process: [name, parent, start time].
function readProcessInfo($pid) {
  $statText = (string)@file_get_contents("/proc/$pid/stat");
  $nameEnd = strrpos($statText, ')');  // the name can hold spaces and brackets
  if ($nameEnd === false) return null;
  $fields = explode(' ', substr($statText, $nameEnd + 2));
  return [substr($statText, strpos($statText, '(') + 1, $nameEnd - strpos($statText, '(') - 1), (int)$fields[1], $fields[19]];
}
function isSshd($processInfo) { return $processInfo && strpos($processInfo[0], 'sshd') === 0; }
// Note that this process was started by a login of $name.
function recordLogin($name) {
  foreach (glob(LOGINS.'*') ?: [] as $filePath) if (!findLoginServer($filePath)) @unlink($filePath);
  for ($pid = getmypid(); $pid > 1 && ($processInfo = readProcessInfo($pid)); $pid = $processInfo[1]) {
    if (isSshd($processInfo)) {
      // Another request may be reading it.
      if (findLoginServer(LOGINS.$pid) !== $name) @file_put_contents(LOGINS.$pid, "$name $processInfo[2]");
      return;
    }
  }
}
// The server a noted login is of, null when it has closed.
function findLoginServer($filePath) {
  [$name, $startTime] = explode(' ', (string)@file_get_contents($filePath)) + ['', ''];
  $processInfo = readProcessInfo((int)substr($filePath, strlen(LOGINS)));
  return isSshd($processInfo) && $processInfo[2] === $startTime ? $name : null;
}
// Close the logins of these servers.
function closeLogins($names) {
  foreach (glob(LOGINS.'*') ?: [] as $filePath) {
    $name = findLoginServer($filePath);
    if ($name !== null && !in_array($name, $names, true)) continue;
    if ($name !== null) runCommand(['kill', substr($filePath, strlen(LOGINS))]);
    @unlink($filePath);
  }
}

// The authorized_keys line that lets a server run remote-serve and nothing else.
function authorizedKeyLine($server) {
  $key = parsePublicKey($server['key']);
  if (!$server['enabled'] || !$key || !isServerName($server['name'])) return null;
  $allowedHosts = $server['from'] ?? '';
  $fromOption = $allowedHosts !== '' && isValidFrom($allowedHosts) ? ",from=\"$allowedHosts\"" : '';
  return 'command="'.SCRIPTS."/remote-serve $server[name]\",restrict$fromOption $key snapshot-browser@$server[name]";
}

// ---- Requests ----

// This server's public key, made on first use.
function localPublicKey() {
  if (!is_file(SSH_KEY)) {
    @mkdir(SSH_DIR, 0700, true);
    $comment = 'snapshot-browser@'.gethostname();
    [$exitCode, $output, $errorText] = runCommand(['ssh-keygen', '-q', '-t', 'ed25519', '-N', '', '-C', $comment, '-f', SSH_KEY]);
    if ($exitCode != 0) throw new RuntimeException('ssh-keygen: '.trim($errorText ?: $output));
  }
  return trim((string)@file_get_contents(SSH_KEY.'.pub'));
}

// The ssh command that runs $request on a remote server.
function sshCommand($server, $request = [], $waitSeconds = 15) {
  $options = ['BatchMode=yes', 'IdentitiesOnly=yes', 'LogLevel=ERROR', 'StrictHostKeyChecking=accept-new',
    'UserKnownHostsFile='.KNOWN_HOSTS, "ConnectTimeout=$waitSeconds", 'ServerAliveInterval=30', 'ServerAliveCountMax=4',
    ...SHARED_LOGIN];
  $argv = ['ssh', '-T', '-i', SSH_KEY, '-p', (string)$server['port']];
  foreach ($options as $option) array_push($argv, '-o', $option);
  $argv[] = "root@$server[host]";
  if ($request) $argv[] = implode(' ', array_map('rawurlencode', $request));
  return $argv;
}
// Ask a remote server something: [answer, error].
function askRemote($server, $request, $waitSeconds = 15) {
  localPublicKey();
  [$exitCode, $output, $errorText] = runCommand(sshCommand($server, $request, $waitSeconds));
  $data = json_decode($output, true);
  if ($exitCode == 0 && is_array($data)) return [$data, null];
  $reason = trim(preg_replace('/^snapshot-browser: /m', '', $errorText)) ?: "exit code $exitCode";
  return [null, explainSshError($server, $reason)];
}
// Say what to do about a refused login.
function explainSshError($server, $reason) {
  $settingsPlace = 'Remote > Remote Servers';
  if (preg_match('/REMOTE HOST IDENTIFICATION HAS CHANGED|Host key verification failed/', $reason))
    return "$server[host] answers with a different SSH host key than when this server first logged in. "
      ."If it was reinstalled, remove it under $settingsPlace, Apply, then add it again";
  if (preg_match('/Permission denied|publickey/', $reason))
    return "$server[host] does not accept this server's key yet: add it under $settingsPlace on $server[host] "
      ."and tick it under Accept from there ($reason)";
  return $reason;
}
// Ask a server who it is and which pools it offers: [answer, error].
function fetchRemoteInfo($server, $waitSeconds = 15) {
  [$info, $errorText] = askRemote($server, ['info'], $waitSeconds);
  if (!$errorText && ($info['protocol'] ?? 0) != REMOTE_PROTOCOL) $errorText = "$server[name] ".OTHER_VERSION;
  if ($errorText) return [null, $errorText];
  saveOfferedPools($server['name'], array_map(fn($poolInfo) => $poolInfo['fs'] ?? '', (array)($info['pools'] ?? [])));
  return [$info, null];
}
// Forget the host key of a server, and close the login to it.
function forgetHostKey($host, $port) {
  runCommand(['ssh', '-O', 'exit', '-o', SHARED_LOGIN[2], '-p', (string)$port, "root@$host"]);
  if (!is_file(KNOWN_HOSTS)) return;
  runCommand(['ssh-keygen', '-R', $port == 22 ? $host : "[$host]:$port", '-f', KNOWN_HOSTS]);
  @unlink(KNOWN_HOSTS.'.old');
}

// ---- The Remote tab ----

// The Remote tab: servers, keys, copies on a server and restoring them.
function pageRemotes($request) {
  ['cmd' => $command, 'pools' => $pools] = $request;
  $serverName = (string)($_POST['server'] ?? '');

  switch ($command) {
  case 'remotes':
    try { $key = localPublicKey(); } catch (RuntimeException $error) { failWithError($error->getMessage()); }
    $fs = array_map(fn($poolInfo) => $poolInfo['fs'], $pools);
    uksort($fs, 'strnatcasecmp');
    sendReply(readRemotes() + ['key' => $key, 'host' => gethostname(), 'pools' => (object)$fs]);

  case 'saveremotes':
    $postedLists = array_map('parsePostedList', ['servers', 'send', 'accept']);
    try { $saved = saveRemotes(...$postedLists, pools: $pools); } catch (RuntimeException $error) { failWithError($error->getMessage()); }
    sendReply(['ok' => true] + $saved);

  case 'testremote':
    $server = findSendServer($serverName) ?? failWithError('No such remote server');
    [$info, $errorText] = fetchRemoteInfo($server);
    if ($errorText) failWithError($errorText);
    sendReply(['ok' => true, 'info' => $info] + readRemotes());

  case 'remotetargets':
    // Ask each server what it offers now; one that doesn't answer keeps what it offered last.
    foreach (readRemotes()['send'] as $server) fetchRemoteInfo($server, 4);
    sendReply(['targets' => (object)listRemoteTargets((string)($_POST['fs'] ?? ''))]);

  case 'remotebases':
    // The last answers, or asked again with refresh, so a server that is off holds up no page.
    sendReply(listRemoteBases($pools, !empty($_POST['refresh'])));

  case 'remoteinv':
    $server = findSendServer($serverName) ?? failWithError('No such remote server');
    [$inventory, $errorText] = askRemote($server, ['inventory', 'restore']);
    if ($errorText) failWithError($errorText);
    $poolsByFs = [];
    foreach ($pools as $pool => $poolInfo) $poolsByFs[$poolInfo['fs']][] = $pool;
    $remotePools = $inventory['pools'] ?? [];
    sendReply(['there' => (object)$remotePools, 'pools' => (object)$poolsByFs] + matchLocalSnapshots($remotePools, $pools));

  case 'restoreremote':
    // Fetch a copy, as a task: keep only the snapshot, make a copy next to the live one, or restore it.
    $server = findSendServer($serverName) ?? failWithError('No such remote server');
    [$remotePool, $name, $snapshotName, $targetPool] = array_map(fn($field) => (string)($_POST[$field] ?? ''), ['rpool', 'name', 'snap', 'target']);
    $action = (string)($_POST['action'] ?? 'keep');
    if (!isValidName($name)) failWithError(NAME_RULE);
    if (!isValidPool($remotePool)) failWithError('Bad pool');
    if (!isValidSnapshot($snapshotName)) failWithError('Bad snapshot name');
    if (!isset($pools[$targetPool])) failWithError("$targetPool is not a btrfs or zfs pool");
    if (!in_array($action, ['keep', 'next', 'restore'], true)) failWithError('Bad action');
    if (file_exists(STOPPING)) failWithError('The array is stopping');
    ['fs' => $fs, 'z' => $rootDataset] = $pools[$targetPool];
    $rootPath = "/mnt/$targetPool";
    $items = listPool($rootPath, $rootDataset, $fs, false);
    $copyName = substr(restoredCopyPath("$rootPath/$name", $rootPath, true), strlen("$rootPath/"));
    checkRestore($action, $items, $fs, $rootDataset, $targetPool, $name, $copyName);
    if (!TASK) startTask(['cmd' => $command, 'server' => $serverName, 'rpool' => $remotePool, 'name' => $name, 'snap' => $snapshotName, 'target' => $targetPool, 'action' => $action]);
    runOrFail([SCRIPTS.'/restore-remote', $fs, $server['name'], $server['host'], (string)$server['port'], $remotePool, $name, $snapshotName, $targetPool, $rootDataset ?: '-'], true);

    // Fetched into .snapshots, or on zfs as <pool>/<rel>_<snapshot>.
    $srcItem = $fs == 'zfs' ? "$rootDataset/{$name}_$snapshotName@$snapshotName" : "$rootPath/.snapshots/$name/$snapshotName";
    $label = "$name@$snapshotName from $serverName";
    switch ($action) {
    case 'next':
      callFilesystem($fs, 'MakeWritable', $srcItem, $fs == 'zfs' ? "$rootDataset/$copyName" : "$rootPath/$copyName");
      sendReply(['msg' => "Restored $label next to it, as $copyName"]);
    case 'restore':
      if ($fs == 'btrfs') makeParentFolders($rootPath, $name, null);
      callFilesystem($fs, 'MakeWritable', $srcItem, $fs == 'zfs' ? "$rootDataset/$name" : "$rootPath/$name");
      sendReply(['msg' => "Restored $label to $targetPool"]);
    }
    sendReply(['msg' => "Fetched $label"]);
  }
}

// List the bases on remote servers, and the servers that couldn't be asked.
function listRemoteBases($pools, $isRefreshed) {
  $bases = $unknown = [];
  $remoteCopies = ($isRefreshed ? null : readRemoteCopies()) ?? fetchRemoteCopies('refresh');
  if (!$remoteCopies['copies'] && !$remoteCopies['unknown']) $pools = [];
  foreach ($pools as $pool => $poolInfo) {
    // Only pools with copies there need to be listed.
    $srcNames = array_filter(array_keys($remoteCopies['copies']), fn($srcName) => strpos((string)$srcName, "$pool/") === 0);
    $items = $srcNames ? tryListPool("/mnt/$pool", $poolInfo['z'], $poolInfo['fs'], false) ?? [] : [];
    $unknown += markRemoteBases($items, $pool, $poolInfo['fs'], "/mnt/$pool", $remoteCopies);
    foreach ($items as $relPath => $item)
      foreach ($item['snaps'] as $snapshotName => $snapshot) if (isset($snapshot['remote'])) $bases[$pool][$relPath][$snapshotName] = $snapshot['remote'];
  }
  return ['bases' => (object)$bases, 'unknown' => (object)$unknown];
}

// For the restore popup: the base of each copy, and which ones are live on the pools here.
function matchLocalSnapshots($remotePools, $pools) {
  $names = $bases = $liveNames = [];
  foreach ($remotePools as $remoteInfo) $names += $remoteInfo['copies'] ?? [];
  $names = array_map('strval', array_keys($names));
  foreach ($pools as $pool => ['fs' => $fs, 'z' => $rootDataset]) {
    if (!$names || !in_array($fs, array_column($remotePools, 'fs'), true)) continue;
    $items = tryListPool("/mnt/$pool", $rootDataset, $fs, false);
    if ($items === null) continue;
    $subvolIds = $fs == 'btrfs' ? btrfsListIds("/mnt/$pool") : [];
    foreach ($remotePools as $remotePool => $remoteInfo) foreach ($remoteInfo['copies'] ?? [] as $copy) {
      if ($remoteInfo['fs'] !== $fs || strpos($copy['from'], "$pool/") !== 0) continue;
      $snapshots = $items[substr($copy['from'], strlen($pool) + 1)]['snaps'] ?? [];
      $sharedSnapshots = matchRemoteSnapshots(listSnapshotIds($snapshots, $fs, "/mnt/$pool", $subvolIds), (array)($copy['ids'] ?? []));
      if ($sharedSnapshots) $bases[$copy['from']][$remotePool] = end($sharedSnapshots);
    }
    $liveNames[$pool] = array_values(array_filter($names, fn($name) => isLiveItem($items, $name)));
  }
  return ['bases' => (object)$bases, 'live' => (object)$liveNames];
}
function isLiveItem($items, $name) { return isset($items[$name]) && empty($items[$name]['orphan']) && empty($items[$name]['recv']); }

// Stop when the restore doesn't fit what is on the pool.
function checkRestore($action, $items, $fs, $rootDataset, $targetPool, $name, $copyName) {
  $isLive = isLiveItem($items, $name);
  if ($action == 'restore') {
    if ($isLive || ($fs == 'zfs' && zfsExists("$rootDataset/$name"))) failWithError("$name already exists on $targetPool");
    if ($fs == 'btrfs' && file_exists("/mnt/$targetPool/$name")) failWithError("/mnt/$targetPool/$name already exists");
  }
  if ($action == 'next' && !$isLive) failWithError("$name is not on $targetPool");
  if ($action == 'next' && (isset($items[$copyName]) || file_exists("/mnt/$targetPool/$copyName"))) failWithError("$copyName already exists on $targetPool");
}
