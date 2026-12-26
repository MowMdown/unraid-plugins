// One pool's rows in the snapshot tables: its subvolumes or datasets as a
// tree, each with its snapshots grouped by day, month, quarter or year. What the
// icons on the rows do is in pool-actions.js; the toolbar around the tables in pools.js.
(() => {
  const { esc, icon, count, poolName, placeName, baseName, kindOf, notHere, createText, size, day, dayName, when } = sb;
  const { browseLink, post } = sb;

  // Holds of the replication, on the last autosnap sent to a remote server:
  // snapshot-browser:<server>/<pool>, or ./<pool> for one here (filesystems.go).
  const SENT = /^snapshot-browser:(?=[^/]+\/)/;
  // The period in an autosnap_ name, or that of a held btrfs one (hold_) or a base (base_):
  // h, d... in this plugin's, hourly, daily... in sanoid's.
  const PERIODS = { f: 'Frequent', h: 'Hourly', d: 'Daily', w: 'Weekly', m: 'Monthly', y: 'Yearly' };
  const LONG_PERIODS = { frequent: 'f', frequently: 'f', hourly: 'h', daily: 'd', weekly: 'w', monthly: 'm', yearly: 'y' };

  // A base on btrfs: base_<time>_<period>_<pool>[+<pool>] (filesystems.go).
  const BASE = /^(?:base|hold)_\d{8}-\d{6}_([a-z]+)_(.+)$/;

  function interval(snap) {
    if (/^syncoid_/.test(snap)) return 'Syncoid';
    const m = /^(?:autosnap|hold)_[\d:_-]+_([a-z]+)$/.exec(snap) || BASE.exec(snap);
    return m ? PERIODS[LONG_PERIODS[m[1]] || m[1]] || '' : '';
  }
  // The counts a policy keeps, as "24H 7D 4W 3M 5N" (N: the newest, of any kind), and in words for the tooltip.
  const kept = (policy) => Object.entries(policy.keep).filter(([, n]) => n > 0);
  const policyText = (policy) =>
    kept(policy)
      .map(([period, n]) => `${n}${(LONG_PERIODS[period] || 'n').toUpperCase()}`)
      .join(' ') || 'none';
  // The most it keeps: the newest are among the others, or more than those.
  const policyMost = ({ keep: { newest = 0, ...periods } }) =>
    Math.max(newest, Object.values(periods).reduce((sum, n) => sum + n, 0));
  function policyTitle({ name, off, by, prune, ...policy }) {
    const counts = kept(policy).map(([period, n]) => `${n} ${period}`);
    if (by) {
      const not = off ? '. Nothing is taken or deleted' : prune ? '' : '. Nothing is deleted (autoprune is off)';
      return `Sanoid (${name}): keeps ${counts.join(', ') || 'none'}${not}`;
    }
    return `Policy ${name}: keeps ${counts.join(', ') || 'none'}${off ? '. The schedule is off: nothing is taken or deleted' : ''}`;
  }

  // zfs gives it in bytes: 131072 is 128K.
  const recordsize = (n) => (n >= 1 << 20 ? `${n / (1 << 20)}M` : n >= 1024 ? `${n / 1024}K` : n);
  // sentTo: the remote servers' pools a snapshot is held for.
  const sentTo = (sn) => (sn.holds || []).filter((h) => SENT.test(h)).map((h) => h.replace(SENT, '').replace(/^\.\//, ''));
  const otherHolds = (sn) => (sn.holds || []).filter((h) => !SENT.test(h));

  // A ghost row is received, or a btrfs subvolume deleted here: then some of its
  // snapshots were taken here.
  const received = (it) => Object.values(it.snaps).every((sn) => sn.recv);

  const direction = (text, title = '') =>
    `<span class="sb-dir"${title && ` title="${esc(title)}"`}>${esc(text)}</span>`;
  const LEFT = '\u2190';
  const RIGHT = '\u2192';

  const byName = (a, b) => a.localeCompare(b);
  const lock = (it) => (it.ro ? ` ${icon('lock', 'title="Read-only" style="opacity:.7"')}` : '');
  const action = (name, glyph, title, cls = '') =>
    `<a data-a="${name}"${cls && ` class="${cls}"`} title="${esc(title)}">${icon(glyph)}</a>`;
  // An icon is always in the slot of its kind, empty on a row without it, so
  // they line up from row to row. main is what a row is mostly for: snapshot,
  // create here, hold or convert. back is roll back, fast forward or revert.
  const SLOTS = ['browse', 'main', 'send', 'rename', 'delete', 'back'];
  const checkbox = (cls, attrs, checked, title = '') =>
    `<td class="sb-cb"><input type="checkbox" class="${cls}" ${attrs}${checked ? ' checked' : ''}` +
    `${title && ` title="${title}"`}></td>`;

  const INDENT = 22;
  // The columns after Name and Replication. Main has Free, as its own rows, and
  // no filesystem, which those show.
  const COLUMNS = ['interval', 'fs', 'type', 'used', 'snaps', 'created', 'actions'];
  const MAIN_COLUMNS = ['interval', 'type', 'snaps', 'created', 'actions', 'used', 'free'];

  // Snapshots are grouped by day in the current week (from Sunday), then by month in
  // this year, by quarter in the past one and by year before that. A group's key is its
  // day, or "month <2026-12>", "quarter <its first month>" or "year <2024>".
  function groupOf(time) {
    if (!time) return '';
    const now = new Date();
    const sunday = new Date(now.getFullYear(), now.getMonth(), now.getDate() - now.getDay(), 12);
    if (day(time) >= day(sunday / 1000)) return day(time);
    const [year, month] = day(time).split('-');
    const age = now.getFullYear() - year;
    if (age < 1) return `month ${year}-${month}`;
    return age == 1 ? `quarter ${year}-${sb.two(month - ((month - 1) % 3))}` : `year ${year}`;
  }
  // What a group is called; a quarter by its months: "Oct \u2013 Dec 2025".
  function groupName(group) {
    const [kind, from] = group.split(' ');
    const [year, month] = (from || '').split('-');
    const show = (m, format) => new Date(year, m - 1, 1, 12).toLocaleDateString(undefined, format);
    if (kind == 'year') return from;
    if (kind == 'month') return show(month, { month: 'long', year: 'numeric' });
    if (kind != 'quarter') return dayName(group);
    return `${show(month, { month: 'short' })} \u2013 ${show(+month + 2, { month: 'short', year: 'numeric' })}`;
  }

  const measure = document.createElement('canvas').getContext('2d');

  // page is what the tables share: {multi, changed(), destructive(on),
  // columnWidths(), and those of remotes() below}, see pools.js and main.js.
  // Main also has brief, for its columns and no pool row, and bars (see bar). For
  // the array it has multi, for a row for each disk, and array.
  class PoolTable {
    constructor($body, pool, index, page) {
      this.columns = page.brief ? MAIN_COLUMNS : COLUMNS;
      Object.assign(this, { $body, pool, page });
      this.reloader = `sbReload${index}`;
      this.data = null; // the server's list (table in main.go)
      this.loading = false;
      // Expanded rows. Pools start expanded; everything under them collapsed.
      this.open = new Set(['']);
      this.pickedSnaps = new Set(); // selected snapshots, see key
      this.pickedVols = new Set(); // selected subvolumes/datasets, by rel
      // Unraid's task window calls this when a task finishes.
      window[this.reloader] = () => this.load();
      this.wire();
      this.load();
      // The Name width is measured with the page font: on a first visit that
      // web font may still be loading, so draw again once it is in (and when
      // any later font finishes loading).
      const redraw = () => this.data && this.render();
      document.fonts?.ready.then(redraw);
      document.fonts?.addEventListener('loadingdone', redraw);
    }

    // ---- Data ----

    get zfs() {
      return this.data?.fs == 'zfs';
    }
    get kind() {
      return kindOf(this.data?.fs);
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

    post(args, done, options) {
      sb.post({ ...args, pool: this.pool }, done, options);
    }
    // quiet (Auto-refresh): no loading logo or error popups, one at a time.
    load(quiet = false) {
      if (quiet && this.loading) return;
      this.loading = quiet;
      // Show folders, kept in this browser (off unless turned on).
      const folders = localStorage.getItem('sbFolders') === '1' ? 1 : '';
      const show = (data) => {
        this.data = data;
        this.markRemoteBases();
        this.page.destructive(data.destructive);
        this.render();
        if (!quiet) this.page.askRemotes();
      };
      const options = { quiet, always: () => (this.loading = false) };
      if (quiet) options.failed = () => {};
      this.post({ cmd: 'list', folders }, show, options);
    }

    // Puts the replication bases found on remote servers into the snapshots:
    // remote says where one is the base. base0: its bases here alone. A target that
    // is away can't be seen, but its base says so in its name.
    markRemoteBases() {
      const bases = this.page.remoteBases()[this.pool] || {};
      Object.entries(this.items).forEach(([rel, it]) => {
        Object.entries(it.snaps).forEach(([snap, sn]) => {
          if (!('base0' in sn)) sn.base0 = sn.base;
          const remote = bases[rel]?.[snap];
          const seen = [...(sn.base0 || []), ...(remote || [])];
          const named = sn.recv ? [] : (BASE.exec(snap)?.[2].split('+') || []);
          const all = seen.concat(named.filter((pool) => !seen.some((place) => baseName(place) == pool)));
          sn.base = all.length ? all : undefined;
          sn.remote = remote;
        });
      });
    }
    // Called when the remote servers have answered.
    remotesChanged() {
      if (!this.data) return;
      this.markRemoteBases();
      this.render();
    }

    // expand opens these rows, and on btrfs the folders of their snapshots: with
    // Relative on, only the pool's own are under .snapshots.
    expand(rels) {
      rels.forEach((rel) => this.open.add(rel).add(`snaps:${rel}`));
      if (!this.zfs && (!this.relative || rels.includes(''))) this.open.add('.snapshots');
    }

    // ---- Selection ----

    static key(rel, snap) {
      return `${rel}\n${snap}`;
    }
    static unkey(key) {
      const i = key.indexOf('\n');
      return { rel: key.slice(0, i), snap: key.slice(i + 1) };
    }
    selected(rel, snap) {
      return this.pickedSnaps.has(PoolTable.key(rel, snap));
    }
    select(rel, snaps, on) {
      snaps.forEach((s) => this.pickedSnaps[on ? 'add' : 'delete'](PoolTable.key(rel, s)));
    }
    // All of one's snapshots, those under a collapsed row too.
    selectSnaps(rel, on) {
      this.select(rel, Object.keys(this.items[rel].snaps), on);
    }
    // A subvolume/dataset, with its snapshots. Those are selected one by one, so
    // one can be left out, and one taken later isn't selected.
    selectVol(rel, on) {
      this.pickedVols[on ? 'add' : 'delete'](rel);
      this.selectSnaps(rel, on);
    }
    allSelected(rel) {
      const snaps = Object.keys(this.items[rel].snaps);
      return snaps.length > 0 && snaps.every((s) => this.selected(rel, s));
    }
    // A live one here: not a received copy, one a rollback set aside or the
    // .snapshots row.
    selectable(rel) {
      const it = this.items[rel];
      return !it.store && !it.recv && it.prev === undefined;
    }
    selectAll(on) {
      this.pickedSnaps.clear();
      this.pickedVols.clear();
      if (!this.data) return;
      Object.keys(on ? this.items : {}).forEach((rel) => {
        if (this.selectable(rel)) this.selectVol(rel, true);
        else this.selectSnaps(rel, true);
      });
      this.render();
    }
    dropGone() {
      this.pickedSnaps.forEach((key) => {
        const { rel, snap } = PoolTable.unkey(key);
        if (!this.items[rel]?.snaps[snap]) this.pickedSnaps.delete(key);
      });
      this.pickedVols.forEach((rel) => {
        if (!this.items[rel] || !this.selectable(rel)) this.pickedVols.delete(rel);
      });
    }
    // What Prune deletes: the snapshots whose own box is ticked, no others.
    pruneList() {
      return [...this.pickedSnaps].map(PoolTable.unkey);
    }
    counts() {
      const rels = Object.keys(this.items);
      return {
        snaps: this.pickedSnaps.size,
        vols: this.pickedVols.size,
        allSnaps: rels.reduce((n, rel) => n + Object.keys(this.items[rel].snaps).length, 0),
        allVols: rels.filter((rel) => this.selectable(rel)).length,
      };
    }

    // ---- Layout ----

    // layout works out the tree: which rows go under which, and where the
    // snapshots of each are drawn.
    layout() {
      const items = this.items;
      const btrfs = this.data.fs == 'btrfs';
      // Relative (btrfs; on unless turned off in this browser): each
      // subvolume's snapshots nest under it, as on zfs; .snapshots keeps only
      // the pool's own.
      this.relative = btrfs && localStorage.getItem('sbNest') !== '0';
      if (this.relative && !Object.keys(items['']?.snaps || {}).length) delete items['.snapshots'];
      else if (this.data.store) items['.snapshots'] ??= { used: null, snaps: {}, mnt: this.data.store, store: true };
      this.children = {};
      Object.keys(items).forEach((rel) => (this.children[rel] = []));
      Object.keys(items)
        .filter((rel) => rel !== '')
        .forEach((rel) => this.children[this.listedParent(rel)].push(rel));
      Object.values(this.children).forEach((list) => list.sort(byName));
      // One pool alone never collapses; on the all-pools page it does.
      if (!this.page.multi) this.open.add('');
      // The pool row's depth. Main has a row of its own for the pool, so ours is
      // only for its own snapshots; without it the rest starts at the left.
      const own = !this.inStore('') && Object.keys(items['']?.snaps || {}).length;
      this.top = this.page.brief && !this.page.multi && !own ? -1 : 0;
    }
    // The nearest ancestor that has a row; '' is the pool root.
    listedParent(rel) {
      do rel = sb.parentOf(rel);
      while (rel !== '' && !this.items[rel]);
      return rel;
    }
    // On btrfs, snapshots show where they live: under .snapshots, not under
    // their subvolume, unless Relative is on (then only the pool's own do).
    inStore(rel) {
      if (this.data.fs != 'btrfs' || !this.items['.snapshots']) return false;
      return !this.relative || rel === '';
    }

    // ---- Rows ----

    render() {
      this.dropGone();
      this.layout();
      this.rows = [];
      this.drawItem('', this.top, null);
      this.$body.html(this.rows.join(''));
      this.measureColumns();
      this.page.changed();
    }

    caret(key, opens) {
      if (!opens) return `${icon('square-o', 'style="visibility:hidden"')} `;
      return `${icon(`${this.open.has(key) ? 'minus' : 'plus'}-square-o`)} `;
    }

    // drawItem adds the row of a subvolume/dataset (or .snapshots) and, when
    // it is expanded, everything under it.
    drawItem(rel, depth, parent) {
      const it = this.items[rel];
      const folders = this.data.folders?.[rel] || [];
      // btrfs: .snapshots lists each subvolume's folder, then its snapshots.
      const stored = it.store ? this.storedRels() : [];
      const shown = this.inStore(rel) || it.store ? 0 : Object.keys(it.snaps).length;
      const opens = this.children[rel].length + folders.length + stored.length + shown > 0;
      if (depth >= 0) this.rows.push(this.itemRow(rel, depth, parent, opens, stored));
      if (!this.open.has(rel)) return;

      stored.forEach((r) => this.drawStored(r, depth + 1));
      if (!this.inStore(rel)) this.drawSnaps(rel, depth + 1);
      this.children[rel].forEach((child) => this.drawItem(child, depth + 1, rel));
      folders.sort(byName).forEach((folder) => this.rows.push(this.folderRow(rel, folder, depth + 1)));
    }
    storedRels() {
      const items = this.items;
      const stored = (rel) => !items[rel].store && this.inStore(rel) && Object.keys(items[rel].snaps).length > 0;
      return Object.keys(items).filter(stored).sort();
    }

    // row builds one table row; what is left out stays an empty cell.
    row(attrs, cells) {
      const { check = '<td class="sb-cb"></td>', toggles = false, depth, name, repl = '' } = cells;
      const cell = (c) => `<td${c == 'actions' ? ' class="sb-act"' : ''}>${cells[c] ?? ''}</td>`;
      return (
        `<tr ${attrs}>${check}` +
        `<td${toggles ? ' class="sb-toggle"' : ''} style="padding-left:${8 + depth * INDENT}px">${name}</td>` +
        `<td class="sb-repl">${repl}</td>${this.columns.map(cell).join('')}</tr>`
      );
    }
    // ids: the tooltip of an icon, what btrfs or zfs knows it by, and on zfs a dataset's
    // properties and the tags that hold a snapshot.
    ids({ uuids, holds = [], props = {} }) {
      if (!uuids) return '';
      const names = this.zfs ? ['GUID'] : ['UUID', 'Parent UUID', 'Received UUID'];
      const lines = names.map((name, i) => `${name}: ${uuids[i] || 'none'}`);
      if (this.zfs) lines.push(...holds.map((tag) => `Tag: ${tag}`));
      const shown = (name, value) => (name == 'recordsize' ? recordsize(value) : value);
      lines.push(...Object.entries(props).map(([name, value]) => `${name}: ${shown(name, value)}`).sort());
      return `title="${esc(lines.join('\n'))}"`;
    }
    itemRow(rel, depth, parent, opens, stored) {
      const it = this.items[rel];
      const root = rel === '';
      // A drive under /mnt/disks (Unassigned Devices) shows by its own name.
      const name = root ? baseName(this.pool) : parent === '' ? rel : rel.slice(parent.length + 1);
      const from = it.recv ? this.receivedFrom(rel) : '';
      const attrs = `data-rel="${esc(rel)}"`;
      const collapses = !root || this.page.multi;
      let check = checkbox('sb-vol', attrs, this.pickedVols.has(rel), 'Select it and all its snapshots');
      if (it.store) check = undefined;
      else if (!this.selectable(rel)) check = checkbox('sb-grp', attrs, this.allSelected(rel), 'Select all its snapshots');
      // The pool row counts every snapshot on the pool, not only its own.
      const counted = root ? Object.keys(this.items) : it.store ? stored : [rel];
      return this.row(`${attrs}${it.recv ? ` class="sb-ghost" title="${notHere(this.data.fs)}"` : ''}`, {
        check,
        toggles: collapses,
        depth,
        name:
          (collapses ? this.caret(rel, opens || root) : '') +
          `<span ${this.ids(it)}>${icon('database', 'style="color:#486dba"')} <b>${esc(name)}</b></span>${lock(it)}${root ? this.notes() : ''}`,
        repl: from && (this.sentFrom(rel) ? this.fromServer(rel) : direction(`${LEFT} ${from}`)),
        fs: root ? this.data.fs : '',
        type: this.typeName(it, root),
        used: this.bar(it, 'used') || this.used(it.used),
        free: this.bar(it, 'free') || size(it.recv ? null : it.free, this.zfs),
        snaps: this.snapCount(
          counted.reduce((n, r) => n + Object.keys(this.items[r].snaps).length, 0),
          it.policy,
          root,
        ),
        actions: this.itemActions(rel),
      });
    }
    // How many snapshots there are of the most the policy keeps, over what it keeps. The pool
    // row counts those of others too, and one that is off keeps to nothing.
    snapCount(n, policy, root) {
      if (!policy) return n;
      const most = root || policy.off ? '' : `<span class="sb-most">/${policyMost(policy)}</span>`;
      const cls = `sb-policy${policy.off ? ' sb-off' : ''}`;
      return `<span class="sb-count">${n}${most}</span><span class="${cls}" title="${esc(policyTitle(policy))}">${policyText(policy)}</span>`;
    }
    typeName(it, root) {
      if (root) return this.pool.includes('/') ? 'Drive' : this.page.array ? 'Disk' : 'Pool';
      if (it.fetched) return '<span title="Fetched from a remote server">Fetched</span>';
      if (it.recv) return received(it) ? 'Received' : 'Deleted';
      if (it.prev !== undefined) return `<span title="${esc(it.prev)} before a rollback or swap">Rollback</span>`;
      return this.zfs ? 'Dataset' : 'Subvolume';
    }

    slots(icons) {
      return SLOTS.map((slot) => `<span>${icons[slot] || ''}</span>`).join('');
    }
    itemActions(rel) {
      const it = this.items[rel];
      const root = rel === '';
      const prev = it.prev !== undefined;
      // An orphan opens its folder in .snapshots, with those it is restored from.
      const stored = it.orphan && this.data.store;
      const icons = { browse: browseLink(it.mnt || (stored ? `${this.data.store}/${rel}` : null)) };
      // A received copy only has Import Subvolume, or on zfs Clone Dataset and
      // Delete: snapshotting or renaming it would break the next incremental
      // receive. A zfs one a rollback set aside is only reverted to or deleted.
      const live = !it.store && !it.recv && !prev;
      if (it.recv && Object.keys(it.snaps).length) icons.main = action('restorevol', 'plus', createText(this.data.fs));
      if (live) icons.main = action('snapshot', 'camera', 'Snapshot');
      // The pool itself is never sent: what is next to its camera is free.
      if (root && this.data.quota == 'off')
        icons.send = action('quota', 'pie-chart', 'Turn on btrfs quotas to see sizes');
      if (live && !root && this.canReplicate) icons.send = action('replicate', 'clone', 'Replicate');
      // Only the name can be changed, but for Destructive mode.
      if (live && this.data.destructive)
        icons.rename = action('props', 'wrench', root ? 'Properties' : 'Rename and properties', 'sb-danger');
      else if (live && !root) icons.rename = action('rename', 'pencil', 'Rename');
      // Delete and Revert only in Destructive mode. Delete is grayed while
      // snapshots or others are inside it.
      if (this.data.destructive && !root && !it.store && !it.orphan) {
        const why = this.noDelete(rel);
        icons.delete = action('delete', 'trash', why || 'Delete', why ? 'sb-blocked' : 'sb-danger');
      }
      if (this.data.destructive && prev)
        icons.back = action('revert', 'retweet', `Revert ${it.prev} to this`, 'sb-danger');
      // zfs: a rewritten one can take the place of the one it was made from.
      const old = rel.replace(/\.rewrite$/, '');
      if (this.data.destructive && this.zfs && live && old != rel && this.items[old])
        icons.back = action('swap', 'exchange', `Swap with ${old}`, 'sb-danger');
      return this.slots(icons);
    }
    // noDelete says why a subvolume/dataset can't be deleted yet: snapshots or
    // other subvolumes/datasets inside it ('' when it can). zfs snapshots are
    // inside their dataset; btrfs ones in .snapshots sit next to it and don't
    // count.
    noDelete(rel) {
      const it = this.items[rel];
      if (it.prev !== undefined || it.fetched) return '';
      const all = Object.entries(this.items);
      const inside = (sn) => (sn.path || '').startsWith(`${it.mnt}/`);
      const snaps = this.zfs
        ? Object.keys(it.snaps).length
        : all.flatMap(([, o]) => Object.values(o.snaps)).filter((sn) => it.mnt && inside(sn)).length;
      const others = all.filter(([r, o]) => r.startsWith(`${rel}/`) && !o.store && (this.zfs || o.mnt)).length;
      const them = (n) => (n == 1 ? 'it' : 'them');
      if (snaps) return `This ${this.kind} contains ${count(snaps, 'snapshot')}. Delete ${them(snaps)} first.`;
      if (others)
        return `This ${this.kind} contains ${count(others, `other ${this.kind}`)}. Delete or move ${them(others)} first.`;
      return '';
    }

    // The folder of one subvolume's snapshots under .snapshots.
    drawStored(rel, depth) {
      const it = this.items[rel];
      const key = `snaps:${rel}`;
      const snaps = Object.keys(it.snaps).length;
      this.rows.push(
        this.row(`data-key="${esc(key)}"`, {
          check: checkbox('sb-grp', `data-rel="${esc(rel)}"`, this.allSelected(rel), 'Select all in this folder'),
          toggles: true,
          depth,
          name:
            `${this.caret(key, snaps)}${icon('folder-o')} <b>${esc(rel === '' ? this.pool : rel)}</b>` +
            (it.orphan ? ` ${icon('info-circle', `title="${notHere('btrfs')}" style="opacity:.7"`)}` : ''),
          type: it.orphan ? this.typeName(it) : 'Folder',
          snaps,
          actions: this.slots({ browse: browseLink(`${this.data.store}/${rel === '' ? '.root' : rel}`) }),
        }),
      );
      if (this.open.has(key)) this.drawSnaps(rel, depth + 1);
    }

    // folderHolds says why a folder can't be converted or deleted ('' when it can).
    folderHolds(rel, folder) {
      const inside = `${rel === '' ? '' : `${rel}/`}${folder}/`;
      const holds = Object.entries(this.items).some(([r, it]) => r.startsWith(inside) && !it.orphan);
      return holds ? `This folder holds ${this.kind}s` : '';
    }
    // Show folders: a plain one, to convert into a subvolume/dataset or, in
    // Destructive mode, delete. Both are grayed while it holds others.
    folderRow(rel, folder, depth) {
      const why = this.folderHolds(rel, folder);
      const trash = () => action('deletefolder', 'trash', why || 'Delete folder', why ? 'sb-blocked' : 'sb-danger');
      return this.row(`data-rel="${esc(rel)}" data-folder="${esc(folder)}"`, {
        depth,
        name: `${this.caret('', false)}${icon('folder-o')} ${esc(folder)}`,
        type: 'Folder',
        actions: this.slots({
          browse: browseLink(`${this.items[rel].mnt}/${folder}`),
          main: action('convert', 'magic', why || `Convert to a ${this.kind}`, why && 'sb-blocked'),
          delete: this.data.destructive ? trash() : '',
        }),
      });
    }

    // One row per group (see groupOf), newest first; expand one to see its snapshots.
    drawSnaps(rel, depth) {
      const groups = new Map();
      Object.entries(this.items[rel].snaps)
        .reverse()
        .forEach(([snap, sn]) => {
          const g = groupOf(sn.taken);
          groups.set(g, [...(groups.get(g) || []), snap]);
        });
      groups.forEach((snaps, g) => {
        const key = `group:${rel}\n${g}`;
        const all = snaps.every((s) => this.selected(rel, s));
        const kind = /^(?:month|quarter|year)/.exec(g)?.[0] || 'day';
        this.rows.push(
          this.row(`data-key="${esc(key)}"`, {
            check: checkbox('sb-group', `data-rel="${esc(rel)}" data-group="${esc(g)}"`, all, `Select this ${kind}`),
            toggles: true,
            depth,
            name: `${this.caret(key, true)}${icon('calendar')} <b>${esc(groupName(g))}</b>`,
            snaps: snaps.length,
          }),
        );
        if (this.open.has(key)) snaps.forEach((s) => this.rows.push(this.snapRow(rel, s, depth + 1)));
      });
    }

    snapRow(rel, snap, depth) {
      const sn = this.items[rel].snaps[snap];
      return this.row(`data-rel="${esc(rel)}" data-snap="${esc(snap)}"`, {
        check: checkbox('sb-sel', `data-rel="${esc(rel)}"`, this.selected(rel, snap)),
        depth,
        name: `${this.caret('', false)}${icon('camera', this.ids(sn))} ${this.snapName(snap, sn)}${lock(sn)}`,
        repl: this.replication(rel, sn),
        interval: [interval(snap), otherHolds(sn).length ? 'Hold' : ''].filter(Boolean).join(', '),
        type: 'Snapshot',
        used: this.used(sn.used),
        created: when(sn.created) || '—',
        actions: this.snapActions(rel, snap),
      });
    }
    // Orange when held, blue with a link icon when a replication base. A hold
    // for a remote server shows as a lock here, all others as the pin.
    snapName(snap, sn) {
      let name = esc(snap);
      if (sn.holds?.length) {
        const title = this.zfs ? `Held by ${sn.holds.join(', ')}` : 'Held';
        name = `<span class="sb-held" title="${esc(title)}">${name}</span>`;
      } else if (sn.base) name = `<span class="sb-base">${name}</span>`;
      if (sn.base) {
        const title =
          `Replication base: the newest snapshot shared with ${sn.base.join(', ')}. ` +
          'The next replication sends changes from it. Keep it.';
        name += ` <i class="fa fa-link sb-base" title="${esc(title)}"></i>`;
      }
      const sent = sentTo(sn);
      if (sent.length) {
        const title = `Last sent to ${sent.join(', ')}. Click to release.`;
        name += ` <a data-a="releasesent" title="${esc(title)}"><i class="fa fa-lock sb-held"></i></a>`;
      }
      return name;
    }
    snapActions(rel, snap) {
      const it = this.items[rel];
      const sn = it.snaps[snap];
      const live = !it.recv && !it.orphan && !it.prev;
      const icons = { browse: browseLink(sn.path) };
      const holds = otherHolds(sn);
      if (holds.length) {
        const title = this.zfs ? `Release (held by ${holds.join(', ')})` : 'Release';
        icons.main = action('release', 'thumb-tack', title, 'sb-held');
      } else {
        icons.main = action('hold', 'thumb-tack', 'Hold: keep until released');
      }
      // Any one, also received or with its subvolume gone.
      if (sn.ro && rel !== '' && this.canReplicate)
        icons.send = action('replicate', 'random', 'Send this snapshot to another pool or a remote server');
      icons.rename = action('renamesnap', 'pencil', 'Rename');
      // Delete and Rollback only in Destructive mode. Delete is grayed while it is held.
      const held = sn.holds?.length;
      if (this.data.destructive)
        icons.delete = action('deletesnap', 'trash', held ? 'Held: release it first' : 'Delete', held ? 'sb-blocked' : 'sb-danger');
      if (this.data.destructive && live)
        icons.back = this.isNewer(rel, snap)
          ? action('rollback', 'fast-forward', 'Fast forward to this snapshot', 'sb-danger')
          : action('rollback', 'backward', 'Roll back to this snapshot', 'sb-danger');
      return this.slots(icons);
    }
    // Ahead of the subvolume (btrfs, after a rollback; see filesystems.go): going
    // to it is a fast forward.
    isNewer(rel, snap) {
      return !!this.items[rel].snaps[snap].ahead;
    }

    // ---- Cells ----

    // btrfs sizes need quotas: a dash then says why.
    used(bytes) {
      const text = size(bytes, this.zfs) || '—';
      if (text != '—' || this.data.quota != 'off') return text;
      const where = this.top < 0 ? ' in the Snapshot Browser' : '';
      return `<span title="Sizes need btrfs quotas: use Show sizes (the pie icon) on the pool row${where}">—</span>`;
    }

    // bar draws Used or Free as Unraid does on Main ('' where that shows text,
    // or a size is not known; a received copy doesn't grow): page.bars[which]
    // gives its color for a percentage.
    bar({ used, free, recv }, which) {
      const color = this.page.bars?.[which];
      if (!color || recv || used == null || free == null || !(used + free)) return '';
      const [bytes, percent] =
        which == 'used' ? [used, (100 * used) / (used + free)] : [free, (100 * free) / (used + free)];
      const fill = `<span style="width:${percent.toFixed(1)}%" class="${color(percent)}"></span>`;
      return `<div class="usage-disk">${fill}<span>${size(bytes, this.zfs)}</span></div>`;
    }

    // replication: where a snapshot went (-> backup/appdata) or, on the pool
    // that received it, where it came from (<- cache/appdata). A remote server
    // shows by name only, with the full place in the tooltip: <- tower on what
    // it sent, -> tower on the newest snapshot sent there.
    replication(rel, sn) {
      const peers = (sn.peers || []).map((pool) => `${poolName(pool)}/${rel}`).join(', ');
      const out = [];
      if (sn.recv && this.sentFrom(rel)) out.push(this.fromServer(rel));
      else if (sn.recv) out.push(direction(`${LEFT} ${peers || 'another pool'}`, 'Received from another pool'));
      else if (peers) out.push(direction(`${RIGHT} ${peers}`, 'Replicated to another pool'));
      if (sn.remote) {
        const split = sn.remote.map((place) => [place.split('/')[0], place.slice(place.indexOf('/') + 1)]);
        const places = split.map(([server, pool]) => `${server}:${poolName(pool)}/${rel}`).join(', ');
        const servers = split.map(([server]) => server).join(', ');
        out.push(direction(`${RIGHT} ${servers}`, `The newest snapshot sent to ${places}`));
      }
      return out.join(' ');
    }
    // sentFrom: the place on a remote server a received copy came from.
    sentFrom(rel) {
      const from = this.items[rel]?.from || '';
      return from.indexOf(':') > 0 ? from : '';
    }
    fromServer(rel) {
      const from = this.sentFrom(rel);
      return direction(`${LEFT} ${from.split(':')[0]}`, `Received from ${placeName(from)}`);
    }
    // Where a received item came from: that place, or the pools sharing its
    // snapshots. For a deleted one those only have copies of it.
    receivedFrom(rel) {
      if (!received(this.items[rel])) return '';
      const peers = Object.values(this.items[rel].snaps).flatMap((sn) => sn.peers || []);
      return this.sentFrom(rel) || [...new Set(peers)].map((pool) => `${poolName(pool)}/${rel}`).join(', ');
    }

    // Notes on the pool row: sizes still being counted, excluded rows, copies
    // still being received.
    notes() {
      const receiving = this.items['']?.receiving;
      const notes = [];
      if (this.data.quota == 'counting') notes.push('counting sizes; Refresh in a bit');
      if (this.data.hidden) notes.push(`${this.data.hidden} excluded`);
      if (receiving) notes.push(`${receiving} replication ${receiving > 1 ? 'copies' : 'copy'} still receiving`);
      return notes.length ? direction(notes.join(', ')) : '';
    }

    // ---- Name column ----

    // Keeps the Name column at least as wide as the widest snapshot row would
    // be, collapsed or not, so the columns don't jump when you expand.
    measureColumns() {
      const cell = this.$body.find('td')[1];
      if (!cell) return;
      // Built from parts: the font shorthand can come back empty or with a
      // line height, which canvas ignores and falls back to 10px.
      const css = getComputedStyle(cell);
      measure.font = `${css.fontStyle} ${css.fontWeight} ${css.fontSize} ${css.fontFamily}`;
      const widths = Object.entries(this.items).flatMap(([rel, it]) => {
        const depth = this.depthOf(rel);
        const text = rel === '' ? `${baseName(this.pool)}   ${$(this.notes()).text()}` : baseName(rel);
        // Names are bold (about a tenth wider than measured).
        const own = 8 + depth * INDENT + 50 + measure.measureText(text).width * 1.1;
        if (it.store) return [own];
        // Snapshots sit under their group's row, on btrfs also under .snapshots and
        // their folder. 60: spacer, camera icon and lock.
        const snapDepth = (this.inStore(rel) ? this.depthOf('.snapshots') + 2 : depth + 1) + 1;
        const wide = (snap) => 8 + snapDepth * INDENT + 60 + measure.measureText(snap).width;
        // The rows of the groups, a level up: bold too.
        const groups = [...new Set(Object.values(it.snaps).map((sn) => groupOf(sn.taken)))];
        const grouped = (g) => 8 + (snapDepth - 1) * INDENT + 60 + measure.measureText(groupName(g)).width * 1.1;
        return [own, ...Object.keys(it.snaps).map(wide), ...groups.map(grouped)];
      });
      this.page.columnWidths(this.pool, Math.max(...widths), this.policyWidth());
    }
    // The width a Snapshots cell needs for the longest policy, with at most
    // three digits a count (a longer one ends in an ellipsis). Measured in such
    // a cell, so the page's own font, spacing and padding all count.
    policyWidth() {
      const policies = Object.values(this.items).flatMap((it) => it.policy || []);
      if (!policies.length) return 0;
      const texts = policies.map((policy) => policyText(policy).replace(/\d{4,}/g, '999'));
      const probes = [...new Set(texts)].map((text) => `<span class="sb-policy sb-probe">${text}</span>`);
      const $cell = this.$body.find('tr:first td').eq(3 + this.columns.indexOf('snaps'));
      const $probes = $(probes.join('')).appendTo($cell);
      const widest = Math.max(...$probes.get().map((probe) => probe.getBoundingClientRect().width));
      $probes.remove();
      return widest + $cell.outerWidth() - $cell.width();
    }
    depthOf(rel) {
      let depth = this.top;
      for (; rel !== ''; rel = this.listedParent(rel)) depth++;
      return depth;
    }

    // ---- Events ----

    wire() {
      const toggle = (set, key, on) => set[on ? 'add' : 'delete'](key);
      const onCheck = (cls, change) =>
        this.$body.on('change', `input.${cls}`, (e) => {
          change(e.target.dataset, e.target.checked, $(e.target).closest('tr')[0].dataset);
          this.render();
        });
      onCheck('sb-sel', ({ rel }, on, { snap }) => this.select(rel, [snap], on));
      onCheck('sb-grp', ({ rel }, on) => this.selectSnaps(rel, on));
      onCheck('sb-vol', ({ rel }, on) => this.selectVol(rel, on));
      onCheck('sb-group', ({ rel, group }, on) => {
        const { snaps } = this.items[rel];
        const inGroup = Object.keys(snaps).filter((s) => groupOf(snaps[s].taken) == group);
        this.select(rel, inGroup, on);
      });
      this.$body.on('click', '.sb-toggle', (e) => {
        const { key, rel } = $(e.target).closest('tr')[0].dataset;
        toggle(this.open, key ?? rel, !this.open.has(key ?? rel));
        this.render();
      });
      this.$body.on('click', 'a[data-a]', (e) => {
        const { rel, snap = '', folder } = $(e.currentTarget).closest('tr')[0].dataset;
        sbPoolActions[e.currentTarget.dataset.a](this, rel, snap, folder);
      });
    }
  }

  // What a page's tables know of the remote servers' copies (cmd remotebases).
  // Asked after the tables show, so a server that is off never holds the page
  // up, and once for all the pools that load together. list() gives the tables.
  function remotes(list) {
    let answer = null; // the last one, {bases, unknown}, or null before the first
    let timer = null;
    let asked = 0;
    let again = false; // ask the servers now, not by their last answer
    return {
      fresh: () => (again = true),
      remoteBases: () => answer?.bases || {},
      askRemotes() {
        clearTimeout(timer);
        timer = setTimeout(() => {
          if (!list().some((t) => t.hasRemotes)) return;
          const mine = ++asked;
          const show = (reply) => {
            if (mine != asked) return;
            again = false;
            answer = reply;
            list().forEach((t) => t.remotesChanged());
          };
          post({ cmd: 'remotebases', refresh: again ? 1 : '' }, show, { quiet: true, failed: () => {} });
        }, 200);
      },
      // What a delete popup adds when a remote server's bases are not known, as
      // the snapshot could be one.
      remoteWarning(tables) {
        if (!tables.some((t) => t.hasRemotes)) return '';
        if (!answer) return 'The remote servers have not answered yet: this could be a replication base for one.';
        const silent = Object.keys(answer.unknown);
        if (!silent.length) return '';
        return `Could not ask <b>${esc(silent.join(', '))}</b> which snapshots it has: this could be its
          replication base.`;
      },
    };
  }

  Object.assign(PoolTable, { sentTo, remotes });
  window.SbPoolTable = PoolTable;
})();
