<?PHP
/* Run by update.php when Wi-Fi is saved under Network Settings > Wireless, before it
   writes wireless.cfg. That file only gets yes or no; access point is kept in ours. */
$ap_file = '/boot/config/plugins/wifi-ap/wifi-ap.cfg';
$ap_default = parse_ini_file("$docroot/plugins/wifi-ap/default.cfg");
$ap_cfg = (@parse_ini_file($ap_file) ?: []) + $ap_default;
$ap_on = ($_POST['WIFI'] ?? '') == 'ap';
// Never on and not wanted now: leave it all to Unraid.
if ($ap_on || $ap_cfg['ENABLED'] == 'yes') {
  if ($ap_on) {
    $ap_new = array_intersect_key((array)($_POST['AP'] ?? []), $ap_default);
    if (empty($ap_new['PASSPHRASE'])) unset($ap_new['PASSPHRASE']); // shown masked: blank keeps it
    $ap_cfg = $ap_new + $ap_cfg;
  }
  $ap_cfg['ENABLED'] = $ap_on ? 'yes' : 'no';
  $ap_text = '';
  foreach ($ap_cfg as $ap_key => $ap_value) $ap_text .= "$ap_key=\"$ap_value\"\n";
  @mkdir(dirname($ap_file), 0777, true);
  file_put_contents_atomic($ap_file, $ap_text);
  if ($ap_on) $_POST['WIFI'] = 'no';
  $_POST['#command'] = '/plugins/wifi-ap/scripts/rc.wifi-ap';
  // Unraid's own step only when its Wi-Fi is on or was: it has services drop our address
  // while we restart, and rpcbind and NFS then restart for nothing.
  $ap_old = $keys[$section]['WIFI'] ?? 'no';
  $_POST['#arg'] = in_array('yes', [$ap_old, $_POST['WIFI']]) ? [1 => 'apply', 2 => $_POST['WIFI']] : [1 => 'restart'];
}
unset($_POST['AP']);
?>
