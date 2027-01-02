// The Diff tab: what changed between two snapshots of a subvolume or dataset,
// or since one, as a tree of files with Restore.
$(() => {
  const {
    escapeHtml,
    makeIcon,
    makeOption,
    formatCount,
    poolName,
    baseName,
    parentPath,
    formatSize,
    formatDay,
    formatDayName,
    formatStamp,
    formatTime,
  } = sb;
  const { browseLink, showError, askUser, downloadFile, postCommand } = sb;
  const CHANGES = { A: 'Added', M: 'Modified', D: 'Deleted', R: 'Renamed' };

  // What has snapshots, on every pool: "<pool>\n<path>" => its item in the pool's list.
  let items = {};
  // The comparison shown (diffSnapshots in files.go), with query {pool, rel, from, to}, to '' for Live. Its changes: s which
  // (see CHANGES), p path, o old path, t type, z size, m modified time.
  let result = null;
  let runCount = 0;
  const openFolders = new Set(); // expanded folders

  const makeItemKey = (pool, relPath) => `${pool}\n${relPath}`;
  const splitKey = (key) => [key.slice(0, key.indexOf('\n')), key.slice(key.indexOf('\n') + 1)];
  const currentItem = () => items[$('#sbd-src').val()];

  // ---- Pickers ----

  // Each side is a day and one of its snapshots; To can be Live, which has none.
  // The days that have snapshots, newest first.
  const snapshotDay = (snapshotName) => formatDay(currentItem().snaps[snapshotName].taken);
  // The snapshots come oldest first.
  const listSnapshotNames = () => Object.keys(currentItem()?.snaps || {});

  // Picks the snapshots from and to ('' for Live), or the usual ones: the first
  // of the day before the last, and the last one there is.
  function fillDays(fromName, toName) {
    const snapshotNames = listSnapshotNames();
    const days = [...new Set(snapshotNames.map(snapshotDay))].reverse();
    const options = days.map((dayText) => makeOption(dayText, formatDayName(dayText))).join('');
    const hasLive = !!currentItem()?.mnt;
    // One snapshot can only be compared with Live.
    const isToLive = hasLive && (toName === '' || snapshotNames.length < 2);
    $('#sbd-from')
      .html(options)
      .val(snapshotNames.includes(fromName) ? snapshotDay(fromName) : days[1] || days[0]);
    $('#sbd-to')
      .html((hasLive ? makeOption('', 'Live') : '') + options)
      .val(isToLive ? '' : snapshotNames.includes(toName) ? snapshotDay(toName) : days[0]);
    fillSnapshots('from', fromName);
    fillSnapshots('to', toName);
    $('#sbd-go').prop('disabled', snapshotNames.length < 2 && !(snapshotNames.length && hasLive));
  }
  // The snapshots of the day picked on a side, newest first. Unless snapshotName is one of them, From starts at
  // the first and To at the last, so all of the day.
  function fillSnapshots(side, snapshotName) {
    const pickedDay = $(`#sbd-${side}`).val();
    const snapshotNames = pickedDay ? listSnapshotNames().filter((name) => snapshotDay(name) == pickedDay) : [];
    const snapshotTime = (name) => formatStamp(currentItem().snaps[name].taken).slice(-5);
    const options = snapshotNames.map((name) => makeOption(name, `${snapshotTime(name)}  ${name}`)).reverse();
    $(`#sbd-${side}-snap`)
      .html(options.join(''))
      .val(
        snapshotNames.includes(snapshotName) ? snapshotName : side == 'from' ? snapshotNames[0] : snapshotNames[snapshotNames.length - 1],
      )
      .toggle(snapshotNames.length > 0);
  }
  const pickedSnapshotName = (side) => ($(`#sbd-${side}`).val() === '' ? '' : $(`#sbd-${side}-snap`).val());

  // Lists every pool's snapshots, then picks and compares what query says, or
  // keeps what is picked.
  function load(query) {
    postCommand({ cmd: 'pools' }, ({ pools }) => {
      const newItems = {};
      let waitingCount = pools.length;
      const addPool = (pool, reply) =>
        Object.entries(reply.items || {})
          .filter(([, item]) => Object.keys(item.snaps).length)
          .forEach(([relPath, item]) => (newItems[makeItemKey(pool, relPath)] = item));
      const always = () => {
        if (--waitingCount > 0) return;
        items = newItems;
        fillSources(query);
      };
      pools.forEach((pool) =>
        postCommand({ cmd: 'list', pool }, (reply) => addPool(pool, reply), { quiet: true, failed: () => {}, always }),
      );
    });
  }
  function fillSources(query) {
    const $source = $('#sbd-src');
    const sourceKey = query ? makeItemKey(query.pool, query.rel) : $source.val();
    const options = Object.keys(items)
      .sort((a, b) => a.localeCompare(b))
      .map((key) => {
        const [pool, relPath] = splitKey(key);
        return makeOption(key, [poolName(pool), relPath].filter(Boolean).join('/'));
      });
    $source.html(options.join(''));
    if (items[sourceKey]) $source.val(sourceKey);
    if (query && items[sourceKey]) {
      fillDays(query.from, query.to);
      compare(query.from, query.to);
    } else {
      // What is picked stays, where it is still there.
      const [fromName, toName] = [pickedSnapshotName('from'), pickedSnapshotName('to')];
      if (sourceKey && $source.val() == sourceKey) fillDays(fromName, toName);
      else fillDays();
    }
  }

  // Compares the snapshots picked, the older one first.
  function comparePicked() {
    let [fromName, toName] = [pickedSnapshotName('from'), pickedSnapshotName('to')];
    if (fromName === toName) {
      showError('Pick two different snapshots');
      return;
    }
    const snapshotNames = listSnapshotNames();
    if (toName !== '' && snapshotNames.indexOf(fromName) > snapshotNames.indexOf(toName)) {
      [fromName, toName] = [toName, fromName];
      fillDays(fromName, toName);
    }
    compare(fromName, toName);
  }
  function compare(fromName, toName) {
    const [pool, relPath] = splitKey($('#sbd-src').val());
    const query = { pool, rel: relPath, from: fromName, to: toName };
    const runId = ++runCount;
    const $go = $('#sbd-go').prop('disabled', true).val('Comparing…');
    const showResult = (reply) => {
      if (runId != runCount) return;
      result = { ...reply, query };
      result.changes.forEach((change, i) => (change.index = i));
      openFolders.clear();
      // A short list opens in full.
      if (reply.changes.length <= 100) reply.changes.forEach((change) => openParents(change.p));
      drawChanges();
    };
    const always = () => runId == runCount && $go.prop('disabled', false).val('Compare');
    postCommand({ cmd: 'diff', ...query }, showResult, { always });
  }
  function openParents(path) {
    for (let parent = parentPath(path); parent; parent = parentPath(parent)) openFolders.add(parent);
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
  function filterChanges() {
    const kinds = $('#sbd-filter .st:checked')
      .map((i, box) => box.value)
      .get();
    const searchText = $('#sbd-find').val().trim().toLowerCase();
    const isMatch = (change) => `${change.p}\n${change.o || ''}`.toLowerCase().includes(searchText);
    return result.changes.filter((change) => kinds.includes(change.s) && isMatch(change));
  }

  const isFolder = (node) => node.inside > 0 || node.change?.t == 'd';
  // Folders first, then by name.
  const byKind = ([a, nodeA], [b, nodeB]) => isFolder(nodeB) - isFolder(nodeA) || a.localeCompare(b);
  // The rows under a node, and those under its expanded folders.
  const listRows = (node, path, depth) =>
    [...node.kids]
      .sort(byKind)
      .flatMap(([name, child]) => [
        changeRow(name, child, path + name, depth),
        ...(openFolders.has(path + name) ? listRows(child, `${path}${name}/`, depth + 1) : []),
      ]);

  function changeRow(name, node, path, depth) {
    const { change, inside: insideCount } = node;
    const isFolderRow = isFolder(node);
    const caret = makeIcon(`${openFolders.has(path) ? 'minus' : 'plus'}-square-o`, insideCount ? '' : 'style="visibility:hidden"');
    const oldNameHtml = change?.o ? ` <span class="old">← ${escapeHtml(change.o)}</span>` : '';
    const changeTexts = [
      change ? `<span class="${change.s}">${CHANGES[change.s]}</span>` : '',
      insideCount ? formatCount(insideCount, 'change') : '',
    ];
    // A deleted one is still in the older snapshot.
    const snapshotPath = change?.s == 'D' ? result.a : result.b;
    const actions = [browseLink(`${snapshotPath}/${isFolderRow ? path : parentPath(path)}`)];
    if (change && listVersions(change).length) {
      const makeButton = (className, iconName, title) =>
        `<a class="${className}" data-i="${change.index}" title="${title}">${makeIcon(iconName)}</a>`;
      if (change.t == 'f') actions.push(makeButton('save', 'download', 'Download'));
      actions.push(makeButton('res', 'undo', 'Restore'));
    }
    return `<tr><td class="nm${insideCount ? ' dir' : ''}" data-path="${escapeHtml(path)}" style="padding-left:${12 + depth * 22}px">
      ${caret} ${makeIcon(isFolderRow ? 'folder-o' : 'file-o')} ${escapeHtml(name)}${oldNameHtml}</td>
      <td>${changeTexts.filter(Boolean).join(', ')}</td><td>${formatSize(change?.z)}</td><td>${formatTime(change?.m)}</td>
      <td class="act">${actions.join('')}</td></tr>`;
  }

  function drawChanges() {
    if (!result) return;
    const { total, changes, query } = result;
    const shownChanges = filterChanges();
    const cutText = total > changes.length ? ` (only the first ${changes.length} are listed)` : '';
    const emptyText = total ? 'Nothing matches the filter.' : 'No changes.';
    $('#sbd-filter').show();
    $('#sbd-sum').text(`${shownChanges.length} of ${total} changes${cutText}, ${query.from} → ${query.to || 'Live'}`);
    $('#sbd-body').html(listRows(buildTree(shownChanges), '', 0).join('') || `<tr><td colspan="5">${emptyText}</td></tr>`);
  }

  // ---- Download and Restore ----

  // The snapshots compared that have an entry, with its live path: restoring
  // needs one, and live data to put it in.
  function listVersions(change) {
    const { query, live: livePath } = result;
    const versions = [];
    if (!livePath) return versions;
    if (query.to !== '' && change.s != 'D') versions.push({ snap: query.to, path: `${livePath}/${change.p}` });
    if (change.s != 'A') versions.push({ snap: query.from, path: `${livePath}/${change.o || change.p}` });
    return versions;
  }
  const versionSelect = (versions) =>
    `Version: <select id="sbd-ver">${versions.map((version, i) => makeOption(i, version.snap)).join('')}</select>`;

  function downloadChange(change) {
    const { pool, rel: relPath } = result.query;
    const versions = listVersions(change);
    const downloadVersion = ({ path, snap: snapshotName }) => downloadFile(pool, path, relPath, snapshotName);
    if (versions.length == 1) {
      downloadVersion(versions[0]);
      return;
    }
    const title = `Download ${escapeHtml(baseName(change.p))}?`;
    askUser({ title, type: 'info', confirmButtonText: 'Download', text: versionSelect(versions) }, () =>
      downloadVersion(versions[$('#sbd-ver').val()]),
    );
  }

  // As the file browser does it: a copy next to it, or in its place.
  function restoreChange(change) {
    const { pool, rel: relPath } = result.query;
    const versions = listVersions(change);
    const text = `${versionSelect(versions)}<br>
      Action: <select id="sbd-mode">${makeOption('copy', 'Restore a copy next to it')}
      ${makeOption('replace', 'Replace what is there now')}</select>
      <div class="sb-snapopts" id="sbd-snapfirst" style="display:none">
      <label><input type="checkbox" id="sbd-first" checked> Take a snapshot first</label></div>`;
    const title = `Restore ${escapeHtml(baseName(change.p))}?`;
    askUser({ title, type: 'warning', confirmButtonText: 'Restore', text }, () => {
      const { snap: snapshotName, path } = versions[$('#sbd-ver').val()];
      const mode = $('#sbd-mode').val();
      const isSnapshotFirst = mode == 'replace' && $('#sbd-first').prop('checked') ? 1 : '';
      postCommand({ cmd: 'restore', pool, path, rel: relPath, snap: snapshotName, mode, first: isSnapshotFirst }, (reply) =>
        openPlugin(reply.task, `Restore ${baseName(path)} from ${snapshotName}`, '', 'sbDiffDone'),
      );
    });
    $('#sbd-mode').on('change', (event) => $('#sbd-snapfirst').toggle(event.target.value == 'replace'));
  }
  // Unraid's task window calls this: Live has changed after a restore.
  window.sbDiffDone = () => {
    if (result?.query.to === '') load(result.query);
  };

  // ---- Events ----

  $('#sbd-src').change(() => fillDays());
  $('#sbd-from').change(() => fillSnapshots('from'));
  $('#sbd-to').change(() => fillSnapshots('to'));
  $('#sbd-go').click(comparePicked);
  $('#sbd-filter .st').change(drawChanges);
  $('#sbd-find').on('input', drawChanges);
  $('#sbd-body').on('click', 'a.save', (event) => downloadChange(result.changes[event.currentTarget.dataset.i]));
  $('#sbd-body').on('click', 'a.res', (event) => restoreChange(result.changes[event.currentTarget.dataset.i]));
  $('#sbd-body').on('click', 'td.dir', (event) => {
    const { path } = event.currentTarget.dataset;
    if (!openFolders.delete(path)) openFolders.add(path);
    drawChanges();
  });

  // Listed again each time the tab is opened, for snapshots taken since.
  // Unraid 7.2 has a button per tab, older ones a radio.
  const panel = $('#sbd').closest('[id$="-panel"]').attr('id');
  const $tab = panel ? $(`#${panel.replace(/-panel$/, '')}`) : $('#sbd').closest('.tab').children('input');
  $tab.on('click', () => load());
  load();
});
