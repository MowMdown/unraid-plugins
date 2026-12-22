<?php
// Remote servers: replication to another Unraid server over SSH. The lists
// the Remote tab saves. Part of lib.php, with ssh.php and bases.php.
//
// Both servers run this plugin. The sender logs in as root with its own key
// (ssh/id_ed25519 on the flash); the receiver lists the keys it accepts, and
// each goes into root's authorized_keys scoped to one command
// (scripts/remote-serve <name>) with restrict (no shell, pty or forwarding)
// and, when set, from= (only those hosts). So a remote sender can only list,
// receive, fetch and prune its own copies on the pools picked for it there,
// and never names a path on the receiver.
//
// Copies are received natively, as a replication between local pools:
//   btrfs: /mnt/<pool>/.snapshots/<rel>/<snap>
//   zfs:   <pool>/<rel>@<snap> (read-only, unmounted)
// on whichever of those pools the sender picks; the sender keeps the list it
// was last given (send[].pools, pool => fs) for its Replicate targets.
// An encrypted zfs dataset is sent raw (zfs send -w): it stays encrypted
// there, and the receiver never has its key.

const REMOTES = CONFIG.'/remotes.json';

// ---- remotes.json ----

// remotes returns the remote servers:
//   servers  [{name, key, host, port}], each named by its key
//   send     those this one replicates to: [{name, host, port, pools}], pools
//            being what it offered last (pool => fs)
//   accept   those allowed to send here: [{name, key, pools, from, enabled}]
// In the file send and accept only name the server; its host, port and key
// are filled in here.
function remotes() {
  $saved = @json_decode(@file_get_contents(REMOTES), true) ?: [];
  $rows = fn($list) => array_filter((array)($saved[$list] ?? []), 'is_array');
  $servers = [];
  // Files from before the server list have the host in send and the key in
  // accept.
  foreach (isset($saved['servers']) ? $rows('servers') : array_merge($rows('send'), $rows('accept')) as $d) {
    $n = (string)($d['name'] ?? '');
    if ($n === '') continue;
    $servers[$n] ??= ['name' => $n, 'key' => '', 'host' => '', 'port' => 22];
    if (($d['key'] ?? '') !== '') $servers[$n]['key'] = (string)$d['key'];
    if (($d['host'] ?? '') === '') continue;
    $servers[$n]['host'] = (string)$d['host'];
    $servers[$n]['port'] = (int)($d['port'] ?? 22) ?: 22;
  }
  $send = $accept = [];
  foreach ($rows('send') as $d) {
    $srv = $servers[(string)($d['name'] ?? '')] ?? null;
    if (!$srv || $srv['host'] === '') continue;
    ['name' => $n, 'host' => $host, 'port' => $port] = $srv;
    $send[] = ['name' => $n, 'host' => $host, 'port' => $port, 'pools' => offered($d['pools'] ?? [])];
  }
  foreach ($rows('accept') as $a) {
    $srv = $servers[(string)($a['name'] ?? '')] ?? null;
    if (!$srv) continue;
    // pool: one pool, as the first version kept it.
    $pools = $a['pools'] ?? (isset($a['pool']) ? [$a['pool']] : []);
    $accept[] = ['name' => $srv['name'], 'key' => $srv['key'], 'pools' => pool_ids($pools),
      'from' => (string)($a['from'] ?? ''), 'enabled' => !empty($a['enabled'])];
  }
  return ['servers' => array_values($servers), 'send' => $send, 'accept' => $accept];
}
// offered: the btrfs and zfs ones among pool => fs.
function offered($pools) {
  return array_filter(array_map('strval', (array)$pools), fn($fs) => in_array($fs, ['btrfs', 'zfs'], true));
}
function pool_ids($pools) { return array_values(array_unique(array_map('strval', (array)$pools))); }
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
  $only = fn($row, ...$fields) => array_intersect_key($row, array_flip($fields));
  foreach ($r['servers'] as $srv) $s['servers'][] = $only($srv, 'name', 'key', 'host', 'port');
  foreach ($r['send'] as $d) $s['send'][] = ['name' => $d['name'], 'pools' => (object)$d['pools']];
  foreach ($r['accept'] as $a) $s['accept'][] = $only($a, 'name', 'pools', 'from', 'enabled');
  return save_json(REMOTES, $s);
}
// save_remotes checks and saves the lists from the Remote tab, then rewrites
// authorized_keys: $servers [{key, host, port}], $send [row of $servers],
// $accept [{server (its row), pools, from, enabled}]. Throws what is wrong.
// $pools: the pools here.
function save_remotes($servers, $send, $accept, $pools) {
  return remotes_locked(function() use ($servers, $send, $accept, $pools) {
    $old = remotes();
    $new = ['servers' => servers_checked((array)$servers, $old)];
    $new['send'] = send_checked((array)$send, $new['servers'], $old);
    $new['accept'] = accept_checked((array)$accept, $new['servers'], $old, $pools);
    if (!remotes_write($new)) throw new RuntimeException('Cannot save the remote servers');
    // A server taken away, or now at another address: its host key goes.
    $address = fn($srv) => $srv ? "$srv[host]:$srv[port]" : '';
    $now = array_column($new['servers'], null, 'name');
    foreach ($old['servers'] as $srv) {
      if ($srv['host'] === '' || $address($now[$srv['name']] ?? null) === $address($srv)) continue;
      forget_host($srv['host'], $srv['port']);
    }
    // No longer sent to: its holds on the last autosnaps sent go too.
    foreach (array_diff(array_column($old['send'], 'name'), array_column($new['send'], 'name')) as $n)
      foreach ($pools as $p) if ($p['fs'] == 'zfs') release_sent($p['z'], $n);
    if (!sync_authorized_keys($new['accept'])) throw new RuntimeException('Saved, but cannot update '.AUTH_KEYS);
    return $new;
  });
}
// Each server is named by the comment of its key; one saved before without
// a comment keeps its name.
function servers_checked($rows, $old) {
  $named = [];  // key => name
  foreach ($old['servers'] as $srv) if ($key = parse_key($srv['key'])) $named[$key] = $srv['name'];
  $mine = parse_key(own_key());
  $servers = $taken = [];
  $check = function($ok, $problem) { if (!$ok) throw new RuntimeException($problem); };
  foreach (array_values($rows) as $i => $d) {
    $row = 'Server '.($i + 1);
    $pasted = (string)($d['key'] ?? '');
    $key = parse_key($pasted);
    $check($key, "$row: the key is not an SSH public key (paste the whole line from the other server's Remote tab, "
      .'ssh-ed25519 AAAA... snapshot-browser@name)');
    $check($key !== $mine, "$row: that is this server's own key. Paste the key shown on the other server's Remote tab");
    $check(!isset($taken[$key]), "$row: the same key as ".($taken[$key] ?? ''));
    $n = key_name($pasted) ?: ($named[$key] ?? '');
    $check($n !== '', "$row: the key has no name at its end (snapshot-browser@name): paste the whole line");
    $check(remote_name_ok($n), "$row: cannot name a server $n (letters, digits, - and _)");
    $check(!in_array($n, $taken, true), "Two servers are named $n: each server's key must end in its own name");
    $host = trim((string)($d['host'] ?? ''));
    $port = (int)($d['port'] ?? 22) ?: 22;
    $check($host === '' || remote_host_ok($host), "Bad host for $n: $host");
    $check($port >= 1 && $port <= 65535, "Bad SSH port for $n");
    $taken[$key] = $n;
    $servers[] = ['name' => $n, 'key' => $key, 'host' => $host, 'port' => $port];
  }
  return $servers;
}
// Send and accept give a server by its row in $servers: its name comes from
// the key, which may just have changed. One named twice counts once.
function send_checked($rows, $servers, $old) {
  $known = array_column($old['send'], 'pools', 'name');
  $send = [];
  foreach ($rows as $row) {
    $srv = is_numeric($row) ? $servers[(int)$row] ?? null : null;
    if (!$srv || isset($send[$srv['name']])) continue;
    ['name' => $n, 'host' => $host, 'port' => $port] = $srv;
    if ($host === '') throw new RuntimeException("Give $n a host to send to it");
    // The pools it offers stay known until the next login says otherwise.
    $send[$n] = ['name' => $n, 'host' => $host, 'port' => $port, 'pools' => $known[$n] ?? []];
  }
  return array_values($send);
}
function accept_checked($rows, $servers, $old, $pools) {
  $was = array_column($old['accept'], 'pools', 'name');
  $accept = $seen = [];
  foreach ($rows as $a) {
    $srv = is_numeric($a['server'] ?? '') ? $servers[(int)$a['server']] ?? null : null;
    if (!$srv || isset($seen[$srv['name']])) continue;
    $n = $srv['name'];
    $seen[$n] = 1;
    $on = !empty($a['enabled']);
    $picked = pool_ids($a['pools'] ?? []);
    if (!$on && !$picked) continue;
    if (!$picked) throw new RuntimeException("Pick at least one pool or disk for $n to receive on");
    // Not mounted right now is fine for one saved before (an unplugged drive).
    $unknown = array_diff($picked, array_keys($pools), $was[$n] ?? []);
    if ($unknown) throw new RuntimeException(reset($unknown).' is not a btrfs or zfs pool or disk here');
    $from = preg_replace('/\s+/', '', (string)($a['from'] ?? ''));
    if (!remote_from_ok($from))
      throw new RuntimeException("Bad host list for $n: $from (hosts or IPs, comma separated; * and CIDR allowed)");
    $accept[] = ['name' => $n, 'key' => $srv['key'], 'pools' => $picked, 'from' => $from, 'enabled' => $on];
  }
  return $accept;
}
// remote_learn keeps the pools server $name offers this one (pool => fs),
// from its answer to info, for the Replicate targets.
function remote_learn($name, $offer) {
  $offer = offered($offer);
  remotes_locked(function() use ($name, $offer) {
    $r = remotes();
    $i = array_search($name, array_column($r['send'], 'name'), true);
    if ($i === false || $r['send'][$i]['pools'] == $offer) return;
    $r['send'][$i]['pools'] = $offer;
    remotes_write($r);
  });
}
// ---- Targets ----

// A Replicate target is a pool here, or remote:<server>:<its pool>.
// remote_target gives [server, its pool] for such a one, null for a pool here.
function remote_target($t) { return preg_match('/^remote:([^:]+):([^:]+)$/', (string)$t, $m) ? [$m[1], $m[2]] : null; }
// remote_targets: the ones for a $fs source => how they show.
function remote_targets($fs) {
  $t = [];
  foreach (remotes()['send'] as $d)
    foreach (array_keys($d['pools'], $fs, true) as $p) $t["remote:$d[name]:$p"] = "$d[name]:".preg_replace('#^disks/#', '', $p);
  return $t;
}
