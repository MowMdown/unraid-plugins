// What the plugin's pages share: calls to the server, popups, and how names,
// sizes and times are shown. All of it is in one global, sb.
window.sb = (() => {
  const URL = '/plugins/snapshot-browser/include/actions.php';

  // ---- Text ----

  const escapeHtml = (text) =>
    $('<div>')
      .text(text ?? '')
      .html()
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  const makeIcon = (name, attrs = '') => `<i class="fa fa-${name}"${attrs && ` ${attrs}`}></i>`;
  const makeOption = (value, text, isSelected) =>
    `<option value="${escapeHtml(value)}"${isSelected ? ' selected' : ''}>${escapeHtml(text)}</option>`;
  // formatCount(2, 'snapshot') is "2 snapshots".
  const formatCount = (number, word) => `${number} ${word}${number == 1 ? '' : 's'}`;

  // A pool shows by its name; a drive under /mnt/disks (Unassigned Devices)
  // by its own.
  const poolName = (pool) => String(pool).replace(/^disks\//, '');
  // The same in a place: <pool>/<path>, or <server>:<pool>/<path>.
  const placeName = (place) => place.replace(/^([^:/]+:)?disks\//, '$1');
  const baseName = (path) => path.split('/').pop();
  const trimSlash = (path) => (path || '').replace(/\/+$/, '');
  const parentPath = (path) => (path.includes('/') ? path.slice(0, path.lastIndexOf('/')) : '');
  const itemKind = (fs) => (fs == 'zfs' ? 'dataset' : 'subvolume');
  // A btrfs subvolume's name in a text: folder/@data. Only shown, never sent.
  const itemLabel = (fs, relPath) => (fs == 'zfs' ? relPath : relPath.replace(/[^/]*$/, '@$&'));
  // What makes a writable one where a pool only has snapshots of it.
  const createText = (fs) => (fs == 'zfs' ? 'Clone Dataset' : 'Import Subvolume');
  // The tooltip of a ghost row: received, or a deleted btrfs subvolume.
  const notHereText = (fs) =>
    `This ${itemKind(fs)} doesn't exist here, but this pool has snapshots of it. ${createText(fs)} makes a writable copy.`;

  // As Unraid shows them: 768 GB, 30.3 GB, 1.16 TB. isZfs: as zfs list counts them, 28.2 GiB.
  function formatSize(bytes, isZfs = false) {
    if (bytes === null || bytes === undefined) return '';
    const units = isZfs ? ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'] : ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
    const unitSize = isZfs ? 1024 : 1000;
    let unitIndex = 0;
    for (; bytes >= unitSize - 0.5 && unitIndex < units.length - 1; unitIndex++) bytes /= unitSize;
    const digits = bytes >= 100 || Math.round(bytes * 100) % 100 == 0 ? 0 : bytes >= 10 ? 1 : 2;
    return `${bytes.toFixed(digits)} ${units[unitIndex]}`;
  }

  // Times are unix seconds, shown in the browser's own time zone.
  const padTwo = (number) => String(number).padStart(2, '0');
  // 2026-12-13, what the snapshots of the current week are grouped by.
  function formatDay(time) {
    if (!time) return '';
    const date = new Date(time * 1000);
    return `${date.getFullYear()}-${padTwo(date.getMonth() + 1)}-${padTwo(date.getDate())}`;
  }
  // 2026-12-13 20:30, short enough for table rows.
  function formatStamp(time) {
    const date = new Date(time * 1000);
    return `${formatDay(time)} ${padTwo(date.getHours())}:${padTwo(date.getMinutes())}`;
  }
  const formatTime = (time) => (time ? new Date(time * 1000).toLocaleString() : '');
  // A day as "Sun, Dec 13, 2026".
  function formatDayName(day) {
    const format = { weekday: 'short', year: 'numeric', month: 'short', day: 'numeric' };
    return day ? new Date(`${day}T12:00`).toLocaleDateString(undefined, format) : 'Unknown date';
  }

  const browseUrl = (path) => `/Main/Browse?dir=${encodeURIComponent(path)}`;
  const browseLink = (path) => (path ? `<a href="${browseUrl(path)}" title="Browse">${makeIcon('folder-open-o')}</a>` : '');

  // ---- Popups (SweetAlert, which Unraid includes) ----

  // A popup that opens while another one is still closing would be closed with
  // it, so those that follow one wait a moment.
  const openLater = (openPopup) => setTimeout(openPopup, 150);
  const showError = (text) => openLater(() => swal({ title: 'Error', text, type: 'error' }));
  const showInfo = (title, text) => swal({ title, text, type: 'info' });
  const showSuccess = (title, text, onClose) => openLater(() => swal({ title, text, type: 'success' }, onClose));
  // Shows a popup with a Cancel button and runs onConfirm when confirmed, with the text typed when it has an
  // input. text is HTML.
  function askUser(options, onConfirm) {
    swal({ html: true, showCancelButton: true, closeOnConfirm: true, ...options }, (answer) => {
      if (answer !== false) onConfirm(answer);
    });
  }

  // ---- Server ----

  // Unraid's loading logo, for requests over half a second (disks spinning up). Hidden only if we showed it:
  // Unraid uses it too.
  let waitingCount = 0;
  let timer = null;
  let isShownByUs = false;
  function showSpinner(isOn) {
    waitingCount = Math.max(0, waitingCount + (isOn ? 1 : -1));
    clearTimeout(timer);
    const $logo = $('div.spinner.fixed');
    if (!waitingCount) {
      if (isShownByUs) $logo.hide();
      isShownByUs = false;
      return;
    }
    timer = setTimeout(() => {
      if ($logo.is(':visible')) return;
      $logo.show();
      isShownByUs = true;
    }, 500);
  }

  // Sends a command to actions.php and gives its reply to onReply. failed(message) takes an error instead of a
  // popup, always() runs after either; when something could go wrong it asks, then sends it again with force, and
  // with the passphrase when zfs needs one.
  function postCommand(args, onReply = () => {}, { failed = showError, always = () => {}, quiet: isQuiet = false } = {}) {
    if (!isQuiet) showSpinner(true);
    $.post(URL, { ...args, csrf_token }, null, 'json')
      .done((reply) => {
        const resend = (fields) => postCommand({ ...args, ...fields }, onReply, { failed, always, quiet: isQuiet });
        if (reply?.error) failed(reply.error);
        else if (reply?.inuse) askInUse(reply, () => resend({ force: 1 }));
        else if (reply?.locked) askPassphrase(reply, (passphrase) => resend({ passphrase }));
        else onReply(reply);
      })
      .fail((xhr) => failed(xhr.responseText || 'Request failed'))
      .always(() => {
        if (!isQuiet) showSpinner(false);
        always();
      });
  }
  // Not saved anywhere, zfs only unlocks the dataset with it.
  function askPassphrase(reply, onTyped) {
    const wrongText = reply.wrong ? '<b>Wrong passphrase, nothing changed.</b><br><br>' : '';
    openLater(() =>
      askUser(
        {
          title: `Unlock ${escapeHtml(baseName(reply.locked))}`,
          text: `${wrongText}ZFS locks this dataset during the change. Enter its passphrase to unlock it again.`,
          type: 'input',
          inputType: 'password',
          confirmButtonText: 'Continue',
          cancelButtonText: 'Abort',
        },
        onTyped,
      ),
    );
  }
  function askInUse(reply, onContinue) {
    openLater(() =>
      askUser(
        {
          title: escapeHtml(reply.title),
          text: `${reply.inuse.map(escapeHtml).join('<br>')}<br><br>${escapeHtml(reply.risk).replace('\n', '<br>')}`,
          type: 'warning',
          confirmButtonText: 'Continue',
          cancelButtonText: 'Abort',
        },
        onContinue,
      ),
    );
  }

  // Saves the version of a file that a snapshot has. path is its live one, relPath the dataset or subvolume the
  // snapshot is of, oldPath the one in the snapshot if that is another.
  function downloadFile(pool, path, relPath, snapshotName, oldPath = '') {
    const fields = { cmd: 'download', pool, path, rel: relPath, snap: snapshotName, was: oldPath, csrf_token };
    const $form = $('<form method="POST" style="display:none">').attr('action', URL);
    Object.entries(fields).forEach(([name, value]) => $('<input type="hidden">').attr({ name, value }).appendTo($form));
    $form.appendTo('body').submit().remove();
  }

  return {
    URL,
    ...{
      escapeHtml,
      makeIcon,
      makeOption,
      formatCount,
      poolName,
      placeName,
      baseName,
      trimSlash,
      parentPath,
      itemKind,
      itemLabel,
      createText,
      notHereText,
      formatSize,
      padTwo,
      formatDay,
      formatStamp,
      formatTime,
      formatDayName,
    },
    ...{ browseUrl, browseLink, openLater, showError, showInfo, showSuccess, askUser, postCommand, downloadFile },
  };
})();
