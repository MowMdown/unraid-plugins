// The Restore popup of the Remote tab: picks one of the snapshots a remote
// server holds from this one, the pool here to fetch it into, and what to do
// with it once it is here.
(() => {
  const { esc, option, poolName, baseName, prevName, info, error, ask, post, pickRow } = sb;
  const WARNING = '#e68a00';
  const DANGER = '#d44';
  const colored = (color, text) => `<span style="color:${color}">${text}</span>`;

  // The day and time in an autosnap_ name, or '' for another name.
  function autosnapTime(snap) {
    const m = /^autosnap_(\d{4})(\d\d)(\d\d)-(\d\d)(\d\d)/.exec(snap);
    return m ? `${m[1]}-${m[2]}-${m[3]} ${m[4]}:${m[5]}` : '';
  }
  const dayIn = (snap) => autosnapTime(snap).slice(0, 10) || 'other';

  // Every copy it holds: {pool, rel, fs, from, snaps (newest first)}, where
  // from is "<pool>/<rel>" here.
  function copiesIn(reply) {
    const copies = Object.entries(reply.there).flatMap(([pool, there]) =>
      Object.entries(there.copies).map(([rel, { from, snaps }]) => {
        return { pool, rel, fs: there.fs, from, snaps: [...snaps].reverse() };
      }),
    );
    return copies.sort((a, b) => a.from.localeCompare(b.from) || a.pool.localeCompare(b.pool));
  }

  // reply: what the server holds, and the pools here (cmd remoteinv).
  window.sbRemoteRestore = (server, reply) => {
    const copies = copiesIn(reply);
    if (!copies.length) {
      info('Nothing to restore', `${server} holds no copies from this server yet.`);
      return;
    }
    const place = (copy) => `${server}:${poolName(copy.pool)}/${copy.rel}`;
    const what =
      copies.length == 1 ? `<b>${esc(place(copies[0]))}</b>` : `a snapshot this server sent to <b>${esc(server)}</b>`;
    // Source always shows, so it is clear what is fetched.
    const sources = copies.map((copy, i) => option(i, place(copy)));
    const text = `Fetches ${what} back into a pool here. Only the changes since the newest earlier snapshot the pool
      still has are sent.<br><br><table class="sb-pick">
      ${pickRow('Source', 'sbm-source', sources.join(''))}
      ${pickRow('Target', 'sbm-target')}
      ${pickRow('Date', 'sbm-day')}
      ${pickRow('Snapshot', 'sbm-snap')}
      ${pickRow('Action', 'sbm-action')}
      </table><p id="sbm-note"></p>`;
    const options = { type: 'info', customClass: 'sb-pickw', confirmButtonText: 'Restore' };
    ask({ ...options, title: `Restore from ${esc(server)}`, text }, () => {
      const { copy, target, snap, action } = picked();
      if (!target) error(`No ${copy.fs} pool here to restore into`);
      if (!target || !snap) return;
      const title = $('#sbm-action option:selected').text();
      const args = { server, rpool: copy.pool, name: copy.rel, snap, target, action };
      post({ cmd: 'restoreremote', ...args }, (started) => openPlugin(started.task, title, '', ''));
    });

    const picked = () => ({
      copy: copies[$('#sbm-source').val()],
      target: $('#sbm-target').val() || '',
      snap: $('#sbm-snap').val() || '',
      action: $('#sbm-action').val(),
    });

    // Each picker fills the ones after it. The target: the pool the copy came
    // from first.
    function fillTargets() {
      const { copy } = picked();
      const source = copy.from.slice(0, -copy.rel.length - 1);
      const pools = [...(reply.pools[copy.fs] || [])];
      pools.sort((a, b) => (a != source) - (b != source) || a.localeCompare(b));
      $('#sbm-target').html(pools.map((pool) => option(pool, poolName(pool))).join(''));
      const counts = {};
      copy.snaps.map(dayIn).forEach((d) => (counts[d] = (counts[d] || 0) + 1));
      const days = Object.entries(counts).map(([d, n]) => option(d, `${d} (${n})`));
      $('#sbm-day').html(option('', 'All') + days.join(''));
      fillSnaps();
    }
    function fillSnaps() {
      const { copy } = picked();
      const d = $('#sbm-day').val();
      // The replication base there: what the next send builds on.
      const base = reply.bases?.[copy.from]?.[copy.pool];
      const snaps = copy.snaps.filter((snap) => !d || dayIn(snap) == d);
      $('#sbm-snap').html(
        snaps.map((snap) => option(snap, snap + (snap === base ? ' (replication base)' : ''))).join(''),
      );
      fillActions();
    }
    // What fits the pool picked. Live there: a copy next to it, or roll it
    // back (or forward) to the snapshot. Not there: restore it. Either way the
    // snapshot alone can be fetched, to look at first.
    function fillActions() {
      const { copy, target, snap, action: was } = picked();
      const live = reply.live?.[target]?.[copy.rel];
      const name = baseName(copy.rel);
      const time = autosnapTime(snap);
      const forward = live?.taken && time && new Date(time.replace(' ', 'T')) / 1000 > live.taken;
      const roll = forward ? 'Fast forward' : 'Roll back';
      const actions = live
        ? { next: 'Restore a copy next to it', roll: `${roll} ${name}` }
        : { restore: `Restore ${name}` };
      actions.keep = 'Only fetch the snapshot';
      const options = Object.entries(actions).map(([action, label]) => option(action, label, action == was));
      $('#sbm-action').html(options.join(''));

      const { action } = picked();
      const lost = copy.fs == 'zfs' ? `Old data is kept as ${esc(baseName(prevName(copy.rel)))}.` : 'This cannot be undone.';
      const notes = {
        next: 'Creates a new copy next to existing data, nothing overwritten.',
        restore: `Makes a writable <b>${esc(copy.rel)}</b> there.`,
        keep: 'Only the snapshot is fetched, to browse or restore from later.',
        roll: colored(DANGER, `Resets data to selected snapshot. ${lost}`),
      };
      const none = colored(WARNING, `No ${esc(copy.fs)} pool here to restore into.`);
      $('#sbm-note').html(target ? notes[action] : none);
      $('.sweet-alert button.confirm').text({ roll, keep: 'Fetch' }[action] || 'Restore');
    }
    $('#sbm-source').on('change', fillTargets);
    $('#sbm-day').on('change', fillSnaps);
    $('#sbm-target,#sbm-snap,#sbm-action').on('change', fillActions);
    fillTargets();
  };
})();
