<?php
// What Unraid's footer shows of a copy that goes to a remote server, or comes from
// one, and of a rewrite (javascript/footer.js). Part of lib.php, and used alone by scripts/moving.

// size_text shows bytes as the pages do: 2.7GB, in units of 1000.
function size_text($n) {
  for ($i = 0; $n >= 1000 && $i < 6; $i++) $n /= 1000;
  return ($i && $n < 10 ? sprintf('%.1f', ceil($n * 10) / 10) : ceil($n)).['B', 'KB', 'MB', 'GB', 'TB', 'PB', 'EB'][$i];
}

// say_moving tells the open pages. $back: it goes to $peer. $done: ok or failed at
// the end.
function say_moving($id, $peer, $name, $back, $size, $speed, $done = null) {
  say_footer(['id' => (int)$id, 'peer' => $peer, 'back' => $back, 'name' => $name,
    'size' => size_text($size), 'speed' => size_text($speed)] + ($done ? ['done' => $done] : []));
}
// Not with Unraid's publish(), which restarts nginx when that fails.
function say_footer($say) {
  $web = @stream_socket_client('unix:///var/run/nginx.socket', $code, $why, 1);
  if (!$web) return;
  stream_set_timeout($web, 1);
  $say = json_encode($say + ['at' => time()], JSON_UNESCAPED_SLASHES);
  @fwrite($web, "POST /pub/snapshot-browser-moving?buffer_length=1 HTTP/1.0\r\nHost: localhost\r\nContent-Length: ".strlen($say)."\r\n\r\n$say");
  @fread($web, 512);  // it is in once there is an answer
  fclose($web);
}

// moving returns a function to call with the size of each part that went, which
// tells the pages every 2 seconds, and at the end with 0 and ok or failed.
function moving($peer, $name, $back, $id = null) {
  $id ??= getmypid();
  $size = $last = 0;
  $at = microtime(true);
  return function($bytes, $done = null) use ($id, $peer, $name, $back, &$size, &$last, &$at) {
    $size += $bytes;
    $past = microtime(true) - $at;
    if (!$done && $past < 2) return;
    say_moving($id, $peer, $name, $back, $size, $done ? 0 : ($size - $last) / $past, $done);
    $last = $size;
    $at = microtime(true);
  };
}
