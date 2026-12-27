<?PHP
/* Rows of the Connected Devices tab, refreshed while the page is open. */
$s = json_decode(@file_get_contents('/var/run/wifi-ap/status.json') ?: '', true) ?: [];
$h = fn($v) => htmlspecialchars((string)$v);
$on = ($s['state'] ?? '') == 'running';
$clients = $on ? $s['clients'] ?? [] : [];
if (!$clients) echo '<tr><td colspan="5">', $on ? 'No devices connected' : 'The access point is not on air', '</td></tr>';
foreach ($clients as $c) {
  $signal = $c['signal'] ?? 0;
  $quality = $signal >= -60 ? 'Good' : ($signal >= -72 ? 'Fair' : 'Weak');
  $min = isset($c['joined']) ? max(0, intdiv(time() - $c['joined'], 60)) : null;
  $for = $min === null ? '' : ($min < 1 ? 'Under a minute' : ($min < 60 ? "$min min" : intdiv($min, 60).' h '.($min % 60).' min'));
  echo '<tr><td>', $h($c['name'] ?: 'Unknown'), '</td><td>', $h($c['ip'] ?: 'Unknown'), '</td><td>', $h($c['mac']), '</td><td>',
    $signal ? "$quality ($signal dBm)" : '', '</td><td>', $for, '</td></tr>';
}
?>
