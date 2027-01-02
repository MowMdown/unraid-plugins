// The page of pool tables: one PoolTable (pool-table.js) for each pool, and the toolbar over all of them.
// #sb-root's data-pool is the one pool of a pool's own tab, empty on the Snapshot Browser page.
(() => {
  const {
    escapeHtml,
    formatCount,
    askUser,
    postCommand,
    addableKind,
    askAdd,
    askSnapshot,
    BASE_WARNING,
    NO_UNDO,
    listNames,
    showFailures,
  } = sb;
  const $root = $('#sb-root');
  const $find = (selector) => $root.find(selector);
  const onlyPool = $root.attr('data-pool');
  const isMultiPool = !onlyPool;
  const tables = [];

  // How a table's item shows: just the name on a pool's own tab, else with
  // its pool.
  const itemLabel = (table, relPath) => (isMultiPool ? [table.pool, relPath].filter(Boolean).join('/') : relPath || table.pool);

  // ---- What the tables share ----

  const remotes = SbPoolTable.trackRemotes(() => tables);
  const page = {
    ...remotes,
    multi: isMultiPool,

    changed() {
      const sumCounts = (key) => tables.reduce((total, table) => total + table.countItems()[key], 0);
      const [snapshotCount, itemCount] = [sumCounts('snaps'), sumCounts('vols')];
      const allCount = sumCounts('allSnaps') + sumCounts('allVols');
      const pruneCount = tables.reduce((total, table) => total + table.listPicked().length, 0);
      const setButton = (selector, name, number) =>
        $find(selector)
          .val(number ? `${name} (${number})` : name)
          .prop('disabled', !number);
      setButton('.sb-prune', 'Prune', pruneCount);
      setButton('.sb-snapshot', 'Snapshot', itemCount);
      $find('.sb-all').prop('checked', allCount > 0 && snapshotCount + itemCount == allCount);
      // The Add button names what the pools listed so far can hold.
      const pools = listAddable();
      if (pools.length)
        $find('.sb-add')
          .val(`+Add ${addableKind(pools)}`)
          .prop('disabled', false);
      // Relative only where it does something: once a btrfs pool is listed.
      $find('.sb-nestl').toggle(pools.some(([, fs]) => fs == 'btrfs'));
    },

    // Destructive mode is one setting for every pool: the switch shows it.
    destructive(isOn) {
      $find('.sb-destructive').prop('checked', !!isOn);
      $find('label.sb-destr').toggleClass('on', !!isOn);
    },

    // The Name column fits the widest name of any pool, from 400px up: on a narrow page the table scrolls
    // sideways rather than wrap names. Snapshots fits the longest policy, from the 85px its title needs.
    widths: {},
    columnWidths(pool, poolNameWidth, poolSnapshotsWidth) {
      this.widths[pool] = { name: Math.ceil(poolNameWidth / 40) * 40, snaps: Math.ceil(poolSnapshotsWidth) };
      const findWidest = (column, minWidth) => Math.max(minWidth, ...Object.values(this.widths).map((poolWidths) => poolWidths[column]));
      const [nameWidth, snapshotsWidth] = [findWidest('name', 400), findWidest('snaps', 85)];
      $find('col.c-name').css('width', `${nameWidth}px`);
      $find('col.c-snaps').css('width', `${snapshotsWidth}px`);
      $find('.sb-table').css('width', `${nameWidth + snapshotsWidth + 874}px`);
    },
  };

  // The pools listed so far, as askAdd takes them.
  const listAddable = () => tables.filter((table) => table.data).map((table) => [table.pool, table.data.fs]);
  const loadTables = () => tables.forEach((table) => table.load());
  // run posts one command for each pool, then loads them all and says what
  // failed. jobs: [[table, args]].
  function runJobs(jobs) {
    let waitingCount = jobs.length;
    const failed = [];
    jobs.forEach(([table, args]) => {
      const finishJob = (failures) => {
        failures.forEach((text) => failed.push(isMultiPool ? `${table.pool}: ${text}` : text));
        if (--waitingCount) return;
        tables.forEach((table) => table.selectAll(false));
        loadTables();
        showFailures(failed);
      };
      table.post(args, (reply) => finishJob(reply.failed || []), { failed: (text) => finishJob([text]) });
    });
  }

  // ---- Toolbar ----

  function addItem() {
    askAdd(listAddable(), (pool) => tables.find((table) => table.pool == pool).load());
  }

  function snapshotPicked() {
    const pickedTables = tables.filter((table) => table.pickedItems.size);
    if (!pickedTables.length) return;
    const labels = pickedTables.flatMap((table) => [...table.pickedItems].map((relPath) => itemLabel(table, relPath)));
    const title = `Snapshot ${formatCount(labels.length, 'item')}?`;
    const intro = `${listNames(labels)}<br><br><b>Each snapshot is kept until you prune it.</b><br><br>`;
    askSnapshot({ title, intro, fss: pickedTables.map((table) => table.data.fs) }, (options) => {
      const jobs = pickedTables.map((table) => {
        const relPaths = [...table.pickedItems];
        table.expand(relPaths);
        return [table, { cmd: 'snapshots', rels: JSON.stringify(relPaths), ...options }];
      });
      runJobs(jobs);
    });
  }

  // Prune: the selected snapshots, across pools. Held ones are kept,
  // replication bases too unless the box is ticked.
  function prunePicked() {
    const pickedSnapshots = tables.flatMap((table) =>
      table.listPicked().map((picked) => ({ ...picked, table, snapshot: table.items[picked.rel].snaps[picked.snap] })),
    );
    if (!pickedSnapshots.length) return;
    const heldSnapshots = pickedSnapshots.filter((picked) => picked.snapshot.holds);
    const prunable = pickedSnapshots.filter((picked) => !picked.snapshot.holds);
    const baseSnapshots = prunable.filter((picked) => picked.snapshot.base);
    const otherSnapshots = prunable.filter((picked) => !picked.snapshot.base);
    const pruneTitle = (snapshots) => `Prune ${formatCount(snapshots.length, 'snapshot')}?`;

    askUser(
      {
        title: pruneTitle(otherSnapshots),
        type: 'warning',
        confirmButtonText: 'Prune',
        text: pruneText(otherSnapshots, baseSnapshots, heldSnapshots),
      },
      () => {
        const snapshots = $('#sb-force').prop('checked') ? prunable : otherSnapshots;
        const jobs = tables
          .map((table) => [
            table,
            snapshots
              .filter((picked) => picked.table === table)
              .map(({ rel: relPath, snap: snapshotName }) => ({ rel: relPath, snap: snapshotName })),
          ])
          .filter(([, pickedList]) => pickedList.length)
          .map(([table, pickedList]) => [table, { cmd: 'deletesnaps', list: JSON.stringify(pickedList) }]);
        if (jobs.length) runJobs(jobs);
      },
    );
    // The title follows the box.
    $('#sb-force').on('change', (event) => $('.sweet-alert h2').text(pruneTitle(event.target.checked ? prunable : otherSnapshots)));
  }
  function pruneText(otherSnapshots, baseSnapshots, heldSnapshots) {
    const snapshotText = (picked) => `${escapeHtml(itemLabel(picked.table, picked.rel))} @ ${escapeHtml(picked.snap)}`;
    const sharedText = (picked) => `${snapshotText(picked)} (shared with ${escapeHtml(picked.snapshot.base.join(', '))})`;
    const text = [
      otherSnapshots.length
        ? `This permanently deletes:<br><br>${listNames(otherSnapshots, snapshotText)}`
        : 'Nothing is deleted unless you tick the box below.',
    ];
    if (baseSnapshots.length)
      text.push(
        `<b>Kept, replication base${baseSnapshots.length > 1 ? 's' : ''}:</b><br>${listNames(baseSnapshots, sharedText)}`,
        `${BASE_WARNING}<br>Do not delete one until you are sure.
          <label class="sb-force"><input type="checkbox" id="sb-force"> Also delete replication bases</label>`,
      );
    if (otherSnapshots.length)
      text.push(page.remoteWarning(tables.filter((table) => otherSnapshots.some((picked) => picked.table === table))));
    if (heldSnapshots.length) text.push(`<b>Kept, held:</b><br>${listNames(heldSnapshots, snapshotText)}`);
    text.push(`${NO_UNDO} The subvolumes and datasets themselves are kept.`);
    return text.filter(Boolean).join('<br><br>');
  }

  // Auto-refresh (off unless turned on in this browser): every 5 s, skipped while a popup is open or the page
  // is in the background.
  let refreshTimer = null;
  function autoRefresh() {
    localStorage.setItem('sbAuto', this.checked ? '1' : '0');
    clearInterval(refreshTimer);
    if (!this.checked) return;
    refreshTimer = setInterval(() => {
      if (document.hidden || $('.sweet-alert:visible').length) return;
      tables.forEach((table) => table.load(true));
    }, 5000);
  }

  function switchDestructive() {
    const saveDestructive = (isOn) =>
      postCommand({ cmd: 'destructive', on: isOn ? 1 : '' }, (reply) => {
        page.destructive(reply.destructive);
        loadTables();
      });
    if (!this.checked) {
      saveDestructive(false);
      return;
    }
    this.checked = false;
    const text = `Shows <b>Delete</b>, <b>Rollback</b> and the <b>properties</b>. A rollback replaces the current data with the snapshot's.
      The old data is kept so you can undo it, except on a zfs pool's root, which also loses newer snapshots.`;
    askUser({ title: 'Turn on Destructive mode?', type: 'warning', confirmButtonText: 'Turn on', text }, () => saveDestructive(true));
  }

  $find('.sb-refresh').click(() => {
    remotes.fresh();
    loadTables();
  });
  $find('.sb-folders')
    .prop('checked', localStorage.getItem('sbFolders') === '1')
    .change((event) => {
      localStorage.setItem('sbFolders', event.target.checked ? '1' : '0');
      loadTables();
    });
  $find('.sb-add').click(addItem);
  $find('.sb-snapshot').click(snapshotPicked);
  $find('.sb-prune').click(prunePicked);
  $find('.sb-destructive').change(switchDestructive);
  $find('.sb-all').change((event) => {
    // Read once: each table drawn sets the box again.
    const isOn = event.target.checked;
    tables.forEach((table) => table.selectAll(isOn));
  });
  $find('.sb-nest')
    .prop('checked', localStorage.getItem('sbNest') !== '0')
    .change((event) => {
      localStorage.setItem('sbNest', event.target.checked ? '1' : '0');
      loadTables();
    });
  $find('.sb-onmain').change((event) => postCommand({ cmd: 'onmain', on: event.target.checked ? 1 : '' }));
  $find('.sb-auto')
    .prop('checked', localStorage.getItem('sbAuto') === '1')
    .change(autoRefresh)
    .change();

  // ---- Start ----

  function startTables(pools) {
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
    const focusPool = new URLSearchParams(location.search).get('pool');
    const $focusBody = $find('tbody').filter((i, body) => body.dataset.pool == focusPool);
    if (focusPool && $focusBody.length) $('html,body').scrollTop($focusBody.offset().top - 80);
  }
  if (onlyPool) startTables([onlyPool]);
  else
    postCommand({ cmd: 'pools' }, (reply) => {
      $find('.sb-onmain').prop('checked', reply.settings.main);
      startTables(reply.pools || []);
    });
})();
