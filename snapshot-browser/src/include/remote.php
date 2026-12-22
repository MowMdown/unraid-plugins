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
const REMOTE_PROTOCOL = 4;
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

// remotes.json: servers (name, key, host, port: the paired servers, each
// named by its key), send (name, pools: those this one replicates to, with
// the pools each offers, pool => fs) and accept (name, pools, from, enabled:
// those allowed to send here). remotes() gives send and accept with their
// server's host and port, or key, joined in:
//   ['servers' => [{name, key, host, port}], 'send' => [{name, host, port, pools}],
//    'accept' => [{name, key, pools, from, enabled}]]
// A file from before the server list (host in send, key in accept) is
// read as one, under the names picked then.
function remotes() {
  $s = @json_decode(@file_get_contents(REMOTES), true) ?: [];
  $srv = [];
  $add = function($d) use (&$srv) {
    $n = (string)($d['name'] ?? '');
    if ($n === '') return;
    $srv[$n] ??= ['name' => $n, 'key' => '', 'host' => '', 'port' => 22];
    if (($d['key'] ?? '') !== '') $srv[$n]['key'] = (string)$d['key'];
    if (($d['host'] ?? '') !== '') { $srv[$n]['host'] = (string)$d['host']; $srv[$n]['port'] = (int)($d['port'] ?? 22) ?: 22; }
  };
  foreach ((array)($s['servers'] ?? []) as $d) if (is_array($d)) $add($d);
  if (!isset($s['servers'])) foreach (array_merge((array)($s['send'] ?? []), (array)($s['accept'] ?? [])) as $d) if (is_array($d)) $add($d);
  $send = $acc = [];
  foreach ((array)($s['send'] ?? []) as $d) if (is_array($d) && ($v = $srv[(string)($d['name'] ?? '')] ?? null) && $v['host'] !== '')
    $send[] = ['name' => $v['name'], 'host' => $v['host'], 'port' => $v['port'],
      'pools' => array_filter(array_map('strval', (array)($d['pools'] ?? [])), fn($f) => $f === 'btrfs' || $f === 'zfs')];
  foreach ((array)($s['accept'] ?? []) as $a) if (is_array($a) && ($v = $srv[(string)($a['name'] ?? '')] ?? null))
    // pool: one pool, as the first version kept it.
    $acc[] = ['name' => $v['name'], 'key' => $v['key'],
      'pools' => array_values(array_unique(array_map('strval', (array)($a['pools'] ?? (isset($a['pool']) ? [$a['pool']] : []))))),
      'from' => (string)($a['from'] ?? ''), 'enabled' => !empty($a['enabled'])];
  return ['servers' => array_values($srv), 'send' => $send, 'accept' => $acc];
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
// remotes_write saves remotes() as it gives them (joined lists).
function remotes_write($r) {
  $s = ['servers' => [], 'send' => [], 'accept' => []];
  foreach ($r['servers'] as $v) $s['servers'][] = ['name' => $v['name'], 'key' => $v['key'], 'host' => $v['host'], 'port' => $v['port']];
  foreach ($r['send'] as $d) $s['send'][] = ['name' => $d['name'], 'pools' => (object)$d['pools']];
  foreach ($r['accept'] as $a) $s['accept'][] = ['name' => $a['name'], 'pools' => $a['pools'], 'from' => $a['from'], 'enabled' => $a['enabled']];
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

// save_remotes checks and saves the three lists, then rewrites
// authorized_keys. $servers: [{key, host, port}], each named by its key's
// comment (a key saved before without one keeps its name); $send: rows
// of $servers; $accept: [{server (its row), pools, from, enabled}].
function save_remotes($servers, $send, $accept, $pools) {
  return remotes_locked(fn() => save_remotes_now($servers, $send, $accept, $pools));
}
function save_remotes_now($servers, $send, $accept, $pools) {
  $old = remotes();
  $was = array_column($old['accept'], 'pools', 'name');
  $known = array_column($old['send'], 'pools', 'name');
  $oldName = [];
  foreach ($old['servers'] as $v) if ($k = parse_key($v['key'])) $oldName[$k] = $v['name'];
  $mine = parse_key(own_key());
  $out = ['servers' => [], 'send' => [], 'accept' => []];
  $byName = $keys = [];
  foreach ((array)$servers as $i => $d) {
    $raw = (string)($d['key'] ?? ''); $h = trim((string)($d['host'] ?? '')); $p = (int)($d['port'] ?? 22) ?: 22;
    $key = parse_key($raw);
    $row = 'Server '.((int)$i + 1);
    if (!$key) throw new RuntimeException("$row: the key is not an SSH public key (paste the whole line from the other server's Remote tab, ssh-ed25519 AAAA... snapshot-browser@name)");
    if ($key === $mine) throw new RuntimeException("$row: that is this server's own key. Paste the key shown on the other server's Remote tab");
    if (isset($keys[$key])) throw new RuntimeException("$row: the same key as {$keys[$key]}");
    $n = key_name($raw) ?: ($oldName[$key] ?? '');
    if ($n === '') throw new RuntimeException("$row: the key has no name at its end (snapshot-browser@name): paste the whole line");
    if (!remote_name_ok($n)) throw new RuntimeException("$row: cannot name a server $n (letters, digits, - and _)");
    if (isset($byName[$n])) throw new RuntimeException("Two servers are named $n: each server's key must end in its own name");
    if ($h !== '' && !remote_host_ok($h)) throw new RuntimeException("Bad host for $n: $h");
    if ($p < 1 || $p > 65535) throw new RuntimeException("Bad SSH port for $n");
    $keys[$key] = $n;
    $byName[$n] = $out['servers'][] = ['name' => $n, 'key' => $key, 'host' => $h, 'port' => $p];
  }
  // Send and accept give servers by row in $servers: a name comes from
  // the key, which may just have changed.
  $nameOf = fn($x) => is_numeric($x) ? ($out['servers'][(int)$x]['name'] ?? '') : '';
  $seen = [];
  foreach ((array)$send as $x) {
    $n = $nameOf($x);
    if (!isset($byName[$n]) || isset($seen[$n])) continue;
    if ($byName[$n]['host'] === '') throw new RuntimeException("Give $n a host to send to it");
    $seen[$n] = 1;
    // The pools it offers stay known until the next login says otherwise.
    $out['send'][] = ['name' => $n, 'host' => $byName[$n]['host'], 'port' => $byName[$n]['port'], 'pools' => $known[$n] ?? []];
  }
  $seen = [];
  foreach ((array)$accept as $a) {
    $n = $nameOf($a['server'] ?? '');
    if (!isset($byName[$n]) || isset($seen[$n])) continue;
    $seen[$n] = 1;
    $ps = array_values(array_unique(array_map('strval', (array)($a['pools'] ?? []))));
    $from = preg_replace('/\s+/', '', (string)($a['from'] ?? ''));
    $on = !empty($a['enabled']);
    if (!$on && !$ps) continue;
    if ($on && !$ps) throw new RuntimeException("Pick at least one pool or disk for $n to receive on");
    // Not mounted right now is fine for one saved before (an unplugged drive).
    foreach ($ps as $p) if (!isset($pools[$p]) && !in_array($p, $was[$n] ?? [], true)) throw new RuntimeException("$p is not a btrfs or zfs pool or disk here");
    if (!remote_from_ok($from)) throw new RuntimeException("Bad host list for $n: $from (hosts or IPs, comma separated; * and CIDR allowed)");
    $out['accept'][] = ['name' => $n, 'key' => $byName[$n]['key'], 'pools' => $ps, 'from' => $from, 'enabled' => $on];
  }
  if (!remotes_write($out)) throw new RuntimeException('Cannot save the paired servers');
  // A server taken away, or now at another address: its host key goes.
  foreach ($old['servers'] as $v) {
    if ($v['host'] === '') continue;
    $now = $byName[$v['name']] ?? null;
    if (!$now || "$now[host]:$now[port]" !== "$v[host]:$v[port]") forget_host($v['host'], $v['port']);
  }
  if (!sync_authorized_keys($out['accept'])) throw new RuntimeException('Saved, but cannot update '.AUTH_KEYS);
  return $out;
}
// remote_learn keeps the pools server $name offers this one (pool => fs),
// from its answer to info, for the Replicate targets.
function remote_learn($name, $offer) {
  $offer = array_filter(array_map('strval', (array)$offer), fn($f) => $f === 'btrfs' || $f === 'zfs');
  remotes_locked(function() use ($name, $offer) {
    $s = remotes();
    foreach ($s['send'] as &$d) if ($d['name'] === $name) { if ($d['pools'] == $offer) return; $d['pools'] = $offer; }
    unset($d);
    remotes_write($s);
  });
}
// remote_targets: Replicate targets for a $fs source, "remote:<server>:<pool>" => label.
function remote_targets($fs) {
  $t = [];
  foreach (remotes()['send'] as $d) foreach ($d['pools'] as $p => $f) if ($f === $fs) $t["remote:$d[name]:$p"] = "$d[name]:".preg_replace('#^disks/#', '', $p);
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
function ssh_argv($d, $request = [], $wait = 15) {
  return array_merge(['ssh', '-T', '-i', SSH_DIR.'/id_ed25519', '-p', (string)$d['port'],
    '-o', 'BatchMode=yes', '-o', 'IdentitiesOnly=yes', '-o', 'LogLevel=ERROR', '-o', 'StrictHostKeyChecking=accept-new',
    '-o', 'UserKnownHostsFile='.SSH_DIR.'/known_hosts', '-o', "ConnectTimeout=$wait",
    '-o', 'ServerAliveInterval=30', '-o', 'ServerAliveCountMax=4', 'root@'.$d['host']], $request ? [implode(' ', array_map('rawurlencode', $request))] : []);
}
// remote_ask runs one request that answers JSON; returns [data, error].
function remote_ask($d, $request, $wait = 15) {
  own_key();
  [$rc, $out, $err] = run(ssh_argv($d, $request, $wait));
  $j = json_decode($out, true);
  if ($rc != 0 || !is_array($j)) {
    $e = trim(preg_replace('/^snapshot-browser: /m', '', $err)) ?: "exit code $rc";
    if (preg_match('/REMOTE HOST IDENTIFICATION HAS CHANGED|Host key verification failed/', $e)) $e = "$d[host] answers with a different SSH host key than when this server first logged in. If it was reinstalled, remove it under Remote > Paired servers, Apply, then add it again";
    elseif (preg_match('/Permission denied|publickey/', $e)) $e = "$d[host] does not accept this server's key yet: add it under Remote > Paired servers on $d[host] and tick it under Accept from there ($e)";
    return [null, $e];
  }
  return [$j, null];
}

// ---- Replication bases on paired servers ----
// The base for the next send is the newest copy there that is here too,
// found by comparing what is on them, never by name and never from a
// record kept here. A copy goes by the id of the snapshot it was made
// from: the zfs guid, or the btrfs received_uuid (remote-serve sends them).

// snap_ids: the ids each snapshot in $snaps (from listing) can have on a
// paired server: name => [ids]. btrfs: its uuid, and the received_uuid of
// one received here, which a send of it carries on. $uuids: btrfs_ids($top).
function snap_ids($snaps, $fs, $top, $uuids = []) {
  $res = [];
  foreach ($snaps as $n => $sn)
    $res[$n] = $fs == 'zfs' ? array_filter([(string)($sn['guid'] ?? '')], 'strlen')
      : array_values(array_diff($uuids[substr((string)($sn['path'] ?? ''), strlen($top) + 1)] ?? [], ['-']));
  return $res;
}
// shared_snaps: the snapshots of $here (snap_ids) that a server has too,
// $there being its name => id: name here => name there, in the order they
// arrived there, so the last one is the base. (The order here can differ:
// a snapshot fetched back from there is dated when it came back.)
function shared_snaps($here, $there) {
  $by = [];
  foreach ($here as $n => $ids) foreach ($ids as $id) $by[$id] = $n;
  $res = [];
  foreach ($there as $n => $id) if (isset($by[$id])) { unset($res[$by[$id]]); $res[$by[$id]] = (string)$n; }
  return $res;
}
// remote_copies asks each server sent to for its copies of this one's
// snapshots: ['copies' => ["<pool>/<rel>" => ["<server>/<its pool>" =>
// [snapshot => id]]], 'unknown' => [server => [why, [kinds of its pools]]]]:
// unknown ones did not answer, or not for every pool. An answer is reused
// for a minute; remote_ask_again drops it (after a send).
function remote_copies() {
  $got = $GLOBALS['sb_remote_copies'] ?? null;
  if ($got && time() - $got['time'] < 60) return $got;
  $got = ['copies' => [], 'unknown' => []];
  foreach (remotes()['send'] as $d) {
    // Never offered a pool (not tested yet): nothing was sent there.
    if (!$d['pools']) continue;
    $kinds = array_values(array_unique($d['pools']));
    [$inv, $err] = remote_ask($d, ['inventory'], 5);
    if ($err === null && ($inv['protocol'] ?? 0) != REMOTE_PROTOCOL) $err = 'it runs a different version of the plugin; update both';
    if ($err !== null) { $got['unknown'][$d['name']] = [$err, $kinds]; continue; }
    if (!empty($inv['missing'])) $got['unknown'][$d['name']] = [implode(', ', $inv['missing']).' is not mounted there', ['btrfs', 'zfs']];
    foreach ($inv['pools'] ?? [] as $rpool => $t)
      foreach ($t['copies'] ?? [] as $c) $got['copies'][$c['from']]["$d[name]/$rpool"] = (array)($c['ids'] ?? []);
  }
  $got['time'] = time();
  return $GLOBALS['sb_remote_copies'] = $got;
}
function remote_ask_again() { unset($GLOBALS['sb_remote_copies']); }
// remote_shares marks the replication bases on paired servers in $items
// (a listing of $pool), as shares does for the pools here: base, and
// remote => ["<server>/<its pool>"] for the Replication column. Returns
// the servers with $fs pools that could not be asked: name => why.
function remote_shares(&$items, $pool, $fs, $top) {
  $r = remote_copies();
  $uuids = $fs == 'btrfs' && $r['copies'] ? btrfs_ids($top) : [];
  foreach ($r['copies'] as $src => $there) {
    if (strpos((string)$src, "$pool/") !== 0) continue;
    $rel = substr($src, strlen($pool) + 1);
    if (empty($items[$rel]['snaps'])) continue;
    $here = snap_ids($items[$rel]['snaps'], $fs, $top, $uuids);
    foreach ($there as $to => $ids) {
      $n = array_key_last(shared_snaps($here, $ids));
      if ($n !== null) { $items[$rel]['snaps'][$n]['base'][] = $to; $items[$rel]['snaps'][$n]['remote'][] = $to; }
    }
  }
  return array_map(fn($u) => $u[0], array_filter($r['unknown'], fn($u) => in_array($fs, $u[1], true)));
}
// remote_unsure says (once, until it clears) that snapshots of $label are
// kept because $unknown servers (remote_shares) could not be asked: one of
// them may be the only base there. True when there are any.
function remote_unsure($label, $unknown, $say) {
  $had = asleep_once("prune:$label", (bool)$unknown);
  if ($unknown && !$had) {
    $why = implode('; ', array_map(fn($n, $w) => "$n: $w", array_keys($unknown), $unknown));
    $say("$label: nothing pruned, cannot tell which snapshots are replication bases ($why). Pruning goes on once it answers, or is unticked under Remote > Send to");
  }
  return (bool)$unknown;
}
