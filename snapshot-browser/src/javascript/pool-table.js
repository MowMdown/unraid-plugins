// One pool's rows in the snapshot tables: its subvolumes or datasets as a tree, each with its snapshots in
// groups. What the icons do is in pool-actions.js, the toolbar in pools.js.
(() => {
  const {
    escapeHtml,
    makeIcon,
    formatCount,
    poolName,
    placeName,
    baseName,
    itemKind,
    notHereText,
    createText,
    formatSize,
    formatDay,
    formatDayName,
    formatTime,
  } = sb;
  const { browseLink, postCommand } = sb;

  // Holds of the replication, on the last autosnap sent to a remote server:
  // snapshot-browser:<server>/<pool>, or ./<pool> for one here (zfs.go).
  const SENT_HOLD = /^snapshot-browser:(?=[^/]+\/)/;
  // The period in an autosnap_ name, or that of a held btrfs one (hold_) or a base (base_):
  // h, d... in this plugin's, hourly, daily... in sanoid's.
  const PERIODS = { f: 'Frequent', h: 'Hourly', d: 'Daily', w: 'Weekly', m: 'Monthly', y: 'Yearly' };
  const LONG_PERIODS = {
    frequent: 'f',
    frequently: 'f',
    hourly: 'h',
    daily: 'd',
    weekly: 'w',
    monthly: 'm',
    yearly: 'y',
  };

  // A base on btrfs: base_<time>_<period>_<pool>[+<pool>], hold_... while held (btrfs.go).
  const BASE_NAME = /^(?:base|hold)_\d{8}-\d{6}_([a-z]+)_(.+)$/;

  function intervalName(snapshotName) {
    if (/^syncoid_/.test(snapshotName)) return 'Syncoid';
    const match = /^(?:autosnap|hold)_[\d:_-]+_([a-z]+)$/.exec(snapshotName) || BASE_NAME.exec(snapshotName);
    return match ? PERIODS[LONG_PERIODS[match[1]] || match[1]] || '' : '';
  }
  // The counts a policy keeps, as "24H 7D 4W 3M 5N" (N: the newest, of any kind), and in words for the tooltip.
  const listKept = (policy) => Object.entries(policy.keep).filter(([, number]) => number > 0);
  const policyText = (policy) =>
    listKept(policy)
      .map(([period, number]) => `${number}${(LONG_PERIODS[period] || 'n').toUpperCase()}`)
      .join(' ') || 'none';
  // The most it keeps: the newest are among the others, or more than those.
  const policyTotal = ({ keep: { newest = 0, ...periods } }) =>
    Math.max(
      newest,
      Object.values(periods).reduce((sum, number) => sum + number, 0),
    );
  function policyTitle({ name, off: isOff, by: managedBy, prune: isPruned, ...policy }) {
    const countTexts = listKept(policy).map(([period, number]) => `${number} ${period}`);
    if (managedBy) {
      const noteText = isOff ? '. Nothing is taken or deleted' : isPruned ? '' : '. Nothing is deleted (autoprune is off)';
      return `Sanoid (${name}): keeps ${countTexts.join(', ') || 'none'}${noteText}`;
    }
    return `Policy ${name}: keeps ${countTexts.join(', ') || 'none'}${isOff ? '. The schedule is off: nothing is taken or deleted' : ''}`;
  }

  // zfs gives it in bytes: 131072 is 128K.
  const recordsizeText = (bytes) => (bytes >= 1 << 20 ? `${bytes / (1 << 20)}M` : bytes >= 1024 ? `${bytes / 1024}K` : bytes);
  // The remote servers' pools a snapshot is held for.
  const listSentTo = (snapshot) =>
    (snapshot.holds || []).filter((tag) => SENT_HOLD.test(tag)).map((tag) => tag.replace(SENT_HOLD, '').replace(/^\.\//, ''));
  const listOtherHolds = (snapshot) => (snapshot.holds || []).filter((tag) => !SENT_HOLD.test(tag));

  // A ghost row is received, or a btrfs subvolume deleted here: then some of its
  // snapshots were taken here.
  const isReceived = (item) => Object.values(item.snaps).every((snapshot) => snapshot.recv);

  const directionHtml = (text, title = '') => `<span class="sb-dir"${title && ` title="${escapeHtml(title)}"`}>${escapeHtml(text)}</span>`;
  const LEFT = '\u2190';
  const RIGHT = '\u2192';

  const byName = (a, b) => a.localeCompare(b);
  const lockIcon = (item) => (item.ro ? ` ${makeIcon('lock', 'title="Read-only" style="opacity:.7"')}` : '');
  const actionLink = (name, iconName, title, className = '') =>
    `<a data-a="${name}"${className && ` class="${className}"`} title="${escapeHtml(title)}">${makeIcon(iconName)}</a>`;
  // An icon is always in the slot of its kind, so they line up from row to row. main: snapshot, create here,
  // hold or convert. back: roll back, fast forward or revert.
  const SLOTS = ['browse', 'main', 'send', 'rename', 'delete', 'back'];
  const checkbox = (className, attrs, isChecked, title = '') =>
    `<td class="sb-cb"><input type="checkbox" class="${className}" ${attrs}${isChecked ? ' checked' : ''}` +
    `${title && ` title="${title}"`}></td>`;

  const INDENT = 22;
  // The columns after Name and Replication. Main has Free, as its own rows, and
  // no filesystem, which those show.
  const COLUMNS = ['interval', 'fs', 'type', 'used', 'snaps', 'created', 'actions'];
  const MAIN_COLUMNS = ['interval', 'type', 'snaps', 'created', 'actions', 'used', 'free'];

  // By day in the current week (from Sunday), then by month in this year, by quarter in the past one, then by
  // year. A group's key is its day, "month <2026-12>", "quarter <its first month>" or "year <2024>".
  function findGroup(time) {
    if (!time) return '';
    const today = new Date();
    const sunday = new Date(today.getFullYear(), today.getMonth(), today.getDate() - today.getDay(), 12);
    if (formatDay(time) >= formatDay(sunday / 1000)) return formatDay(time);
    const [year, month] = formatDay(time).split('-');
    const yearsAgo = today.getFullYear() - year;
    if (yearsAgo < 1) return `month ${year}-${month}`;
    return yearsAgo == 1 ? `quarter ${year}-${sb.padTwo(month - ((month - 1) % 3))}` : `year ${year}`;
  }
  // What a group is called; a quarter by its months: "Oct \u2013 Dec 2025".
  function groupName(group) {
    const [kind, period] = group.split(' ');
    const [year, month] = (period || '').split('-');
    const formatMonth = (monthNumber, format) => new Date(year, monthNumber - 1, 1, 12).toLocaleDateString(undefined, format);
    if (kind == 'year') return period;
    if (kind == 'month') return formatMonth(month, { month: 'long', year: 'numeric' });
    if (kind != 'quarter') return formatDayName(group);
    return `${formatMonth(month, { month: 'short' })} \u2013 ${formatMonth(+month + 2, { month: 'short', year: 'numeric' })}`;
  }

  const textMeasure = document.createElement('canvas').getContext('2d');

  // page is what the tables share: {multi, changed(), destructive(isOn), columnWidths()} and trackRemotes()
  // below, see pools.js and main.js. Main also has brief (its columns, no pool row), bars and array.
  class PoolTable {
    constructor($body, pool, index, page) {
      this.columns = page.brief ? MAIN_COLUMNS : COLUMNS;
      Object.assign(this, { $body, pool, page });
      this.reloadName = `sbReload${index}`;
      this.data = null; // the server's list (showPoolTable in main.go)
      this.isLoading = false;
      // Expanded rows. Pools start expanded; everything under them collapsed.
      this.openRows = new Set(['']);
      this.pickedSnapshots = new Set(); // selected snapshots, see makeKey
      this.pickedItems = new Set(); // selected subvolumes/datasets, by rel
      // Unraid's task window calls this when a task finishes.
      window[this.reloadName] = () => this.load();
      this.bindEvents();
      this.load();
      // The Name width is measured with the page font, which may still be loading on a first visit: draw again
      // once it is in.
      const redraw = () => this.data && this.render();
      document.fonts?.ready.then(redraw);
      document.fonts?.addEventListener('loadingdone', redraw);
    }

    // ---- Data ----

    get isZfs() {
      return this.data?.fs == 'zfs';
    }
    get kind() {
      return itemKind(this.data?.fs);
    }
    get items() {
      return this.data?.items || {};
    }
    get canReplicate() {
      return this.data.targets.length > 0 || this.hasRemotes;
    }
    get hasRemotes() {
      return Object.keys(this.data?.remotes || {}).length > 0;
    }

    post(args, onReply, options) {
      sb.postCommand({ ...args, pool: this.pool }, onReply, options);
    }
    // isQuiet (Auto-refresh): no loading logo or error popups, one at a time.
    load(isQuiet = false) {
      if (isQuiet && this.isLoading) return;
      this.isLoading = isQuiet;
      // Show folders, kept in this browser (off unless turned on).
      const isShowingFolders = localStorage.getItem('sbFolders') === '1' ? 1 : '';
      const showData = (data) => {
        this.data = data;
        this.markRemoteBases();
        this.page.destructive(data.destructive);
        this.render();
        if (!isQuiet) this.page.askRemotes();
      };
      const options = { quiet: isQuiet, always: () => (this.isLoading = false) };
      if (isQuiet) options.failed = () => {};
      this.post({ cmd: 'list', folders: isShowingFolders }, showData, options);
    }

    // Puts the bases found on remote servers into the snapshots: remote says where one is the base, base0 its
    // bases here alone. A target that is away can't be seen, but its base says so in its name.
    markRemoteBases() {
      const basesByPath = this.page.remoteBases()[this.pool] || {};
      Object.entries(this.items).forEach(([relPath, item]) => {
        Object.entries(item.snaps).forEach(([snapshotName, snapshot]) => {
          if (!('base0' in snapshot)) snapshot.base0 = snapshot.base;
          const remotePools = basesByPath[relPath]?.[snapshotName];
          const knownPools = [...(snapshot.base0 || []), ...(remotePools || [])];
          const namedPools = snapshot.recv ? [] : BASE_NAME.exec(snapshotName)?.[2].split('+') || [];
          const allPools = knownPools.concat(namedPools.filter((pool) => !knownPools.some((place) => baseName(place) == pool)));
          snapshot.base = allPools.length ? allPools : undefined;
          snapshot.remote = remotePools;
        });
      });
    }
    // Called when the remote servers have answered.
    remotesChanged() {
      if (!this.data) return;
      this.markRemoteBases();
      this.render();
    }

    // Opens these rows, and on btrfs the folders of their snapshots: with Relative on, only the pool's own are
    // under .snapshots.
    expand(relPaths) {
      relPaths.forEach((relPath) => this.openRows.add(relPath).add(`snaps:${relPath}`));
      if (!this.isZfs && (!this.isRelative || relPaths.includes(''))) this.openRows.add('.snapshots');
    }

    // ---- Selection ----

    static makeKey(relPath, snapshotName) {
      return `${relPath}\n${snapshotName}`;
    }
    static splitKey(key) {
      const i = key.indexOf('\n');
      return { rel: key.slice(0, i), snap: key.slice(i + 1) };
    }
    isSelected(relPath, snapshotName) {
      return this.pickedSnapshots.has(PoolTable.makeKey(relPath, snapshotName));
    }
    select(relPath, snapshotNames, isOn) {
      snapshotNames.forEach((snapshotName) => this.pickedSnapshots[isOn ? 'add' : 'delete'](PoolTable.makeKey(relPath, snapshotName)));
    }
    // All of one's snapshots, those under a collapsed row too.
    selectSnapshots(relPath, isOn) {
      this.select(relPath, Object.keys(this.items[relPath].snaps), isOn);
    }
    // A subvolume/dataset, with its snapshots. Those are selected one by one, so
    // one can be left out, and one taken later isn't selected.
    selectItem(relPath, isOn) {
      this.pickedItems[isOn ? 'add' : 'delete'](relPath);
      this.selectSnapshots(relPath, isOn);
    }
    isAllSelected(relPath) {
      const snapshotNames = Object.keys(this.items[relPath].snaps);
      return snapshotNames.length > 0 && snapshotNames.every((snapshotName) => this.isSelected(relPath, snapshotName));
    }
    // A live one here: not a received copy, one a rollback set aside or the
    // .snapshots row.
    isSelectable(relPath) {
      const item = this.items[relPath];
      return !item.store && !item.recv && item.prev === undefined;
    }
    selectAll(isOn) {
      this.pickedSnapshots.clear();
      this.pickedItems.clear();
      if (!this.data) return;
      Object.keys(isOn ? this.items : {}).forEach((relPath) => {
        if (this.isSelectable(relPath)) this.selectItem(relPath, true);
        else this.selectSnapshots(relPath, true);
      });
      this.render();
    }
    dropMissing() {
      this.pickedSnapshots.forEach((key) => {
        const { rel: relPath, snap: snapshotName } = PoolTable.splitKey(key);
        if (!this.items[relPath]?.snaps[snapshotName]) this.pickedSnapshots.delete(key);
      });
      this.pickedItems.forEach((relPath) => {
        if (!this.items[relPath] || !this.isSelectable(relPath)) this.pickedItems.delete(relPath);
      });
    }
    // What Prune deletes: the snapshots whose own box is ticked, no others.
    listPicked() {
      return [...this.pickedSnapshots].map(PoolTable.splitKey);
    }
    countItems() {
      const relPaths = Object.keys(this.items);
      return {
        snaps: this.pickedSnapshots.size,
        vols: this.pickedItems.size,
        allSnaps: relPaths.reduce((sum, relPath) => sum + Object.keys(this.items[relPath].snaps).length, 0),
        allVols: relPaths.filter((relPath) => this.isSelectable(relPath)).length,
      };
    }

    // ---- Layout ----

    // Works out the tree: which rows go under which, and where the snapshots of each are drawn.
    buildTree() {
      const items = this.items;
      const isBtrfs = this.data.fs == 'btrfs';
      // Relative (btrfs; on unless turned off in this browser): each subvolume's snapshots nest under it;
      // .snapshots keeps only the pool's own.
      this.isRelative = isBtrfs && localStorage.getItem('sbNest') !== '0';
      if (this.isRelative && !Object.keys(items['']?.snaps || {}).length) delete items['.snapshots'];
      else if (this.data.store) items['.snapshots'] ??= { used: null, snaps: {}, mnt: this.data.store, store: true };
      this.children = {};
      Object.keys(items).forEach((relPath) => (this.children[relPath] = []));
      Object.keys(items)
        .filter((relPath) => relPath !== '')
        .forEach((relPath) => this.children[this.listedParent(relPath)].push(relPath));
      Object.values(this.children).forEach((childPaths) => childPaths.sort(byName));
      // One pool alone never collapses; on the all-pools page it does.
      if (!this.page.multi) this.openRows.add('');
      // The pool row's depth. Main has a row of its own for the pool, so ours is
      // only for its own snapshots; without it the rest starts at the left.
      const hasOwnSnapshots = !this.isInStore('') && Object.keys(items['']?.snaps || {}).length;
      this.rootDepth = this.page.brief && !this.page.multi && !hasOwnSnapshots ? -1 : 0;
    }
    // The nearest ancestor that has a row; '' is the pool root.
    listedParent(relPath) {
      do relPath = sb.parentPath(relPath);
      while (relPath !== '' && !this.items[relPath]);
      return relPath;
    }
    // On btrfs, snapshots show where they live: under .snapshots, not under
    // their subvolume, unless Relative is on (then only the pool's own do).
    isInStore(relPath) {
      if (this.data.fs != 'btrfs' || !this.items['.snapshots']) return false;
      return !this.isRelative || relPath === '';
    }

    // ---- Rows ----

    render() {
      this.dropMissing();
      this.buildTree();
      this.rows = [];
      this.drawItem('', this.rootDepth, null);
      this.$body.html(this.rows.join(''));
      this.measureColumns();
      this.page.changed();
    }

    caretIcon(key, canOpen) {
      if (!canOpen) return `${makeIcon('square-o', 'style="visibility:hidden"')} `;
      return `${makeIcon(`${this.openRows.has(key) ? 'minus' : 'plus'}-square-o`)} `;
    }

    // Adds the row of a subvolume/dataset (or .snapshots) and, when it is expanded, everything under it.
    drawItem(relPath, depth, parentPath) {
      const item = this.items[relPath];
      const folders = this.data.folders?.[relPath] || [];
      // btrfs: .snapshots lists each subvolume's folder, then its snapshots.
      const storedPaths = item.store ? this.listStoredPaths() : [];
      const shownCount = this.isInStore(relPath) || item.store ? 0 : Object.keys(item.snaps).length;
      const canOpen = this.children[relPath].length + folders.length + storedPaths.length + shownCount > 0;
      if (depth >= 0) this.rows.push(this.itemRow(relPath, depth, parentPath, canOpen, storedPaths));
      if (!this.openRows.has(relPath)) return;

      storedPaths.forEach((storedPath) => this.drawStored(storedPath, depth + 1));
      if (!this.isInStore(relPath)) this.drawSnapshots(relPath, depth + 1);
      this.children[relPath].forEach((childPath) => this.drawItem(childPath, depth + 1, relPath));
      folders.sort(byName).forEach((folder) => this.rows.push(this.folderRow(relPath, folder, depth + 1)));
    }
    listStoredPaths() {
      const items = this.items;
      const isStored = (relPath) => !items[relPath].store && this.isInStore(relPath) && Object.keys(items[relPath].snaps).length > 0;
      return Object.keys(items).filter(isStored).sort();
    }

    // Builds one table row; what is left out stays an empty cell.
    buildRow(attrs, cells) {
      const { check = '<td class="sb-cb"></td>', toggles = false, depth, name, repl: replication = '' } = cells;
      const cellHtml = (column) => `<td${column == 'actions' ? ' class="sb-act"' : ''}>${cells[column] ?? ''}</td>`;
      return (
        `<tr ${attrs}>${check}` +
        `<td${toggles ? ' class="sb-toggle"' : ''} style="padding-left:${8 + depth * INDENT}px">${name}</td>` +
        `<td class="sb-repl">${replication}</td>${this.columns.map(cellHtml).join('')}</tr>`
      );
    }
    // The tooltip of an icon: what btrfs or zfs knows it by, and on zfs a dataset's properties and the tags
    // that hold a snapshot.
    idsTitle({ uuids, holds = [], props: properties = {} }) {
      if (!uuids) return '';
      const idNames = this.isZfs ? ['GUID'] : ['UUID', 'Parent UUID', 'Received UUID'];
      const lines = idNames.map((name, i) => `${name}: ${uuids[i] || 'none'}`);
      if (this.isZfs) lines.push(...holds.map((tag) => `Tag: ${tag}`));
      const formatProperty = (name, value) => (name == 'recordsize' ? recordsizeText(value) : value);
      lines.push(
        ...Object.entries(properties)
          .map(([name, value]) => `${name}: ${formatProperty(name, value)}`)
          .sort(),
      );
      return `title="${escapeHtml(lines.join('\n'))}"`;
    }
    itemRow(relPath, depth, parentPath, canOpen, storedPaths) {
      const item = this.items[relPath];
      const isRoot = relPath === '';
      // A drive under /mnt/disks (Unassigned Devices) shows by its own name.
      const name = isRoot ? baseName(this.pool) : parentPath === '' ? relPath : relPath.slice(parentPath.length + 1);
      const fromText = item.recv ? this.receivedFrom(relPath) : '';
      const attrs = `data-rel="${escapeHtml(relPath)}"`;
      const canCollapse = !isRoot || this.page.multi;
      let check = checkbox('sb-vol', attrs, this.pickedItems.has(relPath), 'Select it and all its snapshots');
      if (item.store) check = undefined;
      else if (!this.isSelectable(relPath)) check = checkbox('sb-grp', attrs, this.isAllSelected(relPath), 'Select all its snapshots');
      // The pool row counts every snapshot on the pool, not only its own.
      const countedPaths = isRoot ? Object.keys(this.items) : item.store ? storedPaths : [relPath];
      return this.buildRow(`${attrs}${item.recv ? ` class="sb-ghost" title="${notHereText(this.data.fs)}"` : ''}`, {
        check,
        toggles: canCollapse,
        depth,
        name:
          (canCollapse ? this.caretIcon(relPath, canOpen || isRoot) : '') +
          `<span ${this.idsTitle(item)}>${makeIcon('database', 'style="color:#486dba"')} <b>${escapeHtml(name)}</b></span>${lockIcon(item)}${isRoot ? this.poolNotes() : ''}`,
        repl: fromText && (this.sentFrom(relPath) ? this.fromServer(relPath) : directionHtml(`${LEFT} ${fromText}`)),
        fs: isRoot ? this.data.fs : '',
        type: this.typeName(item, isRoot),
        used: this.usageBar(item, 'used') || this.usedText(item.used),
        free: this.usageBar(item, 'free') || formatSize(item.recv ? null : item.free, this.isZfs),
        snaps: this.snapshotCount(
          countedPaths.reduce((sum, countedPath) => sum + Object.keys(this.items[countedPath].snaps).length, 0),
          item.policy,
          isRoot,
        ),
        actions: this.itemActions(relPath),
      });
    }
    // How many snapshots there are of the most the policy keeps, over what it keeps. The pool
    // row counts those of others too, and one that is off keeps to nothing.
    snapshotCount(number, policy, isRoot) {
      if (!policy) return number;
      const mostText = isRoot || policy.off ? '' : `<span class="sb-most">/${policyTotal(policy)}</span>`;
      const className = `sb-policy${policy.off ? ' sb-off' : ''}`;
      return `<span class="sb-count">${number}${mostText}</span><span class="${className}" title="${escapeHtml(policyTitle(policy))}">${policyText(policy)}</span>`;
    }
    typeName(item, isRoot) {
      if (isRoot) return this.pool.includes('/') ? 'Drive' : this.page.array ? 'Disk' : 'Pool';
      if (item.fetched) return '<span title="Fetched from a remote server">Fetched</span>';
      if (item.recv) return isReceived(item) ? 'Received' : 'Deleted';
      if (item.prev !== undefined) return `<span title="${escapeHtml(item.prev)} before a rollback or swap">Rollback</span>`;
      return this.isZfs ? 'Dataset' : 'Subvolume';
    }

    iconSlots(icons) {
      return SLOTS.map((slot) => `<span>${icons[slot] || ''}</span>`).join('');
    }
    itemActions(relPath) {
      const item = this.items[relPath];
      const isRoot = relPath === '';
      const isSetAside = item.prev !== undefined;
      // An orphan opens its folder in .snapshots, with those it is restored from.
      const isStored = item.orphan && this.data.store;
      const icons = { browse: browseLink(item.mnt || (isStored ? `${this.data.store}/${relPath}` : null)) };
      // A received copy only has Import Subvolume, or on zfs Clone Dataset and Delete: changing it would break
      // the next incremental receive. A zfs one a rollback set aside is only reverted to or deleted.
      const isLive = !item.store && !item.recv && !isSetAside;
      if (item.recv && Object.keys(item.snaps).length) icons.main = actionLink('restorevol', 'plus', createText(this.data.fs));
      if (isLive) icons.main = actionLink('snapshot', 'camera', 'Snapshot');
      // The pool itself is never sent: what is next to its camera is free.
      if (isRoot && this.data.quota == 'off') icons.send = actionLink('quota', 'pie-chart', 'Turn on btrfs quotas to see sizes');
      if (isLive && !isRoot && this.canReplicate) icons.send = actionLink('replicate', 'clone', 'Replicate');
      // Only the name can be changed, but for Destructive mode.
      if (isLive && this.data.destructive)
        icons.rename = actionLink('props', 'wrench', isRoot ? 'Properties' : 'Rename and properties', 'sb-danger');
      else if (isLive && !isRoot) icons.rename = actionLink('rename', 'pencil', 'Rename');
      // Delete and Revert only in Destructive mode. Delete is grayed while
      // snapshots or others are inside it.
      if (this.data.destructive && !isRoot && !item.store && !item.orphan) {
        const problem = this.findDeleteProblem(relPath);
        icons.delete = actionLink('delete', 'trash', problem || 'Delete', problem ? 'sb-blocked' : 'sb-danger');
      }
      if (this.data.destructive && isSetAside) icons.back = actionLink('revert', 'retweet', `Revert ${item.prev} to this`, 'sb-danger');
      // zfs: a rewritten one can take the place of the one it was made from.
      const oldRelPath = relPath.replace(/\.rewrite$/, '');
      if (this.data.destructive && this.isZfs && isLive && oldRelPath != relPath && this.items[oldRelPath])
        icons.back = actionLink('swap', 'exchange', `Swap with ${oldRelPath}`, 'sb-danger');
      return this.iconSlots(icons);
    }
    // Why a subvolume/dataset can't be deleted yet: snapshots or others inside it ('' when it can). btrfs
    // snapshots in .snapshots sit next to it and don't count.
    findDeleteProblem(relPath) {
      const item = this.items[relPath];
      if (item.prev !== undefined || item.fetched) return '';
      const all = Object.entries(this.items);
      const isInside = (snapshot) => (snapshot.path || '').startsWith(`${item.mnt}/`);
      const snapshotCount = this.isZfs
        ? Object.keys(item.snaps).length
        : all.flatMap(([, otherItem]) => Object.values(otherItem.snaps)).filter((snapshot) => item.mnt && isInside(snapshot)).length;
      const otherCount = all.filter(
        ([otherPath, otherItem]) => otherPath.startsWith(`${relPath}/`) && !otherItem.store && (this.isZfs || otherItem.mnt),
      ).length;
      const pronoun = (number) => (number == 1 ? 'it' : 'them');
      if (snapshotCount)
        return `This ${this.kind} contains ${formatCount(snapshotCount, 'snapshot')}. Delete ${pronoun(snapshotCount)} first.`;
      if (otherCount)
        return `This ${this.kind} contains ${formatCount(otherCount, `other ${this.kind}`)}. Delete or move ${pronoun(otherCount)} first.`;
      return '';
    }

    // The folder of one subvolume's snapshots under .snapshots.
    drawStored(relPath, depth) {
      const item = this.items[relPath];
      const key = `snaps:${relPath}`;
      const snapshotCount = Object.keys(item.snaps).length;
      this.rows.push(
        this.buildRow(`data-key="${escapeHtml(key)}"`, {
          check: checkbox('sb-grp', `data-rel="${escapeHtml(relPath)}"`, this.isAllSelected(relPath), 'Select all in this folder'),
          toggles: true,
          depth,
          name:
            `${this.caretIcon(key, snapshotCount)}${makeIcon('folder-o')} <b>${escapeHtml(relPath === '' ? this.pool : relPath)}</b>` +
            (item.orphan ? ` ${makeIcon('info-circle', `title="${notHereText('btrfs')}" style="opacity:.7"`)}` : ''),
          type: item.orphan ? this.typeName(item) : 'Folder',
          snaps: snapshotCount,
          actions: this.iconSlots({ browse: browseLink(`${this.data.store}/${relPath === '' ? '.root' : relPath}`) }),
        }),
      );
      if (this.openRows.has(key)) this.drawSnapshots(relPath, depth + 1);
    }

    // Why a folder can't be converted or deleted ('' when it can).
    findFolderProblem(relPath, folder) {
      const insidePath = `${relPath === '' ? '' : `${relPath}/`}${folder}/`;
      const hasItems = Object.entries(this.items).some(([otherPath, item]) => otherPath.startsWith(insidePath) && !item.orphan);
      return hasItems ? `This folder holds ${this.kind}s` : '';
    }
    // Show folders: a plain one, to convert into a subvolume/dataset or, in
    // Destructive mode, delete. Both are grayed while it holds others.
    folderRow(relPath, folder, depth) {
      const problem = this.findFolderProblem(relPath, folder);
      const deleteLink = () => actionLink('deletefolder', 'trash', problem || 'Delete folder', problem ? 'sb-blocked' : 'sb-danger');
      return this.buildRow(`data-rel="${escapeHtml(relPath)}" data-folder="${escapeHtml(folder)}"`, {
        depth,
        name: `${this.caretIcon('', false)}${makeIcon('folder-o')} ${escapeHtml(folder)}`,
        type: 'Folder',
        actions: this.iconSlots({
          browse: browseLink(`${this.items[relPath].mnt}/${folder}`),
          main: actionLink('convert', 'magic', problem || `Convert to a ${this.kind}`, problem && 'sb-blocked'),
          delete: this.data.destructive ? deleteLink() : '',
        }),
      });
    }

    // One row per group (see findGroup), newest first; expand one to see its snapshots.
    drawSnapshots(relPath, depth) {
      const groups = new Map();
      Object.entries(this.items[relPath].snaps)
        .reverse()
        .forEach(([snapshotName, snapshot]) => {
          const group = findGroup(snapshot.taken);
          groups.set(group, [...(groups.get(group) || []), snapshotName]);
        });
      groups.forEach((snapshotNames, group) => {
        const key = `group:${relPath}\n${group}`;
        const isAllPicked = snapshotNames.every((snapshotName) => this.isSelected(relPath, snapshotName));
        const kind = /^(?:month|quarter|year)/.exec(group)?.[0] || 'day';
        this.rows.push(
          this.buildRow(`data-key="${escapeHtml(key)}"`, {
            check: checkbox(
              'sb-group',
              `data-rel="${escapeHtml(relPath)}" data-group="${escapeHtml(group)}"`,
              isAllPicked,
              `Select this ${kind}`,
            ),
            toggles: true,
            depth,
            name: `${this.caretIcon(key, true)}${makeIcon('calendar')} <b>${escapeHtml(groupName(group))}</b>`,
            snaps: snapshotNames.length,
          }),
        );
        if (this.openRows.has(key))
          snapshotNames.forEach((snapshotName) => this.rows.push(this.snapshotRow(relPath, snapshotName, depth + 1)));
      });
    }

    snapshotRow(relPath, snapshotName, depth) {
      const snapshot = this.items[relPath].snaps[snapshotName];
      return this.buildRow(`data-rel="${escapeHtml(relPath)}" data-snap="${escapeHtml(snapshotName)}"`, {
        check: checkbox('sb-sel', `data-rel="${escapeHtml(relPath)}"`, this.isSelected(relPath, snapshotName)),
        depth,
        name: `${this.caretIcon('', false)}${makeIcon('camera', this.idsTitle(snapshot))} ${this.snapshotLabel(snapshotName, snapshot)}${lockIcon(snapshot)}`,
        repl: this.replication(relPath, snapshot),
        interval: [intervalName(snapshotName), listOtherHolds(snapshot).length ? 'Hold' : ''].filter(Boolean).join(', '),
        type: 'Snapshot',
        used: this.usedText(snapshot.used),
        created: formatTime(snapshot.created) || '—',
        actions: this.snapshotActions(relPath, snapshotName),
      });
    }
    // Orange when held, blue with a link icon when a replication base. A hold
    // for a remote server shows as a lock here, all others as the pin.
    snapshotLabel(snapshotName, snapshot) {
      let name = escapeHtml(snapshotName);
      if (snapshot.holds?.length) {
        const title = this.isZfs ? `Held by ${snapshot.holds.join(', ')}` : 'Held';
        name = `<span class="sb-held" title="${escapeHtml(title)}">${name}</span>`;
      } else if (snapshot.base) name = `<span class="sb-base">${name}</span>`;
      if (snapshot.base) {
        const title =
          `Replication base: the newest snapshot shared with ${snapshot.base.join(', ')}. ` +
          'The next replication sends changes from it. Keep it.';
        name += ` <i class="fa fa-link sb-base" title="${escapeHtml(title)}"></i>`;
      }
      const sentTargets = listSentTo(snapshot);
      if (sentTargets.length) {
        const title = `Last sent to ${sentTargets.join(', ')}. Click to release.`;
        name += ` <a data-a="releasesent" title="${escapeHtml(title)}"><i class="fa fa-lock sb-held"></i></a>`;
      }
      return name;
    }
    snapshotActions(relPath, snapshotName) {
      const item = this.items[relPath];
      const snapshot = item.snaps[snapshotName];
      const isLive = !item.recv && !item.orphan && !item.prev;
      const icons = { browse: browseLink(snapshot.path) };
      const holds = listOtherHolds(snapshot);
      if (holds.length) {
        const title = this.isZfs ? `Release (held by ${holds.join(', ')})` : 'Release';
        icons.main = actionLink('release', 'thumb-tack', title, 'sb-held');
      } else {
        icons.main = actionLink('hold', 'thumb-tack', 'Hold: keep until released');
      }
      // Any one, also received or with its subvolume gone.
      if (snapshot.ro && relPath !== '' && this.canReplicate)
        icons.send = actionLink('replicate', 'random', 'Send this snapshot to another pool or a remote server');
      icons.rename = actionLink('renamesnap', 'pencil', 'Rename');
      // Delete and Rollback only in Destructive mode. Delete is grayed while it is held.
      const holdCount = snapshot.holds?.length;
      if (this.data.destructive)
        icons.delete = actionLink(
          'deletesnap',
          'trash',
          holdCount ? 'Held: release it first' : 'Delete',
          holdCount ? 'sb-blocked' : 'sb-danger',
        );
      if (this.data.destructive && isLive)
        icons.back = this.isAhead(relPath, snapshotName)
          ? actionLink('rollback', 'fast-forward', 'Fast forward to this snapshot', 'sb-danger')
          : actionLink('rollback', 'backward', 'Roll back to this snapshot', 'sb-danger');
      return this.iconSlots(icons);
    }
    // Ahead of the subvolume (btrfs, after a rollback; see btrfs.go): going
    // to it is a fast forward.
    isAhead(relPath, snapshotName) {
      return !!this.items[relPath].snaps[snapshotName].ahead;
    }

    // ---- Cells ----

    // btrfs sizes need quotas: a dash then says why.
    usedText(bytes) {
      const text = formatSize(bytes, this.isZfs) || '—';
      if (text != '—' || this.data.quota != 'off') return text;
      const whereText = this.rootDepth < 0 ? ' in the Snapshot Browser' : '';
      return `<span title="Sizes need btrfs quotas: use Show sizes (the pie icon) on the pool row${whereText}">—</span>`;
    }

    // Draws Used or Free as Unraid does on Main, page.bars[columnName] giving the color for a percentage; ''
    // where Main shows text, a size is not known, or it is a received copy.
    usageBar({ used: usedBytes, free: freeBytes, recv: isCopy }, columnName) {
      const barColor = this.page.bars?.[columnName];
      if (!barColor || isCopy || usedBytes == null || freeBytes == null || !(usedBytes + freeBytes)) return '';
      const [bytes, percent] =
        columnName == 'used'
          ? [usedBytes, (100 * usedBytes) / (usedBytes + freeBytes)]
          : [freeBytes, (100 * freeBytes) / (usedBytes + freeBytes)];
      const fillHtml = `<span style="width:${percent.toFixed(1)}%" class="${barColor(percent)}"></span>`;
      return `<div class="usage-disk">${fillHtml}<span>${formatSize(bytes, this.isZfs)}</span></div>`;
    }

    // Where a snapshot went (-> backup/appdata) or, on the pool that received it, where it came from (<-
    // cache/appdata). A remote server shows by name only, with the full place in the tooltip.
    replication(relPath, snapshot) {
      const peerPlaces = (snapshot.peers || []).map((pool) => `${poolName(pool)}/${relPath}`).join(', ');
      const parts = [];
      if (snapshot.recv && this.sentFrom(relPath)) parts.push(this.fromServer(relPath));
      else if (snapshot.recv) parts.push(directionHtml(`${LEFT} ${peerPlaces || 'another pool'}`, 'Received from another pool'));
      else if (peerPlaces) parts.push(directionHtml(`${RIGHT} ${peerPlaces}`, 'Replicated to another pool'));
      if (snapshot.remote) {
        const remotePlaces = snapshot.remote.map((place) => [place.split('/')[0], place.slice(place.indexOf('/') + 1)]);
        const placesText = remotePlaces.map(([server, pool]) => `${server}:${poolName(pool)}/${relPath}`).join(', ');
        const serverNames = remotePlaces.map(([server]) => server).join(', ');
        parts.push(directionHtml(`${RIGHT} ${serverNames}`, `The newest snapshot sent to ${placesText}`));
      }
      return parts.join(' ');
    }
    // The place on a remote server a received copy came from.
    sentFrom(relPath) {
      const fromPlace = this.items[relPath]?.from || '';
      return fromPlace.indexOf(':') > 0 ? fromPlace : '';
    }
    fromServer(relPath) {
      const fromPlace = this.sentFrom(relPath);
      return directionHtml(`${LEFT} ${fromPlace.split(':')[0]}`, `Received from ${placeName(fromPlace)}`);
    }
    // Where a received item came from: that place, or the pools sharing its
    // snapshots. For a deleted one those only have copies of it.
    receivedFrom(relPath) {
      if (!isReceived(this.items[relPath])) return '';
      const peerPools = Object.values(this.items[relPath].snaps).flatMap((snapshot) => snapshot.peers || []);
      return this.sentFrom(relPath) || [...new Set(peerPools)].map((pool) => `${poolName(pool)}/${relPath}`).join(', ');
    }

    // Notes on the pool row: sizes still being counted, excluded rows, copies
    // still being received.
    poolNotes() {
      const receivingCount = this.items['']?.receiving;
      const notes = [];
      if (this.data.quota == 'counting') notes.push('counting sizes; Refresh in a bit');
      if (this.data.hidden) notes.push(`${this.data.hidden} excluded`);
      if (receivingCount) notes.push(`${receivingCount} replication ${receivingCount > 1 ? 'copies' : 'copy'} still receiving`);
      return notes.length ? directionHtml(notes.join(', ')) : '';
    }

    // ---- Name column ----

    // Keeps the Name column at least as wide as the widest snapshot row would
    // be, collapsed or not, so the columns don't jump when you expand.
    measureColumns() {
      const cell = this.$body.find('td')[1];
      if (!cell) return;
      // Built from parts: the font shorthand can come back empty or with a
      // line height, which canvas ignores and falls back to 10px.
      const style = getComputedStyle(cell);
      textMeasure.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
      const widths = Object.entries(this.items).flatMap(([relPath, item]) => {
        const depth = this.depthOf(relPath);
        const text = relPath === '' ? `${baseName(this.pool)}   ${$(this.poolNotes()).text()}` : baseName(relPath);
        // Names are bold (about a tenth wider than measured).
        const ownWidth = 8 + depth * INDENT + 50 + textMeasure.measureText(text).width * 1.1;
        if (item.store) return [ownWidth];
        // Snapshots sit under their group's row, on btrfs also under .snapshots and
        // their folder. 60: spacer, camera icon and lock.
        const snapshotDepth = (this.isInStore(relPath) ? this.depthOf('.snapshots') + 2 : depth + 1) + 1;
        const snapshotWidth = (snapshotName) => 8 + snapshotDepth * INDENT + 60 + textMeasure.measureText(snapshotName).width;
        // The rows of the groups, a level up: bold too.
        const groups = [...new Set(Object.values(item.snaps).map((snapshot) => findGroup(snapshot.taken)))];
        const groupWidth = (group) => 8 + (snapshotDepth - 1) * INDENT + 60 + textMeasure.measureText(groupName(group)).width * 1.1;
        return [ownWidth, ...Object.keys(item.snaps).map(snapshotWidth), ...groups.map(groupWidth)];
      });
      this.page.columnWidths(this.pool, Math.max(...widths), this.policyWidth());
    }
    // The width a Snapshots cell needs for the longest policy, with at most three digits a count. Measured in
    // such a cell, so the page's own font, spacing and padding all count.
    policyWidth() {
      const policies = Object.values(this.items).flatMap((item) => item.policy || []);
      if (!policies.length) return 0;
      const texts = policies.map((policy) => policyText(policy).replace(/\d{4,}/g, '999'));
      const probes = [...new Set(texts)].map((text) => `<span class="sb-policy sb-probe">${text}</span>`);
      const $cell = this.$body.find('tr:first td').eq(3 + this.columns.indexOf('snaps'));
      const $probes = $(probes.join('')).appendTo($cell);
      const widest = Math.max(...$probes.get().map((probe) => probe.getBoundingClientRect().width));
      $probes.remove();
      return widest + $cell.outerWidth() - $cell.width();
    }
    depthOf(relPath) {
      let depth = this.rootDepth;
      for (; relPath !== ''; relPath = this.listedParent(relPath)) depth++;
      return depth;
    }

    // ---- Events ----

    bindEvents() {
      const toggleIn = (set, key, isOn) => set[isOn ? 'add' : 'delete'](key);
      const onCheck = (className, onChange) =>
        this.$body.on('change', `input.${className}`, (event) => {
          onChange(event.target.dataset, event.target.checked, $(event.target).closest('tr')[0].dataset);
          this.render();
        });
      onCheck('sb-sel', ({ rel: relPath }, isOn, { snap: snapshotName }) => this.select(relPath, [snapshotName], isOn));
      onCheck('sb-grp', ({ rel: relPath }, isOn) => this.selectSnapshots(relPath, isOn));
      onCheck('sb-vol', ({ rel: relPath }, isOn) => this.selectItem(relPath, isOn));
      onCheck('sb-group', ({ rel: relPath, group }, isOn) => {
        const { snaps: snapshots } = this.items[relPath];
        const namesInGroup = Object.keys(snapshots).filter((snapshotName) => findGroup(snapshots[snapshotName].taken) == group);
        this.select(relPath, namesInGroup, isOn);
      });
      this.$body.on('click', '.sb-toggle', (event) => {
        const { key, rel: relPath } = $(event.target).closest('tr')[0].dataset;
        toggleIn(this.openRows, key ?? relPath, !this.openRows.has(key ?? relPath));
        this.render();
      });
      this.$body.on('click', 'a[data-a]', (event) => {
        const { rel: relPath, snap: snapshotName = '', folder } = $(event.currentTarget).closest('tr')[0].dataset;
        sbPoolActions[event.currentTarget.dataset.a](this, relPath, snapshotName, folder);
      });
    }
  }

  // What a page's tables know of the remote servers' copies (cmd remotebases). Asked after the tables show, so
  // a server that is off never holds the page up, and once for all tables that load together.
  function trackRemotes(listTables) {
    let answer = null; // the last one, {bases, unknown}, or null before the first
    let timer = null;
    let askCount = 0;
    let isForced = false; // ask the servers now, not by their last answer
    return {
      fresh: () => (isForced = true),
      remoteBases: () => answer?.bases || {},
      askRemotes() {
        clearTimeout(timer);
        timer = setTimeout(() => {
          if (!listTables().some((table) => table.hasRemotes)) return;
          const askId = ++askCount;
          const showAnswer = (reply) => {
            if (askId != askCount) return;
            isForced = false;
            answer = reply;
            listTables().forEach((table) => table.remotesChanged());
          };
          postCommand({ cmd: 'remotebases', refresh: isForced ? 1 : '' }, showAnswer, {
            quiet: true,
            failed: () => {},
          });
        }, 200);
      },
      // What a delete popup adds when a remote server's bases are not known, as
      // the snapshot could be one.
      remoteWarning(tables) {
        if (!tables.some((table) => table.hasRemotes)) return '';
        if (!answer) return 'The remote servers have not answered yet: this could be a replication base for one.';
        const silentServers = Object.keys(answer.unknown);
        if (!silentServers.length) return '';
        return `Could not ask <b>${escapeHtml(silentServers.join(', '))}</b> which snapshots it has: this could be its
          replication base.`;
      },
    };
  }

  Object.assign(PoolTable, { listSentTo, trackRemotes });
  window.SbPoolTable = PoolTable;
})();
