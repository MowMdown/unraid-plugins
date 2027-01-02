<?php
// Load a page's css and js once each, with common.js.
function sbLoadAssets(...$names) {
  static $loaded = [];
  $plugin = '/plugins/snapshot-browser';
  foreach (array_diff(['common', ...$names], $loaded) as $name) {
    $loaded[] = $name;
    $style = "$plugin/styles/$name.css";
    $script = "$plugin/javascript/$name.js";
    if (is_file("/usr/local/emhttp$style")) echo '<link type="text/css" rel="stylesheet" href="', autov($style, true), "\">\n";
    if (is_file("/usr/local/emhttp$script")) echo '<script src="', autov($script, true), "\"></script>\n";
  }
}

// The pool tables: one pool ($name), or all of them on one page ($isMulti).
function sbPoolTable($isMulti, $name = '') { ?>
<div id="sb-root" data-pool="<?=$isMulti ? '' : htmlspecialchars($name)?>">
<div class="sb-bar">
<input type="button" class="sb-add" value="+Add" disabled>
<input type="button" class="sb-refresh" value="Refresh">
<?php if ($isMulti):?><label class="sb-fold" title="Refreshes every 5 seconds"><input type="checkbox" class="sb-auto"> Auto-refresh</label><?php endif?>
<label class="sb-fold" title="Lists the plain folders inside each one, to convert"><input type="checkbox" class="sb-folders"> Show folders</label>
<label class="sb-fold sb-nestl" style="display:none" title="Each subvolume's snapshots under it, like zfs; .snapshots keeps only the pool's own"><input type="checkbox" class="sb-nest"> Relative (btrfs only)</label>
<?php if ($isMulti):?><label class="sb-fold" title="Lists the subvolumes or datasets of each pool and array disk on the Main page, collapsed"><input type="checkbox" class="sb-onmain"> Show on Main</label><?php endif?>
<label class="sb-destr" title="Shows Delete, Rollback and properties"><input type="checkbox" class="sb-destructive"> Destructive mode</label>
</div>
<table class="unraid sb-table">
<colgroup><col class="c-cb"><col class="c-name"><col class="c-repl"><col class="c-int"><col class="c-fs"><col class="c-type"><col class="c-used"><col class="c-snaps"><col class="c-created"><col class="c-act"></colgroup>
<thead><tr>
<td class="sb-cb"><input type="checkbox" class="sb-all" title="Select all"></td>
<td>Name</td><td>Replication</td><td>Interval</td><td>Filesystem</td><td>Type</td><td>Used</td><td>Snapshots</td><td>Created</td><td>Actions</td>
</tr></thead>
<tbody class="sb-loading"><tr><td colspan="10">Loading…</td></tr></tbody>
</table>
<div class="sb-bar">
<input type="button" class="sb-snapshot" value="Snapshot" disabled title="Snapshot the selected ones">
<input type="button" class="sb-prune" value="Prune" disabled title="Delete the selected snapshots">
</div>
</div>
<?php sbLoadAssets('dialogs', 'pool-table', 'pool-actions', 'pools'); }
