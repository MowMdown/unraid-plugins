<?PHP
/* Status panel for the settings page, refreshed while the page is open. */
$s = json_decode(@file_get_contents('/var/run/wifi-ap/status.json') ?: '', true) ?: ['state' => 'stopped'];
$h = fn($v) => htmlspecialchars((string)$v);
switch ($s['state'] ?? '') {
case 'running':
  echo '<span class="green-text">On air</span>';
  if (!empty($s['channel'])) echo ' &ndash; ', $h($s['band']), ' GHz, channel ', $h($s['channel']), ', ', $h($s['width']), ' MHz wide, ', $h(['mixed' => 'WPA2/WPA3', 'wpa2' => 'WPA2', 'wpa3' => 'WPA3'][$s['security'] ?? ''] ?? '');
  if (!empty($s['address'])) echo '<br>Server address: ', $h($s['address']);
  break;
case 'starting': echo 'Starting&hellip;'; break;
case 'disabled': echo 'Turned off'; break;
case 'error':    echo '<span class="red-text">Not working:</span> ', $h($s['message'] ?? ''); break;
default:         echo 'Stopped';
}
if (!empty($s['needs_region'])) {
  echo '<br>For 5 GHz, set the Regulatory region above.';
}
if (!empty($s['unreachable'])) {
  echo '<br><span class="orange-text">Not reachable over this network:</span> ', $h(implode(', ', $s['unreachable'])),
    '. Turn on "Host access to custom networks" in Settings &gt; Docker.';
}
?>
