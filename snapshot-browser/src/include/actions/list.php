<?php
// The pool tables: one pool's subvolumes/datasets and snapshots. Included by
// actions.php before any pool is picked: the engine says what is on it, and this
// adds what it doesn't know, sanoid's policies and the remote servers.
$pool = (string)($_POST['pool'] ?? '');
$table = engine_or_fail(['table', $pool, ...(empty($_POST['folders']) ? [] : ['folders'])], false);
if (by_sanoid($pool, $pools)) add_sanoid($table->items, $pools[$pool]['z']);
// Where Replicate can send to on remote servers.
$table->remotes = (object)remote_targets($table->fs);
reply($table);

// add_sanoid gives each item sanoid takes snapshots of its policy, by sanoid.conf.
// One that can't be read shows on the Schedules tab.
function add_sanoid($items, $z) {
  $names = [];
  foreach ($items as $rel => $_) $names[] = zname($z, (string)$rel);
  try { $policies = sanoid_policies($names); }
  catch (RuntimeException $e) { return; }
  foreach ($items as $rel => $it) {
    $policy = $policies[zname($z, (string)$rel)] ?? null;
    if ($policy && empty($it->recv) && !isset($it->prev)) $it->policy = $policy;
  }
}
