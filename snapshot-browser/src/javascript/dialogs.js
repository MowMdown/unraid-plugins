// The popups that both the pool tables (pools.js) and the file browser
// (browse.js) open: pick a snapshot, take one, restore, replicate.
(() => {
  const {
    escapeHtml,
    makeOption,
    poolName,
    baseName,
    itemKind,
    itemLabel,
    padTwo,
    formatDay,
    formatStamp,
    showInfo,
    askUser,
    postCommand,
  } = sb;

  // ---- Snapshot picker ----
  // Source, Date, then the snapshot, so a long list narrows down. Days come from when a snapshot was made, not
  // its name. snapshots: [{key, name, pool, taken, here}], here its name on this pool.

  // The pools in list, this one first.
  function listSourcePools(snapshots, localPool) {
    const pools = [...new Set(snapshots.map((snapshot) => snapshot.pool))];
    return pools.sort((a, b) => (a != localPool) - (b != localPool) || a.localeCompare(b));
  }
  // "All", then each of the days (one for each snapshot) with how many snapshots it has.
  function dayOptions(days) {
    const counts = {};
    days.forEach((dayText) => (counts[dayText] = (counts[dayText] || 0) + 1));
    return (
      makeOption('', 'All') +
      Object.keys(counts)
        .map((dayText) => makeOption(dayText, `${dayText} (${counts[dayText]})`))
        .join('')
    );
  }

  const pickRow = (label, id, options = '') => `<tr><td>${label}:</td><td><select id="${id}">${options}</select></td></tr>`;
  function pickerHtml(snapshots, localPool) {
    const pools = listSourcePools(snapshots, localPool).map((pool) => makeOption(pool, poolName(pool)));
    return `<table class="sb-pick">
      ${pickRow('Source', 'sb-src', pools.join(''))}
      ${pickRow('Date', 'sb-day')}
      ${pickRow('Snapshot', 'sb-opt')}
      </table><p id="sb-awaynote"></p>`;
  }
  // The key of the snapshot picked.
  const pickedKey = () => $('#sb-opt').val();

  // Call once the popup with pickerHtml(snapshots) is open.
  function bindPicker(snapshots, localPool) {
    const newestFirst = [...snapshots].sort((a, b) => b.taken - a.taken);
    const listOfSource = () => newestFirst.filter((snapshot) => snapshot.pool == $('#sb-src').val());
    const fillDays = () => {
      $('#sb-day').html(dayOptions(listOfSource().map((snapshot) => formatDay(snapshot.taken))));
      fillSnapshots();
    };
    const fillSnapshots = () => {
      const pickedDay = $('#sb-day').val();
      const shownSnapshots = listOfSource().filter((snapshot) => !pickedDay || formatDay(snapshot.taken) == pickedDay);
      $('#sb-opt').html(
        shownSnapshots.map((snapshot) => makeOption(snapshot.key, `${snapshot.name} (${formatStamp(snapshot.taken)})`)).join(''),
      );
      showNote();
    };
    // A copy on another pool is received back here first, unless this pool
    // already has it under another name: say which.
    const showNote = () => {
      const snapshot = snapshots.find((item) => item.key == pickedKey());
      const text = snapshot?.here
        ? `This pool already has this snapshot as <b>${escapeHtml(snapshot.here)}</b>: that copy is used.`
        : `This snapshot is on <b>${escapeHtml(poolName(snapshot?.pool))}</b>: it is copied back to this pool first.`;
      $('#sb-awaynote')
        .toggle(!!snapshot && snapshot.pool != localPool)
        .html(text);
    };
    $('#sb-src').off('change').on('change', fillDays);
    $('#sb-day').off('change').on('change', fillSnapshots);
    $('#sb-opt').off('change').on('change', showNote);
    fillDays();
  }

  // ---- Roll back ----

  // A rollback keeps the version there now: zfs moves it aside, btrfs saves it
  // as a snapshot, newer than the one gone back to.
  const undoText = (fs) =>
    fs == 'zfs'
      ? 'This dataset is moved aside. Use <b>Revert</b> to undo this change.'
      : 'This subvolume is saved as a snapshot. Use <b>Fast forward</b> to undo this change.';
  // btrfs only: a fast forward saves nothing.
  const FORWARD_NOTE = 'Changes made to this subvolume are not saved. <b>This cannot be undone.</b>';
  // zfs: the snapshots taken since are of the rolled back version, so they go with it. whichText: what it goes
  // back to, when that is said.
  const revertText = (whichText = '') =>
    `Puts this dataset back to how it was before the rollback or swap${whichText}.<br><br>
      Changes and snapshots made since then are lost. <b>This cannot be undone.</b>`;
  // zfs: one rollback at a time (zfsCheckRollback in zfs_actions.go).
  const showAlreadyRolledBack = (relPath, prevName) =>
    showInfo(`${baseName(relPath)} is already rolled back`, `Revert it first, or delete ${baseName(prevName)} to keep it as it is.`);

  // ---- Add a subvolume or dataset ----

  // What can be added on pools ([[pool, fs]]), btrfs, zfs or both.
  function addableKind(pools) {
    const kinds = new Set(pools.map(([, fs]) => itemKind(fs)));
    if (kinds.size > 1) return 'Dataset/Subvol';
    return kinds.has('dataset') ? 'Dataset' : 'Subvolume';
  }
  // Asks for a name, and which of pools when there are more, creates it and gives onAdded the pool.
  function askAdd(pools, onAdded) {
    const [[firstPool]] = pools;
    const isOnePool = pools.length == 1;
    const kind = addableKind(pools);
    const isMixed = kind == 'Dataset/Subvol';
    const options = pools.map(([pool, fs]) => makeOption(pool, poolName(pool) + (isMixed ? ` (${fs})` : '')));
    const poolWord = pools.every(([pool]) => /^disk\d+$/.test(pool)) ? 'Disk' : 'Pool';
    const poolHtml = isOnePool
      ? `On <b>${escapeHtml(poolName(firstPool))}</b>.`
      : `${poolWord}: <select id="sb-target">${options.join('')}</select>`;
    const text = `${poolHtml}<br><br>Name, relative to the ${poolWord.toLowerCase()} (use / to nest)`;
    askUser({ title: `Add ${kind}`, type: 'input', confirmButtonText: 'Add', text }, (typedText) => {
      const name = typedText.trim();
      const pool = isOnePool ? firstPool : $('#sb-target').val();
      if (name) postCommand({ cmd: 'create', pool, name }, () => onAdded(pool));
    });
  }

  // ---- Take a snapshot ----

  // The name a blank box gets on the server, shown as a hint.
  function manualName() {
    const date = new Date();
    const dateText = [date.getFullYear(), padTwo(date.getMonth() + 1), padTwo(date.getDate())].join('');
    return `manual_${dateText}-${[date.getHours(), date.getMinutes(), date.getSeconds()].map(padTwo).join('')}`;
  }
  const checkbox = (id, text, isChecked) => `<label><input type="checkbox" id="${id}"${isChecked ? ' checked' : ''}> ${text}</label>`;
  // Asks for a name (blank for manual_<time>), whether nested ones go too, and on btrfs read-only or writable.
  // The name has its own box: a popup with an input would style the checkboxes as text boxes.
  function askSnapshot({ title, intro = '', fss: filesystems }, onSnapshot) {
    const hasZfs = filesystems.includes('zfs');
    const hasBtrfs = filesystems.includes('btrfs');
    const nestedText = hasZfs && hasBtrfs ? 'nested datasets and subvolumes' : hasZfs ? 'child datasets' : 'nested subvolumes';
    const text = `${intro}Name
      <input type="text" id="sb-name" class="swal-input-show sb-name" placeholder="${manualName()}">
      <div class="sb-snapopts">${checkbox('sb-kids', `Include ${nestedText}`)}
      ${hasBtrfs ? checkbox('sb-ro', `Read-only${hasZfs ? ' (btrfs)' : ''}`, true) : ''}</div>`;
    askUser({ title, text, confirmButtonText: 'Snapshot' }, () => {
      const isTicked = (id) => ($(id).prop('checked') ? 1 : '');
      onSnapshot({
        name: ($('#sb-name').val() || '').trim(),
        recursive: isTicked('#sb-kids'),
        readonly: isTicked('#sb-ro'),
      });
    });
    setTimeout(() => $('#sb-name').focus(), 50);
  }

  // ---- Import Subvolume, Clone Dataset: one with only snapshots here ----

  // Makes a writable one from one of snapshots; gives onCreate the key of the snapshot and, on zfs, the new
  // name. placeText: where it is created on btrfs; name: the one offered on zfs.
  function askCreate({ rel: relPath, pool, fs, place: placeText, list: snapshots, name = `${relPath}_restored` }, onCreate) {
    const isZfs = fs == 'zfs';
    const text = `Makes a writable ${itemKind(fs)} on <b>${escapeHtml(poolName(pool))}</b> from the snapshot below.
      Its snapshots are left as they are, so a replication into them keeps working.
      <br><br>${pickerHtml(snapshots, pool)}`;
    const commonOptions = { customClass: 'sb-pickw', confirmButtonText: isZfs ? 'Clone' : 'Import' };
    if (isZfs) {
      const aboutText = `New dataset name (it is a zfs clone: the snapshot cannot be pruned while the clone exists,
        until you run <b>zfs promote</b> on it):`;
      askUser(
        {
          ...commonOptions,
          title: `Clone ${escapeHtml(relPath)}?`,
          type: 'input',
          inputValue: name,
          text: text + aboutText,
        },
        (typedText) => {
          const snapshotName = pickedKey();
          if (typedText.trim()) onCreate(snapshotName, typedText.trim());
        },
      );
    } else {
      const aboutText = `It is created at <b>${escapeHtml(placeText)}</b>.`;
      const title = `Import ${escapeHtml(itemLabel(fs, relPath))}?`;
      askUser({ ...commonOptions, title, type: 'info', text: text + aboutText }, () => onCreate(pickedKey()));
    }
    bindPicker(snapshots, pool);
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
  function findHint(fs, name, value) {
    if (name != 'readonly') return HINTS[name]?.[value];
    if (value == 'off') return 'read-write';
    return fs == 'zfs' ? 'writes fail (EROFS), zfs receive still works' : 'ro subvolume, writes fail (EROFS)';
  }

  // Asks for the name (not of the pool itself) and the properties [{name, value, now, options}]: '' is not set
  // here, and now what it is then. Gives onSave the name, what was changed, and whether to rewrite.
  function askProperties({ rel: relPath, pool, fs, props: properties, canRewrite }, onSave) {
    const unsetText = fs == 'btrfs' ? 'mount default' : relPath === '' ? 'default' : 'inherit';
    const propertySelect = ({ name, value, now: inheritedValue, options }) => {
      const shown = (choice) => {
        const effectiveValue = choice || (value === '' ? inheritedValue : '');
        const text = choice || (effectiveValue ? `${unsetText} (${effectiveValue})` : unsetText);
        const hintText = effectiveValue && findHint(fs, name, effectiveValue);
        return hintText ? `${text} \u2013 ${hintText}` : text;
      };
      return `<select data-prop="${escapeHtml(name)}">${options.map((choice) => makeOption(choice, shown(choice), choice === value)).join('')}</select>`;
    };
    const rows = properties.map((property) => `<tr><td>${escapeHtml(property.name)}:</td><td>${propertySelect(property)}</td></tr>`);
    const nameBox = `<input type="text" id="sb-name" class="swal-input-show sb-name" value="${escapeHtml(relPath)}">`;
    if (relPath !== '') rows.unshift(`<tr><td title="Relative to the pool">name:</td><td>${nameBox}</td></tr>`);
    const lateNames = fs == 'btrfs' ? 'compression and copy-on-write' : 'compression and recordsize';
    const text = `<div class="sb-props"><table class="sb-pick">${rows.join('')}</table></div>
      Changes to ${lateNames} only apply to files written from now on.
      ${canRewrite ? `<div class="sb-snapopts">${checkbox('sb-rewrite', 'Rewrite: Copy all data into a new dataset with the selected properties.<br>After Swap, the existing dataset is renamed and unmounted. Use Revert to swap back.')}</div>` : ''}`;
    askUser({ title: escapeHtml(relPath || poolName(pool)), text, customClass: 'sb-pickw', confirmButtonText: 'Apply' }, () => {
      const changedProperties = {};
      properties.forEach(({ name, value }) => {
        const pickedValue = $(`.sweet-alert select[data-prop="${name}"]`).val();
        if (pickedValue !== value) changedProperties[name] = pickedValue;
      });
      onSave(($('#sb-name').val() || '').trim() || relPath, changedProperties, !!canRewrite && $('#sb-rewrite').prop('checked'));
    });
    // A rewrite has a name of its own, and leaves this one as it is.
    $('#sb-rewrite').on('change', (event) => {
      $('#sb-name').prop('disabled', event.target.checked);
      if (event.target.checked) $('#sb-name').val(relPath);
    });
  }

  // ---- Replicate ----

  // Asks where to: a pool of the same kind here (targets) or on a remote server. snapshotName: send this one
  // instead of taking a new one. Gives onSend the target and how it shows.
  function askReplicate({ rel: relPath, snap: snapshotName, fs, targets }, onSend) {
    postCommand({ cmd: 'remotetargets', fs }, (reply) => {
      const remoteTargets = reply.targets || {};
      const remoteNames = Object.keys(remoteTargets);
      if (!targets.length && !remoteNames.length) {
        showInfo('Nowhere to replicate to', 'No pool of the same kind here or on a remote server.');
        return;
      }
      const options =
        targets.map((target) => makeOption(target, poolName(target))).join('') +
        (remoteNames.length
          ? `<optgroup label="Remote Servers">${remoteNames.map((target) => makeOption(target, remoteTargets[target])).join('')}</optgroup>`
          : '');
      const placeText =
        fs == 'zfs'
          ? `<b>&lt;pool&gt;/${escapeHtml(relPath)}</b> (read-only, not mounted)`
          : `<b>/mnt/&lt;pool&gt;/.snapshots/${escapeHtml(relPath)}</b>`;
      const describePlace = (target) => (target.startsWith('remote:') ? `${placeText} on that server` : placeText);
      const howText = snapshotName ? 'Sends this snapshot, and any autosnaps not sent yet, to:' : 'Takes a new snapshot and sends it to:';
      const afterText =
        snapshotName && !/^(autosnap|base)_/.test(snapshotName)
          ? 'Schedules never prune it there: it stays until you delete it.'
          : 'Future replications only send the incremental changes.';
      askUser(
        {
          title: `Replicate ${escapeHtml(snapshotName ? `${relPath} @ ${snapshotName}` : relPath)}`,
          customClass: snapshotName ? 'sb-pickw' : '',
          type: 'info',
          confirmButtonText: 'Replicate',
          text: `${howText}<br><span id="sb-where">${describePlace(targets[0] ?? remoteNames[0])}</span><br>${afterText}<br><br>
            Target: <select id="sb-target">${options}</select>`,
        },
        () => {
          const target = $('#sb-target').val();
          onSend(target, remoteTargets[target] || target);
        },
      );
      $('#sb-target').on('change', (event) => $('#sb-where').html(describePlace(event.target.value)));
    });
  }

  Object.assign(sb, { listSourcePools, dayOptions, pickRow, pickerHtml, pickedKey, bindPicker });
  Object.assign(sb, { addableKind, askAdd });
  Object.assign(sb, {
    askSnapshot,
    askCreate,
    askProperties,
    askReplicate,
    undoText,
    FORWARD_NOTE,
    revertText,
    showAlreadyRolledBack,
  });
})();
