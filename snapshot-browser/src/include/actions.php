<?php
// What the pages and the file browser additions post to. It only passes their fields
// on to the engine and gives them its answer, JSON; a download is a file to send.
$engine = '/usr/local/emhttp/plugins/snapshot-browser/scripts/autosnap';
$fields = $_POST;
unset($fields['csrf_token']);
$answer = '';
$code = 1;
$run = @proc_open([$engine, 'request'], [['pipe', 'r'], ['pipe', 'w'], ['redirect', 1]], $pipes);
if ($run) {
  fwrite($pipes[0], http_build_query($fields));
  fclose($pipes[0]);
  $answer = stream_get_contents($pipes[1]);
  $code = proc_close($run);
}
if ($code) $answer = json_encode(['error' => trim($answer) ?: "$engine does not run"], JSON_INVALID_UTF8_SUBSTITUTE);

$file = ($fields['cmd'] ?? '') == 'download' ? json_decode($answer)->file ?? null : null;
if ($file !== null) {
  header('Content-Type: application/octet-stream');
  header('Content-Length: '.filesize($file));
  header('Content-Disposition: attachment; filename="'.str_replace(['"', "\r", "\n"], '', basename($file)).'"');
  readfile($file);
  exit;
}
header('Content-Type: application/json');
echo $answer;
