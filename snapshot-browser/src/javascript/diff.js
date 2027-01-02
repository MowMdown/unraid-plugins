// The Diff tab: what changed between two snapshots of a subvolume or dataset,
// or since one, as a tree of files with Restore.
$(() => {
  const { esc, icon, option, count, poolName, baseName, parentOf, size, day, dayName, stamp, when } = sb;
  const { browseLink, error, ask, download, post } = sb;
  const CHANGES = { A: 'Added', M: 'Modified', D: 'Deleted', R: 'Renamed' };

  // What has snapshots, on every pool: "<pool>\n<rel>" => its item in the
  // pool's list.
  let items = {};
  // The comparison shown (actions/diff.php), with query {pool, rel, from, to};
  // to is '' for Live. Its changes: s which (see CHANGES), p path, o the old
  // path of a renamed one, t type, z size, m modified time.
  let result = null;
  let runs = 0;
  const open = new Set(); // expanded folders

  const itemKey = (pool, rel) => `${pool}\n${rel}`;
  const splitKey = (key) => [key.slice(0, key.indexOf('\n')), key.slice(key.indexOf('\n') + 1)];
  const current = () => items[$('#sbd-src').val()];

  // ---- Pickers ----

  // Each side is a day and one of its snapshots; To can be Live, which has none.
  // The days that have snapshots, newest first.
  const dayOf = (snap) => day(current().snaps[snap].taken);
  // The snapshots come oldest first.
  const snapNames = () => Object.keys(current()?.snaps || {});

  // Picks the snapshots from and to ('' for Live), or the usual ones: the first
  // of the day before the last, and the last one there is.
  function fillDays(from, to) {
    const names = snapNames();
    const days = [...new Set(names.map(dayOf))].reverse();
    const options = days.map((d) => option(d, dayName(d))).join('');
    const live = !!current()?.mnt;
    // One snapshot can only be compared with Live.
    const toLive = live && (to === '' || names.length < 2);
    $('#sbd-from')
      .html(options)
      .val(names.includes(from) ? dayOf(from) : days[1] || days[0]);
    $('#sbd-to')
      .html((live ? option('', 'Live') : '') + options)
      .val(toLive ? '' : names.includes(to) ? dayOf(to) : days[0]);
    fillSnaps('from', from);
    fillSnaps('to', to);
    $('#sbd-go').prop('disabled', names.length < 2 && !(names.length && live));
  }
  // The snapshots of the day picked on a side, newest first. Unless snap is one
  // of them, From starts at the first and To at the last, so all of the day.
  function fillSnaps(side, snap) {
    const d = $(`#sbd-${side}`).val();
    const names = d ? snapNames().filter((name) => dayOf(name) == d) : [];
    const time = (name) => stamp(current().snaps[name].taken).slice(-5);
    const options = names.map((name) => option(name, `${time(name)}  ${name}`)).reverse();
    $(`#sbd-${side}-snap`)
      .html(options.join(''))
      .val(names.includes(snap) ? snap : side == 'from' ? names[0] : names[names.length - 1])
      .toggle(names.length > 0);
  }
  const pickedSnap = (side) => ($(`#sbd-${side}`).val() === '' ? '' : $(`#sbd-${side}-snap`).val());

  // Lists every pool's snapshots, then picks and compares what query says, or
  // keeps what is picked.
  function load(query) {
    post({ cmd: 'pools' }, ({ pools }) => {
      const next = {};
      let left = pools.length;
      const add = (pool, list) =>
        Object.entries(list.items || {})
          .filter(([, item]) => Object.keys(item.snaps).length)
          .forEach(([rel, item]) => (next[itemKey(pool, rel)] = item));
      const always = () => {
        if (--left > 0) return;
        items = next;
        fillSources(query);
      };
      pools.forEach((pool) =>
        post({ cmd: 'list', pool }, (list) => add(pool, list), { quiet: true, failed: () => {}, always }),
      );
    });
  }
  function fillSources(query) {
    const $source = $('#sbd-src');
    const picked = query ? itemKey(query.pool, query.rel) : $source.val();
    const options = Object.keys(items)
      .sort((a, b) => a.localeCompare(b))
      .map((key) => {
        const [pool, rel] = splitKey(key);
        return option(key, [poolName(pool), rel].filter(Boolean).join('/'));
      });
    $source.html(options.join(''));
    if (items[picked]) $source.val(picked);
    if (query && items[picked]) {
      fillDays(query.from, query.to);
      compare(query.from, query.to);
    } else {
      // What is picked stays, where it is still there.
      const [from, to] = [pickedSnap('from'), pickedSnap('to')];
      if (picked && $source.val() == picked) fillDays(from, to);
      else fillDays();
    }
  }

  // Compares the snapshots picked, the older one first.
  function comparePicked() {
    let [from, to] = [pickedSnap('from'), pickedSnap('to')];
    if (from === to) {
      error('Pick two different snapshots');
      return;
    }
    const names = snapNames();
    if (to !== '' && names.indexOf(from) > names.indexOf(to)) {
      [from, to] = [to, from];
      fillDays(from, to);
    }
    compare(from, to);
  }
  function compare(from, to) {
    const [pool, rel] = splitKey($('#sbd-src').val());
    const query = { pool, rel, from, to };
    const run = ++runs;
    const $go = $('#sbd-go').prop('disabled', true).val('Comparing…');
    const show = (reply) => {
      if (run != runs) return;
      result = { ...reply, query };
      result.changes.forEach((change, i) => (change.index = i));
      open.clear();
      // A short list opens in full.
      if (reply.changes.length <= 100) reply.changes.forEach((change) => openParents(change.p));
      render();
    };
    const always = () => run == runs && $go.prop('disabled', false).val('Compare');
    post({ cmd: 'diff', ...query }, show, { always });
  }
  function openParents(path) {
    for (let p = parentOf(path); p; p = parentOf(p)) open.add(p);
  }

  // ---- The changes ----

  // The changes that pass the filters, as a tree: kids by name, inside how
  // many changes are under it, change its own.
  const newNode = () => ({ kids: new Map(), inside: 0 });
  function buildTree(changes) {
    const root = newNode();
    changes.forEach((change) => {
      let node = root;
      change.p.split('/').forEach((name) => {
        node.inside++;
        if (!node.kids.has(name)) node.kids.set(name, newNode());
        node = node.kids.get(name);
      });
      node.change = change;
    });
    return root;
  }
  function filtered() {
    const kinds = $('#sbd-filter .st:checked')
      .map((i, box) => box.value)
      .get();
    const find = $('#sbd-find').val().trim().toLowerCase();
    const matches = (change) => `${change.p}\n${change.o || ''}`.toLowerCase().includes(find);
    return result.changes.filter((change) => kinds.includes(change.s) && matches(change));
  }

  const isFolder = (node) => node.inside > 0 || node.change?.t == 'd';
  // Folders first, then by name.
  const byKind = ([a, x], [b, y]) => isFolder(y) - isFolder(x) || a.localeCompare(b);
  // The rows under a node, and those under its expanded folders.
  const rowsUnder = (node, path, depth) =>
    [...node.kids]
      .sort(byKind)
      .flatMap(([name, kid]) => [
        row(name, kid, path + name, depth),
        ...(open.has(path + name) ? rowsUnder(kid, `${path}${name}/`, depth + 1) : []),
      ]);

  function row(name, node, path, depth) {
    const { change, inside } = node;
    const folder = isFolder(node);
    const caret = icon(`${open.has(path) ? 'minus' : 'plus'}-square-o`, inside ? '' : 'style="visibility:hidden"');
    const was = change?.o ? ` <span class="old">← ${esc(change.o)}</span>` : '';
    const what = [
      change ? `<span class="${change.s}">${CHANGES[change.s]}</span>` : '',
      inside ? count(inside, 'change') : '',
    ];
    // A deleted one is still in the older snapshot.
    const side = change?.s == 'D' ? result.a : result.b;
    const actions = [browseLink(`${side}/${folder ? path : parentOf(path)}`)];
    if (change && versionsOf(change).length) {
      const button = (does, glyph, title) =>
        `<a class="${does}" data-i="${change.index}" title="${title}">${icon(glyph)}</a>`;
      if (change.t == 'f') actions.push(button('save', 'download', 'Download'));
      actions.push(button('res', 'undo', 'Restore'));
    }
    return `<tr><td class="nm${inside ? ' dir' : ''}" data-path="${esc(path)}" style="padding-left:${12 + depth * 22}px">
      ${caret} ${icon(folder ? 'folder-o' : 'file-o')} ${esc(name)}${was}</td>
      <td>${what.filter(Boolean).join(', ')}</td><td>${size(change?.z)}</td><td>${when(change?.m)}</td>
      <td class="act">${actions.join('')}</td></tr>`;
  }

  function render() {
    if (!result) return;
    const { total, changes, query } = result;
    const shown = filtered();
    const cut = total > changes.length ? ` (only the first ${changes.length} are listed)` : '';
    const none = total ? 'Nothing matches the filter.' : 'No changes.';
    $('#sbd-filter').show();
    $('#sbd-sum').text(`${shown.length} of ${total} changes${cut}, ${query.from} → ${query.to || 'Live'}`);
    $('#sbd-body').html(rowsUnder(buildTree(shown), '', 0).join('') || `<tr><td colspan="5">${none}</td></tr>`);
  }

  // ---- Download and Restore ----

  // The snapshots compared that have an entry, with its live path: restoring
  // needs one, and live data to put it in.
  function versionsOf(change) {
    const { query, live } = result;
    const versions = [];
    if (!live) return versions;
    if (query.to !== '' && change.s != 'D') versions.push({ snap: query.to, path: `${live}/${change.p}` });
    if (change.s != 'A') versions.push({ snap: query.from, path: `${live}/${change.o || change.p}` });
    return versions;
  }
  const versionSelect = (versions) =>
    `Version: <select id="sbd-ver">${versions.map((v, i) => option(i, v.snap)).join('')}</select>`;

  function save(change) {
    const { pool, rel } = result.query;
    const versions = versionsOf(change);
    const get = ({ path, snap }) => download(pool, path, rel, snap);
    if (versions.length == 1) {
      get(versions[0]);
      return;
    }
    const title = `Download ${esc(baseName(change.p))}?`;
    ask({ title, type: 'info', confirmButtonText: 'Download', text: versionSelect(versions) }, () =>
      get(versions[$('#sbd-ver').val()]),
    );
  }

  // As the file browser does it: a copy next to it, or in its place.
  function restore(change) {
    const { pool, rel } = result.query;
    const versions = versionsOf(change);
    const text = `${versionSelect(versions)}<br>
      Action: <select id="sbd-mode">${option('copy', 'Restore a copy next to it')}
      ${option('replace', 'Replace what is there now')}</select>
      <div class="sb-snapopts" id="sbd-snapfirst" style="display:none">
      <label><input type="checkbox" id="sbd-first" checked> Take a snapshot first</label></div>`;
    const title = `Restore ${esc(baseName(change.p))}?`;
    ask({ title, type: 'warning', confirmButtonText: 'Restore', text }, () => {
      const { snap, path } = versions[$('#sbd-ver').val()];
      const mode = $('#sbd-mode').val();
      const first = mode == 'replace' && $('#sbd-first').prop('checked') ? 1 : '';
      post({ cmd: 'restore', pool, path, rel, snap, mode, first }, (reply) =>
        openPlugin(reply.task, `Restore ${baseName(path)} from ${snap}`, '', 'sbDiffDone'),
      );
    });
    $('#sbd-mode').on('change', (e) => $('#sbd-snapfirst').toggle(e.target.value == 'replace'));
  }
  // Unraid's task window calls this: Live has changed after a restore.
  window.sbDiffDone = () => {
    if (result?.query.to === '') load(result.query);
  };

  // ---- Events ----

  $('#sbd-src').change(() => fillDays());
  $('#sbd-from').change(() => fillSnaps('from'));
  $('#sbd-to').change(() => fillSnaps('to'));
  $('#sbd-go').click(comparePicked);
  $('#sbd-filter .st').change(render);
  $('#sbd-find').on('input', render);
  $('#sbd-body').on('click', 'a.save', (e) => save(result.changes[e.currentTarget.dataset.i]));
  $('#sbd-body').on('click', 'a.res', (e) => restore(result.changes[e.currentTarget.dataset.i]));
  $('#sbd-body').on('click', 'td.dir', (e) => {
    const { path } = e.currentTarget.dataset;
    if (!open.delete(path)) open.add(path);
    render();
  });

  // Listed again each time the tab is opened, for snapshots taken since.
  // Unraid 7.2 has a button per tab, older ones a radio.
  const panel = $('#sbd').closest('[id$="-panel"]').attr('id');
  const $tab = panel ? $(`#${panel.replace(/-panel$/, '')}`) : $('#sbd').closest('.tab').children('input');
  $tab.on('click', () => load());
  load();
});
