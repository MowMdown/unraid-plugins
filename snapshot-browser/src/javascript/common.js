// What the plugin's pages share: calls to the server, popups, and how names,
// sizes and times are shown. All of it is in one global, sb.
window.sb = (() => {
  const URL = '/plugins/snapshot-browser/include/actions.php';

  // ---- Text ----

  const esc = (s) =>
    $('<div>')
      .text(s ?? '')
      .html()
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  const icon = (name, attrs = '') => `<i class="fa fa-${name}"${attrs && ` ${attrs}`}></i>`;
  const option = (value, text, selected) =>
    `<option value="${esc(value)}"${selected ? ' selected' : ''}>${esc(text)}</option>`;
  // count(2, 'snapshot') is "2 snapshots".
  const count = (n, word) => `${n} ${word}${n == 1 ? '' : 's'}`;

  // A pool shows by its name; a drive under /mnt/disks (Unassigned Devices)
  // by its own.
  const poolName = (pool) => String(pool).replace(/^disks\//, '');
  // The same in a place: <pool>/<rel>, or <server>:<pool>/<rel>.
  const placeName = (place) => place.replace(/^([^:/]+:)?disks\//, '$1');
  const baseName = (path) => path.split('/').pop();
  const trimSlash = (path) => (path || '').replace(/\/+$/, '');
  const parentOf = (path) => (path.includes('/') ? path.slice(0, path.lastIndexOf('/')) : '');
  const kindOf = (fs) => (fs == 'zfs' ? 'dataset' : 'subvolume');
  // What makes a writable one where a pool only has snapshots of it.
  const createText = (fs) => (fs == 'zfs' ? 'Clone Dataset' : 'Import Subvolume');
  // The tooltip of a ghost row: received, or a deleted btrfs subvolume.
  const notHere = (fs) =>
    `This ${kindOf(fs)} doesn't exist here, but this pool has snapshots of it. ${createText(fs)} makes a writable copy.`;

  // As Unraid shows them: 768 GB, 30.3 GB, 1.16 TB. zfs: as zfs list counts them, 28.2 GiB.
  function size(bytes, zfs = false) {
    if (bytes === null || bytes === undefined) return '';
    const units = zfs ? ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'] : ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
    const kilo = zfs ? 1024 : 1000;
    let u = 0;
    for (; bytes >= kilo - 0.5 && u < units.length - 1; u++) bytes /= kilo;
    const digits = bytes >= 100 || Math.round(bytes * 100) % 100 == 0 ? 0 : bytes >= 10 ? 1 : 2;
    return `${bytes.toFixed(digits)} ${units[u]}`;
  }

  // Times are unix seconds, shown in the browser's own time zone.
  const two = (n) => String(n).padStart(2, '0');
  // day: 2026-12-13, what the snapshots of the current week are grouped by.
  function day(time) {
    if (!time) return '';
    const d = new Date(time * 1000);
    return `${d.getFullYear()}-${two(d.getMonth() + 1)}-${two(d.getDate())}`;
  }
  // stamp: 2026-12-13 20:30, short enough for table rows.
  function stamp(time) {
    const d = new Date(time * 1000);
    return `${day(time)} ${two(d.getHours())}:${two(d.getMinutes())}`;
  }
  const when = (time) => (time ? new Date(time * 1000).toLocaleString() : '');
  // dayName: a day as "Sun, Dec 13, 2026".
  function dayName(d) {
    const format = { weekday: 'short', year: 'numeric', month: 'short', day: 'numeric' };
    return d ? new Date(`${d}T12:00`).toLocaleDateString(undefined, format) : 'Unknown date';
  }

  const browseUrl = (path) => `/Main/Browse?dir=${encodeURIComponent(path)}`;
  const browseLink = (path) => (path ? `<a href="${browseUrl(path)}" title="Browse">${icon('folder-open-o')}</a>` : '');

  // ---- Popups (SweetAlert, which Unraid includes) ----

  // A popup that opens while another one is still closing would be closed with
  // it, so those that follow one wait a moment.
  const later = (open) => setTimeout(open, 150);
  const error = (text) => later(() => swal({ title: 'Error', text, type: 'error' }));
  const info = (title, text) => swal({ title, text, type: 'info' });
  const success = (title, text, then) => later(() => swal({ title, text, type: 'success' }, then));
  // ask shows a popup with a Cancel button and runs yes when confirmed, with
  // the text typed when it has an input. text is HTML.
  function ask(options, yes) {
    swal({ html: true, showCancelButton: true, closeOnConfirm: true, ...options }, (answer) => {
      if (answer !== false) yes(answer);
    });
  }

  // ---- Server ----

  // Unraid's loading logo while requests take over half a second (sleeping
  // disks spinning up), so the page doesn't look stuck. Hidden only if we
  // showed it: Unraid uses it too.
  let waiting = 0;
  let timer = null;
  let shownByUs = false;
  function spin(on) {
    waiting = Math.max(0, waiting + (on ? 1 : -1));
    clearTimeout(timer);
    const $logo = $('div.spinner.fixed');
    if (!waiting) {
      if (shownByUs) $logo.hide();
      shownByUs = false;
      return;
    }
    timer = setTimeout(() => {
      if ($logo.is(':visible')) return;
      $logo.show();
      shownByUs = true;
    }, 500);
  }

  // post sends a command to actions.php and gives its reply to done.
  //   failed(message)  takes an error instead of a popup
  //   always()         runs after either
  //   quiet            no loading logo
  // When something could go wrong (warn in checks.php) it says what, and
  // sends the command again with force if the user goes on, and with the
  // passphrase when zfs needs one.
  function post(args, done = () => {}, { failed = error, always = () => {}, quiet = false } = {}) {
    if (!quiet) spin(true);
    $.post(URL, { ...args, csrf_token }, null, 'json')
      .done((reply) => {
        const again = (fields) => post({ ...args, ...fields }, done, { failed, always, quiet });
        if (reply?.error) failed(reply.error);
        else if (reply?.inuse) askInUse(reply, () => again({ force: 1 }));
        else if (reply?.locked) askPassphrase(reply, (passphrase) => again({ passphrase }));
        else done(reply);
      })
      .fail((xhr) => failed(xhr.responseText || 'Request failed'))
      .always(() => {
        if (!quiet) spin(false);
        always();
      });
  }
  // Not saved anywhere, zfs only unlocks the dataset with it.
  function askPassphrase(reply, go) {
    const wrong = reply.wrong ? '<b>Wrong passphrase, nothing changed.</b><br><br>' : '';
    later(() =>
      ask(
        {
          title: `Unlock ${esc(reply.locked.split('/').pop())}`,
          text: `${wrong}ZFS locks this dataset during the change. Enter its passphrase to unlock it again.`,
          type: 'input',
          inputType: 'password',
          confirmButtonText: 'Continue',
          cancelButtonText: 'Abort',
        },
        go,
      ),
    );
  }
  function askInUse(reply, go) {
    later(() =>
      ask(
        {
          title: esc(reply.title),
          text: `${reply.inuse.map(esc).join('<br>')}<br><br>${esc(reply.risk).replace('\n', '<br>')}`,
          type: 'warning',
          confirmButtonText: 'Continue',
          cancelButtonText: 'Abort',
        },
        go,
      ),
    );
  }

  // download saves the version of a file that a snapshot has; path is its live
  // one, rel the dataset or subvolume the snapshot is of, was the path it had in the
  // snapshot if that is another.
  function download(pool, path, rel, snap, was = '') {
    const fields = { cmd: 'download', pool, path, rel, snap, was, csrf_token };
    const $form = $('<form method="POST" style="display:none">').attr('action', URL);
    Object.entries(fields).forEach(([name, value]) => $('<input type="hidden">').attr({ name, value }).appendTo($form));
    $form.appendTo('body').submit().remove();
  }

  return {
    URL,
    ...{
      esc,
      icon,
      option,
      count,
      poolName,
      placeName,
      baseName,
      trimSlash,
      parentOf,
      kindOf,
      createText,
      notHere,
      size,
      two,
      day,
      stamp,
      when,
      dayName,
    },
    ...{ browseUrl, browseLink, later, error, info, success, ask, post, download },
  };
})();
