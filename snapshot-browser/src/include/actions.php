<?php
// What the pages post to: passes their fields on to the engine and gives back its answer, JSON or a file to send.
$enginePath = '/usr/local/emhttp/plugins/snapshot-browser/scripts/autosnap';
$fields = $_POST;
unset($fields['csrf_token']);
$answer = '';
$exitCode = 1;
$process = @proc_open([$enginePath, 'request'], [['pipe', 'r'], ['pipe', 'w'], ['redirect', 1]], $pipes);
if ($process) {
  fwrite($pipes[0], http_build_query($fields));
  fclose($pipes[0]);
  $answer = stream_get_contents($pipes[1]);
  $exitCode = proc_close($process);
}
if ($exitCode) $answer = json_encode(['error' => trim($answer) ?: "$enginePath does not run"], JSON_INVALID_UTF8_SUBSTITUTE);

$filePath = ($fields['cmd'] ?? '') == 'download' ? json_decode($answer)->file ?? null : null;
if ($filePath !== null) {
  header('Content-Type: application/octet-stream');
  header('Content-Length: '.filesize($filePath));
  header('Content-Disposition: attachment; filename="'.str_replace(['"', "\r", "\n"], '', basename($filePath)).'"');
  readfile($filePath);
  exit;
}
header('Content-Type: application/json');
echo $answer;
