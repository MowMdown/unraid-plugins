<?php
// Backend for the UGREEN FAN-LED CTL settings page. POST cmd=get|status|save; replies JSON.
// settings.cfg keeps KEY="value" lines; only the keys below can be written.
header('Content-Type: application/json');

const CFG = '/boot/config/plugins/ugreen-led-fan-ctl/settings.cfg';

function reply($a) { echo json_encode($a); exit; }
function fail($msg) { reply(['error' => $msg]); }

$color = ['color'];
$KEYS = [
  'fan' => [
    'FAN_MODE' => ['enum', ['bios', 'auto', 'fixed']],
    'FAN_FIXED_PCT' => ['int', 25, 100],
    'FAN_MIN_PCT' => ['int', 25, 100],
    'FAN_DISK_LOW' => ['int', 20, 80], 'FAN_DISK_HIGH' => ['int', 20, 80],
    'FAN_SSD_LOW' => ['int', 20, 100], 'FAN_SSD_HIGH' => ['int', 20, 100],
    'FAN_CPU_LOW' => ['int', 20, 105], 'FAN_CPU_HIGH' => ['int', 20, 105],
    'FAN_INTERVAL' => ['int', 2, 60],
  ],
  'disk' => [
    'DISK_TEMP_WARN' => ['int', 20, 80], 'DISK_TEMP_HOT' => ['int', 20, 80],
    'DISK_FULL_WARN' => ['int', 1, 100], 'DISK_FULL_CRIT' => ['int', 1, 100],
    'BRIGHTNESS_DISK_DIM' => ['int', 1, 255],
    'COLOR_DISK_OK' => $color, 'COLOR_DISK_WARN' => $color, 'COLOR_DISK_CRIT' => $color,
    'COLOR_FULL_OK' => $color, 'COLOR_FULL_WARN' => $color, 'COLOR_FULL_CRIT' => $color, 'COLOR_DISK_HEALTH' => $color, 'COLOR_DISK_UNAVAIL' => $color,
    'MAPPING_METHOD' => ['enum', ['ata', 'hctl']],
  ],
  'power' => [
    'COLOR_POWER_OK' => $color, 'COLOR_POWER_SYNC' => $color,
    'COLOR_POWER_STOPPED' => $color, 'COLOR_POWER_ERROR' => $color,
    'POWER_MODE_OK' => ['enum', ['on', 'blink', 'breathe']], 'POWER_MODE_SYNC' => ['enum', ['on', 'blink', 'breathe']],
    'POWER_MODE_STOPPED' => ['enum', ['on', 'blink', 'breathe']], 'POWER_MODE_ERROR' => ['enum', ['on', 'blink', 'breathe']],
  ],
  'net' => [
    'CHECK_GATEWAY_CONNECTIVITY' => ['enum', ['true', 'false']],
    'CHECK_NETDEV_INTERVAL' => ['int', 5, 600],
    'COLOR_NETDEV_NORMAL' => $color, 'COLOR_NETDEV_LINK_100' => $color,
    'COLOR_NETDEV_LINK_1000' => $color, 'COLOR_NETDEV_LINK_2500' => $color,
    'COLOR_NETDEV_LINK_10000' => $color, 'COLOR_NETDEV_GATEWAY_UNREACHABLE' => $color,
  ],
  'night' => [
    'LED_BRIGHTNESS' => ['int', 1, 255],
    'NIGHT_MODE' => ['enum', ['true', 'false']],
    'NIGHT_START' => ['re', '/^([01][0-9]|2[0-3]):[0-5][0-9]$/'],
    'NIGHT_END' => ['re', '/^([01][0-9]|2[0-3]):[0-5][0-9]$/'],
    'NIGHT_BRIGHTNESS_PCT' => ['int', 0, 100],
  ],
];
// per bay; BAY<n>_DISK is an Unraid disk id, "none", or empty for the detected disk
for ($n = 1; $n <= 8; $n++) {
  $KEYS['bays']["BAY{$n}_DISK"] = ['re', '/^[A-Za-z0-9_.:-]*$/'];
  $KEYS['bays']["BAY{$n}_ENABLED"] = ['enum', ['true', 'false']];
  $KEYS['bays']["BAY{$n}_COLOR_BY"] = ['enum', ['temp', 'fullness', 'static']];
  $KEYS['bays']["BAY{$n}_STANDBY"] = ['enum', ['breathe', 'dim', 'off']];
}
// fans: FAN_HEADERS lists the fans the plugin controls ("2 3"); FAN<n>_COOLS
// what each one follows ("bay1 bay2 cpu ssd")
$KEYS['fan']['FAN_HEADERS'] = ['re', '/^([1-5]( [1-5])*)?$/'];
for ($n = 1; $n <= 5; $n++) $KEYS['fan']["FAN{$n}_COOLS"] = ['re', '/^((bays?[1-8]?|cpu|ssd)( (bays?[1-8]?|cpu|ssd))*)?$/'];
// pairs that must rise: low limit, high limit
$PAIRS = [
  ['FAN_DISK_LOW', 'FAN_DISK_HIGH', 'HDD curve'], ['FAN_SSD_LOW', 'FAN_SSD_HIGH', 'SSD curve'],
  ['FAN_CPU_LOW', 'FAN_CPU_HIGH', 'CPU curve'], ['DISK_TEMP_WARN', 'DISK_TEMP_HOT', 'Disk temperature'],
  ['DISK_FULL_WARN', 'DISK_FULL_CRIT', 'Disk fullness'],
];

function read_cfg() {
  $cfg = [];
  foreach (@file(CFG, FILE_IGNORE_NEW_LINES) ?: [] as $line) {
    if (preg_match('/^([A-Z0-9_]+)="(.*)"$/', $line, $m)) $cfg[$m[1]] = $m[2];
  }
  return $cfg;
}

function write_cfg($set) {
  $lines = @file(CFG, FILE_IGNORE_NEW_LINES) ?: [];
  foreach ($lines as &$line) {
    if (preg_match('/^([A-Z0-9_]+)=/', $line, $m) && array_key_exists($m[1], $set)) {
      $line = $m[1].'="'.$set[$m[1]].'"';
      unset($set[$m[1]]);
    }
  }
  unset($line);
  foreach ($set as $k => $v) $lines[] = "$k=\"$v\"";
  $tmp = CFG.'.tmp';
  return file_put_contents($tmp, implode("\n", $lines)."\n") !== false && rename($tmp, CFG);
}

function valid($rule, $v) {
  switch ($rule[0]) {
    case 'enum': return in_array($v, $rule[1], true);
    case 'int': return preg_match('/^[0-9]+$/', $v) && $v >= $rule[1] && $v <= $rule[2];
    case 're': return (bool)preg_match($rule[1], $v);
    case 'color': return preg_match('/^([0-9]{1,3}) ([0-9]{1,3}) ([0-9]{1,3})$/', $v, $m) && max($m[1], $m[2], $m[3]) <= 255;
  }
  return false;
}

function running($script) {
  exec('pgrep -f '.escapeshellarg("^/bin/bash /usr/local/emhttp/plugins/ugreen-led-fan-ctl/scripts/$script\$"), $out, $rc);
  return $rc == 0;
}

function status() {
  exec('timeout 10 /usr/local/emhttp/plugins/ugreen-led-fan-ctl/scripts/ugreen-fan status 2>&1', $out, $rc);
  $s = ['ok' => $rc == 0, 'text' => implode("\n", $out)];
  $txt = $s['text'];
  if (preg_match('/^chip:\s+(.+)$/m', $txt, $m)) $s['chip'] = $m[1];
  preg_match_all('/^fan(\d):\s+(\d+) rpm, duty (\d+)% \((\w+)\)/m', $txt, $m, PREG_SET_ORDER);
  $s['fans'] = array_map(function ($f) { return ['n' => (int)$f[1], 'rpm' => (int)$f[2], 'duty' => (int)$f[3], 'ctrl' => $f[4]]; }, $m);
  if (preg_match('/^test:\s+(\d)$/m', $txt, $m)) $s['test'] = (int)$m[1];
  foreach (['cpu', 'hdds', 'ssds'] as $k) if (preg_match("/^$k:\s+(\d+) C/m", $txt, $m)) $s[$k] = (int)$m[1];
  $s['fan_daemon'] = running('ugreen-fan');
  $s['led_daemon'] = running('ugreen-leds');
  return $s;
}

// Unraid's disks (disks.ini, devs.ini) by device; boot, flash and NVMe (never in a bay) left out.
function disks() {
  $ini = (@parse_ini_file('/var/local/emhttp/disks.ini', true) ?: []) + (@parse_ini_file('/var/local/emhttp/devs.ini', true) ?: []);
  $out = [];
  foreach ($ini as $sec => $d) {
    if (empty($d['device']) || empty($d['id']) || in_array($d['transport'] ?? '', ['usb', 'mmc', 'nvme'])) continue;
    $name = $d['name'] ?? '';
    // pool members share the pool fullness (backup2 -> backup)
    $src = !empty($d['fsSize']) ? $d : ($ini[preg_replace('/[0-9]+$/', '', $name)] ?? []);
    $out[$d['device']] = ['dev' => $d['device'], 'id' => $d['id'], 'name' => $name,
      'temp' => $d['temp'] ?? '', 'down' => ($d['spundown'] ?? '') == '1',
      'full' => !empty($src['fsSize']) ? (int)round($src['fsUsed'] * 100 / $src['fsSize']) : null];
  }
  return $out;
}

// Bays from the LED daemon (/var/run/ugreen-leds.bays: led, device, detected device).
function bays() {
  $out = [];
  foreach (@file('/var/run/ugreen-leds.bays', FILE_IGNORE_NEW_LINES) ?: [] as $line) {
    [$led, $dev, $auto] = explode(' ', $line) + ['', '-', '-'];
    if (!preg_match('/^disk([1-8])$/', $led, $m)) continue;
    $out[] = ['bay' => (int)$m[1], 'dev' => $dev == '-' ? '' : $dev, 'auto' => $auto == '-' ? '' : $auto];
  }
  return $out;
}

$cmd = $_POST['cmd'] ?? '';
if ($cmd == 'get') reply(['settings' => read_cfg(), 'status' => status(), 'bays' => bays(), 'disks' => array_values(disks())]);
if ($cmd == 'status') reply(['status' => status()]);
if ($cmd == 'find') {
  // the LED daemon shows the rainbow once on this bay's LED
  $bay = $_POST['bay'] ?? '';
  if (!preg_match('/^[1-8]$/', $bay)) fail('Unknown bay');
  if (!running('ugreen-leds')) fail('The LED service is not running');
  if (file_put_contents('/var/run/ugreen-leds.find', "disk$bay ".(time() + 10)."\n") === false) fail('Cannot start Find');
  reply(['ok' => true]);
}
if ($cmd == 'test') {
  // a fan at full speed until stopped; runs in the background
  $fan = $_POST['fan'] ?? '';
  if (!preg_match('/^([1-5]|stop)$/', $fan)) fail('Unknown fan');
  exec('/usr/local/emhttp/plugins/ugreen-led-fan-ctl/scripts/ugreen-fan test '.$fan.' >/dev/null 2>&1 &');
  usleep(500000);
  reply(['status' => status()]);
}
if ($cmd == 'save') {
  $sec = $_POST['sec'] ?? '';
  if (!isset($KEYS[$sec])) fail('Unknown section');
  $vals = $_POST['vals'] ?? [];
  if (!is_array($vals)) fail('No values');
  $set = [];
  foreach ($KEYS[$sec] as $k => $rule) {
    if (!array_key_exists($k, $vals)) continue;
    $v = trim((string)$vals[$k]);
    if (!valid($rule, $v)) fail("Invalid value for $k: $v");
    $set[$k] = $v;
  }
  $all = $set + read_cfg();
  foreach ($PAIRS as [$lo, $hi, $what]) {
    if ((isset($set[$lo]) || isset($set[$hi])) && isset($all[$lo], $all[$hi]) && (int)$all[$lo] >= (int)$all[$hi])
      fail("$what: the first limit must be below the second");
  }
  if (!write_cfg($set)) fail('Cannot save settings');
  if ($sec == 'fan') exec('timeout 30 /usr/local/emhttp/plugins/ugreen-led-fan-ctl/scripts/ugreen-fan mode '.escapeshellarg($all['FAN_MODE'] ?? 'bios').' 2>&1', $out);
  else exec('/usr/local/emhttp/plugins/ugreen-led-fan-ctl/scripts/restart-leds 2>&1', $out);
  reply(['ok' => true, 'settings' => read_cfg()]);
}
fail('Unknown command');
