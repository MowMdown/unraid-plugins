<?PHP
/* For the footer icon: is the access point on air, and with how many devices. */
$s = json_decode(@file_get_contents('/var/run/wifi-ap/status.json') ?: '', true) ?: [];
header('Content-Type: application/json');
echo json_encode(['on' => ($s['state'] ?? '') == 'running', 'devices' => count($s['clients'] ?? [])]);
?>
