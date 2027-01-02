// Earlier versions of files in the file browser: the Restore popup, the History rows and the gray rows of
// deleted files. browser is what browse.js shares.
window.sbFileHistory = (browser) => {
  const { escapeHtml, makeIcon, makeOption, poolName, baseName, parentPath, formatSize, formatDay, formatStamp, formatTime } = sb;
  const { browseUrl, browseLink, openLater, askUser, downloadFile, listSourcePools } = sb;
  const FOLDER = '&lt;folder&gt;';
  const LATE_NOTE = 'Looking up its older names took too long: versions from before a rename may be missing.';

  const rowsFor = (path) => $('tr[data-for]').filter((i, tr) => tr.dataset.for == path);
  const versionLink = (action, iconName, title, style = '') =>
    `<a class="sb-vact" data-a="${action}" title="${title}"${style && ` style="${style}"`}>${makeIcon(iconName)}</a>`;
  const DOWNLOAD = versionLink('download', 'download', 'Download');
  const COPY = versionLink('copy', 'history', 'Restore a copy next to it');
  const REPLACE = versionLink('replace', 'exchange', 'Replace current', 'color:#d44');
  const BACK = versionLink('back', 'undo', 'Restore');

  // A snapshot's name, after the dataset or subvolume it is of when the list has snapshots of more than the
  // file's own.
  const snapshotLabel = ({ of: itemName, snap }, name = snap) => escapeHtml(`${itemName && `${itemName}: `}${name}`);

  // ---- Restore popup: every version, one row per snapshot ----

  function showVersions(path) {
    browser.post({ cmd: 'versions', path }, (reply) => {
      const isDeleted = !reply.current;
      const rows = reply.versions.map((version) => popupRow(path, version, isDeleted));
      const headings = ['Snapshot', 'Pool', 'Created', 'Size', 'Modified', 'Actions'].map((heading) => `<td>${heading}</td>`);
      const table = `<div class="sb-scroll"><table class="sb-vtable"><thead><tr>${headings.join('')}</tr></thead>
        <tbody>${rows.join('')}</tbody></table></div>`;
      const text = [
        escapeHtml(isDeleted ? 'Deleted. In history:' : `Now: ${describeFile(reply.current)}`),
        reply.versions.length > 1 ? filterRow(reply.versions) : '',
        rows.length ? table : '<p>Not in any snapshot.</p>',
        reply.late ? `<p>${LATE_NOTE}</p>` : '',
      ];
      swal({
        title: escapeHtml(baseName(path)),
        text: text.join(''),
        html: true,
        confirmButtonText: 'Close',
        customClass: 'sb-wide',
      });
      $('#sb-vsrc,#sb-vday').on('change', () => {
        const [pool, pickedDay] = [$('#sb-vsrc').val(), $('#sb-vday').val()];
        $('table.sb-vtable tbody tr').each((i, tr) => {
          $(tr).toggle((!pool || tr.dataset.pool == pool) && (!pickedDay || tr.dataset.day == pickedDay));
        });
      });
    });
  }
  const describeFile = (file) => `${file.size === null ? '' : `${formatSize(file.size)}, `}modified ${formatTime(file.mtime)}`;
  const versionData = (path, version) =>
    `data-path="${escapeHtml(path)}" data-type="${escapeHtml(version.type)}" data-rel="${escapeHtml(version.rel)}"
      data-snap="${escapeHtml(version.snap)}" data-name="${snapshotLabel(version, version.name)}" data-was="${escapeHtml(version.was)}"`;
  // What a version was called before: its old name or, when it only moved, the
  // folder it was in. Hovering shows the whole path.
  function describeOldName(path, oldPath) {
    const isRenamed = baseName(oldPath) != baseName(path);
    const name = baseName(isRenamed ? oldPath : parentPath(oldPath));
    return { renamed: isRenamed, name: `<span title="${escapeHtml(oldPath)}">${escapeHtml(name)}</span>` };
  }
  function popupRow(path, version, isDeleted) {
    const isFolder = version.type == 'd';
    const actions = [
      browseLink(isFolder ? version.path : parentPath(version.path)),
      version.type == 'f' ? DOWNLOAD : '',
      isDeleted ? BACK : COPY,
      isDeleted || (version.same && version.type != 'f') ? '' : REPLACE,
    ];
    const oldName = version.was && describeOldName(path, version.was);
    const oldNameHtml = oldName && `<br><small>${oldName.renamed ? 'as' : 'in'} ${oldName.name}</small>`;
    return `<tr ${versionData(path, version)} data-pool="${escapeHtml(version.pool)}" data-day="${formatDay(version.created)}">
      <td>${makeIcon('camera')} ${snapshotLabel(version, version.name)}${oldNameHtml}</td><td>${escapeHtml(version.pool)}</td><td>${formatStamp(version.created)}</td>
      <td>${isFolder ? FOLDER : formatSize(version.size)}</td>
      <td>${formatStamp(version.mtime)}${version.same ? ` ${makeIcon('check', 'title="Same as now"')}` : ''}</td>
      <td class="sb-acts">${actions.join('')}</td></tr>`;
  }
  // Source and Date narrow the rows down, as in the snapshot picker.
  function filterRow(versions) {
    const pools = listSourcePools(versions, browser.info.pool).map((pool) => makeOption(pool, poolName(pool)));
    const days = [...new Set(versions.map((version) => formatDay(version.created)))].map((dayText) => makeOption(dayText, dayText));
    const filterLine = (label, selectId, options) =>
      `<div><span>${label}:</span><select id="${selectId}">${makeOption('', 'All')}${options.join('')}</select></div>`;
    return `<div class="sb-vfilt">${filterLine('Source', 'sb-vsrc', pools)}${filterLine('Date', 'sb-vday', days)}</div>`;
  }

  // ---- What the icons of a version do ----

  // How a copy next to it is named, as restoredCopyPath in common.go: a folder at the top of the pool gets
  // .<name>, so it is no share.
  function copyName(path, type) {
    const name = baseName(path);
    if (type == 'd') return parentPath(path) == `/mnt/${browser.info.pool}` ? `.${name}` : `${name}.restore`;
    const dotIndex = name.lastIndexOf('.');
    return dotIndex > 0 ? `${name.slice(0, dotIndex)}.restore${name.slice(dotIndex)}` : `${name}.restore`;
  }
  // action: copy next to it, replace what is there now, or back when it was deleted, so there is nothing to
  // replace.
  function restore(action, { path, type, rel: relPath, snap: snapshotName, name, was: oldPath }) {
    const fileHtml = `<b>${escapeHtml(baseName(path))}</b>`;
    const oldName = oldPath && describeOldName(path, oldPath);
    const fromText = `<b>${escapeHtml(name)}</b>${oldName && `, where it is ${oldName.renamed ? '' : 'in '}<b>${oldName.name}</b>`}`;
    const popup = {
      copy: {
        title: 'Restore a copy?',
        type: 'info',
        text: `Copies it next to the original as <b>${escapeHtml(copyName(path, type))}</b>.`,
      },
      back: { title: 'Restore?', type: 'info', text: `Puts ${fileHtml} back as it was in ${fromText}.` },
      replace: {
        title: 'Replace current?',
        type: 'warning',
        confirmButtonText: 'Replace',
        text: `Puts ${fileHtml} back as it was in ${fromText}, replacing what is there now.
          <div class="sb-snapopts"><label><input type="checkbox" id="sb-first" checked> Take a snapshot first</label></div>`,
      },
    }[action];
    askUser({ confirmButtonText: 'Restore', ...popup }, () => {
      const isSnapshotFirst = action == 'replace' && $('#sb-first').prop('checked') ? 1 : '';
      const mode = action == 'copy' ? 'copy' : 'replace';
      // The server checks it, then the work runs as an Unraid task.
      browser.post({ cmd: 'restore', path, rel: relPath, snap: snapshotName, was: oldPath, mode, first: isSnapshotFirst }, (reply) =>
        browser.runTask(reply.task, `Restore ${baseName(path)} from ${name}`),
      );
    });
  }
  $(document).on('click', '.sb-vact', (event) => {
    const action = event.currentTarget.dataset.a;
    const version = $(event.currentTarget).closest('tr')[0].dataset;
    if (action == 'download') downloadFile(browser.info.pool, version.path, version.rel, version.snap, version.was);
    else openLater(() => restore(action, version));
  });

  // ---- History rows: a file's versions right under it ----

  const shownVersions = {}; // path => its versions reply, null while it is fetched

  // The line for a rename: the old name -> the new one or, when it only moved, the folder it was in.
  function describeRename(oldPath, newPath) {
    const oldName = describeOldName(newPath, oldPath);
    return oldName.renamed ? `renamed: ${oldName.name} -&gt; ${describeOldName(oldPath, newPath).name}` : `moved from: ${oldName.name}`;
  }

  // One row per version that differs from the file now, newest first, told apart by type, size and modified
  // time. Under its name are the renames that led to it; those since the newest version have a row above.
  function historyRows(path, { versions, late: isLate }) {
    const attrs = `class="sb-hist" data-for="${escapeHtml(path)}"`;
    const noteRow = (text) => `<tr ${attrs}><td></td><td></td>
      <td class="sb-under">${text}</td><td colspan="6"></td></tr>`;
    const versionName = (version) => {
      const oldName = version.was && describeOldName(path, version.was);
      if (oldName && !oldName.renamed)
        return `${escapeHtml(baseName(path))} <small>(${snapshotLabel(version)}, in ${oldName.name})</small>`;
      return `${oldName ? oldName.name : escapeHtml(baseName(path))} <small>(${snapshotLabel(version)})</small>`;
    };
    const versionRow = ({ v: version, lines }) => `<tr ${attrs} ${versionData(path, version)}
      title="Version in snapshot ${snapshotLabel(version)}"><td></td><td>${makeIcon('camera')}</td>
      <td class="sb-under">${[versionName(version), ...lines].join('<br>')}</td><td></td><td></td>
      <td>${formatSize(version.size)}</td><td>${formatStamp(version.mtime)}</td><td></td>
      <td class="sb-hact">${DOWNLOAD} ${COPY} ${REPLACE}</td></tr>`;
    const seenVersions = new Set();
    const newestRenames = [];
    const rows = [];
    versions.forEach((version) => {
      if (version.next) (rows.at(-1)?.lines ?? newestRenames).push(describeRename(version.was || path, version.next));
      const versionKey = `${version.type} ${version.size} ${version.mtime}`;
      if (version.same || seenVersions.has(versionKey)) return;
      seenVersions.add(versionKey);
      rows.push({ v: version, lines: [] });
    });
    if (!newestRenames.length && !rows.length)
      newestRenames.push(versions.length ? 'no changes: the same in every snapshot that has it' : 'not in any snapshot');
    return [
      newestRenames.length ? noteRow(newestRenames.join('<br>')) : '',
      ...rows.map(versionRow),
      isLate ? noteRow(LATE_NOTE) : '',
    ].join('');
  }
  function fetchShown(path) {
    // here: only this pool's snapshots. Restore offers copies on other pools too.
    browser.post({ cmd: 'versions', path, here: 1 }, (reply) => {
      if (!(path in shownVersions)) return;
      shownVersions[path] = reply;
      rowsFor(path).remove();
      drawShown();
    });
  }
  function drawShown() {
    Object.entries(shownVersions).forEach(([path, reply]) => {
      if (reply && !rowsFor(path).length) browser.fileRow(path).after(historyRows(path, reply));
    });
  }
  function toggle(path) {
    if (path in shownVersions) {
      delete shownVersions[path];
      rowsFor(path).remove();
      return;
    }
    shownVersions[path] = null;
    fetchShown(path);
  }

  // ---- Deleted entries: gray rows, with Restore before the name ----

  let deletedFiles = null; // the history reply, {entries, gone}
  let deletedRows = null;

  function deletedRow(entry) {
    const isFolder = entry.type == 'd';
    // A deleted folder opens its copy in the snapshot: the live path is gone,
    // and Unraid's file browser can't open a missing folder.
    const name = isFolder
      ? `<a href="${browseUrl(entry.path)}" title="Browse it in snapshot ${snapshotLabel(entry)}">${escapeHtml(entry.name)}</a>`
      : escapeHtml(entry.name);
    return $(`<tr class="sb-hist sb-gone" title="Deleted; in history (snapshot ${snapshotLabel(entry)})"><td></td>
      <td>${makeIcon(isFolder ? 'folder-o' : 'file-o')}</td><td class="sb-hname">
      <a class="sb-hist-restore" data-path="${escapeHtml(`${browser.here}/${entry.name}`)}" title="Restore">${makeIcon('undo')}</a>
      <span>${name} <small>(${snapshotLabel(entry)})</small></span></td><td></td><td></td>
      <td>${isFolder ? FOLDER : formatSize(entry.size)}</td><td>${formatStamp(entry.mtime)}</td><td></td><td></td></tr>`).attr({
      'data-name': entry.name,
      'data-dir': isFolder ? '1' : '0',
    });
  }
  function drawDeleted() {
    const $table = $('table.indexer');
    if (!deletedFiles?.entries.length || !$table.find('thead').length || $table.find('tbody.sb-hist').length) return;
    deletedRows ??= deletedFiles.entries.map(deletedRow);
    const $list = $table.find('tbody').not('.sb-hist,.tablesorter-infoOnly').first();
    if (!deletedFiles.gone && $list.find('tr').length) {
      deletedRows.forEach(($row) => placeRow($list, $row));
      return;
    }
    const $ownBody = $('<tbody class="sb-hist tablesorter-infoOnly">').append(deletedRows);
    if (deletedFiles.gone) {
      // A folder that only exists in history: drop Unraid's "Invalid path"
      // row, add a parent link.
      $table.find('tbody').not('.sb-hist').remove();
      $ownBody.prepend(`<tr><td></td><td>${makeIcon('folder-open-o')}</td><td>
        <a href="${browseUrl(parentPath(browser.here))}">Parent Directory</a>
        <small>(this folder is only in history)</small></td><td colspan="6"></td></tr>`);
    }
    const $foot = $table.find('tfoot');
    if ($foot.length) $foot.before($ownBody);
    else $table.append($ownBody);
  }
  $(document).on('click', '.sb-hist-restore', (event) => showVersions(event.currentTarget.dataset.path));

  // Show deleted, kept in this browser: off unless turned on, and nothing is looked up then. A folder that is
  // gone itself always lists what it had.
  const isShowingDeleted = () => localStorage.getItem('sbDeleted') === '1';
  function drawDeletedToggle() {
    if (browser.isGone || $('.sb-showdel').length) return;
    const title = 'Lists deleted files and folders that are still in a snapshot, to restore';
    $(`<div class="sb-showdel"><label title="${title}"><input type="checkbox"> Show deleted</label></div>`)
      .insertBefore($('.title .left').first().closest('.title'))
      .find('input')
      .prop('checked', isShowingDeleted())
      .change((event) => {
        localStorage.setItem('sbDeleted', event.target.checked ? '1' : '0');
        fetchDeleted();
      });
  }
  function fetchDeleted() {
    const showDeleted = (reply) => {
      deletedFiles = reply?.gone || isShowingDeleted() ? reply : null;
      deletedRows = null;
      $('tbody.sb-hist,tr.sb-gone').remove();
      browser.redraw();
    };
    if (browser.isGone || isShowingDeleted()) browser.post({ cmd: 'history', path: browser.here }, showDeleted);
    else showDeleted(null);
  }

  // Fetches history (again), dropping our rows: the redraw puts them back.
  // Open History rows too, as the file may be another version now.
  function refresh() {
    const hasHistory = browser.info.snapped.some((mountPath) => `${browser.here}/`.startsWith(`${mountPath}/`));
    if (!hasHistory) return;
    drawDeletedToggle();
    fetchDeleted();
    Object.keys(shownVersions).forEach(fetchShown);
  }

  // Puts a row we add in name order: a folder among the folders, a file among the files. Runs on every redraw,
  // as sorting the list moves rows around.
  function placeRow($list, $row) {
    const { name, dir: folderFlag } = $row[0].dataset;
    const isBefore = (row) => {
      if (row.dir != folderFlag) return row.dir == '1';
      return row.name.localeCompare(name, undefined, { sensitivity: 'base', numeric: true }) < 0;
    };
    const rows = $list.children('tr').not($row).not('[data-for]').get();
    let $previousRow = $(rows.filter((tr) => rowName(tr) && isBefore(rowName(tr))).pop() || []);
    // After a file's History rows too.
    while ($previousRow.next().is('[data-for]')) $previousRow = $previousRow.next();
    // Moved only when it is not there yet: each move would redraw again.
    if ($previousRow.length) {
      if ($row.prev()[0] !== $previousRow[0]) $previousRow.after($row);
    } else if ($list.children()[0] !== $row[0]) $list.prepend($row);
  }
  // The name of a row, ours or Unraid's, and whether it is a folder ('1').
  function rowName(tr) {
    if (tr.dataset.name !== undefined) return { name: tr.dataset.name, dir: tr.dataset.dir };
    const [folderLink] = $(tr).find('a[id^="name_"]');
    if (folderLink) return { name: folderLink.textContent.trim(), dir: '1' };
    const [fileCell] = $(tr).find('td[id^="name_"]');
    return fileCell && { name: fileCell.textContent.trim(), dir: '0' };
  }

  return {
    showVersions,
    toggle,
    isShown: (path) => path in shownVersions,
    refresh,
    placeRow,
    draw() {
      drawDeleted();
      drawShown();
    },
  };
};
