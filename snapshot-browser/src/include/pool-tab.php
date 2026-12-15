<?php
// The pool tab's body, shared by PoolSubvolumes.page (btrfs) and
// PoolDatasets.page (zfs). Only meant to be included by those pages.
if (!isset($name, $disks)) exit;
?>
<?php $sbPool = htmlspecialchars($name); $sbKind = preg_match('/zfs/', $disks[$name]['fsType'] ?? '') ? 'dataset' : 'subvolume'; ?>
<style>
#sb-table td.sb-act a{margin-right:12px;cursor:pointer}
#sb-table .sb-toggle{cursor:pointer}
#sb-table td.sb-cb{width:24px;padding-right:0}
#sb-table tr.sb-ghost td:nth-child(2){font-style:italic;opacity:.6}
#sb-table .sb-dir{margin-left:8px;opacity:.75;white-space:nowrap}
#sb-table .sb-base{margin-left:8px;color:#486dba;white-space:nowrap}
.sweet-alert label.sb-force{display:block;margin-top:12px}
.sweet-alert select#sb-opt,.sweet-alert select#sb-target{display:inline-block!important;width:auto!important;min-width:240px;margin:8px 0 0}
</style>

<div style="margin:10px 0">
<input type="button" id="sb-add" value="Add">
<input type="button" id="sb-refresh" value="Refresh">
<input type="button" id="sb-quota" value="Show sizes" style="display:none">
<span id="sb-quota-note" style="margin-left:8px"></span>
</div>

<table class="unraid" id="sb-table">
<thead><tr><td class="sb-cb"><input type="checkbox" id="sb-all" title="Select all"></td><td>Name</td><td>Type</td><td>Used</td><td>Snapshots</td><td>Created</td><td>Actions</td></tr></thead>
<tbody><tr><td colspan="7">Loading…</td></tr></tbody>
</table>

<div style="margin:16px 0">
<input type="button" id="sb-snapshot" value="Snapshot" disabled title="Snapshot the selected <?=$sbKind?>s">
<input type="button" id="sb-prune" value="Prune" disabled title="Delete the selected snapshots, or every snapshot of a selected <?=$sbKind?>">
</div>

<script>
(function(){
var pool = "<?=$sbPool?>", url = '/plugins/snapshot-browser/include/actions.php';
var data = null, open = {};
// Selected snapshots for batch delete, keyed rel + "\n" + snapshot name.
var sel = {}, vsel = {};  // vsel: selected subvolumes/datasets, by rel
function skey(rel, s){ return rel + '\n' + s; }
function cb(cls, rel, on, title){ return '<td class="sb-cb"><input type="checkbox" class="'+cls+'" data-rel="'+esc(rel)+'"'+(on ? ' checked' : '')+(title ? ' title="'+title+'"' : '')+'></td>'; }
// A group is checked when every snapshot in it is selected.
function allSel(rel){ var n = Object.keys(data.items[rel].snaps); return n.length && n.every(function(s){ return sel[skey(rel, s)]; }); }
var kind = function(){ return data && data.fs == 'zfs' ? 'dataset' : 'subvolume'; };

function esc(s){ return $('<div>').text(s).html(); }
function size(b){
  if (b === null || b === undefined) return '—';
  var u = ['B','KB','MB','GB','TB','PB'], i = 0;
  while (b >= 1000 && i < u.length-1) { b /= 1000; i++; }
  return (i ? b.toFixed(1) : b) + ' ' + u[i];
}
// btrfs sizes need quotas: a dash then says why.
function used(b){
  if ((b === null || b === undefined) && data.quota == 'off') return '<span title="Sizes need btrfs quotas: use Show sizes">—</span>';
  return size(b);
}
function lock(it){ return it.ro ? ' <i class="fa fa-lock" title="Read-only" style="opacity:.7"></i>' : ''; }
function browse(path){ return path ? '<a href="/Main/Browse?dir='+encodeURIComponent(path)+'"><i class="fa fa-folder-open-o"></i> Browse</a>' : ''; }
function vol(r){ var it = data.items[r]; return !it.store && !it.recv; }
// A replicated snapshot shows where it went (-> backup/appdata) or, on
// the pool that received it, where it came from (<- cache/appdata).
// The replication base, the newest one shared with a pool, gets a badge.
function badge(sn, rel){
  var out = '';
  if (sn.peers || sn.recv) {
    var to = (sn.peers || []).map(function(q){ return q + '/' + rel; });
    var txt = sn.recv ? '\u2190 ' + (to.join(', ') || 'another pool') : '\u2192 ' + to.join(', ');
    out += '<span class="sb-dir" title="'+(sn.recv ? 'Received from another pool' : 'Replicated to another pool')+'">'+esc(txt)+'</span>';
  }
  if (sn.base) out += '<span class="sb-base" title="Newest snapshot shared with '+esc(sn.base.join(', '))+': the next replication sends changes from it. Keep it."><i class="fa fa-link"></i> replication base</span>';
  return out;
}
// Where a received item came from: the pools sharing its snapshots.
function received(rel){
  var p = {};
  Object.keys(data.items[rel].snaps).forEach(function(s){ (data.items[rel].snaps[s].peers || []).forEach(function(q){ p[q] = 1; }); });
  return Object.keys(p).map(function(q){ return q + '/' + rel; }).join(', ');
}
function baseWarn(){
  return 'Deleting a replication base breaks incremental replication: zfs then fails until the target is fixed by hand, and btrfs falls back to an older shared snapshot or a full send.';
}
function when(t){ return t ? new Date(t*1000).toLocaleString() : '—'; }

// Errors show after a short delay: a confirm popup that is still closing
// would otherwise swallow the error popup.
function oops(text){ setTimeout(function(){ swal({title:'Error', text:text, type:'error'}); }, 150); }
function post(args, done){
  args.pool = pool; args.csrf_token = csrf_token;
  $.post(url, args, function(r){
    if (r && r.error) { oops(r.error); return; }
    if (done) done(r);
  }, 'json').fail(function(x){ oops(x.responseText || 'Request failed'); });
}

function load(){ post({cmd:'list'}, function(r){ data = r; render(); }); }
// Called by the Unraid task window when a replicate finishes.
window.sbReload = load;

function render(){
  var rows = [], nodes = {}, kids = {}, sub = data.fs == 'zfs' ? 'Dataset' : 'Subvolume';
  $('#sb-add').val('Add ' + kind());
  // Drop selections of snapshots that are gone.
  Object.keys(sel).forEach(function(k){ var i = k.indexOf('\n'), it = data.items[k.slice(0, i)]; if (!it || !it.snaps[k.slice(i + 1)]) delete sel[k]; });
  Object.keys(vsel).forEach(function(r){ if (!data.items[r] || !vol(r)) delete vsel[r]; });
  var nsel = Object.keys(sel).length, nvol = Object.keys(vsel).length, total = 0, vols = 0;
  Object.keys(data.items).forEach(function(r){ total += Object.keys(data.items[r].snaps).length; if (vol(r)) vols++; });
  var np = pruneList().length;
  $('#sb-prune').val(np ? 'Prune ('+np+')' : 'Prune').prop('disabled', !np);
  $('#sb-snapshot').val(nvol ? 'Snapshot ('+nvol+')' : 'Snapshot').prop('disabled', !nvol);
  $('#sb-all').prop('checked', nsel == total && nvol == vols);
  $('#sb-quota').toggle(data.quota == 'off');
  $('#sb-quota-note').text(data.quota == 'counting' ? 'Counting snapshot sizes; Refresh in a bit.' : '');
  if (data.store && !data.items['.snapshots']) data.items['.snapshots'] = {used:null, snaps:{}, mnt:data.store, store:true};
  // An orphan (btrfs snapshots received from another pool, no subvolume
  // here) has its folder under .snapshots and a ghost row in the tree.
  // A received one is drawn where it would be, as a ghost row to restore.
  Object.keys(data.items).forEach(function(r){ nodes[r] = 1; kids[r] = []; });
  // Parent = nearest listed ancestor; '' is the pool root.
  Object.keys(nodes).sort().forEach(function(r){
    if (r === '') return;
    var p = r;
    do { p = p.indexOf('/') < 0 ? '' : p.replace(/\/[^\/]*$/, ''); } while (p !== '' && !nodes[p]);
    kids[p].push(r);
  });
  open[''] = true;  // the pool itself never collapses
  // .snapshots starts open so its folders show; the folders start collapsed.
  if (open['.snapshots'] === undefined) open['.snapshots'] = true;
  // On btrfs, snapshots show where they live: under .snapshots, not their subvolume.
  var byStore = data.fs == 'btrfs' && !!data.items['.snapshots'];
  function pad(d){ return ' style="padding-left:'+(8 + d*22)+'px"'; }
  function caret(r, n){ return n ? '<i class="fa fa-'+(open[r]?'minus':'plus')+'-square-o"></i> ' : '<i class="fa fa-square-o" style="visibility:hidden"></i> '; }
  function draw(rel, d, parent){
    var it = data.items[rel], root = rel === '';
    var name = root ? pool : parent === '' ? rel : rel.slice(parent.length + 1);
    var snaps = Object.keys(it.snaps), n = kids[rel].length + (byStore ? 0 : snaps.length);
    // btrfs: .snapshots lists each subvolume's folder, then its snapshots.
    var held = it.store ? Object.keys(data.items).filter(function(r){ return !data.items[r].store && Object.keys(data.items[r].snaps).length; }).sort() : [];
    if (it.store) { n += held.length; snaps = []; held.forEach(function(r){ snaps = snaps.concat(Object.keys(data.items[r].snaps)); }); }
    var ghost = !!it.recv, acts = [browse(it.mnt || (it.orphan ? data.store+'/'+rel : null))];
    // A received copy is only restored (or, zfs, deleted): snapshotting or
    // renaming it would break the next incremental receive.
    if (ghost) acts.push('<a data-a="restorevol"><i class="fa fa-undo"></i> Restore</a>');
    if (!it.store && !ghost) acts.push('<a data-a="snapshot"><i class="fa fa-camera"></i> Snapshot</a>');
    if (!root && !it.store && !ghost && data.targets.length) acts.push('<a data-a="replicate"><i class="fa fa-clone"></i> Replicate</a>');
    if (!root && !it.store && !ghost) acts.push('<a data-a="rename"><i class="fa fa-pencil"></i> Rename</a>');
    if (!root && !it.store && !it.orphan) acts.push('<a data-a="delete"><i class="fa fa-trash"></i> Delete</a>');
    var icon = '<i class="fa fa-database" style="color:#486dba"></i> ';
    var from = ghost ? received(rel) : '';
    var check = it.store ? '<td class="sb-cb"></td>' : ghost ? cb('sb-grp', rel, allSel(rel), 'Select all its snapshots') : cb('sb-vol', rel, vsel[rel]);
    rows.push('<tr data-rel="'+esc(rel)+'"'+(ghost ? ' class="sb-ghost" title="Received'+(from ? ' from '+esc(from) : '')+': not a writable '+kind()+' here. Restore makes one."' : '')+'>'+check+(root ? '<td'+pad(d)+'>' : '<td class="sb-toggle"'+pad(d)+'>'+caret(rel, n))+icon+'<b>'+esc(name)+'</b>'+lock(it)+(from ? '<span class="sb-dir">\u2190 '+esc(from)+'</span>' : '')+'</td><td>'+(root ? 'Pool' : ghost ? 'Received' : sub)+
      '</td><td>'+used(it.used)+'</td><td>'+snaps.length+'</td><td></td><td class="sb-act">'+acts.join('')+'</td></tr>');
    if (!open[rel]) return;
    if (it.store) held.forEach(function(r){
      var key = 'snaps:'+r, cnt = Object.keys(data.items[r].snaps).length;
      var orph = data.items[r].orphan;
      rows.push('<tr data-key="'+esc(key)+'">'+cb('sb-grp', r, allSel(r), 'Select all in this folder')+'<td class="sb-toggle"'+pad(d+1)+'>'+caret(key, cnt)+'<i class="fa fa-folder-o"></i> <b>'+esc(r === '' ? pool : r)+
        '</b>'+(orph ? ' <i class="fa fa-download" title="No '+kind()+' named '+esc(r)+' on this pool: snapshots replicated here from another pool" style="opacity:.7"></i>' : '')+'</td><td>'+(orph ? 'Received' : 'Folder')+'</td><td></td><td>'+cnt+'</td><td></td><td class="sb-act">'+browse(data.store+'/'+(r === '' ? '.root' : r))+'</td></tr>');
      if (open[key]) drawSnaps(r, d + 2);
    });
    if (!byStore) drawSnaps(rel, d + 1);
    kids[rel].sort(function(x, y){ return x.localeCompare(y); }).forEach(function(k){ draw(k, d + 1, rel); });
  }
  function drawSnaps(rel, d){
    var it = data.items[rel];
    Object.keys(it.snaps).reverse().forEach(function(s){
      var sn = it.snaps[s];
      var sp = sn.path;
      rows.push('<tr data-rel="'+esc(rel)+'" data-snap="'+esc(s)+'">'+cb('sb-sel', rel, sel[skey(rel, s)])+'<td'+pad(d)+'><i class="fa fa-square-o" style="visibility:hidden"></i> <i class="fa fa-camera"></i> '+esc(s)+lock(sn)+badge(sn, rel)+
        '</td><td>Snapshot</td><td>'+used(sn.used)+'</td><td></td><td>'+when(sn.created)+'</td><td class="sb-act">'+browse(sp)+
        '<a data-a="renamesnap"><i class="fa fa-pencil"></i> Rename</a><a data-a="deletesnap"><i class="fa fa-trash"></i> Delete</a></td></tr>');
    });
  }
  draw('', 0, null);
  $('#sb-table tbody').html(rows.join(''));
  nameWidth(kids, byStore);
}

// Keep the Name column at least as wide as the widest snapshot row would
// be, collapsed or not, so the columns don't jump when you expand.
var measure = document.createElement('canvas').getContext('2d');
function nameWidth(kids, byStore){
  var td = $('#sb-table tbody td').eq(1);
  if (!td.length) return;
  measure.font = td.css('font');
  var depth = {};
  (function walk(r, d){ depth[r] = d; kids[r].forEach(function(k){ walk(k, d + 1); }); })('', 0);
  var max = 0;
  Object.keys(data.items).forEach(function(r){
    if (data.items[r].store) return;
    // btrfs: pool > .snapshots > folder > snapshot; zfs: under its dataset.
    var d = byStore ? depth['.snapshots'] + 2 : depth[r] + 1;
    Object.keys(data.items[r].snaps).forEach(function(s){
      // padding + spacer + camera icon + lock, then the name itself
      var sn = data.items[r].snaps[s], extra = $('<div>').html(badge(sn, r)).text();
      max = Math.max(max, 8 + d*22 + 60 + measure.measureText(s).width + (extra ? 40 + measure.measureText(extra).width : 0));
    });
  });
  $('#sb-table thead td').eq(1).css({'min-width': Math.ceil(max) + 'px', width: Math.ceil(max) + 'px'});
}

function ask(title, text, value, done){
  swal({title:title, text:text, type:'input', inputValue:value || '', showCancelButton:true, closeOnConfirm:true}, function(v){
    if (v === false) return;
    done($.trim(v));
  });
}
function confirmBox(title, text, done){
  swal({title:title, text:text, type:'warning', html:true, showCancelButton:true, confirmButtonText:'Proceed', closeOnConfirm:true}, function(ok){ if (ok) done(); });
}

$('#sb-refresh').click(load);
$('#sb-table').on('change', 'input.sb-sel', function(){
  var tr = $(this).closest('tr'), k = skey(tr.attr('data-rel'), tr.attr('data-snap'));
  if (this.checked) sel[k] = 1; else delete sel[k];
  render();
});
$('#sb-table').on('change', 'input.sb-grp', function(){
  var rel = $(this).attr('data-rel'), on = this.checked;
  Object.keys(data.items[rel].snaps).forEach(function(s){ if (on) sel[skey(rel, s)] = 1; else delete sel[skey(rel, s)]; });
  render();
});
$('#sb-table').on('change', 'input.sb-vol', function(){
  var rel = $(this).attr('data-rel');
  if (this.checked) vsel[rel] = 1; else delete vsel[rel];
  render();
});
$('#sb-all').change(function(){
  var on = this.checked;
  sel = {}; vsel = {};
  if (on) Object.keys(data.items).forEach(function(r){
    if (vol(r)) vsel[r] = 1;
    Object.keys(data.items[r].snaps).forEach(function(s){ sel[skey(r, s)] = 1; });
  });
  render();
});
// Prune: the selected snapshots, plus every snapshot of a selected subvolume.
function pruneList(){
  var all = $.extend({}, sel);
  Object.keys(vsel).forEach(function(r){ Object.keys(data.items[r].snaps).forEach(function(s){ all[skey(r, s)] = 1; }); });
  return Object.keys(all).map(function(k){ var i = k.indexOf('\n'); return {rel:k.slice(0, i), snap:k.slice(i + 1)}; });
}
function batchDone(r){
  sel = {}; vsel = {};
  load();
  if (r.failed && r.failed.length) oops('Some did not go through:\n' + r.failed.join('\n'));
}
function names(list, f){
  return list.slice(0, 10).map(f).join('<br>') + (list.length > 10 ? '<br>…and '+(list.length - 10)+' more' : '');
}
$('#sb-prune').click(function(){
  var all = pruneList();
  if (!all.length) return;
  // Replication bases are kept unless the box is ticked.
  var isBase = function(x){ return !!data.items[x.rel].snaps[x.snap].base; };
  var bases = all.filter(isBase), list = all.filter(function(x){ return !isBase(x); });
  var label = function(x){ return esc(x.rel || pool)+' @ '+esc(x.snap); };
  var plural = function(k){ return k + ' snapshot' + (k != 1 ? 's' : ''); };
  var text = list.length ? 'This permanently deletes:<br><br>'+names(list, label) : 'Nothing is deleted unless you tick the box below.';
  if (bases.length) text += '<br><br><b>Kept, replication base'+(bases.length > 1 ? 's' : '')+':</b><br>'+names(bases, function(x){
      return label(x)+' (shared with '+esc(data.items[x.rel].snaps[x.snap].base.join(', '))+')'; })+
    '<br><br>'+baseWarn()+' Do not delete one until you are sure.'+
    '<label class="sb-force"><input type="checkbox" id="sb-force"> Also delete replication bases</label>';
  text += '<br><br><b>This cannot be undone.</b> The '+kind()+'s themselves are kept.';
  swal({title:'Prune '+plural(list.length)+'?', type:'warning', html:true, showCancelButton:true, confirmButtonText:'Prune', closeOnConfirm:true, text:text}, function(ok){
    if (!ok) return;
    var go = $('#sb-force').prop('checked') ? all : list;
    if (go.length) post({cmd:'deletesnaps', list:JSON.stringify(go)}, batchDone);
  });
  // The title follows the box.
  $(document).off('change.sbforce').on('change.sbforce', '#sb-force', function(){
    $('.sweet-alert h2').text('Prune '+plural(this.checked ? all.length : list.length)+'?');
  });
});
$('#sb-snapshot').click(function(){
  var rels = Object.keys(vsel);
  if (!rels.length) return;
  var opt = data.fs == 'zfs'
    ? '<select id="sb-opt"><option value="">This dataset only</option><option value="1">Include child datasets</option></select>'
    : '<select id="sb-opt"><option value="1">Read-only</option><option value="">Writable</option></select>';
  var n = rels.length + ' ' + kind() + (rels.length > 1 ? 's' : '');
  swal({title:'Snapshot '+n+'?', type:'input', html:true, showCancelButton:true, confirmButtonText:'Snapshot', closeOnConfirm:true,
    text:names(rels, function(r){ return esc(r || pool); })+'<br><br>Name (blank for manual_&lt;time&gt;)<br><br>'+opt+
      '<br><br><b>Each snapshot is kept until you prune it.</b>'}, function(v){
    if (v === false) return;
    var on = $('#sb-opt').val();
    post({cmd:'snapshots', rels:JSON.stringify(rels), name:$.trim(v), recursive:on, readonly:on}, function(r){
      rels.forEach(function(x){ open[x] = true; open['snaps:'+x] = true; });
      batchDone(r);
    });
  });
});
$('#sb-quota').click(function(){
  confirmBox('Show sizes for '+esc(pool)+'?',
    'Runs <b>btrfs quota enable</b>, which turns on space accounting so btrfs tracks how much each subvolume and snapshot uses. '+
    'It sets <b>no size limits</b>.<br><br>The first count runs in the background and can take a while on a big pool. '+
    'Afterwards, deleting snapshots and balancing do a bit more work. Turn it off any time with <b>btrfs quota disable /mnt/'+esc(pool)+'</b>.',
    function(){ post({cmd:'quota'}, load); });
});
$('#sb-add').click(function(){
  ask('Add ' + kind(), 'Name, relative to the pool (use / to nest)', '', function(n){ if (n) post({cmd:'create', name:n}, load); });
});

$('#sb-table').on('click', '.sb-toggle', function(){
  var tr = $(this).closest('tr'), key = tr.attr('data-key') || tr.attr('data-rel');
  open[key] = !open[key]; render();
});

$('#sb-table').on('click', 'a[data-a]', function(){
  var tr = $(this).closest('tr'), rel = tr.attr('data-rel'), snap = (tr.attr('data-snap') || ''), a = $(this).data('a');
  var label = rel || pool;
  switch (a) {
  case 'snapshot':
    var opt = data.fs == 'zfs'
      ? '<select id="sb-opt"><option value="">This dataset only</option><option value="1">Include child datasets</option></select>'
      : '<select id="sb-opt"><option value="1">Read-only</option><option value="">Writable</option></select>';
    swal({title:'Snapshot '+esc(label), text:'Name (blank for manual_&lt;time&gt;)<br><br>'+opt, type:'input', html:true, showCancelButton:true, closeOnConfirm:true}, function(v){
      if (v === false) return;
      var on = $('#sb-opt').val();
      post({cmd:'snapshot', rel:rel, name:$.trim(v), recursive:on, readonly:on}, function(){ open[rel] = true; open['snaps:'+rel] = true; if (data.fs == 'btrfs') open['.snapshots'] = true; load(); });
    });
    break;
  case 'replicate':
    var sel = '<select id="sb-target">' + data.targets.map(function(t){ return '<option>'+esc(t)+'</option>'; }).join('') + '</select>';
    var where = data.fs == 'zfs' ? 'to <b>&lt;pool&gt;/'+esc(rel)+'</b> (read-only, not mounted)' : 'to <b>/mnt/&lt;pool&gt;/.snapshots/'+esc(rel)+'/</b>';
    swal({title:'Replicate '+esc(rel), text:'Takes a new snapshot and sends it '+where+'. Later runs only send changes.<br><br>Target pool: '+sel,
      type:'info', html:true, showCancelButton:true, confirmButtonText:'Replicate', closeOnConfirm:true}, function(ok){
      if (!ok) return;
      var target = $('#sb-target').val();
      post({cmd:'replicate', rel:rel, target:target}, function(r){ openPlugin(r.task, 'Replicate '+rel+' to '+target, '', 'sbReload'); });
    });
    break;
  case 'restorevol':
    var it = data.items[rel], list = Object.keys(it.snaps).reverse();
    if (!list.length) { oops('No snapshots to restore from'); break; }
    var pick = '<select id="sb-opt">' + list.map(function(s){ return '<option value="'+esc(s)+'">'+esc(s)+(it.snaps[s].created ? ' ('+esc(when(it.snaps[s].created))+')' : '')+'</option>'; }).join('') + '</select>';
    var zfs = data.fs == 'zfs';
    var body = 'Makes a writable '+kind()+' on <b>'+esc(pool)+'</b> from the snapshot below. The received snapshots are left as they are, so replication into them keeps working.<br><br>Snapshot: '+pick;
    var done = function(r){ open[rel] = true; load(); if (r && r.msg) setTimeout(function(){ swal({title:'Restored', text:r.msg, type:'success'}); }, 150); };
    if (zfs) {
      swal({title:'Restore '+esc(rel), type:'input', html:true, inputValue:rel+'_restored', showCancelButton:true, confirmButtonText:'Restore', closeOnConfirm:true,
        text:body+'<br><br>New dataset name (it is a zfs clone: that snapshot cannot be pruned while the clone exists, until you run <b>zfs promote</b> on it):'}, function(v){
        if (v === false) return;
        var s = $('#sb-opt').val();
        if ($.trim(v)) post({cmd:'restorevol', rel:rel, snap:s, name:$.trim(v)}, done);
      });
    } else {
      swal({title:'Restore '+esc(rel)+'?', type:'info', html:true, showCancelButton:true, confirmButtonText:'Restore', closeOnConfirm:true,
        text:body+'<br><br>It is created at <b>/mnt/'+esc(pool)+'/'+esc(rel)+'</b>.'}, function(ok){
        var s = $('#sb-opt').val();
        if (ok) post({cmd:'restorevol', rel:rel, snap:s}, done);
      });
    }
    break;
  case 'rename':
    ask('Rename '+label, 'New name, relative to the pool', rel, function(n){ if (n && n != rel) post({cmd:'rename', rel:rel, name:n}, load); });
    break;
  case 'delete':
    confirmBox('Delete '+esc(label)+'?', 'This deletes the '+kind()+' and all its data.', function(){ post({cmd:'delete', rel:rel}, load); });
    break;
  case 'renamesnap':
    ask('Rename snapshot', '', snap, function(n){ if (n && n != snap) post({cmd:'renamesnap', rel:rel, snap:snap, name:n}, load); });
    break;
  case 'deletesnap':
    var sn = data.items[rel].snaps[snap];
    confirmBox(sn.base ? 'Delete replication base?' : 'Delete snapshot?', esc(label)+' @ '+esc(snap)+
      (sn.base ? '<br><br>This is the newest snapshot shared with <b>'+esc(sn.base.join(', '))+'</b>. '+baseWarn()+' Do not delete it until you are sure.' : ''), function(){ post({cmd:'deletesnap', rel:rel, snap:snap}, load); });
    break;
  }
});

load();
})();
</script>
