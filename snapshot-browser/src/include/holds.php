<?php
// zfs holds: a held snapshot can't be destroyed. Part of lib.php.
// Whose a hold is shows in its tag:
//   snapshot-browser:manual           the Hold action (older versions left
//                                     out the :manual)
//   snapshot-browser:<server>/<pool>  scripts/replicate-remote, on the
//       autosnap last sent there until the next one is sent, so it is still
//       here to build on however long that server is off
//   anything else                     not ours
const HOLD_TAG = 'snapshot-browser:manual';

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
// all in it: every one, or only $server's.
function release_sent($ds, $server = null) {
  $held = [];
  foreach (lines(run(['zfs', 'list', '-H', '-p', '-o', 'userrefs,name', '-t', 'snapshot', '-r', $ds])[1]) as $l) {
    [$holds, $name] = explode("\t", $l, 2);
    if ((int)$holds > 0) $held[] = $name;
  }
  foreach (hold_tags($held) as [$name, $tag]) {
    $to = sent_to($tag);
    if ($to !== null && ($server === null || strpos($to, "$server/") === 0)) run(['zfs', 'release', $tag, $name]);
  }
}
// held_why: why a snapshot with holds $tags can't be deleted, for the user.
function held_why($tags) {
  $to = array_filter(array_map('sent_to', $tags));
  return $to ? 'held as the last one sent to '.implode(', ', $to).': release that first' : 'held: release it first';
}
