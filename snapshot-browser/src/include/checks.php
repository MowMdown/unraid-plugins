<?php
// Safety checks run before a rollback, swap or convert touches data.
// Needs lib.php (run, fail).

// in_use lists what is using $path (a subvolume, dataset or folder) before
// it is rolled back, swapped or converted: processes with files open in it,
// and running containers and VMs with a mount or disk in it. Only files on
// $path's own filesystem count, so nested subvolumes and child datasets are
// left out. $moves: the path gets unmounted or renamed, so a container that
// binds a folder above it (without slave propagation) would lose sight of
// it too. A /mnt/user path counts where it lands on this pool.
function in_use($path, $moves = false) {
  $dev = @stat($path)['dev'];
  if ($dev === null) return [];
  $pool = explode('/', substr($path, 5))[0];
  // here: $p is in $path, on the same filesystem.
  $here = function($p) use ($path, $dev) {
    if ($p !== $path && strpos($p, "$path/") !== 0) return false;
    $st = @stat($p);
    return $st && $st['dev'] == $dev;
  };
  $src = fn($p) => preg_replace('#^/mnt/(user|rootshare)/#', "/mnt/$pool/", rtrim($p, '/'));
  $above = fn($p) => $p !== '' && strpos($path, "$p/") === 0 && strpos($p, "/mnt/$pool") === 0;
  $res = [];
  // Open files and working folders, by process name.
  $procs = [];
  foreach (glob('/proc/[0-9]*', GLOB_ONLYDIR) ?: [] as $d) {
    if (basename($d) == getmypid()) continue;
    $links = array_merge([@readlink("$d/cwd")], array_map('readlink', glob("$d/fd/*") ?: []));
    foreach ($links as $l) if ($l && $l[0] == '/' && $here($l)) { $procs[trim(@file_get_contents("$d/comm"))] = 1; break; }
  }
  if ($procs) $res[] = 'Open files: '.implode(', ', array_keys($procs));
  // Running containers: bind mounts in it, or above it when it moves.
  [$rc, $ids] = run(['docker', 'ps', '-q']);
  if ($rc == 0 && trim($ids) !== '') {
    [$rc, $out] = run(array_merge(['docker', 'inspect', '--format', '{{.Name}}{{range .Mounts}}|{{.Source}}>{{.Propagation}}{{end}}'], preg_split('/\s+/', trim($ids))));
    foreach ($rc == 0 ? explode("\n", trim($out)) : [] as $line) {
      $m = explode('|', $line);
      $name = ltrim(array_shift($m), '/');
      foreach ($m as $mt) {
        [$s, $prop] = explode('>', $mt) + [1 => ''];
        $s = $src($s);
        if ($here($s) || ($moves && $above($s) && strpos($prop, 'slave') === false && strpos($prop, 'shared') === false)) { $res[] = "Container: $name"; break; }
      }
    }
  }
  // Running VMs with a disk in it.
  [$rc, $vms] = run(['virsh', 'list', '--name']);
  foreach ($rc == 0 ? array_filter(array_map('trim', explode("\n", $vms))) : [] as $vm) {
    [, $out] = run(['virsh', 'domblklist', $vm]);
    foreach (explode("\n", $out) as $l) {
      $s = trim(preg_split('/\s+/', trim($l), 2)[1] ?? '');
      if ($s !== '' && $s[0] == '/' && $here($src($s))) { $res[] = "VM: $vm"; break; }
    }
  }
  return $res;
}
// warn shows $list (what could go wrong) and $risk on the page, which
// sends the request again with force if the user goes on. A task was
// already confirmed before it started.
function warn($title, $list, $risk) {
  if (TASK || !empty($_POST['force']) || !$list) return;
  reply(['inuse' => $list, 'title' => $title, 'risk' => $risk]);
}
// busy warns when something uses $path (see in_use).
function busy($path, $what, $risk, $moves = false) {
  if (TASK || !empty($_POST['force'])) return;
  warn("$what is in use", in_use($path, $moves), "$risk Stop them first to be safe.");
}

// outside_links counts files in $dir with hardlinks outside it: those
// links can't cross into a new subvolume/dataset, so they become copies.
function outside_links($dir) {
  [, $out] = run(['find', $dir, '-xdev', '-type', 'f', '-links', '+1', '-printf', "%i %n\n"]);
  $seen = [];
  foreach (explode("\n", trim($out)) as $l) if ($l !== '') { [$i, $n] = explode(' ', $l); $seen[$i] = [($seen[$i][0] ?? 0) + 1, (int)$n]; }
  return count(array_filter($seen, fn($x) => $x[0] < $x[1]));
}
// nested lists what is mounted, or is a subvolume/dataset, inside $dir.
// $z: the zfs dataset $dir is in (its unmounted children count too).
function nested($dir, $fs, $z = null) {
  $res = [];
  foreach (@file('/proc/self/mountinfo') ?: [] as $l) {
    $mp = preg_replace_callback('/\\\\([0-7]{3})/', fn($m) => chr(octdec($m[1])), explode(' ', $l)[4] ?? '');
    if (strpos($mp, "$dir/") === 0) $res[$mp] = 1;
  }
  if ($fs == 'btrfs') {
    // A subvolume root is inode 256.
    [, $out] = run(['find', $dir, '-xdev', '-mindepth', '1', '-type', 'd', '-inum', '256']);
    foreach (array_filter(explode("\n", trim($out))) as $p) $res[$p] = 1;
  } elseif ($z !== null) {
    [, $out] = run(['zfs', 'list', '-H', '-o', 'mountpoint', '-r', $z]);
    foreach (explode("\n", trim($out)) as $p) if (strpos($p, "$dir/") === 0) $res[$p] = 1;
  }
  return array_keys($res);
}
// bclone: zfs block cloning works on this pool, so copies take no space.
function bclone($z) {
  [, $v] = run(['zpool', 'get', '-H', '-o', 'value', 'feature@block_cloning', explode('/', $z)[0]]);
  return in_array(trim($v), ['enabled', 'active']) && trim((string)@file_get_contents('/sys/module/zfs/parameters/zfs_bclone_enabled')) === '1';
}
