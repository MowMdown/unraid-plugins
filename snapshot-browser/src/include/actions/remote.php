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
case 'remoteinv':
  // Every copy kept for this server on one paired server.
  $d = remote_send((string)($_POST['server'] ?? '')) ?? fail('No such paired server');
  [$inv, $err] = remote_ask($d, ['inventory']);
  if ($err) fail($err);
  // Where each could come back to: pools of its kind here.
  $to = [];
  foreach ($pools as $id => $p) $to[$p['fs']][] = $id;
  // The base kept for each copy there (the newest sent), to mark it:
  // "<pool>/<rel>" => ["<its pool>" => snapshot].
  $bases = [];
  foreach (remote_bases() as $src => $there) foreach ((array)$there as $t => $n)
    if (strpos($t, "$d[name]/") === 0) $bases[$src][substr($t, strlen($d['name']) + 1)] = $n;
  reply(['there' => (object)($inv['pools'] ?? []), 'pools' => (object)$to, 'bases' => (object)$bases]);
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
  $fs = $pools[$tpool]['fs'];
  if (!TASK) task(['cmd' => 'restoreremote', 'server' => $d['name'], 'rpool' => $rpool, 'name' => $name, 'snap' => $snap, 'target' => $tpool]);
  must([dirname(__DIR__, 2).'/scripts/restore-remote', $fs, $d['name'], $d['host'], (string)$d['port'], $rpool, $name, $snap, $tpool, $pools[$tpool]['z'] ?? '-'], true);
  reply(['msg' => "Restored $name@$snap from {$d['name']}"]);
}
