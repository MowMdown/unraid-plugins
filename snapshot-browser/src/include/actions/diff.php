<?php
// Diff tab: what changed in a subvolume/dataset between two of its
// snapshots, or since one (to = '' is the live data). Only reads.
// Included by actions.php, which has checked the pool and listed it ($items).
$rel = (string)($_POST['rel'] ?? '');
$from = (string)($_POST['from'] ?? '');
$to = (string)($_POST['to'] ?? '');
if (!isset($items[$rel])) fail('No such '.($fs == 'zfs' ? 'dataset' : 'subvolume'));
$sn = $items[$rel]['snaps'];
$live = $items[$rel]['mnt'];
if (!isset($sn[$from]) || ($to !== '' && !isset($sn[$to]))) fail('Unknown snapshot');
if ($from === $to) fail('Pick two different snapshots');
$a = $sn[$from]['path'];
$b = $to === '' ? $live : $sn[$to]['path'];
if (!$a || !$b) fail('Not mounted, so its files cannot be compared');
if (file_exists(STOPPING)) fail('The array is stopping');

// Snapshots do not change: a pair is worked out once and kept in RAM.
$dir = '/var/run/snapshot-browser-diff';
$frozen = $to !== '' && $sn[$from]['ro'] && $sn[$to]['ro'];
$ids = array_map(fn($s) => [$sn[$s]['created'] ?? '', $sn[$s]['guid'] ?? ''], [$from, $to]);
$cache = "$dir/".md5(json_encode([$a, $b, $ids])).'.json';
if ($frozen && ($json = @file_get_contents($cache))) {
  echo $json;
  exit;
}

if ($fs == 'zfs') $ch = diff_zfs("$ds@$from", $to === '' ? $ds : "$ds@$to", $live, $a, $b);
elseif ($frozen) $ch = diff_btrfs($a, $b);
else $ch = diff_rsync($a, $b);

// Size and date from the newer side, or the older one for what is gone.
$list = [];
foreach ($ch as $p => $c) {
  $p = (string)$p;
  if ($p === '') continue;
  $i = info(($c[0] == 'D' ? $a : $b)."/$p");
  // Inside a renamed folder: its old path, to restore the older version.
  if ($c[0] == 'M' && ($was = origin($ch, $p)) !== $p) $c[1] = $was;
  $list[] = ['p' => $p, 's' => $c[0], 'o' => $c[1] ?? null, 't' => $i['type'] ?? 'f', 'z' => $i['size'] ?? null,
    'm' => $i['mtime'] ?? null];
}
// The page lists the first 20000.
$reply = ['a' => $a, 'b' => $b, 'live' => $live, 'total' => count($list), 'changes' => array_slice($list, 0, 20000)];
$json = json_encode($reply, JSON_INVALID_UTF8_SUBSTITUTE);
if ($frozen) {
  @mkdir($dir, 0700);
  // Moved into place whole, so another tab never reads half of it.
  $tmp = "$dir/".getmypid();
  if (@file_put_contents($tmp, $json) !== false) @rename($tmp, $cache);
  // The last 20 stay.
  $old = glob("$dir/*.json") ?: [];
  usort($old, fn($x, $y) => filemtime($y) <=> filemtime($x));
  foreach (array_slice($old, 20) as $f) @unlink($f);
}
echo $json;
exit;

// diff_run is run, for a command that stops when the array does.
function diff_run($argv) {
  $done = run([SCRIPTS.'/diff-run', ...$argv]);
  if (file_exists(STOPPING)) fail('Stopped: the array is stopping');
  return $done;
}

// Each returns path => [A|M|D|R, old path], paths inside the subvolume.

// merge puts what is gone ($del, by its old path) in with the rest ($ch, by
// its new one). A path in both was replaced: changed, unless it is the same.
function merge($ch, $del, $a, $b) {
  foreach ($del as $p => $_) {
    $p = (string)$p;
    if (!isset($ch[$p])) $ch[$p] = ['D'];
    elseif ($ch[$p][0] == 'A') {
      if (same("$a/$p", "$b/$p")) unset($ch[$p]); else $ch[$p] = ['M'];
    }
  }
  return $ch;
}
// same: type, mode, owner, size and date all match (a folder's size and date
// follow its entries, so those do not count).
function same($x, $y) {
  $x = @lstat($x); $y = @lstat($y);
  if (!$x || !$y) return false;
  $dir = ($x['mode'] & 0170000) == 0040000;
  foreach ($dir ? ['mode', 'uid', 'gid'] : ['mode', 'uid', 'gid', 'size', 'mtime'] as $k) if ($x[$k] != $y[$k]) return false;
  return true;
}
// origin gives the old path of $p: it, or a folder above it, may be new
// (null) or renamed.
function origin($ch, $p) {
  for ($x = $p, $rest = ''; $x !== ''; ) {
    if (($ch[$x][0] ?? '') == 'A') return null;
    if (($ch[$x][0] ?? '') == 'R') return $ch[$x][1].$rest;
    $i = strrpos($x, '/');
    $rest = '/'.substr($x, $i === false ? 0 : $i + 1).$rest;
    $x = $i === false ? '' : substr($x, 0, $i);
  }
  return $p;
}

// zfs diff -FH: "<M|+|-|R>\t<type>\t<path>[\t<new path>]", odd bytes as \0ooo.
function diff_zfs($from, $to, $mnt, $a, $b) {
  [$rc, $out, $err] = diff_run(['zfs', 'diff', '-FH', $from, $to]);
  if ($rc != 0) fail(trim($err) ?: 'zfs diff failed');
  $in = function($p) use ($mnt) {
    $p = preg_replace_callback('/\\\\([0-7]{4})/', fn($m) => chr(octdec($m[1])), $p);
    return ltrim(substr($p, strlen(rtrim($mnt, '/'))), '/');
  };
  $ch = $del = [];
  foreach (explode("\n", $out) as $l) {
    $f = explode("\t", $l);
    // A folder is "modified" when an entry in it came or went: left out.
    if (count($f) < 3 || ($f[0] == 'M' && $f[1] == '/')) continue;
    if ($f[0] == 'R') $ch[$in($f[3] ?? $f[2])] = ['R', $in($f[2])];
    elseif ($f[0] == '-') $del[$in($f[2])] = 1;
    else $ch[$in($f[2])] = [$f[0] == '+' ? 'A' : 'M'];
  }
  // zfs also lists files that were only touched (a chown to the same owner).
  foreach ($ch as $p => $c) if ($c[0] == 'M' && same("$a/".origin($ch, (string)$p), "$b/$p")) unset($ch[$p]);
  return merge($ch, $del, $a, $b);
}

// btrfs send --no-data lists the changes as commands without reading file
// contents. They run in order, and entries pass through temporary names,
// so $ch follows each one under the name it has at that point.
function diff_btrfs($a, $b) {
  // receive leaves at the end mark; cat takes the rest, or send breaks.
  $script = 'set -o pipefail
    btrfs send -q --no-data -p "$1" "$2" | { btrfs receive --dump; rc=$?; cat >/dev/null; exit $rc; }';
  [$rc, $out, $err] = diff_run(['bash', '-c', $script, '-', $a, $b]);
  if ($rc != 0) fail(trim($err) ?: 'btrfs send failed');
  $root = './'.basename($b);
  $in = fn($p) => strpos($p, "$root/") === 0 ? substr($p, strlen($root) + 1) : ($p === $root ? '' : $p);
  $ch = $del = [];
  for ($l = strtok($out, "\n"); $l !== false; $l = strtok("\n")) {
    if (strpos($l, 'utimes ') === 0) continue;
    $t = dump_words($l);
    if (count($t) < 2) continue;
    $p = $in($t[1]);
    switch ($t[0]) {
    case 'mkfile': case 'mkdir': case 'mknod': case 'mkfifo': case 'mksock': case 'symlink': case 'link':
      $ch[$p] = ['A'];
      break;
    case 'rename':
      $dest = null;
      foreach (array_slice($t, 2) as $w) if (strpos($w, 'dest=') === 0) $dest = $in(substr($w, 5));
      if ($dest === null) break;
      $old = origin($ch, $p);
      unset($ch[$p]);
      foreach ($ch as $k => $c) {
        if (strpos((string)$k, "$p/") !== 0) continue;
        unset($ch[$k]);
        $ch[$dest.substr($k, strlen($p))] = $c;
      }
      $ch[$dest] = $old === null ? ['A'] : ['R', $old];
      break;
    case 'unlink': case 'rmdir':
      $old = origin($ch, $p);
      unset($ch[$p]);
      if ($old !== null) $del[$old] = 1;
      break;
    case 'write': case 'update_extent': case 'clone': case 'truncate': case 'chmod': case 'chown': case 'fallocate':
      $ch[$p] ??= ['M'];
      break;
    }
  }
  // Moved away and back.
  foreach ($ch as $k => $c) if ($c[0] == 'R' && $c[1] === (string)$k) unset($ch[$k]);
  return merge($ch, $del, $a, $b);
}
// dump_words splits a line of btrfs receive --dump at its spaces; in a
// path they (and other odd bytes) are escaped with a backslash.
function dump_words($l) {
  preg_match_all('/(?:\\\\.|[^\s\\\\])+/s', $l, $m);
  $c = ['a' => "\x07", 'b' => "\x08", 'e' => "\x1b", 'f' => "\f", 'n' => "\n", 'r' => "\r", 't' => "\t", 'v' => "\v"];
  $char = fn($x) => strlen($x[1]) == 3 ? chr(octdec($x[1])) : ($c[$x[1]] ?? $x[1]);
  return array_map(fn($w) => preg_replace_callback('/\\\\([0-7]{3}|.)/s', $char, $w), $m[0]);
}

// Live data (or a writable snapshot) cannot be sent: a dry run of rsync
// compares every file's size, date and owner. It changes nothing.
function diff_rsync($a, $b) {
  [$rc, $out, $err] = diff_run(['rsync', '-anx8', '--delete', '--out-format=%i %n', "$b/", "$a/"]);
  if ($rc != 0 && $rc != 24) fail(trim($err) ?: 'rsync failed'); // 24: a file went away meanwhile
  $ch = [];
  foreach (explode("\n", $out) as $l) {
    if (strpos($l, '*deleting') === 0) { $ch[rtrim(ltrim(substr($l, 9)), '/')] = ['D']; continue; }
    if (strlen($l) < 13) continue;
    $i = substr($l, 0, 11);
    $n = rtrim(substr($l, 12), '/');
    if ($n === '.') continue;
    if (strpos($i, '+++') !== false) $ch[$n] = ['A'];
    // A folder's date changes with its entries: only its owner or mode counts.
    elseif ($i[1] != 'd' || preg_match('/[pog]/', substr($i, 2))) $ch[$n] = ['M'];
  }
  return $ch;
}
