<?php
// Sanoid: a zfs pool can leave taking and pruning its snapshots to sanoid,
// which the user installs and runs. Snapshot schedules then skip that pool,
// and its tables show what sanoid.conf keeps. That file is only written by its
// editor on the Schedules tab. Part of lib.php.
// Received copies stay with their replication schedule, as on any pool.

const SANOID_CONF = '/etc/sanoid/sanoid.conf';
// What sanoid goes by when sanoid.defaults.conf (beside sanoid.conf) can't be
// read: the values it comes with.
const SANOID_DEFAULTS = ['hourly' => 48, 'daily' => 90, 'monthly' => 6, 'autosnap' => 'yes', 'autoprune' => 'yes'];

// The settings sanoid 2.3 knows, for when that file can't be read either.
const SANOID_KEYS = 'path recursive use_template process_children_only skip_children pre_snapshot_script '
  . 'post_snapshot_script pre_pruning_script pruning_script script_timeout '
  . 'no_inconsistent_snapshot force_post_snapshot_script frequent_period autoprune frequently '
  . 'hourly daily weekly monthly yearly prune_defer autosnap hourly_min daily_hour daily_min '
  . 'weekly_wday weekly_hour weekly_min monthly_mday monthly_hour monthly_min yearly_mon '
  . 'yearly_mday yearly_hour yearly_min monitor monitor_dont_warn monitor_dont_crit '
  . 'frequently_warn frequently_crit hourly_warn hourly_crit daily_warn daily_crit weekly_warn '
  . 'weekly_crit monthly_warn monthly_crit yearly_warn yearly_crit capacity_warn capacity_crit ';

// by_sanoid: sanoid takes and prunes the snapshots of $pool.
function by_sanoid($pool, $pools) {
  return ($pools[$pool]['fs'] ?? '') == 'zfs' && in_array($pool, settings()['sanoid'], true);
}

// sanoid_conf_ok: a path sanoid.conf can be read from. Sanoid takes a folder
// (--configdir), so the file always has this name.
function sanoid_conf_ok($path) {
  return (bool)preg_match('#^/[^\0\n]*sanoid\.conf$#D', $path) && basename($path) == 'sanoid.conf' && !preg_match('#(^|/)\.\.?(/|$)#', $path);
}

// ini_sections reads the kind of file sanoid uses: section => [key => value],
// in the order they are in. As there, the first of two equal keys counts.
function ini_sections($text) {
  $sections = [];
  $in = null;
  foreach (preg_split('/\r\n|\r|\n/', $text) as $i => $l) {
    $l = trim($l);
    if ($l === '' || $l[0] == '#' || $l[0] == ';') continue;
    if (preg_match('/^\[\s*(.+?)\s*\]$/', $l, $m)) {
      $in = $m[1];
      $sections[$in] ??= [];
    } elseif ($in !== null && preg_match('/^([^=]+?)\s*=\s*(.*)$/', $l, $m)) $sections[$in][$m[1]] ??= $m[2];
    else throw new RuntimeException('line '.($i + 1).' is not understood');
  }
  return $sections;
}

// sanoid_defaults: the [template_default] of the sanoid.defaults.conf beside
// $path, or null.
function sanoid_defaults($path) {
  try { return ini_sections((string)@file_get_contents(dirname($path).'/sanoid.defaults.conf'))['template_default'] ?? null; }
  catch (RuntimeException $e) { return null; }
}

// sanoid_check throws what would stop sanoid from running with $text as its
// sanoid.conf ($path): a line it can't read, or a setting it doesn't know.
function sanoid_check($text, $path) {
  $known = sanoid_defaults($path) ?? array_flip(explode(' ', trim(SANOID_KEYS)));
  $sections = ini_sections($text);
  foreach ($sections as $section => $values) {
    foreach ($values as $key => $value) if (!array_key_exists($key, $known)) throw new RuntimeException("[$section] sets $key, which sanoid does not know");
    foreach (preg_split('/\s*,\s*/', trim($values['use_template'] ?? ''), -1, PREG_SPLIT_NO_EMPTY) as $t)
      if (!isset($sections["template_$t"])) throw new RuntimeException("[$section] uses template $t, but there is no [template_$t]");
  }
}

// sanoid_read gives the text of sanoid.conf, or throws.
function sanoid_read($path) {
  if (!is_file($path)) throw new RuntimeException("$path is not there");
  if (filesize($path) > 1 << 20) throw new RuntimeException("$path is too big");
  $text = @file_get_contents($path);
  if ($text === false) throw new RuntimeException("$path cannot be read");
  return $text;
}

// sanoid_write puts $text in sanoid.conf all at once, as sanoid may read it any
// minute. A link stays one: the file it leads to is replaced.
function sanoid_write($path, $text) {
  $file = realpath($path);
  $new = "$file.snapshot-browser";
  $ok = $file && @file_put_contents($new, $text) === strlen($text);
  if ($ok) {
    @chmod($new, fileperms($file) & 0777);
    @chown($new, fileowner($file));
    @chgrp($new, filegroup($file));
    $ok = @rename($new, $file);
  }
  if ($ok) return;
  @unlink($new);
  throw new RuntimeException("Cannot save $path");
}

// sanoid_policies gives what sanoid.conf says of $datasets (full names, those
// there are): name => [name (the templates used), keep, off (neither taken nor
// pruned), prune, by]. Throws when it can't be read.
function sanoid_policies($datasets) {
  $path = settings()['sanoid_conf'];
  $text = sanoid_read($path);
  try { $ini = ini_sections($text); }
  catch (RuntimeException $e) { throw new RuntimeException("$path: ".$e->getMessage()); }
  return sanoid_resolve($ini, sanoid_defaults($path) ?? SANOID_DEFAULTS, $datasets);
}

// sanoid_resolve does what sanoid's own init does: sections in order, each from
// the defaults, its templates and its own values, then handed down to what is
// inside it. A later section for one of those changes only what it sets.
function sanoid_resolve($ini, $defaults, $datasets) {
  $yes = fn($v) => in_array(strtolower((string)$v), ['1', 'true', 'yes', 'on'], true);
  // Not taken from a template, nor handed down.
  $plain = fn($values) => array_diff_key($values, array_flip(['use_template', 'recursive', 'skip_children', 'process_children_only', 'path']));
  $config = [];
  foreach ($ini as $section => $own) {
    $section = (string)$section;
    if (strpos($section, 'template_') === 0) continue;
    $path = ($own['path'] ?? '') !== '' ? $own['path'] : $section;
    $c = $config[$path] ?? $plain($ini['template_default'] ?? []) + $plain($defaults) + ['template' => ''];
    $used = array_filter(preg_split('/\s*,\s*/', trim($own['use_template'] ?? '')), 'strlen');
    // Its own, a template's, or what an earlier section or the defaults said.
    $only = $c['children_only'] ?? $yes($ini['template_default']['process_children_only'] ?? $defaults['process_children_only'] ?? '');
    foreach ($used as $t) {
      $c = $plain($ini["template_$t"] ?? []) + $c;
      $set = $ini["template_$t"]['process_children_only'] ?? null;
      if ($set !== null) $only = $yes($set);
    }
    $c = $plain($own) + $c;
    if ($used) $c['template'] = implode(', ', $used);
    // Taken with its parent's (recursive = zfs), whatever autosnap says here.
    $c['taken'] = !empty($c['with_parent']) || $yes($c['autosnap'] ?? '');
    $config[$path] = ['children_only' => isset($own['process_children_only']) ? $yes($own['process_children_only']) : $only] + $c;

    $recursive = $own['recursive'] ?? '';
    $zfs = stripos($recursive, 'zfs') !== false;
    $skip = !$zfs && $yes($own['skip_children'] ?? '');
    if (!$zfs && !$skip && !$yes($recursive)) continue;
    foreach ($datasets as $ds) {
      if (strpos($ds, "$path/") !== 0) continue;
      if ($skip) unset($config[$ds]);
      else $config[$ds] = ['with_parent' => $zfs && $c['taken'], 'children_only' => $config[$ds]['children_only'] ?? false] + $c;
    }
  }
  $policies = [];
  foreach ($datasets as $ds) {
    $c = $config[$ds] ?? null;
    if (!$c || $c['children_only']) continue;
    $prune = $yes($c['autoprune'] ?? '');
    $policies[$ds] = ['name' => $c['template'] === '' ? 'sanoid.conf' : $c['template'],
      'keep' => keep_counts(['frequent' => $c['frequently'] ?? 0] + $c),
      'off' => !$c['taken'] && !$prune, 'prune' => $prune, 'by' => 'sanoid'];
  }
  return $policies;
}
