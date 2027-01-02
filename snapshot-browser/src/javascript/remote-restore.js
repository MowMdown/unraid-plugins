// The Restore popup of the Remote tab: picks a snapshot a remote server holds from this one, the pool here to
// fetch it into, and what to do with it then.
(() => {
  const {
    escapeHtml,
    makeOption,
    poolName,
    baseName,
    itemKind,
    itemLabel,
    showInfo,
    showError,
    askUser,
    postCommand,
    pickRow,
    dayOptions,
  } = sb;

  // The day in an autosnap_ name, or a held one's (hold_).
  function snapshotDay(snapshotName) {
    const match = /^(?:autosnap|hold)_(\d{4})-?(\d\d)-?(\d\d)[-_]/.exec(snapshotName);
    return match ? `${match[1]}-${match[2]}-${match[3]}` : 'other';
  }

  // Every copy it holds: {pool, rel, fs, from, snaps (newest first)}, where from is "<pool>/<path>" here.
  function listCopies(reply) {
    const copies = Object.entries(reply.there).flatMap(([pool, poolCopies]) =>
      Object.entries(poolCopies.copies).map(([relPath, { from: srcPlace, snaps: snapshotNames }]) => {
        return { pool, rel: relPath, fs: poolCopies.fs, from: srcPlace, snaps: [...snapshotNames].reverse() };
      }),
    );
    return copies.sort((a, b) => a.from.localeCompare(b.from) || a.pool.localeCompare(b.pool));
  }

  // reply: what the server holds, and the pools here (cmd remoteinv).
  window.sbRemoteRestore = (server, reply) => {
    const copies = listCopies(reply);
    if (!copies.length) {
      showInfo('Nothing to restore', `${server} holds no copies from this server yet.`);
      return;
    }
    const copyPlace = (copy) => `${server}:${poolName(copy.pool)}/${copy.rel}`;
    const whatText =
      copies.length == 1 ? `<b>${escapeHtml(copyPlace(copies[0]))}</b>` : `a snapshot this server sent to <b>${escapeHtml(server)}</b>`;
    // Source always shows, so it is clear what is fetched.
    const srcOptions = copies.map((copy, i) => makeOption(i, copyPlace(copy)));
    const text = `Fetches ${whatText} back into a pool here. On btrfs, only the changes since the newest earlier
      snapshot the pool still has are sent.<br><br><table class="sb-pick">
      ${pickRow('Source', 'sbm-source', srcOptions.join(''))}
      ${pickRow('Target', 'sbm-target')}
      ${pickRow('Date', 'sbm-day')}
      ${pickRow('Snapshot', 'sbm-snap')}
      ${pickRow('Action', 'sbm-action')}
      </table><p id="sbm-note"></p>`;
    const options = { type: 'info', customClass: 'sb-pickw', confirmButtonText: 'Restore' };
    askUser({ ...options, title: `Restore from ${escapeHtml(server)}`, text }, () => {
      const { copy, target, snap: snapshotName, action } = readPicked();
      if (!target) showError(`No ${copy.fs} pool here to restore into`);
      if (!target || !snapshotName) return;
      const title = $('#sbm-action option:selected').text();
      const args = { server, rpool: copy.pool, name: copy.rel, snap: snapshotName, target, action };
      postCommand({ cmd: 'restoreremote', ...args }, (started) => openPlugin(started.task, title, '', ''));
    });

    const readPicked = () => ({
      copy: copies[$('#sbm-source').val()],
      target: $('#sbm-target').val() || '',
      snap: $('#sbm-snap').val() || '',
      action: $('#sbm-action').val(),
    });

    // Each picker fills the ones after it. The target: the pool the copy came
    // from first.
    function fillTargets() {
      const { copy } = readPicked();
      const srcPool = copy.from.slice(0, -copy.rel.length - 1);
      const pools = [...(reply.pools[copy.fs] || [])];
      pools.sort((a, b) => (a != srcPool) - (b != srcPool) || a.localeCompare(b));
      $('#sbm-target').html(pools.map((pool) => makeOption(pool, poolName(pool))).join(''));
      $('#sbm-day').html(dayOptions(copy.snaps.map(snapshotDay)));
      fillSnapshots();
      fillActions();
    }
    function fillSnapshots() {
      const { copy } = readPicked();
      const pickedDay = $('#sbm-day').val();
      // The replication base there: what the next send builds on.
      const replicationBase = reply.bases?.[copy.from]?.[copy.pool];
      const snapshotNames = copy.snaps.filter((snapshotName) => !pickedDay || snapshotDay(snapshotName) == pickedDay);
      $('#sbm-snap').html(
        snapshotNames
          .map((snapshotName) => makeOption(snapshotName, snapshotName + (snapshotName === replicationBase ? ' (replication base)' : '')))
          .join(''),
      );
    }
    // What fits the pool picked. Live there: a copy next to it. Not there: restore it. Either way the snapshot
    // alone can be fetched, to roll back to (btrfs) or restore from (zfs).
    function fillActions() {
      const { copy, target, action: oldAction } = readPicked();
      const isLive = reply.live?.[target]?.includes(copy.rel);
      const actions = isLive ? { next: 'Restore a copy next to it' } : { restore: `Restore ${itemLabel(copy.fs, baseName(copy.rel))}` };
      actions.keep = 'Only fetch the snapshot';
      const options = Object.entries(actions).map(([action, label]) => makeOption(action, label, action == oldAction));
      $('#sbm-action').html(options.join(''));

      const { action } = readPicked();
      const notes = {
        next: 'Creates a new copy next to existing data, nothing overwritten.',
        restore: `Imports <b>${escapeHtml(itemLabel(copy.fs, copy.rel))}</b> as a writable ${itemKind(copy.fs)}.`,
        keep: 'Only the snapshot is fetched, to browse or restore from later.',
      };
      const emptyText = `<span class="sb-warn">No ${escapeHtml(copy.fs)} pool here to restore into.</span>`;
      $('#sbm-note').html(target ? notes[action] : emptyText);
      $('.sweet-alert button.confirm').text(action == 'keep' ? 'Fetch' : 'Restore');
    }
    $('#sbm-source').on('change', fillTargets);
    $('#sbm-day').on('change', fillSnapshots);
    $('#sbm-target,#sbm-action').on('change', fillActions);
    fillTargets();
  };
})();
