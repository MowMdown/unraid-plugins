// What the icons on the rows of the pool tables do: one function for each data-a in pool-table.js, called with
// the table, the row's path, its snapshot and, on a plain folder's row, the folder.
(() => {
  const { escapeHtml, formatCount, itemLabel, poolName, formatTime, askUser, showError, showInfo, showSuccess } = sb;
  const { askSnapshot, askCreate, askReplicate, askProperties, undoText, FORWARD_NOTE, revertText, showAlreadyRolledBack } = sb;
  const { listSentTo } = SbPoolTable;

  const BASE_WARNING =
    'Deleting a replication base breaks incremental replication:<br>' +
    '<b>zfs:</b> to a pool here it fails until the target is fixed by hand; ' +
    'a remote server gets a full copy and keeps the old one beside it, renamed.<br>' +
    '<b>btrfs:</b> falls back to an older shared snapshot or a full send.';
  const NO_UNDO = '<b>This cannot be undone.</b>';

  // Lists the first ten.
  function listNames(list, format = escapeHtml) {
    const moreText = list.length > 10 ? `<br>…and ${list.length - 10} more` : '';
    return list.slice(0, 10).map(format).join('<br>') + moreText;
  }
  const askProceed = (title, text, onConfirm) => askUser({ title, text, type: 'warning', confirmButtonText: 'Proceed' }, onConfirm);
  const askName = (title, text, oldName, onRename) =>
    askUser({ title, text, type: 'input', inputValue: oldName }, (name) => {
      if (name.trim() && name.trim() != oldName) onRename(name.trim());
    });
  // Asks to type DELETE before something is removed for good.
  function askDelete(title, text, onConfirm) {
    const typeText = '<br><br>Type <b>DELETE</b> to confirm.';
    const options = { type: 'input', confirmButtonText: 'Delete', closeOnConfirm: false };
    askUser({ ...options, title, text: text + typeText }, (typedText) => {
      if (typedText.trim() !== 'DELETE') {
        swal.showInputError('Type DELETE to confirm');
        return;
      }
      swal.close();
      onConfirm();
    });
  }
  // Runs what the server prepared as an Unraid task, then loads the table.
  const runTask = (table, reply, title) => openPlugin(reply.task, title, '', table.reloadName);
  const reloadTable = (table) => () => table.load();
  const showFailures = (failed) => failed?.length && showError(`Some did not go through:\n${failed.join('\n')}`);

  const actions = {
    snapshot(table, relPath) {
      const title = `Snapshot ${escapeHtml(relPath || table.pool)}`;
      askSnapshot({ title, fss: [table.data.fs] }, (options) =>
        table.post({ cmd: 'snapshot', rel: relPath, ...options }, (reply) => {
          table.expand([relPath]);
          table.load();
          showFailures(reply.failed);
        }),
      );
    },

    // snapshotName: the one to send, or '' for a new one.
    replicate(table, relPath, snapshotName) {
      const { fs, targets } = table.data;
      askReplicate({ rel: relPath, snap: snapshotName, fs, targets }, (target, targetText) =>
        table.post({ cmd: 'replicate', rel: relPath, target, snap: snapshotName }, (reply) =>
          runTask(table, reply, `Replicate ${snapshotName ? `${relPath} @ ${snapshotName}` : relPath} to ${targetText}`),
        ),
      );
    },

    // From its snapshots here or the copies replicated to other pools.
    restorevol(table, relPath) {
      const { pool } = table;
      const item = table.items[relPath];
      const localSnapshots = Object.entries(item.snaps).map(([name, snapshot]) => ({
        key: name,
        name,
        pool,
        taken: snapshot.taken,
      }));
      const poolCopies = Object.entries(item.away || {}).map(([key, copy]) => ({
        ...{ key, name: copy.name, pool: copy.pool, taken: copy.created },
        here: Object.keys(item.snaps).find((localName) => item.snaps[localName].as?.[copy.pool] === copy.name),
      }));
      const snapshots = [...localSnapshots, ...poolCopies];
      const placeText = `${poolName(pool)}/${relPath}`;
      const nameOptions = item.fetched
        ? { rel: item.fetched, ...(table.items[item.fetched] ? {} : { name: item.fetched }) }
        : { rel: relPath };
      askCreate({ ...nameOptions, pool, fs: table.data.fs, place: placeText, list: snapshots }, (snapshotName, name) =>
        table.post({ cmd: 'restorevol', rel: relPath, snap: snapshotName, name }, (reply) => {
          if (reply.task) {
            runTask(table, reply, `${table.isZfs ? 'Clone' : 'Import'} ${itemLabel(table.data.fs, relPath)}`);
            return;
          }
          table.expand([relPath]);
          table.load();
          if (reply.msg) showSuccess('Created', reply.msg);
        }),
      );
    },

    quota(table) {
      const { pool } = table;
      const text = `Runs <b>btrfs quota enable</b>, which turns on space accounting so btrfs tracks how much each
        subvolume and snapshot uses. It sets <b>no size limits</b>.<br><br>The first count runs in the background
        and can take a while on a big pool. Afterwards, deleting snapshots and balancing do a bit more work. Turn it
        off any time with <b>btrfs quota disable /mnt/${escapeHtml(pool)}</b>.`;
      askProceed(`Show sizes for ${escapeHtml(poolName(pool))}?`, text, () => table.post({ cmd: 'quota' }, reloadTable(table)));
    },

    rename(table, relPath) {
      askName(`Rename ${escapeHtml(relPath)}`, 'New name, relative to the pool', relPath, (name) =>
        table.post({ cmd: 'rename', rel: relPath, name }, reloadTable(table)),
      );
    },

    // The name, and the properties that have a set of values (properties.go). Destructive mode only.
    props(table, relPath) {
      const { pool } = table;
      const renameItem = (name) => table.post({ cmd: 'rename', rel: relPath, name }, reloadTable(table));
      table.post({ cmd: 'props', rel: relPath }, ({ props: properties }) =>
        askProperties(
          { rel: relPath, pool, fs: table.data.fs, props: properties, canRewrite: table.isZfs && relPath !== '' },
          (name, changedProperties, isRewrite) => {
            if (isRewrite) {
              table.post({ cmd: 'rewrite', rel: relPath, props: JSON.stringify(changedProperties) }, (reply) =>
                runTask(table, reply, `Rewrite ${relPath}`),
              );
              return;
            }
            if (!Object.keys(changedProperties).length) {
              if (name != relPath) renameItem(name);
              return;
            }
            table.post({ cmd: 'setprops', rel: relPath, props: JSON.stringify(changedProperties) }, () => {
              table.load();
              if (name != relPath) renameItem(name);
            });
          },
        ),
      );
    },

    delete(table, relPath) {
      const problem = table.findDeleteProblem(relPath);
      if (problem) {
        showInfo(`Can't delete ${relPath} yet`, problem);
        return;
      }
      const { prev: prevName, fetched: fetchedName, snaps: snapshots } = table.items[relPath];
      const snapshotCount = Object.keys(snapshots).length;
      let text = `This deletes the ${table.kind} and all its data.`;
      if (prevName !== undefined)
        text = `This keeps the rollback of <b>${escapeHtml(prevName)}</b>: what it was before, and its ${formatCount(snapshotCount, 'snapshot')},
          are deleted.`;
      else if (fetchedName) text = `This deletes the snapshot fetched for <b>${escapeHtml(fetchedName)}</b>.`;
      else if (!table.isZfs && snapshotCount)
        text += ` Its ${formatCount(snapshotCount, 'snapshot')} ${snapshotCount == 1 ? 'stays' : 'stay'} in .snapshots, and Import Subvolume can
          bring it back from ${snapshotCount == 1 ? 'it' : 'them'}.`;
      askDelete(`Delete ${escapeHtml(relPath)}?`, text, () => table.post({ cmd: 'delete', rel: relPath }, reloadTable(table)));
    },

    deletefolder(table, relPath, snapshotName, folder) {
      const problem = table.findFolderProblem(relPath, folder);
      if (problem) {
        showInfo(`Can't delete ${folder}`, `${problem}. Delete or move them first.`);
        return;
      }
      const text = `This deletes <b>${escapeHtml(`${table.items[relPath].mnt}/${folder}`)}</b> and everything in it. ${NO_UNDO}`;
      askDelete(`Delete folder ${escapeHtml(folder)}?`, text, () =>
        table.post({ cmd: 'deletefolder', rel: relPath, name: folder }, (reply) => {
          if (reply.task) runTask(table, reply, `Delete ${folder}`);
          else table.load();
        }),
      );
    },

    convert(table, relPath, snapshotName, folder) {
      const problem = table.findFolderProblem(relPath, folder);
      if (problem) {
        showInfo(`Can't convert ${folder}`, `${problem}. Move them out first.`);
        return;
      }
      const howText = table.isZfs
        ? 'which needs free space as big as the folder unless the pool has block cloning.'
        : 'with reflinks, which take no extra space.';
      const text = `Makes <b>${escapeHtml(folder)}</b> a ${table.kind}. Its files are copied in${table.isZfs ? ',' : ''} ${howText}
        <br><br>The folder is kept as <b>.${escapeHtml(folder)}.old-</b><i>time</i> until you delete it.`;
      askUser({ title: `Convert ${escapeHtml(folder)}?`, type: 'info', text, confirmButtonText: 'Convert' }, () =>
        table.post({ cmd: 'convert', rel: relPath, name: folder }, (reply) => runTask(table, reply, `Convert ${folder}`)),
      );
    },

    // zfs: relPath is a rewritten one.
    swap(table, relPath) {
      const oldRelPath = relPath.replace(/\.rewrite$/, '');
      const asidePath = Object.keys(table.items).find((otherPath) => table.items[otherPath].prev === oldRelPath);
      if (asidePath !== undefined) {
        showAlreadyRolledBack(oldRelPath, asidePath);
        return;
      }
      const text = `Puts <b>${escapeHtml(relPath)}</b> in the place of <b>${escapeHtml(oldRelPath)}</b>.<br><br>
        <b>Stop the Docker and VM services first.</b><br><br>
        What was written to ${escapeHtml(oldRelPath)} since the rewrite started is not in it.
        The old one is kept, unmounted, with its snapshots: Revert puts it back.`;
      askUser({ title: `Swap ${escapeHtml(oldRelPath)}?`, text, type: 'warning', confirmButtonText: 'Swap' }, () =>
        table.post({ cmd: 'swap', rel: relPath }, (reply) => {
          table.load();
          showSuccess('Swapped', reply.msg);
        }),
      );
    },

    // zfs: relPath is what the rollback or swap set aside.
    revert(table, relPath) {
      const liveRelPath = table.items[relPath].prev;
      const text = revertText(` (<b>${escapeHtml(relPath)}</b>)`);
      const options = { type: 'warning', confirmButtonText: 'Revert' };
      askUser({ ...options, title: `Revert ${escapeHtml(liveRelPath)}?`, text }, () =>
        table.post({ cmd: 'revert', rel: relPath }, (reply) => {
          table.load();
          showSuccess('Reverted', reply.msg);
        }),
      );
    },

    renamesnap(table, relPath, snapshotName) {
      askName('Rename snapshot', '', snapshotName, (name) =>
        table.post({ cmd: 'renamesnap', rel: relPath, snap: snapshotName, name }, reloadTable(table)),
      );
    },

    hold(table, relPath, snapshotName) {
      table.post({ cmd: 'hold', rel: relPath, snap: snapshotName }, reloadTable(table));
    },

    release(table, relPath, snapshotName) {
      table.post({ cmd: 'release', rel: relPath, snap: snapshotName }, reloadTable(table));
    },

    releasesent(table, relPath, snapshotName) {
      const snapshot = table.items[relPath].snaps[snapshotName];
      const targetNames = listSentTo(snapshot).join(', ');
      const isLocal = snapshot.holds.some((tag) => tag.startsWith('snapshot-browser:./'));
      const effectText = isLocal ? 'a replication to a pool here fails' : 'that sends a full copy';
      const text = `<b>${escapeHtml(snapshotName)}</b> is the last one sent to <b>${escapeHtml(targetNames)}</b>. The hold keeps it here until the next
        one is sent.<br><br>Once released, sanoid, a schedule or you can delete it. If it is gone at the next
        replication, ${effectText}.`;
      askProceed('Release for replication?', text, () =>
        table.post({ cmd: 'releasesent', rel: relPath, snap: snapshotName }, reloadTable(table)),
      );
    },

    rollback(table, relPath, snapshotName) {
      const item = table.items[relPath];
      const asidePath = Object.keys(table.items).find((otherPath) => table.items[otherPath].prev === relPath);
      if (asidePath !== undefined) {
        showAlreadyRolledBack(relPath, asidePath);
        return;
      }
      const snapshotNames = Object.keys(item.snaps);
      const newerNames = snapshotNames.slice(snapshotNames.indexOf(snapshotName) + 1);
      const heldNames = newerNames.filter((newerName) => item.snaps[newerName].holds);
      const isForward = table.isAhead(relPath, snapshotName);
      // On a zfs pool's root it is zfs' own rollback, which deletes the newer
      // snapshots; elsewhere what is there now is kept.
      const isZfsRoot = table.isZfs && relPath === '';
      if (isZfsRoot && heldNames.length) {
        showError(`Newer snapshots are held: ${heldNames.join(', ')}. Release them first.`);
        return;
      }
      const name = escapeHtml(relPath || table.pool);
      const takenText = escapeHtml(formatTime(item.snaps[snapshotName].taken));
      const itemText = relPath === '' ? 'pool' : table.kind;
      const text = [`Replaces this ${itemText} with <b>${escapeHtml(snapshotName)}</b> from ${takenText}.`];
      if (isZfsRoot && newerNames.length) text.push(describeLostSnapshots(table, item, newerNames));
      if (isZfsRoot) text.push(`Changes made since then are lost. ${NO_UNDO}`);
      else text.push(isForward ? FORWARD_NOTE : undoText(table.data.fs));
      const actionName = isForward ? 'Fast forward' : 'Roll back';
      const title = `${actionName} ${name}?`;
      askUser({ title, text: text.join('<br><br>'), type: 'warning', confirmButtonText: actionName }, () =>
        table.post({ cmd: 'rollback', rel: relPath, snap: snapshotName, forward: isForward ? 1 : '' }, (reply) => {
          table.load();
          showSuccess(isForward ? 'Fast-forwarded' : 'Rolled back', reply.msg);
        }),
      );
    },

    deletesnap(table, relPath, snapshotName) {
      const snapshot = table.items[relPath].snaps[snapshotName];
      const sentTargets = listSentTo(snapshot);
      if (sentTargets.length) {
        const targetNames = sentTargets.join(', ');
        showError(`This snapshot is held as the last one sent to ${targetNames}: release that first (the lock by its name).`);
        return;
      }
      if (snapshot.holds) {
        showError('This snapshot is held: release it first.');
        return;
      }
      const warningText = snapshot.base
        ? `This is the newest snapshot shared with <b>${escapeHtml(snapshot.base.join(', '))}</b>. ${BASE_WARNING}<br>
          Do not delete it until you are sure.`
        : table.page.remoteWarning([table]);
      const title = snapshot.base ? 'Delete replication base?' : 'Delete snapshot?';
      const text = [`${escapeHtml(relPath || table.pool)} @ ${escapeHtml(snapshotName)}`, warningText].filter(Boolean).join('<br><br>');
      askProceed(title, text, () => table.post({ cmd: 'deletesnap', rel: relPath, snap: snapshotName }, reloadTable(table)));
    },
  };

  // What a rollback of a zfs pool's root to an older snapshot deletes.
  function describeLostSnapshots(table, item, newerNames) {
    const baseNames = newerNames.filter((newerName) => item.snaps[newerName].base);
    const verbText = baseNames.length > 1 ? 'are replication bases' : 'is a replication base';
    const warningText = baseNames.length
      ? `<b>${baseNames.map(escapeHtml).join(', ')}</b> ${verbText}. ${BASE_WARNING}`
      : table.page.remoteWarning([table]);
    const deletedText = `zfs also deletes the ${formatCount(newerNames.length, 'newer snapshot')}:<br>${listNames(newerNames)}`;
    return [deletedText, warningText].filter(Boolean).join('<br><br>');
  }

  window.sbPoolActions = actions;
  Object.assign(sb, { BASE_WARNING, NO_UNDO, listNames, showFailures });
})();
