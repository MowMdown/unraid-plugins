<?php
// Safety checks run before a rollback, swap or convert touches data.
// Needs lib.php (run, fail).

const ROLLBACK_RISK = 'Rolling back while they run can crash them, and what they write during it can be lost.';
const REVERT_RISK = 'Reverting while they run can crash them, and what they write during it can be lost.';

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
  // inside: $p is in $path, on the same filesystem.
  $inside = function($p) use ($path, $dev) {
    if ($p !== $path && strpos($p, "$path/") !== 0) return false;
    $st = @stat($p);
    return $st && $st['dev'] == $dev;
  };
  $pool = explode('/', substr($path, 5))[0];
  $on_pool = fn($p) => preg_replace('#^/mnt/(user|rootshare)/#', "/mnt/$pool/", rtrim($p, '/'));
  // A bind mount above it, without propagation, when it moves.
  $loses = fn($p, $propagation) => $moves && $p !== '' && strpos($path, "$p/") === 0
    && strpos($p, "/mnt/$pool") === 0 && !preg_match('/slave|shared/', $propagation);

  $res = [];
  if ($procs = open_files($inside)) $res[] = 'Open files: '.implode(', ', $procs);
  $containers = $vms = [];
  foreach (container_mounts() as $name => $mounts)
    foreach ($mounts as [$source, $propagation])
      if ($inside($on_pool($source)) || $loses($on_pool($source), $propagation)) { $containers[] = $name; break; }
  foreach (vm_disks() as $vm => $disks)
    foreach ($disks as $disk) if ($inside($on_pool($disk))) { $vms[] = $vm; break; }
  if ($containers) $res[] = 'Containers: '.implode(', ', $containers);
  if ($vms) $res[] = 'VMs: '.implode(', ', $vms);
  return $res;
}
// open_files: the names of the processes with an open file or working folder
// for which $inside(path) holds.
function open_files($inside) {
  $names = [];
  foreach (glob('/proc/[0-9]*', GLOB_ONLYDIR) ?: [] as $d) {
    if (basename($d) == getmypid()) continue;
    foreach (array_merge([@readlink("$d/cwd")], array_map('readlink', glob("$d/fd/*") ?: [])) as $file) {
      if (!$file || $file[0] != '/' || !$inside($file)) continue;
      $names[trim(@file_get_contents("$d/comm"))] = 1;
      break;
    }
  }
  return array_keys($names);
}
// container_mounts: the running containers, name => [[source, propagation]].
function container_mounts() {
  [$rc, $ids] = run(['docker', 'ps', '-q']);
  if ($rc != 0 || trim($ids) === '') return [];
  $format = '{{.Name}}{{range .Mounts}}|{{.Source}}>{{.Propagation}}{{end}}';
  [, $out] = run(['docker', 'inspect', '--format', $format, ...preg_split('/\s+/', trim($ids))]);
  $res = [];
  // It fails when one has just stopped, and still lists the others.
  foreach (lines($out) as $line) {
    $mounts = explode('|', $line);
    $name = ltrim(array_shift($mounts), '/');
    $res[$name] = array_map(fn($m) => explode('>', $m) + [1 => ''], $mounts);
  }
  return $res;
}
// vm_disks: the running VMs, name => [the files they use as disks].
function vm_disks() {
  [$rc, $names] = run(['virsh', 'list', '--name']);
  $res = [];
  foreach ($rc == 0 ? array_filter(array_map('trim', explode("\n", $names))) : [] as $vm) {
    [, $out] = run(['virsh', 'domblklist', $vm]);
    $sources = array_map(fn($l) => trim(preg_split('/\s+/', trim($l), 2)[1] ?? ''), explode("\n", $out));
    $res[$vm] = array_filter($sources, fn($s) => $s !== '' && $s[0] == '/');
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
  $inside = $links = [];  // by inode
  foreach (lines($out) as $l) {
    [$inode, $n] = explode(' ', $l);
    $inside[$inode] = ($inside[$inode] ?? 0) + 1;
    $links[$inode] = (int)$n;
  }
  return count(array_filter($links, fn($n, $inode) => $inside[$inode] < $n, ARRAY_FILTER_USE_BOTH));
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
// plain_folder is the folder $name in the item $rel, to convert or delete,
// checked: nothing else is mounted or kept in it.
function plain_folder($items, $rel, $name, $fs, $ds) {
  $it = $items[$rel] ?? [];
  if (!empty($it['orphan']) || !empty($it['recv']) || empty($it['mnt'])) fail('Unknown '.($fs == 'zfs' ? 'dataset' : 'subvolume'));
  if (file_exists(STOPPING)) fail('The array is stopping');
  if ($name === '' || strpos($name, '/') !== false || $name[0] == '.') fail('Bad folder name');
  $folder = "$it[mnt]/$name";
  $child = $rel === '' ? $name : "$rel/$name";
  if (is_link($folder) || !is_dir($folder) || isset($items[$child]) || isset(child_kinds($it['mnt'])[$folder])) fail("$folder is not a plain folder");
  if ($inside = nested($folder, $fs, $fs == 'zfs' ? $ds : null))
    fail("$folder holds other mounts, subvolumes or datasets (".implode(', ', array_slice($inside, 0, 5))."): move them out first.");
  return $folder;
}
// bclone: zfs block cloning works on this pool, so copies take no space.
function bclone($z) {
  [, $feature] = run(['zpool', 'get', '-H', '-o', 'value', 'feature@block_cloning', explode('/', $z)[0]]);
  $on = trim((string)@file_get_contents('/sys/module/zfs/parameters/zfs_bclone_enabled'));
  return in_array(trim($feature), ['enabled', 'active']) && $on === '1';
}
