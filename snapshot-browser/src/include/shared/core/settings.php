<?php
// The settings the pages save. lib.php reads them.

function pageSettings($request) {
  ['cmd' => $command, 'pools' => $pools] = $request;
  switch ($command) {
  case 'pools':
    // By name, as the tables show them.
    $poolNames = array_keys($pools);
    usort($poolNames, fn($a, $b) => strnatcasecmp(basename($a), basename($b)));
    sendReply(['pools' => $poolNames, 'settings' => readSettings()]);

  case 'settings':
    $hiddenPatterns = array_filter(array_map('trim', explode("\n", $_POST['hide'] ?? '')), 'strlen');
    $settings = ['hide_docker' => !empty($_POST['hide_docker']), 'hide' => array_values($hiddenPatterns)] + readSettings();
    if (!writeSettings($settings)) failWithError('Cannot save settings');
    sendReply(['ok' => true, 'settings' => $settings]);

  case 'destructive':
    $settings = ['destructive' => !empty($_POST['on'])] + readSettings();
    if (!writeSettings($settings)) failWithError('Cannot save settings');
    sendReply(['ok' => true, 'destructive' => $settings['destructive']]);

  case 'onmain':
    if (!writeSettings(['main' => !empty($_POST['on'])] + readSettings())) failWithError('Cannot save settings');
    sendReply(['ok' => true]);
  }
}
