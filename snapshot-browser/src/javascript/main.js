// Additions to Unraid's Main page: a line under each pool's disks that opens
// its subvolumes or datasets and their snapshots, in the table of the Snapshot
// Browser (pool-table.js). Nothing is asked of a pool until it is opened.
$(() => {
  const { esc, icon, kindOf } = sb;
  const left = { ...window.sbMain.pools }; // pool => fs, those without a line yet
  const views = [];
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

  // What the tables share, as in pools.js. brief: only Browse, Snapshot and
  // Convert, and in Destructive mode Delete, Rollback and Revert; the rest is
  // done in the Snapshot Browser.
  const remotes = SbPoolTable.remotes(() => views.map((view) => view.table).filter(Boolean));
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

  // The line of one pool, in a tbody of its own: Unraid fills its own again
  // every second.
  function addLine(pool, fs, $after) {
    const title = `${kindOf(fs) == 'dataset' ? 'Datasets' : 'Subvolumes'} and snapshots`;
    const url = `/Settings/SnapshotManager?pool=${encodeURIComponent(pool)}`;
    const $body = $(
      `<tbody class="sb-main"><tr><td colspan="10">
        <a class="sb-open">${icon('plus-square-o')} ${title}</a>
        <span class="sb-tools" style="display:none"><a class="sb-reload" title="Refresh">${icon('refresh')}</a>
        <a href="${esc(url)}" title="Open in the Snapshot Browser">${icon('external-link')}</a></span>
        <div class="sb-view" style="display:none">${tableHtml}</div></td></tr></tbody>`,
    ).insertAfter($after);
    const view = { $table: $body.find('.sb-table'), table: null };
    const index = views.push(view) - 1;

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

    const load = () => {
      if (view.table) view.table.load();
      else view.table = new SbPoolTable(view.$table.children('tbody'), pool, index, page);
    };
    $body.on('click', '.sb-reload', () => {
      remotes.fresh();
      load();
    });
    $body.on('click', '.sb-open', () => {
      const $view = $body.find('.sb-view');
      const open = !$view.is(':visible');
      $view.add($body.find('.sb-tools')).toggle(open);
      $body.find('.sb-open i').toggleClass('fa-plus-square-o', !open).toggleClass('fa-minus-square-o', open);
      if (open) load();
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
      if (body.id == 'array_devices') return;
      addLine(pool, left[pool], $(body));
      delete left[pool];
    });
    return !Object.keys(left).length;
  }
  if (place()) return;
  const watch = new MutationObserver(() => place() && watch.disconnect());
  $('table.disk_status').each((i, table) => watch.observe(table, { childList: true, subtree: true }));
});
