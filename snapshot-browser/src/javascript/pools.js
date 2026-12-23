// The page of pool tables: one PoolTable (pool-table.js) for each pool, and
// the toolbar that works across all of them. #sb-root's data-pool is the one
// pool of a pool's own tab, empty on the Snapshot Browser page.
(() => {
  const { esc, option, count, ask, post, askSnapshot, BASE_WARNING, NO_UNDO, names, failures } = sb;
  const $root = $('#sb-root');
  const $find = (selector) => $root.find(selector);
  const only = $root.attr('data-pool');
  const multi = !only;
  const tables = [];

  // How a table's item shows: just the name on a pool's own tab, else with
  // its pool.
  const label = (table, rel) => (multi ? [table.pool, rel].filter(Boolean).join('/') : rel || table.pool);

  // ---- What the tables share ----

  // Remote servers are asked for their copies after the tables show (cmd
  // remotebases), so one that is off never holds the page up.
  const remote = {
    answer: null, // the last one, {bases, unknown}, or null before the first
    timer: null,
    asked: 0,
    fresh: false, // ask the servers now, not by their last answer
  };
  const page = {
    multi,

    changed() {
      const sum = (key) => tables.reduce((n, t) => n + t.counts()[key], 0);
      const [snaps, vols] = [sum('snaps'), sum('vols')];
      const all = sum('allSnaps') + sum('allVols');
      const prune = tables.reduce((n, t) => n + t.pruneList().length, 0);
      const button = (cls, name, n) =>
        $find(cls)
          .val(n ? `${name} (${n})` : name)
          .prop('disabled', !n);
      button('.sb-prune', 'Prune', prune);
      button('.sb-snapshot', 'Snapshot', vols);
      $find('.sb-all').prop('checked', all > 0 && snaps + vols == all);
      if (!multi && tables[0]?.data) $find('.sb-add').val(`Add ${tables[0].kind}`);
      // Relative only where it does something: once a btrfs pool is listed.
      $find('.sb-nestl').toggle(tables.some((t) => t.data?.fs == 'btrfs'));
    },

    // Destructive mode is one setting for every pool: the switch shows it.
    destructive(on) {
      $find('.sb-destructive').prop('checked', !!on);
      $find('label.sb-destr').toggleClass('on', !!on);
    },

    // The Name column fits the widest name of any pool, from 400px up, never
    // the rest of the page: on a narrow page the table scrolls sideways
    // rather than wrap names. Snapshots fits the longest policy (see
    // policyWidth), from the 85px its title needs.
    widths: {},
    columnWidths(pool, name, snaps) {
      this.widths[pool] = { name: Math.ceil(name / 40) * 40, snaps: Math.ceil(snaps) };
      const widest = (column, least) => Math.max(least, ...Object.values(this.widths).map((w) => w[column]));
      const [nameWidth, snapsWidth] = [widest('name', 400), widest('snaps', 85)];
      $find('col.c-name').css('width', `${nameWidth}px`);
      $find('col.c-snaps').css('width', `${snapsWidth}px`);
      $find('.sb-table').css('width', `${nameWidth + snapsWidth + 870}px`);
    },

    remoteBases: () => remote.answer?.bases || {},
    // Once for all the pools that load together. The server gives their last
    // answer; Refresh has them asked again (fresh, until that is answered).
    askRemotes() {
      clearTimeout(remote.timer);
      remote.timer = setTimeout(() => {
        if (!tables.some((t) => t.hasRemotes)) return;
        const asked = ++remote.asked;
        const show = (answer) => {
          if (asked != remote.asked) return;
          remote.fresh = false;
          remote.answer = answer;
          tables.forEach((t) => t.remotesChanged());
        };
        const refresh = remote.fresh ? 1 : '';
        post({ cmd: 'remotebases', refresh }, show, { quiet: true, failed: () => {} });
      }, 200);
    },
    // What a delete popup adds when a remote server's bases are not known, as
    // the snapshot could be one.
    remoteWarning(list) {
      if (!list.some((t) => t.hasRemotes)) return '';
      if (!remote.answer) return 'The remote servers have not answered yet: this could be a replication base for one.';
      const silent = Object.keys(remote.answer.unknown);
      if (!silent.length) return '';
      return `Could not ask <b>${esc(silent.join(', '))}</b> which snapshots it has: this could be its
        replication base.`;
    },
  };

  const loadAll = () => tables.forEach((t) => t.load());
  // run posts one command for each pool, then loads them all and says what
  // failed. jobs: [[table, args]].
  function run(jobs) {
    let left = jobs.length;
    const failed = [];
    jobs.forEach(([table, args]) => {
      const end = (list) => {
        list.forEach((text) => failed.push(multi ? `${table.pool}: ${text}` : text));
        if (--left) return;
        tables.forEach((t) => t.selectAll(false));
        loadAll();
        failures(failed);
      };
      table.post(args, (reply) => end(reply.failed || []), { failed: (text) => end([text]) });
    });
  }

  // ---- Toolbar ----

  function add() {
    const ready = tables.filter((t) => t.data);
    if (!ready.length) return;
    const pools = ready.map((t) => option(t.pool, t.pool)).join('');
    const pick = multi ? `Pool: <select id="sb-target">${pools}</select><br><br>` : '';
    const title = `Add ${multi ? 'subvolume or dataset' : ready[0].kind}`;
    ask({ title, type: 'input', text: `${pick}Name, relative to the pool (use / to nest)` }, (name) => {
      if (!name.trim()) return;
      const table = multi ? ready.find((t) => t.pool == $('#sb-target').val()) : ready[0];
      table.post({ cmd: 'create', name: name.trim() }, () => table.load());
    });
  }

  function snapshot() {
    const picked = tables.filter((t) => t.pickedVols.size);
    if (!picked.length) return;
    const items = picked.flatMap((t) => [...t.pickedVols].map((rel) => label(t, rel)));
    const title = `Snapshot ${count(items.length, 'item')}?`;
    const intro = `${names(items)}<br><br><b>Each snapshot is kept until you prune it.</b><br><br>`;
    askSnapshot({ title, intro, fss: picked.map((t) => t.data.fs) }, (options) => {
      const jobs = picked.map((t) => {
        const rels = [...t.pickedVols];
        t.expand(rels);
        return [t, { cmd: 'snapshots', rels: JSON.stringify(rels), ...options }];
      });
      run(jobs);
    });
  }

  // Prune: the selected snapshots, across pools. Held ones are kept,
  // replication bases too unless the box is ticked.
  function prune() {
    const every = tables.flatMap((t) => t.pruneList().map((x) => ({ ...x, t, sn: t.items[x.rel].snaps[x.snap] })));
    if (!every.length) return;
    const held = every.filter((x) => x.sn.holds);
    const all = every.filter((x) => !x.sn.holds);
    const bases = all.filter((x) => x.sn.base);
    const rest = all.filter((x) => !x.sn.base);
    const title = (list) => `Prune ${count(list.length, 'snapshot')}?`;

    ask({ title: title(rest), type: 'warning', confirmButtonText: 'Prune', text: pruneText(rest, bases, held) }, () => {
      const list = $('#sb-force').prop('checked') ? all : rest;
      const jobs = tables
        .map((t) => [t, list.filter((x) => x.t === t).map(({ rel, snap }) => ({ rel, snap }))])
        .filter(([, mine]) => mine.length)
        .map(([t, mine]) => [t, { cmd: 'deletesnaps', list: JSON.stringify(mine) }]);
      if (jobs.length) run(jobs);
    });
    // The title follows the box.
    $('#sb-force').on('change', (e) => $('.sweet-alert h2').text(title(e.target.checked ? all : rest)));
  }
  function pruneText(rest, bases, held) {
    const name = (x) => `${esc(label(x.t, x.rel))} @ ${esc(x.snap)}`;
    const shared = (x) => `${name(x)} (shared with ${esc(x.sn.base.join(', '))})`;
    const text = [
      rest.length
        ? `This permanently deletes:<br><br>${names(rest, name)}`
        : 'Nothing is deleted unless you tick the box below.',
    ];
    if (bases.length)
      text.push(
        `<b>Kept, replication base${bases.length > 1 ? 's' : ''}:</b><br>${names(bases, shared)}`,
        `${BASE_WARNING}<br>Do not delete one until you are sure.
          <label class="sb-force"><input type="checkbox" id="sb-force"> Also delete replication bases</label>`,
      );
    if (rest.length) text.push(page.remoteWarning(tables.filter((t) => rest.some((x) => x.t === t))));
    if (held.length) text.push(`<b>Kept, held:</b><br>${names(held, name)}`);
    text.push(`${NO_UNDO} The subvolumes and datasets themselves are kept.`);
    return text.filter(Boolean).join('<br><br>');
  }

  // Auto-refresh (Snapshot Browser page only; off unless turned on in this
  // browser): every 5 s, skipped while a popup is open or the page is in the
  // background.
  let refresher = null;
  function autoRefresh() {
    localStorage.setItem('sbAuto', this.checked ? '1' : '0');
    clearInterval(refresher);
    if (!this.checked) return;
    refresher = setInterval(() => {
      if (document.hidden || $('.sweet-alert:visible').length) return;
      tables.forEach((t) => t.load(true));
    }, 5000);
  }

  function switchDestructive() {
    const save = (on) =>
      post({ cmd: 'destructive', on: on ? 1 : '' }, (reply) => {
        page.destructive(reply.destructive);
        loadAll();
      });
    if (!this.checked) {
      save(false);
      return;
    }
    this.checked = false;
    const text = `Shows <b>Delete</b> and <b>Rollback</b>. A rollback replaces the current data with the snapshot's.
      The old data is kept so you can undo it, except on a zfs pool's root, which also loses newer snapshots.`;
    ask({ title: 'Turn on Destructive mode?', type: 'warning', confirmButtonText: 'Turn on', text }, () => save(true));
  }

  $find('.sb-refresh').click(() => {
    remote.fresh = true;
    loadAll();
  });
  $find('.sb-folders').change(loadAll);
  $find('.sb-add').click(add);
  $find('.sb-snapshot').click(snapshot);
  $find('.sb-prune').click(prune);
  $find('.sb-destructive').change(switchDestructive);
  $find('.sb-all').change((e) => {
    // Read once: each table drawn sets the box again.
    const on = e.target.checked;
    tables.forEach((t) => t.selectAll(on));
  });
  $find('.sb-nest')
    .prop('checked', localStorage.getItem('sbNest') !== '0')
    .change((e) => {
      localStorage.setItem('sbNest', e.target.checked ? '1' : '0');
      loadAll();
    });
  $find('.sb-auto')
    .prop('checked', localStorage.getItem('sbAuto') === '1')
    .change(autoRefresh)
    .change();

  // ---- Start ----

  function start(pools) {
    const $table = $find('.sb-table');
    $find('.sb-loading').remove();
    if (!pools.length) {
      $table.append('<tbody><tr><td colspan="10">No btrfs or zfs pools or drives are mounted.</td></tr></tbody>');
      return;
    }
    pools.forEach((pool, i) => {
      const $body = $('<tbody>').attr('data-pool', pool).appendTo($table);
      tables.push(new SbPoolTable($body, pool, i, page));
    });
    // ?pool=: opened from the file browser on that pool.
    const focus = new URLSearchParams(location.search).get('pool');
    const $focus = $find('tbody').filter((i, body) => body.dataset.pool == focus);
    if (focus && $focus.length) $('html,body').scrollTop($focus.offset().top - 80);
  }
  if (only) start([only]);
  else post({ cmd: 'pools' }, (reply) => start(reply.pools || []));
})();
