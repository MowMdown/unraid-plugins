// The popups that both the pool tables (pools.js) and the file browser
// (browse.js) open: pick a snapshot, take one, restore, replicate.
(() => {
  const { esc, option, poolName, baseName, kindOf, atName, two, day, stamp, info, ask, post } = sb;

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
  // dayOptions: "All", then each of the days (one for each snapshot) with how
  // many snapshots it has.
  function dayOptions(days) {
    const counts = {};
    days.forEach((d) => (counts[d] = (counts[d] || 0) + 1));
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
      $('#sb-day').html(dayOptions(ofSource().map((x) => day(x.taken))));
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

  // ---- Roll back ----

  // A rollback keeps the version there now: zfs moves it aside, btrfs saves it
  // as a snapshot, newer than the one gone back to.
  const undoNote = (fs) =>
    fs == 'zfs'
      ? 'This dataset is moved aside. Use <b>Revert</b> to undo this change.'
      : 'This subvolume is saved as a snapshot. Use <b>Fast forward</b> to undo this change.';
  // btrfs only: a fast forward saves nothing.
  const FORWARD_NOTE = 'Changes made to this subvolume are not saved. <b>This cannot be undone.</b>';
  // zfs: the snapshots taken since are of the rolled back version, so they go
  // with it. which: what it goes back to, when that is said.
  const revertText = (which = '') =>
    `Puts this dataset back to how it was before the rollback or swap${which}.<br><br>
      Changes and snapshots made since then are lost. <b>This cannot be undone.</b>`;
  // zfs: one rollback at a time (notRolledBack in actions.go).
  const alreadyRolledBack = (rel, prev) =>
    info(`${baseName(rel)} is already rolled back`, `Revert it first, or delete ${baseName(prev)} to keep it as it is.`);

  // ---- Add a subvolume or dataset ----

  // addKind: what can be added on pools ([[pool, fs]]), btrfs, zfs or both.
  function addKind(pools) {
    const kinds = new Set(pools.map(([, fs]) => kindOf(fs)));
    if (kinds.size > 1) return 'Dataset/Subvol';
    return kinds.has('dataset') ? 'Dataset' : 'Subvolume';
  }
  // askAdd asks for a name, and which of pools when there are more (with its
  // filesystem when they differ), creates it and gives done the pool.
  function askAdd(pools, done) {
    const [[first]] = pools;
    const one = pools.length == 1;
    const kind = addKind(pools);
    const mixed = kind == 'Dataset/Subvol';
    const options = pools.map(([p, fs]) => option(p, poolName(p) + (mixed ? ` (${fs})` : '')));
    const place = pools.every(([p]) => /^disk\d+$/.test(p)) ? 'Disk' : 'Pool';
    const where = one
      ? `On <b>${esc(poolName(first))}</b>.`
      : `${place}: <select id="sb-target">${options.join('')}</select>`;
    const text = `${where}<br><br>Name, relative to the ${place.toLowerCase()} (use / to nest)`;
    ask({ title: `Add ${kind}`, type: 'input', confirmButtonText: 'Add', text }, (typed) => {
      const name = typed.trim();
      const pool = one ? first : $('#sb-target').val();
      if (name) post({ cmd: 'create', pool, name }, () => done(pool));
    });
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

  // ---- Import Subvolume, Clone Dataset: one with only snapshots here ----

  // askCreate makes a writable one from a snapshot in list; gives create the
  // key of the snapshot and, on zfs, the new dataset's name.
  // place: where it is created on btrfs; name: the one offered on zfs.
  function askCreate({ rel, pool, fs, place, list, name = `${rel}_restored` }, create) {
    const zfs = fs == 'zfs';
    const text = `Makes a writable ${kindOf(fs)} on <b>${esc(poolName(pool))}</b> from the snapshot below.
      Its snapshots are left as they are, so a replication into them keeps working.
      <br><br>${picker(list, pool)}`;
    const common = { customClass: 'sb-pickw', confirmButtonText: zfs ? 'Clone' : 'Import' };
    if (zfs) {
      const about = `New dataset name (it is a zfs clone: the snapshot cannot be pruned while the clone exists,
        until you run <b>zfs promote</b> on it):`;
      ask({ ...common, title: `Clone ${esc(rel)}?`, type: 'input', inputValue: name, text: text + about }, (typed) => {
        const snap = picked();
        if (typed.trim()) create(snap, typed.trim());
      });
    } else {
      const about = `It is created at <b>${esc(place)}</b>.`;
      const title = `Import ${esc(atName(fs, rel))}?`;
      ask({ ...common, title, type: 'info', text: text + about }, () => create(picked()));
    }
    wirePicker(list, pool);
  }

  // ---- Properties ----

  // What the values do, beside them. Compression has none.
  const SMALL = 'small random I/O, match the DB page size';
  const MIXED = 'mixed random I/O, VM images';
  const LARGE = 'sequential I/O, better compression ratio';
  const HUGE = 'large sequential I/O, costly partial rewrites';
  const HINTS = {
    recordsize: {
      ...{ '4K': SMALL, '8K': SMALL, '16K': SMALL, '32K': MIXED, '64K': MIXED, '128K': 'general purpose' },
      ...{ '256K': LARGE, '512K': LARGE, '1M': LARGE, '2M': HUGE, '4M': HUGE, '8M': HUGE, '16M': HUGE },
    },
    atime: { on: 'metadata write on read', off: 'no access time updates' },
    relatime: { on: 'atime updated if older than mtime/ctime or 24h', off: 'atime updated on every read' },
    sync: {
      standard: 'honors fsync/O_SYNC via the ZIL',
      always: 'every write committed to the ZIL first',
      disabled: 'ignores fsync/O_SYNC, crash loses recent txgs',
    },
    primarycache: { all: 'data and metadata in ARC', metadata: 'metadata only in ARC', none: 'nothing in ARC' },
    secondarycache: { all: 'data and metadata in L2ARC', metadata: 'metadata only in L2ARC', none: 'nothing in L2ARC' },
    xattr: {
      on: 'the default type for this zfs version',
      sa: 'stored as system attributes in the dnode',
      dir: 'stored in hidden directories, extra I/O',
      off: 'no xattrs, breaks SMB metadata',
    },
    snapdir: { hidden: '.zfs directory hidden', visible: '.zfs directory visible' },
    'copy-on-write': {
      on: 'CoW, with checksums and compression',
      off: 'nodatacow (+C), no checksums or compression',
    },
  };
  function hint(fs, name, value) {
    if (name != 'readonly') return HINTS[name]?.[value];
    if (value == 'off') return 'read-write';
    return fs == 'zfs' ? 'writes fail (EROFS), zfs receive still works' : 'ro subvolume, writes fail (EROFS)';
  }

  // askProps asks for the name (not of the pool itself, rel '') and the properties, a selector
  // each. props: [{name, value, now, options}]; '' is not set here, and now what it is then.
  // Gives save the name, what was changed, and whether to rewrite (canRewrite: offer it).
  function askProps({ rel, pool, fs, props, canRewrite }, save) {
    const unset = fs == 'btrfs' ? 'mount default' : rel === '' ? 'default' : 'inherit';
    const select = ({ name, value, now, options }) => {
      const shown = (one) => {
        const is = one || (value === '' ? now : '');
        const text = one || (is ? `${unset} (${is})` : unset);
        const does = is && hint(fs, name, is);
        return does ? `${text} \u2013 ${does}` : text;
      };
      return `<select data-prop="${esc(name)}">${options.map((one) => option(one, shown(one), one === value)).join('')}</select>`;
    };
    const rows = props.map((prop) => `<tr><td>${esc(prop.name)}:</td><td>${select(prop)}</td></tr>`);
    const box = `<input type="text" id="sb-name" class="swal-input-show sb-name" value="${esc(rel)}">`;
    if (rel !== '') rows.unshift(`<tr><td title="Relative to the pool">name:</td><td>${box}</td></tr>`);
    const late = fs == 'btrfs' ? 'compression and copy-on-write' : 'compression and recordsize';
    const text = `<div class="sb-props"><table class="sb-pick">${rows.join('')}</table></div>
      Changes to ${late} only apply to files written from now on.
      ${canRewrite ? `<div class="sb-snapopts">${checkbox('sb-rewrite', 'Rewrite: Copy all data into a new dataset with the selected properties.<br>After Swap, the existing dataset is renamed and unmounted. Use Revert to swap back.')}</div>` : ''}`;
    ask({ title: esc(rel || poolName(pool)), text, customClass: 'sb-pickw', confirmButtonText: 'Apply' }, () => {
      const changed = {};
      props.forEach(({ name, value }) => {
        const picked = $(`.sweet-alert select[data-prop="${name}"]`).val();
        if (picked !== value) changed[name] = picked;
      });
      save(($('#sb-name').val() || '').trim() || rel, changed, !!canRewrite && $('#sb-rewrite').prop('checked'));
    });
    // A rewrite has a name of its own, and leaves this one as it is.
    $('#sb-rewrite').on('change', (e) => {
      $('#sb-name').prop('disabled', e.target.checked);
      if (e.target.checked) $('#sb-name').val(rel);
    });
  }

  // ---- Replicate ----

  // askReplicate asks where to: a pool of the same kind here (targets) or on a
  // remote server, asked first what they offer now. snap: send this one
  // instead of taking a new one. Gives send the target and how it shows.
  function askReplicate({ rel, snap, fs, targets }, send) {
    post({ cmd: 'remotetargets', fs }, (reply) => {
      const remotes = reply.targets || {};
      const remote = Object.keys(remotes);
      if (!targets.length && !remote.length) {
        info('Nowhere to replicate to', 'No pool of the same kind here or on a remote server.');
        return;
      }
      const options =
        targets.map((t) => option(t, poolName(t))).join('') +
        (remote.length
          ? `<optgroup label="Remote Servers">${remote.map((t) => option(t, remotes[t])).join('')}</optgroup>`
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
        snap && !/^(autosnap|base)_/.test(snap)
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
  Object.assign(sb, { addKind, askAdd });
  Object.assign(sb, { askSnapshot, askCreate, askProps, askReplicate, undoNote, FORWARD_NOTE, revertText, alreadyRolledBack });
})();
