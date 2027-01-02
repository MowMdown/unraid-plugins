<?php
// Sanoid: a zfs pool can leave its snapshots to sanoid, which scripts/autosanoid runs.
// Snapshot schedules then skip that pool; copies stay with their replication.

const SANOID_CONF = '/etc/sanoid/sanoid.conf';
const SANOID_CRON = '*/15 * * * *';
// Used when sanoid.defaults.conf can't be read.
const SANOID_DEFAULTS = ['hourly' => 48, 'daily' => 90, 'monthly' => 6, 'autosnap' => 'yes', 'autoprune' => 'yes'];

// The settings sanoid 2.3 knows, for the same case.
const SANOID_KEYS = 'path recursive use_template process_children_only skip_children pre_snapshot_script '
  . 'post_snapshot_script pre_pruning_script pruning_script script_timeout '
  . 'no_inconsistent_snapshot force_post_snapshot_script frequent_period autoprune frequently '
  . 'hourly daily weekly monthly yearly prune_defer autosnap hourly_min daily_hour daily_min '
  . 'weekly_wday weekly_hour weekly_min monthly_mday monthly_hour monthly_min yearly_mon '
  . 'yearly_mday yearly_hour yearly_min monitor monitor_dont_warn monitor_dont_crit '
  . 'frequently_warn frequently_crit hourly_warn hourly_crit daily_warn daily_crit weekly_warn '
  . 'weekly_crit monthly_warn monthly_crit yearly_warn yearly_crit capacity_warn capacity_crit ';

// Whether sanoid takes the snapshots of $pool.
function isSanoidPool($pool, $pools) {
  return ($pools[$pool]['fs'] ?? '') == 'zfs' && in_array($pool, readSettings()['sanoid'], true);
}

// The file always has this name: sanoid takes a folder.
function isSanoidPath($path) {
  return (bool)preg_match('#^/[^\0\n]*sanoid\.conf$#D', $path) && basename($path) == 'sanoid.conf' && !preg_match('#(^|/)\.\.?(/|$)#', $path);
}

// Write the crontab line of sanoid, or delete it when no pool uses it.
function writeSanoidCron() {
  $settings = readSettings();
  return writeCronFile('sanoid', $settings['sanoid'] && $settings['sanoid_cron'] !== '' ? [[$settings['sanoid_cron'], 'autosanoid']] : []);
}

// Read a file in sanoid's format: section => [key => value]. The first of two equal keys counts.
function parseIniSections($text) {
  $sections = [];
  $section = null;
  foreach (preg_split('/\r\n|\r|\n/', $text) as $i => $line) {
    $line = trim($line);
    if ($line === '' || $line[0] == '#' || $line[0] == ';') continue;
    if (preg_match('/^\[\s*(.+?)\s*\]$/', $line, $match)) {
      $section = $match[1];
      $sections[$section] ??= [];
    } elseif ($section !== null && preg_match('/^([^=]+?)\s*=\s*(.*)$/', $line, $match)) $sections[$section][$match[1]] ??= $match[2];
    else throw new RuntimeException('line '.($i + 1).' is not understood');
  }
  return $sections;
}

// Read [template_default] from sanoid.defaults.conf, or null.
function readSanoidDefaults($path) {
  try { return parseIniSections((string)@file_get_contents(dirname($path).'/sanoid.defaults.conf'))['template_default'] ?? null; }
  catch (RuntimeException) { return null; }
}

// Throw what would stop sanoid from reading $text.
function checkSanoidConfig($text, $path) {
  $knownKeys = readSanoidDefaults($path) ?? array_flip(explode(' ', trim(SANOID_KEYS)));
  $sections = parseIniSections($text);
  foreach ($sections as $section => $values) {
    foreach ($values as $key => $value) if (!array_key_exists($key, $knownKeys)) throw new RuntimeException("[$section] sets $key, which sanoid does not know");
    foreach (preg_split('/\s*,\s*/', trim($values['use_template'] ?? ''), -1, PREG_SPLIT_NO_EMPTY) as $template)
      if (!isset($sections["template_$template"])) throw new RuntimeException("[$section] uses template $template, but there is no [template_$template]");
  }
}

function readSanoidConfig($path) {
  if (!is_file($path)) throw new RuntimeException("$path is not there");
  if (filesize($path) > 1 << 20) throw new RuntimeException("$path is too big");
  $text = @file_get_contents($path);
  if ($text === false) throw new RuntimeException("$path cannot be read");
  return $text;
}

// Save sanoid.conf in one step, as sanoid may read it any minute. A link stays a link.
function writeSanoidConfig($path, $text) {
  $filePath = realpath($path);
  $tempPath = "$filePath.snapshot-browser";
  $isSaved = $filePath && @file_put_contents($tempPath, $text) === strlen($text);
  if ($isSaved) {
    @chmod($tempPath, fileperms($filePath) & 0777);
    @chown($tempPath, fileowner($filePath));
    @chgrp($tempPath, filegroup($filePath));
    $isSaved = @rename($tempPath, $filePath);
  }
  if ($isSaved) return;
  @unlink($tempPath);
  throw new RuntimeException("Cannot save $path");
}

// Where sanoid is, null when not installed.
function findSanoid() {
  foreach (['/usr/local/sbin', '/usr/local/bin', '/usr/sbin', '/usr/bin'] as $folderPath) if (is_executable("$folderPath/sanoid")) return "$folderPath/sanoid";
  return null;
}

// Ask sanoid what it would do now, with a cache and locks of its own: [exit code, text].
function previewSanoid($path) {
  $sanoidPath = findSanoid();
  if (!$sanoidPath) throw new RuntimeException('sanoid is not installed');
  $tempPath = trim(runOrFail(['mktemp', '-d', '/tmp/snapshot-browser-sanoid.XXXXXX']));
  [$exitCode, $output, $errorText] = runCommand(['timeout', '60', $sanoidPath, '--configdir', dirname($path), '--cache-dir', "$tempPath/cache",
    '--run-dir', "$tempPath/run", '--take-snapshots', '--prune-snapshots', '--readonly', '--verbose']);
  runCommand(['rm', '-rf', $tempPath]);
  if ($exitCode == 124) $errorText .= "\nsanoid took more than a minute and was stopped";
  return [$exitCode, formatSanoidOutput("$output\n$errorText") ?: 'Nothing to take or prune now'];
}
// Rewrite what sanoid printed in autosnap's words.
function formatSanoidOutput($output) {
  $lines = [];
  foreach (explode("\n", $output) as $line) {
    $line = trim($line);
    if (preg_match('/^taking snapshot ([^@]+)@(\S+)(.*)$/', $line, $match)) $lines[] = "$match[1]: take $match[2]$match[3]";
    elseif (preg_match('/^INFO: pruning ([^@\s]+)@(\S+)/', $line, $match)) $lines[] = "$match[1]: prune $match[2]";
    elseif ($line !== '' && !preg_match('/^INFO: (taking|pruning) snapshots|^INFO: .*cache/', $line)) $lines[] = $line;
  }
  return implode("\n", $lines);
}
// Let sanoid take and prune: [exit code, text].
function runSanoid($path) {
  [$exitCode, $output] = runCommand(['bash', '-c', 'exec "$@" 2>&1', 'sanoid', findSanoid(), '--configdir', dirname($path), '--cron', '--verbose']);
  return [$exitCode, formatSanoidOutput($output)];
}

// List the pools sanoid.conf covers that aren't left to sanoid: both would prune them.
function listExtraPools($path, $pickedPools, $pools) {
  $extraPools = [];
  foreach ($pools as $otherPool => $poolInfo) {
    if ($poolInfo['fs'] != 'zfs' || in_array($otherPool, $pickedPools, true)) continue;
    $datasets = splitLines(runOrFail(['zfs', 'list', '-H', '-o', 'name', '-t', 'filesystem,volume', '-r', $poolInfo['z']]));
    if (array_filter(readSanoidPolicies($datasets, $path), fn($policy) => !$policy['off'])) $extraPools[] = $otherPool;
  }
  return $extraPools;
}

// Read the policy of each dataset from sanoid.conf: name => [name, keep, off, prune, by].
function readSanoidPolicies($datasets, $path = null) {
  $path ??= readSettings()['sanoid_conf'];
  $text = readSanoidConfig($path);
  try { $sections = parseIniSections($text); }
  catch (RuntimeException $error) { throw new RuntimeException("$path: ".$error->getMessage()); }
  return resolveSanoidPolicies($sections, readSanoidDefaults($path) ?? SANOID_DEFAULTS, $datasets);
}

// Work out each dataset's settings in sanoid's order: defaults, templates, its own, then its children.
function resolveSanoidPolicies($sections, $defaults, $datasets) {
  $isYes = fn($value) => in_array(strtolower((string)$value), ['1', 'true', 'yes', 'on'], true);
  // Not handed down.
  $dropOptions = fn($values) => array_diff_key($values, array_flip(['use_template', 'recursive', 'skip_children', 'process_children_only', 'path']));
  $valuesByDataset = [];
  foreach ($sections as $section => $sectionValues) {
    $section = (string)$section;
    if (strpos($section, 'template_') === 0) continue;
    $path = ($sectionValues['path'] ?? '') !== '' ? $sectionValues['path'] : $section;
    $itemValues = $valuesByDataset[$path] ?? $dropOptions($sections['template_default'] ?? []) + $dropOptions($defaults) + ['template' => ''];
    $templates = array_filter(preg_split('/\s*,\s*/', trim($sectionValues['use_template'] ?? '')), 'strlen');
    $isChildrenOnly = $itemValues['children_only'] ?? $isYes($sections['template_default']['process_children_only'] ?? $defaults['process_children_only'] ?? '');
    foreach ($templates as $template) {
      $itemValues = $dropOptions($sections["template_$template"] ?? []) + $itemValues;
      $childrenOnlyValue = $sections["template_$template"]['process_children_only'] ?? null;
      if ($childrenOnlyValue !== null) $isChildrenOnly = $isYes($childrenOnlyValue);
    }
    $itemValues = $dropOptions($sectionValues) + $itemValues;
    if ($templates) $itemValues['template'] = implode(', ', $templates);
    // Taken with its parent (recursive = zfs).
    $itemValues['taken'] = !empty($itemValues['with_parent']) || $isYes($itemValues['autosnap'] ?? '');
    $valuesByDataset[$path] = ['children_only' => isset($sectionValues['process_children_only']) ? $isYes($sectionValues['process_children_only']) : $isChildrenOnly] + $itemValues;

    $recursive = $sectionValues['recursive'] ?? '';
    $isZfsRecursive = stripos($recursive, 'zfs') !== false;
    $isSkippingParent = !$isZfsRecursive && $isYes($sectionValues['skip_children'] ?? '');
    if (!$isZfsRecursive && !$isSkippingParent && !$isYes($recursive)) continue;
    foreach ($datasets as $dataset) {
      if (strpos($dataset, "$path/") !== 0) continue;
      if ($isSkippingParent) unset($valuesByDataset[$dataset]);
      else $valuesByDataset[$dataset] = ['with_parent' => $isZfsRecursive && $itemValues['taken'], 'children_only' => $valuesByDataset[$dataset]['children_only'] ?? false] + $itemValues;
    }
  }
  $policies = [];
  foreach ($datasets as $dataset) {
    $itemValues = $valuesByDataset[$dataset] ?? null;
    if (!$itemValues || $itemValues['children_only']) continue;
    $isPruned = $isYes($itemValues['autoprune'] ?? '');
    $policies[$dataset] = ['name' => $itemValues['template'] === '' ? 'sanoid.conf' : $itemValues['template'],
      'keep' => parseKeepCounts(['frequent' => $itemValues['frequently'] ?? 0] + $itemValues),
      'off' => !$itemValues['taken'] && !$isPruned, 'prune' => $isPruned, 'by' => 'sanoid'];
  }
  return $policies;
}
