// The Remote tab: this server's key, the remote servers, which of them this
// one sends to and accepts copies from. Restoring from one is in
// remote-restore.js.
$(() => {
  const { esc, icon, poolName, post } = sb;

  // One row per remote server, with what is picked for it in each section:
  //   key, host, port      as on the page
  //   was                  the name it is saved under
  //   send, offer          sent to; the pools it offers, by name
  //   accept, pools, from  accepted from, onto which pools, from which hosts
  // saved are the rows as saved, page the rows as shown; id ties them.
  let saved = [];
  let page = [];
  let myPools = {}; // the pools here, by name => btrfs or zfs
  let myKey = '';
  let lastId = 0;

  // Each section has its own Apply and Reset. The fields it saves:
  const SECTIONS = {
    servers: ['key', 'host', 'port'],
    send: ['send'],
    accept: ['accept', 'pools', 'from'],
  };

  const copy = (value) => JSON.parse(JSON.stringify(value));
  const byId = (rows, id) => rows.find((row) => row.id == id);
  const take = (to, from, section) => SECTIONS[section].forEach((field) => (to[field] = copy(from[field])));
  const trimmed = (value) => String(value ?? '').trim();

  // ---- Names and keys ----

  // A server is named by the comment at the end of its key
  // (snapshot-browser@tower), as keyName in remote.go.
  function keyName(key) {
    const comment = trimmed(key).split(/\s+/).slice(2).join(' ');
    const host = comment.slice(comment.lastIndexOf('@') + 1).split('.')[0];
    return host
      .replace(/[^A-Za-z0-9_-]+/g, '-')
      .replace(/^[-_]+/, '')
      .slice(0, 32);
  }
  const withoutComment = (key) => trimmed(key).split(/\s+/).slice(0, 2).join(' ');
  const serverName = (row) => keyName(row.key) || row.was || '';
  const address = (row) => esc(row.host) + (String(row.port) == '22' ? '' : `:${esc(row.port)}`);

  // ---- What changed ----

  function changed(section) {
    const values = (row) =>
      SECTIONS[section].map((field) => (Array.isArray(row[field]) ? row[field] : trimmed(row[field])));
    const same = (a, b) => JSON.stringify(a) == JSON.stringify(b);
    // The server list: rows added, removed or edited too.
    const listed = (rows) => rows.map((row) => [row.id, ...values(row)]);
    if (section == 'servers') return !same(listed(page), listed(saved));
    return saved.some((row) => {
      const now = byId(page, row.id);
      return now && !same(values(now), values(row));
    });
  }
  function showChanges() {
    Object.keys(SECTIONS).forEach((section) => {
      const buttons = `.sbm-save[data-section=${section}],.sbm-undo[data-section=${section}]`;
      $(buttons).prop('disabled', !changed(section));
    });
  }

  // ---- Tables ----

  const note = (text) => `<span class="sbs-empty">${text}</span>`;
  const checkbox = (cls, on, disabled) =>
    `<td><input type="checkbox" class="${cls}"${on ? ' checked' : ''}${disabled ? ' disabled' : ''}></td>`;
  const listName = (row, i) => esc(serverName(row) || `server ${i + 1}`);

  function serverNameCell(row) {
    const name = serverName(row);
    let warning = '';
    if (row.key && withoutComment(row.key) == withoutComment(myKey)) warning = "this server's own key";
    else if (row.key && !name) warning = 'no name at the end of the key';
    const sign = warning && `<br><span class="sb-warn">${icon('exclamation-triangle')} ${warning}</span>`;
    return `<td class="nm">${name ? esc(name) : note('from the key')}${sign}</td>`;
  }
  function serverRow(row, i) {
    return `<tr data-i="${i}">${serverNameCell(row)}
      <td><textarea class="key" data-field="key" placeholder="ssh-ed25519 AAAA… snapshot-browser@tower">${esc(row.key)}</textarea></td>
      <td><input type="text" class="host" data-field="host" value="${esc(row.host)}" placeholder="only accept from it"></td>
      <td><input type="text" class="port" data-field="port" value="${esc(row.port)}"></td>
      <td>${icon('trash act del', 'title="Remove (its copies stay)"')}</td></tr>`;
  }
  // Not saved yet: picked once Remote Servers is applied.
  function unsavedRow(row, i, columns) {
    return `<tr data-i="${i}" class="off">${checkbox('', false, true)}<td class="nm">${listName(row, i)}</td>
      <td colspan="${columns}" class="sbs-empty">Apply Remote Servers first</td></tr>`;
  }
  function sendRow(row, i) {
    // Sent to as saved: its saved host, which Apply above would change.
    const was = byId(saved, row.id);
    if (!was) return unsavedRow(row, i, 3);
    const noHost = !trimmed(was.host);
    const test = was.send ? icon('plug act test', 'title="Test the connection"') : '';
    return `<tr data-i="${i}"${row.send ? '' : ' class="off"'}>${checkbox('send', row.send, noHost && !row.send)}
      <td class="nm">${listName(row, i)}</td><td>${noHost ? note('no host: add one above') : address(was)}</td>
      <td class="offer">${row.send ? offered(row.offer) : ''}</td><td>${test}<span class="res"></span></td></tr>`;
  }
  // The pools a server offers this one, as its last test found them.
  function offered(pools) {
    const list = Object.entries(pools || {}).map(([pool, fs]) => `${esc(poolName(pool))} ${note(`(${esc(fs)})`)}`);
    return list.join(', ') || note('test to find out');
  }
  // What the closed list of pools says: a few by name, else how many.
  function poolsPicked(pools) {
    if (!pools.length) return note('pick pools');
    return pools.length > 3 ? `${pools.length} pools` : pools.map((pool) => esc(poolName(pool))).join(', ');
  }
  function acceptRow(row, i) {
    if (!byId(saved, row.id)) return unsavedRow(row, i, 2);
    const pools = [...new Set([...Object.keys(myPools), ...row.pools])].map((pool) => {
      const checked = row.pools.includes(pool) ? ' checked' : '';
      return `<label class="pl"><input type="checkbox" class="pool" value="${esc(pool)}"${checked}>${esc(poolName(pool))}
        ${note(`(${esc(myPools[pool] || 'not mounted')})`)}</label>`;
    });
    return `<tr data-i="${i}"${row.accept ? '' : ' class="off"'}>${checkbox('accept', row.accept)}
      <td class="nm">${listName(row, i)}</td><td class="onto"><details class="pick">
        <summary><span class="picked">${poolsPicked(row.pools)}</span></summary><div class="open"><div class="list">${pools.join('')}</div>
        <a class="close">...close</a></div></details></td>
      <td><input type="text" class="from" value="${esc(row.from)}" placeholder="any host"></td></tr>`;
  }
  // Restore from remote servers: the servers sent to, as saved.
  function restoreRow(row) {
    const name = esc(serverName(row));
    return `<tr><td class="nm">${name}</td><td>${address(row)}</td>
      <td><input type="button" class="sbm-restore" data-server="${name}" value="Restore Snapshot"><span class="res"></span></td></tr>`;
  }

  function draw() {
    const empty = (columns, text) => `<tr><td colspan="${columns}" class="sbs-empty">${text}</td></tr>`;
    const fill = (table, rows, none) => $(`${table} tbody`).html(rows.join('') || none);
    fill('#sbm-servers', page.map(serverRow), empty(5, 'No servers yet.'));
    fill('#sbm-send', page.map(sendRow), empty(5, 'Add a server above.'));
    fill('#sbm-accept', page.map(acceptRow), empty(4, 'Add a server above.'));
    fill('#sbm-inv', saved.filter((row) => row.send).map(restoreRow), empty(1, 'No servers to send to yet.'));
    showChanges();
  }

  // ---- Edits ----

  const rowIndex = (el) => $(el).closest('tr').data('i');
  const rowOf = (el) => page[rowIndex(el)];

  $('#sbm-servers').on('input change', '[data-field]', (e) => {
    const { field } = e.target.dataset;
    const i = rowIndex(e.target);
    page[i][field] = field == 'port' ? parseInt(e.target.value, 10) || e.target.value : e.target.value;
    // The name shows in the lists below too; those keep the saved host.
    if (field == 'key') {
      $(e.target).closest('tr').children('.nm').replaceWith(serverNameCell(page[i]));
      $(`#sbm-send tr[data-i=${i}] .nm, #sbm-accept tr[data-i=${i}] .nm`).html(listName(page[i], i));
    }
    showChanges();
  });
  $('#sbm-servers').on('click', '.del', (e) => {
    page.splice(rowIndex(e.target), 1);
    draw();
  });
  $('#sbm-addserver').click(() => {
    page.push({
      id: ++lastId,
      key: '',
      host: '',
      port: 22,
      send: false,
      offer: {},
      accept: false,
      pools: [],
      from: '',
    });
    draw();
    $('#sbm-servers tbody tr:last .key').focus();
  });
  $('#sbm-send').on('change', '.send', (e) => {
    rowOf(e.target).send = e.target.checked;
    draw();
  });
  $('#sbm-accept').on('change', '.accept', (e) => {
    const row = rowOf(e.target);
    const all = Object.keys(myPools);
    row.accept = e.target.checked;
    // Ticked with nothing picked: the only pool there is, picked for it.
    if (row.accept && !row.pools.length && all.length == 1) row.pools = all;
    draw();
  });
  $('#sbm-accept').on('change', '.pool', (e) => {
    const $picked = $(e.target).closest('td').find('.pool:checked');
    const row = rowOf(e.target);
    row.pools = $picked.map((i, box) => box.value).get();
    $(e.target).closest('details').find('.picked').html(poolsPicked(row.pools));
    showChanges();
  });
  // The list of pools closes on ...close, a click elsewhere or Escape, as
  // Unraid's own lists of checkboxes do. It lies over the page, so it needs the
  // page's own color behind it, whatever the theme.
  $('#sbm-accept').on('click', 'summary', (e) => {
    const color = [document.body, document.documentElement]
      .map((el) => getComputedStyle(el).backgroundColor)
      .find((c) => !/^(transparent|rgba\(.*, 0\))$/.test(c));
    $(e.currentTarget).next().css('background-color', color || '#fff');
  });
  $(document).on('click keydown', (e) => {
    if (e.type == 'keydown' && e.key != 'Escape') return;
    const inside = e.type == 'click' && !$(e.target).is('.close') && $(e.target).closest('details')[0];
    $('#sbm-accept details[open]').not(inside || []).prop('open', false);
  });
  $('#sbm-accept').on('input', '.from', (e) => {
    rowOf(e.target).from = e.target.value;
    showChanges();
  });

  // ---- Apply and Reset ----

  // rowsFrom makes rows of what the server has saved (serverList in remote.go),
  // in its order, with the given ids or new ones.
  function rowsFrom(reply, ids) {
    return reply.servers.map(({ name, key, host, port }, i) => {
      const send = reply.send.find((s) => s.name == name);
      const accept = reply.accept.find((a) => a.name == name);
      return {
        id: ids ? ids[i] : ++lastId,
        // A key saved without its comment shows with the name it has.
        key: keyName(key) ? key : `${key} snapshot-browser@${name}`,
        ...{ was: name, host, port },
        ...{ send: !!send, offer: send?.pools || {} },
        ...{ accept: !!accept?.enabled, pools: accept?.pools || [], from: accept?.from || '' },
      };
    });
  }

  // Apply sends its section as it is on the page and the other two as saved,
  // so their unsaved changes stay on the page.
  $('.sbm-save').click((e) => {
    const { section } = e.target.dataset;
    const list = section == 'servers' ? page : saved;
    const send = [];
    const accept = [];
    list.forEach((row, i) => {
      const was = byId(saved, row.id);
      const now = byId(page, row.id) || row;
      const sends = section == 'send' ? now : was;
      const accepts = section == 'accept' ? now : was;
      // A server whose host is being taken away is no longer sent to.
      if (sends?.send && trimmed(row.host)) send.push(i);
      if (accepts?.accept || accepts?.pools.length)
        accept.push({ server: i, pools: accepts.pools, from: trimmed(accepts.from), enabled: accepts.accept });
    });
    const servers = list.map((row) => ({ key: row.key, host: trimmed(row.host), port: Number(row.port) || 22 }));
    const json = JSON.stringify;
    const args = { cmd: 'saveremotes', servers: json(servers), send: json(send), accept: json(accept) };
    post(args, (reply) => {
      const ids = list.map((row) => row.id);
      saved = rowsFrom(reply, ids);
      showApplied(section);
    });
  });
  // The section applied shows what was saved, and what that changed; unsaved
  // changes to the others stay.
  function showApplied(section) {
    if (section == 'servers') {
      page = saved.map((row, i) => {
        const now = copy(row);
        take(now, page[i], 'send');
        take(now, page[i], 'accept');
        if (!trimmed(row.host)) now.send = false;
        return now;
      });
    } else {
      page.forEach((row) => {
        const now = byId(saved, row.id);
        if (!now) return;
        take(row, now, section);
        row.was = now.was;
        row.offer = now.offer;
      });
    }
    draw();
    // Servers just picked to send to: find out what they offer.
    if (section == 'send')
      $('#sbm-send .test').each((i, plug) => {
        if (!Object.keys(rowOf(plug).offer).length) test(plug);
      });
  }
  // Reset: the section as saved. The server list: removed rows come back,
  // added ones go.
  $('.sbm-undo').click((e) => {
    const { section } = e.target.dataset;
    if (section == 'servers') {
      page = saved.map((row) => {
        const back = copy(row);
        const now = byId(page, row.id);
        if (now) ['send', 'accept'].forEach((other) => take(back, now, other));
        return back;
      });
    } else {
      page.forEach((row) => {
        const was = byId(saved, row.id);
        if (was) take(row, was, section);
      });
    }
    draw();
  });

  // ---- Test ----

  // Logs in to a server as saved, and shows the pools it offers.
  function test(plug) {
    const row = rowOf(plug);
    const was = byId(saved, row.id);
    const $result = $(plug)
      .siblings('.res')
      .html(` ${icon('spinner fa-spin')}`);
    const failed = (text) => {
      const short = text.length > 80 ? `${text.slice(0, 80)}…` : text;
      $result.html(` <span class="sb-warn" title="${esc(text)}">${icon('times')} ${esc(short)}</span>`);
    };
    const show = (reply) => {
      const { host, you, pools } = reply.info;
      const none = Object.keys(pools || {}).length ? '' : ' <span class="sb-warn">but offers no mounted pool</span>';
      $result.html(` <span class="ok">${icon('check')} ${esc(host)} accepts us as <b>${esc(you)}</b></span>${none}`);
      row.offer = was.offer = reply.send.find((s) => s.name == was.was)?.pools || {};
      $result.closest('tr').find('.offer').html(offered(row.offer));
    };
    post({ cmd: 'testremote', server: was.was }, show, { failed, quiet: true });
  }
  $('#sbm-send').on('click', '.test', (e) => test(e.target));

  // ---- Restore ----

  $('#sbm-inv').on('click', '.sbm-restore', (e) => {
    const { server } = e.target.dataset;
    const $button = $(e.target).prop('disabled', true);
    const $result = $button.siblings('.res').html(` ${icon('spinner fa-spin')}`);
    const always = () => {
      $button.prop('disabled', false);
      $result.empty();
    };
    post({ cmd: 'remoteinv', server }, (reply) => sbRemoteRestore(server, reply), { always, quiet: true });
  });

  // ---- This server's key ----

  $('#sbm-copy').click((e) => {
    const key = $('#sbm-key')[0];
    key.select();
    if (navigator.clipboard) navigator.clipboard.writeText(key.value);
    else document.execCommand('copy');
    $(e.target).val('Copied');
    setTimeout(() => $(e.target).val('Copy key'), 1500);
  });

  post({ cmd: 'remotes' }, (reply) => {
    myKey = reply.key;
    myPools = reply.pools || {};
    $('#sbm-key').val(myKey);
    $('#sbm-host').text(reply.host ? ` (${reply.host})` : '');
    saved = rowsFrom(reply);
    page = copy(saved);
    draw();
  });
});
