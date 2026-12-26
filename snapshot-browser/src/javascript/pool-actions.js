// What the icons on the rows of the pool tables do: one function for each
// data-a in pool-table.js, called with the table, the row's subvolume or
// dataset (rel), its snapshot and, on a plain folder's row, the folder.
(() => {
  const { esc, count, atName, poolName, when, ask, error, info, success } = sb;
  const { askSnapshot, askCreate, askReplicate, askProps, undoNote, FORWARD_NOTE, revertText, alreadyRolledBack } = sb;
  const { sentTo } = SbPoolTable;

  const BASE_WARNING =
    'Deleting a replication base breaks incremental replication:<br>' +
    '<b>zfs:</b> to a pool here it fails until the target is fixed by hand; ' +
    'a remote server gets a full copy and keeps the old one beside it, renamed.<br>' +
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
  // askDelete asks to type DELETE before something is removed for good.
  function askDelete(title, text, yes) {
    const type = '<br><br>Type <b>DELETE</b> to confirm.';
    const options = { type: 'input', confirmButtonText: 'Delete', closeOnConfirm: false };
    ask({ ...options, title, text: text + type }, (typed) => {
      if (typed.trim() !== 'DELETE') {
        swal.showInputError('Type DELETE to confirm');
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
      const place = `${poolName(pool)}/${rel}`;
      const names = it.fetched ? { rel: it.fetched, ...(table.items[it.fetched] ? {} : { name: it.fetched }) } : { rel };
      askCreate({ ...names, pool, fs: table.data.fs, place, list }, (snap, name) =>
        table.post({ cmd: 'restorevol', rel, snap, name }, (reply) => {
          if (reply.task) {
            runTask(table, reply, `${table.zfs ? 'Clone' : 'Import'} ${atName(table.data.fs, rel)}`);
            return;
          }
          table.expand([rel]);
          table.load();
          if (reply.msg) success('Created', reply.msg);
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

    // The name, and the properties that have a set of values (properties.go). Destructive mode only.
    props(table, rel) {
      const { pool } = table;
      const rename = (name) => table.post({ cmd: 'rename', rel, name }, reload(table));
      table.post({ cmd: 'props', rel }, ({ props }) =>
        askProps({ rel, pool, fs: table.data.fs, props, canRewrite: table.zfs && rel !== '' }, (name, changed, rewrite) => {
          if (rewrite) {
            table.post({ cmd: 'rewrite', rel, props: JSON.stringify(changed) }, (reply) =>
              runTask(table, reply, `Rewrite ${rel}`),
            );
            return;
          }
          if (!Object.keys(changed).length) {
            if (name != rel) rename(name);
            return;
          }
          table.post({ cmd: 'setprops', rel, props: JSON.stringify(changed) }, () => {
            table.load();
            if (name != rel) rename(name);
          });
        }),
      );
    },

    delete(table, rel) {
      const why = table.noDelete(rel);
      if (why) {
        info(`Can't delete ${rel} yet`, why);
        return;
      }
      const { prev, fetched, snaps } = table.items[rel];
      const n = Object.keys(snaps).length;
      let text = `This deletes the ${table.kind} and all its data.`;
      if (prev !== undefined)
        text = `This keeps the rollback of <b>${esc(prev)}</b>: what it was before, and its ${count(n, 'snapshot')},
          are deleted.`;
      else if (fetched) text = `This deletes the snapshot fetched for <b>${esc(fetched)}</b>.`;
      else if (!table.zfs && n)
        text += ` Its ${count(n, 'snapshot')} ${n == 1 ? 'stays' : 'stay'} in .snapshots, and Import Subvolume can
          bring it back from ${n == 1 ? 'it' : 'them'}.`;
      askDelete(`Delete ${esc(rel)}?`, text, () => table.post({ cmd: 'delete', rel }, reload(table)));
    },

    deletefolder(table, rel, snap, folder) {
      const why = table.folderHolds(rel, folder);
      if (why) {
        info(`Can't delete ${folder}`, `${why}. Delete or move them first.`);
        return;
      }
      const text = `This deletes <b>${esc(`${table.items[rel].mnt}/${folder}`)}</b> and everything in it. ${NO_UNDO}`;
      askDelete(`Delete folder ${esc(folder)}?`, text, () =>
        table.post({ cmd: 'deletefolder', rel, name: folder }, (reply) => {
          if (reply.task) runTask(table, reply, `Delete ${folder}`);
          else table.load();
        }),
      );
    },

    convert(table, rel, snap, folder) {
      const why = table.folderHolds(rel, folder);
      if (why) {
        info(`Can't convert ${folder}`, `${why}. Move them out first.`);
        return;
      }
      const how = table.zfs
        ? 'which needs free space as big as the folder unless the pool has block cloning.'
        : 'with reflinks, which take no extra space.';
      const text = `Makes <b>${esc(folder)}</b> a ${table.kind}. Its files are copied in${table.zfs ? ',' : ''} ${how}
        <br><br>The folder is kept as <b>.${esc(folder)}.old-</b><i>time</i> until you delete it.`;
      ask({ title: `Convert ${esc(folder)}?`, type: 'info', text, confirmButtonText: 'Convert' }, () =>
        table.post({ cmd: 'convert', rel, name: folder }, (reply) => runTask(table, reply, `Convert ${folder}`)),
      );
    },

    // zfs: rel is a rewritten one.
    swap(table, rel) {
      const old = rel.replace(/\.rewrite$/, '');
      const prev = Object.keys(table.items).find((r) => table.items[r].prev === old);
      if (prev !== undefined) {
        alreadyRolledBack(old, prev);
        return;
      }
      const text = `Puts <b>${esc(rel)}</b> in the place of <b>${esc(old)}</b>.<br><br>
        <b>Stop the Docker and VM services first.</b><br><br>
        What was written to ${esc(old)} since the rewrite started is not in it.
        The old one is kept, unmounted, with its snapshots: Revert puts it back.`;
      ask({ title: `Swap ${esc(old)}?`, text, type: 'warning', confirmButtonText: 'Swap' }, () =>
        table.post({ cmd: 'swap', rel }, (reply) => {
          table.load();
          success('Swapped', reply.msg);
        }),
      );
    },

    // zfs: rel is what the rollback or swap set aside.
    revert(table, rel) {
      const live = table.items[rel].prev;
      const text = revertText(` (<b>${esc(rel)}</b>)`);
      const options = { type: 'warning', confirmButtonText: 'Revert' };
      ask({ ...options, title: `Revert ${esc(live)}?`, text }, () =>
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
      const sn = table.items[rel].snaps[snap];
      const to = sentTo(sn).join(', ');
      const here = sn.holds.some((h) => h.startsWith('snapshot-browser:./'));
      const gone = here ? 'a replication to a pool here fails' : 'that sends a full copy';
      const text = `<b>${esc(snap)}</b> is the last one sent to <b>${esc(to)}</b>. The hold keeps it here until the next
        one is sent.<br><br>Once released, sanoid, a schedule or you can delete it. If it is gone at the next
        replication, ${gone}.`;
      confirm('Release for replication?', text, () => table.post({ cmd: 'releasesent', rel, snap }, reload(table)));
    },

    rollback(table, rel, snap) {
      const it = table.items[rel];
      const prev = Object.keys(table.items).find((r) => table.items[r].prev === rel);
      if (prev !== undefined) {
        alreadyRolledBack(rel, prev);
        return;
      }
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
      const what = rel === '' ? 'pool' : table.kind;
      const text = [`Replaces this ${what} with <b>${esc(snap)}</b> from ${time}.`];
      if (zfsRoot && newer.length) text.push(losesNewer(table, it, newer));
      if (zfsRoot) text.push(`Changes made since then are lost. ${NO_UNDO}`);
      else text.push(forward ? FORWARD_NOTE : undoNote(table.data.fs));
      const word = forward ? 'Fast forward' : 'Roll back';
      const title = `${word} ${name}?`;
      ask({ title, text: text.join('<br><br>'), type: 'warning', confirmButtonText: word }, () =>
        table.post({ cmd: 'rollback', rel, snap, forward: forward ? 1 : '' }, (reply) => {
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
