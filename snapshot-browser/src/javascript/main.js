// Additions to Unraid's Main page: a line under each pool's disks that opens
// its subvolumes or datasets and their snapshots, in the table of the Snapshot
// Browser (pool-table.js), and one under the array for its disks. Nothing is
// asked of a pool or disk until it is opened.
$(() => {
  const { esc, icon, kindOf, addKind, askAdd } = sb;
  const left = { ...window.sbMain.pools }; // pool => fs, those without a line yet
  const views = []; // {$table, tables}, one for each line
  let count = 0; // tables made
  // Unraid's Used / Free display setting: text, bars, or one of each. As in its
  // fs_info and usage_color (nchan/device_list, Helpers.php).
  const { text, warning, critical } = window.sbMain.display;
  const gray = text == 1 || Math.floor(text / 10) == 1;
  const color = (used) => {
    if (gray) return '';
    if (critical > 0 && used >= critical) return 'redbar';
    return warning > 0 && used >= warning ? 'orangebar' : 'greenbar';
  };
  const bars = {
    used: text % 10 != 0 && color,
    free: (text < 10 ? text % 10 != 0 : text % 10 == 0) && ((free) => color(100 - free)),
  };

  // What the tables share, as in pools.js. brief: only Browse, Snapshot,
  // Create here and Convert, and in Destructive mode Delete, Rollback and Revert;
  // the rest is done in the Snapshot Browser.
  const remotes = SbPoolTable.remotes(() => views.flatMap((view) => view.tables));
  const page = {
    ...remotes,
    multi: false,
    brief: true,
    bars,
    changed() {},
    destructive() {},
    widths: {},
    columnWidths(pool, name, snaps) {
      this.widths[pool] = { name, snaps };
      const widest = (column, least) => Math.max(least, ...Object.values(this.widths).map((w) => w[column]));
      const [nameWidth, snapsWidth] = [Math.ceil(widest('name', 300)), Math.ceil(widest('snaps', 95))];
      views.forEach(({ $table }) => {
        $table.find('col.c-name').css('width', `${nameWidth}px`);
        $table.find('col.c-snaps').css('width', `${snapsWidth}px`);
        // The rest: 597px of other columns, and about 16% for Used and Free.
        $table.css('min-width', `${Math.ceil((nameWidth + snapsWidth + 597) / 0.84)}px`);
      });
    },
  };

  const HEAD = ['', 'Name', 'Replication', 'Interval', 'Type', 'Snapshots', 'Created', 'Actions', 'Used', 'Free'];
  const COLUMNS = ['cb', 'name', 'repl', 'int', 'type', 'snaps', 'created', 'act', 'used', 'free'];
  const tableHtml =
    `<table class="unraid sb-table"><colgroup>${COLUMNS.map((c) => `<col class="c-${c}">`).join('')}</colgroup>` +
    `<thead><tr>${HEAD.map((name, i) => `<td${i ? '' : ' class="sb-cb"'}>${name}</td>`).join('')}</tr></thead>` +
    '<tbody><tr><td class="sb-cb"></td><td colspan="9">Loading…</td></tr></tbody></table>';

  // addLine adds one line, in a tbody of its own: Unraid fills its own again
  // every second. pools: [[pool, fs]], one, or all disks of the array.
  function addLine(pools, $after, array = false) {
    const kinds = new Set(pools.map(([, fs]) => kindOf(fs)));
    const names = ['subvolume', 'dataset'].filter((kind) => kinds.has(kind)).map((kind) => `${kind}s`);
    const title = names.length > 1 ? 'Dataset/Subvol & Snapshots' : `${names[0]} and snapshots`;
    const url = `/Settings/SnapshotManager${array ? '' : `?pool=${encodeURIComponent(pools[0][0])}`}`;
    const $body = $(
      `<tbody class="sb-main"><tr><td colspan="10">
        <a class="sb-open">${icon('plus-square-o')} ${title[0].toUpperCase()}${esc(title.slice(1))}</a>
        <span class="sb-tools" style="display:none"><a class="sb-add">${icon('plus')} Add ${addKind(pools)}</a>
        <a class="sb-reload" title="Refresh">${icon('refresh')}</a>
        <a href="${esc(url)}" title="Open in the Snapshot Browser">${icon('external-link')}</a></span>
        <div class="sb-view" style="display:none">${tableHtml}</div></td></tr></tbody>`,
    ).insertAfter($after);
    const view = { $table: $body.find('.sb-table'), tables: [] };
    views.push(view);

    // Used and Free are as wide as Unraid's, its last two columns, so they line
    // up: the tables are equally wide, and percentages are kept exactly.
    const disks = $after.closest('table')[0];
    const $cols = view.$table.find('col.c-used, col.c-free');
    const heads = [...disks.tHead.rows[0].cells].slice(-2);
    const align = new ResizeObserver(() => {
      const width = (el) => el.getBoundingClientRect().width;
      heads.forEach((head, i) => $cols.eq(i).css('width', `${(100 * width(head)) / width(disks)}%`));
    });
    heads.forEach((head) => align.observe(head));

    const add = ($rows, pool) => {
      const table = new SbPoolTable($rows, pool, count++, array ? { ...page, multi: true, array } : page);
      view.tables.push(table);
      return table;
    };
    if (array) addDisks(view.$table, pools, add);
    const load = () => {
      if (!array && !view.tables.length) add(view.$table.children('tbody'), pools[0][0]);
      else view.tables.forEach((table) => table.load());
    };
    $body.on('click', '.sb-reload', () => {
      remotes.fresh();
      load();
    });
    // A disk of the array that is not open stays so.
    $body.on('click', '.sb-add', () =>
      askAdd(pools, (pool) => view.tables.find((table) => table.pool == pool)?.load()),
    );
    $body.on('click', '.sb-open', () => {
      const $view = $body.find('.sb-view');
      const open = !$view.is(':visible');
      $view.add($body.find('.sb-tools')).toggle(open);
      $body.find('.sb-open i').toggleClass('fa-plus-square-o', !open).toggleClass('fa-minus-square-o', open);
      if (open) load();
    });
  }

  // A row for each disk of the array. A disk is only read once its row is
  // opened, so that looking at one doesn't spin up the whole array. Its table
  // then takes the place of the row.
  function addDisks($table, pools, add) {
    $table.children('tbody').remove();
    pools.forEach(([disk]) => {
      const name = `${icon('plus-square-o')} ${icon('database', 'style="color:#486dba"')} <b>${esc(disk)}</b>`;
      const $rows = $(
        `<tbody><tr><td class="sb-cb"></td><td class="sb-disk">${name}</td><td></td><td></td><td>Disk</td>
          <td colspan="5"></td></tr></tbody>`,
      ).appendTo($table);
      let table = null;
      $rows.on('click', '.sb-disk', () => {
        if (table) table.load();
        else table = add($rows, disk);
      });
    });
  }

  // Unraid's rows arrive after the page. A pool's rows link to its settings,
  // Device?name=<pool>; a zfs subpool (<pool>~special...) has a tbody of its own
  // after the pool's, and the line goes under them all.
  function place() {
    const last = {};
    $('table.disk_status > tbody:not(.sb-main)').each((i, body) => {
      $(body)
        .find('a[href*="/Main/Device?name="]')
        .each((j, a) => {
          const pool = new URLSearchParams(a.search).get('name').split('~')[0];
          if (pool in left) last[pool] = body;
        });
    });
    Object.entries(last).forEach(([pool, body]) => {
      addLine([[pool, left[pool]]], $(body));
      delete left[pool];
    });
    return !Object.keys(left).length;
  }
  const disks = Object.entries(window.sbMain.disks);
  const $array = $('#array_devices');
  if (disks.length && $array.length) addLine(disks, $array, true);
  if (place()) return;
  const watch = new MutationObserver(() => place() && watch.disconnect());
  $('table.disk_status').each((i, table) => watch.observe(table, { childList: true, subtree: true }));
});
