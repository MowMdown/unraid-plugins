<?php
// Remote tab: remote servers, this server's key, the copies kept on a remote
// server and restores from them. Included by actions.php before any pool is
// picked.
$server = (string)($_POST['server'] ?? '');

switch ($cmd) {
case 'remotes':
  // The key is made on first use, so the tab always has it to show.
  try { $key = own_key(); } catch (RuntimeException $e) { fail($e->getMessage()); }
  $fs = array_map(fn($p) => $p['fs'], $pools);
  uksort($fs, 'strnatcasecmp');
  reply(remotes() + ['key' => $key, 'host' => gethostname(), 'pools' => (object)$fs]);

case 'saveremotes':
  $lists = array_map(fn($k) => json_decode($_POST[$k] ?? '[]', true) ?: [], ['servers', 'send', 'accept']);
  try { $saved = save_remotes(...$lists, pools: $pools); } catch (RuntimeException $e) { fail($e->getMessage()); }
  reply(['ok' => true] + $saved);

case 'testremote':
  // Logs in and asks who it is: checks the host, the port and that the
  // other end accepts this server's key.
  $d = remote_send($server) ?? fail('No such remote server');
  [$info, $err] = remote_info($d);
  if ($err) fail($err);
  reply(['ok' => true, 'info' => $info] + remotes());

case 'remotetargets':
  // Replicate asks first: each remote server sent to says what it offers
  // now (as Test does), so a pool added there shows up. One that does not
  // answer in a few seconds keeps what it offered last.
  foreach (remotes()['send'] as $d) remote_info($d, 4);
  reply(['targets' => (object)remote_targets((string)($_POST['fs'] ?? ''))]);

case 'remotebases':
  // The replication bases on every remote server sent to, and the servers
  // that could not be asked: by their last answer, or asked now with refresh
  // (the Refresh button) or when there is none. The pages fetch it after
  // their listing, so a server that is off never holds them up.
  reply(all_bases($pools, !empty($_POST['refresh'])));

case 'remoteinv':
  // Every copy kept for this server on one remote server, and where each
  // could come back to: the pools of its kind here.
  $d = remote_send($server) ?? fail('No such remote server');
  [$inv, $err] = remote_ask($d, ['inventory', 'restore']);
  if ($err) fail($err);
  $to = [];
  foreach ($pools as $id => $p) $to[$p['fs']][] = $id;
  $there = $inv['pools'] ?? [];
  reply(['there' => (object)$there, 'pools' => (object)$to] + here_of($there, $pools));

case 'restoreremote':
  // Fetch a copy (and what it builds on) back into a pool, as a task. Action,
  // once fetched: keep (only the snapshot), next (a writable copy beside the
  // live one) or restore (a writable one where there is none). Nothing live is
  // replaced: rolling back to it is done on the pool.
  $d = remote_send($server) ?? fail('No such remote server');
  [$rpool, $name, $snap, $tpool] = array_map(fn($k) => (string)($_POST[$k] ?? ''), ['rpool', 'name', 'snap', 'target']);
  $act = (string)($_POST['action'] ?? 'keep');
  if (!valid_rel($name)) fail('Bad name');
  if (!valid_pool($rpool)) fail('Bad pool');
  if (!valid_snap($snap)) fail('Bad snapshot name');
  if (!isset($pools[$tpool])) fail("$tpool is not a btrfs or zfs pool");
  if (!in_array($act, ['keep', 'next', 'restore'], true)) fail('Bad action');
  if (file_exists(STOPPING)) fail('The array is stopping');
  ['fs' => $fs, 'z' => $z] = $pools[$tpool];
  $top = "/mnt/$tpool";
  $items = listing($top, $z, $fs, false);
  $copy = substr(next_to("$top/$name", $top, true), strlen("$top/"));
  can_restore($act, $items, $fs, $z, $tpool, $name, $copy);
  if (!TASK) task(['cmd' => $cmd, 'server' => $server, 'rpool' => $rpool, 'name' => $name, 'snap' => $snap, 'target' => $tpool, 'action' => $act]);
  must([SCRIPTS.'/restore-remote', $fs, $d['name'], $d['host'], (string)$d['port'], $rpool, $name, $snap, $tpool, $z ?: '-'], true);

  // Where it was fetched to (scripts/restore-remote): btrfs into .snapshots;
  // zfs into <pool>/<rel>_<snapshot>, never into a live dataset.
  $from = $fs == 'zfs' ? "$z/{$name}_$snap@$snap" : "$top/.snapshots/$name/$snap";
  $what = "$name@$snap from $server";
  switch ($act) {
  case 'next':
    make_writable($fs, $from, $fs == 'zfs' ? "$z/$copy" : "$top/$copy");
    reply(['msg' => "Restored $what next to it, as $copy"]);
  case 'restore':
    if ($fs == 'btrfs') parents($top, $name, null);
    make_writable($fs, $from, $fs == 'zfs' ? "$z/$name" : "$top/$name");
    reply(['msg' => "Restored $what to $tpool"]);
  }
  reply(['msg' => "Fetched $what"]);
}

// all_bases: ['bases' => pool => name => snapshot => ["<server>/<its pool>"],
// 'unknown' => [server => why it could not be asked]].
function all_bases($pools, $refresh) {
  $bases = $unknown = [];
  $r = ($refresh ? null : remote_copies_saved()) ?? remote_copies('refresh');
  if (!$r['copies'] && !$r['unknown']) $pools = [];
  foreach ($pools as $id => $p) {
    // Only pools with copies on a server need to be listed.
    $has = array_filter(array_keys($r['copies']), fn($source) => strpos((string)$source, "$id/") === 0);
    $items = $has ? try_listing("/mnt/$id", $p['z'], $p['fs'], false) ?? [] : [];
    $unknown += remote_shares($items, $id, $p['fs'], "/mnt/$id", $r);
    foreach ($items as $rel => $it)
      foreach ($it['snaps'] as $s => $sn) if (isset($sn['remote'])) $bases[$id][$rel][$s] = $sn['remote'];
  }
  return ['bases' => (object)$bases, 'unknown' => (object)$unknown];
}

// here_of: what the restore popup needs to know of the pools here, for the
// copies $there (pool => [fs, copies]):
//   bases  "<pool>/<rel>" => ["<its pool>" => snapshot there]: the base of
//          each copy, the newest one its source here still has, to mark it
//   live   "<pool>" => ["<rel>", ...]: which copies are live here, so it
//          offers what fits
// Only pools of a kind the copies could go to are listed.
function here_of($there, $pools) {
  $names = $bases = $live = [];
  foreach ($there as $t) $names += $t['copies'] ?? [];
  $names = array_map('strval', array_keys($names));
  foreach ($pools as $id => ['fs' => $fs, 'z' => $z]) {
    if (!$names || !in_array($fs, array_column($there, 'fs'), true)) continue;
    $items = try_listing("/mnt/$id", $z, $fs, false);
    if ($items === null) continue;
    $uuids = $fs == 'btrfs' ? btrfs_ids("/mnt/$id") : [];
    foreach ($there as $rpool => $t) foreach ($t['copies'] ?? [] as $c) {
      if ($t['fs'] !== $fs || strpos($c['from'], "$id/") !== 0) continue;
      $snaps = $items[substr($c['from'], strlen($id) + 1)]['snaps'] ?? [];
      $both = shared_snaps(snap_ids($snaps, $fs, "/mnt/$id", $uuids), (array)($c['ids'] ?? []));
      if ($both) $bases[$c['from']][$rpool] = end($both);
    }
    $live[$id] = array_values(array_filter($names, fn($n) => is_live($items, $n)));
  }
  return ['bases' => (object)$bases, 'live' => (object)$live];
}
function is_live($items, $n) { return isset($items[$n]) && empty($items[$n]['orphan']) && empty($items[$n]['recv']); }

// can_restore stops when the action does not fit what is on the pool. $copy:
// where a copy next to it goes.
function can_restore($act, $items, $fs, $z, $tpool, $name, $copy) {
  $live = is_live($items, $name);
  if ($act == 'restore') {
    if ($live || ($fs == 'zfs' && ds_exists("$z/$name"))) fail("$name already exists on $tpool");
    if ($fs == 'btrfs' && file_exists("/mnt/$tpool/$name")) fail("/mnt/$tpool/$name already exists");
  }
  if ($act == 'next' && !$live) fail("$name is not on $tpool");
  if ($act == 'next' && (isset($items[$copy]) || file_exists("/mnt/$tpool/$copy"))) fail("$copy already exists on $tpool");
}
// make_writable: a writable subvolume or dataset $dest from snapshot $from.
function make_writable($fs, $from, $dest) {
  if ($fs == 'zfs') must(['zfs', 'clone', '-p', '-o', 'readonly=off', '-o', 'canmount=on', $from, $dest]);
  elseif ($e = snap_into($from, $dest)) fail($e);
}
