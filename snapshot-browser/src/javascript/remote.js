// The Remote tab: this server's key, the remote servers, and which of them this one sends to and accepts copies
// from. Restoring from one is in remote-restore.js.
$(() => {
  const { escapeHtml, makeIcon, poolName, postCommand } = sb;

  // One row per remote server, as saved and as shown on the page, tied by id. was: the name it is saved under;
  // send, offer: sent to, and the pools it offers; accept, pools, from: onto which pools, from which hosts.
  let savedRows = [];
  let pageRows = [];
  let localPools = {}; // the pools here, by name => btrfs or zfs
  let localKey = '';
  let lastId = 0;

  // Each section has its own Apply and Reset. The fields it saves:
  const SECTIONS = {
    servers: ['key', 'host', 'port'],
    send: ['send'],
    accept: ['accept', 'pools', 'from'],
  };

  const cloneValue = (value) => JSON.parse(JSON.stringify(value));
  const findRow = (rows, id) => rows.find((row) => row.id == id);
  const copyFields = (targetRow, srcRow, section) => SECTIONS[section].forEach((field) => (targetRow[field] = cloneValue(srcRow[field])));
  const trimText = (value) => String(value ?? '').trim();

  // ---- Names and keys ----

  // A server is named by the comment at the end of its key
  // (snapshot-browser@tower), as nameFromKey in remote.go.
  function keyName(key) {
    const comment = trimText(key).split(/\s+/).slice(2).join(' ');
    const host = comment.slice(comment.lastIndexOf('@') + 1).split('.')[0];
    return host
      .replace(/[^A-Za-z0-9_-]+/g, '-')
      .replace(/^[-_]+/, '')
      .slice(0, 32);
  }
  const withoutComment = (key) => trimText(key).split(/\s+/).slice(0, 2).join(' ');
  const serverName = (row) => keyName(row.key) || row.was || '';
  const address = (row) => escapeHtml(row.host) + (String(row.port) == '22' ? '' : `:${escapeHtml(row.port)}`);

  // ---- What changed ----

  function isChanged(section) {
    const rowValues = (row) => SECTIONS[section].map((field) => (Array.isArray(row[field]) ? row[field] : trimText(row[field])));
    const isSame = (a, b) => JSON.stringify(a) == JSON.stringify(b);
    // The server list: rows added, removed or edited too.
    const listValues = (rows) => rows.map((row) => [row.id, ...rowValues(row)]);
    if (section == 'servers') return !isSame(listValues(pageRows), listValues(savedRows));
    return savedRows.some((row) => {
      const pageRow = findRow(pageRows, row.id);
      return pageRow && !isSame(rowValues(pageRow), rowValues(row));
    });
  }
  function showChanges() {
    Object.keys(SECTIONS).forEach((section) => {
      const buttons = `.sbm-save[data-section=${section}],.sbm-undo[data-section=${section}]`;
      $(buttons).prop('disabled', !isChanged(section));
    });
  }

  // ---- Tables ----

  const noteHtml = (text) => `<span class="sbs-empty">${text}</span>`;
  const checkbox = (className, isOn, isDisabled) =>
    `<td><input type="checkbox" class="${className}"${isOn ? ' checked' : ''}${isDisabled ? ' disabled' : ''}></td>`;
  const listName = (row, i) => escapeHtml(serverName(row) || `server ${i + 1}`);

  function serverNameCell(row) {
    const name = serverName(row);
    let warning = '';
    if (row.key && withoutComment(row.key) == withoutComment(localKey)) warning = "this server's own key";
    else if (row.key && !name) warning = 'no name at the end of the key';
    const warningIcon = warning && `<br><span class="sb-warn">${makeIcon('exclamation-triangle')} ${warning}</span>`;
    return `<td class="nm">${name ? escapeHtml(name) : noteHtml('from the key')}${warningIcon}</td>`;
  }
  function serverRow(row, i) {
    return `<tr data-i="${i}">${serverNameCell(row)}
      <td><textarea class="key" data-field="key" placeholder="ssh-ed25519 AAAA… snapshot-browser@tower">${escapeHtml(row.key)}</textarea></td>
      <td><input type="text" class="host" data-field="host" value="${escapeHtml(row.host)}" placeholder="only accept from it"></td>
      <td><input type="text" class="port" data-field="port" value="${escapeHtml(row.port)}"></td>
      <td>${makeIcon('trash act del', 'title="Remove (its copies stay)"')}</td></tr>`;
  }
  // Not saved yet: picked once Remote Servers is applied.
  function unsavedRow(row, i, columns) {
    return `<tr data-i="${i}" class="off">${checkbox('', false, true)}<td class="nm">${listName(row, i)}</td>
      <td colspan="${columns}" class="sbs-empty">Apply Remote Servers first</td></tr>`;
  }
  function sendRow(row, i) {
    // Sent to as saved: its saved host, which Apply above would change.
    const savedRow = findRow(savedRows, row.id);
    if (!savedRow) return unsavedRow(row, i, 3);
    const hasNoHost = !trimText(savedRow.host);
    const testIcon = savedRow.send ? makeIcon('plug act test', 'title="Test the connection"') : '';
    return `<tr data-i="${i}">${checkbox('send', row.send, hasNoHost && !row.send)}
      <td class="nm">${listName(row, i)}</td><td>${hasNoHost ? noteHtml('no host: add one above') : address(savedRow)}</td>
      <td class="offer">${row.send ? describeOffer(row.offer) : ''}</td><td>${testIcon}<span class="res"></span></td></tr>`;
  }
  // The pools a server offers this one, as its last test found them.
  function describeOffer(pools) {
    const list = Object.entries(pools || {}).map(([pool, fs]) => `${escapeHtml(poolName(pool))} ${noteHtml(`(${escapeHtml(fs)})`)}`);
    return list.join(', ') || noteHtml('test to find out');
  }
  // What the closed list of pools says: a few by name, else how many.
  function describePicked(pools) {
    if (!pools.length) return noteHtml('pick pools');
    return pools.length > 3 ? `${pools.length} pools` : pools.map((pool) => escapeHtml(poolName(pool))).join(', ');
  }
  function acceptRow(row, i) {
    if (!findRow(savedRows, row.id)) return unsavedRow(row, i, 2);
    const pools = [...new Set([...Object.keys(localPools), ...row.pools])].map((pool) => {
      const checked = row.pools.includes(pool) ? ' checked' : '';
      return `<label class="pl"><input type="checkbox" class="pool" value="${escapeHtml(pool)}"${checked}>${escapeHtml(poolName(pool))}
        ${noteHtml(`(${escapeHtml(localPools[pool] || 'not mounted')})`)}</label>`;
    });
    return `<tr data-i="${i}">${checkbox('accept', row.accept)}
      <td class="nm">${listName(row, i)}</td><td class="onto"><details class="pick">
        <summary><span class="picked">${describePicked(row.pools)}</span></summary><div class="open"><div class="list">${pools.join('')}</div>
        <a class="close">...close</a></div></details></td>
      <td><input type="text" class="from" value="${escapeHtml(row.from)}" placeholder="any host"></td></tr>`;
  }
  // Restore from remote servers: the servers sent to, as saved.
  function restoreRow(row) {
    const name = escapeHtml(serverName(row));
    return `<tr><td class="nm">${name}</td><td>${address(row)}</td>
      <td><input type="button" class="sbm-restore" data-server="${name}" value="Restore Snapshot"><span class="res"></span></td></tr>`;
  }

  function draw() {
    const emptyRow = (columns, text) => `<tr><td colspan="${columns}" class="sbs-empty">${text}</td></tr>`;
    const fillTable = (tableSelector, rows, none) => $(`${tableSelector} tbody`).html(rows.join('') || none);
    fillTable('#sbm-servers', pageRows.map(serverRow), emptyRow(5, 'No servers yet.'));
    fillTable('#sbm-send', pageRows.map(sendRow), emptyRow(5, 'Add a server above.'));
    fillTable('#sbm-accept', pageRows.map(acceptRow), emptyRow(4, 'Add a server above.'));
    fillTable('#sbm-inv', savedRows.filter((row) => row.send).map(restoreRow), emptyRow(1, 'No servers to send to yet.'));
    showChanges();
  }

  // ---- Edits ----

  const rowIndex = (element) => $(element).closest('tr').data('i');
  const rowOf = (element) => pageRows[rowIndex(element)];

  $('#sbm-servers').on('input change', '[data-field]', (event) => {
    const { field } = event.target.dataset;
    const i = rowIndex(event.target);
    pageRows[i][field] = field == 'port' ? parseInt(event.target.value, 10) || event.target.value : event.target.value;
    // The name shows in the lists below too; those keep the saved host.
    if (field == 'key') {
      $(event.target).closest('tr').children('.nm').replaceWith(serverNameCell(pageRows[i]));
      $(`#sbm-send tr[data-i=${i}] .nm, #sbm-accept tr[data-i=${i}] .nm`).html(listName(pageRows[i], i));
    }
    showChanges();
  });
  $('#sbm-servers').on('click', '.del', (event) => {
    pageRows.splice(rowIndex(event.target), 1);
    draw();
  });
  $('#sbm-addserver').click(() => {
    pageRows.push({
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
  $('#sbm-send').on('change', '.send', (event) => {
    rowOf(event.target).send = event.target.checked;
    draw();
  });
  $('#sbm-accept').on('change', '.accept', (event) => {
    const row = rowOf(event.target);
    const poolNames = Object.keys(localPools);
    row.accept = event.target.checked;
    // Ticked with nothing picked: the only pool there is, picked for it.
    if (row.accept && !row.pools.length && poolNames.length == 1) row.pools = poolNames;
    draw();
  });
  $('#sbm-accept').on('change', '.pool', (event) => {
    const $picked = $(event.target).closest('td').find('.pool:checked');
    const row = rowOf(event.target);
    row.pools = $picked.map((i, box) => box.value).get();
    $(event.target).closest('details').find('.picked').html(describePicked(row.pools));
    showChanges();
  });
  // The list of pools closes on ...close, a click elsewhere or Escape, as Unraid's own do. It lies over the
  // page, so it needs the page's own color behind it.
  $('#sbm-accept').on('click', 'summary', (event) => {
    const color = [document.body, document.documentElement]
      .map((element) => getComputedStyle(element).backgroundColor)
      .find((colorText) => !/^(transparent|rgba\(.*, 0\))$/.test(colorText));
    $(event.currentTarget)
      .next()
      .css('background-color', color || '#fff');
  });
  $(document).on('click keydown', (event) => {
    if (event.type == 'keydown' && event.key != 'Escape') return;
    const openList = event.type == 'click' && !$(event.target).is('.close') && $(event.target).closest('details')[0];
    $('#sbm-accept details[open]')
      .not(openList || [])
      .prop('open', false);
  });
  $('#sbm-accept').on('input', '.from', (event) => {
    rowOf(event.target).from = event.target.value;
    showChanges();
  });

  // ---- Apply and Reset ----

  // Makes rows of what the server has saved (showServers in remote.go), in its order, with the given ids or new
  // ones.
  function makeRows(reply, rowIds) {
    return reply.servers.map(({ name, key, host, port }, i) => {
      const sendEntry = reply.send.find((entry) => entry.name == name);
      const acceptEntry = reply.accept.find((entry) => entry.name == name);
      return {
        id: rowIds ? rowIds[i] : ++lastId,
        // A key saved without its comment shows with the name it has.
        key: keyName(key) ? key : `${key} snapshot-browser@${name}`,
        ...{ was: name, host, port },
        ...{ send: !!sendEntry, offer: sendEntry?.pools || {} },
        ...{ accept: !!acceptEntry?.enabled, pools: acceptEntry?.pools || [], from: acceptEntry?.from || '' },
      };
    });
  }

  // Apply sends its section as it is on the page and the other two as saved,
  // so their unsaved changes stay on the page.
  $('.sbm-save').click((event) => {
    const { section } = event.target.dataset;
    const rows = section == 'servers' ? pageRows : savedRows;
    const sendList = [];
    const acceptList = [];
    rows.forEach((row, i) => {
      const savedRow = findRow(savedRows, row.id);
      const pageRow = findRow(pageRows, row.id) || row;
      const rowToSend = section == 'send' ? pageRow : savedRow;
      const rowToAccept = section == 'accept' ? pageRow : savedRow;
      // A server whose host is being taken away is no longer sent to.
      if (rowToSend?.send && trimText(row.host)) sendList.push(i);
      if (rowToAccept?.accept || rowToAccept?.pools.length)
        acceptList.push({
          server: i,
          pools: rowToAccept.pools,
          from: trimText(rowToAccept.from),
          enabled: rowToAccept.accept,
        });
    });
    const servers = rows.map((row) => ({ key: row.key, host: trimText(row.host), port: Number(row.port) || 22 }));
    const toJson = JSON.stringify;
    const args = { cmd: 'saveremotes', servers: toJson(servers), send: toJson(sendList), accept: toJson(acceptList) };
    postCommand(args, (reply) => {
      const rowIds = rows.map((row) => row.id);
      savedRows = makeRows(reply, rowIds);
      showApplied(section);
    });
  });
  // The section applied shows what was saved, and what that changed; unsaved
  // changes to the others stay.
  function showApplied(section) {
    if (section == 'servers') {
      pageRows = savedRows.map((row, i) => {
        const newRow = cloneValue(row);
        copyFields(newRow, pageRows[i], 'send');
        copyFields(newRow, pageRows[i], 'accept');
        if (!trimText(row.host)) newRow.send = false;
        return newRow;
      });
    } else {
      pageRows.forEach((row) => {
        const newRow = findRow(savedRows, row.id);
        if (!newRow) return;
        copyFields(row, newRow, section);
        row.was = newRow.was;
        row.offer = newRow.offer;
      });
    }
    draw();
    // Servers just picked to send to: find out what they offer.
    if (section == 'send')
      $('#sbm-send .test').each((i, testButton) => {
        if (!Object.keys(rowOf(testButton).offer).length) testServer(testButton);
      });
  }
  // Reset: the section as saved. The server list: removed rows come back,
  // added ones go.
  $('.sbm-undo').click((event) => {
    const { section } = event.target.dataset;
    if (section == 'servers') {
      pageRows = savedRows.map((row) => {
        const resetRow = cloneValue(row);
        const pageRow = findRow(pageRows, row.id);
        if (pageRow) ['send', 'accept'].forEach((otherSection) => copyFields(resetRow, pageRow, otherSection));
        return resetRow;
      });
    } else {
      pageRows.forEach((row) => {
        const savedRow = findRow(savedRows, row.id);
        if (savedRow) copyFields(row, savedRow, section);
      });
    }
    draw();
  });

  // ---- Test ----

  // Logs in to a server as saved, and shows the pools it offers.
  function testServer(testButton) {
    const row = rowOf(testButton);
    const savedRow = findRow(savedRows, row.id);
    const $result = $(testButton)
      .siblings('.res')
      .html(` ${makeIcon('spinner fa-spin')}`);
    const showFailed = (text) => {
      const shortText = text.length > 80 ? `${text.slice(0, 80)}…` : text;
      $result.html(` <span class="sb-warn" title="${escapeHtml(text)}">${makeIcon('times')} ${escapeHtml(shortText)}</span>`);
    };
    const showResult = (reply) => {
      const { host, you: acceptedAs, pools } = reply.info;
      const emptyText = Object.keys(pools || {}).length ? '' : ' <span class="sb-warn">but offers no mounted pool</span>';
      $result.html(
        ` <span class="ok">${makeIcon('check')} ${escapeHtml(host)} accepts us as <b>${escapeHtml(acceptedAs)}</b></span>${emptyText}`,
      );
      row.offer = savedRow.offer = reply.send.find((entry) => entry.name == savedRow.was)?.pools || {};
      $result.closest('tr').find('.offer').html(describeOffer(row.offer));
    };
    postCommand({ cmd: 'testremote', server: savedRow.was }, showResult, { failed: showFailed, quiet: true });
  }
  $('#sbm-send').on('click', '.test', (event) => testServer(event.target));

  // ---- Restore ----

  $('#sbm-inv').on('click', '.sbm-restore', (event) => {
    const { server } = event.target.dataset;
    const $button = $(event.target).prop('disabled', true);
    const $result = $button.siblings('.res').html(` ${makeIcon('spinner fa-spin')}`);
    const always = () => {
      $button.prop('disabled', false);
      $result.empty();
    };
    postCommand({ cmd: 'remoteinv', server }, (reply) => sbRemoteRestore(server, reply), { always, quiet: true });
  });

  // ---- This server's key ----

  $('#sbm-copy').click((event) => {
    const key = $('#sbm-key')[0];
    key.select();
    if (navigator.clipboard) navigator.clipboard.writeText(key.value);
    else document.execCommand('copy');
    $(event.target).val('Copied');
    setTimeout(() => $(event.target).val('Copy key'), 1500);
  });

  postCommand({ cmd: 'remotes' }, (reply) => {
    localKey = reply.key;
    localPools = reply.pools || {};
    $('#sbm-key').val(localKey);
    $('#sbm-host').text(reply.host ? ` (${reply.host})` : '');
    savedRows = makeRows(reply);
    pageRows = cloneValue(savedRows);
    draw();
  });
});
