<?php
// Shared by actions.php (the web backend) and scripts/autosnap (cron):
// pool discovery, listings, exclusions (settings), schedules. Defines
// functions and constants only.
const REPLICATE = '/usr/local/emhttp/plugins/snapshot-browser/scripts/replicate';

// Restores and replicates run as Unraid tasks (scripts/snapshot-browser-task):
// output goes to the task window and the process lives outside the web request.
define('TASK', defined('SNAPSHOT_BROWSER_TASK'));
// task hands $args to an Unraid task (base64url JSON: no spaces, no '=').
function task($args) {
  reply(['task' => 'snapshot-browser-task '.rtrim(strtr(base64_encode(json_encode($args)), '+/', '-_'), '=')]);
}
// The task window inserts what it gets as HTML, and file names end up in it.
function out($s) { publish('plugins', htmlspecialchars($s, ENT_QUOTES | ENT_SUBSTITUTE, 'UTF-8'), 1, false); }
function reply($data) {
  // From the command line (scripts/autosnap), or while try_listing runs, an
  // error is an exception.
  if (defined('SNAPSHOT_BROWSER_CLI') || !empty($GLOBALS['sb_throw'])) { if (isset($data['error'])) throw new RuntimeException($data['error']); return; }
  if (!TASK) { echo json_encode($data); exit; }
  if (isset($data['error'])) { out("Error: {$data['error']}\n"); out('_ERROR_'); out('_DONE_'); exit(1); }
  if (isset($data['msg'])) out($data['msg']."\n");
  out('_DONE_');
  exit(0);
}
function fail($msg)   { reply(['error' => $msg]); }

// run executes argv without a shell; returns [exit code, stdout, stderr].
function run(array $argv) {
  $p = proc_open($argv, [1 => ['pipe', 'w'], 2 => ['pipe', 'w']], $pipes);
  if (!is_resource($p)) return [1, '', 'cannot run '.$argv[0]];
  $out = stream_get_contents($pipes[1]);
  $err = stream_get_contents($pipes[2]);
  fclose($pipes[1]); fclose($pipes[2]);
  return [proc_close($p), $out, $err];
}
// stream runs argv with its output (stdout and stderr) going to the task
// window, and returns its exit code. Whole lines are sent; a progress update
// (rsync starts it with \r) is sent ending in \r, which the window redraws
// in place. $each, if given, gets each line (with its ending) and returns
// what to send instead, or null to send nothing.
function stream(array $argv, $each = null) {
  $p = proc_open($argv, [1 => ['pipe', 'w'], 2 => ['redirect', 1]], $pipes);
  if (!is_resource($p)) return 127;
  $buf = '';
  while (($c = fread($pipes[1], 8192)) !== false && $c !== '') {
    $buf .= $c;
    while (preg_match('/^([^\r\n]*)([\r\n])/', $buf, $m)) {
      $buf = substr($buf, strlen($m[0]));
      if ($m[1] === '') continue;
      $s = $each ? $each($m[1].$m[2]) : $m[1].$m[2];
      if ($s !== null && $s !== '') out($s);
    }
  }
  if ($buf !== '') { $s = $each ? $each("$buf\n") : "$buf\n"; if ($s !== null && $s !== '') out($s); }
  fclose($pipes[1]);
  return proc_close($p);
}
// must runs argv or fails; $stream sends its output to the task window.
function must(array $argv, $stream = false) {
  if (TASK && $stream) {
    if (stream($argv) != 0) fail($argv[0].' failed');
    return '';
  }
  [$rc, $out, $err] = run($argv);
  if ($rc != 0) fail(trim($err ?: $out) ?: implode(' ', $argv).' failed');
  return $out;
}

// pools returns mounted btrfs/zfs filesystems as id => [fs, zfs root dataset],
// found from /proc/mounts, not Unraid's pool list, so pools, array disks and Unassigned Devices drives all count. The id is the
// mountpoint under /mnt ("cache", "disk2", "disks/recon"). btrfs counts only
// where its top level (subvolid=5) is mounted; zfs only a pool's root dataset.
function pools() {
  $res = [];
  foreach (@file('/proc/mounts') ?: [] as $l) {
    [$src, $mnt, $type, $opts] = explode(' ', $l) + ['', '', '', ''];
    $mnt = preg_replace_callback('/\\\\([0-7]{3})/', fn($m) => chr(octdec($m[1])), $mnt);
    // Only /mnt/<pool or disk> and /mnt/disks|remotes/<drive>: deeper
    // mounts are bind mounts of a folder (Docker's btrfs driver makes one
    // of its folder in system/docker), not a filesystem of their own.
    if (!preg_match('#^/mnt/([^/]+|(?:disks|remotes)/[^/]+)$#', $mnt, $m) || isset($res[$m[1]])) continue;
    if ($type == 'zfs' && strpos($src, '/') === false) $res[$m[1]] = ['fs' => 'zfs', 'z' => $src];
    elseif ($type == 'btrfs' && preg_match('/(^|,)subvolid=5(,|$)/', $opts)) $res[$m[1]] = ['fs' => 'btrfs', 'z' => null, 'src' => $src];
  }
  // One filesystem mounted twice (same device, same zfs pool) shows once,
  // under its pool's own name rather than a drive path.
  $seen = [];
  foreach ($res as $id => $p) {
    $key = $p['fs'].':'.($p['z'] ?? $p['src']);
    if (isset($seen[$key]) && strpos($id, '/') !== false) { unset($res[$id]); continue; }
    if (isset($seen[$key])) unset($res[$seen[$key]]);
    $seen[$key] = $id;
  }
  return $res;
}
// try_listing is listing for a page that shows many pools: one that cannot be
// listed gives null instead of ending the request with its error.
function try_listing($top, $z, $fs, $sizes = true) {
  $GLOBALS['sb_throw'] = true;
  try { return listing($top, $z, $fs, $sizes); }
  catch (RuntimeException $e) { return null; }
  finally { $GLOBALS['sb_throw'] = false; }
}
// pool_of finds the filesystem id holding an absolute path (deepest mount wins).
function pool_of($pools, $path) {
  $best = '';
  foreach ($pools as $id => $_)
    if (($path == "/mnt/$id" || strpos($path, "/mnt/$id/") === 0) && strlen($id) > strlen($best)) $best = $id;
  return $best;
}

// store returns the btrfs snapshot folder at the top level, creating it
// as a subvolume so snapshots of the top level skip it.
function store($top) {
  if (!is_dir("$top/.snapshots")) must(['btrfs', 'subvolume', 'create', "$top/.snapshots"]);
  return "$top/.snapshots";
}
// A restore is made under a fresh hidden name, .<16 hex digits>, beside
// where it goes, and renamed into place once complete: nothing half done is
// ever at the final name, and nothing planted there can redirect it.
function stage_path($dir) { return "$dir/.".bin2hex(random_bytes(8)); }
// next_to: where "restore a copy next to it" puts $path. A folder at the
// top of the pool becomes .<name>, so Unraid makes no share of it (rename
// it to share it); another folder <name>.restore; a file <name>.restore.<ext>.
function next_to($path, $top, $dir) {
  if ($dir) return dirname($path) == $top ? "$top/.".basename($path) : "$path.restore";
  $b = basename($path); $i = strrpos($b, '.');
  return dirname($path).'/'.($i ? substr($b, 0, $i).'.restore'.substr($b, $i) : "$b.restore");
}
// prev_of: what a rollback or convert keeps of the one it replaces, as a
// path or dataset name: <name>.prev beside it, .<name>.prev at the top of
// the pool (no share); $taken says a name is in use, then .prev2, .prev3...
function prev_of($rel, $top, $taken = null) {
  $d = dirname($rel); $b = basename($rel);
  for ($i = 1; ; $i++) {
    $p = ($d == $top ? "$d/." : "$d/")."$b.prev".($i > 1 ? $i : '');
    if (!$taken || !$taken($p)) return $p;
  }
}
// snap_into makes a writable btrfs snapshot of $src at $dest by way of a
// staging name; returns why not, or null.
function snap_into($src, $dest) {
  if (file_exists($dest) || is_link($dest)) return basename($dest).' already exists';
  $tmp = stage_path(dirname($dest));
  [$rc, , $err] = run(['btrfs', 'subvolume', 'snapshot', $src, $tmp]);
  if ($rc != 0) return trim($err);
  if (@rename($tmp, $dest)) return null;
  run(['btrfs', 'subvolume', 'delete', $tmp]);
  return 'Cannot move it into place at '.$dest;
}
// slot puts the mount settings of a dataset's place (canmount, mountpoint
// as they were on the live one) on $ds: local values are set, others
// inherited. canmount is always set: zfs refuses to inherit it, and left at
// noauto the dataset would not mount at the next array start.
function slot($ds, $slot) {
  foreach ($slot as $p => [$v, $src]) run($src == 'local' || $p == 'canmount' ? ['zfs', 'set', "$p=$v", $ds] : ['zfs', 'inherit', $p, $ds]);
}
// zswap swaps $in (unmounted) into the place of the live dataset $live;
// $live becomes $out, unmounted and tagged with $rel. Undoes what it did
// when a step fails.
function zswap($live, $in, $out, $rel) {
  $slot = ['canmount' => zprop($live, 'canmount'), 'mountpoint' => zprop($live, 'mountpoint')];
  // Only what was mounted is unmounted, and mounted again.
  $mounted = zprop($live, 'mounted')[0] == 'yes';
  $remount = function() use ($live, $slot, $mounted) { slot($live, $slot); if ($mounted) run(['zfs', 'mount', $live]); };
  run(['zfs', 'set', 'canmount=noauto', $live]);
  if ($mounted) {
    [$rc, , $err] = run(array_merge(['zfs', 'unmount'], empty($_POST['force']) ? [] : ['-f'], [$live]));
    if ($rc != 0) { $remount(); return 'Cannot unmount it, nothing changed: '.trim($err); }
  }
  [$rc, , $err] = run(['zfs', 'rename', $live, $out]);
  if ($rc != 0) { $remount(); return 'Cannot rename it, nothing changed: '.trim($err); }
  [$rc, , $err] = run(['zfs', 'rename', $in, $live]);
  if ($rc != 0) { run(['zfs', 'rename', $out, $live]); $remount(); return 'Revert failed, nothing changed: '.trim($err); }
  // Coming back from a .prev: it is a clone of the one going out, so it
  // takes its older snapshots back.
  if (strpos(zprop($live, 'origin')[0], "$out@") === 0) run(['zfs', 'promote', $live]);
  run(['zfs', 'inherit', 'snapshot-browser:prev', $live]);
  slot($live, $slot);
  if ($mounted && $slot['canmount'][0] != 'off') run(['zfs', 'mount', $live]);
  run(['zfs', 'set', "snapshot-browser:prev=$rel", $out]);
  return '';
}

// zclone_opts: options for a clone that takes $ds's place: its own settings
// (compression, quota, ...), unmounted; mount settings come with the swap
// (zswap), encryption ones with the clone.
function zclone_opts($ds) {
  $opt = ['-o', 'canmount=noauto'];
  [, $props] = run(['zfs', 'get', '-H', '-p', '-s', 'local', '-o', 'property,value', 'all', $ds]);
  foreach (array_filter(explode("\n", trim($props))) as $l) {
    [$p, $v] = explode("\t", $l) + ['', ''];
    if (in_array($p, ['mountpoint', 'canmount', 'keylocation', 'keyformat', 'pbkdf2iters', 'encryption']) || strpos($p, 'snapshot-browser:') === 0) continue;
    array_push($opt, '-o', "$p=$v");
  }
  return $opt;
}
// snapdir makes .snapshots/<rel> (or .snapshots/.root for the top level).
// Each folder it creates takes the owner, group and mode of the matching
// folder in the live tree, so .snapshots/restic looks like restic.
function snapdir($top, $rel) {
  $dir = store($top);
  foreach ($rel === '' ? ['.root'] : explode('/', $rel) as $i => $part) {
    $dir .= "/$part";
    if (is_dir($dir)) continue;
    if (!@mkdir($dir, 0755)) fail("Cannot create $dir");
    $src = $rel === '' ? $top : $top.'/'.implode('/', array_slice(explode('/', $rel), 0, $i + 1));
    like($dir, $src);
  }
  return $dir;
}
// like gives folder $dir the mode, owner and group of $src (if it is there).
function like($dir, $src) {
  $st = @stat($src);
  if ($st) { chmod($dir, $st['mode'] & 07777); chown($dir, $st['uid']); chgrp($dir, $st['gid']); }
}
// parents makes the missing folders above $top/$rel, each like the matching
// one in $store (a pool's .snapshots). A paired server's copies don't carry
// that: with no $store they are made as Unraid makes a share's folder.
function parents($top, $rel, $store) {
  $sub = '';
  foreach (array_slice(explode('/', $rel), 0, -1) as $part) {
    $sub .= "/$part";
    if (is_dir("$top$sub")) continue;
    if (!@mkdir("$top$sub", 0755)) fail("Cannot create $top$sub");
    if ($store !== null) like("$top$sub", "$store$sub");
    else { chmod("$top$sub", 0777); chown("$top$sub", 'nobody'); chgrp("$top$sub", 'users'); }
  }
}

// A relative name: path segments, no "..", nothing under a snapshot folder.
function valid_rel($rel) {
  if (!preg_match('#^[A-Za-z0-9_][A-Za-z0-9 _.:+-]*(/[A-Za-z0-9_][A-Za-z0-9 _.:+-]*)*$#', $rel)) return false;
  return !preg_match('#(^|/)\.\.?(/|$)#', $rel) && !preg_match('#^\.snapshots(/|$)#', $rel);
}
function valid_snap($s) { return (bool)preg_match('/^[A-Za-z0-9_][A-Za-z0-9_.:+-]*$/', $s); }

// listing returns items: rel => [used, mnt, snaps => [name => [used, created, path]]].
// rel '' is the pool root; snapshots are oldest first. On btrfs, a
// .snapshots/<rel> folder with no subvolume <rel> on this pool (snapshots
// replicated from another pool) is an item with orphan set and no mnt.
// $sizes false leaves out the btrfs qgroup sizes (used = null), for callers
// that never show them.
function listing($top, $z, $fs, $sizes = true) {
  $items = [];
  if ($fs == 'zfs') {
    foreach (explode("\n", trim(must(['zfs', 'list', '-H', '-p', '-o', 'name,used,mountpoint,readonly,mounted,snapshot-browser:from,snapshot-browser:prev', '-t', 'filesystem', '-r', $z]))) as $l) {
      if ($l === '') continue;
      [$n, $used, $mnt, $ro, $mounted, $from, $prev] = explode("\t", $l) + ['', '', '', '', '', '-', '-'];
      $rel = $n == $z ? '' : substr($n, strlen($z) + 1);
      // A received dataset is often not mounted (replicate uses recv -u):
      // it and its snapshots are listed, with nothing to browse.
      $items[$rel] = ['used' => (int)$used, 'snaps' => [], 'mnt' => $mnt[0] == '/' && $mounted == 'yes' ? $mnt : null, 'ro' => $ro == 'on', 'from' => $from, 'mp' => $mnt[0] == '/' ? $mnt : null];
      // Received by replicate: tagged with its source, or (older copies)
      // read-only and not mounted. The tab shows it as a ghost to restore.
      if ($rel !== '' && ($from != '-' || ($ro == 'on' && $mounted != 'yes'))) $items[$rel]['recv'] = true;
      // What a zfs rollback swapped out (actions/rollback.php): prev is the
      // dataset it was, to revert.
      if ($prev != '-') { $items[$rel]['prev'] = $prev; unset($items[$rel]['recv']); }
    }
    $held = [];
    foreach (explode("\n", trim(must(['zfs', 'list', '-H', '-p', '-o', 'name,used,creation,guid,userrefs', '-s', 'createtxg', '-t', 'snapshot', '-r', $z]))) as $l) {
      if ($l === '') continue;
      [$n, $used, $created, $guid, $refs] = explode("\t", $l) + ['', '', '', '', ''];
      if ((int)$refs > 0) $held[] = $n;
      [$ds, $snap] = explode('@', $n, 2);
      $rel = $ds == $z ? '' : substr($ds, strlen($z) + 1);
      // zfs snapshots are always read-only.
      if (isset($items[$rel])) $items[$rel]['snaps'][$snap] = ['used' => (int)$used, 'created' => (int)$created, 'taken' => (int)$created, 'ro' => true, 'guid' => $guid,
        'path' => $items[$rel]['mnt'] ? $items[$rel]['mnt']."/.zfs/snapshot/$snap" : null];
    }
    // Held snapshots (zfs hold) get holds => [tags]: zfs won't destroy them.
    if ($held) {
      [, $out] = run(array_merge(['zfs', 'holds', '-H'], $held));
      foreach (explode("\n", trim($out)) as $l) {
        [$n, $tag] = explode("\t", $l) + ['', ''];
        if (strpos($n, '@') === false || $tag === '') continue;
        [$ds, $snap] = explode('@', $n, 2);
        $rel = $ds == $z ? '' : substr($ds, strlen($z) + 1);
        if (isset($items[$rel]['snaps'][$snap])) $items[$rel]['snaps'][$snap]['holds'][] = $tag;
      }
    }
    return $items;
  }
  // The pool row shows the whole filesystem's used space, like zfs does.
  $total = @disk_total_space($top); $free = @disk_free_space($top);
  // Read-only subvolumes and snapshots (btrfs subvolume list -r).
  $ro = [];
  foreach (explode("\n", must(['btrfs', 'subvolume', 'list', '-r', $top])) as $l)
    if (preg_match('/ path (.+)$/', $l, $m)) $ro[preg_replace('#^<FS_TREE>/#', '', $m[1])] = true;
  $items[''] = ['used' => $total !== false && $free !== false ? (int)($total - $free) : null, 'snaps' => [], 'mnt' => $top, 'ro' => false];
  // Per-subvolume sizes come from qgroups, which exist only with quotas on.
  $qg = $sizes ? qgroups($top) : [];
  $snaps = [];
  $ids = [];
  foreach (explode("\n", trim(must(['btrfs', 'subvolume', 'list', $top]))) as $l) {
    if (!preg_match('/^ID (\d+) .* path (.+)$/', $l, $m)) continue;
    $p = preg_replace('#^<FS_TREE>/#', '', $m[2]);
    $ids[$p] = (int)$m[1];
    if ($p == '.snapshots') continue;
    if (strpos($p, '.snapshots/') === 0) $snaps[] = $p;
    // A subvolume shows how much data it holds (referenced) ...
    else $items[$p] = ['used' => $qg[$ids[$p]][0] ?? null, 'snaps' => [], 'mnt' => "$top/$p", 'ro' => isset($ro[$p])];
  }
  // Creation times (otime, printed in local time), else the folder's
  // change time. A received copy was created when it arrived, so taken is
  // when the snapshot it copies was taken (the time in an autosnap_ name):
  // snapshots are listed in that order.
  $otime = [];
  $tz = trim(must(['date', '+%z']));
  foreach (explode("\n", must(['btrfs', 'subvolume', 'list', '-s', $top])) as $l)
    if (preg_match('/ otime (\S+ \S+) path (.+)$/', $l, $m)) $otime[preg_replace('#^<FS_TREE>/#', '', $m[2])] = strtotime("$m[1] $tz");
  // .snapshots/<rel>/<name> belongs to <rel>;
  // .snapshots/.root/<name> is the top level.
  foreach ($snaps as $s) {
    $rel = dirname(substr($s, strlen('.snapshots/')));
    if ($rel == '.root') $rel = '';
    if ($rel == '.') continue;  // a subvolume right in .snapshots: not ours
    $name = basename($s);
    // A copy being received (or one that never finished:
    // scripts/clean-incomplete takes those away) has a marker beside it,
    // .<name>.receiving; it shows once done.
    if (file_exists("$top/".dirname($s)."/.$name.receiving")) { $items['']['receiving'] = ($items['']['receiving'] ?? 0) + 1; continue; }
    // No subvolume of that name here: snapshots received from another pool.
    if (!isset($items[$rel])) $items[$rel] = ['used' => null, 'snaps' => [], 'mnt' => null, 'ro' => false, 'orphan' => true, 'recv' => true];
    // ... and a snapshot what deleting it would free (exclusive), like zfs.
    $created = $otime[$s] ?? (int)@filectime("$top/$s");
    $items[$rel]['snaps'][$name] = ['used' => $qg[$ids[$s] ?? 0][1] ?? null, 'ro' => isset($ro[$s]), 'created' => $created, 'taken' => autosnap_parse($name)[0] ?? $created, 'path' => "$top/$s"];
  }
  foreach ($items as &$it) uasort($it['snaps'], fn($a, $b) => $a['taken'] <=> $b['taken']);
  unset($it);
  // Received copies are tagged with where they came from, as zfs ones are
  // (snapshot-browser:from): <pool>/<rel>, or <server>:<pool>/<rel> from a
  // paired server.
  foreach ($items as $rel => &$it)
    if (!empty($it['orphan']) && ($f = trim((string)@file_get_contents("$top/.snapshots/$rel/.snapshot-browser-from"))) !== '') $it['from'] = $f;
  unset($it);
  // A subvolume made from one of its own snapshots (Restore, Rollback)
  // gets at => that snapshot: going to a newer one is a fast forward.
  $uuid = $parent = [];
  foreach (explode("\n", must(['btrfs', 'subvolume', 'list', '-u', '-q', $top])) as $l)
    if (preg_match('/ parent_uuid (\S+)\s+uuid (\S+) path (.+)$/', $l, $m)) {
      $p = preg_replace('#^<FS_TREE>/#', '', $m[3]);
      $uuid[$p] = $m[2]; $parent[$p] = $m[1];
    }
  foreach ($items as $rel => &$it) {
    if (empty($it['mnt']) || $rel === '' || ($parent[$rel] ?? '-') == '-') continue;
    foreach ($it['snaps'] as $n => $sn) if (($uuid[substr($sn['path'], strlen($top) + 1)] ?? '') == $parent[$rel]) $it['at'] = $n;
  }
  unset($it);
  return $items;
}

// shares marks replicated snapshots. A snapshot that another pool of the
// same kind holds too (zfs: same guid; btrfs: a fully received copy of it
// under the same .snapshots/<rel>) gets peers => [pools], btrfs also its
// name there (as => [pool => name]: the same, except replicate_ copies
// older versions made),
// and recv => true on the side that received it. For each peer, the newest shared snapshot is the
// replication base (base => [pools]): scripts/replicate sends changes from
// it, picking it the same way.
// Paired servers are not looked at here: remote_shares (remote.php) asks them.
// remote_target: [server, its pool] for a remote:<server>:<pool> target, else null.
function remote_target($t) { return preg_match('/^remote:([^:]+):([^:]+)$/', (string)$t, $m) ? [$m[1], $m[2]] : null; }
function remote_name_ok($n) { return (bool)preg_match('/^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$/', $n); }

// btrfs_ids: every subvolume on $top by path => [uuid, received_uuid ('-' when none)].
function btrfs_ids($top) {
  $res = [];
  foreach (explode("\n", run(['btrfs', 'subvolume', 'list', '-u', '-R', $top])[1]) as $l)
    if (preg_match('/ received_uuid (\S+)\s+uuid (\S+)\s.*path (.+)$/', $l, $m)) $res[preg_replace('#^<FS_TREE>/#', '', $m[3])] = [$m[2], $m[1]];
  return $res;
}

function shares(&$items, $pools, $pool, $fs, $top) {
  // Which side received: btrfs records a received_uuid on a received
  // snapshot; replicate tags a received zfs dataset with
  // snapshot-browser:from, and older ones are read-only and unmounted.
  $recv = [];
  if ($fs == 'btrfs') {
    [$rc, $out] = run(['btrfs', 'subvolume', 'list', '-R', $top]);
    foreach ($rc == 0 ? explode("\n", $out) : [] as $l)
      if (preg_match('/ received_uuid (\S+) .*path (.+)$/', $l, $m) && $m[1] != '-') $recv[preg_replace('#^<FS_TREE>/#', '', $m[2])] = true;
  }
  foreach ($items as $rel => &$it) {
    if ($rel === '' || !$it['snaps']) continue;
    $r = $fs == 'zfs' ? !empty($it['recv']) : null;
    foreach ($it['snaps'] as $n => &$sn) $sn['recv'] = $r ?? isset($recv[".snapshots/$rel/$n"]);
    unset($sn);
  }
  unset($it);
  // btrfs: a copy counts only once fully received (btrfs sets its
  // received_uuid at the very end), and only if it is a copy of this very
  // snapshot, whatever its name: sent from here, its received_uuid is our
  // uuid; received here, ours is its uuid.
  $mine = $fs == 'btrfs' ? btrfs_ids($top) : [];  // path => [uuid, received_uuid]
  foreach ($pools as $q => $p) {
    if ($q == $pool || $p['fs'] != $fs) continue;
    $other = [];  // rel => set of zfs guids, or btrfs uuids and received uuids, on pool $q
    if ($fs == 'btrfs')
      foreach (btrfs_ids("/mnt/$q") as $path => [$u, $ru]) {
        if (strpos($path, '.snapshots/') !== 0) continue;
        $rel = dirname(substr($path, strlen('.snapshots/')));
        $other[$rel]['u'][$u] = basename($path);
        if ($ru != '-') $other[$rel]['r'][$ru] = basename($path);
      }
    if ($fs == 'zfs') {
      [$rc, $out] = run(['zfs', 'list', '-H', '-p', '-o', 'name,guid', '-t', 'snapshot', '-r', $p['z']]);
      if ($rc != 0) continue;
      foreach (explode("\n", trim($out)) as $l) {
        if (!preg_match('/^([^@\t]+)@[^\t]+\t(\d+)$/', $l, $m)) continue;
        $rel = $m[1] == $p['z'] ? '' : substr($m[1], strlen($p['z']) + 1);
        $other[$rel][$m[2]] = 1;
      }
    }
    foreach ($items as $rel => &$it) {
      if ($rel === '' || !$it['snaps']) continue;
      $base = null;
      foreach ($it['snaps'] as $n => &$sn) {  // oldest first: the last match is the base
        if ($fs == 'zfs') $as = isset($other[$rel][$sn['guid'] ?? '']) ? $n : null;
        else {
          $a = $mine[".snapshots/$rel/$n"] ?? null;
          $as = $a ? ($other[$rel]['r'][$a[0]] ?? ($a[1] != '-' ? $other[$rel]['u'][$a[1]] ?? null : null)) : null;
        }
        if ($as !== null) { $sn['peers'][] = $q; $sn['as'][$q] = $as; $base = $n; }
      }
      unset($sn);
      if ($base !== null) $it['snaps'][$base]['base'][] = $q;
    }
    unset($it);
  }
  // Copies received from a paired server (tagged <server>:<pool>/<rel>):
  // the newest is what its next send builds on, and remote-serve never
  // prunes it, so it is the base here too.
  foreach ($items as &$it) {
    $f = (string)($it['from'] ?? '');
    if (empty($it['recv']) || !$it['snaps'] || strpos($f, ':') === false) continue;
    $n = array_key_last($it['snaps']);
    $it['snaps'][$n]['base'][] = explode(':', $f, 2)[0];
  }
  unset($it);
}

// away finds snapshots of this pool's subvolumes/datasets on other pools
// (replicated copies, mostly), so Restore, History and Roll back can use
// them too: rel => ["<snapshot>@<pool>" => [name, pool, created, path
// (btrfs) or ds (zfs)]], oldest first. zfs: a dataset tagged with this
// pool (snapshot-browser:from). btrfs: every snapshot in another pool's
// .snapshots/<rel> when <rel> is a subvolume here, and received ones even
// when it is not (to restore a deleted one). Names this pool also has are
// listed too, so a restore can still read the other pool's copy.
function away($items, $pools, $pool, $fs) {
  $res = [];
  $when = fn($n, $p) => autosnap_parse($n)[0] ?? (int)@filectime($p);
  foreach ($pools as $q => $p) {
    if ($q == $pool || $p['fs'] != $fs) continue;
    $found = [];  // rel => [name => entry]
    if ($fs == 'btrfs') {
      $qt = "/mnt/$q";
      [$rc, $out] = run(['btrfs', 'subvolume', 'list', '-r', '-R', $qt]);
      foreach ($rc == 0 ? explode("\n", $out) : [] as $l) {
        if (!preg_match('# received_uuid (\S+) .*path (?:<FS_TREE>/)?\.snapshots/(.+)/([^/]+)$#', $l, $m)) continue;
        $rel = $m[2] == '.root' ? '' : $m[2];
        if ($m[1] == '-' && ($rel === '' || empty($items[$rel]['mnt']))) continue;
        $path = "$qt/.snapshots/$m[2]/$m[3]";
        $found[$rel][$m[3]] = ['path' => $path, 'created' => $when($m[3], $path)];
      }
    } else {
      [$rc, $out] = run(['zfs', 'get', '-H', '-o', 'name,value', '-s', 'local,received', '-r', 'snapshot-browser:from', $p['z']]);
      foreach ($rc == 0 ? explode("\n", trim($out)) : [] as $l) {
        [$ds, $from] = explode("\t", $l) + ['', ''];
        if (strpos($from, "$pool/") !== 0 || strpos($ds, '@') !== false) continue;
        $rel = substr($from, strlen("$pool/"));
        [$rc2, $o2] = run(['zfs', 'list', '-H', '-p', '-o', 'name,creation', '-t', 'snapshot', '-d', '1', $ds]);
        foreach ($rc2 == 0 ? explode("\n", trim($o2)) : [] as $l2) {
          if (!preg_match('/^[^@\t]+@([^\t]+)\t(\d+)$/', $l2, $m)) continue;
          $found[$rel][$m[1]] = ['ds' => $ds, 'created' => (int)$m[2]];
        }
      }
    }
    foreach ($found as $rel => $list)
      foreach ($list as $n => $e) $res[$rel]["$n@$q"] = $e + ['name' => $n, 'pool' => $q];
  }
  foreach ($res as &$l) uasort($l, fn($a, $b) => $a['created'] <=> $b['created']);
  return $res;
}
// snapkeys: every snapshot of $rel to restore from, newest first: this
// pool's, then copies on other pools (btrfs: zfs copies aren't mounted).
function snapkeys($items, $rel, $fs) {
  // By when each was taken: a received copy is created when it arrives.
  $all = array_map(fn($sn) => $sn['taken'], $items[$rel]['snaps']);
  if ($fs == 'btrfs') $all += array_map(fn($a) => $a['created'], $items[$rel]['away'] ?? []);
  arsort($all);
  return array_map('strval', array_keys($all));
}
// pipe runs "a | b"; returns [exit code, stderr].
function pipe(array $a, array $b) {
  $q = fn($v) => implode(' ', array_map('escapeshellarg', $v));
  [$rc, , $err] = run(['bash', '-c', 'set -o pipefail; '.$q($a).' | '.$q($b)]);
  return [$rc, trim($err)];
}
// pull receives a btrfs copy from another pool into this pool's
// .snapshots/<rel>, as changes since a snapshot both pools have when
// there is one, and returns its name here. It is then a snapshot like
// the others (and a base for the next replication), under its own name,
// as btrfs receives it (a received copy can't be moved to another folder,
// nor take another name here).
function pull($items, $pools, $pool, $fs, $top, $rel, $aw) {
  shares($items, $pools, $pool, $fs, $top);
  $dir = snapdir($top, $rel);
  $n = $aw['name'];
  $parent = null;
  $gap = null;
  foreach ($items[$rel]['snaps'] as $s => $sn) {
    $there = $sn['as'][$aw['pool']] ?? null;
    if ($there === null) continue;
    // This pool already has this very snapshot, under another name.
    if ($there === $n) { out("Using $dir/$s, this pool's copy of $n\n"); return $s; }
    // When each was taken, as the other pool dates them: copies here were
    // created when they arrived, so a batch of them would look equally close.
    $d = abs(($items[$rel]['away']["$there@{$aw['pool']}"]['created'] ?? $sn['taken']) - $aw['created']);
    if ($gap === null || $d < $gap) { $gap = $d; $parent = dirname($aw['path'])."/$there"; }
  }
  if (file_exists("$dir/$n")) fail("This pool already has a different snapshot named $n");
  out("Receiving $n from {$aw['pool']}".($parent ? ' (changes since '.basename($parent).')' : ' (full copy)')."...\n");
  // Marked while it is received: scripts/clean-incomplete takes away a
  // marked copy that never finished. The receive lock, held shared, keeps
  // that cleanup off it meanwhile.
  $lock = fopen('/var/run/snapshot-browser-recv.lock', 'c');
  if ($lock) flock($lock, LOCK_SH);
  $mark = "$dir/.$n.receiving";
  if (@file_put_contents($mark, '') === false) fail("Cannot mark $dir/$n as receiving");
  [$rc, $err] = pipe(array_merge(['btrfs', 'send', '-q'], $parent ? ['-p', $parent] : [], [$aw['path']]), ['btrfs', 'receive', $dir]);
  if ($rc != 0) {
    if (file_exists("$dir/$n")) run(['btrfs', 'subvolume', 'delete', "$dir/$n"]);
    @unlink($mark);
    fail("Could not receive $n from {$aw['pool']}: $err");
  }
  @unlink($mark);
  out("Received $dir/$n\n");
  return $n;
}
// qgroups maps subvolume id => [referenced, exclusive] bytes from
// `btrfs qgroup show`; empty when quotas are off. This only reads the
// accounting: snapshot-browser never sets a qgroup limit.
function qgroups($top) {
  [$rc, $out] = run(['btrfs', 'qgroup', 'show', '--raw', $top]);
  return $rc == 0 ? parse_qgroups($out) : [];
}
function parse_qgroups($out) {
  $res = [];
  foreach (explode("\n", $out) as $l)
    if (preg_match('#^\s*0/(\d+)\s+(\d+)\s+(\d+)#', $l, $m)) $res[(int)$m[1]] = [(int)$m[2], (int)$m[3]];
  return $res;
}
// quota_state is 'off', 'on', or 'counting' while btrfs rescans after quotas
// are turned on (sizes are incomplete until it finishes).
function quota_state($top) {
  [$rc] = run(['btrfs', 'qgroup', 'show', $top]);
  if ($rc != 0) return 'off';
  [$rc, $out] = run(['btrfs', 'quota', 'rescan', '-s', $top]);
  return $rc == 0 && stripos($out, 'rescan operation running') !== false ? 'counting' : 'on';
}

// container finds the deepest subvolume/dataset holding $path: [rel, path inside it].
function container($items, $path) {
  $best = null;
  foreach ($items as $rel => $it) {
    $m = $it['mnt'];
    if (!$m || ($path != $m && strpos($path, "$m/") !== 0)) continue;
    if ($best === null || strlen($m) > strlen($items[$best]['mnt'])) $best = $rel;
  }
  return $best === null ? null : [$best, substr($path, strlen($items[$best]['mnt']))];
}
// snappath is where $inner lives inside snapshot $snap of $rel.
// $snap may be a copy on another pool (a key of away()); null if unknown.
function snappath($items, $rel, $snap, $inner) {
  $p = $items[$rel]['snaps'][$snap]['path'] ?? $items[$rel]['away'][$snap]['path'] ?? null;
  if ($p === null || $inner === '') return $p;
  // A folder in the snapshot can be a symlink to somewhere else: the folder
  // holding the item must really be inside the snapshot. The item itself is
  // left unresolved, so a symlink is still restored as a symlink.
  $root = realpath($p);
  $dir = realpath(dirname($p.$inner));
  if ($root === false || $dir === false) return null;
  return $dir === $root || strpos($dir, rtrim($root, '/').'/') === 0 ? $p.$inner : null;
}
// A path on this pool, outside snapshot folders. It (and folders above
// it) may be gone: the nearest existing folder is resolved, the rest kept.
function livepath($top, $p) {
  if ($p === '' || strpos($p, "\0") !== false) return false;
  $rest = [];
  for ($cur = $p; ($r = realpath($cur)) === false; $cur = dirname($cur)) {
    $b = basename($cur);
    if ($b === '' || $b == '.' || $b == '..' || $cur == dirname($cur)) return false;
    array_unshift($rest, $b);
  }
  if ($rest) $r = rtrim($r, '/').'/'.implode('/', $rest);
  if ($r === false || ($r != $top && strpos($r, "$top/") !== 0)) return false;
  if (preg_match('#/\.zfs(/|$)#', $r) || preg_match('#^'.preg_quote($top, '#').'/\.snapshots(/|$)#', $r)) return false;
  return $r;
}
function info($p) {
  $st = @lstat($p);
  if (!$st) return null;
  $dir = is_dir($p) && !is_link($p);
  return ['type' => $dir ? 'd' : 'f', 'size' => $dir ? null : $st['size'], 'mtime' => $st['mtime']];
}

// child_kinds checks the folders directly inside $dir: a btrfs subvolume
// root is inode 256, a zfs dataset is a mountpoint (another device). This
// marks them even where the drive itself isn't recognized.
function child_kinds($dir) {
  $d = realpath($dir);
  if ($d === false || !is_dir($d) || !preg_match('#^/mnt/#', $d) || preg_match('#^/mnt/user0?(/|$)#', $d)) return [];
  [$rc, $type] = run(['stat', '-f', '-c', '%T', $d]);
  $type = trim($type);
  if ($rc != 0 || !in_array($type, ['btrfs', 'zfs'])) return [];
  $dev = @stat($d)['dev'];
  $res = [];
  foreach (scandir($d) ?: [] as $e) {
    if ($e == '.' || $e == '..' || $e == '.zfs' || is_link("$d/$e") || !is_dir("$d/$e")) continue;
    $st = @stat("$d/$e");
    if (!$st) continue;
    if ($type == 'btrfs' && $st['ino'] == 256) $res["$d/$e"] = 'subvolume';
    if ($type == 'zfs' && $st['dev'] != $dev) $res["$d/$e"] = 'dataset';
  }
  return $res;
}

// Settings, kept on the flash drive: which subvolumes/datasets the pool
// tables leave out. Docker's image layers (64 hex digits, maybe -init;
// btrfs and zfs storage drivers make one per layer) are hidden by default.
const SETTINGS = '/boot/config/plugins/snapshot-browser/settings.json';
function settings() {
  $s = @json_decode(@file_get_contents(SETTINGS), true);
  return ['hide_docker' => (bool)($s['hide_docker'] ?? true), 'hide' => array_values(array_filter(array_map('strval', (array)($s['hide'] ?? [])), 'strlen')),
    'destructive' => (bool)($s['destructive'] ?? false)];
}
function save_settings($set) {
  @mkdir(dirname(SETTINGS), 0755, true);
  return @file_put_contents(SETTINGS, json_encode($set, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES)."\n") !== false;
}
// zprop reads one property of $ds: [value, source].
function zprop($ds, $p) {
  [$rc, $out] = run(['zfs', 'get', '-H', '-p', '-o', 'value,source', $p, $ds]);
  return $rc == 0 ? explode("\t", trim($out)) + ['', ''] : ['', ''];
}
// zfs holds are told apart by their tag. manual: put on by the Hold action
// (older versions left out the :manual). snapshot-browser:<server>/<pool>:
// put by scripts/replicate-remote on the autosnap last sent there, until the
// next one is sent, so it is still here to build on however long that server
// is off. Any other tag is someone else's.
const HOLD_TAG = 'snapshot-browser:manual';
// sent_holds: the servers' pools (<server>/<pool>) among the hold tags $tags.
function sent_holds($tags) {
  return array_values(array_filter(array_map(fn($t) => preg_match('#^snapshot-browser:([^/]+/.+)$#', $t, $m) ? $m[1] : null, $tags ?? [])));
}
// release_sent releases those holds on the snapshots of $ds and all in it:
// every one, or only $server's.
function release_sent($ds, $server = null) {
  [, $out] = run(['zfs', 'list', '-H', '-p', '-o', 'userrefs,name', '-t', 'snapshot', '-r', $ds]);
  $held = [];
  foreach (explode("\n", trim($out)) as $l) if ((int)$l > 0) $held[] = explode("\t", $l, 2)[1];
  if (!$held) return;
  foreach (explode("\n", trim(run(array_merge(['zfs', 'holds', '-H'], $held))[1])) as $l) {
    [$n, $tag] = explode("\t", $l) + ['', ''];
    if (($to = sent_holds([$tag])) && ($server === null || strpos($to[0], "$server/") === 0)) run(['zfs', 'release', $tag, $n]);
  }
}
// held_why: why a held snapshot can't be deleted, for the user.
function held_why($tags) {
  $to = sent_holds($tags);
  return $to ? 'held as the last one sent to '.implode(', ', $to).': release that first' : 'held: release it first';
}
// docker_dir is Docker's folder (directory mode) relative to pool $pool,
// from Unraid's Docker settings: everything under it is image layers
// (docker/btrfs/subvolumes/*, zfs datasets, ...). A /mnt/user/<share>
// path counts for any pool, since the share may live on any of them.
function docker_dir($pool) {
  $cfg = @parse_ini_file('/boot/config/docker.cfg');
  $d = rtrim($cfg['DOCKER_IMAGE_FILE'] ?? '', '/');
  if ($d === '' || preg_match('/\.img$/', $d)) return null;
  if (preg_match('#^/mnt/(user0?|rootshare)/(.+)$#', $d, $m)) return $m[2];
  return strpos($d, "/mnt/$pool/") === 0 ? substr($d, strlen("/mnt/$pool/")) : null;
}
// hidden says whether a pool table leaves out rel: * in a pattern matches
// anything, / included, and a pattern matches the whole name.
function hidden($rel, $set) {
  if ($rel === '' || $rel === '.snapshots') return false;
  if ($set['hide_docker']) {
    if (!empty($set['docker']) && strpos($rel, $set['docker'].'/') === 0) return true;
    if (preg_match('/(^|\/)[0-9a-f]{64}(-init)?$/', $rel)) return true;
  }
  foreach ($set['hide'] as $p) if (fnmatch($p, $rel)) return true;
  return false;
}


// ---- Scheduled snapshots (scripts/autosnap, run by cron every 15 min) ----
// Each schedule names a subvolume/dataset and how many snapshots of each
// period to keep. Only snapshots named autosnap_<stamp>_<period> are ever
// taken or pruned, the names sanoid uses too, so manual snapshots
// are never touched; received copies (replication) are left to their
// replication schedule, and a replication base is never pruned.
// Set while the array is stopping (event/stopping), cleared once started.
const STOPPING = '/var/run/snapshot-browser.stopping';
const SCHEDULES = '/boot/config/plugins/snapshot-browser/schedules.json';
const PERIODS = ['frequent', 'hourly', 'daily', 'weekly', 'monthly', 'yearly'];
// How often a replication schedule may run.
const EVERY = ['frequent', 'hourly', 'daily', 'weekly'];

// Default policies (autosnap_ keep counts), used until the user saves
// their own.
const POLICIES = [
  'default'  => ['frequent' => 0, 'hourly' => 24, 'daily' => 7,  'weekly' => 4, 'monthly' => 3,  'yearly' => 0],
  'frequent' => ['frequent' => 4, 'hourly' => 24, 'daily' => 7,  'weekly' => 0, 'monthly' => 0,  'yearly' => 0],
  'archive'  => ['frequent' => 0, 'hourly' => 0,  'daily' => 30, 'weekly' => 8, 'monthly' => 12, 'yearly' => 2],
];

function keep_counts($k) {
  $keep = [];
  foreach (PERIODS as $p) $keep[$p] = max(0, min(10000, (int)($k[$p] ?? 0)));
  return $keep;
}
function label($pool, $rel) { return $rel === '' ? $pool : "$pool/$rel"; }
// A replication schedule as stored: source pool/rel, target pool, how
// often, and what the target keeps:
// 'mirror' (the received copies of what the source still has) or a
// policy name (keep counts per period for the received autosnaps).
function repl_job($r) {
  $dst = (string)($r['dst'] ?? 'mirror');
  return ['pool' => (string)($r['pool'] ?? ''), 'rel' => trim((string)($r['rel'] ?? ''), '/'), 'target' => (string)($r['target'] ?? ''),
    'enabled' => !empty($r['enabled']), 'recursive' => !empty($r['recursive']),
    'every' => in_array($r['every'] ?? '', EVERY, true) ? $r['every'] : 'daily',
    'dst' => preg_match('/^[A-Za-z0-9_.-]{1,32}$/', $dst) ? $dst : 'mirror',
    'quiet' => !empty($r['quiet'])];
}
// schedules returns ['policies' => name => keep, 'jobs' => [...],
// 'repls' => [...]]. A job names a policy, or 'custom' with its own keep
// counts; each job's 'keep' is filled in with the counts that apply.
// quiet (skip the pool while its disks sleep) is the job's own; older
// saves kept it on the policy, which a job without its own still uses.
function schedules() {
  $s = @json_decode(@file_get_contents(SCHEDULES), true);
  $pol = []; $pq = [];
  foreach ((array)($s['policies'] ?? POLICIES) as $n => $k)
    if (is_array($k) && preg_match('/^[A-Za-z0-9_.-]{1,32}$/', (string)$n) && $n !== 'custom' && $n !== 'mirror') { $pol[(string)$n] = keep_counts($k); $pq[(string)$n] = !empty($k['quiet']); }
  $jobs = [];
  foreach ((array)($s['jobs'] ?? []) as $j) {
    if (!is_array($j)) continue;
    $policy = (string)($j['policy'] ?? 'custom');
    $own = keep_counts($j['keep'] ?? []);
    $jobs[] = ['pool' => (string)($j['pool'] ?? ''), 'rel' => (string)($j['rel'] ?? ''), 'enabled' => !empty($j['enabled']),
      'recursive' => !empty($j['recursive']), 'policy' => $policy, 'own' => $own,
      'keep' => $policy === 'custom' ? $own : keep_counts($pol[$policy] ?? []),
      'quiet' => array_key_exists('quiet', $j) ? !empty($j['quiet']) : $policy !== 'custom' && !empty($pq[$policy])];
  }
  $repls = [];
  foreach ((array)($s['repls'] ?? []) as $r) if (is_array($r)) $repls[] = repl_job($r);
  return ['policies' => $pol, 'jobs' => $jobs, 'repls' => $repls];
}
// schedule_of: the snapshot schedule $rel on $pool goes by, on or off: its
// own, else the closest recursive one above it (null when none). Only that
// one snapshots and prunes it.
function schedule_of($jobs, $pool, $rel) {
  $best = null;
  foreach ($jobs as $j) {
    if ($j['pool'] !== $pool) continue;
    if ($j['rel'] === $rel) return $j;
    if ($j['recursive'] && ($j['rel'] === '' || strpos($rel, $j['rel'].'/') === 0) && ($best === null || strlen($j['rel']) > strlen($best['rel']))) $best = $j;
  }
  return $best;
}
function save_schedules($policies, $jobs, $repls) {
  $pol = [];
  foreach ((array)$policies as $n => $k) {
    $n = (string)$n;
    if (!preg_match('/^[A-Za-z0-9_.-]{1,32}$/', $n) || $n === 'custom' || $n === 'mirror') throw new RuntimeException("Bad policy name: $n");
    $pol[$n] = keep_counts((array)$k);
  }
  $good = fn($pool, $rel) => preg_match('/^[A-Za-z0-9_.-]+(\/[A-Za-z0-9_.-]+)?$/', $pool) && ($rel === '' || valid_rel($rel));
  $out = []; $seen = [];
  foreach ((array)$jobs as $j) {
    $pool = (string)($j['pool'] ?? ''); $rel = trim((string)($j['rel'] ?? ''), '/');
    $label = label($pool, $rel);
    if (!$good($pool, $rel)) throw new RuntimeException("Bad schedule: $label");
    if (isset($seen["$pool\n$rel"])) throw new RuntimeException("$label has two schedules");
    $seen["$pool\n$rel"] = 1;
    $policy = (string)($j['policy'] ?? 'custom');
    if ($policy !== 'custom' && !isset($pol[$policy])) throw new RuntimeException("$label uses policy $policy, which does not exist");
    $o = ['pool' => $pool, 'rel' => $rel, 'enabled' => !empty($j['enabled']), 'recursive' => !empty($j['recursive']), 'quiet' => !empty($j['quiet']), 'policy' => $policy];
    if ($policy === 'custom') $o['keep'] = keep_counts((array)($j['keep'] ?? []));
    $out[] = $o;
  }
  $rout = []; $seen = [];
  foreach ((array)$repls as $r) {
    $r = repl_job((array)$r);
    $label = label($r['pool'], $r['rel']).' to '.$r['target'];
    // A target is another pool here, or remote:<server>:<its pool>.
    $remote = remote_target($r['target']);
    $tgood = $remote ? remote_name_ok($remote[0]) && $good($remote[1], '') : $good($r['target'], '') && $r['target'] !== $r['pool'];
    if ($r['rel'] === '' || !$good($r['pool'], $r['rel']) || !$tgood) throw new RuntimeException("Bad replication: $label");
    if (isset($seen[$label])) throw new RuntimeException("$label is there twice");
    if ($r['dst'] !== 'mirror' && !isset($pol[$r['dst']])) throw new RuntimeException("$label keeps policy {$r['dst']} on the target, which does not exist");
    $seen[$label] = 1;
    $rout[] = $r;
  }
  @mkdir(dirname(SCHEDULES), 0755, true);
  $tmp = SCHEDULES.'.tmp';
  if (@file_put_contents($tmp, json_encode(['policies' => $pol, 'jobs' => $out, 'repls' => $rout], JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES)."\n") === false || !@rename($tmp, SCHEDULES))
    throw new RuntimeException('Cannot save schedules');
}

// sleeping lists the spun-down disks under pool $id, read without waking
// them: Unraid's disks.ini for array and pool devices, hdparm -C for the
// rest (Unassigned Devices). Solid-state devices never count.
function sleeping($pools, $id) {
  $p = $pools[$id] ?? null;
  if (!$p) return [];
  if ($p['fs'] == 'zfs') [, $out] = run(['zpool', 'status', '-P', '-L', explode('/', $p['z'])[0]]);
  else [, $out] = run(['btrfs', 'filesystem', 'show', "/mnt/$id"]);
  preg_match_all($p['fs'] == 'zfs' ? '#\s(/dev/\S+)#' : '#\spath (/dev/\S+)#', $out, $m);
  $ini = @parse_ini_file('/var/local/emhttp/disks.ini', true) ?: [];
  $res = [];
  foreach (array_unique($m[1]) as $dev) {
    $n = basename($dev);  // sdb1, md1p1, nvme0n1p1 (also under /dev/mapper)
    if (preg_match('/^md(\d+)(p\d+)?$/', $n, $x)) $n = $ini["disk$x[1]"]['device'] ?? '';
    $n = preg_replace('/^(sd[a-z]+)\d*$/', '$1', $n);
    if (!preg_match('/^sd[a-z]+$/', $n) || trim((string)@file_get_contents("/sys/block/$n/queue/rotational")) === '0') continue;
    $down = null;
    foreach ($ini as $d) if (($d['device'] ?? '') === $n) $down = ($d['spundown'] ?? '0') === '1';
    if ($down === null) { [, $o] = run(['hdparm', '-C', "/dev/$n"]); $down = strpos($o, 'standby') !== false; }
    if ($down) $res[] = $n;
  }
  return $res;
}
// asleep_once remembers which schedules were skipped for sleeping disks,
// so the log says so once per sleep rather than every 15 minutes: true
// when $key was already noted. $on false forgets it.
function asleep_once($key, $on) {
  $f = '/var/run/snapshot-browser.asleep';
  $l = array_values(array_filter(explode("\n", (string)@file_get_contents($f)), 'strlen'));
  $had = in_array($key, $l, true);
  if ($on && !$had) $l[] = $key;
  if (!$on && $had) $l = array_values(array_diff($l, [$key]));
  if ($on != $had) @file_put_contents($f, implode("\n", $l));
  return $had;
}

// stamp_time reads the time in a snapshot name: YYYYMMDD-HHMMSS (what
// this plugin writes now), or the older YYYY-MM-DD_HH-MM-SS (colons too,
// as sanoid writes on zfs). null if it is neither.
const STAMP = '(\d{8}-\d{6}|\d{4}-\d\d-\d\d_\d\d[-:]\d\d[-:]\d\d)';
function stamp_time($s) {
  $d = preg_replace('/\D/', '', $s);
  $t = strtotime(substr($d, 0, 8).' '.substr($d, 8, 2).':'.substr($d, 10, 2).':'.substr($d, 12, 2));
  return $t === false ? null : $t;
}
// stamp is the time part of the names this plugin writes now.
function stamp() { return date('Ymd-His'); }
// autosnap_parse returns [time, period] for an autosnap name, or null.
// New ones are autosnap_YYYYMMDD-HHMMSS_<suffix> (SUFFIX: h, d...);
// older ones (and sanoid's, colons on zfs) spell the period
// out: autosnap_YYYY-MM-DD_HH-MM-SS_hourly. Both count the same.
const SUFFIX = ['frequent' => 'f', 'hourly' => 'h', 'daily' => 'd', 'weekly' => 'w', 'monthly' => 'm', 'yearly' => 'y'];
function autosnap_name($stamp, $period) { return "autosnap_{$stamp}_".SUFFIX[$period]; }
function autosnap_parse($name) {
  if (!preg_match('/^autosnap_'.STAMP.'_([a-z]+)$/', $name, $m)) return null;
  // freq: what test builds briefly wrote for frequent.
  $p = in_array($m[2], PERIODS, true) ? $m[2] : ($m[2] == 'freq' ? 'frequent' : array_search($m[2], SUFFIX, true));
  $t = stamp_time($m[1]);
  return $t === null || $p === false ? null : [$t, $p];
}
// period_start is the start of the period holding $t (weeks start Monday).
function period_start($p, $t) {
  $day = strtotime(date('Y-m-d 00:00:00', $t));
  switch ($p) {
  case 'frequent': return $day + intdiv($t - $day, 900) * 900;
  case 'hourly':   return strtotime(date('Y-m-d H:00:00', $t));
  case 'daily':    return $day;
  case 'weekly':   return strtotime('-'.((date('N', $t) + 6) % 7).' days', $day);
  case 'monthly':  return strtotime(date('Y-m-01 00:00:00', $t));
  default:         return strtotime(date('Y-01-01 00:00:00', $t));
  }
}
// autosnap_due lists the periods that need a snapshot now: kept (> 0)
// and none taken since the period started.
function autosnap_due($keep, $names, $now) {
  $have = [];
  foreach ($names as $n) if ($a = autosnap_parse($n)) $have[$a[1]][] = $a[0];
  $due = [];
  foreach (PERIODS as $p) {
    if ($keep[$p] <= 0) continue;
    $start = period_start($p, $now);
    if (!array_filter($have[$p] ?? [], fn($t) => $t >= $start)) $due[] = $p;
  }
  return $due;
}
// autosnap_expired lists the autosnaps past each period's keep count,
// oldest first, leaving out the names in $protect.
function autosnap_expired($keep, $names, $protect) {
  $by = [];
  foreach ($names as $n) if ($a = autosnap_parse($n)) $by[$a[1]][$n] = $a[0];
  $out = [];
  foreach (PERIODS as $p) {
    $of = $by[$p] ?? [];
    arsort($of);  // newest first
    $i = 0;
    foreach ($of as $n => $t) if ($i++ >= $keep[$p] && empty($protect[$n])) $out[$n] = $t;
  }
  asort($out);
  return array_keys($out);
}
