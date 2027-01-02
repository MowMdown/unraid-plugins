// Additions to Unraid's Main page: a line under each pool, and one under the array, that opens its subvolumes
// or datasets and snapshots (pool-table.js). Nothing is read until it is opened.
$(() => {
  const { escapeHtml, makeIcon, itemKind, addableKind, askAdd } = sb;
  const waitingPools = { ...window.sbMain.pools }; // pool => fs, those without a line yet
  const views = []; // {$table, tables}, one for each line
  let tableCount = 0; // tables made
  // Unraid's Used / Free display setting: text, bars, or one of each. As in its
  // fs_info and usage_color (nchan/device_list, Helpers.php).
  const { text: displayMode, warning, critical } = window.sbMain.display;
  const isGray = displayMode == 1 || Math.floor(displayMode / 10) == 1;
  const barColor = (usedPercent) => {
    if (isGray) return '';
    if (critical > 0 && usedPercent >= critical) return 'redbar';
    return warning > 0 && usedPercent >= warning ? 'orangebar' : 'greenbar';
  };
  const bars = {
    used: displayMode % 10 != 0 && barColor,
    free: (displayMode < 10 ? displayMode % 10 != 0 : displayMode % 10 == 0) && ((freePercent) => barColor(100 - freePercent)),
  };

  // What the tables share, as in pools.js. brief: Main's columns, and no row for
  // the pool itself.
  const remotes = SbPoolTable.trackRemotes(() => views.flatMap((view) => view.tables));
  const page = {
    ...remotes,
    multi: false,
    brief: true,
    bars,
    changed() {},
    destructive() {},
    widths: {},
    columnWidths(pool, poolNameWidth, poolSnapshotsWidth) {
      this.widths[pool] = { name: poolNameWidth, snaps: poolSnapshotsWidth };
      const findWidest = (column, minWidth) => Math.max(minWidth, ...Object.values(this.widths).map((poolWidths) => poolWidths[column]));
      const [nameWidth, snapshotsWidth] = [Math.ceil(findWidest('name', 300)), Math.ceil(findWidest('snaps', 95))];
      views.forEach(({ $table }) => {
        $table.find('col.c-name').css('width', `${nameWidth}px`);
        $table.find('col.c-snaps').css('width', `${snapshotsWidth}px`);
        // The rest: 636px of other columns, and about 16% for Used and Free.
        $table.css('min-width', `${Math.ceil((nameWidth + snapshotsWidth + 636) / 0.84)}px`);
      });
    },
  };

  const HEAD = ['', 'Name', 'Replication', 'Interval', 'Type', 'Snapshots', 'Created', 'Actions', 'Used', 'Free'];
  const COLUMNS = ['cb', 'name', 'repl', 'int', 'type', 'snaps', 'created', 'act', 'used', 'free'];
  const tableHtml =
    `<table class="unraid sb-table"><colgroup>${COLUMNS.map((column) => `<col class="c-${column}">`).join('')}</colgroup>` +
    `<thead><tr>${HEAD.map((name, i) => `<td${i ? '' : ' class="sb-cb"'}>${name}</td>`).join('')}</tr></thead>` +
    '<tbody><tr><td class="sb-cb"></td><td colspan="9">Loading…</td></tr></tbody></table>';

  // Adds one line, in a tbody of its own: Unraid fills its own again every second. pools: [[pool, fs]], one, or
  // all disks of the array.
  function addLine(pools, $after, isArray = false) {
    const kinds = new Set(pools.map(([, fs]) => itemKind(fs)));
    const kindNames = ['subvolume', 'dataset'].filter((kind) => kinds.has(kind)).map((kind) => `${kind}s`);
    const title = kindNames.length > 1 ? 'Dataset/Subvol & Snapshots' : `${kindNames[0]} and snapshots`;
    const $body = $(
      `<tbody class="sb-main"><tr><td colspan="10">
        <a class="sb-open">${makeIcon('plus-square-o')} ${title[0].toUpperCase()}${escapeHtml(title.slice(1))}</a>
        <span class="sb-tools" style="display:none"><a class="sb-add">${makeIcon('plus')} Add ${addableKind(pools)}</a>
        <a class="sb-reload" title="Refresh">${makeIcon('refresh')}</a>
        <a href="/Settings/SnapshotManager" title="Open in the Snapshot Browser">${makeIcon('external-link')}</a></span>
        <div class="sb-view" style="display:none">${tableHtml}</div></td></tr></tbody>`,
    ).insertAfter($after);
    const view = { $table: $body.find('.sb-table'), tables: [] };
    views.push(view);

    // Used and Free are as wide as Unraid's, its last two columns, so they line
    // up: the tables are equally wide, and percentages are kept exactly.
    const disksTable = $after.closest('table')[0];
    const $cols = view.$table.find('col.c-used, col.c-free');
    const headCells = [...disksTable.tHead.rows[0].cells].slice(-2);
    const alignColumns = new ResizeObserver(() => {
      const elementWidth = (element) => element.getBoundingClientRect().width;
      headCells.forEach((headCell, i) => $cols.eq(i).css('width', `${(100 * elementWidth(headCell)) / elementWidth(disksTable)}%`));
    });
    headCells.forEach((headCell) => alignColumns.observe(headCell));

    const addTable = ($rows, pool) => {
      const table = new SbPoolTable($rows, pool, tableCount++, isArray ? { ...page, multi: true, array: isArray } : page);
      view.tables.push(table);
      return table;
    };
    if (isArray) addDisks(view.$table, pools, addTable);
    const loadTables = () => {
      if (!isArray && !view.tables.length) addTable(view.$table.children('tbody'), pools[0][0]);
      else view.tables.forEach((table) => table.load());
    };
    $body.on('click', '.sb-reload', () => {
      remotes.fresh();
      loadTables();
    });
    // A disk of the array that is not open stays so.
    $body.on('click', '.sb-add', () => askAdd(pools, (pool) => view.tables.find((table) => table.pool == pool)?.load()));
    $body.on('click', '.sb-open', () => {
      const $view = $body.find('.sb-view');
      const isOpen = !$view.is(':visible');
      $view.add($body.find('.sb-tools')).toggle(isOpen);
      $body.find('.sb-open i').toggleClass('fa-plus-square-o', !isOpen).toggleClass('fa-minus-square-o', isOpen);
      if (isOpen) loadTables();
    });
  }

  // A row for each disk of the array, read only once it is opened, so the whole array doesn't spin up. Its
  // table then takes the place of the row.
  function addDisks($table, pools, addTable) {
    $table.children('tbody').remove();
    pools.forEach(([disk]) => {
      const name = `${makeIcon('plus-square-o')} ${makeIcon('database', 'style="color:#486dba"')} <b>${escapeHtml(disk)}</b>`;
      const $rows = $(
        `<tbody><tr><td class="sb-cb"></td><td class="sb-disk">${name}</td><td></td><td></td><td>Disk</td>
          <td colspan="5"></td></tr></tbody>`,
      ).appendTo($table);
      let table = null;
      $rows.on('click', '.sb-disk', () => {
        if (table) table.load();
        else table = addTable($rows, disk);
      });
    });
  }

  // Unraid's rows arrive after the page. A pool's rows link to Device?name=<pool>; a zfs subpool
  // (<pool>~special...) has a tbody of its own after it, and the line goes under them all.
  function placeLines() {
    const lastBodies = {};
    $('table.disk_status > tbody:not(.sb-main)').each((i, body) => {
      $(body)
        .find('a[href*="/Main/Device?name="]')
        .each((j, link) => {
          const pool = new URLSearchParams(link.search).get('name').split('~')[0];
          if (pool in waitingPools) lastBodies[pool] = body;
        });
    });
    Object.entries(lastBodies).forEach(([pool, body]) => {
      addLine([[pool, waitingPools[pool]]], $(body));
      delete waitingPools[pool];
    });
    return !Object.keys(waitingPools).length;
  }
  const arrayDisks = Object.entries(window.sbMain.disks);
  const $array = $('#array_devices');
  if (arrayDisks.length && $array.length) addLine(arrayDisks, $array, true);
  if (placeLines()) return;
  const watch = new MutationObserver(() => placeLines() && watch.disconnect());
  $('table.disk_status').each((i, table) => watch.observe(table, { childList: true, subtree: true }));
});
