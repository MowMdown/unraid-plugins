<?php
// Unraid notifications.

// Something that is only away now is a warning, all else an alert.
const AWAY = '/not mounted($| here| there)|pool offered by|timed out|Connection (refused|reset|closed)'
  .'|No route to host|Network is (unreachable|down)|Host is down|Could not resolve|connection was lost|client_loop'
  .'|exit code 255|array is stopping|try again later/i';
function failureLevel($reason) {
  foreach (explode('; ', $reason) as $part) if (!preg_match(AWAY, $part)) return 'alert';
  return 'warning';
}

// Send one without waiting for it. Unraid loses the second of two in one second.
function sendNotification($level, $subject, $details) {
  $toPlainText = fn($text) => htmlspecialchars($text, ENT_NOQUOTES | ENT_SUBSTITUTE, 'UTF-8');
  $argv = ['setsid', 'flock', '/var/run/snapshot-browser-notify.lock', 'sh', '-c', '"$@"; sleep 1.1', 'sh',
    '/usr/local/emhttp/webGui/scripts/notify', '-e', 'Snapshot Browser', '-s', $toPlainText($subject), '-d', $toPlainText($details),
    '-i', $level, '-l', '/Settings/SnapshotManager'];
  // Close the files open here, or it would keep the lock of a finished run.
  $closeFilesScript = 'for f in /proc/$$/fd/*; do f=${f##*/}; [ "$f" -gt 2 ] && eval "exec $f>&-"; done; exec "$@"';
  $argv = ['bash', '-c', $closeFilesScript, 'bash', ...$argv];
  exec(implode(' ', array_map('escapeshellarg', $argv)).' </dev/null >/dev/null 2>&1 &');
}

// Report a failure once, until clearFailure clears it. Without a $key always.
function notifyFailure($key, $level, $subject, $details) {
  $arrayState = (string)@file_get_contents('/var/local/emhttp/var.ini');
  if (file_exists(STOPPING) || ($arrayState !== '' && strpos($arrayState, 'fsState="Started"') === false)) return;
  if ($key !== '') {
    $oldLevel = (string)@file_get_contents(failureNoteFile($key));
    if ($oldLevel === $level || $oldLevel === 'alert') return;
    @file_put_contents(failureNoteFile($key), $level);
  }
  sendNotification($level, $subject, $details);
}
function clearFailure($key) { @unlink(failureNoteFile($key)); }
function failureNoteFile($key) { return '/var/run/snapshot-browser-notified-'.md5($key); }

function failureText($itemName, $reason) { return $itemName === '' ? $reason : "$itemName failed: $reason"; }

// Report a failed task, unless it was stopped.
function notifyTaskFailure($reason) {
  // The script it ran knows more.
  if (!empty($GLOBALS['sb_said'])) $reason = $GLOBALS['sb_said'];
  if (strpos($reason, 'stopped before it finished') === 0) return;
  $taskName = ['replicate' => 'Replication', 'rollback' => 'Rollback', 'convert' => 'Convert', 'rewrite' => 'Rewrite', 'deletefolder' => 'Delete'][$_POST['cmd'] ?? ''] ?? 'Restore';
  $relPath = $_POST['rel'] ?? '';
  // The folder to convert or delete is in rel.
  if (in_array($_POST['cmd'] ?? '', ['convert', 'deletefolder'], true)) $relPath = ltrim("$relPath/".($_POST['name'] ?? ''), '/');
  $itemName = $relPath === '' ? $_POST['path'] ?? '' : poolItemName($_POST['pool'] ?? '', $relPath);
  $target = $_POST['target'] ?? '';
  if (($_POST['cmd'] ?? '') === 'replicate' && $target !== '') $itemName .= ' to '.implode('/', parseRemoteTarget($target) ?? [$target]);
  notifyFailure('', failureLevel($reason), "$taskName Failed", failureText($itemName, $reason));
}
