// The popups that both the pool tables (pools.js) and the file browser
// (browse.js) open: pick a snapshot, take one, restore, replicate.
(() => {
  const { esc, option, poolName, kindOf, two, day, stamp, info, ask, post } = sb;

  // ---- Snapshot picker ----
  // Source (this pool, or one its snapshots were replicated to), Date, then
  // the snapshot, so a long list narrows down. Days come from when each
  // snapshot was made, not its name.
  // list: [{key, name, pool, taken, here}], here the pool it is opened on.

  // The pools in list, this one first.
  function sources(list, here) {
    const pools = [...new Set(list.map((x) => x.pool))];
    return pools.sort((a, b) => (a != here) - (b != here) || a.localeCompare(b));
  }
  // dayOptions: "All", then each day with how many snapshots it has.
  function dayOptions(times) {
    const counts = {};
    times.map(day).forEach((d) => (counts[d] = (counts[d] || 0) + 1));
    return (
      option('', 'All') +
      Object.keys(counts)
        .map((d) => option(d, `${d} (${counts[d]})`))
        .join('')
    );
  }

  const pickRow = (label, id, options = '') =>
    `<tr><td>${label}:</td><td><select id="${id}">${options}</select></td></tr>`;
  function picker(list, here) {
    const pools = sources(list, here).map((p) => option(p, poolName(p)));
    return `<table class="sb-pick">
      ${pickRow('Source', 'sb-src', pools.join(''))}
      ${pickRow('Date', 'sb-day')}
      ${pickRow('Snapshot', 'sb-opt')}
      </table><p id="sb-awaynote"></p>`;
  }
  // The key of the snapshot picked.
  const picked = () => $('#sb-opt').val();

  // Call once the popup with picker(list) is open.
  function wirePicker(list, here) {
    const newestFirst = [...list].sort((a, b) => b.taken - a.taken);
    const ofSource = () => newestFirst.filter((x) => x.pool == $('#sb-src').val());
    const fillDays = () => {
      $('#sb-day').html(dayOptions(ofSource().map((x) => x.taken)));
      fillSnaps();
    };
    const fillSnaps = () => {
      const d = $('#sb-day').val();
      const snaps = ofSource().filter((x) => !d || day(x.taken) == d);
      $('#sb-opt').html(snaps.map((x) => option(x.key, `${x.name} (${stamp(x.taken)})`)).join(''));
      note();
    };
    // A copy on another pool is received back here first, unless this pool
    // already has it under another name: say which.
    const note = () => {
      const x = list.find((it) => it.key == picked());
      const text = x?.here
        ? `This pool already has this snapshot as <b>${esc(x.here)}</b>: that copy is used.`
        : `This snapshot is on <b>${esc(poolName(x?.pool))}</b>: it is copied back to this pool first.`;
      $('#sb-awaynote')
        .toggle(!!x && x.pool != here)
        .html(text);
    };
    $('#sb-src').off('change').on('change', fillDays);
    $('#sb-day').off('change').on('change', fillSnaps);
    $('#sb-opt').off('change').on('change', note);
    fillDays();
  }

  // ---- Take a snapshot ----

  // The name a blank box gets on the server, shown as a hint.
  function manualName() {
    const d = new Date();
    const date = [d.getFullYear(), two(d.getMonth() + 1), two(d.getDate())].join('');
    return `manual_${date}-${[d.getHours(), d.getMinutes(), d.getSeconds()].map(two).join('')}`;
  }
  const checkbox = (id, text, checked) =>
    `<label><input type="checkbox" id="${id}"${checked ? ' checked' : ''}> ${text}</label>`;
  // askSnapshot asks for a name (blank for manual_<time>), whether nested ones
  // go too, and on btrfs read-only or writable. fss: the kinds of the pools.
  // The name has its own box: a popup with an input would style the
  // checkboxes under it as text boxes.
  function askSnapshot({ title, intro = '', fss }, take) {
    const zfs = fss.includes('zfs');
    const btrfs = fss.includes('btrfs');
    const nested = zfs && btrfs ? 'nested datasets and subvolumes' : zfs ? 'child datasets' : 'nested subvolumes';
    const text = `${intro}Name
      <input type="text" id="sb-name" class="swal-input-show sb-name" placeholder="${manualName()}">
      <div class="sb-snapopts">${checkbox('sb-kids', `Include ${nested}`)}
      ${btrfs ? checkbox('sb-ro', `Read-only${zfs ? ' (btrfs)' : ''}`, true) : ''}</div>`;
    ask({ title, text, confirmButtonText: 'Snapshot' }, () => {
      const on = (id) => ($(id).prop('checked') ? 1 : '');
      take({ name: ($('#sb-name').val() || '').trim(), recursive: on('#sb-kids'), readonly: on('#sb-ro') });
    });
    setTimeout(() => $('#sb-name').focus(), 50);
  }

  // ---- Restore a received subvolume/dataset ----

  // askRestore makes a writable one from a snapshot in list; gives restore the
  // key of the snapshot and, on zfs, the new dataset's name.
  // place: where it is created on btrfs. kept: it has snapshots here.
  function askRestore({ rel, pool, fs, place, list, kept }, restore) {
    const zfs = fs == 'zfs';
    const text = `Makes a writable ${kindOf(fs)} on <b>${esc(poolName(pool))}</b> from the snapshot below.
      ${kept ? 'The received snapshots are left as they are, so replication into them keeps working.' : ''}
      <br><br>${picker(list, pool)}`;
    const title = `Restore ${esc(rel)}`;
    const common = { customClass: 'sb-pickw', confirmButtonText: 'Restore' };
    if (zfs) {
      const about = `New dataset name (from a snapshot here it is a zfs clone: that snapshot cannot be
        pruned while the clone exists, until you run <b>zfs promote</b> on it):`;
      ask({ ...common, title, type: 'input', inputValue: `${rel}_restored`, text: text + about }, (name) => {
        const snap = picked();
        if (name.trim()) restore(snap, name.trim());
      });
    } else {
      const about = `It is created at <b>${esc(place)}</b>.`;
      ask({ ...common, title: `${title}?`, type: 'info', text: text + about }, () => restore(picked()));
    }
    wirePicker(list, pool);
  }

  // ---- Replicate ----

  // askReplicate asks where to: a pool of the same kind here (targets) or on a
  // paired server, asked first what they offer now. snap: send this one
  // instead of taking a new one. Gives send the target and how it shows.
  function askReplicate({ rel, snap, fs, targets }, send) {
    post({ cmd: 'remotetargets', fs }, (reply) => {
      const remotes = reply.targets || {};
      const remote = Object.keys(remotes);
      if (!targets.length && !remote.length) {
        info('Nowhere to replicate to', 'No pool of the same kind here or on a paired server.');
        return;
      }
      const options =
        targets.map((t) => option(t, poolName(t))).join('') +
        (remote.length
          ? `<optgroup label="Paired servers">${remote.map((t) => option(t, remotes[t])).join('')}</optgroup>`
          : '');
      const here =
        fs == 'zfs'
          ? `<b>&lt;pool&gt;/${esc(rel)}</b> (read-only, not mounted)`
          : `<b>/mnt/&lt;pool&gt;/.snapshots/${esc(rel)}</b>`;
      const place = (target) => (target.startsWith('remote:') ? `${here} on that server` : here);
      const how = snap
        ? 'Sends this snapshot, and any autosnaps not sent yet, to:'
        : 'Takes a new snapshot and sends it to:';
      const after =
        snap && !snap.startsWith('autosnap_')
          ? 'Schedules never prune it there: it stays until you delete it.'
          : 'Future replications only send the incremental changes.';
      ask(
        {
          title: `Replicate ${esc(snap ? `${rel} @ ${snap}` : rel)}`,
          customClass: snap ? 'sb-pickw' : '',
          type: 'info',
          confirmButtonText: 'Replicate',
          text: `${how}<br><span id="sb-where">${place(targets[0] ?? remote[0])}</span><br>${after}<br><br>
            Target: <select id="sb-target">${options}</select>`,
        },
        () => {
          const target = $('#sb-target').val();
          send(target, remotes[target] || target);
        },
      );
      $('#sb-target').on('change', (e) => $('#sb-where').html(place(e.target.value)));
    });
  }

  Object.assign(sb, { sources, dayOptions, pickRow, picker, picked, wirePicker });
  Object.assign(sb, { askSnapshot, askRestore, askReplicate });
})();
