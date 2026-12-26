<?php
// Copying a folder with a progress bar, in a task: for Convert and Rewrite.

// aborted: Abort was pressed (scripts/snapshot-browser-task). why gives that as the reason
// something ended, instead of $failed.
function aborted() { return !empty($GLOBALS['sb_aborted']); }
function why($failed) { return aborted() ? 'Aborted' : $failed; }

// fits: a real copy of $folder takes no more than $free bytes. Not when aborted.
function fits($folder, $free) {
  out("Space: measuring $folder...\n");
  $needs = (int)run(['du', '-sxB1', $folder])[1];
  return !aborted() && room($needs, $free);
}
function room($need, $free) {
  [$unit, $name] = $GLOBALS['fs'] == 'zfs' ? [1 << 30, 'GiB'] : [1e9, 'GB'];  // as the table shows them
  out(sprintf("Space: needs %.1f %s, %.1f %s free\n", $need / $unit, $name, $free / $unit, $name));
  return $need <= $free;
}

// copy_into copies what is in $folder into $dest, with a progress bar. cp -v
// prints a line per file: they are counted, and the bar is redrawn in place at
// most twice a second, instead of sending every name to the task window
// (thousands of messages stall the page).
// $reflink: always, auto or never share the data. $tick: see stream. Returns whether all of
// it was copied, and not aborted.
function copy_into($folder, $dest, $reflink, $tick = null) {
  out("Counting files in $folder...\n");
  $total = max(1, count_files($folder));
  if (aborted()) return false;
  out("Copying $total files and folders from $folder/ to $dest/\n");
  $start = time();
  $done = 0;
  $drawn = 0.0;
  $each = function($line) use (&$done, &$drawn, $total) {
    // Anything else cp prints (errors) is passed through. It quotes names as
    // '...', "..." (name has a ') or $'...' (both, or control characters), so
    // go by its error prefix instead of the quotes.
    if (strncmp($line, 'cp: ', 4) === 0 || strpos($line, ' -> ') === false) return $line;
    $done++;
    $now = microtime(true);
    if ($now - $drawn < 0.5) return null;
    $drawn = $now;
    return progress($done, $total)."\r";
  };
  if (stream(['env', 'LC_ALL=C', 'cp', '-av', "--reflink=$reflink", "$folder/.", "$dest/"], $each, $tick) != 0) {
    out("\n");
    return false;
  }
  out(progress($total, $total)."\n");
  $copied = count_files($dest);
  if (aborted()) return false;
  out(sprintf("Copied %d files and folders in %ds\n", $copied, time() - $start));
  return true;
}
function count_files($dir) {
  [, $dots] = run(['find', $dir, '-xdev', '-mindepth', '1', '-printf', '.']);
  return strlen($dots);
}
function progress($n, $total) {
  $n = min($n, $total);
  $percent = intdiv($n * 100, $total);
  $bar = str_pad(str_repeat('#', intdiv($percent * 40, 100)), 40, '.');
  return sprintf('[%s] %3d%%  %d/%d', $bar, $percent, $n, $total);
}
