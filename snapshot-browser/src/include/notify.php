<?php
// Unraid notifications of what fails, and of copies received. Part of lib.php.

// A pool or server that is not there now is a warning. Any other failure is an
// alert.
const AWAY = '/not mounted($| here| there)|pool offered by|timed out|Connection (refused|reset|closed)'
  .'|No route to host|Network is (unreachable|down)|Host is down|Could not resolve|connection was lost|client_loop'
  .'|exit code 255|array is stopping|try again later/i';
function level_of($why) {
  foreach (explode('; ', $why) as $one) if (!preg_match(AWAY, $one)) return 'alert';
  return 'warning';
}

// notify doesn't wait for it. Unraid loses the second of two in one second, so
// they go one by one.
function notify($level, $subject, $more) {
  $plain = fn($s) => htmlspecialchars($s, ENT_NOQUOTES | ENT_SUBSTITUTE, 'UTF-8');
  $argv = ['setsid', 'flock', '/var/run/snapshot-browser-notify.lock', 'sh', '-c', '"$@"; sleep 1.1', 'sh',
    '/usr/local/emhttp/webGui/scripts/notify', '-e', 'Snapshot Browser', '-s', $plain($subject), '-d', $plain($more),
    '-i', $level, '-l', '/Settings/SnapshotManager'];
  // Without the files open here: it would keep the lock of a run that is over.
  $bare = 'for f in /proc/$$/fd/*; do f=${f##*/}; [ "$f" -gt 2 ] && eval "exec $f>&-"; done; exec "$@"';
  $argv = ['bash', '-c', $bare, 'bash', ...$argv];
  exec(implode(' ', array_map('escapeshellarg', $argv)).' </dev/null >/dev/null 2>&1 &');
}

// notify_failed tells of a failure once, until notify_worked for the same $key;
// again when a warning becomes an alert. Without a key it always does. Nothing
// works while the array is not started.
function notify_failed($key, $level, $subject, $more) {
  $var = (string)@file_get_contents('/var/local/emhttp/var.ini');
  if (file_exists(STOPPING) || ($var !== '' && strpos($var, 'fsState="Started"') === false)) return;
  if ($key !== '') {
    $was = (string)@file_get_contents(notified($key));
    if ($was === $level || $was === 'alert') return;
    @file_put_contents(notified($key), $level);
  }
  notify($level, $subject, $more);
}
function notify_worked($key) { @unlink(notified($key)); }
function notified($key) { return '/var/run/snapshot-browser-notified-'.md5($key); }

// failed_at is what a notification says of a failure: "cache/data failed: why".
function failed_at($of, $why) { return $of === '' ? $why : "$of failed: $why"; }

// notify_task tells of a task that failed; not of one that was stopped.
function notify_task($why) {
  // A script it ran says more than its name.
  if (!empty($GLOBALS['sb_said'])) $why = $GLOBALS['sb_said'];
  if (strpos($why, 'stopped before it finished') === 0) return;
  $what = ['replicate' => 'Replication', 'rollback' => 'Rollback', 'convert' => 'Convert', 'rewrite' => 'Rewrite', 'deletefolder' => 'Delete'][$_POST['cmd'] ?? ''] ?? 'Restore';
  $rel = $_POST['rel'] ?? '';
  // The folder to convert or delete, in rel.
  if (in_array($_POST['cmd'] ?? '', ['convert', 'deletefolder'], true)) $rel = ltrim("$rel/".($_POST['name'] ?? ''), '/');
  $of = $rel === '' ? $_POST['path'] ?? '' : label($_POST['pool'] ?? '', $rel);
  $to = $_POST['target'] ?? '';
  if (($_POST['cmd'] ?? '') === 'replicate' && $to !== '') $of .= ' to '.implode('/', remote_target($to) ?? [$to]);
  notify_failed('', level_of($why), "$what Failed", failed_at($of, $why));
}
