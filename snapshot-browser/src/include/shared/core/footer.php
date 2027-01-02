<?php
// Transfers and rewrites in Unraid's footer. scripts/moving uses this file alone.

// Bytes as the pages show them, like 2.7GB.
function formatSize($bytes) {
  for ($i = 0; $bytes >= 1000 && $i < 6; $i++) $bytes /= 1000;
  return ($i && $bytes < 10 ? sprintf('%.1f', ceil($bytes * 10) / 10) : ceil($bytes)).['B', 'KB', 'MB', 'GB', 'TB', 'PB', 'EB'][$i];
}

// Show how far a transfer is. $isToPeer: it goes to $peer. $result: ok or failed, at the end.
function showTransferProgress($transferId, $peer, $name, $isToPeer, $size, $speed, $result = null) {
  sendToFooter(['id' => (int)$transferId, 'peer' => $peer, 'back' => $isToPeer, 'name' => $name,
    'size' => formatSize($size), 'speed' => formatSize($speed)] + ($result ? ['done' => $result] : []));
}
// Unraid's own publish() restarts nginx when this fails.
function sendToFooter($message) {
  $socket = @stream_socket_client('unix:///var/run/nginx.socket', $errorCode, $errorText, 1);
  if (!$socket) return;
  stream_set_timeout($socket, 1);
  $message = json_encode($message + ['at' => time()], JSON_UNESCAPED_SLASHES);
  @fwrite($socket, "POST /pub/snapshot-browser-moving?buffer_length=1 HTTP/1.0\r\nHost: localhost\r\nContent-Length: ".strlen($message)."\r\n\r\n$message");
  @fread($socket, 512);  // it is in once there is an answer
  fclose($socket);
}

// Return a function to call with the size of each part sent: it updates the footer every 2 seconds.
function trackTransfer($peer, $name, $isToPeer, $transferId = null) {
  $transferId ??= getmypid();
  $size = $lastSize = 0;
  $lastUpdate = microtime(true);
  return function($bytes, $result = null) use ($transferId, $peer, $name, $isToPeer, &$size, &$lastSize, &$lastUpdate) {
    $size += $bytes;
    $elapsedSeconds = microtime(true) - $lastUpdate;
    if (!$result && $elapsedSeconds < 2) return;
    showTransferProgress($transferId, $peer, $name, $isToPeer, $size, $result ? 0 : ($size - $lastSize) / $elapsedSeconds, $result);
    $lastSize = $size;
    $lastUpdate = microtime(true);
  };
}
