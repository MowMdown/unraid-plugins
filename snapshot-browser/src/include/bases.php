<?php
// Replication bases on remote servers. Part of lib.php.
//
// The base for the next send is the newest copy there that is here too,
// found by comparing what is on them, never by name and never from a
// record kept here. A copy goes by the id of the snapshot it was made
// from: the zfs guid, or the btrfs received_uuid (remote-serve sends them).

// shared_snaps: the snapshots of $here (snaps of a listing) that a server has
// too, $there being its name => id: name here => name there, in the order they
// arrived there, so the last one is the base. (The order here can differ: a
// snapshot fetched back from there is dated when it came back.) A btrfs one
// received here can be known there by the uuid it had at its source as well: a
// send of it carries that on.
function shared_snaps($here, $there) {
  $named = [];  // id => name here
  foreach ($here as $n => $sn) foreach ($sn['ids'] ?? [] as $id) $named[$id] = $n;
  $res = [];
  foreach ($there as $n => $id) {
    if (!isset($named[$id])) continue;
    unset($res[$named[$id]]);
    $res[$named[$id]] = (string)$n;
  }
  return $res;
}
// remote_copies asks each server sent to for its copies of this one's
// snapshots: ['copies' => ["<pool>/<rel>" => ["<server>/<its pool>" =>
// [snapshot => id]]], 'unknown' => [server => [why, [kinds of its pools]]]]:
// unknown ones did not answer, or not for every pool. An answer is reused
// for a minute; remote_ask_again drops it (after a send). A whole answer is
// also saved, for the pages (remote_copies_saved). $why (refresh or prune) is
// for the syslog there.
function remote_copies($why) {
  $got = $GLOBALS['sb_remote_copies'] ?? null;
  if ($got && time() - $got['time'] < 60) return $got;
  $got = ['copies' => [], 'unknown' => []];
  $asked = time();
  $send = remotes()['send'];
  foreach ($send as $d) {
    // Never offered a pool (not tested yet): nothing was sent there.
    if (!$d['pools']) continue;
    $kinds = array_values(array_unique($d['pools']));
    [$inv, $err] = remote_ask($d, ['inventory', $why], 5);
    if ($err === null && ($inv['protocol'] ?? 0) != REMOTE_PROTOCOL) $err = 'it '.OTHER_VERSION;
    if ($err !== null) {
      $got['unknown'][$d['name']] = [$err, $kinds];
      continue;
    }
    if (!empty($inv['missing']))
      $got['unknown'][$d['name']] = [implode(', ', $inv['missing']).' is not mounted there', ['btrfs', 'zfs']];
    foreach ($inv['pools'] ?? [] as $rpool => $t)
      foreach ($t['copies'] ?? [] as $c) $got['copies'][$c['from']]["$d[name]/$rpool"] = (array)($c['ids'] ?? []);
  }
  $got['time'] = time();
  if (!$got['unknown']) save_json(REMOTE_COPIES, ['asked' => $asked, 'send' => $send] + $got);
  return $GLOBALS['sb_remote_copies'] = $got;
}
// remote_copies_saved: the last whole answer, however old, so that opening a
// page logs in nowhere; null when there is none that still holds: a copy was
// sent since it was asked for (scripts/replicate-remote touches REMOTE_SENT),
// or the servers sent to have changed.
const REMOTE_COPIES = '/var/run/snapshot-browser-remote-copies.json';
const REMOTE_SENT = '/var/run/snapshot-browser-remote-sent';
function remote_copies_saved() {
  $got = @json_decode((string)@file_get_contents(REMOTE_COPIES), true);
  if (!is_array($got) || $got['send'] != remotes()['send']) return null;
  clearstatcache();
  return $got['asked'] > (int)@filemtime(REMOTE_SENT) ? $got : null;
}
function remote_ask_again() { unset($GLOBALS['sb_remote_copies']); }
// remote_shares marks the replication bases on remote servers in $items
// (a listing of $pool, whose kind is $fs): remote => ["<server>/<its pool>"], and
// base has them too. Returns the servers with $fs pools that could not be asked:
// name => why. $r: the answer to go by, asked for now (to prune) when not given.
function remote_shares(&$items, $pool, $fs, $r = null) {
  $r ??= remote_copies('prune');
  foreach ($r['copies'] as $src => $there) {
    if (strpos((string)$src, "$pool/") !== 0) continue;
    $rel = substr($src, strlen($pool) + 1);
    if (empty($items[$rel]['snaps'])) continue;
    foreach ($there as $to => $ids) {
      $n = array_key_last(shared_snaps($items[$rel]['snaps'], $ids));
      if ($n === null) continue;
      $items[$rel]['snaps'][$n]['base'][] = $to;
      $items[$rel]['snaps'][$n]['remote'][] = $to;
    }
  }
  return array_map(fn($u) => $u[0], array_filter($r['unknown'], fn($u) => in_array($fs, $u[1], true)));
}
