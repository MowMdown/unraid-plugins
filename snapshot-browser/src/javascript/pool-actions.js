// What the icons on the rows of the pool tables do: one function for each
// data-a in pool-table.js, called with the table, the row's subvolume or
// dataset (rel), its snapshot and, on a plain folder's row, the folder.
(() => {
  const { esc, count, poolName, baseName, prevName, when, ask, error, info, success } = sb;
  const { askSnapshot, askRestore, askReplicate } = sb;
  const { sentTo } = SbPoolTable;

  const BASE_WARNING =
    'Deleting a replication base breaks incremental replication:<br>' +
    '<b>zfs:</b> to a pool here it fails until the target is fixed by hand; ' +
    'a paired server gets a full copy and keeps the old one beside it, renamed.<br>' +
    '<b>btrfs:</b> falls back to an older shared snapshot or a full send.';
  const NO_UNDO = '<b>This cannot be undone.</b>';

  // names lists the first ten.
  function names(list, show = esc) {
    const more = list.length > 10 ? `<br>…and ${list.length - 10} more` : '';
    return list.slice(0, 10).map(show).join('<br>') + more;
  }
  const confirm = (title, text, yes) => ask({ title, text, type: 'warning', confirmButtonText: 'Proceed' }, yes);
  const askName = (title, text, old, rename) =>
    ask({ title, text, type: 'input', inputValue: old }, (name) => {
      if (name.trim() && name.trim() != old) rename(name.trim());
    });
  // askTyped asks to type name before something is removed for good.
  function askTyped(title, text, name, yes) {
    const type = `<br><br>Type <b>${esc(name)}</b> to confirm.`;
    const options = { type: 'input', confirmButtonText: 'Delete', closeOnConfirm: false };
    ask({ ...options, title, text: text + type }, (typed) => {
      if (typed.trim() !== name) {
        swal.showInputError(`Type ${esc(name)} to confirm`);
        return;
      }
      swal.close();
      yes();
    });
  }
  // Runs what the server prepared as an Unraid task, then loads the table.
  const runTask = (table, reply, title) => openPlugin(reply.task, title, '', table.reloader);
  const reload = (table) => () => table.load();
  const failures = (failed) => failed?.length && error(`Some did not go through:\n${failed.join('\n')}`);

  const actions = {
    snapshot(table, rel) {
      const title = `Snapshot ${esc(rel || table.pool)}`;
      askSnapshot({ title, fss: [table.data.fs] }, (options) =>
        table.post({ cmd: 'snapshot', rel, ...options }, (reply) => {
          table.expand([rel]);
          table.load();
          failures(reply.failed);
        }),
      );
    },

    // The Diff tab, with the snapshot before it; the oldest one with Live.
    diff(table, rel, snap) {
      const snaps = Object.keys(table.items[rel].snaps);
      const before = snaps[snaps.indexOf(snap) - 1];
      const range = before === undefined ? { from: snap, to: '' } : { from: before, to: snap };
      sessionStorage.setItem('sbDiff', JSON.stringify({ pool: table.pool, rel, ...range }));
      if (window.sbDiffShow) sbDiffShow();
      else location.href = '/Utilities/SnapshotManager';
    },

    // snap: the one to send, or '' for a new one.
    replicate(table, rel, snap) {
      const { fs, targets } = table.data;
      askReplicate({ rel, snap, fs, targets }, (target, to) =>
        table.post({ cmd: 'replicate', rel, target, snap }, (reply) =>
          runTask(table, reply, `Replicate ${snap ? `${rel} @ ${snap}` : rel} to ${to}`),
        ),
      );
    },

    // From its snapshots here or the copies replicated to other pools.
    restorevol(table, rel) {
      const { pool } = table;
      const it = table.items[rel];
      const here = Object.entries(it.snaps).map(([name, sn]) => ({ key: name, name, pool, taken: sn.taken }));
      const away = Object.entries(it.away || {}).map(([key, copy]) => ({
        ...{ key, name: copy.name, pool: copy.pool, taken: copy.created },
        here: Object.keys(it.snaps).find((s) => it.snaps[s].as?.[copy.pool] === copy.name),
      }));
      const list = [...here, ...away];
      if (!list.length) {
        error('No snapshots to restore from');
        return;
      }
      const place = `${poolName(pool)}/${rel}`;
      askRestore({ rel, pool, fs: table.data.fs, place, list, kept: here.length > 0 }, (snap, name) =>
        table.post({ cmd: 'restorevol', rel, snap, name }, (reply) => {
          if (reply.task) {
            runTask(table, reply, `Restore ${rel}`);
            return;
          }
          table.expand([rel]);
          table.load();
          if (reply.msg) success('Restored', reply.msg);
        }),
      );
    },

    quota(table) {
      const { pool } = table;
      const text = `Runs <b>btrfs quota enable</b>, which turns on space accounting so btrfs tracks how much each
        subvolume and snapshot uses. It sets <b>no size limits</b>.<br><br>The first count runs in the background
        and can take a while on a big pool. Afterwards, deleting snapshots and balancing do a bit more work. Turn it
        off any time with <b>btrfs quota disable /mnt/${esc(pool)}</b>.`;
      confirm(`Show sizes for ${esc(poolName(pool))}?`, text, () => table.post({ cmd: 'quota' }, reload(table)));
    },

    rename(table, rel) {
      askName(`Rename ${esc(rel)}`, 'New name, relative to the pool', rel, (name) =>
        table.post({ cmd: 'rename', rel, name }, reload(table)),
      );
    },

    delete(table, rel) {
      const why = table.noDelete(rel);
      if (why) {
        info(`Can't delete ${rel} yet`, why);
        return;
      }
      const { prev, snaps } = table.items[rel];
      const n = Object.keys(snaps).length;
      let text = `This deletes the ${table.kind} and all its data.`;
      if (prev !== undefined)
        text = `This keeps the rollback of <b>${esc(prev)}</b>: what it was before, and its ${count(n, 'snapshot')},
          are deleted.`;
      else if (!table.zfs && n)
        text += ` Its ${count(n, 'snapshot')} ${n == 1 ? 'stays' : 'stay'} in .snapshots, and Restore can bring it
          back from ${n == 1 ? 'it' : 'them'}.`;
      askTyped(`Delete ${esc(rel)}?`, text, rel, () => table.post({ cmd: 'delete', rel }, reload(table)));
    },

    convert(table, rel, snap, folder) {
      const how = table.zfs
        ? 'which needs free space as big as the folder unless the pool has block cloning.'
        : 'with reflinks, which take no extra space.';
      const kept = baseName(prevName(rel === '' ? folder : `${rel}/${folder}`));
      const text = `Makes <b>${esc(folder)}</b> a ${table.kind}. Its files are copied in${table.zfs ? ',' : ''} ${how}
        <br><br>The folder is kept as <b>${esc(kept)}</b> until you delete it.`;
      ask({ title: `Convert ${esc(folder)}?`, type: 'info', text, confirmButtonText: 'Convert' }, () =>
        table.post({ cmd: 'convert', rel, name: folder }, (reply) => runTask(table, reply, `Convert ${folder}`)),
      );
    },

    revert(table, rel) {
      const { prev: live } = table.items[rel];
      const prev = esc(live);
      const text = `<b>${prev}</b> goes back to how it was before its rollback (<b>${esc(rel)}</b>). What it is now
        is kept as <b>${esc(prevName(live))}</b>, so you can revert to that too.`;
      ask({ title: `Revert ${prev}?`, text, type: 'warning', confirmButtonText: 'Revert' }, () =>
        table.post({ cmd: 'revert', rel }, (reply) => {
          table.load();
          success('Reverted', reply.msg);
        }),
      );
    },

    renamesnap(table, rel, snap) {
      askName('Rename snapshot', '', snap, (name) => table.post({ cmd: 'renamesnap', rel, snap, name }, reload(table)));
    },

    hold(table, rel, snap) {
      table.post({ cmd: 'hold', rel, snap }, reload(table));
    },

    release(table, rel, snap) {
      table.post({ cmd: 'release', rel, snap }, reload(table));
    },

    releasesent(table, rel, snap) {
      const to = sentTo(table.items[rel].snaps[snap]).join(', ');
      const text = `<b>${esc(snap)}</b> is the last autosnap sent to <b>${esc(to)}</b>. The hold keeps it here until
        the next one is sent, even while that server is off.<br><br>Once released, a schedule or you can delete it. If
        it is gone at the next replication, that sends a full copy.`;
      confirm('Release for replication?', text, () => table.post({ cmd: 'releasesent', rel, snap }, reload(table)));
    },

    rollback(table, rel, snap) {
      const it = table.items[rel];
      const order = Object.keys(it.snaps);
      const newer = order.slice(order.indexOf(snap) + 1);
      const held = newer.filter((s) => it.snaps[s].holds);
      const forward = table.isNewer(rel, snap);
      // On a zfs pool's root it is zfs' own rollback, which deletes the newer
      // snapshots; elsewhere what is there now is kept.
      const zfsRoot = table.zfs && rel === '';
      if (zfsRoot && held.length) {
        error(`Newer snapshots are held: ${held.join(', ')}. Release them first.`);
        return;
      }
      const name = esc(rel || table.pool);
      const time = esc(when(it.snaps[snap].taken));
      const text = [
        forward
          ? `Everything in <b>${name}</b> moves forward to how it was at ${time}. Changes made in it since it was made
            from <b>${esc(it.at)}</b> are lost.`
          : `Everything in <b>${name}</b> goes back to how it was at ${time}. Changes made since then are lost.`,
      ];
      if (!table.zfs) text.push('Its snapshots, newer ones included, are kept.');
      else if (!zfsRoot)
        text.push(`What it is now is kept as <b>${esc(prevName(rel))}</b>
          ${newer.length ? `with its ${count(newer.length, 'newer snapshot')}` : ''}. Revert undoes the rollback.`);
      else if (newer.length) text.push(losesNewer(table, it, newer));
      if (!table.zfs || zfsRoot) text.push(NO_UNDO);
      const word = forward ? 'Fast forward' : 'Roll back';
      const title = `${word} to ${esc(snap)}?`;
      ask({ title, text: text.join('<br><br>'), type: 'warning', confirmButtonText: word }, () =>
        table.post({ cmd: 'rollback', rel, snap }, (reply) => {
          table.load();
          success(forward ? 'Fast-forwarded' : 'Rolled back', reply.msg);
        }),
      );
    },

    deletesnap(table, rel, snap) {
      const sn = table.items[rel].snaps[snap];
      const sent = sentTo(sn);
      if (sent.length) {
        const to = sent.join(', ');
        error(`This snapshot is held as the last one sent to ${to}: release that first (the lock by its name).`);
        return;
      }
      if (sn.holds) {
        error('This snapshot is held: release it first.');
        return;
      }
      const warning = sn.base
        ? `This is the newest snapshot shared with <b>${esc(sn.base.join(', '))}</b>. ${BASE_WARNING}<br>
          Do not delete it until you are sure.`
        : table.page.remoteWarning([table]);
      const title = sn.base ? 'Delete replication base?' : 'Delete snapshot?';
      const text = [`${esc(rel || table.pool)} @ ${esc(snap)}`, warning].filter(Boolean).join('<br><br>');
      confirm(title, text, () => table.post({ cmd: 'deletesnap', rel, snap }, reload(table)));
    },
  };

  // What a rollback of a zfs pool's root to an older snapshot deletes.
  function losesNewer(table, it, newer) {
    const bases = newer.filter((s) => it.snaps[s].base);
    const are = bases.length > 1 ? 'are replication bases' : 'is a replication base';
    const warning = bases.length
      ? `<b>${bases.map(esc).join(', ')}</b> ${are}. ${BASE_WARNING}`
      : table.page.remoteWarning([table]);
    const deletes = `zfs also deletes the ${count(newer.length, 'newer snapshot')}:<br>${names(newer)}`;
    return [deletes, warning].filter(Boolean).join('<br><br>');
  }

  window.sbPoolActions = actions;
  Object.assign(sb, { BASE_WARNING, NO_UNDO, names, failures });
})();
