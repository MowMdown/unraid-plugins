// Earlier versions of files in the file browser: the Restore popup, History
// rows under a file, and gray rows for what was deleted but is still in a
// snapshot. browser is what browse.js shares: {here, info, post, runTask,
// reloaded}. Returns what browse.js calls.
window.sbFileHistory = (browser) => {
  const { esc, icon, option, poolName, baseName, parentOf, size, day, stamp, when } = sb;
  const { browseUrl, browseLink, later, ask, sources } = sb;
  const FOLDER = '&lt;folder&gt;';

  const rowsFor = (path) => $('tr[data-for]').filter((i, tr) => tr.dataset.for == path);
  const versionLink = (does, glyph, title, style = '') =>
    `<a class="sb-vact" data-a="${does}" title="${title}"${style && ` style="${style}"`}>${icon(glyph)}</a>`;
  const DOWNLOAD = versionLink('download', 'download', 'Download');
  const COPY = versionLink('copy', 'history', 'Restore a copy next to it');
  const REPLACE = versionLink('replace', 'exchange', 'Replace current', 'color:#d44');
  const BACK = versionLink('back', 'undo', 'Restore');

  // ---- Restore popup: every version, one row per snapshot ----

  function versions(path) {
    browser.post({ cmd: 'versions', path }, (reply) => {
      const gone = !reply.current;
      const rows = reply.versions.map((v) => popupRow(path, v, gone));
      const heads = ['Snapshot', 'Pool', 'Created', 'Size', 'Modified', 'Actions'].map((h) => `<td>${h}</td>`);
      const table = `<div class="sb-scroll"><table class="sb-vtable"><thead><tr>${heads.join('')}</tr></thead>
        <tbody>${rows.join('')}</tbody></table></div>`;
      const text = [
        esc(gone ? 'Deleted. In history:' : `Now: ${describe(reply.current)}`),
        reply.versions.length > 1 ? filters(reply.versions) : '',
        rows.length ? table : '<p>Not in any snapshot.</p>',
      ];
      swal({
        title: esc(baseName(path)),
        text: text.join(''),
        html: true,
        confirmButtonText: 'Close',
        customClass: 'sb-wide',
      });
      $('#sb-vsrc,#sb-vday').on('change', () => {
        const [pool, d] = [$('#sb-vsrc').val(), $('#sb-vday').val()];
        $('table.sb-vtable tbody tr').each((i, tr) => {
          $(tr).toggle((!pool || tr.dataset.pool == pool) && (!d || tr.dataset.day == d));
        });
      });
    });
  }
  const describe = (now) => `${now.size === null ? '' : `${size(now.size)}, `}modified ${when(now.mtime)}`;
  const versionData = (path, v) =>
    `data-path="${esc(path)}" data-type="${esc(v.type)}" data-snap="${esc(v.snap)}" data-name="${esc(v.name)}"`;
  function popupRow(path, v, gone) {
    const folder = v.type == 'd';
    const acts = [
      browseLink(folder ? v.path : parentOf(v.path)),
      v.type == 'f' ? DOWNLOAD : '',
      gone ? BACK : COPY,
      gone || (v.same && v.type != 'f') ? '' : REPLACE,
    ];
    return `<tr ${versionData(path, v)} data-pool="${esc(v.pool)}" data-day="${day(v.created)}">
      <td>${icon('camera')} ${esc(v.name)}</td><td>${esc(v.pool)}</td><td>${stamp(v.created)}</td>
      <td>${folder ? FOLDER : size(v.size)}</td>
      <td>${stamp(v.mtime)}${v.same ? ` ${icon('check', 'title="Same as now"')}` : ''}</td>
      <td class="sb-acts">${acts.join('')}</td></tr>`;
  }
  // Source and Date narrow the rows down, as in the snapshot picker.
  function filters(list) {
    const pools = sources(list, browser.info.pool).map((p) => option(p, poolName(p)));
    const days = [...new Set(list.map((v) => day(v.created)))].map((d) => option(d, d));
    const line = (label, id, options) =>
      `<div><span>${label}:</span><select id="${id}">${option('', 'All')}${options.join('')}</select></div>`;
    return `<div class="sb-vfilt">${line('Source', 'sb-vsrc', pools)}${line('Date', 'sb-vday', days)}</div>`;
  }

  // ---- What the icons of a version do ----

  function download(path, snap) {
    const fields = { cmd: 'download', pool: browser.info.pool, path, snap, csrf_token };
    const $form = $('<form method="POST" style="display:none">').attr('action', sb.URL);
    Object.entries(fields).forEach(([name, value]) => $('<input type="hidden">').attr({ name, value }).appendTo($form));
    $form.appendTo('body').submit().remove();
  }
  // How a copy next to it is named (next_to in place.php): a folder at the top
  // of the pool .<name>, so no share is made; another folder <name>.restore; a
  // file <name>.restore.<ext>.
  function copyName(path, type) {
    const name = baseName(path);
    if (type == 'd') return parentOf(path) == `/mnt/${browser.info.pool}` ? `.${name}` : `${name}.restore`;
    const dot = name.lastIndexOf('.');
    return dot > 0 ? `${name.slice(0, dot)}.restore${name.slice(dot)}` : `${name}.restore`;
  }
  // does: copy next to it, replace what is there now, or back when it was
  // deleted, so there is nothing to replace.
  function restore(does, { path, type, snap, name }) {
    const file = `<b>${esc(baseName(path))}</b>`;
    const from = `<b>${esc(name)}</b>`;
    const popup = {
      copy: {
        title: 'Restore a copy?',
        type: 'info',
        text: `Copies it next to the original as <b>${esc(copyName(path, type))}</b>.`,
      },
      back: { title: 'Restore?', type: 'info', text: `Puts ${file} back as it was in ${from}.` },
      replace: {
        title: 'Replace current?',
        type: 'warning',
        confirmButtonText: 'Replace',
        text: `Puts ${file} back as it was in ${from}, replacing what is there now.
          <div class="sb-snapopts"><label><input type="checkbox" id="sb-first" checked> Take a snapshot first</label></div>`,
      },
    }[does];
    ask({ confirmButtonText: 'Restore', ...popup }, () => {
      const first = does == 'replace' && $('#sb-first').prop('checked') ? 1 : '';
      const mode = does == 'copy' ? 'copy' : 'replace';
      // The server checks it, then the work runs as an Unraid task.
      browser.post({ cmd: 'restore', path, snap, mode, first }, (reply) =>
        browser.runTask(reply.task, `Restore ${baseName(path)} from ${name}`),
      );
    });
  }
  $(document).on('click', '.sb-vact', (e) => {
    const does = e.currentTarget.dataset.a;
    const version = $(e.currentTarget).closest('tr')[0].dataset;
    if (does == 'download') download(version.path, version.snap);
    else later(() => restore(does, version));
  });

  // ---- History rows: a file's versions right under it ----

  const shown = {}; // path => its versions reply, null while it is fetched

  // One row per version that differs from the file now, newest first, each
  // from the newest snapshot holding it. Versions are told apart as the
  // server's same is: by type, size and modified time.
  function historyRows(path, list) {
    const seen = new Set();
    const changed = list.filter((v) => {
      const version = `${v.type} ${v.size} ${v.mtime}`;
      if (v.same || seen.has(version)) return false;
      seen.add(version);
      return true;
    });
    if (!changed.length) {
      const why = list.length ? 'no changes: the same in every snapshot that has it' : 'not in any snapshot';
      return `<tr class="sb-hist" data-for="${esc(path)}"><td></td><td></td><td class="sb-under">${why}</td>
        <td colspan="6"></td></tr>`;
    }
    const row = (v) => `<tr class="sb-hist" data-for="${esc(path)}" ${versionData(path, v)}
      title="Version in snapshot ${esc(v.snap)}"><td></td><td>${icon('camera')}</td>
      <td class="sb-under">${esc(baseName(path))} <small>(history: ${esc(v.snap)})</small></td><td></td><td></td>
      <td>${size(v.size)}</td><td>${stamp(v.mtime)}</td><td></td>
      <td class="sb-hact">${DOWNLOAD} ${COPY} ${REPLACE}</td></tr>`;
    return changed.map(row).join('');
  }
  function fetchShown(path) {
    browser.post({ cmd: 'versions', path }, (reply) => {
      if (!(path in shown)) return;
      shown[path] = reply.versions;
      rowsFor(path).remove();
      drawShown();
    });
  }
  function drawShown() {
    Object.entries(shown).forEach(([path, list]) => {
      if (list && !rowsFor(path).length) browser.fileRow(path).after(historyRows(path, list));
    });
  }
  function toggle(path) {
    if (path in shown) {
      delete shown[path];
      rowsFor(path).remove();
      return;
    }
    shown[path] = null;
    fetchShown(path);
  }

  // ---- Deleted entries: gray rows, with Restore before the name ----

  let deleted = null; // the history reply, {entries, gone}
  let deletedRows = null;

  function deletedRow(entry) {
    const folder = entry.type == 'd';
    // A deleted folder opens its copy in the snapshot: the live path is gone,
    // and Unraid's file browser can't open a missing folder.
    const name = folder
      ? `<a href="${browseUrl(entry.path)}" title="Browse it in snapshot ${esc(entry.snap)}">${esc(entry.name)}</a>`
      : esc(entry.name);
    return $(`<tr class="sb-hist sb-gone" title="Deleted; in history (snapshot ${esc(entry.snap)})"><td></td>
      <td>${icon(folder ? 'folder-o' : 'file-o')}</td><td class="sb-hname">
      <a class="sb-hist-restore" data-path="${esc(`${browser.here}/${entry.name}`)}" title="Restore">${icon('undo')}</a>
      <span>${name} <small>(history: ${esc(entry.snap)})</small></span></td><td></td><td></td>
      <td>${folder ? FOLDER : size(entry.size)}</td><td>${stamp(entry.mtime)}</td><td></td><td></td></tr>`).attr({
      'data-name': entry.name,
      'data-dir': folder ? '1' : '0',
    });
  }
  function drawDeleted() {
    const $table = $('table.indexer');
    if (!deleted?.entries.length || !$table.find('thead').length || $table.find('tbody.sb-hist').length) return;
    deletedRows ??= deleted.entries.map(deletedRow);
    const $list = $table.find('tbody').not('.sb-hist,.tablesorter-infoOnly').first();
    if (!deleted.gone && $list.find('tr').length) {
      deletedRows.forEach(($row) => placeRow($list, $row));
      return;
    }
    const $own = $('<tbody class="sb-hist tablesorter-infoOnly">').append(deletedRows);
    if (deleted.gone) {
      // A folder that only exists in history: drop Unraid's "Invalid path"
      // row, add a parent link.
      $table.find('tbody').not('.sb-hist').remove();
      $own.prepend(`<tr><td></td><td>${icon('folder-open-o')}</td><td>
        <a href="${browseUrl(parentOf(browser.here))}">Parent Directory</a>
        <small>(this folder is only in history)</small></td><td colspan="6"></td></tr>`);
    }
    const $foot = $table.find('tfoot');
    if ($foot.length) $foot.before($own);
    else $table.append($own);
  }
  $(document).on('click', '.sb-hist-restore', (e) => versions(e.currentTarget.dataset.path));

  // Fetches history (again), dropping our rows: the redraw puts them back.
  // Open History rows too, as the file may be another version now.
  function refresh() {
    const inHistory = browser.info.snapped.some((mount) => `${browser.here}/`.startsWith(`${mount}/`));
    if (!inHistory) return;
    browser.post({ cmd: 'history', path: browser.here }, (reply) => {
      deleted = reply;
      deletedRows = null;
      $('tbody.sb-hist,tr.sb-gone').remove();
      browser.redraw();
    });
    Object.keys(shown).forEach(fetchShown);
  }

  // placeRow puts a row we add among the list's rows in name order: a folder
  // among the folders, a file among the files (Unraid lists folders first).
  // Run on every redraw: sorting the list moves rows around.
  function placeRow($list, $row) {
    const { name, dir } = $row[0].dataset;
    const before = (row) => {
      if (row.dir != dir) return row.dir == '1';
      return row.name.localeCompare(name, undefined, { sensitivity: 'base', numeric: true }) < 0;
    };
    const rows = $list.children('tr').not($row).not('[data-for]').get();
    let $after = $(rows.filter((tr) => rowName(tr) && before(rowName(tr))).pop() || []);
    // After a file's History rows too.
    while ($after.next().is('[data-for]')) $after = $after.next();
    // Moved only when it is not there yet: each move would redraw again.
    if ($after.length) {
      if ($row.prev()[0] !== $after[0]) $after.after($row);
    } else if ($list.children()[0] !== $row[0]) $list.prepend($row);
  }
  // The name of a row, ours or Unraid's, and whether it is a folder ('1').
  function rowName(tr) {
    if (tr.dataset.name !== undefined) return { name: tr.dataset.name, dir: tr.dataset.dir };
    const [folder] = $(tr).find('a[id^="name_"]');
    if (folder) return { name: folder.textContent.trim(), dir: '1' };
    const [file] = $(tr).find('td[id^="name_"]');
    return file && { name: file.textContent.trim(), dir: '0' };
  }

  return {
    versions,
    toggle,
    isShown: (path) => path in shown,
    refresh,
    placeRow,
    draw() {
      drawDeleted();
      drawShown();
    },
  };
};
