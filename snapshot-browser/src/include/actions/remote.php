<?php
// Remote tab: paired servers, this server's key, copies kept on a
// paired server and restores from them. Included by actions.php before
// any pool is picked.
require_once dirname(__DIR__).'/remote.php';
$try = function($f) { try { return $f(); } catch (RuntimeException $e) { fail($e->getMessage()); } };

switch ($cmd) {
case 'remotes':
  // The key is made on first use, so the tab always has it to show.
  $key = $try('own_key');
  $fs = array_map(fn($p) => $p['fs'], $pools);
  uksort($fs, 'strnatcasecmp');
  reply(remotes() + ['key' => $key, 'host' => gethostname(), 'pools' => (object)$fs]);
case 'saveremotes':
  $out = $try(fn() => save_remotes(json_decode($_POST['servers'] ?? '[]', true) ?: [], json_decode($_POST['send'] ?? '[]', true) ?: [], json_decode($_POST['accept'] ?? '[]', true) ?: [], $pools));
  reply(['ok' => true] + $out);
case 'testremote':
  // Logs in and asks who it is: checks the host, the port and that the
  // other end accepts this server's key.
  $d = remote_send((string)($_POST['server'] ?? '')) ?? fail('No such paired server');
  [$info, $err] = remote_ask($d, ['info']);
  if ($err) fail($err);
  if (($info['protocol'] ?? 0) != REMOTE_PROTOCOL) fail("$d[name] runs a different version of the plugin; update both");
  // The pools it offers become this server's Replicate targets there.
  remote_learn($d['name'], array_map(fn($p) => $p['fs'] ?? '', (array)($info['pools'] ?? [])));
  reply(['ok' => true, 'info' => $info] + remotes());
case 'remotetargets':
  // Replicate asks first: each paired server sent to says what it offers
  // now (as Test does), so a pool added there shows up. One that does not
  // answer in a few seconds keeps what it offered last.
  foreach (remotes()['send'] as $d) {
    [$info, $err] = remote_ask($d, ['info'], 4);
    if (!$err && ($info['protocol'] ?? 0) == REMOTE_PROTOCOL) remote_learn($d['name'], array_map(fn($p) => $p['fs'] ?? '', (array)($info['pools'] ?? [])));
  }
  $fs = (string)($_POST['fs'] ?? '');
  reply(['targets' => (object)remote_targets($fs)]);
case 'remotebases':
  // The replication bases on every paired server sent to, asked now:
  // pool => name => snapshot => ["<server>/<its pool>"], and the servers
  // that could not be asked. The pages fetch it after their listing, so a
  // server that is off never holds them up.
  $bases = $unknown = [];
  $r = remote_copies();
  foreach ($r['copies'] || $r['unknown'] ? $pools : [] as $id => $p) {
    if (!array_filter(array_keys($r['copies']), fn($s) => strpos((string)$s, "$id/") === 0)) $its = [];
    else $its = try_listing("/mnt/$id", $p['z'] ?? '', $p['fs'], false) ?? [];
    $unknown += remote_shares($its, $id, $p['fs'], "/mnt/$id");
    foreach ($its as $n => $it) foreach ($it['snaps'] as $s => $sn) if (isset($sn['remote'])) $bases[$id][$n][$s] = $sn['remote'];
  }
  reply(['bases' => (object)$bases, 'unknown' => (object)$unknown]);
case 'remoteinv':
  // Every copy kept for this server on one paired server.
  $d = remote_send((string)($_POST['server'] ?? '')) ?? fail('No such paired server');
  [$inv, $err] = remote_ask($d, ['inventory']);
  if ($err) fail($err);
  // Where each could come back to: pools of its kind here.
  $to = [];
  foreach ($pools as $id => $p) $to[$p['fs']][] = $id;
  // The base of each copy there (the newest one its source here still
  // has), to mark it: "<pool>/<rel>" => ["<its pool>" => snapshot there].
  $bases = [];
  // Which copies are live on each pool here, so the popup offers what fits:
  // "<pool>" => ["<rel>" => [at, its taken time]] (at: btrfs, what it was made from).
  // Only pools of a kind the copies could go to are listed.
  $names = []; $kinds = [];
  foreach ($inv['pools'] ?? [] as $t) { $kinds[$t['fs'] ?? ''] = 1; foreach (array_keys($t['copies'] ?? []) as $n) $names[(string)$n] = 1; }
  $live = [];
  foreach ($pools as $id => $p) {
    if (!$names || !isset($kinds[$p['fs']])) continue;
    $its = try_listing("/mnt/$id", $p['z'] ?? '', $p['fs'], false);
    if ($its === null) continue;
    $uuids = $p['fs'] == 'btrfs' ? btrfs_ids("/mnt/$id") : [];
    foreach ($inv['pools'] as $rpool => $t) foreach ($t['copies'] ?? [] as $c) {
      if ($t['fs'] !== $p['fs'] || strpos($c['from'], "$id/") !== 0) continue;
      $both = shared_snaps(snap_ids($its[substr($c['from'], strlen($id) + 1)]['snaps'] ?? [], $p['fs'], "/mnt/$id", $uuids), (array)($c['ids'] ?? []));
      if ($both) $bases[$c['from']][$rpool] = end($both);
    }
    foreach (array_keys($names) as $n)
      if (isset($its[$n]) && empty($its[$n]['orphan']) && empty($its[$n]['recv'])) {
        $at = $its[$n]['at'] ?? null;
        $live[$id][$n] = ['at' => $at, 'taken' => $at === null ? null : ($its[$n]['snaps'][$at]['taken'] ?? null)];
      }
  }
  reply(['there' => (object)($inv['pools'] ?? []), 'pools' => (object)$to, 'bases' => (object)$bases, 'live' => (object)$live]);
case 'restoreremote':
  // Fetch a copy (and what it builds on) back into a pool, as a task.
  $d = remote_send((string)($_POST['server'] ?? '')) ?? fail('No such paired server');
  $name = (string)($_POST['name'] ?? ''); $snap = (string)($_POST['snap'] ?? ''); $tpool = (string)($_POST['target'] ?? '');
  $rpool = (string)($_POST['rpool'] ?? '');
  if (!valid_rel($name)) fail('Bad name');
  if (!preg_match('#^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)?$#', $rpool)) fail('Bad pool');
  if (!valid_snap($snap)) fail('Bad snapshot name');
  if (!isset($pools[$tpool])) fail("$tpool is not a btrfs or zfs pool");
  if (file_exists(STOPPING)) fail('The array is stopping');
  $fs = $pools[$tpool]['fs']; $tz = $pools[$tpool]['z'] ?? '';
  // Action, once fetched: keep (only the snapshot), next (a writable copy
  // beside the live one), restore (a writable one where there is none) or
  // roll (the live one rolls back or fast forwards to it). The popup warns
  // instead of needing Destructive mode.
  $act = (string)($_POST['action'] ?? 'keep');
  if (!in_array($act, ['keep', 'next', 'restore', 'roll'], true)) fail('Bad action');
  $its = listing("/mnt/$tpool", $tz, $fs, false);
  $live = isset($its[$name]) && empty($its[$name]['orphan']) && empty($its[$name]['recv']);
  $copy = substr(next_to("/mnt/$tpool/$name", "/mnt/$tpool", true), strlen("/mnt/$tpool/"));
  if ($act == 'restore' && ($live || ($fs == 'zfs' && zprop("$tz/$name", 'type')[0] !== ''))) fail("$name already exists on $tpool");
  if ($act == 'restore' && $fs == 'btrfs' && file_exists("/mnt/$tpool/$name")) fail("/mnt/$tpool/$name already exists");
  if (in_array($act, ['next', 'roll']) && !$live) fail("$name is not on $tpool");
  if ($act == 'next' && (isset($its[$copy]) || file_exists("/mnt/$tpool/$copy"))) fail("$copy already exists on $tpool");
  if ($act == 'roll' && $its[$name]['mnt']) busy($its[$name]['mnt'], $name, 'Rolling back while they run can crash them, and what they write during it can be lost.', true);
  // force (Continue past the in-use warning) goes along: the zfs swap unmounts with -f.
  if (!TASK) task(['cmd' => 'restoreremote', 'server' => $d['name'], 'rpool' => $rpool, 'name' => $name, 'snap' => $snap, 'target' => $tpool, 'action' => $act] + (empty($_POST['force']) ? [] : ['force' => 1]));
  must([dirname(__DIR__, 2).'/scripts/restore-remote', $fs, $d['name'], $d['host'], (string)$d['port'], $rpool, $name, $snap, $tpool, $tz ?: '-'], true);
  // Where it was fetched to (scripts/restore-remote): btrfs into .snapshots;
  // zfs into <pool>/<this server>/<rel>, never into a live dataset.
  $from = $fs == 'zfs' ? "$tz/".gethostname()."/$name@$snap" : "/mnt/$tpool/.snapshots/$name/$snap";
  if ($act == 'next') {
    if ($fs == 'zfs') must(['zfs', 'clone', '-o', 'readonly=off', '-o', 'canmount=on', $from, "$tz/$copy"]);
    elseif ($e = snap_into($from, "/mnt/$tpool/$copy")) fail($e);
    reply(['msg' => "Restored $name@$snap from {$d['name']} next to it, as $copy"]);
  }
  if ($act == 'restore') {
    if ($fs == 'zfs') must(['zfs', 'clone', '-p', '-o', 'readonly=off', '-o', 'canmount=on', $from, "$tz/$name"]);
    else {
      parents("/mnt/$tpool", $name, null);
      if ($e = snap_into($from, "/mnt/$tpool/$name")) fail($e);
    }
    reply(['msg' => "Restored $name@$snap from {$d['name']} to $tpool"]);
  }
  if ($act == 'roll' && $fs == 'zfs') {
    // A clone of the fetched snapshot takes the live one's place; the live
    // one is kept as .prev, as on the pool tab (Revert undoes it).
    $ds = "$tz/$name";
    if (array_filter(array_keys($its), fn($k) => strpos((string)$k, "$name/") === 0)) fail("$name has child datasets: move them out first.");
    $tmp = stage_path(dirname($ds)); $out = prev_of($ds, $tz, fn($n) => zprop($n, 'type')[0] !== '');
    must(array_merge(['zfs', 'clone'], zclone_opts($ds), [$from, $tmp]));
    if ($e = zswap($ds, $tmp, $out, $name)) { run(['zfs', 'destroy', $tmp]); fail($e); }
    reply(['msg' => "Rolled $name to $snap from {$d['name']}. What it was is kept as ".basename($out).'.']);
  }
  if ($act == 'roll') {
    // btrfs: the same rollback as on the pool tab, now that the snapshot is here.
    out("Fetched $name@$snap from {$d['name']}\n");
    $_POST = ['cmd' => 'rollback', 'pool' => $tpool, 'rel' => $name, 'snap' => $snap];
    $cmd = 'rollback'; $remoteRoll = true;
    return;
  }
  reply(['msg' => "Restored $name@$snap from {$d['name']}"]);
}
