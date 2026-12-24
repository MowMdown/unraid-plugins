<?php
// Schedules: snapshots, and replications (scripts/autorepl), both run by cron
// every 15 minutes. Part of lib.php.
// The policy engine is a program of its own, scripts/autosnap (its source is in
// autosnap/ of the repo). It takes and prunes the scheduled snapshots, and only
// it knows schedules.json, the names of autosnaps, and which of them are due or
// past their counts. Here it is asked.

// engine runs scripts/autosnap with $argv, $in as its JSON input, and returns
// its answer, or throws what it says is wrong.
function engine(array $argv, $in = null) {
  [$rc, $out, $err] = run([SCRIPTS.'/autosnap', ...$argv], $in === null ? null : json_encode($in));
  $answer = $rc == 0 ? json_decode($out, true) : null;
  if (!is_array($answer)) throw new RuntimeException(trim($err) ?: "The policy engine (scripts/autosnap $argv[0]) failed");
  return $answer;
}

// schedules returns:
//   policies  name => keep counts
//   jobs      the snapshot schedules: pool, rel, enabled, recursive, quiet,
//             policy (or 'custom'), own (its own counts), keep (those that apply)
//   repls     the replication schedules: pool, rel, target (another pool here, or
//             remote:<server>:<its pool>), enabled, recursive, quiet, every, and
//             dst, what the target keeps: 'mirror' (the copies of what the
//             source still has) or a policy
//   defaults  the policies there are until the user saves some
function schedules() { return engine(['schedules']); }
// save_schedules checks the lists from the Schedules tab, saves them, and
// returns schedules().
function save_schedules($policies, $jobs, $repls) {
  return engine(['save'], ['policies' => (object)$policies, 'jobs' => $jobs, 'repls' => $repls]);
}
// repl_key names a replication schedule: pool/rel>target.
function repl_key($r) { return label($r['pool'], $r['rel']).'>'.$r['target']; }
// policies_of: which policy each of $rels on $pool goes by: rel => [name, keep,
// off (its schedule is)], without those no snapshot schedule covers.
function policies_of($pool, $rels) { return engine(['policies', $pool], array_map('strval', array_values($rels))); }

// ---- Autosnaps, in a listing's snaps ----

function engine_snaps($snaps, $kept = []) {
  $list = [];
  foreach ($snaps as $n => $sn) $list[] = ['name' => (string)$n, 'taken' => (int)($sn['taken'] ?? 0), 'kept' => isset($kept[$n])];
  return $list;
}
// autosnap_times gives [times, since]: when each autosnap in $snaps was taken
// (name => time, others left out), and when the period $every that $now is in began.
function autosnap_times($snaps, $every = 'daily', $now = null) {
  $r = engine(['times', $every, (string)($now ?? time())], engine_snaps($snaps));
  return [$r['times'], $r['since']];
}
// autosnap_expired lists the autosnaps past the counts in $keep, oldest first,
// but none of those in $kept (name => anything). $only:
//   period    look at this period's alone
//   short     look at those with a short name alone: sanoid never prunes them
//   in_order  $snaps has no times, but is oldest first
function autosnap_expired($keep, $snaps, $kept, $only = []) {
  return engine(['expired'], ['keep' => (object)$keep, 'snaps' => engine_snaps($snaps, $kept)] + $only);
}

// nested_in lists what is inside $rel in a listing and could be replicated: not
// received copies, what a rollback set aside, the .snapshots store or exclusions.
function nested_in($items, $rel, $settings) {
  $in = [];
  foreach ($items as $k => $it) {
    $k = (string)$k;
    if ($k === $rel || ($rel !== '' && strpos($k, "$rel/") !== 0) || $k === '.snapshots') continue;
    if (empty($it['recv']) && !isset($it['prev']) && !hidden($k, $settings)) $in[] = $k;
  }
  return $in;
}
