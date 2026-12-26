<?php
// Sanoid: a zfs pool can leave taking and pruning its snapshots to sanoid,
// which the user installs and scripts/autosanoid runs. Snapshot schedules then
// skip that pool, and its tables show what sanoid.conf keeps. That file is only
// written by its editor on the Schedules tab. Part of lib.php.
// Received copies stay with their replication schedule, as on any pool.

const SANOID_CONF = '/etc/sanoid/sanoid.conf';
const SANOID_CRON = '*/15 * * * *';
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

// CRON_LIMITS: minute, hour, day, month and weekday (0 and 7 are Sunday).
const CRON_LIMITS = [[0, 59], [0, 23], [1, 31], [1, 12], [0, 7]];

// cron_ok: five fields of numbers, * / - and , (cronOk in schedules.js is the
// same). Strict, as one bad line could cost the server its whole crontab.
function cron_ok($when) {
  $fields = explode(' ', $when);
  if (count($fields) != 5) return false;
  foreach (CRON_LIMITS as $i => [$min, $max]) {
    foreach (explode(',', $fields[$i]) as $part) {
      if (!preg_match('#^(?:\*|(\d{1,2})(?:-(\d{1,2}))?)(?:/(\d{1,2}))?$#D', $part, $m, PREG_UNMATCHED_AS_NULL)) return false;
      [, $from, $to, $step] = $m + [null, null, null, null];
      if ($from !== null && ($from < $min || ($to ?? $from) > $max || ($to ?? $from) < $from)) return false;
      if ($step !== null && ($step < 1 || ($from !== null && $to === null))) return false;
    }
  }
  return true;
}

// cron_days gives $when with Sunday as 0 only: not every cron takes 7, least of
// all in a range (5-7 becomes 0,5,6).
function cron_days($when) {
  $fields = explode(' ', $when);
  if (strpos(preg_replace('#/\d+#', '', $fields[4]), '7') === false) return $when;
  $days = [];
  foreach (explode(',', $fields[4]) as $part) {
    [$range, $step] = explode('/', $part) + [1 => 1];
    [$from, $to] = $range == '*' ? [0, 6] : explode('-', $range) + [1 => $range];
    for ($d = (int)$from; $d <= (int)$to; $d += (int)$step) $days[$d % 7] = $d % 7;
  }
  sort($days);
  $fields[4] = implode(',', $days);
  return implode(' ', $fields);
}

// cron_times lists what each field of a good one stands for.
function cron_times($when) {
  $times = [];
  foreach (explode(' ', cron_days($when)) as $i => $field) {
    $all = [];
    foreach (explode(',', $field) as $part) {
      [$range, $step] = explode('/', $part) + [1 => 1];
      [$from, $to] = $range == '*' ? CRON_LIMITS[$i] : explode('-', $range) + [1 => $range];
      for ($n = (int)$from; $n <= (int)$to; $n += (int)$step) $all[$n] = $n;
    }
    sort($all);
    $times[] = $all;
  }
  return $times;
}
// check_ok: one the schedules may be checked on, 5 minutes or more between two runs (tooOften
// in schedules.js is the same).
function check_ok($when) {
  if (!cron_ok($when)) return false;
  $minutes = cron_times($when)[0];
  foreach ($minutes as $i => $minute) if (($minutes[$i + 1] ?? $minutes[0] + 60) - $minute < 5) return false;
  return true;
}
// cron_last is the last time it came, up to $t; 0 when it never does (February 31).
function cron_last($when, $t) {
  [$minutes, $hours, $dates, $months, $weekdays] = cron_times($when);
  $fields = explode(' ', $when);
  // With both a day and a weekday, cron takes either.
  $either = $fields[2][0] != '*' && $fields[4][0] != '*';
  [$y, $m, $d] = array_map('intval', explode('-', date('Y-n-j', $t)));
  for ($back = 0; $back <= 8 * 366; $back++) {  // February 29 can be 8 years apart
    [$month, $date, $weekday] = array_map('intval', explode(' ', date('n j w', mktime(12, 0, 0, $m, $d - $back, $y))));
    $onDate = in_array($date, $dates, true);
    $onDay = in_array($weekday, $weekdays, true);
    if (!in_array($month, $months, true) || !($onDate && $onDay || $either && ($onDate || $onDay))) continue;
    foreach (array_reverse($hours) as $hour)
      foreach (array_reverse($minutes) as $minute)
        if (($at = mktime($hour, $minute, 0, $m, $d - $back, $y)) <= $t) return $at;
  }
  return 0;
}
// cron_period is the period closest to how often it comes.
function cron_period($when) {
  [$minutes, $hours, $dates, , $weekdays] = cron_times($when);
  $fields = explode(' ', $when);
  if (count($minutes) > 1) return 'frequent';
  if (count($hours) > 1) return 'hourly';
  if (count($weekdays) == 1 && $fields[2] == '*') return 'weekly';
  if (count($dates) == 1 && $fields[4] == '*') return 'monthly';
  return 'daily';
}

// check_cron_file writes the cron line of the scheduled snapshots, then replications: on the
// cron schedule of Policy Engine, every 15 minutes without one. Replication goes on in the
// background: cron skips a line whose last run is still going, and a long send must not hold
// up snapshots.
function check_cron_file() {
  $when = cron_days(settings()['sanoid_cron'] ?: SANOID_CRON);
  [$snap, $repl] = array_map(fn($s) => SCRIPTS."/$s --quiet >/dev/null 2>&1", ['autosnap', 'autorepl']);
  $text = "# snapshot-browser scheduled snapshots\n$when $snap; $repl &\n";
  return @file_put_contents(CONFIG.'/snapshot-browser.cron', $text) === strlen($text);
}
// sanoid_cron_file writes the cron line that runs sanoid, there only while a
// pool is left to it and there is a cron schedule.
function sanoid_cron_file() {
  $set = settings();
  return cron_file('sanoid', $set['sanoid'] && $set['sanoid_cron'] !== '' ? [[$set['sanoid_cron'], 'autosanoid']] : []);
}
// cron_file writes $name.cron with $lines, each [cron schedule, script with its
// options], or removes it when there are none. update_cron puts it in the crontab.
function cron_file($name, $lines) {
  $file = CONFIG."/$name.cron";
  if (!$lines) return !file_exists($file) || @unlink($file);
  $text = "# snapshot-browser runs $name\n";
  foreach ($lines as [$when, $script]) $text .= cron_days($when).' '.SCRIPTS."/$script --quiet >/dev/null 2>&1\n";
  return @file_put_contents($file, $text) === strlen($text);
}
// update_cron: with bash, as Unraid's script has no valid #! line to start it by.
function update_cron() {
  if (run(['bash', '/usr/local/sbin/update_cron'])[0] != 0) fail('Saved, but the crontab could not be updated');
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
  catch (RuntimeException) { return null; }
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

// sanoid_bin: where sanoid is, or null when it isn't installed.
function sanoid_bin() {
  foreach (['/usr/local/sbin', '/usr/local/bin', '/usr/sbin', '/usr/bin'] as $d) if (is_executable("$d/sanoid")) return "$d/sanoid";
  return null;
}

// sanoid_preview asks sanoid what a run now would do: [exit code, text]. With
// --readonly it changes nothing and runs no scripts; its cache and locks go in
// a folder of their own, so a run of sanoid itself never meets them.
function sanoid_preview($path) {
  $sanoid = sanoid_bin();
  if (!$sanoid) throw new RuntimeException('sanoid is not installed');
  $tmp = trim(must(['mktemp', '-d', '/tmp/snapshot-browser-sanoid.XXXXXX']));
  [$rc, $out, $err] = run(['timeout', '60', $sanoid, '--configdir', dirname($path), '--cache-dir', "$tmp/cache",
    '--run-dir', "$tmp/run", '--take-snapshots', '--prune-snapshots', '--readonly', '--verbose']);
  run(['rm', '-rf', $tmp]);
  if ($rc == 124) $err .= "\nsanoid took more than a minute and was stopped";
  return [$rc, sanoid_said("$out\n$err") ?: 'Nothing to take or prune now'];
}
// sanoid_said puts what sanoid printed as autosnap says it, leaving out its
// notes on its own cache.
function sanoid_said($out) {
  $said = [];
  foreach (explode("\n", $out) as $l) {
    $l = trim($l);
    if (preg_match('/^taking snapshot ([^@]+)@(\S+)(.*)$/', $l, $m)) $said[] = "$m[1]: take $m[2]$m[3]";
    elseif (preg_match('/^INFO: pruning ([^@\s]+)@(\S+)/', $l, $m)) $said[] = "$m[1]: prune $m[2]";
    elseif ($l !== '' && !preg_match('/^INFO: (taking|pruning) snapshots|^INFO: .*cache/', $l)) $said[] = $l;
  }
  return implode("\n", $said);
}
// sanoid_run lets sanoid take and prune what is due: [exit code, text].
function sanoid_run($path) {
  [$rc, $out] = run(['bash', '-c', 'exec "$@" 2>&1', 'sanoid', sanoid_bin(), '--configdir', dirname($path), '--cron', '--verbose']);
  return [$rc, sanoid_said($out)];
}

// sanoid_strays: the mounted zfs pools not in $picked that the sanoid.conf at
// $path covers too. Sanoid and the schedules here would both prune them.
function sanoid_strays($path, $picked, $pools) {
  $strays = [];
  foreach ($pools as $id => $p) {
    if ($p['fs'] != 'zfs' || in_array($id, $picked, true)) continue;
    $datasets = lines(must(['zfs', 'list', '-H', '-o', 'name', '-t', 'filesystem,volume', '-r', $p['z']]));
    if (array_filter(sanoid_policies($datasets, $path), fn($policy) => !$policy['off'])) $strays[] = $id;
  }
  return $strays;
}

// sanoid_policies gives what sanoid.conf says of $datasets (full names, those
// there are): name => [name (the templates used), keep, off (neither taken nor
// pruned), prune, by]. Throws when it can't be read.
function sanoid_policies($datasets, $path = null) {
  $path ??= settings()['sanoid_conf'];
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
