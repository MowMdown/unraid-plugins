<?php
// Paired servers: replication to another Unraid server over SSH.
// Needs lib.php. Both servers run this plugin. The sender logs in as root
// with its own key (ssh/id_ed25519 on the flash); the receiver lists the
// keys it accepts, and each goes into root's authorized_keys scoped to one
// command (scripts/remote-serve <name>) with restrict (no shell, pty or
// forwarding) and, when set, from= (only those hosts). So a paired sender
// can only list, receive and fetch its own copies on the pools picked for
// it there, and never names a path on the receiver.
//
// Copies are received natively, as a replication between local pools:
//   btrfs: /mnt/<pool>/.snapshots/<rel>/<snap>
//   zfs:   <pool>/<rel>@<snap> (read-only, unmounted)
// on whichever of those pools the sender picks; the sender keeps the
// list it was last given (send[].pools, pool => fs) for its Replicate
// targets, "remote:<server>:<pool>".
// An encrypted zfs dataset is sent raw (zfs send -w): it stays encrypted
// there, and the receiver never has its key.

const REMOTE_DIR = '/boot/config/plugins/snapshot-browser';
const REMOTES = REMOTE_DIR.'/remotes.json';
const SSH_DIR = REMOTE_DIR.'/ssh';
const SERVE = '/usr/local/emhttp/plugins/snapshot-browser/scripts/remote-serve';
const REMOTE_PROTOCOL = 3;
// root's authorized_keys: on Unraid /root/.ssh points at the flash
// (config/ssh/root), so the block survives a reboot.
define('AUTH_KEYS', getenv('SB_AUTH_KEYS') ?: '/root/.ssh/authorized_keys');

const KEY_TYPES = ['ssh-ed25519', 'ssh-rsa', 'ecdsa-sha2-nistp256', 'ecdsa-sha2-nistp384', 'ecdsa-sha2-nistp521', 'sk-ssh-ed25519@openssh.com'];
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

// remotes: ['send' => [{name, host, port, pools}], 'accept' => [{name, key, pools, from, enabled}]].
function remotes() {
  $s = @json_decode(@file_get_contents(REMOTES), true) ?: [];
  $send = $acc = [];
  foreach ((array)($s['send'] ?? []) as $d) if (is_array($d))
    $send[] = ['name' => (string)($d['name'] ?? ''), 'host' => (string)($d['host'] ?? ''), 'port' => (int)($d['port'] ?? 22) ?: 22,
      'pools' => array_filter(array_map('strval', (array)($d['pools'] ?? [])), fn($f) => $f === 'btrfs' || $f === 'zfs')];
  foreach ((array)($s['accept'] ?? []) as $a) if (is_array($a))
    // pool: one pool, as the first version kept it.
    $acc[] = ['name' => (string)($a['name'] ?? ''), 'key' => (string)($a['key'] ?? ''),
      'pools' => array_values(array_unique(array_map('strval', (array)($a['pools'] ?? (isset($a['pool']) ? [$a['pool']] : []))))),
      'from' => (string)($a['from'] ?? ''), 'enabled' => !empty($a['enabled'])];
  return ['send' => $send, 'accept' => $acc];
}
function remote_send($name) {
  foreach (remotes()['send'] as $d) if ($d['name'] === $name) return $d;
  return null;
}
function remote_accept($name) {
  foreach (remotes()['accept'] as $a) if ($a['name'] === $name) return $a;
  return null;
}

// remotes_locked runs $f under a lock: saving the lists (save_remotes)
// and keeping what a server offers (remote_learn) both rewrite the file.
function remotes_locked($f) {
  $l = fopen('/var/run/snapshot-browser-remotes.lock', 'c');
  if ($l) flock($l, LOCK_EX);
  try { return $f(); } finally { if ($l) fclose($l); }
}
function remotes_write($s) {
  @mkdir(REMOTE_DIR, 0755, true);
  $tmp = REMOTES.'.tmp';
  return @file_put_contents($tmp, json_encode($s, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES)."\n") !== false && @rename($tmp, REMOTES);
}
// forget_host takes a server's host key out of known_hosts, so the next
// login takes the key it answers with (a new address, or a reinstall).
function forget_host($host, $port) {
  if (!is_file(SSH_DIR.'/known_hosts')) return;
  run(['ssh-keygen', '-R', $port == 22 ? $host : "[$host]:$port", '-f', SSH_DIR.'/known_hosts']);
  @unlink(SSH_DIR.'/known_hosts.old');
}

// save_remotes checks and saves both lists, then rewrites authorized_keys.
function save_remotes($send, $accept, $pools) {
  return remotes_locked(fn() => save_remotes_now($send, $accept, $pools));
}
function save_remotes_now($send, $accept, $pools) {
  $old = remotes();
  $was = array_column($old['accept'], 'pools', 'name');
  $known = array_column($old['send'], 'pools', 'name');
  $out = ['send' => [], 'accept' => []];
  $seen = [];
  foreach ((array)$send as $d) {
    $n = trim((string)($d['name'] ?? '')); $h = trim((string)($d['host'] ?? '')); $p = (int)($d['port'] ?? 22) ?: 22;
    if (!remote_name_ok($n)) throw new RuntimeException("Bad server name: $n (letters, digits, - and _)");
    if (!remote_host_ok($h)) throw new RuntimeException("Bad host for $n: $h");
    if ($p < 1 || $p > 65535) throw new RuntimeException("Bad SSH port for $n");
    if (isset($seen[$n])) throw new RuntimeException("$n is listed twice");
    $seen[$n] = 1;
    // The pools it offers stay known until the next login says otherwise.
    $out['send'][] = ['name' => $n, 'host' => $h, 'port' => $p, 'pools' => (object)($known[$n] ?? [])];
  }
  $seen = [];
  foreach ((array)$accept as $a) {
    $n = trim((string)($a['name'] ?? ''));
    $ps = array_values(array_unique(array_map('strval', (array)($a['pools'] ?? []))));
    $from = preg_replace('/\s+/', '', (string)($a['from'] ?? ''));
    if (!remote_name_ok($n)) throw new RuntimeException("Bad server name: $n (letters, digits, - and _)");
    if (isset($seen[$n])) throw new RuntimeException("$n is listed twice");
    $seen[$n] = 1;
    $key = parse_key($a['key'] ?? '');
    if (!$key) throw new RuntimeException("The key for $n is not an SSH public key (paste the whole line, ssh-ed25519 AAAA...)");
    if (!$ps) throw new RuntimeException("Pick at least one pool or disk for $n to receive on");
    // Not mounted right now is fine for one saved before (an unplugged drive).
    foreach ($ps as $p) if (!isset($pools[$p]) && !in_array($p, $was[$n] ?? [], true)) throw new RuntimeException("$p is not a btrfs or zfs pool or disk here");
    if (!remote_from_ok($from)) throw new RuntimeException("Bad host list for $n: $from (hosts or IPs, comma separated; * and CIDR allowed)");
    $out['accept'][] = ['name' => $n, 'key' => $key, 'pools' => $ps, 'from' => $from, 'enabled' => !empty($a['enabled'])];
  }
  if (!remotes_write($out)) throw new RuntimeException('Cannot save the paired servers');
  // A server taken away, or now at another address: its host key goes,
  // and so do the bases kept for it (they would hold snapshots here
  // for good).
  $now = [];
  foreach ($out['send'] as $d) $now[$d['name']] = "$d[host]:$d[port]";
  $gone = [];
  foreach ($old['send'] as $d) {
    if (($now[$d['name']] ?? '') !== "$d[host]:$d[port]") forget_host($d['host'], $d['port']);
    if (!isset($now[$d['name']])) $gone[] = $d['name'];
  }
  if ($gone) remote_bases_forget($gone);
  if (!sync_authorized_keys($out['accept'])) throw new RuntimeException('Saved, but cannot update '.AUTH_KEYS);
  return $out;
}
// remote_bases_forget drops the bases kept for servers $names.
function remote_bases_forget($names) {
  $l = fopen('/var/run/snapshot-browser-remote-bases.lock', 'c');
  if ($l) flock($l, LOCK_EX);
  $b = remote_bases();
  foreach ($b as $src => $there) {
    foreach (array_keys((array)$there) as $to) if (in_array(explode('/', $to, 2)[0], $names, true)) unset($b[$src][$to]);
    if (!$b[$src]) unset($b[$src]);
  }
  @file_put_contents(REMOTE_BASES.'.tmp', json_encode((object)$b, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES)."\n") !== false && @rename(REMOTE_BASES.'.tmp', REMOTE_BASES);
  if ($l) fclose($l);
}

// remote_learn keeps the pools server $name offers this one (pool => fs),
// from its answer to info, for the Replicate targets.
function remote_learn($name, $offer) {
  $offer = array_filter(array_map('strval', (array)$offer), fn($f) => $f === 'btrfs' || $f === 'zfs');
  remotes_locked(function() use ($name, $offer) {
    $s = remotes();
    foreach ($s['send'] as &$d) if ($d['name'] === $name) { if ($d['pools'] == $offer) return; $d['pools'] = $offer; }
    unset($d);
    foreach ($s['send'] as &$d) $d['pools'] = (object)$d['pools'];
    unset($d);
    remotes_write($s);
  });
}
// remote_targets: Replicate targets for a $fs source, "remote:<server>:<pool>" => label.
function remote_targets($fs) {
  $t = [];
  foreach (remotes()['send'] as $d) foreach ($d['pools'] as $p => $f) if ($f === $fs) $t["remote:$d[name]:$p"] = "$d[name]/$p";
  return $t;
}

const AUTH_BEGIN = '# BEGIN snapshot-browser paired servers (managed by the plugin: Snapshot Browser > Remote)';
const AUTH_END = '# END snapshot-browser paired servers';
// sync_authorized_keys rewrites our block in root's authorized_keys to
// hold exactly the enabled servers; lines outside it are kept.
function sync_authorized_keys($accept = null) {
  $accept ??= remotes()['accept'];
  $old = @file_get_contents(AUTH_KEYS);
  $keep = []; $in = false;
  foreach (explode("\n", rtrim((string)$old, "\n")) as $l) {
    if ($l === AUTH_BEGIN) $in = true;
    elseif ($l === AUTH_END) $in = false;
    elseif (!$in && $l !== '') $keep[] = $l;
  }
  $block = [];
  foreach ($accept as $a) {
    $key = parse_key($a['key']);
    if (!$a['enabled'] || !$key || !remote_name_ok($a['name'])) continue;
    $from = remote_from_ok($a['from'] ?? '') && ($a['from'] ?? '') !== '' ? ',from="'.$a['from'].'"' : '';
    $block[] = 'command="'.SERVE.' '.$a['name'].'",restrict'.$from.' '.$key.' snapshot-browser:'.$a['name'];
  }
  if ($block) $keep = array_merge($keep, [AUTH_BEGIN], $block, [AUTH_END]);
  $new = $keep ? implode("\n", $keep)."\n" : '';
  if ($new === (string)$old) return true;
  // Through a link to where the file really is (the flash), so the link
  // stays and the keys outlive a reboot.
  $file = is_link(AUTH_KEYS) ? (realpath(AUTH_KEYS) ?: AUTH_KEYS) : AUTH_KEYS;
  $dir = dirname($file);
  if (!is_dir($dir) && !@mkdir($dir, 0700, true)) return false;
  $tmp = $file.'.sb.tmp';
  if (@file_put_contents($tmp, $new) === false) return false;
  @chmod($tmp, 0600);
  return @rename($tmp, $file);
}

// own_key is this server's public key for logging in to paired servers,
// made on first use.
function own_key() {
  $priv = SSH_DIR.'/id_ed25519';
  if (!is_file($priv)) {
    @mkdir(SSH_DIR, 0700, true);
    [$rc, $out, $err] = run(['ssh-keygen', '-q', '-t', 'ed25519', '-N', '', '-C', 'snapshot-browser@'.gethostname(), '-f', $priv]);
    if ($rc != 0) throw new RuntimeException('ssh-keygen: '.trim($err ?: $out));
  }
  return trim((string)@file_get_contents("$priv.pub"));
}

// ssh_argv: the ssh command line to reach paired server $d, running
// $request there, each argument URL-encoded (remote-serve reads it from
// SSH_ORIGINAL_COMMAND).
function ssh_argv($d, $request = []) {
  return array_merge(['ssh', '-T', '-i', SSH_DIR.'/id_ed25519', '-p', (string)$d['port'],
    '-o', 'BatchMode=yes', '-o', 'IdentitiesOnly=yes', '-o', 'LogLevel=ERROR', '-o', 'StrictHostKeyChecking=accept-new',
    '-o', 'UserKnownHostsFile='.SSH_DIR.'/known_hosts', '-o', 'ConnectTimeout=15',
    '-o', 'ServerAliveInterval=30', '-o', 'ServerAliveCountMax=4', 'root@'.$d['host']], $request ? [implode(' ', array_map('rawurlencode', $request))] : []);
}
// remote_ask runs one request that answers JSON; returns [data, error].
function remote_ask($d, $request) {
  own_key();
  [$rc, $out, $err] = run(ssh_argv($d, $request));
  $j = json_decode($out, true);
  if ($rc != 0 || !is_array($j)) {
    $e = trim(preg_replace('/^snapshot-browser: /m', '', $err)) ?: "exit code $rc";
    if (preg_match('/REMOTE HOST IDENTIFICATION HAS CHANGED|Host key verification failed/', $e)) $e = "$d[host] answers with a different SSH host key than when this server first logged in. If it was reinstalled, remove it under Remote > Send to, Apply, then add it again";
    elseif (preg_match('/Permission denied|publickey/', $e)) $e = "$d[host] does not accept this server's key yet: add it under Remote > Accept from on $d[host] ($e)";
    return [null, $e];
  }
  return [$j, null];
}
