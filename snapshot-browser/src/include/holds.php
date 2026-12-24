<?php
// Holds: a held snapshot is not deleted until it is released. Part of lib.php.
// btrfs has none of its own: there a hold is a name that starts with hold_,
// which only this plugin goes by. An autosnap_<time>_<period> becomes
// hold_<time>_<period>, so no schedule counts or sends it; any other <name>
// becomes hold_<name>. A base (below) keeps its pools: hold_<time>_<period>_<pool>.
// On zfs, whose a hold is shows in its tag:
//   snapshot-browser:manual           the Hold action
//   snapshot-browser:<server>/<pool>  scripts/replicate-remote, on the
//       autosnap last sent there until the next one is sent, so it is still
//       here to build on however long that server is off
//   snapshot-browser:./<pool>         hold_base, on the base of a replication
//       schedule to another pool here, so it is still here after that pool was
//       away
//   anything else                     not ours
// The base of a replication is kept as well, whether its target is there or not.
// On zfs by those holds, on btrfs by its name: autosnap_<time>_<period> becomes
// base_<time>_<period>_<pool> once it was sent there (mark_base in scripts/common),
// with a +<pool> for each other pool it is the base for. It counts as the
// autosnap it is, but is never pruned.
const HOLD_TAG = 'snapshot-browser:manual';

// held_name and released_name: a btrfs snapshot's name while held and after.
// own_name is without the hold or being a base (the same for any other).
function held_name($snap) {
  return base_name('hold_'.preg_replace('/^autosnap_(?='.STAMP.'_[a-z]+$)/', '', own_name($snap)), base_for($snap));
}
function released_name($snap) { return base_name(own_name($snap), base_for($snap)); }
function own_name($snap) {
  $snap = unbased($snap);
  if (!is_held_name($snap)) return $snap;
  $name = substr($snap, strlen('hold_'));
  return preg_match('/^'.STAMP.'_[a-z]+$/', $name) ? "autosnap_$name" : $name;
}
function is_held_name($snap) { return (bool)preg_match('/^hold_[A-Za-z0-9_]/', $snap); }

// base_for: the pools a btrfs snapshot's name says it is the base for, and
// unbased is its name without them. base_name is its name as the base for $pools.
function base_for($snap) { return preg_match('/^(?:base|hold)_'.STAMP.'_[a-z]+_(.+)$/D', $snap, $m) ? explode('+', $m[2]) : []; }
function unbased($snap) {
  if (!preg_match('/^(base|hold)_('.STAMP.'_[a-z]+)_.+$/D', $snap, $m)) return $snap;
  return ($m[1] == 'base' ? 'autosnap' : 'hold')."_$m[2]";
}
function base_name($snap, $pools) {
  $name = unbased($snap);
  return $pools ? preg_replace('/^autosnap_/', 'base_', $name).'_'.implode('+', $pools) : $name;
}
// base_tag is what marks a snapshot as the base for $target: the pool in its
// name on btrfs, the tag of its hold on zfs. is_base: $sn, named $snap, has it.
function base_tag($fs, $target) {
  [$server, $pool] = remote_target($target) ?? ['.', $target];
  return $fs == 'btrfs' ? basename($pool) : "snapshot-browser:$server/$pool";
}
function is_base($fs, $snap, $sn, $tag) { return in_array($tag, $fs == 'btrfs' ? base_for($snap) : $sn['holds'] ?? [], true); }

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
// release_bases releases the bases that no replication schedule needs
// any more, off ones counting as schedules. $was, $now: the lists of them.
function release_bases($was, $now, $pools) {
  foreach ($was as $r) {
    ['pool' => $pool, 'rel' => $rel, 'target' => $target] = $r;
    if (($pools[$pool]['fs'] ?? '') == 'btrfs') { unname_bases($r, $now); continue; }
    if (($pools[$pool]['fs'] ?? '') != 'zfs' || remote_target($target)) continue;
    $z = $pools[$pool]['z'];
    foreach (held_in(zname($z, $rel)) as [$name, $tag]) {
      if ($tag !== "snapshot-browser:./$target") continue;
      $of = rel_of($z, explode('@', $name)[0]);
      $needs = fn($r) => $r['target'] === $target && repl_covers($r, $pool, $of);
      if (!array_filter($now, $needs)) run(['zfs', 'release', $tag, $name]);
    }
  }
}
// unname_bases does that on btrfs for what $r, a schedule there was, covers.
function unname_bases($r, $now) {
  $tag = base_tag('btrfs', $r['target']);
  foreach (btrfs_subvols("/mnt/$r[pool]", ['-r'], false) as $path => $_) {
    if (!preg_match('#^\.snapshots/(.+)/([^/]+)$#', $path, $m) || !in_array($tag, base_for($m[2]), true)) continue;
    [, $rel, $snap] = $m;
    $needs = fn($n) => base_tag('btrfs', $n['target']) === $tag && repl_covers($n, $r['pool'], $rel);
    if (!repl_covers($r, $r['pool'], $rel) || array_filter($now, $needs)) continue;
    $dir = "/mnt/$r[pool]/.snapshots/$rel";
    $new = base_name($snap, array_values(array_diff(base_for($snap), [$tag])));
    if (!file_exists("$dir/$new")) @rename("$dir/$snap", "$dir/$new");
  }
}
// same_name counts the targets $rel goes to that have a pool of the same name,
// $target being one: scripts/replicate gets it (SB_SAME), for mark_base.
function same_name($pool, $rel, $target) {
  $same = [$target => 1];
  foreach (schedules()['repls'] as $r)
    if (repl_covers($r, $pool, $rel) && base_tag('btrfs', $r['target']) === base_tag('btrfs', $target)) $same[$r['target']] = 1;
  return count($same);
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
