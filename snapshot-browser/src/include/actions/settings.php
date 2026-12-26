<?php
// Pools and settings. Included by actions.php before any pool is picked.
switch ($cmd) {
case 'pools':
  // Pools and drives (Unassigned Devices under disks/) together, by name, as
  // the table shows them.
  $ids = array_keys($pools);
  usort($ids, fn($a, $b) => strnatcasecmp(basename($a), basename($b)));
  reply(['pools' => $ids, 'settings' => settings()]);

case 'settings':
  // Exclusions: what the tables and recursive schedules leave out.
  $hide = array_filter(array_map('trim', explode("\n", $_POST['hide'] ?? '')), 'strlen');
  $set = ['hide_docker' => !empty($_POST['hide_docker']), 'hide' => array_values($hide)] + settings();
  if (!save_settings($set)) fail('Cannot save settings');
  reply(['ok' => true, 'settings' => $set]);

case 'destructive':
  // Destructive mode: Delete, Rollback and the properties show, and are allowed.
  $set = ['destructive' => !empty($_POST['on'])] + settings();
  if (!save_settings($set)) fail('Cannot save settings');
  reply(['ok' => true, 'destructive' => $set['destructive']]);

case 'onmain':
  // Show on Main: the line under each pool there (MainPools.page).
  if (!save_settings(['main' => !empty($_POST['on'])] + settings())) fail('Cannot save settings');
  reply(['ok' => true]);
}
