// Additions to Unraid's file browser, for folders on a btrfs or zfs pool:
// - icons for zfs datasets, btrfs subvolumes and snapshots
// - in the Action menu Restore and History (browse-history.js), and for a
//   dataset or subvolume its snapshots, Take snapshot, Replicate, Roll back
// - rows for received copies, and for deleted files still in a snapshot
$(() => {
  const { esc, icon, option, count, placeName, baseName, prevName, trimSlash, size, stamp } = sb;
  const { browseLink, later, success, ask, askSnapshot, askRestore, askReplicate, picker, picked, wirePicker } = sb;

  const dir = new URLSearchParams(location.search).get('dir') || '';
  if (!/^\/mnt\//.test(dir) || /^\/mnt\/user0?(\/|$)/.test(dir)) return;

  const ICONS = {
    dataset: ['database', 'ZFS dataset'],
    subvolume: ['database', 'Btrfs subvolume'],
    snapshot: ['camera', 'Snapshot'],
  };

  const browser = {
    here: trimSlash(dir),
    info: null, // what is in this folder (actions/marks.php)

    // The server finds which pool holds a path; once known it is sent along.
    post(args, done) {
      sb.post(browser.info ? { pool: browser.info.pool, ...args } : args, done);
    },
    runTask,
    redraw,
    // Unraid's row of a file or folder.
    fileRow: (path) =>
      $('i[id^="row_"]')
        .filter((i, el) => trimSlash($(el).attr('data')) == path)
        .closest('tr'),
  };
  const history = sbFileHistory(browser);

  // ---- After an action ----

  // Reloads the page until the marks are in; then it fetches them again and
  // Unraid redraws the list in place (its loadList, wrapped in start below,
  // fetches history too).
  function reloadList() {
    if (!browser.info) {
      location.reload();
      return;
    }
    browser.post({ cmd: 'marks', path: dir }, (info) => {
      browser.info = info;
      if (typeof window.loadList == 'function') window.loadList();
      else history.refresh();
    });
  }
  window.sbReloadPage = reloadList;

  // runTask runs a command as an Unraid task and redraws the list the moment
  // it finishes. Unraid's own callback waits until Dismiss is pressed, so we
  // watch its task list instead. An Unraid without a task list: that callback.
  function runTask(cmd, title) {
    if (!Array.isArray(window.taskList)) {
      openPlugin(cmd, title, '', 'sbReloadPage');
      return;
    }
    const before = new Set(taskList.map((t) => t.id));
    openPlugin(cmd, title, '', '');
    // Ours is the new task with this command (its arguments make it unique;
    // Unraid may add its own after them), else the new one with this title.
    const ours = () => {
      const fresh = taskList.filter((t) => !before.has(t.id));
      return fresh.find((t) => commandOf(t).startsWith(cmd)) || fresh.find((t) => t.title == title);
    };
    let seen = false;
    let seconds = 0;
    const watch = setInterval(() => {
      const task = ours();
      seen ||= !!task;
      // Gone from the list once seen: dismissed, so it had finished.
      const finished = seen && (!task || ['done', 'error'].includes(task.status));
      // Give up when it never shows up, or still runs after an hour.
      if (finished || ++seconds > (seen ? 3600 : 30)) clearInterval(watch);
      if (finished) reloadList();
    }, 1000);
  }
  function commandOf(task) {
    const cmd = String(task.cmd || '');
    try {
      return decodeURIComponent(cmd);
    } catch {
      return cmd;
    }
  }

  // ---- Marks on the list ----

  // redraw puts our rows and icons on Unraid's list, again after each of its
  // own redraws; what is there already stays.
  function redraw() {
    drawPath();
    drawReceived();
    history.draw();
    $('a[id^="name_"]').each((i, link) => markFolder($(link)));
  }
  // The folder a link on the list opens. data-sb-dir keeps the row's own path
  // once Unraid's link is redirected.
  const linkPath = (link) => trimSlash(link.getAttribute('data-sb-dir') || new URLSearchParams(link.search).get('dir'));
  function markFolder($link) {
    const path = linkPath($link[0]);
    const kind = browser.info.marks[path];
    if (!kind) return;
    const $row = $link.closest('tr');
    // btrfs .snapshots stays out of the list: snapshots are reached by View
    // snapshots, Restore and History instead.
    if (kind == 'store') {
      $row.hide();
      return;
    }
    if (browser.info.ro.includes(path) && !$link.next('.sb-lock').length)
      $link.after(' <i class="fa fa-lock sb-lock" title="Read-only" style="opacity:.7"></i>');
    const [glyph, title] = ICONS[kind];
    $row.find('i.fa-folder-o').removeClass('fa-folder-o').addClass(`fa-${glyph}`).attr('title', title);
  }

  // Unraid draws the path above the list only for folders that exist; for one
  // that is only in a snapshot's history it shows a red house and no path.
  // Draw it the same way Unraid does, so it follows along.
  function drawPath() {
    const $left = $('.title .left');
    if (!$left.find('i.fa-home.red-text').length) return;
    const parts = browser.here.split('/').slice(1);
    const links = parts.map((part, i) => {
      const path = `/${parts.slice(0, i + 1).join('/')}`;
      const title = i == parts.length - 1 ? 'Only in history' : '';
      const text = i == 0 ? icon('home') : esc(part);
      return `<a class="none" href="${location.pathname}?dir=${encodeURIComponent(path)}" title="${title}">${text}</a>`;
    });
    $left.html(links.join(icon('chevron-right')));
  }

  // Received copies (replicated here from another pool or server) with nothing
  // writable at their place: a ghost row each, with Restore, named by its path
  // from here (its own folder may not be there yet). Where the browser already
  // lists the folder (an empty zfs mountpoint), that row goes ghost instead and
  // gets Restore in its Action menu.
  function drawReceived() {
    const copies = Object.entries(browser.info.received || {}).filter(([, copy]) => copy.in == browser.here);
    const $foot = $('table.indexer tfoot'); // last on the list: it is loaded
    if (!copies.length || !$foot.length) return;
    // The folder rows' tbody: Parent Directory has one of its own. An empty
    // folder has none, like a pool with only received datasets (not mounted).
    let $list = $('table.indexer tbody').not('.sb-hist,.tablesorter-infoOnly').first();
    if (!$list.length) $list = $('<tbody>').insertBefore($foot);
    copies.forEach(([path, copy]) => {
      const $links = $('a[id^="name_"]').filter((i, link) => linkPath(link) == path);
      if ($links.length) {
        $links.closest('tr').addClass('sb-ghost');
        return;
      }
      const $row = $('tr.sb-recv').filter((i, tr) => tr.dataset.path == path);
      history.placeRow($list, $row.length ? $row : receivedRow(path, copy));
    });
  }
  function receivedRow(path, copy) {
    const columns = $('table.indexer thead tr').first().children().length || 9;
    const from = esc(copy.from.length ? `from ${copy.from.map(placeName).join(', ')}` : 'from another pool');
    const name = path.slice(browser.here.length + 1);
    const title = `Received ${from}: only its snapshots are on this pool. Restore makes a writable copy here.`;
    return $(`<tr class="sb-ghost sb-recv" title="${title}"><td></td><td>${icon('database')}</td>
      <td><a class="sb-recv-restore" title="Restore">${icon('undo')}</a>
      <span>${esc(name)} <small>(received ${from}, ${count(copy.snaps.length, 'snapshot')})</small></span></td>
      <td colspan="${Math.max(1, columns - 3)}"></td></tr>`).attr({
      'data-path': path,
      'data-name': name,
      'data-dir': '1',
    });
  }
  $(document).on('click', '.sb-recv-restore', (e) => {
    restoreReceived($(e.currentTarget).closest('tr').attr('data-path'));
  });

  // ---- Action menu ----

  // Our items for a row's menu: [text, icon, action(path)].
  function menuItems(path, isFile) {
    const { marks, snapped, rels, targets, remotes, snaps, away, at, prevs, destructive, received, pools } =
      browser.info;
    const items = [];
    const add = (text, glyph, action) => items.push([text, glyph, action]);
    const isItem = ['dataset', 'subvolume'].includes(marks[path]);
    const writable = path in (rels || {});
    const inSnapshots = snapped.some((mount) => path.startsWith(`${mount}/`));
    // A whole live subvolume/dataset has no versions of its own to pick from:
    // it goes back with Roll back or the Snapshot Browser.
    if (inSnapshots && !/\/\.(zfs|snapshots)(\/|$)/.test(path)) {
      if (!isItem && !writable) add('Restore', 'fa-undo', history.versions);
      if (isFile) add(history.isShown(path) ? 'Hide history' : 'History', 'fa-clock-o', history.toggle);
    }
    if (isItem) add('View snapshots', 'fa-camera', viewSnapshots);
    if (isItem && writable) {
      add('Take snapshot', 'fa-camera', takeSnapshot);
      if (targets.length || Object.keys(remotes || {}).length) add('Replicate', 'fa-clone', replicate);
    }
    // Destructive mode: back to an older snapshot, or forward to one newer
    // than the snapshot it was made from (btrfs).
    if (isItem && writable && destructive) {
      const list = snaps[path] || [];
      const madeFrom = list.findIndex((x) => x.name == at?.[path]);
      const older = madeFrom >= 0 ? list.slice(0, madeFrom + 1) : list;
      const newer = madeFrom >= 0 ? list.slice(madeFrom + 1) : [];
      const copies = away?.[path] || [];
      if (newer.length) add('Fast forward', 'fa-fast-forward red-text', (p) => goTo(p, newer, [], true));
      if ((list.length || copies.length) && rels[path] !== '')
        add('Roll back', 'fa-backward red-text', (p) => goTo(p, older, copies, false));
      if (prevs?.[path]) add('Revert', 'fa-exchange red-text', revert);
    }
    if (received?.[path]) add('Restore', 'fa-undo', restoreReceived);
    // A pool or drive's own folder opens the Snapshot Browser there.
    const pool = path.replace(/^\/mnt\//, '');
    if (pools?.includes(pool))
      add('Manage snapshots', 'fa-camera', () => {
        location.href = `/Settings/SnapshotManager?pool=${encodeURIComponent(pool)}`;
      });
    return items;
  }
  // Unraid builds each menu with context.attach: add our items before its
  // divider.
  function hookMenu() {
    if (!window.context?.attach) return;
    const attach = context.attach;
    context.attach = function (selector, options) {
      const $file = $(selector).closest('tr').find('i[id^="row_"]');
      const path = trimSlash($file.attr('data'));
      if (path && options.some((o) => o.header)) {
        const items = menuItems(path, $file.attr('type') == 'f').map(([text, glyph, run]) => ({
          text,
          icon: glyph,
          action(e) {
            e.preventDefault();
            // A popup opens once the menu has closed.
            later(() => run(path));
          },
        }));
        const divider = options.findIndex((o) => o.divider);
        options.splice(divider < 0 ? options.length : divider, 0, ...items);
      }
      return attach.apply(this, arguments);
    };
  }

  // The snapshots of a dataset/subvolume, newest first, each opening in the
  // file browser.
  function viewSnapshots(path) {
    const list = [...(browser.info.snaps[path] || [])].reverse();
    const rows = list.map(
      (x) => `<tr><td>${icon('camera')} ${esc(x.name)}</td><td>${stamp(x.created)}</td><td>${size(x.used) || '—'}</td>
        <td class="sb-acts">${browseLink(x.path)}</td></tr>`,
    );
    const table = `<div class="sb-scroll"><table class="sb-vtable">
      <thead><tr><td>Snapshot</td><td>Created</td><td>Used</td><td>Actions</td></tr></thead>
      <tbody>${rows.join('')}</tbody></table></div>`;
    const text = rows.length ? table : 'No snapshots.';
    const title = `${esc(baseName(path))} snapshots`;
    swal({ title, text, html: true, confirmButtonText: 'Close', customClass: 'sb-wide' });
  }

  function takeSnapshot(path) {
    const title = `Snapshot ${esc(baseName(path))}`;
    const intro = '<b>Each snapshot is kept until you prune it.</b><br><br>';
    askSnapshot({ title, intro, fss: [browser.info.fs] }, (options) =>
      browser.post({ cmd: 'snapshot', rel: browser.info.rels[path], ...options }, (reply) => {
        reloadList();
        const taken = reply.count ? `${count(reply.count, 'snapshot')} taken.` : '';
        if (reply.failed?.length)
          swal({ title: 'Some did not go through', type: 'warning', text: [taken, ...reply.failed].join('\n') });
        else success('Snapshot taken', taken);
      }),
    );
  }

  function replicate(path) {
    const { fs, targets, rels } = browser.info;
    const rel = rels[path];
    askReplicate({ rel, snap: '', fs, targets }, (target, to) =>
      browser.post({ cmd: 'replicate', rel, target }, (reply) => runTask(reply.task, `Replicate ${rel} to ${to}`)),
    );
  }

  const keptAs = (rel) => esc(baseName(prevName(rel)));
  // Rolls back or fast forwards the whole subvolume/dataset to a snapshot in
  // list, or to a copy replicated to another pool (btrfs).
  function goTo(path, list, copies, forward) {
    const { fs, pool, at, rels } = browser.info;
    const name = esc(baseName(path));
    const word = forward ? 'Fast forward' : 'Roll back';
    const all = [...list.map((x) => ({ key: x.name, name: x.name, pool, taken: x.taken })), ...copies];
    const what = forward
      ? `Everything in <b>${name}</b> moves forward to the snapshot below. Changes made in it since
        <b>${esc(at[path])}</b> are lost.`
      : `Everything in <b>${name}</b> goes back to the snapshot below. Changes made since then are lost.`;
    const kept =
      fs == 'zfs'
        ? `What it is now is kept as <b>${keptAs(rels[path])}</b> with its newer snapshots. Revert undoes the rollback.`
        : 'Its snapshots are kept.<br><br><b>This cannot be undone.</b>';
    const text = `${what}<br><br>${picker(all, pool)}${kept}`;
    const options = { type: 'warning', customClass: 'sb-pickw', confirmButtonText: word };
    ask({ ...options, title: `${word} ${name}?`, text }, () =>
      browser.post({ cmd: 'rollback', rel: rels[path], snap: picked() }, (reply) => {
        if (reply.task) runTask(reply.task, `${word} ${baseName(path)}`);
        else success(forward ? 'Fast-forwarded' : 'Rolled back', reply.msg, reloadList);
      }),
    );
    wirePicker(all, pool);
  }

  // zfs: reverts a dataset to what it was before a rollback (its .prev); what
  // it is now becomes a .prev, so that can be reverted to as well.
  function revert(path) {
    const name = esc(baseName(path));
    const prevs = [...browser.info.prevs[path]].reverse();
    const several = prevs.length > 1;
    const options = prevs.map((rel) => option(rel, baseName(rel))).join('');
    const text = `<b>${name}</b> goes back to how it was before ${several ? 'the rollback you pick' : 'its rollback'}.
      What it is now is kept as <b>${keptAs(browser.info.rels[path])}</b>, so you can revert to that too.
      ${several ? `<br><br><select id="sb-prev">${options}</select>` : ''}`;
    ask({ title: `Revert ${name}?`, type: 'warning', confirmButtonText: 'Revert', text }, () => {
      const rel = several ? $('#sb-prev').val() : prevs[0];
      browser.post({ cmd: 'revert', rel }, (reply) => success('Reverted', reply.msg, reloadList));
    });
  }

  function restoreReceived(path) {
    const { fs, pool, received } = browser.info;
    const { rel, snaps } = received[path];
    askRestore({ rel, pool, fs, place: path, list: snaps }, (snap, name) =>
      browser.post({ cmd: 'restorevol', rel, snap, name }, (reply) => {
        if (reply.task) runTask(reply.task, `Restore ${baseName(path)}`);
        else success('Restored', reply.msg || '', reloadList);
      }),
    );
  }

  // ---- Start ----

  function start(info) {
    browser.info = info;
    history.refresh();
    hookMenu();
    // Unraid's own file actions (delete, move, rename) redraw through
    // loadList: fetch history with each redraw, so a deleted file shows up as
    // a history row right away.
    if (typeof window.loadList == 'function') {
      const loadList = window.loadList;
      window.loadList = function () {
        const result = loadList.apply(this, arguments);
        history.refresh();
        return result;
      };
    }
    let timer = null;
    const soon = () => {
      clearTimeout(timer);
      timer = setTimeout(redraw, 50);
    };
    new MutationObserver(soon).observe(document.body, { childList: true, subtree: true });
    redraw();
  }
  drawPath();
  setTimeout(drawPath, 0);
  sb.post({ cmd: 'marks', path: dir }, (info) => info?.marks && start(info), { quiet: true, failed: () => {} });
});
