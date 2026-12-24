<?php
// SSH between remote servers: keys, who may log in here, and requests to the
// others. Part of lib.php; the lists of servers are in remote.php.

const SSH_DIR = CONFIG.'/ssh';
const SSH_KEY = SSH_DIR.'/id_ed25519';
const KNOWN_HOSTS = SSH_DIR.'/known_hosts';
// One login per server is shared by all requests to it and closes after 10
// minutes without any, so the other end's log isn't full of logins. The socket
// is our own: a shell opened by hand must never go over this connection, which
// can only run remote-serve. scripts/remote-ssh has the same; scripts/stop-runs
// closes them all.
const SHARED_LOGIN = ['ControlMaster=auto', 'ControlPersist=10m', 'ControlPath=/var/run/snapshot-browser-ssh-%C'];
// Spoken by scripts/remote-serve; both servers must have the same.
const REMOTE_PROTOCOL = 4;
const OTHER_VERSION = 'runs a different version of the plugin; update both';
// root's authorized_keys: on Unraid /root/.ssh points at the flash
// (config/ssh/root), so the block survives a reboot.
define('AUTH_KEYS', getenv('SB_AUTH_KEYS') ?: '/root/.ssh/authorized_keys');

// ---- Names, hosts and keys ----

function remote_name_ok($n) { return (bool)preg_match('/^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$/', $n); }
const KEY_TYPES = ['ssh-ed25519', 'ssh-rsa', 'ecdsa-sha2-nistp256', 'ecdsa-sha2-nistp384', 'ecdsa-sha2-nistp521',
  'sk-ssh-ed25519@openssh.com'];
function remote_host_ok($h) { return (bool)preg_match('/^[A-Za-z0-9][A-Za-z0-9.:-]{0,252}$/', $h); }
// from= patterns for authorized_keys: hosts, IPs, CIDRs, * and ?, ! to
// exclude; comma separated.
function remote_from_ok($f) { return $f === '' || (bool)preg_match('#^!?[A-Za-z0-9.:*?/-]+(,!?[A-Za-z0-9.:*?/-]+)*$#', $f); }

// parse_key checks a pasted public key and returns "type blob": the
// comment and any options are dropped, so nothing sneaks into
// authorized_keys. null when it is not a key.
function parse_key($s) {
  $f = preg_split('/\s+/', trim((string)$s));
  if (count($f) < 2 || !in_array($f[0], KEY_TYPES, true) || !preg_match('#^[A-Za-z0-9+/]{60,}={0,3}$#', $f[1])) return null;
  return "$f[0] $f[1]";
}

// key_name: the name a pasted key goes by, from its comment
// (snapshot-browser@<hostname>, as own_key makes it): the part after the
// last @, up to the first dot. '' when the key has no comment.
function key_name($s) {
  $f = preg_split('/\s+/', trim((string)$s), 3);
  $c = trim($f[2] ?? '');
  if ($c === '') return '';
  $c = substr($c, strrpos($c, '@') === false ? 0 : strrpos($c, '@') + 1);
  $c = preg_replace('/[^A-Za-z0-9_-]+/', '-', explode('.', $c)[0]);
  return substr(ltrim($c, '-_'), 0, 32);
}

// ---- authorized_keys ----

// These lines find our block again, so their wording never changes.
const AUTH_BEGIN = '# BEGIN snapshot-browser paired servers (managed by the plugin: Snapshot Browser > Remote)';
const AUTH_END = '# END snapshot-browser paired servers';
// sync_authorized_keys rewrites our block in root's authorized_keys to
// hold exactly the enabled servers; lines outside it are kept. A server whose
// line changed or went is logged out: an open login keeps the old line's rights.
function sync_authorized_keys($accept = null) {
  // Not read is not empty: root's other keys would be lost.
  $old = file_exists(AUTH_KEYS) ? @file_get_contents(AUTH_KEYS) : '';
  if ($old === false) return false;
  $keys = $was = [];
  $ours = false;
  foreach (explode("\n", rtrim($old, "\n")) as $line) {
    if ($line === AUTH_BEGIN) $ours = true;
    elseif ($line === AUTH_END) $ours = false;
    elseif ($ours) $was[] = $line;
    elseif ($line !== '') $keys[] = $line;
  }
  $block = array_filter(array_map('auth_line', $accept ?? remotes()['accept']));
  if ($block) $keys = [...$keys, AUTH_BEGIN, ...array_values($block), AUTH_END];
  $new = $keys ? implode("\n", $keys)."\n" : '';
  if ($new === $old) return true;
  // Through a link to where the file really is (the flash), so the link
  // stays and the keys outlive a reboot.
  $file = is_link(AUTH_KEYS) ? (realpath(AUTH_KEYS) ?: AUTH_KEYS) : AUTH_KEYS;
  $dir = dirname($file);
  if (!is_dir($dir) && !@mkdir($dir, 0700, true)) return false;
  $tmp = $file.'.sb.tmp';
  if (@file_put_contents($tmp, $new) === false) return false;
  @chmod($tmp, 0600);
  if (!@rename($tmp, $file)) return false;
  // After the new lines are in place, so the next login goes by them.
  $gone = array_map(fn($line) => preg_match('/ snapshot-browser:(\S+)$/', $line, $m) ? $m[1] : '', array_diff($was, $block));
  end_logins(array_filter($gone, 'strlen'));
  return true;
}

// ---- Open logins ----

// A remote server keeps its login open between requests (SHARED_LOGIN), and sshd
// doesn't say whose it is. So remote-serve notes the sshd process each came by:
// LOGINS<pid> holds "<server> <start time>", as a pid can be used again.
const LOGINS = '/var/run/snapshot-browser-remote-login-';

// proc_info gives [name, parent, start time] of a process, null when it is gone.
function proc_info($pid) {
  $stat = (string)@file_get_contents("/proc/$pid/stat");
  $end = strrpos($stat, ')');  // the name can hold spaces and brackets
  if ($end === false) return null;
  $f = explode(' ', substr($stat, $end + 2));
  return [substr($stat, strpos($stat, '(') + 1, $end - strpos($stat, '(') - 1), (int)$f[1], $f[19]];
}
function is_sshd($info) { return $info && strpos($info[0], 'sshd') === 0; }
// note_login notes the login this process was started by as server $name's.
function note_login($name) {
  foreach (glob(LOGINS.'*') ?: [] as $file) if (!login_of($file)) @unlink($file);
  for ($pid = getmypid(); $pid > 1 && ($info = proc_info($pid)); $pid = $info[1]) {
    if (is_sshd($info)) {
      // Once: another request over it may be reading this now.
      if (login_of(LOGINS.$pid) !== $name) @file_put_contents(LOGINS.$pid, "$name $info[2]");
      return;
    }
  }
}
// login_of: the server a noted login is of, null when it is no longer open.
function login_of($file) {
  [$name, $start] = explode(' ', (string)@file_get_contents($file)) + ['', ''];
  $info = proc_info((int)substr($file, strlen(LOGINS)));
  return is_sshd($info) && $info[2] === $start ? $name : null;
}
// end_logins closes the open logins of these servers.
function end_logins($names) {
  foreach (glob(LOGINS.'*') ?: [] as $file) {
    $name = login_of($file);
    if ($name !== null && !in_array($name, $names, true)) continue;
    if ($name !== null) run(['kill', substr($file, strlen(LOGINS))]);
    @unlink($file);
  }
}

// auth_line lets the key of accept entry $a run remote-serve as that server
// and nothing else; null when it is off or anything in it is not in order.
function auth_line($a) {
  $key = parse_key($a['key']);
  if (!$a['enabled'] || !$key || !remote_name_ok($a['name'])) return null;
  $from = $a['from'] ?? '';
  $only = $from !== '' && remote_from_ok($from) ? ",from=\"$from\"" : '';
  return 'command="'.SCRIPTS."/remote-serve $a[name]\",restrict$only $key snapshot-browser:$a[name]";
}

// ---- Requests ----

// own_key is this server's public key for logging in to remote servers,
// made on first use.
function own_key() {
  if (!is_file(SSH_KEY)) {
    @mkdir(SSH_DIR, 0700, true);
    $comment = 'snapshot-browser@'.gethostname();
    [$rc, $out, $err] = run(['ssh-keygen', '-q', '-t', 'ed25519', '-N', '', '-C', $comment, '-f', SSH_KEY]);
    if ($rc != 0) throw new RuntimeException('ssh-keygen: '.trim($err ?: $out));
  }
  return trim((string)@file_get_contents(SSH_KEY.'.pub'));
}

// ssh_argv: the ssh command line to reach remote server $d, running
// $request there, each argument URL-encoded (remote-serve reads it from
// SSH_ORIGINAL_COMMAND).
function ssh_argv($d, $request = [], $wait = 15) {
  $options = ['BatchMode=yes', 'IdentitiesOnly=yes', 'LogLevel=ERROR', 'StrictHostKeyChecking=accept-new',
    'UserKnownHostsFile='.KNOWN_HOSTS, "ConnectTimeout=$wait", 'ServerAliveInterval=30', 'ServerAliveCountMax=4',
    ...SHARED_LOGIN];
  $argv = ['ssh', '-T', '-i', SSH_KEY, '-p', (string)$d['port']];
  foreach ($options as $o) array_push($argv, '-o', $o);
  $argv[] = "root@$d[host]";
  if ($request) $argv[] = implode(' ', array_map('rawurlencode', $request));
  return $argv;
}
// remote_ask runs one request that answers JSON; returns [data, error].
function remote_ask($d, $request, $wait = 15) {
  own_key();
  [$rc, $out, $err] = run(ssh_argv($d, $request, $wait));
  $data = json_decode($out, true);
  if ($rc == 0 && is_array($data)) return [$data, null];
  $why = trim(preg_replace('/^snapshot-browser: /m', '', $err)) ?: "exit code $rc";
  return [null, ssh_error($d, $why)];
}
// ssh_error says what to do about a login that is refused.
function ssh_error($d, $why) {
  $servers = 'Remote > Remote Servers';
  if (preg_match('/REMOTE HOST IDENTIFICATION HAS CHANGED|Host key verification failed/', $why))
    return "$d[host] answers with a different SSH host key than when this server first logged in. "
      ."If it was reinstalled, remove it under $servers, Apply, then add it again";
  if (preg_match('/Permission denied|publickey/', $why))
    return "$d[host] does not accept this server's key yet: add it under $servers on $d[host] "
      ."and tick it under Accept from there ($why)";
  return $why;
}
// remote_info asks a server who it is and which pools it offers this one,
// which become the Replicate targets there; returns [data, error].
function remote_info($d, $wait = 15) {
  [$info, $err] = remote_ask($d, ['info'], $wait);
  if (!$err && ($info['protocol'] ?? 0) != REMOTE_PROTOCOL) $err = "$d[name] ".OTHER_VERSION;
  if ($err) return [null, $err];
  remote_learn($d['name'], array_map(fn($p) => $p['fs'] ?? '', (array)($info['pools'] ?? [])));
  return [$info, null];
}
// forget_host takes a server's host key out of known_hosts, so the next
// login takes the key it answers with (a new address, or a reinstall), and
// closes the login still open there.
function forget_host($host, $port) {
  run(['ssh', '-O', 'exit', '-o', SHARED_LOGIN[2], '-p', (string)$port, "root@$host"]);
  if (!is_file(KNOWN_HOSTS)) return;
  run(['ssh-keygen', '-R', $port == 22 ? $host : "[$host]:$port", '-f', KNOWN_HOSTS]);
  @unlink(KNOWN_HOSTS.'.old');
}
