<?php
// The pool tab's body: PoolSubvolumes.page (btrfs) and PoolDatasets.page
// (zfs) show one pool; SnapshotManager.page sets $sbMulti and shows every
// btrfs/zfs pool and drive in one tree, each pool a collapsible row.
// Only meant to be included by those pages.
if (!isset($sbMulti)) {
  if (!isset($name, $disks)) exit;
  $sbMulti = false;
}
$sbPools = $sbMulti ? [] : [$name];
?>
<style>
/* Unraid task window: wrap long lines (paths) instead of scrolling sideways. */
pre#swaltext{white-space:pre-wrap;word-break:break-all}
/* Actions are icons, named on hover, so they fit on one line. */
.sb-table td.sb-act{white-space:nowrap;overflow:visible}
.sb-table td.sb-act a{margin-right:14px;cursor:pointer;font-size:1.25em;text-decoration:none}
/* Same width for every icon (like fa-fw), so a narrow one (the pin) keeps the columns lined up. */
.sb-table td.sb-act a i{display:inline-block;width:1.15em;text-align:center}
.sb-table .sb-toggle{cursor:pointer}
/* Fixed columns, so the tables of all pools line up on the manager page. */
.sb-table{table-layout:fixed;min-width:1047px}
.sb-table col.c-cb{width:32px}.sb-table col.c-int{width:90px}.sb-table col.c-fs{width:85px}.sb-table col.c-type{width:95px}.sb-table col.c-used{width:85px}
.sb-table col.c-snaps{width:85px}.sb-table col.c-created{width:175px}.sb-table col.c-repl{width:170px}.sb-table col.c-act{width:170px}
#sb-root{overflow-x:auto}
.sb-table tbody td:nth-child(2){white-space:nowrap}
.sb-table td.sb-cb{width:24px;padding-right:0}
.sb-table tr.sb-ghost td:nth-child(2){font-style:italic;opacity:.6}
.sb-table .sb-dir{margin-left:8px;opacity:.75;white-space:nowrap}
.sb-table td.sb-repl{overflow:hidden;text-overflow:ellipsis;white-space:nowrap}.sb-table td.sb-repl .sb-dir{margin-left:0}
.sb-table .sb-base{color:#486dba}
.sb-table .sb-held{color:#e68a00}
.sb-table td.sb-act a.sb-held{color:#e68a00}
/* Not held: the pin lies tilted, like the pencil; held, it stands up. */
.sb-table td.sb-act a[data-a=hold] i{display:inline-block;transform:rotate(45deg)}
.sb-table td.sb-act a.sb-danger{color:#d44}
.sb-table td.sb-act a.sb-blocked{color:#888;opacity:.5}
#sb-root label.sb-destr,#sb-root label.sb-fold{margin-left:16px;cursor:pointer}
#sb-root label.sb-destr.on{color:#d44;font-weight:bold}
.sweet-alert label.sb-force{display:block;margin-top:12px}
.sweet-alert input.sb-name{display:block;width:100%;max-width:440px;margin:8px auto 4px}
.sweet-alert .sb-snapopts label{display:block;margin:6px 0}
/* Popups with the snapshot picker: wide enough for long snapshot names. */
.sweet-alert.sb-pickw{width:min(640px,95vw)!important;max-width:95vw!important;left:50%!important;top:50%!important;margin:0!important;transform:translate(-50%,-50%);padding:17px 24px!important}
.sweet-alert table.sb-pick{margin:0 auto 12px;width:100%}
.sweet-alert table.sb-pick td{padding:2px 4px;text-align:left;border:0}
.sweet-alert table.sb-pick td:first-child{width:1%;white-space:nowrap;text-align:right}
.sweet-alert table.sb-pick select,.sweet-alert table.sb-pick select#sb-opt{display:inline-block!important;width:100%!important;min-width:0;margin:4px 0!important}
.sweet-alert select#sb-opt,.sweet-alert select#sb-target{display:inline-block!important;width:auto!important;min-width:240px;margin:8px 0 0}
</style>

<div id="sb-root">
<div style="margin:10px 0">
<input type="button" class="sb-add" value="Add">
<input type="button" class="sb-refresh" value="Refresh">
<?if (!empty($sbMulti)):?><label class="sb-fold" title="Refreshes every 5 seconds"><input type="checkbox" class="sb-auto"> Auto-refresh</label><?endif;?>
<label class="sb-fold" title="Lists the plain folders inside each one, to convert"><input type="checkbox" class="sb-folders"> Show folders</label>
<label class="sb-fold sb-nestl" style="display:none" title="Each subvolume's snapshots under it, like zfs; .snapshots keeps only the pool's own"><input type="checkbox" class="sb-nest"> Relative (btrfs only)</label>
<label class="sb-destr" title="Shows Delete and Rollback"><input type="checkbox" class="sb-destructive"> Destructive mode</label>
</div>
<table class="unraid sb-table">
<colgroup><col class="c-cb"><col class="c-name"><col class="c-repl"><col class="c-int"><col class="c-fs"><col class="c-type"><col class="c-used"><col class="c-snaps"><col class="c-created"><col class="c-act"></colgroup>
<thead><tr><td class="sb-cb"><input type="checkbox" class="sb-all" title="Select all"></td><td>Name</td><td>Replication</td><td>Interval</td><td>Filesystem</td><td>Type</td><td>Used</td><td>Snapshots</td><td>Created</td><td>Actions</td></tr></thead>
<tbody class="sb-loading"><tr><td colspan="10">Loading…</td></tr></tbody>
</table>
<div style="margin:16px 0">
<input type="button" class="sb-snapshot" value="Snapshot" disabled title="Snapshot the selected ones">
<input type="button" class="sb-prune" value="Prune" disabled title="Delete the selected snapshots, or every snapshot of a selected one">
</div>
</div>

<script>
(function(){
var url = '/plugins/snapshot-browser/include/actions.php';
var need = {};  // pool => width its rows need
function esc(s){ return $('<div>').text(s).html().replace(/"/g, '&quot;').replace(/'/g, '&#39;'); }
function size(b){
  if (b === null || b === undefined) return '—';
  var u = ['B','KB','MB','GB','TB','PB'], i = 0;
  while (b >= 1000 && i < u.length-1) { b /= 1000; i++; }
  return (i ? b.toFixed(1) : b) + ' ' + u[i];
}
// Snapshot options for pools of these kinds: nested ones too (zfs child
// datasets, btrfs nested subvolumes), and on btrfs read-only or writable.
function snapOptsFor(fss){
  var z = fss.indexOf('zfs') >= 0, b = fss.indexOf('btrfs') >= 0;
  var what = z && b ? 'nested datasets and subvolumes' : z ? 'child datasets' : 'nested subvolumes';
  return '<div class="sb-snapopts"><label><input type="checkbox" id="sb-kids"> Include '+what+'</label>'+
    (b ? '<label><input type="checkbox" id="sb-ro" checked> Read-only'+(z ? ' (btrfs)' : '')+'</label>' : '')+'</div>';
}
// The name a blank box gets (the server's manual_YYYYMMDD-HHMMSS), shown as a hint.
function manualName(){
  var d = new Date(), z = function(n){ return ('0'+n).slice(-2); };
  return 'manual_'+d.getFullYear()+z(d.getMonth()+1)+z(d.getDate())+'-'+z(d.getHours())+z(d.getMinutes())+z(d.getSeconds());
}
// The snapshot dialog's body: its own name box (a swal input dialog would
// style the checkboxes under it as text boxes), then the options.
function snapForm(fss){ return 'Name<input type="text" id="sb-name" class="swal-input-show sb-name" placeholder="'+manualName()+'">'+snapOptsFor(fss); }
function snapVals(){ return {name:$.trim($('#sb-name').val() || ''), recursive:$('#sb-kids').prop('checked') ? 1 : '', readonly:$('#sb-ro').prop('checked') ? 1 : ''}; }
function snapFocus(){ setTimeout(function(){ $('#sb-name').focus(); }, 50); }
function baseWarn(){
  return 'Deleting a replication base breaks incremental replication:<br>'+
    '<b>zfs:</b> to a pool here it fails until the target is fixed by hand; a paired server gets a full copy and keeps the old one beside it, renamed.<br>'+
    '<b>btrfs:</b> falls back to an older shared snapshot or a full send.';
}
// Paired servers are asked for their copies after the tables show (cmd
// remotebases), so one that is off never holds the page up. here: the last
// answer, {bases, unknown}, or null while the first is on its way.
var remote = {here:null, timer:null, seq:0};
function askRemotes(){
  clearTimeout(remote.timer);
  // Once for all the pools that load together.
  remote.timer = setTimeout(function(){
    if (!tabs.some(function(t){ return t.data() && Object.keys(t.data().remotes || {}).length; })) return;
    var seq = ++remote.seq;
    $.post(url, {cmd:'remotebases', csrf_token:csrf_token}, function(r){
      if (seq != remote.seq || !r || r.error) return;
      remote.here = r;
      tabs.forEach(function(t){ t.remotes(); });
    }, 'json');
  }, 200);
}
// remoteWarn: what a delete dialog adds when a paired server's bases are
// not known, as the snapshot could be one. list: the pools' tabs.
function remoteWarn(list){
  if (!list.some(function(t){ return Object.keys(t.data().remotes || {}).length; })) return '';
  if (!remote.here) return '<br><br>The paired servers have not answered yet: this could be a replication base for one.';
  var un = Object.keys(remote.here.unknown);
  return un.length ? '<br><br>Could not ask <b>'+esc(un.join(', '))+'</b> which snapshots it has: this could be its replication base.' : '';
}
function when(t){ return t ? new Date(t*1000).toLocaleString() : '—'; }
// Interval of a scheduled (autosnap_) snapshot, from the end of its name:
// h, d... now, hourly, daily... in older names. Blank for the others.
// Snapshots group by local day: key YYYY-MM-DD, shown as "Wed, Dec 16, 2026".
function dayOf(t){
  if (!t) return '';
  var d = new Date(t*1000), z = function(n){ return (n < 10 ? '0' : '') + n; };
  return d.getFullYear()+'-'+z(d.getMonth() + 1)+'-'+z(d.getDate());
}
function dayName(k){
  if (!k) return 'Unknown date';
  var p = k.split('-');
  return new Date(+p[0], p[1] - 1, +p[2]).toLocaleDateString(undefined, {weekday:'short', year:'numeric', month:'short', day:'numeric'});
}
var PERIOD = {f:'Frequent', h:'Hourly', d:'Daily', w:'Weekly', m:'Monthly', y:'Yearly'};
var LONG = {frequent:'f', freq:'f', hourly:'h', daily:'d', weekly:'w', monthly:'m', yearly:'y'};
var SENT = /^snapshot-browser:(?=[^\/]+\/)/;
function interval(n){
  var m = /^autosnap_.+_([a-z]+)$/.exec(n);
  return m ? PERIOD[LONG[m[1]] || m[1]] || '' : '';
}
// Snapshot picker for Restore: Source (this pool, or one its snapshots
// were replicated to), Date, then the snapshot, so a long list narrows
// down. Days come from when each snapshot was made, not its name.
// list: [{key, name, pool, created, taken}], newest taken first; here is this pool.
function stamp(t){ var d = new Date(t*1000), z = function(n){ return (n < 10 ? '0' : '')+n; };
  return d.getFullYear()+'-'+z(d.getMonth()+1)+'-'+z(d.getDate())+' '+z(d.getHours())+':'+z(d.getMinutes()); }
// A pool shows by its name; a drive under /mnt/disks (Unassigned Devices) by its own.
function pname(p){ return String(p).replace(/^disks\//, ''); }
// rname: a place on a paired server, server:pool/rel, with its pool shown by name.
function rname(s){ return String(s).replace(/^([^:]+):disks\//, '$1:'); }
function picker(list, here){
  var ps = [];
  list.forEach(function(x){ if (ps.indexOf(x.pool) < 0) ps.push(x.pool); });
  ps.sort(function(a, b){ return (a != here) - (b != here) || a.localeCompare(b); });
  return '<table class="sb-pick">'+(ps.length ? '<tr><td>Source:</td><td><select id="sb-src">'+ps.map(function(p){ return '<option value="'+esc(p)+'">'+esc(pname(p))+'</option>'; }).join('')+'</select></td></tr>' : '')+
    '<tr><td>Date:</td><td><select id="sb-day"></select></td></tr><tr><td>Snapshot:</td><td><select id="sb-opt"></select></td></tr></table>'+
    '<p id="sb-awaynote" style="display:none;margin:0 0 12px"></p>';
}
// Call once the popup with picker(list) is open.
function pickerWire(list, here){
  var fill = function(keepDay){
    var src = $('#sb-src').val(), mine = list.filter(function(x){ return !src || x.pool == src; }).sort(function(a, b){ return b.taken - a.taken; });
    if (!keepDay) {
      var days = [], n = {};
      mine.forEach(function(x){ var d = stamp(x.taken).slice(0, 10); if (!n[d]) { n[d] = 0; days.push(d); } n[d]++; });
      $('#sb-day').html('<option value="">All</option>'+days.map(function(d){ return '<option value="'+d+'">'+d+' ('+n[d]+')</option>'; }).join(''));
    }
    var d = $('#sb-day').val();
    $('#sb-opt').html(mine.filter(function(x){ return !d || stamp(x.taken).slice(0, 10) == d; }).map(function(x){ return '<option value="'+esc(x.key)+'">'+esc(x.name)+' ('+esc(stamp(x.taken))+')</option>'; }).join(''));
    note();
  };
  // A copy on another pool is received back here first, unless this
  // pool already has it under another name: say which.
  var note = function(){
    var x = list.filter(function(x){ return x.key == $('#sb-opt').val(); })[0];
    $('#sb-awaynote').toggle(!!x && x.pool != here).html(!x ? '' : x.here ? 'This pool already has this snapshot as <b>'+esc(x.here)+'</b>: that copy is used.' : 'This snapshot is on <b>'+esc(pname(x.pool))+'</b>: it is copied back to this pool first.');
  };
  $('#sb-opt').off('change').on('change', note);
  $('#sb-src').off('change').on('change', function(){ fill(false); });
  $('#sb-day').off('change').on('change', function(){ fill(true); });
  fill(false);
}
// Errors show after a short delay: a confirm popup that is still closing
// would otherwise swallow the error popup.
function oops(text){ setTimeout(function(){ swal({title:'Error', text:text, type:'error'}); }, 150); }
function ask(title, text, value, done){
  swal({title:title, text:text, type:'input', inputValue:value || '', showCancelButton:true, closeOnConfirm:true}, function(v){
    if (v === false) return;
    done($.trim(v));
  });
}
function confirmBox(title, text, done){
  swal({title:title, text:text, type:'warning', html:true, showCancelButton:true, confirmButtonText:'Proceed', closeOnConfirm:true}, function(ok){ if (ok) done(); });
}
// inUse shows what could go wrong (checks.php warn) and lets the user go on.
function inUse(r, go){
  setTimeout(function(){
    swal({title:esc(r.title), text:r.inuse.map(esc).join('<br>')+'<br><br>'+esc(r.risk), type:'warning', html:true, showCancelButton:true, confirmButtonText:'Continue', cancelButtonText:'Abort', closeOnConfirm:true}, function(ok){ if (ok) go(); });
  }, 150);
}
// typeName asks the user to type name before something is removed for good.
function typeName(title, text, name, done){
  swal({title:title, text:text+'<br><br>Type <b>'+esc(name)+'</b> to confirm.', type:'input', html:true, showCancelButton:true, confirmButtonText:'Delete', closeOnConfirm:false}, function(v){
    if (v === false) return;
    if ($.trim(v) !== name) { swal.showInputError('Type '+name+' to confirm'); return false; }
    swal.close();
    done();
  });
}
// Destructive mode is one setting for every pool: the switch shows it.
function destr(on){ $('#sb-root .sb-destructive').prop('checked', on); $('#sb-root label.sb-destr').toggleClass('on', on); }
function names(list, f){
  return list.slice(0, 10).map(f).join('<br>') + (list.length > 10 ? '<br>…and '+(list.length - 10)+' more' : '');
}

// sbTab draws one pool's rows into $body (a tbody of the shared table)
// and returns what the toolbar needs. multi lets the pool row collapse.
function sbTab($body, pool, multi, idx, ctl){
// Pools start expanded; everything under them starts collapsed.
var data = null, open = {'': true};
// Selected snapshots for batch delete, keyed rel + "\n" + snapshot name.
var sel = {}, vsel = {};  // vsel: selected subvolumes/datasets, by rel
function skey(rel, s){ return rel + '\n' + s; }
function cb(cls, rel, on, title){ return '<td class="sb-cb"><input type="checkbox" class="'+cls+'" data-rel="'+esc(rel)+'"'+(on ? ' checked' : '')+(title ? ' title="'+title+'"' : '')+'></td>'; }
// A group is checked when every snapshot in it is selected.
function allSel(rel){ var n = Object.keys(data.items[rel].snaps); return n.length && n.every(function(s){ return sel[skey(rel, s)]; }); }
var kind = function(){ return data && data.fs == 'zfs' ? 'dataset' : 'subvolume'; };
// noDelete says why a subvolume/dataset can't be deleted yet: snapshots
// or other subvolumes/datasets inside it ('' when it can). zfs snapshots
// are inside their dataset; btrfs ones in .snapshots sit next to it and
// don't count.
function noDelete(rel){
  var it = data.items[rel], k = kind(), zfs = data.fs == 'zfs', ns = 0, nk = 0;
  if (it.prev !== undefined) return '';
  Object.keys(data.items).forEach(function(r){
    var o = data.items[r];
    if (r.indexOf(rel+'/') === 0 && !o.store && (zfs || o.mnt)) nk++;
    if (!zfs && it.mnt) Object.keys(o.snaps).forEach(function(n){ if ((o.snaps[n].path || '').indexOf(it.mnt+'/') === 0) ns++; });
  });
  if (zfs) ns = Object.keys(it.snaps).length;
  if (ns) return 'This '+k+' contains '+ns+' snapshot'+(ns == 1 ? '' : 's')+'. Delete '+(ns == 1 ? 'it' : 'them')+' first.';
  if (nk) return 'This '+k+' contains '+nk+' other '+k+(nk == 1 ? '' : 's')+'. Delete or move '+(nk == 1 ? 'it' : 'them')+' first.';
  return '';
}

// btrfs sizes need quotas: a dash then says why.
function used(b){
  if ((b === null || b === undefined) && data.quota == 'off') return '<span title="Sizes need btrfs quotas: use Show sizes (the pie icon) on the pool row">—</span>';
  return size(b);
}
// sentTo: the paired servers' pools a zfs snapshot is held for, as the last
// autosnap sent there (lib.php sent_holds).
function sentTo(sn){ return (sn.holds || []).filter(function(h){ return SENT.test(h); }).map(function(h){ return h.replace(SENT, ''); }); }
function lock(it){ return it.ro ? ' <i class="fa fa-lock" title="Read-only" style="opacity:.7"></i>' : ''; }
function browse(path){ return path ? '<a href="/Main/Browse?dir='+encodeURIComponent(path)+'" title="Browse"><i class="fa fa-folder-open-o"></i></a>' : ''; }
function vol(r){ var it = data.items[r]; return !it.store && !it.recv; }
// A replicated snapshot shows where it went (-> backup/appdata) or, on
// the pool that received it, where it came from (<- cache/appdata). A
// paired server shows by name only (<- tower on what it sent, -> tower on
// the newest snapshot sent there, its replication base), the full
// tower:pool/path in the tooltip.
// The replication base, the newest one shared with a pool, gets a badge.
function remoteFrom(rel){ var f = (data.items[rel] || {}).from || ''; return f.indexOf(':') > 0 ? f : ''; }
// remoteDir: '<- tower' or '-> tower, nas' with the full places as its tooltip.
function remoteDir(arrow, servers, title){ return '<span class="sb-dir" title="'+esc(title)+'">'+esc(arrow+' '+servers.join(', '))+'</span>'; }
function badge(sn, rel){
  var to = (sn.peers || []).map(function(q){ return pname(q) + '/' + rel; }), out = [];
  if (sn.recv) {
    var rf = remoteFrom(rel);
    if (rf) out.push(remoteDir('\u2190', [rf.split(':')[0]], 'Received from '+rname(rf)));
    else out.push('<span class="sb-dir" title="Received from another pool">'+esc('\u2190 ' + (to.join(', ') || 'another pool'))+'</span>');
  } else if (to.length) out.push('<span class="sb-dir" title="Replicated to another pool">'+esc('\u2192 ' + to.join(', '))+'</span>');
  if (sn.remote) {
    var places = sn.remote.map(function(t){ var i = t.indexOf('/'); return t.slice(0, i)+':'+pname(t.slice(i + 1))+'/'+rel; });
    out.push(remoteDir('\u2192', sn.remote.map(function(t){ return t.split('/')[0]; }), 'The newest snapshot sent to '+places.join(', ')));
  }
  return out.join(' ');
}
// Where a received item came from: the paired server and its pool, or the
// pools sharing its snapshots.
function received(rel){
  var rf = remoteFrom(rel);
  if (rf) return rf;
  var p = {};
  Object.keys(data.items[rel].snaps).forEach(function(s){ (data.items[rel].snaps[s].peers || []).forEach(function(q){ p[q] = 1; }); });
  return Object.keys(p).map(function(q){ return pname(q) + '/' + rel; }).join(', ');
}
// Unraid's loading logo while a request takes over half a second (sleeping
// disks spinning up), so the page doesn't look stuck. Shared by every tab.
// Hides it only if we showed it: Unraid uses it too.
window.sbSpin = window.sbSpin || (function(){
  var n = 0, t = null, mine = false;
  return function(on){
    n = Math.max(0, n + (on ? 1 : -1));
    clearTimeout(t);
    if (n) t = setTimeout(function(){ var s = $('div.spinner.fixed'); if (!s.is(':visible')) { s.show(); mine = true; } }, 500);
    else if (mine) { $('div.spinner.fixed').hide(); mine = false; }
  };
})();
// failed(message), when given, takes the error instead of a popup.
function post(args, done, failed){
  args.pool = pool; args.csrf_token = csrf_token;
  sbSpin(true);
  $.post(url, args, function(r){
    if (r && r.error) { (failed || oops)(r.error); return; }
    if (r && r.inuse) { inUse(r, function(){ post($.extend(args, {force:1}), done, failed); }); return; }
    if (done) done(r);
  }, 'json').fail(function(x){ (failed || oops)(x.responseText || 'Request failed'); }).always(function(){ sbSpin(false); });
}

// mark puts the replication bases on paired servers (askRemotes) into data.
function mark(){
  var b = ((remote.here || {}).bases || {})[pool] || {};
  Object.keys(data.items).forEach(function(r){
    Object.keys(data.items[r].snaps).forEach(function(s){
      var sn = data.items[r].snaps[s], to = (b[r] || {})[s];
      if (sn.remote) { sn.base = sn.base0; delete sn.remote; }
      if (to) { sn.base0 = sn.base; sn.base = (sn.base || []).concat(to); sn.remote = to; }
    });
  });
}
// quiet (Auto-refresh): no spinner and no error popups, and one at a time.
var loading = false;
function load(quiet){
  var args = {cmd:'list', folders:$('#sb-root .sb-folders').prop('checked') ? 1 : ''};
  var show = function(r){ data = r; mark(); destr(!!r.destructive); render(); if (quiet !== true) askRemotes(); };
  if (quiet !== true) { post(args, show); return; }
  if (loading) return;
  loading = true;
  $.post(url, $.extend(args, {pool:pool, csrf_token:csrf_token}), function(r){ if (r && !r.error) show(r); }, 'json').always(function(){ loading = false; });
}
// The Name width is measured with the page font: on a first visit that
// web font may still be loading, so draw again once it is in (and when
// any later font finishes loading).
if (document.fonts) {
  document.fonts.ready.then(function(){ if (data) render(); });
  document.fonts.addEventListener('loadingdone', function(){ if (data) render(); });
}
// Called by the Unraid task window when a replicate finishes.
window['sbReload'+idx] = load;

function render(){
  var rows = [], nodes = {}, kids = {}, sub = data.fs == 'zfs' ? 'Dataset' : 'Subvolume';
  // Drop selections of snapshots that are gone.
  Object.keys(sel).forEach(function(k){ var i = k.indexOf('\n'), it = data.items[k.slice(0, i)]; if (!it || !it.snaps[k.slice(i + 1)]) delete sel[k]; });
  Object.keys(vsel).forEach(function(r){ if (!data.items[r] || !vol(r)) delete vsel[r]; });
  // Relative (btrfs; on unless turned off in this browser): each subvolume's
  // snapshots nest under it, as on zfs; .snapshots keeps only the pool's own.
  var nest = data.fs == 'btrfs' && localStorage.getItem('sbNest') !== '0';
  if (nest && !Object.keys((data.items[''] || {}).snaps || {}).length) delete data.items['.snapshots'];
  else if (data.store && !data.items['.snapshots']) data.items['.snapshots'] = {used:null, snaps:{}, mnt:data.store, store:true};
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
  // One pool alone never collapses; on the all-pools page it does.
  if (!multi) open[''] = true;
  // On btrfs, snapshots show where they live: under .snapshots, not their subvolume.
  var byStore = data.fs == 'btrfs' && !!data.items['.snapshots'] && !nest;
  // inStore: rel's snapshots are drawn under .snapshots, not under it.
  function inStore(r){ return byStore || (nest && r === '' && !!data.items['.snapshots']); }
  function pad(d){ return ' style="padding-left:'+(8 + d*22)+'px"'; }
  // The pool row counts every snapshot on the pool, not only its own.
  function total(){ return Object.keys(data.items).reduce(function(t, r){ return t + (data.items[r].store ? 0 : Object.keys(data.items[r].snaps).length); }, 0); }
  function caret(r, n){ return n ? '<i class="fa fa-'+(open[r]?'minus':'plus')+'-square-o"></i> ' : '<i class="fa fa-square-o" style="visibility:hidden"></i> '; }
  function draw(rel, d, parent){
    var it = data.items[rel], root = rel === '';
    // A drive under /mnt/disks (Unassigned Devices) shows by its own name.
    var name = root ? pool.split('/').pop() : parent === '' ? rel : rel.slice(parent.length + 1);
    var folders = (data.folders || {})[rel] || [];
    var snaps = Object.keys(it.snaps), n = kids[rel].length + folders.length + (inStore(rel) ? 0 : snaps.length);
    // btrfs: .snapshots lists each subvolume's folder, then its snapshots.
    var held = it.store ? Object.keys(data.items).filter(function(r){ return !data.items[r].store && inStore(r) && Object.keys(data.items[r].snaps).length; }).sort() : [];
    if (it.store) { n += held.length; snaps = []; held.forEach(function(r){ snaps = snaps.concat(Object.keys(data.items[r].snaps)); }); }
    // An orphan opens its folder in .snapshots, only there when it has
    // snapshots on this pool (not just copies on another, e.g. after the
    // pool was erased): those it is restored from.
    var local = it.orphan && data.store && Object.keys(it.snaps).length;
    var ghost = !!it.recv, acts = [browse(it.mnt || (local ? data.store+'/'+rel : null))];
    // A received copy is only restored (or, zfs, deleted): snapshotting or
    // renaming it would break the next incremental receive.
    if (ghost) acts.push('<a data-a="restorevol" title="Restore"><i class="fa fa-download"></i></a>');
    // A zfs rollback's .prev: only reverted to or deleted.
    var prev = it.prev !== undefined;
    if (prev && data.destructive) acts.push('<a data-a="revert" class="sb-danger" title="Revert '+esc(it.prev)+' to this"><i class="fa fa-exchange"></i></a>');
    if (!it.store && !ghost && !prev) acts.push('<a data-a="snapshot" title="Snapshot"><i class="fa fa-camera"></i></a>');
    if (root && data.quota == 'off') acts.push('<a data-a="quota" title="Turn on btrfs quotas to see sizes"><i class="fa fa-pie-chart"></i></a>');
    if (!root && !it.store && !ghost && !prev && (data.targets.length || Object.keys(data.remotes || {}).length)) acts.push('<a data-a="replicate" title="Replicate"><i class="fa fa-clone"></i></a>');
    if (!root && !it.store && !ghost && !prev) acts.push('<a data-a="rename" title="Rename"><i class="fa fa-pencil"></i></a>');
    // Delete only in Destructive mode, last so nothing else moves.
    // Grayed while snapshots or others are inside it.
    if (data.destructive && !root && !it.store && !it.orphan) {
      var nd = noDelete(rel);
      acts.push('<a data-a="delete" class="'+(nd ? 'sb-blocked' : 'sb-danger')+'" title="'+(nd ? esc(nd) : 'Delete')+'"><i class="fa fa-trash"></i></a>');
    }
    var icon = '<i class="fa fa-database" style="color:#486dba"></i> ';
    var from = ghost ? received(rel) : '';
    var check = it.store ? '<td class="sb-cb"></td>' : ghost ? cb('sb-grp', rel, allSel(rel), 'Select all its snapshots') : cb('sb-vol', rel, vsel[rel]);
    rows.push('<tr data-rel="'+esc(rel)+'"'+(ghost ? ' class="sb-ghost" title="Received'+(from ? ' from '+esc(rname(from)) : '')+': not a writable '+kind()+' here. Restore makes one."' : '')+'>'+check+(root && !multi ? '<td'+pad(d)+'>' : '<td class="sb-toggle"'+pad(d)+'>'+caret(rel, n || root))+icon+'<b>'+esc(name)+'</b>'+lock(it)+(root ? note() : '')+'</td><td class="sb-repl">'+(!from ? '' : remoteFrom(rel) ? remoteDir('\u2190', [from.split(':')[0]], 'Received from '+rname(from)) : '<span class="sb-dir">\u2190 '+esc(from)+'</span>')+'</td><td></td><td>'+(root ? data.fs : '')+'</td><td>'+(root ? (/\//.test(pool) ? 'Drive' : 'Pool') : ghost ? 'Received' : prev ? '<span title="'+esc(it.prev)+' before a rollback">Previous</span>' : sub)+
      '</td><td>'+used(it.used)+'</td><td>'+(root ? total() : snaps.length)+'</td><td></td><td class="sb-act">'+acts.join('')+'</td></tr>');
    if (!open[rel]) return;
    if (it.store) held.forEach(function(r){
      var key = 'snaps:'+r, cnt = Object.keys(data.items[r].snaps).length;
      var orph = data.items[r].orphan;
      rows.push('<tr data-key="'+esc(key)+'">'+cb('sb-grp', r, allSel(r), 'Select all in this folder')+'<td class="sb-toggle"'+pad(d+1)+'>'+caret(key, cnt)+'<i class="fa fa-folder-o"></i> <b>'+esc(r === '' ? pool : r)+
        '</b>'+(orph ? ' <i class="fa fa-download" title="No '+kind()+' named '+esc(r)+' on this pool: snapshots replicated here from another pool" style="opacity:.7"></i>' : '')+'</td><td class="sb-repl"></td><td></td><td></td><td>'+(orph ? 'Received' : 'Folder')+'</td><td></td><td>'+cnt+'</td><td></td><td class="sb-act">'+browse(data.store+'/'+(r === '' ? '.root' : r))+'</td></tr>');
      if (open[key]) drawSnaps(r, d + 2);
    });
    if (!inStore(rel)) drawSnaps(rel, d + 1);
    kids[rel].sort(function(x, y){ return x.localeCompare(y); }).forEach(function(k){ draw(k, d + 1, rel); });
    // Show folders: plain ones, to convert into a subvolume/dataset.
    folders.slice().sort(function(x, y){ return x.localeCompare(y); }).forEach(function(f){
      rows.push('<tr data-rel="'+esc(rel)+'" data-folder="'+esc(f)+'"><td class="sb-cb"></td><td'+pad(d+1)+'><i class="fa fa-square-o" style="visibility:hidden"></i> <i class="fa fa-folder-o"></i> '+esc(f)+
        '</td><td class="sb-repl"></td><td></td><td></td><td>Folder</td><td></td><td></td><td></td><td class="sb-act">'+browse(it.mnt+'/'+f)+'<a data-a="convert" title="Convert to a '+kind()+'"><i class="fa fa-database"></i></a></td></tr>');
    });
  }
  function drawSnaps(rel, d){
    var it = data.items[rel];
    // Newer than the snapshot it was made from (btrfs): Fast forward.
    var order = Object.keys(it.snaps), at = it.at ? order.indexOf(it.at) : -1;
    // One row per day, newest first; expand a day to see its snapshots.
    var days = {}, dayList = [];
    order.slice().reverse().forEach(function(s){
      var k = dayOf(it.snaps[s].taken);
      if (!days[k]) { days[k] = []; dayList.push(k); }
      days[k].push(s);
    });
    dayList.forEach(function(k){
      var key = 'day:'+rel+'\n'+k, on = days[k].every(function(s){ return sel[skey(rel, s)]; });
      rows.push('<tr data-key="'+esc(key)+'"><td class="sb-cb"><input type="checkbox" class="sb-day" data-rel="'+esc(rel)+'" data-day="'+esc(k)+'"'+(on ? ' checked' : '')+' title="Select this day"></td>'+
        '<td class="sb-toggle"'+pad(d)+'>'+caret(key, 1)+'<i class="fa fa-calendar"></i> <b>'+esc(dayName(k))+'</b></td><td class="sb-repl"></td><td></td><td></td><td></td><td></td><td>'+days[k].length+'</td><td></td><td class="sb-act"></td></tr>');
      if (open[key]) daySnaps(days[k], d + 1);
    });
    function daySnaps(list, d){ list.forEach(function(s){
      var sn = it.snaps[s];
      var sp = sn.path;
      // Holds: the replication's (the last autosnap sent to a paired server)
      // show as a lock, all others by the pin.
      var sent = sentTo(sn), mine = (sn.holds || []).length > sent.length;
      var held = sn.holds && sn.holds.length;
      var nm = held ? '<span class="sb-held" title="Held by '+esc(sn.holds.join(', '))+': zfs will not delete it until released">'+esc(s)+'</span>' : esc(s);
      // Replication base: blue, with a link icon.
      if (sn.base) nm = (held ? nm : '<span class="sb-base">'+nm+'</span>')+' <i class="fa fa-link sb-base" title="Replication base: the newest snapshot shared with '+esc(sn.base.join(', '))+'. The next replication sends changes from it. Keep it."></i>';
      if (sent.length) nm += ' <a data-a="releasesent" title="Held as the last autosnap sent to '+esc(sent.join(', '))+', until the next one is sent. Click to release it."><i class="fa fa-lock sb-held"></i></a>';
      var acts = browse(sp);
      if (sp && (it.mnt || order[0] != s)) acts += '<a data-a="diff" title="Diff: what changed since the snapshot before"><i class="fa fa-columns"></i></a>';
      if (data.fs == 'zfs') acts += mine ? '<a data-a="release" class="sb-held" title="Release (held by '+esc(sn.holds.filter(function(h){ return !SENT.test(h); }).join(', '))+')"><i class="fa fa-thumb-tack"></i></a>'
        : '<a data-a="hold" title="Hold: zfs will not delete it until released"><i class="fa fa-thumb-tack"></i></a>';
      if (sn.ro && !sn.recv && !it.recv && !it.orphan && !it.prev && rel !== '' && (data.targets.length || Object.keys(data.remotes || {}).length)) acts += '<a data-a="replicate" title="Send this snapshot to another pool or a paired server"><i class="fa fa-clone"></i></a>';
      acts += '<a data-a="renamesnap" title="Rename"><i class="fa fa-pencil"></i></a>';
      // Delete and Rollback only in Destructive mode, last so the other
      // icons stay put when it turns on.
      if (data.destructive) acts += '<a data-a="deletesnap" class="sb-danger" title="Delete"><i class="fa fa-trash"></i></a>';
      if (data.destructive && !it.recv && !it.orphan && !it.prev) acts += at >= 0 && order.indexOf(s) > at
        ? '<a data-a="rollback" class="sb-danger" title="Fast forward to this snapshot"><i class="fa fa-fast-forward"></i></a>'
        : '<a data-a="rollback" class="sb-danger" title="Roll back to this snapshot"><i class="fa fa-backward"></i></a>';
      rows.push('<tr data-rel="'+esc(rel)+'" data-snap="'+esc(s)+'">'+cb('sb-sel', rel, sel[skey(rel, s)])+'<td'+pad(d)+'><i class="fa fa-square-o" style="visibility:hidden"></i> <i class="fa fa-camera"></i> '+nm+lock(sn)+
        '</td><td class="sb-repl">'+badge(sn, rel)+'</td><td>'+interval(s)+'</td><td></td><td>Snapshot</td><td>'+used(sn.used)+'</td><td></td><td>'+when(sn.created)+'</td><td class="sb-act">'+acts+'</td></tr>');
    }); }
  }
  draw('', 0, null);
  $body.html(rows.join(''));
  nameWidth(kids, inStore);
  ctl.changed();
}

// Keep the Name column at least as wide as the widest snapshot row would
// be, collapsed or not, so the columns don't jump when you expand.
var measure = document.createElement('canvas').getContext('2d');
function nameWidth(kids, inStore){
  var td = $body.find('td').eq(1);
  if (!td.length) return;
  // Built from parts: the font shorthand can come back empty or with a
  // line height, which canvas ignores and falls back to 10px.
  var cs = getComputedStyle(td[0]);
  measure.font = cs.fontStyle+' '+cs.fontWeight+' '+cs.fontSize+' '+cs.fontFamily;
  var depth = {};
  (function walk(r, d){ depth[r] = d; kids[r].forEach(function(k){ walk(k, d + 1); }); })('', 0);
  var max = 0;
  Object.keys(data.items).forEach(function(r){
    if (data.items[r].store) return;
    // btrfs: pool > .snapshots > folder > snapshot; zfs: under its dataset.
    // A day row sits between them and their snapshots.
    var d = (inStore(r) ? depth['.snapshots'] + 2 : depth[r] + 1) + 1;
    Object.keys(data.items[r].snaps).forEach(function(s){
      // padding + spacer + camera icon + lock, then the name itself
      max = Math.max(max, 8 + d*22 + 60 + measure.measureText(s).width);
    });
  });
  // Name gets the rest of the width; the table grows sideways when that is too little.
  // Subvolume/dataset rows too (pool rows also carry their notes).
  Object.keys(data.items).forEach(function(r){
    var d = depth[r] === undefined ? 1 : depth[r];
    var it = data.items[r];
    var txt = r === '' ? pool.split('/').pop() + '   ' + $('<div>').html(note()).text() : r.split('/').pop();
    // Names are bold (about a tenth wider than measured).
    var w = measure.measureText(txt).width * 1.1;
    max = Math.max(max, 8 + d*22 + 50 + w);
  });
  need[pool] = Math.ceil(max);
  sizeName();
}
// The Name column starts at 400px
// and grows for longer names, never to the rest of the page.
// On a narrow page the table scrolls sideways rather than wrap names.
function sizeName(){
  var w = Math.max.apply(null, [400].concat(Object.keys(need).map(function(k){ return Math.ceil(need[k] / 40) * 40; })));
  $('#sb-root col.c-name').css('width', w + 'px');
  $('#sb-root .sb-table').css('width', (w + 987) + 'px');
}
// Notes on the pool row: sizes still being counted, excluded rows, copies
// still being received.
function note(){
  var n = [];
  if (data.quota == 'counting') n.push('counting sizes; Refresh in a bit');
  if (data.hidden) n.push(data.hidden+' excluded');
  var rc = data.items && data.items[''] && data.items[''].receiving;
  if (rc) n.push(rc+(rc > 1 ? ' replication copies' : ' replication copy')+' still receiving');
  return n.length ? '<span class="sb-dir">'+esc(n.join(', '))+'</span>' : '';
}


$body.on('change', 'input.sb-sel', function(){
  var tr = $(this).closest('tr'), k = skey(tr.attr('data-rel'), tr.attr('data-snap'));
  if (this.checked) sel[k] = 1; else delete sel[k];
  render();
});
$body.on('change', 'input.sb-grp', function(){
  var rel = $(this).attr('data-rel'), on = this.checked;
  Object.keys(data.items[rel].snaps).forEach(function(s){ if (on) sel[skey(rel, s)] = 1; else delete sel[skey(rel, s)]; });
  render();
});
$body.on('change', 'input.sb-day', function(){
  var rel = $(this).attr('data-rel'), day = $(this).attr('data-day'), on = this.checked, it = data.items[rel];
  Object.keys(it.snaps).forEach(function(s){
    if (dayOf(it.snaps[s].taken) != day) return;
    if (on) sel[skey(rel, s)] = 1; else delete sel[skey(rel, s)];
  });
  render();
});
$body.on('change', 'input.sb-vol', function(){
  var rel = $(this).attr('data-rel');
  if (this.checked) vsel[rel] = 1; else delete vsel[rel];
  render();
});
// Prune: the selected snapshots, plus every snapshot of a selected subvolume.
function pruneList(){
  var all = $.extend({}, sel);
  Object.keys(vsel).forEach(function(r){ Object.keys(data.items[r].snaps).forEach(function(s){ all[skey(r, s)] = 1; }); });
  return Object.keys(all).map(function(k){ var i = k.indexOf('\n'); return {rel:k.slice(0, i), snap:k.slice(i + 1)}; });
}
$body.on('click', '.sb-toggle', function(){
  var tr = $(this).closest('tr'), key = tr.attr('data-key') || tr.attr('data-rel');
  open[key] = !open[key]; render();
});

$body.on('click', 'a[data-a]', function(){
  var tr = $(this).closest('tr'), rel = tr.attr('data-rel'), snap = (tr.attr('data-snap') || ''), a = $(this).data('a');
  var label = rel || pool;
  switch (a) {
  case 'snapshot':
    swal({title:'Snapshot '+esc(label), text:snapForm([data.fs]), html:true, showCancelButton:true, confirmButtonText:'Snapshot', closeOnConfirm:true}, function(ok){
      if (!ok) return;
      var o = snapVals();
      post({cmd:'snapshot', rel:rel, name:o.name, recursive:o.recursive, readonly:o.readonly}, function(r){ open[rel] = true; open['snaps:'+rel] = true; if (data.fs == 'btrfs') open['.snapshots'] = true; load(); if (r.failed && r.failed.length) oops('Some did not go through:\n' + r.failed.join('\n')); });
    });
    snapFocus();
    break;
  case 'diff':
    // The Diff tab, with the snapshot before it; the oldest one with Live.
    var sns = Object.keys(data.items[rel].snaps), n = sns.indexOf(snap);
    sessionStorage.setItem('sbDiff', JSON.stringify(n > 0 ? {pool:pool, rel:rel, from:sns[n - 1], to:snap} : {pool:pool, rel:rel, from:snap, to:''}));
    if (window.sbDiffShow) sbDiffShow(); else location.href = '/Utilities/SnapshotManager';
    break;
  case 'replicate':
    // Pools of the same kind here, then paired servers (Remote tab), asked
    // first what they offer now.
    post({cmd:'remotetargets', fs:data.fs}, function(x){
      data.remotes = x.targets || {};
      var opt = function(v, t){ return '<option value="'+esc(v)+'">'+esc(t)+'</option>'; };
      var rem = data.remotes, remk = Object.keys(rem);
      if (!data.targets.length && !remk.length) { oops('No pool of the same kind here or on a paired server to replicate to'); return; }
      var sel = '<select id="sb-target">' + data.targets.map(function(t){ return opt(t, pname(t)); }).join('') +
        (remk.length ? '<optgroup label="Paired servers">'+remk.map(function(t){ return opt(t, rem[t]); }).join('')+'</optgroup>' : '') + '</select>';
      // Three lines: what it does, where it goes, then the follow-ups.
      var local = data.fs == 'zfs' ? '<b>&lt;pool&gt;/'+esc(rel)+'</b> (read-only, not mounted)' : '<b>/mnt/&lt;pool&gt;/.snapshots/'+esc(rel)+'</b>';
      var remote = local + ' on that server';
      // On a snapshot's row (snap): that one goes, with the autosnaps still to send.
      var what = snap ? rel+' @ '+snap : rel, how = !snap ? 'Takes a new snapshot and sends it to:'
        : 'Sends this snapshot, and any autosnaps not sent yet, to:';
      swal({title:'Replicate '+esc(what), customClass:snap ? 'sb-pickw' : '', text:how+'<br><span id="sb-where">'+(data.targets.length ? local : remote)+'</span><br>'+(snap && !interval(snap) ? 'Schedules never prune it there: it stays until you delete it.' : 'Future replications only send the incremental changes.')+'<br><br>Target: '+sel,
        type:'info', html:true, showCancelButton:true, confirmButtonText:'Replicate', closeOnConfirm:true}, function(ok){
        if (!ok) return;
        var target = $('#sb-target').val(), to = rem[target] || target;
        post({cmd:'replicate', rel:rel, target:target, snap:snap || ''}, function(r){ openPlugin(r.task, 'Replicate '+what+' to '+to, '', 'sbReload'+idx); });
      });
      $('#sb-target').on('change', function(){ $('#sb-where').html(this.value.indexOf('remote:') === 0 ? remote : local); });
    });
    break;
  case 'restorevol':
    // Its snapshots here and the copies replicated to other pools.
    var it = data.items[rel], list = Object.keys(it.snaps).map(function(s){ return {key:s, name:s, pool:pool, created:it.snaps[s].created, taken:it.snaps[s].taken}; })
      .concat(Object.keys(it.away || {}).map(function(k){ var a = it.away[k];
        var here = Object.keys(it.snaps).filter(function(s){ return (it.snaps[s].as || {})[a.pool] === a.name; })[0];
        return {key:k, name:a.name, pool:a.pool, created:a.created, taken:a.created, here:here}; }));
    if (!list.length) { oops('No snapshots to restore from'); break; }
    var zfs = data.fs == 'zfs';
    var body = 'Makes a writable '+kind()+' on <b>'+esc(pname(pool))+'</b> from the snapshot below.'+(Object.keys(it.snaps).length ? ' The received snapshots are left as they are, so replication into them keeps working.' : '')+'<br><br>'+picker(list, pool);
    var done = function(r){
      if (r && r.task) { openPlugin(r.task, 'Restore '+rel, '', 'sbReload'+idx); return; }
      open[rel] = true; load(); if (r && r.msg) setTimeout(function(){ swal({title:'Restored', text:r.msg, type:'success'}); }, 150);
    };
    if (zfs) {
      swal({title:'Restore '+esc(rel), type:'input', html:true, customClass:'sb-pickw', inputValue:rel+'_restored', showCancelButton:true, confirmButtonText:'Restore', closeOnConfirm:true,
        text:body+'New dataset name (from a snapshot here it is a zfs clone: that snapshot cannot be pruned while the clone exists, until you run <b>zfs promote</b> on it):'}, function(v){
        if (v === false) return;
        var s = $('#sb-opt').val();
        if ($.trim(v)) post({cmd:'restorevol', rel:rel, snap:s, name:$.trim(v)}, done);
      });
    } else {
      swal({title:'Restore '+esc(rel)+'?', type:'info', html:true, customClass:'sb-pickw', showCancelButton:true, confirmButtonText:'Restore', closeOnConfirm:true,
        text:body+'It is created at <b>'+esc(pname(pool))+'/'+esc(rel)+'</b>.'}, function(ok){
        var s = $('#sb-opt').val();
        if (ok) post({cmd:'restorevol', rel:rel, snap:s}, done);
      });
    }
    pickerWire(list, pool);
    break;
  case 'quota':
    confirmBox('Show sizes for '+esc(pname(pool))+'?',
      'Runs <b>btrfs quota enable</b>, which turns on space accounting so btrfs tracks how much each subvolume and snapshot uses. '+
      'It sets <b>no size limits</b>.<br><br>The first count runs in the background and can take a while on a big pool. '+
      'Afterwards, deleting snapshots and balancing do a bit more work. Turn it off any time with <b>btrfs quota disable /mnt/'+esc(pool)+'</b>.',
      function(){ post({cmd:'quota'}, load); });
    break;
  case 'rename':
    ask('Rename '+label, 'New name, relative to the pool', rel, function(n){ if (n && n != rel) post({cmd:'rename', rel:rel, name:n}, load); });
    break;
  case 'delete':
    var nd = noDelete(rel);
    if (nd) { swal({title:'Can\'t delete '+esc(label)+' yet', text:nd, type:'info', html:true}); break; }
    var ns = Object.keys(data.items[rel].snaps).length, pv = data.items[rel].prev;
    if (pv !== undefined) { typeName('Delete '+esc(label)+'?', 'This keeps the rollback of <b>'+esc(pv)+'</b>: what it was before, and its '+ns+' snapshot'+(ns == 1 ? '' : 's')+', are deleted.', label, function(){ post({cmd:'delete', rel:rel}, load); }); break; }
    typeName('Delete '+esc(label)+'?', 'This deletes the '+kind()+' and all its data.'+(data.fs == 'btrfs' && ns ? ' Its '+ns+' snapshot'+(ns == 1 ? ' stays' : 's stay')+' in .snapshots, and Restore can bring it back from '+(ns == 1 ? 'it' : 'them')+'.' : ''), label, function(){ post({cmd:'delete', rel:rel}, load); });
    break;
  case 'convert':
    var f = tr.attr('data-folder'), z = data.fs == 'zfs';
    swal({title:'Convert '+esc(f)+'?', type:'info', html:true, showCancelButton:true, confirmButtonText:'Convert', closeOnConfirm:true,
      text:'Makes <b>'+esc(f)+'</b> a '+kind()+'. '+(z ? 'Its files are copied in, which needs free space as big as the folder unless the pool has block cloning.' : 'Its files are copied in with reflinks, which take no extra space.')+
        '<br><br>The folder is kept as <b>'+esc((rel === '' ? '.' : '')+f)+'.prev</b> until you delete it.'}, function(ok){
      if (ok) post({cmd:'convert', rel:rel, name:f}, function(r){ openPlugin(r.task, 'Convert '+f, '', 'sbReload'+idx); });
    });
    break;
  case 'revert':
    var pv = data.items[rel].prev;
    swal({title:'Revert '+esc(pv)+'?', text:'<b>'+esc(pv)+'</b> goes back to how it was before its rollback (<b>'+esc(label)+'</b>). What it is now is kept as <b>'+esc(pv)+'.prev</b>, so you can revert to that too.', type:'warning', html:true, showCancelButton:true, confirmButtonText:'Revert', closeOnConfirm:true}, function(ok){
      if (ok) post({cmd:'revert', rel:rel}, function(r){ load(); setTimeout(function(){ swal({title:'Reverted', text:r.msg, type:'success'}); }, 150); });
    });
    break;
  case 'renamesnap':
    ask('Rename snapshot', '', snap, function(n){ if (n && n != snap) post({cmd:'renamesnap', rel:rel, snap:snap, name:n}, load); });
    break;
  case 'hold':
    post({cmd:'hold', rel:rel, snap:snap}, load);
    break;
  case 'release':
    post({cmd:'release', rel:rel, snap:snap}, load);
    break;
  case 'releasesent':
    var to = sentTo(data.items[rel].snaps[snap]).join(', ');
    confirmBox('Release for replication?', '<b>'+esc(snap)+'</b> is the last autosnap sent to <b>'+esc(to)+'</b>. The hold keeps it here until the next one is sent, even while that server is off.<br><br>'+
      'Once released, a schedule or you can delete it. If it is gone at the next replication, that sends a full copy.', function(){ post({cmd:'releasesent', rel:rel, snap:snap}, load); });
    break;
  case 'rollback':
    var it = data.items[rel], all = Object.keys(it.snaps), newer = all.slice(all.indexOf(snap) + 1);
    var fwd = it.at && all.indexOf(snap) > all.indexOf(it.at);
    var zfs = data.fs == 'zfs', text = fwd
      ? 'Everything in <b>'+esc(label)+'</b> moves forward to how it was at '+esc(when(it.snaps[snap].taken))+'. Changes made in it since it was made from <b>'+esc(it.at)+'</b> are lost.'
      : 'Everything in <b>'+esc(label)+'</b> goes back to how it was at '+esc(when(it.snaps[snap].taken))+'. Changes made since then are lost.';
    if (zfs && rel !== '') text += '<br><br>What it is now is kept as <b>'+esc(label)+'.prev</b>'+(newer.length ? ' with its '+newer.length+' newer snapshot'+(newer.length > 1 ? 's' : '') : '')+'. Revert undoes the rollback.';
    else if (zfs && newer.length) {
      text += '<br><br>zfs also deletes the '+newer.length+' newer snapshot'+(newer.length > 1 ? 's' : '')+':<br>'+names(newer, esc);
      var nb = newer.filter(function(s){ return it.snaps[s].base; });
      if (nb.length) text += '<br><br><b>'+nb.map(esc).join(', ')+'</b> '+(nb.length > 1 ? 'are replication bases' : 'is a replication base')+'. '+baseWarn();
      else text += remoteWarn([{data:function(){ return data; }}]);
      var nh = newer.filter(function(s){ return it.snaps[s].holds; });
      if (nh.length) { oops('Newer snapshots are held: '+nh.join(', ')+'. Release them first.'); break; }
    } else if (!zfs) text += '<br><br>Its snapshots, newer ones included, are kept.';
    if (!zfs || rel === '') text += '<br><br><b>This cannot be undone.</b>';
    swal({title:(fwd ? 'Fast forward to ' : 'Roll back to ')+esc(snap)+'?', text:text, type:'warning', html:true, showCancelButton:true, confirmButtonText:fwd ? 'Fast forward' : 'Roll back', closeOnConfirm:true}, function(ok){
      if (ok) post({cmd:'rollback', rel:rel, snap:snap}, function(r){ load(); setTimeout(function(){ swal({title:fwd ? 'Fast-forwarded' : 'Rolled back', text:r.msg, type:'success'}); }, 150); });
    });
    break;
  case 'deletesnap':
    var sn = data.items[rel].snaps[snap];
    if (sn.holds) { oops(sentTo(sn).length ? 'This snapshot is held as the last one sent to '+sentTo(sn).join(', ')+': release that first (the lock by its name).' : 'This snapshot is held: release it first.'); break; }
    confirmBox(sn.base ? 'Delete replication base?' : 'Delete snapshot?', esc(label)+' @ '+esc(snap)+
      (sn.base ? '<br><br>This is the newest snapshot shared with <b>'+esc(sn.base.join(', '))+'</b>. '+baseWarn()+'<br>Do not delete it until you are sure.' : remoteWarn([{data:function(){ return data; }}])), function(){ post({cmd:'deletesnap', rel:rel, snap:snap}, load); });
    break;
  }
});

load();
return {
  pool: pool,
  data: function(){ return data; },
  kind: kind,
  load: load,
  remotes: function(){ if (data) { mark(); render(); } },
  post: post,
  pruneList: pruneList,
  vols: function(){ return Object.keys(vsel); },
  counts: function(){
    var c = {sel:Object.keys(sel).length, vol:Object.keys(vsel).length, total:0, vols:0};
    if (data) Object.keys(data.items).forEach(function(r){ c.total += Object.keys(data.items[r].snaps).length; if (vol(r)) c.vols++; });
    return c;
  },
  selectAll: function(on){
    sel = {}; vsel = {};
    if (on && data) Object.keys(data.items).forEach(function(r){
      if (vol(r)) vsel[r] = 1;
      Object.keys(data.items[r].snaps).forEach(function(s){ sel[skey(r, s)] = 1; });
    });
    if (data) render();
  },
  opened: function(rels){ rels.forEach(function(x){ open[x] = true; open['snaps:'+x] = true; }); }
};
}
var only = <?=json_encode($sbPools)?>, focus = new URLSearchParams(location.search).get('pool');
// The toolbar works across every pool in the table.
var tabs = [], multi = !only.length;
var ctl = {changed: function(){
  var c = {sel:0, vol:0, total:0, vols:0}, np = 0;
  tabs.forEach(function(t){ var x = t.counts(); for (var k in c) c[k] += x[k]; np += t.pruneList().length; });
  $('#sb-root .sb-prune').val(np ? 'Prune ('+np+')' : 'Prune').prop('disabled', !np);
  $('#sb-root .sb-snapshot').val(c.vol ? 'Snapshot ('+c.vol+')' : 'Snapshot').prop('disabled', !c.vol);
  $('#sb-root .sb-all').prop('checked', c.total + c.vols > 0 && c.sel == c.total && c.vol == c.vols);
  if (!multi && tabs[0] && tabs[0].data()) $('#sb-root .sb-add').val('Add ' + tabs[0].kind());
  // Relative only where it does something: shown once a btrfs pool is listed.
  $('#sb-root .sb-nestl').toggle(tabs.some(function(t){ return t.data() && t.data().fs == 'btrfs'; }));
}};
// label names a pool's item: just the name on a pool's own tab, pool/name here.
function label(t, rel){ return multi ? t.pool + (rel ? '/' + rel : '') : (rel || t.pool); }
// run posts one request per pool, then reloads them and reports failures.
function run(jobs){
  var left = jobs.length, failed = [];
  jobs.forEach(function(j){
    var end = function(list){
      list.forEach(function(f){ failed.push(multi ? j.t.pool+': '+f : f); });
      if (--left) return;
      tabs.forEach(function(t){ t.selectAll(false); t.load(); });
      if (failed.length) oops('Some did not go through:\n' + failed.join('\n'));
    };
    j.t.post(j.args, function(r){ end(r.failed || []); }, function(e){ end([e]); });
  });
}
function start(list){
  $('#sb-root .sb-loading').remove();
  if (!list.length) { $('#sb-root .sb-table').append('<tbody><tr><td colspan="10">No btrfs or zfs pools or drives are mounted.</td></tr></tbody>'); return; }
  list.forEach(function(p, i){
    var $b = $('<tbody>').attr('data-pool', p).appendTo('#sb-root .sb-table');
    tabs.push(sbTab($b, p, multi, i, ctl));
  });
  if (focus) { var $f = $('#sb-root tbody').filter(function(){ return $(this).attr('data-pool') == focus; }); if ($f.length) $('html,body').scrollTop($f.offset().top - 80); }
}
$('#sb-root .sb-refresh').click(function(){ tabs.forEach(function(t){ t.load(); }); });
// Auto-refresh (Snapshot Browser page only; off unless turned on in this
// browser): every 5 s, skipped while a popup is open or the page is in the
// background.
var auto = null;
$('#sb-root .sb-auto').prop('checked', localStorage.getItem('sbAuto') === '1').change(function(){
  localStorage.setItem('sbAuto', this.checked ? '1' : '0');
  clearInterval(auto); auto = null;
  if (this.checked) auto = setInterval(function(){
    if (document.hidden || $('.sweet-alert:visible').length) return;
    tabs.forEach(function(t){ t.load(true); });
  }, 5000);
}).change();
$('#sb-root .sb-all').change(function(){ var on = this.checked; tabs.forEach(function(t){ t.selectAll(on); }); });
$('#sb-root .sb-add').click(function(){
  var ready = tabs.filter(function(t){ return t.data(); });
  if (!ready.length) return;
  var pick = multi ? 'Pool: <select id="sb-target">'+ready.map(function(t){ return '<option>'+esc(t.pool)+'</option>'; }).join('')+'</select><br><br>' : '';
  swal({title:'Add '+(multi ? 'subvolume or dataset' : ready[0].kind()), type:'input', html:true, showCancelButton:true, closeOnConfirm:true,
    text:pick+'Name, relative to the pool (use / to nest)'}, function(v){
    if (v === false || !$.trim(v)) return;
    var p = multi ? $('#sb-target').val() : ready[0].pool, t = ready.filter(function(x){ return x.pool == p; })[0];
    t.post({cmd:'create', name:$.trim(v)}, t.load);
  });
});
// Prune: the selected snapshots, plus every snapshot of a selected one,
// across pools. Replication bases are kept unless the box is ticked.
$('#sb-root .sb-prune').click(function(){
  var all = [];
  tabs.forEach(function(t){ t.pruneList().forEach(function(x){ all.push({t:t, rel:x.rel, snap:x.snap, sn:t.data().items[x.rel].snaps[x.snap]}); }); });
  if (!all.length) return;
  var held = all.filter(function(x){ return x.sn.holds; });
  all = all.filter(function(x){ return !x.sn.holds; });
  var bases = all.filter(function(x){ return x.sn.base; }), list = all.filter(function(x){ return !x.sn.base; });
  var name = function(x){ return esc(label(x.t, x.rel))+' @ '+esc(x.snap); };
  var plural = function(k){ return k + ' snapshot' + (k != 1 ? 's' : ''); };
  var text = list.length ? 'This permanently deletes:<br><br>'+names(list, name) : 'Nothing is deleted unless you tick the box below.';
  if (bases.length) text += '<br><br><b>Kept, replication base'+(bases.length > 1 ? 's' : '')+':</b><br>'+names(bases, function(x){
      return name(x)+' (shared with '+esc(x.sn.base.join(', '))+')'; })+
    '<br><br>'+baseWarn()+'<br>Do not delete one until you are sure.'+
    '<label class="sb-force"><input type="checkbox" id="sb-force"> Also delete replication bases</label>';
  if (list.length) text += remoteWarn(tabs.filter(function(t){ return list.some(function(x){ return x.t === t; }); }));
  if (held.length) text += '<br><br><b>Kept, held:</b><br>'+names(held, name);
  text += '<br><br><b>This cannot be undone.</b> The subvolumes and datasets themselves are kept.';
  swal({title:'Prune '+plural(list.length)+'?', type:'warning', html:true, showCancelButton:true, confirmButtonText:'Prune', closeOnConfirm:true, text:text}, function(ok){
    if (!ok) return;
    var go = $('#sb-force').prop('checked') ? all : list, jobs = [];
    tabs.forEach(function(t){
      var mine = go.filter(function(x){ return x.t === t; }).map(function(x){ return {rel:x.rel, snap:x.snap}; });
      if (mine.length) jobs.push({t:t, args:{cmd:'deletesnaps', list:JSON.stringify(mine)}});
    });
    if (jobs.length) run(jobs);
  });
  // The title follows the box.
  $(document).off('change.sbforce').on('change.sbforce', '#sb-force', function(){
    $('.sweet-alert h2').text('Prune '+plural(this.checked ? all.length : list.length)+'?');
  });
});
$('#sb-root .sb-folders').change(function(){ tabs.forEach(function(t){ t.load(); }); });
$('#sb-root .sb-nest').prop('checked', localStorage.getItem('sbNest') !== '0').change(function(){
  localStorage.setItem('sbNest', this.checked ? '1' : '0'); tabs.forEach(function(t){ t.load(); });
});
$('#sb-root .sb-destructive').change(function(){
  var on = this.checked;
  if (!on) { save(false); return; }
  this.checked = false;
  swal({title:'Turn on Destructive mode?', type:'warning', html:true, showCancelButton:true, confirmButtonText:'Turn on', closeOnConfirm:true,
    text:'Shows <b>Delete</b> and <b>Rollback</b>. A rollback replaces the current data with the snapshot\'s. zfs keeps the old data so you can revert, except on a pool\'s root, which also loses newer snapshots.'}, function(ok){ if (ok) save(true); });
  function save(v){
    $.post(url, {cmd:'destructive', on:v ? 1 : '', csrf_token:csrf_token}, function(r){
      if (r && r.error) { oops(r.error); return; }
      destr(!!r.destructive);
      tabs.forEach(function(t){ t.load(); });
    }, 'json');
  }
});
$('#sb-root .sb-snapshot').click(function(){
  var picked = tabs.filter(function(t){ return t.vols().length; });
  if (!picked.length) return;
  var rels = [], fss = [];
  picked.forEach(function(t){ fss.push(t.data().fs); t.vols().forEach(function(r){ rels.push(label(t, r)); }); });
  swal({title:'Snapshot '+rels.length+' item'+(rels.length > 1 ? 's' : '')+'?', html:true, showCancelButton:true, confirmButtonText:'Snapshot', closeOnConfirm:true,
    text:names(rels, esc)+'<br><br><b>Each snapshot is kept until you prune it.</b><br><br>'+snapForm(fss)}, function(ok){
    if (!ok) return;
    var o = snapVals();
    run(picked.map(function(t){ var r = t.vols(); t.opened(r);
      return {t:t, args:{cmd:'snapshots', rels:JSON.stringify(r), name:o.name, recursive:o.recursive, readonly:o.readonly}}; }));
  });
  snapFocus();
});
if (only.length) start(only);
else $.post(url, {cmd:'pools', csrf_token:csrf_token}, function(r){ start(r.pools || []); }, 'json');
})();
</script>
