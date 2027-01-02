// Additions to Unraid's file browser, for folders on a btrfs or zfs pool: icons, items in the Action menu, and
// rows for received copies and for deleted files (browse-history.js).
$(() => {
  const {
    escapeHtml,
    makeIcon,
    formatCount,
    baseName,
    itemKind,
    itemLabel,
    notHereText,
    createText,
    trimSlash,
    formatSize,
    formatDay,
    formatStamp,
  } = sb;
  const { browseLink, openLater, showSuccess, askUser, askSnapshot, askCreate, askReplicate, pickerHtml, pickedKey, bindPicker } = sb;
  const { dayOptions, undoText, FORWARD_NOTE, revertText, showAlreadyRolledBack } = sb;

  const folderPath = new URLSearchParams(location.search).get('dir') || '';
  if (!/^\/mnt\//.test(folderPath) || /^\/mnt\/user0?(\/|$)/.test(folderPath)) return;

  const ICONS = {
    dataset: ['database', 'ZFS dataset'],
    subvolume: ['database', 'Btrfs subvolume'],
    snapshot: ['camera', 'Snapshot'],
  };

  const browser = {
    here: trimSlash(folderPath),
    info: null, // what is in this folder (showFileMarks in main.go)
    isGone: false, // it is only in history

    // The server finds which pool holds a path; once known it is sent along.
    post(args, onReply) {
      sb.postCommand(browser.info ? { pool: browser.info.pool, ...args } : args, onReply);
    },
    runTask,
    redraw,
    // Unraid's row of a file or folder.
    fileRow: (path) =>
      $('i[id^="row_"]')
        .filter((i, element) => trimSlash($(element).attr('data')) == path)
        .closest('tr'),
  };
  const history = sbFileHistory(browser);

  // ---- After an action ----

  // Reloads the page until the marks are in; then it fetches them again and Unraid redraws the list in place
  // (loadList).
  function reloadList() {
    if (!browser.info) {
      location.reload();
      return;
    }
    browser.post({ cmd: 'marks', path: folderPath }, (folderInfo) => {
      browser.info = folderInfo;
      if (typeof window.loadList == 'function') window.loadList();
      else history.refresh();
    });
  }
  window.sbReloadPage = reloadList;

  // Runs a command as an Unraid task and redraws the list the moment it finishes. Unraid's own callback waits
  // for Dismiss, so we watch its task list; without one, that callback.
  function runTask(cmd, title) {
    if (!Array.isArray(window.taskList)) {
      openPlugin(cmd, title, '', 'sbReloadPage');
      return;
    }
    const oldTaskIds = new Set(taskList.map((task) => task.id));
    openPlugin(cmd, title, '', '');
    // Ours is the new task with this command (its arguments make it unique;
    // Unraid may add its own after them), else the new one with this title.
    const findOurTask = () => {
      const newTasks = taskList.filter((task) => !oldTaskIds.has(task.id));
      return newTasks.find((task) => commandOf(task).startsWith(cmd)) || newTasks.find((task) => task.title == title);
    };
    let wasSeen = false;
    let seconds = 0;
    const watch = setInterval(() => {
      const task = findOurTask();
      wasSeen ||= !!task;
      // Gone from the list once seen: dismissed, so it had finished.
      const isFinished = wasSeen && (!task || ['done', 'error'].includes(task.status));
      // Give up when it never shows up, or still runs after an hour.
      if (isFinished || ++seconds > (wasSeen ? 3600 : 30)) clearInterval(watch);
      if (isFinished) reloadList();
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
    const [iconName, title] = ICONS[kind];
    $row.find('i.fa-folder-o').removeClass('fa-folder-o').addClass(`fa-${iconName}`).attr('title', title);
  }

  // Unraid shows a red house and no path for a folder that is only in a snapshot's history: draw the path the
  // way Unraid does.
  function drawPath() {
    const $left = $('.title .left');
    if (!$left.find('i.fa-home.red-text').length) return;
    browser.isGone = true;
    const pathParts = browser.here.split('/').slice(1);
    const links = pathParts.map((part, i) => {
      const path = `/${pathParts.slice(0, i + 1).join('/')}`;
      const title = i == pathParts.length - 1 ? 'Only in history' : '';
      const text = i == 0 ? makeIcon('home') : escapeHtml(part);
      return `<a class="none" href="${location.pathname}?dir=${encodeURIComponent(path)}" title="${title}">${text}</a>`;
    });
    $left.html(links.join(makeIcon('chevron-right')));
  }

  // A ghost row for each one with only snapshots on this pool, named by its path from here. Where the browser
  // already lists the folder (an empty zfs mountpoint), that row goes ghost instead.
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
    const name = path.slice(browser.here.length + 1);
    const localSnapshots = copy.snaps.filter((snapshot) => snapshot.pool == browser.info.pool); // not those on other pools
    return $(`<tr class="sb-ghost sb-recv" title="${notHereText(browser.info.fs)}"><td></td><td>${makeIcon('database')}</td>
      <td><a class="sb-recv-create" title="${createText(browser.info.fs)}">${makeIcon('plus')}</a>
      <span>${escapeHtml(name)} <small>(not on this pool, ${formatCount(localSnapshots.length, 'snapshot')})</small></span></td>
      <td colspan="${Math.max(1, columns - 3)}"></td></tr>`).attr({
      'data-path': path,
      'data-name': name,
      'data-dir': '1',
    });
  }
  $(document).on('click', '.sb-recv-create', (event) => {
    createReceived($(event.currentTarget).closest('tr').attr('data-path'));
  });

  // ---- Action menu ----

  // Our items for a row's menu: [text, icon, action(path)].
  function menuItems(path, isFile) {
    const {
      marks,
      snapped,
      rels: relPathsByPath,
      targets,
      remotes,
      snaps: snapshotsByPath,
      away: copiesByPath,
      prev: prevNames,
      destructive: isDestructive,
      received,
      pools,
    } = browser.info;
    const items = [];
    const addItem = (text, iconName, action) => items.push([text, iconName, action]);
    const isItem = ['dataset', 'subvolume'].includes(marks[path]);
    const isWritable = path in (relPathsByPath || {});
    const hasSnapshots = snapped.some((mountPath) => path.startsWith(`${mountPath}/`));
    // A whole live subvolume/dataset has no versions of its own to pick from:
    // it goes back with Roll back or the Snapshot Browser.
    if (hasSnapshots && !/\/\.(zfs|snapshots)(\/|$)/.test(path)) {
      if (!isItem && !isWritable) addItem('Restore', 'fa-undo', history.showVersions);
      if (isFile) addItem(history.isShown(path) ? 'Hide history' : 'History', 'fa-clock-o', history.toggle);
    }
    if (isItem) addItem('View snapshots', 'fa-camera', viewSnapshots);
    if (isItem && isWritable) {
      addItem('Take snapshot', 'fa-camera', takeSnapshot);
      if (targets.length || Object.keys(remotes || {}).length) addItem('Replicate', 'fa-clone', replicate);
    }
    // Destructive mode: back to an older snapshot, or forward to one newer
    // than the snapshot it was made from (btrfs).
    if (isItem && isWritable && isDestructive) {
      const snapshots = snapshotsByPath[path] || [];
      const olderSnapshots = snapshots.filter((snapshot) => !snapshot.ahead);
      const newerSnapshots = snapshots.filter((snapshot) => snapshot.ahead);
      const copies = copiesByPath?.[path] || [];
      if (newerSnapshots.length)
        addItem('Fast forward', 'fa-fast-forward red-text', (itemPath) => rollBackTo(itemPath, newerSnapshots, [], true));
      if ((snapshots.length || copies.length) && relPathsByPath[path] !== '')
        addItem('Roll back', 'fa-backward red-text', (itemPath) => rollBackTo(itemPath, olderSnapshots, copies, false));
      if (prevNames?.[path]) addItem('Revert', 'fa-retweet red-text', revert);
    }
    if (received?.[path]) addItem(createText(browser.info.fs), 'fa-plus', createReceived);
    // A pool or drive's own folder opens the Snapshot Browser there.
    const pool = path.replace(/^\/mnt\//, '');
    if (pools?.includes(pool))
      addItem('Manage snapshots', 'fa-camera', () => {
        location.href = `/Settings/SnapshotManager?pool=${encodeURIComponent(pool)}`;
      });
    return items;
  }
  // Unraid builds each menu with context.attach: add our items before its
  // divider.
  function hookMenu() {
    if (!window.context?.attach) return;
    const unraidAttach = context.attach;
    context.attach = function (selector, options) {
      const $file = $(selector).closest('tr').find('i[id^="row_"]');
      const path = trimSlash($file.attr('data'));
      if (path && options.some((entry) => entry.header)) {
        const items = menuItems(path, $file.attr('type') == 'f').map(([text, iconName, runAction]) => ({
          text,
          icon: iconName,
          action(event) {
            event.preventDefault();
            // A popup opens once the menu has closed.
            openLater(() => runAction(path));
          },
        }));
        const divider = options.findIndex((entry) => entry.divider);
        options.splice(divider < 0 ? options.length : divider, 0, ...items);
      }
      return unraidAttach.apply(this, arguments);
    };
  }

  // The snapshots of a dataset/subvolume, newest first, each opening in the
  // file browser.
  function viewSnapshots(path) {
    const snapshots = [...(browser.info.snaps[path] || [])].reverse();
    const snapshotRow = (
      snapshot,
    ) => `<tr><td>${makeIcon('camera')} ${escapeHtml(snapshot.name)}</td><td>${formatStamp(snapshot.created)}</td>
      <td>${formatSize(snapshot.used, browser.info.fs == 'zfs') || '—'}</td><td class="sb-acts">${browseLink(snapshot.path)}</td></tr>`;
    const days = dayOptions(snapshots.map((snapshot) => formatDay(snapshot.created)));
    const table = `<div class="sb-vfilt"><div><span>Date:</span><select id="sb-vsday">${days}</select></div></div>
      <div class="sb-scroll"><table class="sb-vtable">
      <thead><tr><td>Snapshot</td><td>Created</td><td>Used</td><td>Actions</td></tr></thead>
      <tbody>${snapshots.map(snapshotRow).join('')}</tbody></table></div>`;
    const text = snapshots.length ? table : 'No snapshots.';
    const title = `${escapeHtml(baseName(path))} snapshots`;
    swal({ title, text, html: true, confirmButtonText: 'Close', customClass: 'sb-wide' });
    $('#sb-vsday').on('change', (event) => {
      const pickedDay = event.currentTarget.value;
      // The popup keeps its size, so the picker stays where it is.
      const $box = $('.sweet-alert .sb-scroll');
      $box.css({ minHeight: $box.outerHeight(), minWidth: $box.outerWidth() });
      $box.find('tbody').html(
        snapshots
          .filter((snapshot) => !pickedDay || formatDay(snapshot.created) == pickedDay)
          .map(snapshotRow)
          .join(''),
      );
    });
  }

  function takeSnapshot(path) {
    const title = `Snapshot ${escapeHtml(baseName(path))}`;
    const intro = '<b>Each snapshot is kept until you prune it.</b><br><br>';
    askSnapshot({ title, intro, fss: [browser.info.fs] }, (options) =>
      browser.post({ cmd: 'snapshot', rel: browser.info.rels[path], ...options }, (reply) => {
        reloadList();
        const takenText = reply.count ? `${formatCount(reply.count, 'snapshot')} taken.` : '';
        if (reply.failed?.length)
          swal({ title: 'Some did not go through', type: 'warning', text: [takenText, ...reply.failed].join('\n') });
        else showSuccess('Snapshot taken', takenText);
      }),
    );
  }

  function replicate(path) {
    const { fs, targets, rels: relPathsByPath } = browser.info;
    const relPath = relPathsByPath[path];
    askReplicate({ rel: relPath, snap: '', fs, targets }, (target, targetText) =>
      browser.post({ cmd: 'replicate', rel: relPath, target }, (reply) => runTask(reply.task, `Replicate ${relPath} to ${targetText}`)),
    );
  }

  // Rolls back or fast forwards the whole subvolume/dataset to a snapshot in
  // list, or to a copy replicated to another pool (btrfs).
  function rollBackTo(path, snapshots, copies, isForward) {
    const { fs, pool, rels: relPathsByPath, prev: prevNames } = browser.info;
    if (prevNames[path]) {
      showAlreadyRolledBack(path, prevNames[path]);
      return;
    }
    const name = escapeHtml(baseName(path));
    const actionName = isForward ? 'Fast forward' : 'Roll back';
    const choices = [...snapshots.map((snapshot) => ({ key: snapshot.name, name: snapshot.name, pool, taken: snapshot.taken })), ...copies];
    const noteText = isForward ? FORWARD_NOTE : undoText(fs);
    const text = `Replaces this ${itemKind(fs)} with the snapshot below.<br><br>${pickerHtml(choices, pool)}${noteText}`;
    const options = { type: 'warning', customClass: 'sb-pickw', confirmButtonText: actionName };
    askUser({ ...options, title: `${actionName} ${name}?`, text }, () =>
      browser.post({ cmd: 'rollback', rel: relPathsByPath[path], snap: pickedKey(), forward: isForward ? 1 : '' }, (reply) => {
        if (reply.task) runTask(reply.task, `${actionName} ${baseName(path)}`);
        else showSuccess(isForward ? 'Fast-forwarded' : 'Rolled back', reply.msg, reloadList);
      }),
    );
    bindPicker(choices, pool);
  }

  // zfs: puts back what the rollback set aside.
  function revert(path) {
    const options = { type: 'warning', confirmButtonText: 'Revert', text: revertText() };
    askUser({ ...options, title: `Revert ${escapeHtml(baseName(path))}?` }, () =>
      browser.post({ cmd: 'revert', rel: browser.info.prev[path] }, (reply) => showSuccess('Reverted', reply.msg, reloadList)),
    );
  }

  function createReceived(path) {
    const { fs, pool, received } = browser.info;
    const { rel: relPath, fetched: fetchedName, snaps: snapshots } = received[path];
    // Fetched ones show only where the dataset is gone: its own name is free.
    const nameOptions = fetchedName ? { rel: fetchedName, name: fetchedName } : { rel: relPath };
    askCreate({ ...nameOptions, pool, fs, place: path, list: snapshots }, (snapshotName, name) =>
      browser.post({ cmd: 'restorevol', rel: relPath, snap: snapshotName, name }, (reply) => {
        if (reply.task) runTask(reply.task, `${fs == 'zfs' ? 'Clone' : 'Import'} ${itemLabel(fs, baseName(path))}`);
        else showSuccess('Created', reply.msg || '', reloadList);
      }),
    );
  }

  // ---- Start ----

  function start(folderInfo) {
    browser.info = folderInfo;
    history.refresh();
    hookMenu();
    // Unraid's own file actions redraw through loadList: fetch history with each, so a deleted file shows as a
    // history row right away.
    if (typeof window.loadList == 'function') {
      const loadList = window.loadList;
      window.loadList = function () {
        const result = loadList.apply(this, arguments);
        history.refresh();
        return result;
      };
    }
    let timer = null;
    const redrawSoon = () => {
      clearTimeout(timer);
      timer = setTimeout(redraw, 50);
    };
    new MutationObserver(redrawSoon).observe(document.body, { childList: true, subtree: true });
    redraw();
  }
  drawPath();
  setTimeout(drawPath, 0);
  sb.postCommand({ cmd: 'marks', path: folderPath }, (folderInfo) => folderInfo?.marks && start(folderInfo), {
    quiet: true,
    failed: () => {},
  });
});
