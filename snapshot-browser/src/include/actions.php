<?php
// Backend for the pool Subvolumes tab and the file browser additions.
// POST cmd=... plus pool=... (or a path, which picks the pool); replies JSON.
// Every target is checked against a fresh listing of the pool first.
header('Content-Type: application/json');

const REPLICATE = '/usr/local/emhttp/plugins/snapshot-browser/scripts/replicate';

// Restores and replicates run as Unraid tasks (scripts/snapshot-browser-task):
// output goes to the task window and the process lives outside the web request.
define('TASK', defined('SNAPSHOT_BROWSER_TASK'));
// task hands $args to an Unraid task (base64url JSON: no spaces, no '=').
function task($args) {
  reply(['task' => 'snapshot-browser-task '.rtrim(strtr(base64_encode(json_encode($args)), '+/', '-_'), '=')]);
}
function out($s) { publish('plugins', $s, 1, false); }
function reply($data) {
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
// must runs argv or fails; $stream sends its output to the task window.
function must(array $argv, $stream = false) {
  if (TASK && $stream) {
    // Stream combined output into the task window.
    $p = proc_open($argv, [1 => ['pipe', 'w'], 2 => ['redirect', 1]], $pipes);
    if (!is_resource($p)) fail('cannot run '.$argv[0]);
    // Send whole lines; a progress update (rsync starts it with \r) is sent
    // ending in \r, which the task window redraws in place.
    $buf = '';
    while (($c = fread($pipes[1], 8192)) !== false && $c !== '') {
      $buf .= $c;
      while (preg_match('/^([^\r\n]*)([\r\n])/', $buf, $m)) {
        $buf = substr($buf, strlen($m[0]));
        if ($m[1] !== '') out($m[1].$m[2]);
      }
    }
    if ($buf !== '') out("$buf\n");
    fclose($pipes[1]);
    if (proc_close($p) != 0) fail($argv[0].' failed');
    return '';
  }
  [$rc, $out, $err] = run($argv);
  if ($rc != 0) fail(trim($err ?: $out) ?: implode(' ', $argv).' failed');
  return $out;
}

// pools returns mounted btrfs/zfs filesystems as id => [fs, zfs root dataset],
// found the way snapmgr does: from /proc/mounts, not Unraid's pool list, so
// pools, array disks and Unassigned Devices drives all count. The id is the
// mountpoint under /mnt ("cache", "disk2", "disks/recon"). btrfs counts only
// where its top level (subvolid=5) is mounted; zfs only a pool's root dataset.
function pools() {
  $res = [];
  foreach (@file('/proc/mounts') ?: [] as $l) {
    [$src, $mnt, $type, $opts] = explode(' ', $l) + ['', '', '', ''];
    $mnt = preg_replace_callback('/\\\\([0-7]{3})/', fn($m) => chr(octdec($m[1])), $mnt);
    if (!preg_match('#^/mnt/(.+)$#', $mnt, $m) || isset($res[$m[1]])) continue;
    if ($type == 'zfs' && strpos($src, '/') === false) $res[$m[1]] = ['fs' => 'zfs', 'z' => $src];
    elseif ($type == 'btrfs' && preg_match('/(^|,)subvolid=5(,|$)/', $opts)) $res[$m[1]] = ['fs' => 'btrfs', 'z' => null];
  }
  return $res;
}
// pool_of finds the filesystem id holding an absolute path (deepest mount wins).
function pool_of($pools, $path) {
  $best = '';
  foreach ($pools as $id => $_)
    if (($path == "/mnt/$id" || strpos($path, "/mnt/$id/") === 0) && strlen($id) > strlen($best)) $best = $id;
  return $best;
}

// store returns the btrfs snapshot folder at the top level, creating it
// as a subvolume (like snapmgr) so snapshots of the top level skip it.
function store($top) {
  if (!is_dir("$top/.snapshots")) must(['btrfs', 'subvolume', 'create', "$top/.snapshots"]);
  return "$top/.snapshots";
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
    $st = @stat($src);
    if ($st) { chmod($dir, $st['mode'] & 07777); chown($dir, $st['uid']); chgrp($dir, $st['gid']); }
  }
  return $dir;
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
function listing($top, $z, $fs) {
  $items = [];
  if ($fs == 'zfs') {
    foreach (explode("\n", trim(must(['zfs', 'list', '-H', '-p', '-o', 'name,used,mountpoint,readonly,mounted,snapshot-browser:from', '-t', 'filesystem', '-r', $z]))) as $l) {
      if ($l === '') continue;
      [$n, $used, $mnt, $ro, $mounted, $from] = explode("\t", $l) + ['', '', '', '', '', '-'];
      $rel = $n == $z ? '' : substr($n, strlen($z) + 1);
      // A received dataset is often not mounted (replicate uses recv -u):
      // it and its snapshots are listed, with nothing to browse.
      $items[$rel] = ['used' => (int)$used, 'snaps' => [], 'mnt' => $mnt[0] == '/' && $mounted == 'yes' ? $mnt : null, 'ro' => $ro == 'on', 'from' => $from, 'mp' => $mnt[0] == '/' ? $mnt : null];
      // Received by replicate: tagged with its source, or (older copies)
      // read-only and not mounted. The tab shows it as a ghost to restore.
      if ($rel !== '' && ($from != '-' || ($ro == 'on' && $mounted != 'yes'))) $items[$rel]['recv'] = true;
    }
    foreach (explode("\n", trim(must(['zfs', 'list', '-H', '-p', '-o', 'name,used,creation,guid', '-s', 'createtxg', '-t', 'snapshot', '-r', $z]))) as $l) {
      if ($l === '') continue;
      [$n, $used, $created, $guid] = explode("\t", $l) + ['', '', '', ''];
      [$ds, $snap] = explode('@', $n, 2);
      $rel = $ds == $z ? '' : substr($ds, strlen($z) + 1);
      // zfs snapshots are always read-only.
      if (isset($items[$rel])) $items[$rel]['snaps'][$snap] = ['used' => (int)$used, 'created' => (int)$created, 'ro' => true, 'guid' => $guid,
        'path' => $items[$rel]['mnt'] ? $items[$rel]['mnt']."/.zfs/snapshot/$snap" : null];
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
  $qg = qgroups($top);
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
  // Creation times (otime, printed in local time); -s lists only real
  // snapshots, so received ones fall back to the folder's change time.
  $otime = [];
  $tz = trim(must(['date', '+%z']));
  foreach (explode("\n", must(['btrfs', 'subvolume', 'list', '-s', $top])) as $l)
    if (preg_match('/ otime (\S+ \S+) path (.+)$/', $l, $m)) $otime[preg_replace('#^<FS_TREE>/#', '', $m[2])] = strtotime("$m[1] $tz");
  // .snapshots/<rel>/<name> belongs to <rel>, matching snapmgr's layout;
  // .snapshots/.root/<name> is the top level.
  foreach ($snaps as $s) {
    $rel = dirname(substr($s, strlen('.snapshots/')));
    if ($rel == '.root') $rel = '';
    $name = basename($s);
    // No subvolume of that name here: snapshots received from another pool.
    if (!isset($items[$rel])) $items[$rel] = ['used' => null, 'snaps' => [], 'mnt' => null, 'ro' => false, 'orphan' => true, 'recv' => true];
    // ... and a snapshot what deleting it would free (exclusive), like zfs.
    $items[$rel]['snaps'][$name] = ['used' => $qg[$ids[$s] ?? 0][1] ?? null, 'ro' => isset($ro[$s]), 'created' => $otime[$s] ?? (int)@filectime("$top/$s"), 'path' => "$top/$s"];
  }
  foreach ($items as &$it) uasort($it['snaps'], fn($a, $b) => $a['created'] <=> $b['created']);
  return $items;
}

// shares marks replicated snapshots. A snapshot that another pool of the
// same kind holds too (zfs: same guid; btrfs: same repl_* name under the
// same .snapshots/<rel>) gets peers => [pools], and recv => true on the
// side that received it. For each peer, the newest shared snapshot is the
// replication base (base => [pools]): scripts/replicate sends changes from
// it, picking it the same way.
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
  foreach ($pools as $q => $p) {
    if ($q == $pool || $p['fs'] != $fs) continue;
    $other = [];  // rel => set of zfs guids on pool $q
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
        $shared = $fs == 'zfs' ? isset($other[$rel][$sn['guid'] ?? ''])
          : strpos($n, 'repl_') === 0 && is_dir("/mnt/$q/.snapshots/$rel/$n");
        if ($shared) { $sn['peers'][] = $q; $base = $n; }
      }
      unset($sn);
      if ($base !== null) $it['snaps'][$base]['base'][] = $q;
    }
    unset($it);
  }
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
function snappath($items, $rel, $snap, $inner) {
  return $items[$rel]['snaps'][$snap]['path'].$inner;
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

$pools = pools();
$cmd = $_POST['cmd'] ?? '';
// The file browser sends only a path; the pool tab sends its pool.
$pool = $_POST['pool'] ?? pool_of($pools, $_POST['path'] ?? '');
$kinds = $cmd == 'marks' ? child_kinds($_POST['path'] ?? '') : [];
if ($cmd == 'marks' && !isset($pools[$pool])) reply(['pool' => '', 'marks' => (object)$kinds, 'snapped' => [], 'snaps' => (object)[], 'snapdirs' => (object)[], 'ro' => []]);
if (!isset($pools[$pool])) fail("$pool is not a btrfs or zfs pool");
['fs' => $fs, 'z' => $z] = $pools[$pool];
$top = "/mnt/$pool";

$items = listing($top, $z, $fs);

if ($cmd == 'history') {
  // Entries of a folder that are gone now but still in a snapshot.
  // Newest snapshots first, at most 50, so each name shows its latest copy.
  $live = livepath($top, $_POST['path'] ?? '');
  $gone = $live !== false && !file_exists($live);
  $c = $live !== false && (is_dir($live) || $gone) ? container($items, $live) : null;
  if (!$c) reply(['entries' => [], 'gone' => false]);
  [$crel, $inner] = $c;
  $seen = [];
  $entries = [];
  foreach (array_slice(array_reverse(array_keys($items[$crel]['snaps'])), 0, 50) as $s) {
    $sd = snappath($items, $crel, $s, $inner);
    if (!is_dir($sd)) continue;
    foreach (scandir($sd) ?: [] as $e) {
      if ($e == '.' || $e == '..' || isset($seen[$e])) continue;
      $seen[$e] = 1;
      if (file_exists("$live/$e") || is_link("$live/$e")) continue;
      $i = info("$sd/$e");
      if (!$i) continue;
      $entries[] = $i + ['name' => $e, 'snap' => $s, 'path' => "$sd/$e"];
    }
  }
  reply(['entries' => $entries, 'gone' => $gone]);
}

if (in_array($cmd, ['versions', 'download', 'restore'])) {
  $live = livepath($top, $_POST['path'] ?? '');
  if ($live === false) fail('Not a path on this pool');
  $c = container($items, $live);
  if (!$c) fail('Not inside a '.($fs == 'zfs' ? 'dataset' : 'subvolume'));
  [$crel, $inner] = $c;
  if ($inner === '') fail($fs == 'zfs' ? 'Use the Datasets tab for a whole dataset' : 'Use the Subvolumes tab for a whole subvolume');

  if ($cmd == 'versions') {
    $cur = info($live);
    $vers = [];
    foreach (array_reverse(array_keys($items[$crel]['snaps'])) as $s) {
      $sp = snappath($items, $crel, $s, $inner);
      $i = info($sp);
      if (!$i) continue;
      $i['snap'] = $s;
      $i['path'] = $sp;
      $i['created'] = $items[$crel]['snaps'][$s]['created'];
      $i['same'] = $cur && $i['type'] == $cur['type'] && $i['size'] === $cur['size'] && $i['mtime'] == $cur['mtime'];
      $vers[] = $i;
    }
    reply(['path' => $live, 'current' => $cur, 'versions' => $vers]);
  }

  $snap = $_POST['snap'] ?? '';
  if (!isset($items[$crel]['snaps'][$snap])) fail('Unknown snapshot');
  $src = snappath($items, $crel, $snap, $inner);
  $si = info($src);
  if (!$si) fail('Not in that snapshot');

  if ($cmd == 'download') {
    if ($si['type'] != 'f' || is_link($src)) fail('Only files can be downloaded');
    header('Content-Type: application/octet-stream');
    header('Content-Length: '.filesize($src));
    header('Content-Disposition: attachment; filename="'.str_replace('"', '', basename($live)).'"');
    readfile($src);
    exit;
  }

  // restore: mode=copy puts it next to the original; mode=replace overwrites
  // the original.
  $mode = $_POST['mode'] ?? '';
  $kind = $fs == 'zfs' ? 'dataset' : 'subvolume';
  if ($mode == 'copy') {
    $dest = "$live.restore_$snap";
    if (file_exists($dest)) fail(basename($dest).' already exists');
  } elseif ($mode == 'replace') {
    if ($si['type'] == 'd') {
      if (file_exists($live) && !is_dir($live)) fail('A file is in the way');
      foreach ($items as $it) if ($it['mnt'] && strpos($it['mnt'], "$live/") === 0) fail("This folder holds another $kind; restore inside it instead");
    } elseif (is_dir($live) && !is_link($live)) fail('A folder is in the way');
  } else fail('Bad mode');

  // Checks passed: the work runs as an Unraid task.
  if (!TASK) task(['cmd' => 'restore', 'pool' => $pool, 'path' => $live, 'snap' => $snap, 'mode' => $mode]);

  out(($mode == 'copy' ? 'Copying' : 'Restoring')." $src\n");
  // Recreate missing folders above it as they were in the snapshot.
  $mnt = $items[$crel]['mnt'];
  $miss = [];
  for ($d = dirname($live); !file_exists($d) && strpos($d, "$mnt/") === 0; $d = dirname($d)) array_unshift($miss, $d);
  foreach ($miss as $d) {
    if (!@mkdir($d)) fail("Cannot create $d");
    $st = @stat(snappath($items, $crel, $snap, substr($d, strlen($mnt))));
    if ($st) { chmod($d, $st['mode'] & 07777); chown($d, $st['uid']); chgrp($d, $st['gid']); }
    out("Created folder $d\n");
  }
  if ($mode == 'copy') {
    must(['cp', '-a', '--reflink=auto', $src, $dest], true);
    reply(['msg' => 'Restored as '.$dest]);
  }
  if ($si['type'] == 'd') {
    // Make the folder match the snapshot exactly.
    must(['rsync', '-aHAX', '--delete', '--info=progress2', '--no-inc-recursive', "$src/", "$live/"], true);
  } else {
    // Copy beside it, then swap in one step.
    $tmp = dirname($live).'/.'.basename($live).'.restoring';
    must(['cp', '-a', '--reflink=auto', $src, $tmp], true);
    if (!@rename($tmp, $live)) { @unlink($tmp); fail('Replace failed'); }
  }
  reply(['msg' => "Restored $live from $snap"]);
}

if ($cmd == 'marks') {
  // Full path => kind, for the file browser.
  $marks = [];
  if ($fs == 'btrfs' && is_dir("$top/.snapshots")) $marks["$top/.snapshots"] = 'store';
  // The pool root's own snapshots, where its .snapshots row leads (like zfs).
  $rootsnaps = $fs == 'btrfs' && is_dir("$top/.snapshots/.root") ? "$top/.snapshots/.root" : null;
  foreach ($items as $rel => $it) {
    if ($rel !== '' && $it['mnt']) $marks[$it['mnt']] = $fs == 'zfs' ? 'dataset' : 'subvolume';
    foreach ($it['snaps'] as $sn) if ($sn['path']) $marks[$sn['path']] = 'snapshot';
  }
  // Subvolumes/datasets with snapshots (where Restore and history apply),
  // with their snapshots, oldest first.
  $snaps = [];
  foreach ($items as $it) {
    if (!$it['snaps'] || !$it['mnt']) continue;
    foreach ($it['snaps'] as $n => $sn) if ($sn['path']) $snaps[$it['mnt']][] = ['name' => $n, 'path' => $sn['path'], 'used' => $sn['used'], 'created' => $sn['created']];
  }
  // Read-only datasets, subvolumes and snapshots get a lock in the browser.
  $ro = [];
  foreach ($items as $it) {
    if (!empty($it['ro']) && $it['mnt']) $ro[] = $it['mnt'];
    foreach ($it['snaps'] as $sn) if (!empty($sn['ro']) && $sn['path']) $ro[] = $sn['path'];
  }
  // Folder => where its snapshots live, for a gray .snapshots row in it:
  // every zfs dataset (the pool root too) has .zfs/snapshot; a btrfs
  // subvolume has .snapshots/<rel> once it has been snapshotted (the btrfs
  // pool root shows the real .snapshots already).
  $snapdirs = [];
  foreach ($items as $rel => $it) {
    if (!$it['mnt'] || !empty($it['store'])) continue;
    if ($fs == 'zfs') $snapdirs[$it['mnt']] = $it['mnt'].'/.zfs/snapshot';
    elseif ($rel !== '' && is_dir("$top/.snapshots/$rel")) $snapdirs[$it['mnt']] = "$top/.snapshots/$rel";
  }
  // Received subvolumes/datasets with nothing writable at their place,
  // shown as ghost rows with Restore: where it would be => details.
  shares($items, $pools, $pool, $fs, $top);
  $recv = [];
  foreach ($items as $rel => $it) {
    if (empty($it['recv']) || !$it['snaps']) continue;
    $at = $fs == 'zfs' ? ($it['mp'] ?? null) : "$top/$rel";
    if (!$at || $it['mnt']) continue;
    $from = [];
    $list = [];
    foreach ($it['snaps'] as $n => $sn) {
      foreach ($sn['peers'] ?? [] as $q) $from["$q/$rel"] = 1;
      $list[] = ['name' => $n, 'created' => $sn['created']];
    }
    $recv[$at] = ['rel' => $rel, 'from' => array_keys($from), 'snaps' => $list];
  }
  reply(['pool' => $pool, 'fs' => $fs, 'received' => (object)$recv, 'marks' => (object)($marks + $kinds), 'snapped' => array_keys($snaps), 'snaps' => (object)$snaps, 'snapdirs' => (object)$snapdirs, 'ro' => $ro, 'rootsnaps' => $rootsnaps]);
}
if ($cmd == 'list') {
  $targets = array_keys(array_filter($pools, fn($p, $n) => $p['fs'] == $fs && $n != $pool, ARRAY_FILTER_USE_BOTH));
  // btrfs .snapshots is a subvolume too; shown, but only to browse.
  $store = $fs == 'btrfs' && is_dir("$top/.snapshots") ? "$top/.snapshots" : null;
  $quota = $fs == 'btrfs' ? quota_state($top) : null;
  shares($items, $pools, $pool, $fs, $top);
  reply(['fs' => $fs, 'items' => $items, 'targets' => $targets, 'store' => $store, 'quota' => $quota]);
}

$rel = $_POST['rel'] ?? '';
$snap = $_POST['snap'] ?? '';
$new = trim($_POST['name'] ?? '');
// Names are relative to the pool; also take "/mnt/<pool>/x", "/<pool>/x" or "<pool>/x".
if (in_array($cmd, ['create', 'rename'])) {
  $new = trim($new, '/');
  foreach (["mnt/$pool/", "$pool/"] as $pre) if (strpos($new, $pre) === 0) { $new = substr($new, strlen($pre)); break; }
}
$ds = $rel === '' ? $z : "$z/$rel";                 // zfs dataset
$path = $rel === '' ? $top : "$top/$rel";            // btrfs path
// An orphan (btrfs snapshots with no subvolume here) only has snapshots.
$isItem = isset($items[$rel]) && empty($items[$rel]['orphan']);
$isSnap = isset($items[$rel]) && $snap !== '' && isset($items[$rel]['snaps'][$snap]);
// held says why a name is taken: a subvolume, or a .snapshots folder.
function held($items, $n) {
  if (!isset($items[$n])) return null;
  return empty($items[$n]['orphan']) ? "$n already exists" : ".snapshots/$n already exists";
}
// tidy drops an orphan's .snapshots folder (and empty ones above it)
// once its last snapshot is gone.
function tidy($top, $items, $rel) {
  if (empty($items[$rel]['orphan'])) return;
  for ($d = "$top/.snapshots/$rel"; $d != "$top/.snapshots" && is_dir($d) && @rmdir($d); $d = dirname($d));
}

switch ($cmd) {
case 'create':
  if (!valid_rel($new)) fail('Bad name');
  // A new subvolume may take an orphan's name: those snapshots become its own.
  if (isset($items[$new]) && empty($items[$new]['orphan'])) fail("$new already exists");
  if ($fs == 'zfs') must(['zfs', 'create', "$z/$new"]);
  else {
    if (file_exists("$top/$new")) fail("$top/$new already exists");
    if (!is_dir(dirname("$top/$new"))) fail('Parent folder does not exist');
    must(['btrfs', 'subvolume', 'create', "$top/$new"]);
  }
  break;

case 'rename':
  if (!$isItem || $rel === '') fail('Unknown item');
  if (!valid_rel($new)) fail('Bad name');
  if ($h = held($items, $new)) fail($h);
  if ($fs == 'zfs') must(['zfs', 'rename', $ds, "$z/$new"]);
  else {
    if (file_exists("$top/$new")) fail("$top/$new already exists");
    if (!@rename($path, "$top/$new")) fail('Rename failed');
    // Keep its snapshots with it.
    if (is_dir("$top/.snapshots/$rel")) {
      if (strpos($new, '/') !== false) snapdir($top, dirname($new));
      @rename("$top/.snapshots/$rel", "$top/.snapshots/$new");
    }
  }
  break;

case 'delete':
  if (!$isItem || $rel === '') fail('Unknown item');
  if ($items[$rel]['snaps']) fail('Delete its snapshots first');
  if ($fs == 'zfs') must(['zfs', 'destroy', $ds]);
  else {
    must(['btrfs', 'subvolume', 'delete', $path]);
    // Drop its now-empty folder in .snapshots (and empty ones above it).
    for ($d = "$top/.snapshots/$rel"; $d != "$top/.snapshots" && is_dir($d) && @rmdir($d); $d = dirname($d));
  }
  break;

case 'snapshot':
  if (!$isItem) fail('Unknown item');
  $name = $new !== '' ? $new : 'manual_'.date('Y-m-d_H-i-s');
  if (!valid_snap($name)) fail('Bad snapshot name');
  if (isset($items[$rel]['snaps'][$name])) fail("$name already exists");
  if ($fs == 'zfs') {
    $argv = ['zfs', 'snapshot'];
    if (!empty($_POST['recursive'])) $argv[] = '-r';
    $argv[] = "$ds@$name";
    must($argv);
  } else {
    // The top level goes in .snapshots/.root; its snapshot skips nested subvolumes.
    $dir = snapdir($top, $rel);
    $argv = ['btrfs', 'subvolume', 'snapshot'];
    if (!empty($_POST['readonly'])) $argv[] = '-r';
    array_push($argv, $path, "$dir/$name");
    must($argv);
  }
  break;

case 'snapshots':
  // Batch snapshot: rels is JSON [rel, ...], all with the same name and
  // options. Failures are reported and the rest still go.
  $rels = json_decode($_POST['rels'] ?? '', true);
  if (!is_array($rels) || !$rels) fail('Nothing selected');
  $name = $new !== '' ? $new : 'manual_'.date('Y-m-d_H-i-s');
  if (!valid_snap($name)) fail('Bad snapshot name');
  $failed = [];
  foreach ($rels as $r) {
    $r = (string)$r;
    $label = $r === '' ? $pool : $r;
    if (!isset($items[$r]) || !empty($items[$r]['orphan']) || ($fs == 'btrfs' && $r == '.snapshots')) { $failed[] = "$label: unknown item"; continue; }
    if (isset($items[$r]['snaps'][$name])) { $failed[] = "$label: $name already exists"; continue; }
    if ($fs == 'zfs') {
      $argv = ['zfs', 'snapshot'];
      if (!empty($_POST['recursive'])) $argv[] = '-r';
      $argv[] = ($r === '' ? $z : "$z/$r")."@$name";
    } else {
      $argv = ['btrfs', 'subvolume', 'snapshot'];
      if (!empty($_POST['readonly'])) $argv[] = '-r';
      array_push($argv, $r === '' ? $top : "$top/$r", snapdir($top, $r)."/$name");
    }
    [$rc, , $err] = run($argv);
    if ($rc != 0) $failed[] = "$label: ".trim($err);
  }
  reply(['ok' => true, 'failed' => $failed]);

case 'restorevol':
  // Make a writable copy of a received subvolume/dataset from one of its
  // snapshots, on this pool. The received snapshots are left alone, so
  // replication into them keeps working.
  if (empty($items[$rel]['recv'])) fail('Not a received '.($fs == 'zfs' ? 'dataset' : 'subvolume'));
  if (!$isSnap) fail('Unknown snapshot');
  if ($fs == 'zfs') {
    $new = trim($new, '/');
    if (!valid_rel($new)) fail('Bad name');
    if ($h = held($items, $new)) fail($h);
    must(['zfs', 'clone', '-p', '-o', 'readonly=off', '-o', 'canmount=on', "$ds@$snap", "$z/$new"]);
    reply(['msg' => "Created $z/$new from $snap"]);
  }
  if (file_exists($path)) fail("$path already exists");
  // Missing folders above it are made like snapdir does, from the snapshot's.
  $parts = explode('/', $rel);
  for ($i = 1, $d = $top; $i < count($parts); $i++) {
    $d .= '/'.$parts[$i - 1];
    if (!is_dir($d) && !@mkdir($d, 0755)) fail("Cannot create $d");
  }
  must(['btrfs', 'subvolume', 'snapshot', $items[$rel]['snaps'][$snap]['path'], $path]);
  reply(['msg' => "Created $path from $snap"]);

case 'quota':
  // Turns on space accounting only (no limits); btrfs then rescans the pool.
  if ($fs != 'btrfs') fail('Only btrfs pools use quotas for sizes');
  must(['btrfs', 'quota', 'enable', $top]);
  break;

case 'renamesnap':
  if (!$isSnap) fail('Unknown snapshot');
  if (!valid_snap($new)) fail('Bad snapshot name');
  if (isset($items[$rel]['snaps'][$new])) fail("$new already exists");
  if ($fs == 'zfs') must(['zfs', 'rename', "$ds@$snap", "$ds@$new"]);
  else {
    $old = $items[$rel]['snaps'][$snap]['path'];
    if (!@rename($old, dirname($old)."/$new")) fail('Rename failed');
  }
  break;

case 'deletesnap':
  if (!$isSnap) fail('Unknown snapshot');
  if ($fs == 'zfs') must(['zfs', 'destroy', "$ds@$snap"]);
  else {
    must(['btrfs', 'subvolume', 'delete', $items[$rel]['snaps'][$snap]['path']]);
    if (count($items[$rel]['snaps']) == 1) tidy($top, $items, $rel);
  }
  break;

case 'deletesnaps':
  // Batch delete: list is JSON [{rel, snap}, ...]. Each one is checked
  // against the listing; failures are reported and the rest still go.
  $list = json_decode($_POST['list'] ?? '', true);
  if (!is_array($list) || !$list) fail('Nothing selected');
  $failed = [];
  foreach ($list as $x) {
    $r = (string)($x['rel'] ?? ''); $s = (string)($x['snap'] ?? '');
    $label = ($r === '' ? $pool : $r)." @ $s";
    if (!isset($items[$r]['snaps'][$s])) { $failed[] = "$label: unknown snapshot"; continue; }
    $argv = $fs == 'zfs' ? ['zfs', 'destroy', ($r === '' ? $z : "$z/$r")."@$s"] : ['btrfs', 'subvolume', 'delete', $items[$r]['snaps'][$s]['path']];
    [$rc, , $err] = run($argv);
    if ($rc != 0) $failed[] = "$label: ".trim($err);
    else unset($items[$r]['snaps'][$s]);
  }
  foreach ($items as $r => $it) if (!$it['snaps']) tidy($top, $items, $r);
  reply(['ok' => true, 'failed' => $failed]);

case 'replicate':
  if (!$isItem || $rel === '') fail('Pick a dataset or subvolume, not the pool root');
  $target = $_POST['target'] ?? '';
  if (($pools[$target]['fs'] ?? '') != $fs || $target == $pool) fail("$target is not a $fs pool");
  // zfs works on dataset names, btrfs on paths under /mnt.
  $args = $fs == 'zfs' ? [$fs, $z, $rel, $pools[$target]['z']] : [$fs, $pool, $rel, $target];
  if (!TASK) task(['cmd' => 'replicate', 'pool' => $pool, 'rel' => $rel, 'target' => $target]);
  must(array_merge([REPLICATE], $args), true);
  reply(['msg' => "Replicated $rel to $target"]);

default:
  fail('Unknown command');
}
reply(['ok' => true]);
