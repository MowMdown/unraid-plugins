<?php
// The pool tables. PoolSubvolumes.page (btrfs) and PoolDatasets.page (zfs)
// show one pool; SnapshotManagerPools.page sets $sbMulti and shows every
// btrfs/zfs pool and drive in one tree, each pool a collapsible row.
// Only meant to be included by those pages.
$sbMulti ??= false;
if (!$sbMulti && !isset($name, $disks)) exit;
require_once '/usr/local/emhttp/plugins/snapshot-browser/include/assets.php';
?>
<div id="sb-root" data-pool="<?=$sbMulti ? '' : htmlspecialchars($name)?>">
<div class="sb-bar">
<input type="button" class="sb-add" value="+Add" disabled>
<input type="button" class="sb-refresh" value="Refresh">
<?if ($sbMulti):?><label class="sb-fold" title="Refreshes every 5 seconds"><input type="checkbox" class="sb-auto"> Auto-refresh</label><?endif;?>
<label class="sb-fold" title="Lists the plain folders inside each one, to convert"><input type="checkbox" class="sb-folders"> Show folders</label>
<label class="sb-fold sb-nestl" style="display:none" title="Each subvolume's snapshots under it, like zfs; .snapshots keeps only the pool's own"><input type="checkbox" class="sb-nest"> Relative (btrfs only)</label>
<?if ($sbMulti):?><label class="sb-fold" title="Lists the subvolumes or datasets of each pool and array disk on the Main page, collapsed"><input type="checkbox" class="sb-onmain"> Show on Main</label><?endif;?>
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
<?sb_assets('dialogs', 'pool-table', 'pool-actions', 'pools')?>
