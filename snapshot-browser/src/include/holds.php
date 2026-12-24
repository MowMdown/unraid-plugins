<?php
// Holds: a held snapshot is not deleted until it is released. Part of lib.php.
// btrfs has none of its own: there a hold is a name that starts with hold_,
// which only this plugin goes by. An autosnap_<time>_<period> becomes
// hold_<time>_<period>, so no schedule counts or sends it; any other <name>
// becomes hold_<name>.
// On zfs, whose a hold is shows in its tag:
//   snapshot-browser:manual           the Hold action
//   snapshot-browser:<server>/<pool>  scripts/replicate-remote, on the
//       autosnap last sent there until the next one is sent, so it is still
//       here to build on however long that server is off
//   snapshot-browser:./<pool>         hold_base, on the base of a replication
//       schedule to another pool here, so it is still here after that pool was
//       away
//   anything else                     not ours
const HOLD_TAG = 'snapshot-browser:manual';

// held_name and own_name: a btrfs snapshot's name while held, and without the
// hold (the same for one that isn't held).
function held_name($snap) { return 'hold_'.preg_replace('/^autosnap_(?='.STAMP.'_[a-z]+$)/', '', $snap); }
function own_name($snap) {
  if (!is_held_name($snap)) return $snap;
  $name = substr($snap, strlen('hold_'));
  return preg_match('/^'.STAMP.'_[a-z]+$/', $name) ? "autosnap_$name" : $name;
}
function is_held_name($snap) { return (bool)preg_match('/^hold_[A-Za-z0-9_]/', $snap); }

// hold_tags lists the holds on $snaps (full names) as [snapshot, tag].
function hold_tags($snaps) {
  if (!$snaps) return [];
  $holds = [];
  foreach (lines(run(array_merge(['zfs', 'holds', '-H'], $snaps))[1]) as $l) {
    [$name, $tag] = explode("\t", $l) + ['', ''];
    if (strpos($name, '@') !== false && $tag !== '') $holds[] = [$name, $tag];
  }
  return $holds;
}
// sent_to: the server's pool (<server>/<pool>) a replication hold is for,
// null for any other tag.
function sent_to($tag) { return preg_match('#^snapshot-browser:([^/]+/.+)$#', $tag, $m) ? $m[1] : null; }

// release_sent releases the replication holds on the snapshots of $ds and
// all in it: every one, or only $server's ('.': those for pools here).
function release_sent($ds, $server = null) {
  foreach (held_in($ds) as [$name, $tag]) {
    $to = sent_to($tag);
    if ($to !== null && ($server === null || strpos($to, "$server/") === 0)) run(['zfs', 'release', $tag, $name]);
  }
}
// held_in lists the holds on the snapshots of $ds and all in it, as hold_tags.
function held_in($ds) {
  $held = [];
  foreach (lines(run(['zfs', 'list', '-H', '-p', '-o', 'userrefs,name', '-t', 'snapshot', '-r', $ds])[1]) as $l) {
    [$holds, $name] = explode("\t", $l, 2);
    if ((int)$holds > 0) $held[] = $name;
  }
  return hold_tags($held);
}
// release_bases releases the bases (hold_base) that no replication schedule needs
// any more, off ones counting as schedules. $was, $now: the lists of them.
function release_bases($was, $now, $pools) {
  foreach ($was as ['pool' => $pool, 'rel' => $rel, 'target' => $target]) {
    if (($pools[$pool]['fs'] ?? '') != 'zfs' || remote_target($target)) continue;
    $z = $pools[$pool]['z'];
    foreach (held_in(zname($z, $rel)) as [$name, $tag]) {
      if ($tag !== "snapshot-browser:./$target") continue;
      $of = rel_of($z, explode('@', $name)[0]);
      $needs = fn($r) => $r['pool'] === $pool && $r['target'] === $target
        && ($r['rel'] === $of || $r['recursive'] && ($r['rel'] === '' || strpos($of, "$r[rel]/") === 0));
      if (!array_filter($now, $needs)) run(['zfs', 'release', $tag, $name]);
    }
  }
}
// hold_base keeps what a replication to $target, another pool here, builds on
// from being pruned (while that pool is away, pruning can't see that it has it):
// holds the newest snapshot of $rel both have, then lets go of the one before.
// $items: a listing after shares().
function hold_base($items, $pools, $pool, $rel, $target) {
  $tag = "snapshot-browser:./$target";
  $snaps = $items[$rel]['snaps'] ?? [];
  $shared = array_keys(array_filter($snaps, fn($sn) => in_array($target, $sn['peers'] ?? [], true)));
  if (!$shared) return;
  $base = (string)end($shared);
  $ds = zname($pools[$pool]['z'], $rel);
  $held = fn($sn) => in_array($tag, $sn['holds'] ?? [], true);
  if (!$held($snaps[$base])) must(['zfs', 'hold', $tag, "$ds@$base"]);
  foreach ($snaps as $n => $sn) if ((string)$n !== $base && $held($sn)) run(['zfs', 'release', $tag, "$ds@$n"]);
}
// held_why: why a snapshot with holds $tags can't be deleted, for the user.
function held_why($tags) {
  $to = array_filter(array_map('sent_to', $tags));
  $to = preg_replace('#^\./#', '', $to);
  return $to ? 'held as the last one sent to '.implode(', ', $to).': release that first' : 'held: release it first';
}
