<?php
// Checks before something in use is touched.

const ROLLBACK_RISK = 'Rolling back while they run can crash them, and what they write during it can be lost.';
const REVERT_RISK = 'Reverting while they run can crash them, and what they write during it can be lost.';

// List what uses $path: open files, containers and VMs, only on its own filesystem.
// $isMoving: it gets another place, so a container with a folder above it counts too.
function listPathUsers($path, $isMoving = false) {
  $deviceId = @stat($path)['dev'];
  if ($deviceId === null) return [];
  $isInside = function($otherPath) use ($path, $deviceId) {
    if ($otherPath !== $path && strpos($otherPath, "$path/") !== 0) return false;
    $fileInfo = @stat($otherPath);
    return $fileInfo && $fileInfo['dev'] == $deviceId;
  };
  $pool = explode('/', substr($path, 5))[0];
  $toPoolPath = fn($otherPath) => preg_replace('#^/mnt/(user|rootshare)/#', "/mnt/$pool/", rtrim($otherPath, '/'));
  // A container that has a folder above it would lose sight of it.
  $isMountLost = fn($otherPath, $propagation) => $isMoving && $otherPath !== '' && strpos($path, "$otherPath/") === 0
    && strpos($otherPath, "/mnt/$pool") === 0 && !preg_match('/slave|shared/', $propagation);

  $users = [];
  if ($programNames = listOpenFiles($isInside)) $users[] = 'Open files: '.implode(', ', $programNames);
  $containerNames = $vmNames = [];
  foreach (listContainerMounts() as $containerName => $mounts)
    foreach ($mounts as [$srcPath, $propagation])
      if ($isInside($toPoolPath($srcPath)) || $isMountLost($toPoolPath($srcPath), $propagation)) { $containerNames[] = $containerName; break; }
  foreach (listVmDisks() as $vmName => $disks)
    foreach ($disks as $disk) if ($isInside($toPoolPath($disk))) { $vmNames[] = $vmName; break; }
  if ($containerNames) $users[] = 'Containers: '.implode(', ', $containerNames);
  if ($vmNames) $users[] = 'VMs: '.implode(', ', $vmNames);
  return $users;
}
// List the programs with a file or working folder open that $isInside accepts.
function listOpenFiles($isInside) {
  $names = [];
  foreach (glob('/proc/[0-9]*', GLOB_ONLYDIR) ?: [] as $processPath) {
    if (basename($processPath) == getmypid()) continue;
    foreach (array_merge([@readlink("$processPath/cwd")], array_map('readlink', glob("$processPath/fd/*") ?: [])) as $filePath) {
      if (!$filePath || $filePath[0] != '/' || !$isInside($filePath)) continue;
      $names[trim(@file_get_contents("$processPath/comm"))] = 1;
      break;
    }
  }
  return array_keys($names);
}
// List the running containers: name => [[source, propagation]].
function listContainerMounts() {
  [$exitCode, $containerIds] = runCommand(['docker', 'ps', '-q']);
  if ($exitCode != 0 || trim($containerIds) === '') return [];
  $format = '{{.Name}}{{range .Mounts}}|{{.Source}}>{{.Propagation}}{{end}}';
  [, $output] = runCommand(['docker', 'inspect', '--format', $format, ...preg_split('/\s+/', trim($containerIds))]);
  $mountsByContainer = [];
  // inspect fails when one has just stopped, but still lists the others.
  foreach (splitLines($output) as $line) {
    $mounts = explode('|', $line);
    $containerName = ltrim(array_shift($mounts), '/');
    $mountsByContainer[$containerName] = array_map(fn($mount) => explode('>', $mount) + [1 => ''], $mounts);
  }
  return $mountsByContainer;
}
// List the running VMs: name => [disk files].
function listVmDisks() {
  [$exitCode, $vmNames] = runCommand(['virsh', 'list', '--name']);
  $disksByVm = [];
  foreach ($exitCode == 0 ? array_filter(array_map('trim', explode("\n", $vmNames))) : [] as $vmName) {
    [, $output] = runCommand(['virsh', 'domblklist', $vmName]);
    $srcPaths = array_map(fn($line) => trim(preg_split('/\s+/', trim($line), 2)[1] ?? ''), explode("\n", $output));
    $disksByVm[$vmName] = array_filter($srcPaths, fn($srcPath) => $srcPath !== '' && $srcPath[0] == '/');
  }
  return $disksByVm;
}
// Show $list and $risk on the page, which asks again with force if the user goes on.
function warnUser($title, $list, $risk) {
  if (TASK || !empty($_POST['force']) || !$list) return;
  sendReply(['inuse' => $list, 'title' => $title, 'risk' => $risk]);
}
// Warn when something uses $path.
function warnPathUsed($path, $label, $risk, $isMoving = false) {
  if (TASK || !empty($_POST['force'])) return;
  warnUser("$label is in use", listPathUsers($path, $isMoving), "$risk Stop them first to be safe.");
}

// Count the files with hardlinks outside $folderPath: those become separate copies.
function countOutsideLinks($folderPath) {
  [, $output] = runCommand(['find', $folderPath, '-xdev', '-type', 'f', '-links', '+1', '-printf', "%i %n\n"]);
  $insideCounts = $linkCounts = [];  // by inode
  foreach (splitLines($output) as $line) {
    [$inode, $linkCount] = explode(' ', $line);
    $insideCounts[$inode] = ($insideCounts[$inode] ?? 0) + 1;
    $linkCounts[$inode] = (int)$linkCount;
  }
  return count(array_filter($linkCounts, fn($linkCount, $inode) => $insideCounts[$inode] < $linkCount, ARRAY_FILTER_USE_BOTH));
}
// List what is mounted, or is a subvolume or dataset, inside $folderPath.
function listNested($folderPath, $fs, $dataset) {
  $mountPaths = [];
  foreach (@file('/proc/self/mountinfo') ?: [] as $line) {
    $mountPath = preg_replace_callback('/\\\\([0-7]{3})/', fn($match) => chr(octdec($match[1])), explode(' ', $line)[4] ?? '');
    if (strpos($mountPath, "$folderPath/") === 0) $mountPaths[$mountPath] = 1;
  }
  foreach (callFilesystem($fs, 'ListNested', $folderPath, $dataset) as $path) $mountPaths[$path] = 1;
  return array_keys($mountPaths);
}
// Find the plain folder $folderName in $relPath, or stop when it is not one.
function checkPlainFolder($items, $relPath, $folderName, $fs, $dataset) {
  $item = $items[$relPath] ?? [];
  if (!empty($item['orphan']) || !empty($item['recv']) || empty($item['mnt'])) failWithError('Unknown '.($fs == 'zfs' ? 'dataset' : 'subvolume'));
  if (file_exists(STOPPING)) failWithError('The array is stopping');
  if ($folderName === '' || strpos($folderName, '/') !== false || $folderName[0] == '.') failWithError('Bad folder name');
  $folderPath = "$item[mnt]/$folderName";
  $childPath = $relPath === '' ? $folderName : "$relPath/$folderName";
  if (is_link($folderPath) || !is_dir($folderPath) || isset($items[$childPath]) || isset(listChildTypes($item['mnt'])[$folderPath])) failWithError("$folderPath is not a plain folder");
  if ($nestedPaths = listNested($folderPath, $fs, $dataset))
    failWithError("$folderPath holds other mounts, subvolumes or datasets (".implode(', ', array_slice($nestedPaths, 0, 5))."): move them out first.");
  return $folderPath;
}
