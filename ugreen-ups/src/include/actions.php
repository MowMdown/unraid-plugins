<?php
// Backend of the UGREEN UPS settings page: settings, UPS state, events.
header('Content-Type: application/json');

const CFG = '/boot/config/plugins/ugreen-ups/settings.cfg';
const DAEMON = '/usr/local/emhttp/plugins/ugreen-ups/scripts/ugreen-ups';
$KEYS = [
  'UPS_SHUTDOWN' => ['true', 'false'],
  'UPS_SHUTDOWN_MIN' => [0, 120],
  'UPS_SHUTDOWN_PCT' => [0, 90],
  'UPS_NOTIFY' => ['true', 'false'],
  'UPS_INTERVAL' => [2, 60],
  'UPS_NUT' => ['true', 'false'],
  'UPS_NUT_PORT' => [1, 65535],
  'UPS_NUT_NAME' => '/^[A-Za-z0-9_.-]{1,32}$/',
  'UPS_NUT_USER' => '/^[A-Za-z0-9_.-]{1,32}$/',
  'UPS_NUT_PASS' => '/^[A-Za-z0-9_.@%+=:,!-]{0,64}$/',
  'UPS_NUT_ALLOW' => '/^[0-9.\/, ]{0,512}$/',
  'UPS_REMOTE' => ['true', 'false'],
  'UPS_REMOTE_HOST' => '/^[A-Za-z0-9.:-]{0,253}$/',
  'UPS_REMOTE_PORT' => [1, 65535],
  'UPS_REMOTE_NAME' => '/^[A-Za-z0-9_.-]{1,32}$/',
  'UPS_REMOTE_USER' => '/^[A-Za-z0-9_.-]{0,32}$/',
  'UPS_REMOTE_PASS' => '/^[A-Za-z0-9_.@%+=:,!-]{0,64}$/',
  'UPS_REMOTE_MIN' => [0, 120],
];

function reply($a) { echo json_encode($a); exit; }
function fail($m) { reply(['error' => $m]); }
function read_cfg() { return @parse_ini_file(CFG, false, INI_SCANNER_RAW) ?: []; }
function running() {
  exec('pgrep -f '.escapeshellarg('^/bin/bash '.DAEMON.'$'), $out, $rc);
  return $rc == 0;
}
function state() {
  $s = @parse_ini_file('/var/run/ugreen-ups.state', false, INI_SCANNER_RAW) ?: [];
  $s['running'] = running();
  return $s;
}
function nut_clients() {
  $out = [];
  foreach (@file('/var/run/ugreen-ups.nutclients', FILE_IGNORE_NEW_LINES) ?: [] as $l) if ($l !== '') $out[] = $l;
  return $out;
}
function remote() {
  $r = @parse_ini_file('/var/run/ugreen-ups.remote', false, INI_SCANNER_RAW) ?: [];
  if ($r && time() - (int)($r['updated'] ?? 0) > 30) $r = ['ok' => '0', 'error' => 'no reading for 30 s'];
  return $r;
}
function events() {
  $l = @file('/var/log/ugreen-ups.log', FILE_IGNORE_NEW_LINES) ?: [];
  return array_reverse(array_slice($l, -20));
}

$cmd = $_POST['cmd'] ?? '';
if ($cmd == 'get') reply(['settings' => read_cfg(), 'state' => state(), 'events' => events(), 'nut' => nut_clients(), 'remote' => remote()]);
if ($cmd == 'state') reply(['state' => state(), 'events' => events(), 'nut' => nut_clients(), 'remote' => remote()]);
// footer battery and dashboard tile: state and the shutdown settings
if ($cmd == 'footer') { $c = read_cfg(); reply(['state' => state(), 'limit' => $c['UPS_SHUTDOWN_PCT'] ?? '', 'cfg' => array_intersect_key($c, array_flip(['UPS_SHUTDOWN', 'UPS_SHUTDOWN_MIN', 'UPS_SHUTDOWN_PCT']))]); }
if ($cmd == 'save') {
  $vals = $_POST['vals'] ?? [];
  if (!is_array($vals)) fail('No values');
  $cfg = read_cfg();
  foreach ($KEYS as $k => $rule) {
    if (!array_key_exists($k, $vals)) continue;
    $v = trim((string)$vals[$k]);
    if (is_string($rule)) $ok = (bool)preg_match($rule, $v);
    else $ok = is_string($rule[0]) ? in_array($v, $rule, true) : (preg_match('/^[0-9]+$/', $v) && $v >= $rule[0] && $v <= $rule[1]);
    if (!$ok) fail("Invalid value for $k: $v");
    $cfg[$k] = $v;
  }
  if (($cfg['UPS_SHUTDOWN'] ?? 'true') == 'true' && (int)($cfg['UPS_SHUTDOWN_MIN'] ?? 0) == 0 && (int)($cfg['UPS_SHUTDOWN_PCT'] ?? 0) == 0)
    fail('Set a time or a charge for the shutdown');
  if (($cfg['UPS_REMOTE'] ?? 'false') == 'true' && ($cfg['UPS_REMOTE_HOST'] ?? '') == '')
    fail('Set the NUT server to follow');
  if (($cfg['UPS_NUT'] ?? 'false') == 'true' && ($cfg['UPS_NUT_PASS'] ?? '') == '')
    fail('Set a password for NUT clients');
  $txt = '';
  foreach ($cfg as $k => $v) $txt .= "$k=\"$v\"\n";
  if (file_put_contents(CFG.'.tmp', $txt) === false || !rename(CFG.'.tmp', CFG)) fail('Cannot save settings');
  // restart the daemon with the new settings
  exec('pkill -f '.escapeshellarg('^/bin/bash '.DAEMON.'$').'; sleep 1; echo '.escapeshellarg(DAEMON).' | at now -M >/dev/null 2>&1');
  reply(['ok' => true, 'settings' => read_cfg()]);
}
fail('Unknown command');
