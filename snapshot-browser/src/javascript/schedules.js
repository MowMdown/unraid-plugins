// The Schedules tab: scheduled snapshots (jobs), scheduled replication
// (repls), retention policies and exclusions.
$(() => {
  const { escapeHtml, makeIcon, makeOption, poolName, padTwo, openLater, showInfo, showSuccess, askUser, postCommand } = sb;

  const PERIODS = ['frequent', 'hourly', 'daily', 'weekly', 'monthly', 'yearly'];
  // What a policy counts: newest is how many are never pruned, of any period.
  const COUNTS = [...PERIODS, 'newest'];
  const EVERY = {
    frequent: 'frequently',
    hourly: 'hourly',
    daily: 'daily',
    weekly: 'weekly',
    monthly: 'monthly',
    script: 'user script',
  };
  // A replication's interval is one of those (script: only by COMMAND), or a cron schedule.
  const describeInterval = (every) => EVERY[every] || `cron ${every}`;
  const COMMAND = '/usr/local/emhttp/plugins/snapshot-browser/scripts/autosnap replicate --job';
  // Each section is applied and reset on its own.
  const SECTIONS = ['jobs', 'policies', 'repls'];

  let serverData = null; // the last reply to cmd schedules
  let saved = {}; // what is saved for each section
  const edited = {}; // what the page shows, with unsaved changes

  const cloneValue = (value) => JSON.parse(JSON.stringify(value));
  const isChanged = (section) => JSON.stringify(edited[section]) != JSON.stringify(saved[section]);
  const defaultKeep = () => ({ ...serverData.defaults.default });

  // ---- How things show ----

  const jobLabel = (job) => poolName(job.pool) + (job.rel === '' ? '' : `/${job.rel}`);
  // Names as the scripts know them (replicationKey in replicate.go): the full pool id, disks/ included.
  const jobKey = (job) => job.pool + (job.rel === '' ? '' : `/${job.rel}`);
  const replicationKey = (replication) => `${jobKey(replication)}>${replication.target}`;
  // A target is a pool here, or remote:<server>:<pool> on a remote server.
  function targetName(target) {
    const match = /^remote:([^:]+):(.+)$/.exec(target);
    return match ? `${match[1]}:${poolName(match[2])}` : poolName(target);
  }
  const findKeep = (job, policies) => (job.policy == 'custom' ? job.own : policies[job.policy] || {});
  function keepText(keep) {
    const keptCounts = COUNTS.filter((period) => keep[period] > 0).map((period) => `${keep[period]} ${period}`);
    return keptCounts.join(', ') || 'nothing';
  }
  function formatAgo(time) {
    const date = new Date(time * 1000);
    const dateText = date.toDateString() == new Date().toDateString() ? 'today' : date.toLocaleDateString();
    return `${dateText} ${padTwo(date.getHours())}:${padTwo(date.getMinutes())}`;
  }
  const SANOID_GONE = "Sanoid was removed and won't run";
  // Sanoid takes the snapshots of this pool (as saved), so its schedules rest.
  const isSanoidPool = (pool) => serverData.pools[pool]?.fs == 'zfs' && serverData.settings.sanoid.includes(pool);
  const shorten = (text) => (text.length > 50 ? `${text.slice(0, 50)}…` : text);

  // Pools of the same kind as this one, then those of the remote servers.
  function listTargets(pool) {
    const { pools, remotes } = serverData;
    const fs = pools[pool]?.fs;
    const localPools = Object.keys(pools).filter((otherPool) => otherPool != pool && pools[otherPool].fs == fs);
    return [...localPools, ...Object.keys(remotes?.[fs] || {})];
  }
  // The snapshot schedule a replication's source goes by, on or off, as findSchedule in snapshots.go: its own,
  // else the closest recursive one above it.
  function findSchedule(jobs, { pool, rel: relPath }) {
    const isCovering = (job) => job.rel == relPath || (job.recursive && (job.rel === '' || relPath.startsWith(`${job.rel}/`)));
    const compareDepth = (a, b) => b.rel.length - a.rel.length;
    return jobs.filter((job) => job.pool == pool && isCovering(job)).sort(compareDepth)[0];
  }

  // ---- Tables ----

  const checkbox = (field, isOn, title = '') =>
    `<td><input type="checkbox" data-field="${field}"${isOn ? ' checked' : ''}${title && ` title="${title}"`}></td>`;
  const button = (action, iconName, title) => makeIcon(`${iconName} act`, `data-does="${action}" title="${title}"`);
  const warning = (title, text = '') =>
    ` <span class="sb-warn" title="${title}">${makeIcon('exclamation-triangle')}${text && ` ${text}`}</span>`;
  // ownerAttrs: whose counts these are, a policy's name or a job's index.
  const countInputs = (keep, ownerAttrs) =>
    COUNTS.map(
      (period) =>
        `<td><input class="n" type="number" min="0" max="10000" ${ownerAttrs} data-period="${period}" value="${keep[period]}"></td>`,
    ).join('');

  function policyRow(name) {
    const isUsed = edited.jobs.some((job) => job.policy == name);
    const ownerAttrs = `data-policy="${escapeHtml(name)}"`;
    return `<tr><td><input type="text" class="pn" value="${escapeHtml(name)}" ${ownerAttrs}></td>
      ${countInputs(edited.policies[name], ownerAttrs)}
      <td>${isUsed ? '' : makeIcon('trash act', `${ownerAttrs} title="Remove policy"`)}</td></tr>`;
  }

  function jobRow(job, i) {
    const isCustom = job.policy == 'custom';
    const policies = Object.keys(edited.policies).map((name) => makeOption(name, name, name == job.policy));
    const ownTable = `<table class="sbs-own"><tr>${COUNTS.map((period) => `<td>${period == 'newest' ? 'number' : period}</td>`).join('')}</tr>
      <tr>${countInputs(job.own, `data-job="${i}"`)}</tr></table>`;
    const recursiveTitle =
      'Also snapshots and prunes every child under it, except received copies, anything under Exclusions and what a ' +
      'closer schedule covers';
    // Grayed out while sanoid takes the snapshots of its pool (draw). Its own
    // policy stays saved.
    const isResting = isSanoidPool(job.pool);
    const policyOptions = isResting ? makeOption('', 'sanoid', true) : policies.join('') + makeOption('custom', 'custom…', isCustom);
    const reason = serverData.sanoidgone ? SANOID_GONE : 'Sanoid takes the snapshots of this pool';
    const noteHtml = isResting ? warning(`${reason}: this does not run`) : '';
    const keepsText = isCustom ? ownTable : escapeHtml(keepText(findKeep(job, edited.policies)));
    return `<tr data-i="${i}"${isResting ? ' class="sbs-rests"' : ''}>${checkbox('enabled', job.enabled)}
      <td>${escapeHtml(jobLabel(job))}${missingNote(job)}</td>
      ${checkbox('recursive', job.recursive, recursiveTitle)}
      ${checkbox('quiet', job.quiet, "Skip while the pool's disks sleep")}
      <td><select data-field="policy">${policyOptions}</select></td>
      <td>${isResting ? 'set in sanoid.conf' : keepsText}</td>
      <td>${button('preview', 'eye', 'Preview: what a run now would take and prune')}
        ${button('run', 'play', 'Run now')}
        ${button('remove', 'trash', 'Remove schedule (its snapshots stay)')}${noteHtml}</td></tr>`;
  }
  function missingNote(job) {
    const pool = serverData.pools[job.pool];
    if (pool?.bad) return warning('This pool could not be read', 'pool unreadable');
    return pool?.rels.includes(job.rel) ? '' : warning('Not mounted or no longer there', 'not found');
  }

  function replicationRow(replication, i) {
    const targets = listTargets(replication.pool);
    if (!targets.includes(replication.target)) targets.unshift(replication.target);
    const prunePolicies = ['mirror', ...Object.keys(edited.policies)];
    if (!prunePolicies.includes(replication.dst)) prunePolicies.push(replication.dst);
    const selectCell = (field, options) => `<td><select data-field="${field}">${options.join('')}</select></td>`;
    const isWholePool = replication.rel === '';
    const recursiveTitle = isWholePool
      ? 'Everything in the pool, each sent on its own, except received copies and anything under Exclusions'
      : 'Also every child under it, each sent on its own, except received copies and anything under Exclusions';
    return `<tr data-i="${i}">${checkbox('enabled', replication.enabled)}
      <td>${escapeHtml(jobLabel(replication))}${isWholePool ? ' (whole pool)' : ''}${sourceNote(replication)}</td><td>${makeIcon('long-arrow-right')}</td>
      ${selectCell(
        'target',
        targets.map((target) => makeOption(target, targetName(target), target == replication.target)),
      )}
      ${isWholePool ? checkbox('recursive', true, recursiveTitle).replace('<input', '<input disabled') : checkbox('recursive', replication.recursive, recursiveTitle)}
      ${checkbox('quiet', replication.quiet, 'Skip while the source or target disks sleep')}
      <td><select data-field="every">${Object.keys(EVERY)
        .map((interval) => makeOption(interval, EVERY[interval], interval == replication.every))
        .join('')}
        ${makeOption('custom', 'custom (cron)', !EVERY[replication.every])}</select>${EVERY[replication.every] ? '' : cronInput(replication.every)}
        ${replication.every == 'script' ? button('command', 'terminal', 'The command for your script') : ''}</td>
      ${selectCell(
        'dst',
        prunePolicies.map((policy) => makeOption(policy, policy == 'mirror' ? 'Mirror source' : policy, policy == replication.dst)),
      )}
      <td>${button('preview', 'eye', 'Preview: what a run now would send and prune')}
        ${button('run', 'play', 'Run now')}
        ${button('remove', 'trash', 'Remove replication schedule (the replications stay)')}</td>
      <td>${lastRun(replication)}</td></tr>`;
  }
  // A field for each part of a cron schedule, and what it comes to in words. readCron
  // gives what is in them, after a change in one.
  function cronInput(cronValue) {
    const cronParts = cronValue.split(' ');
    const cronField = (name, i) => {
      const [min, max] = CRON_RANGES[i];
      const title = `${min} to ${max}${name == 'Weekday' ? ' (0 and 7 are Sunday)' : ''}, * for every, */2 for every 2nd, 1-5 or 1,3`;
      return `<label>${name}<input type="text" value="${escapeHtml(cronParts[i] ?? '')}" title="${title}"></label>`;
    };
    return `<div class="cron">${['Minute', 'Hour', 'Day', 'Month', 'Weekday'].map(cronField).join('')}</div>
      <div class="sbs-when">${cronNote(cronValue)}</div>`;
  }
  function readCron(changedInput) {
    const $fields = $(changedInput).closest('.cron').find('input');
    // A whole schedule pasted into one goes into all five.
    const pastedParts = changedInput.value.trim().split(/\s+/);
    if (pastedParts.length == 5) $fields.each((i, input) => $(input).val(pastedParts[i]));
    return $fields
      .get()
      .map((input) => input.value.replace(/\s/g, ''))
      .join(' ');
  }
  const cronNote = (cronValue) =>
    findCronProblem(cronValue) ? warning('', findCronProblem(cronValue)) : `runs ${describeCron(cronValue)}`;
  // What a replication sends: for a whole pool, all that is in it.
  const listSources = ({ pool, rel: relPath }) =>
    (relPath === '' ? (serverData.pools[pool]?.rels || []).filter((itemPath) => itemPath !== '') : [relPath]).map((itemPath) => ({
      pool,
      rel: itemPath,
    }));
  // What the source of a replication keeps when no snapshot schedule prunes it.
  function sourceNote(replication) {
    if (isSanoidPool(replication.pool)) return '';
    if (replication.rel === '') {
      const relPaths = listSources(replication).filter((source) => !findSchedule(saved.jobs, source)?.enabled);
      return relPaths.length
        ? warning(
            `No snapshot schedule is on for ${escapeHtml(relPaths.map((source) => source.rel).join(', '))}, so their autosnaps are never pruned.`,
          )
        : '';
    }
    const job = findSchedule(saved.jobs, replication);
    if (job?.enabled) return '';
    const name = escapeHtml(jobLabel(replication));
    return warning(
      job
        ? `The snapshot schedule of ${name} is off: replication still takes and sends an autosnap each time, and none are pruned on the source until it is on again`
        : 'No snapshot schedule for this source, so its autosnaps are never pruned.',
    );
  }
  function lastRun(replication) {
    const lastResult = serverData.replstate?.[replicationKey(replication)];
    if (serverData.replrunning.includes(replicationKey(replication))) return `${makeIcon('spinner fa-spin')} running`;
    if (!lastResult) return '<span class="sbs-empty">never</span>';
    const resultIcon = lastResult.ok ? makeIcon('check', 'style="color:#3c3"') : makeIcon('exclamation-triangle sb-warn');
    const durationText = lastResult.secs >= 60 ? `, ${Math.round(lastResult.secs / 60)} min` : '';
    return `${resultIcon} ${escapeHtml(formatAgo(lastResult.time))}${durationText}
      <span class="sbs-empty" title="${escapeHtml(lastResult.msg)}">${escapeHtml(shorten(lastResult.msg))}</span>`;
  }

  function draw() {
    const emptyRow = (columns, text) => `<tr><td colspan="${columns}" class="sbs-empty">${text}</td></tr>`;
    const noJobs = 'No schedules yet. Pick a subvolume or dataset below and add one.';
    const noRepls = 'No scheduled replications yet. Pick a source and target below and add one.';
    $('#sbs-policies tbody').html(Object.keys(edited.policies).map(policyRow).join(''));
    $('#sbs-jobs tbody').html(edited.jobs.map(jobRow).join('') || emptyRow(7, noJobs));
    $('#sbs-jobs .sbs-rests').find('input,select').prop('disabled', true);
    $('#sbs-repls tbody').html(edited.repls.map(replicationRow).join('') || emptyRow(10, noRepls));
    fillPools(
      $('#sbs-pool'),
      Object.keys(serverData.pools).filter((poolId) => !isSanoidPool(poolId)),
    );
    fillJobPaths();
    fillPools($('#sbr-pool'));
    fillReplicationPaths();
    showChanges();
  }

  // Apply and Reset light up once their section changes. Preview, Run now and
  // the command work with what is saved, so they are off until then.
  function showChanges() {
    SECTIONS.forEach((section) =>
      $(`.sbs-save[data-section=${section}],.sbs-undo[data-section=${section}]`).prop('disabled', !isChanged(section)),
    );
    const findRunButtons = (tableSelector) => $(tableSelector).find('[data-does=run],[data-does=preview],[data-does=command]');
    findRunButtons('#sbs-jobs').toggleClass('off', isChanged('jobs') || isChanged('policies'));
    findRunButtons('#sbs-repls').toggleClass('off', isChanged('repls'));
  }

  // ---- Add rows ----

  function fillPools($select, poolIds = Object.keys(serverData.pools)) {
    const { pools } = serverData;
    const oldPool = $select.val();
    const poolText = (poolId) => `${poolName(poolId)} (${pools[poolId].fs}${pools[poolId].bad ? ', unreadable' : ''})`;
    $select.html(poolIds.map((poolId) => makeOption(poolId, poolText(poolId), poolId == oldPool)).join(''));
  }
  // What has no snapshot schedule yet.
  function fillJobPaths() {
    const pool = $('#sbs-pool').val();
    const usedPaths = edited.jobs.filter((job) => job.pool == pool).map((job) => job.rel);
    const relPaths = (serverData.pools[pool]?.rels || []).filter((relPath) => !usedPaths.includes(relPath));
    $('#sbs-rel').html(relPaths.map((relPath) => makeOption(relPath, relPath || '(whole pool)')).join(''));
    $('#sbs-add').prop('disabled', !relPaths.length);
  }
  function fillReplicationPaths() {
    const pool = $('#sbr-pool').val();
    const relPaths = serverData.pools[pool]?.rels || [];
    const targets = listTargets(pool);
    $('#sbr-rel').html(relPaths.map((relPath) => makeOption(relPath, relPath || '(whole pool)')).join(''));
    $('#sbr-target').html(targets.map((target) => makeOption(target, targetName(target))).join(''));
    $('#sbr-add').prop('disabled', !relPaths.length || !targets.length);
  }
  $('#sbs-pool').change(fillJobPaths);
  $('#sbr-pool').change(fillReplicationPaths);

  const NEW_ROW = { enabled: true, recursive: false, quiet: false };
  $('#sbs-add').click(() => {
    const policy = Object.keys(edited.policies)[0] || 'custom';
    edited.jobs.push({ pool: $('#sbs-pool').val(), rel: $('#sbs-rel').val(), ...NEW_ROW, policy, own: defaultKeep() });
    draw();
  });
  $('#sbr-add').click(() => {
    const target = $('#sbr-target').val();
    const relPath = $('#sbr-rel').val();
    const replication = {
      pool: $('#sbr-pool').val(),
      rel: relPath,
      target,
      ...NEW_ROW,
      recursive: relPath === '',
      every: 'daily',
      dst: 'mirror',
    };
    if (edited.repls.some((otherReplication) => replicationKey(otherReplication) == replicationKey(replication))) {
      showInfo('Already there', `${jobLabel(replication)} to ${targetName(target)} is already scheduled.`);
      return;
    }
    edited.repls.push(replication);
    draw();
  });
  $('#sbs-addpolicy').click(() => {
    let i = 1;
    while (edited.policies[`policy${i}`]) i++;
    edited.policies[`policy${i}`] = defaultKeep();
    draw();
  });

  // ---- Edits ----

  // A row's fields go into its job or replication by name (data-field).
  const rowIndex = (element) => +$(element).closest('tr[data-i]').attr('data-i');
  ['jobs', 'repls'].forEach((section) =>
    $(`#sbs-${section}`).on('change', '[data-field]', (event) => {
      const { field } = event.target.dataset;
      edited[section][rowIndex(event.target)][field] = event.target.type == 'checkbox' ? event.target.checked : event.target.value;
      if (event.target.value == 'custom' && field == 'every') edited[section][rowIndex(event.target)].every = '*/15 * * * *';
      // Another policy keeps other counts, and a custom interval has a field.
      if (['policy', 'every'].includes(field)) draw();
      else showChanges();
    }),
  );
  $('#sbs-repls').on('input', '.cron input', (event) => {
    const every = readCron(event.target);
    edited.repls[rowIndex(event.target)].every = every;
    $(event.target).closest('td').find('.sbs-when').html(cronNote(every));
    showChanges();
  });
  // Counts: a policy's, or a custom schedule's own. Only digits go in, typed or pasted.
  $('#sbs-jobs,#sbs-policies').on('beforeinput', '[data-period]', (event) => {
    if (/\D/.test(event.originalEvent.data || '')) event.preventDefault();
  });
  $('#sbs-jobs,#sbs-policies').on('input change', '[data-period]', (event) => {
    const { policy, job, period } = event.target.dataset;
    const keep = policy === undefined ? edited.jobs[job].own : edited.policies[policy];
    keep[period] = Math.max(0, Math.min(10000, parseInt(event.target.value, 10) || 0));
    // The schedules above show their policy's counts.
    if (policy !== undefined && event.type == 'change') draw();
    else showChanges();
  });

  // Rename a policy: schedules and replications that use it follow.
  $('#sbs-policies').on('change', '.pn', (event) => {
    const oldName = event.target.dataset.policy;
    const name = event.target.value.trim();
    const isReserved = ['custom', 'mirror'].includes(name);
    if (!/^[A-Za-z0-9_.-]{1,32}$/.test(name) || isReserved || (name != oldName && edited.policies[name])) {
      event.target.value = oldName;
      return;
    }
    const renamedPolicies = Object.entries(edited.policies).map(([policyName, keep]) => [policyName == oldName ? name : policyName, keep]);
    edited.policies = Object.fromEntries(renamedPolicies);
    edited.jobs.filter((job) => job.policy == oldName).forEach((job) => (job.policy = name));
    edited.repls.filter((replication) => replication.dst == oldName).forEach((replication) => (replication.dst = name));
    draw();
  });
  $('#sbs-policies').on('click', '.act', (event) => {
    delete edited.policies[event.target.dataset.policy];
    draw();
  });

  // ---- Run now and Preview ----

  // What the run or preview printed. type: the popup's when it went well.
  function showOutput(title, type, reply, html = escapeHtml(reply.out)) {
    const text = `<pre class="sb-output">${html}</pre>`;
    openLater(() => swal({ title, type: reply.ok ? type : 'error', html: true, text }));
  }
  // What a dry run printed, as lists. lineName: the name its lines start with. A line that isn't known shows as
  // it is.
  function planHtml(output, lineName) {
    const sentItems = [];
    const takenNames = [];
    const prunedByPlace = {}; // where: the snapshots
    const otherLines = [];
    let isOk = false;
    output.split('\n').forEach((line) => {
      const lineText = line.replace(/^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d /, '');
      const text = lineText.startsWith(`${lineName}: `) ? lineText.slice(lineName.length + 2) : lineText;
      const [, action, detail] = /^(replicate|take|prune|ok,) (.+)$/.exec(text) || [];
      if (action == 'replicate') sentItems.push(detail);
      else if (action == 'take') takenNames.push(detail);
      else if (action == 'prune') {
        const [snapshotName, place = lineName] = detail.split(' @ ').reverse();
        (prunedByPlace[place] ??= []).push(snapshotName);
      } else if (action) isOk = true;
      else if (text) otherLines.push(text);
    });
    const listHtml = (title, items) => `<b>${escapeHtml(title)}</b>\n${items.map((item) => `  ${escapeHtml(item)}`).join('\n')}`;
    const sections = Object.entries(prunedByPlace).map(([place, snapshotNames]) =>
      listHtml(`Prunes ${snapshotNames.length} from ${place}`, snapshotNames),
    );
    if (isOk && !sections.length) sections.push('<b>Prunes nothing</b>');
    if (sentItems.length) sections.unshift(listHtml('Sends the new snapshots of', sentItems));
    else if (takenNames.length) sections.unshift(listHtml('Takes', takenNames));
    else if (isOk) sections.unshift('<b>Takes nothing</b>, none are due');
    if (otherLines.length) sections.unshift(escapeHtml(otherLines.join('\n')));
    return sections.join('\n\n');
  }
  function runJob(job, isPreview) {
    const args = { cmd: 'runschedule', job: jobKey(job) };
    if (isPreview) {
      postCommand({ ...args, dry: 1 }, (reply) => {
        showOutput(`Preview of ${escapeHtml(jobLabel(job))}`, 'info', reply, planHtml(reply.out, jobKey(job)));
      });
      return;
    }
    const text = `Takes the autosnap_ snapshots that are due and prunes the ones past the keep counts
      (${escapeHtml(keepText(findKeep(job, edited.policies)))}).`;
    askUser({ title: `Run ${escapeHtml(jobLabel(job))} now?`, type: 'info', confirmButtonText: 'Run', text }, () =>
      postCommand(args, (reply) => showOutput(escapeHtml(jobLabel(job)), 'success', reply)),
    );
  }
  function runReplication(replication, isPreview) {
    const name = `${jobLabel(replication)} to ${targetName(replication.target)}`;
    const args = { cmd: 'runrepl', job: replicationKey(replication) };
    if (isPreview) {
      const lineName = `${jobKey(replication)} -> ${replication.target.replace(/^remote:([^:]+):/, '$1/')}`;
      postCommand({ ...args, dry: 1 }, (reply) => {
        showOutput(`Preview of ${escapeHtml(name)}`, 'info', reply, planHtml(reply.out, lineName));
      });
      return;
    }
    const keepsText = replication.dst == 'mirror' ? `mirror ${poolName(replication.pool)}` : `policy ${replication.dst}`;
    const text = `Sends the new autosnaps (taking one if there is none), then prunes ${escapeHtml(targetName(replication.target))}
      to ${escapeHtml(keepsText)} (never the replication base).`;
    askUser({ title: `Replicate ${escapeHtml(name)} now?`, type: 'info', confirmButtonText: 'Run', text }, () =>
      postCommand(args, () => {
        const whereText = 'Its progress goes to the Log tab, and the result to Last run.';
        showSuccess('Replication started', `${name} is running in the background. ${whereText}`);
        reload();
      }),
    );
  }
  // The names as --job takes them (replicationArguments in replicate.go), quoted when they have a space.
  function buildCommand(replication) {
    const match = /^remote:([^:]+):(.+)$/.exec(replication.target);
    const commandArgs = [`source:${jobKey(replication)}`, match ? `remote:${match[1]}/${match[2]}` : `target:${replication.target}`];
    return `${COMMAND} ${commandArgs.map((name) => (name.includes(' ') ? `'${name}'` : name)).join(' ')} --quiet >/dev/null 2>&1`;
  }
  function showCommand(replication) {
    const text = `<pre class="sb-output">${escapeHtml(buildCommand(replication))}</pre>
      It waits when this same replication is still running, and exits with 0 only when everything was sent and pruned.`;
    swal({ title: 'Send from a user script', html: true, text });
  }
  [
    ['jobs', runJob],
    ['repls', runReplication],
  ].forEach(([section, runRow]) =>
    $(`#sbs-${section}`).on('click', '[data-does]', (event) => {
      const i = rowIndex(event.target);
      const { does: action } = event.target.dataset;
      if ($(event.target).closest('.sbs-rests').length) return;
      if (action == 'remove') {
        edited[section].splice(i, 1);
        draw();
      } else if ($(event.target).hasClass('off')) showInfo('Apply first', 'This uses the saved schedules.');
      else if (action == 'command') showCommand(edited[section][i]);
      else runRow(edited[section][i], action == 'preview');
    }),
  );

  // ---- Apply and Reset ----

  const APPLY = { jobs: applyJobs, policies: applyPolicies, repls: applyReplications };
  $('.sbs-save').click((event) => {
    const { section } = event.target.dataset;
    // What is saved, with only this section changed.
    const newSaved = { ...cloneValue(saved), [section]: cloneValue(edited[section]) };
    const popup = APPLY[section](newSaved);
    if (!popup) return;
    askUser({ type: 'info', confirmButtonText: 'Apply', ...popup }, () => {
      // A custom schedule's own counts are saved as its keep.
      const jobs = newSaved.jobs.map((job) => ({ keep: job.own, ...job }));
      const args = { policies: newSaved.policies, jobs, repls: newSaved.repls };
      const jsonFields = Object.fromEntries(Object.entries(args).map(([name, value]) => [name, JSON.stringify(value)]));
      postCommand({ cmd: 'saveschedules', ...jsonFields }, () => reload(section));
    });
  });
  $('.sbs-undo').click((event) => {
    const { section } = event.target.dataset;
    edited[section] = cloneValue(saved[section]);
    if (section == 'policies') restorePolicies();
    draw();
  });
  // A schedule whose policy is gone after a reset (it was renamed or added)
  // goes back to its saved one, or the first policy.
  function restorePolicies() {
    const { policies } = edited;
    edited.jobs
      .filter((job) => job.policy != 'custom' && !policies[job.policy])
      .forEach((job) => {
        const savedJob = saved.jobs.find((otherJob) => jobKey(otherJob) == jobKey(job));
        job.policy = policies[savedJob?.policy] ? savedJob.policy : Object.keys(policies)[0] || 'custom';
      });
  }

  // Each of these gives the popup that asks to apply its section, or nothing when it can't be applied yet.
  // newSaved is what would be saved.
  const isPolicySaved = (policy, newSaved) => ['custom', 'mirror'].includes(policy) || !!newSaved.policies[policy];
  function applyPoliciesFirst(policy) {
    showInfo('Apply policies first', `Policy ${policy} is not saved yet: apply Retention policies first.`);
  }
  const listFlags = (item) => [item.enabled ? '' : 'off', item.quiet ? 'quiet' : ''].filter(Boolean);

  function applyPolicies(newSaved) {
    // Saved schedules and replications follow a renamed policy.
    newSaved.jobs
      .filter((job) => !isPolicySaved(job.policy, newSaved))
      .forEach((job) => {
        const editedRow = edited.jobs.find((otherJob) => jobKey(otherJob) == jobKey(job));
        if (editedRow && newSaved.policies[editedRow.policy]) job.policy = editedRow.policy;
      });
    newSaved.repls
      .filter((replication) => !isPolicySaved(replication.dst, newSaved))
      .forEach((replication) => {
        const editedRow = edited.repls.find((otherReplication) => replicationKey(otherReplication) == replicationKey(replication));
        if (editedRow && isPolicySaved(editedRow.dst, newSaved)) replication.dst = editedRow.dst;
      });
    const lines = Object.entries(edited.policies).map(([name, keep]) => `<b>${escapeHtml(name)}</b>: ${escapeHtml(keepText(keep))}`);
    return {
      title: 'Apply retention policies?',
      text: `${lines.join('<br>')}<br><br>Schedules using them prune autosnap_ snapshots past these counts at the next
        check.`,
    };
  }

  function applyJobs(newSaved) {
    const unsavedJob = edited.jobs.find((job) => !isPolicySaved(job.policy, newSaved));
    if (unsavedJob) {
      applyPoliciesFirst(unsavedJob.policy);
      return null;
    }
    const lines = edited.jobs.map((job) => {
      const keepsText = keepText(findKeep(job, edited.policies));
      const details = [...listFlags(job), job.policy == 'custom' ? keepsText : `${job.policy} = ${keepsText}`];
      return `<b>${escapeHtml(jobLabel(job))}</b>${job.recursive ? ' (recursive)' : ''}: ${escapeHtml(details.join(', '))}`;
    });
    const text = `${lines.join('<br>') || 'none'}<br><br>The next check (${describeTimer()}) takes what is due, then
      prunes autosnap_ snapshots past these counts, never a replication base.`;
    // Nothing prunes a source that is still replicated without one.
    const unprunedReplications = newSaved.repls.filter(
      (replication) =>
        replication.enabled &&
        listSources(replication).some((source) => findSchedule(saved.jobs, source) && !findSchedule(newSaved.jobs, source)),
    );
    return {
      title: 'Apply scheduled snapshots?',
      type: unprunedReplications.length ? 'warning' : 'info',
      text: text + (unprunedReplications.length ? unprunedWarning(unprunedReplications) : ''),
    };
  }
  function unprunedWarning(replications) {
    const lines = replications.map(
      (replication) => `<b>${escapeHtml(jobLabel(replication))}</b> → <b>${escapeHtml(targetName(replication.target))}</b>`,
    );
    return `<br><br><b>These are still replicated, with no snapshot schedule left, so their autosnaps are never
      pruned on the source:</b><br>${lines.join('<br>')}`;
  }

  function applyReplications(newSaved) {
    const unsavedReplication = edited.repls.find((replication) => !isPolicySaved(replication.dst, newSaved));
    if (unsavedReplication) {
      applyPoliciesFirst(unsavedReplication.dst);
      return null;
    }
    const badReplication = edited.repls.find(({ every }) => !EVERY[every] && findCronProblem(every));
    if (badReplication) {
      showInfo(
        `Can't use ${badReplication.every.trim() || 'an empty schedule'}`,
        `${jobLabel(badReplication)}: ${findCronProblem(badReplication.every)}. Each field takes numbers, * / - and , such as */15 or 1-5`,
      );
      return null;
    }
    const lines = edited.repls.map((replication) => {
      const pruneText = replication.dst == 'mirror' ? 'target mirrors source' : `target policy ${replication.dst}`;
      const details = [...listFlags(replication), describeInterval(replication.every), pruneText];
      return `<b>${escapeHtml(jobLabel(replication))}</b> → <b>${escapeHtml(targetName(replication.target))}</b>${replication.recursive ? ' (recursive)' : ''}:
        ${escapeHtml(details.join(', '))}`;
    });
    return {
      title: 'Apply scheduled replication?',
      text: `${lines.join('<br>') || 'none'}<br><br>${describeTimes(edited.repls)}`,
    };
  }
  // When the ones that are on run, by the kinds there are.
  function describeTimes(replications) {
    const activeIntervals = replications
      .filter((replication) => replication.enabled)
      .map(({ every }) => (every == 'script' || !EVERY[every] ? every : ''));
    if (!activeIntervals.length) return 'None are on, so nothing is sent.';
    const timeLines = [
      activeIntervals.includes('') && `The next check (${describeTimer()}) sends what is due.`,
      activeIntervals.some((every) => !EVERY[every] && every) && 'Custom ones run at their own cron times.',
      activeIntervals.includes('script') && 'User script ones run when your script starts them.',
    ];
    return [...timeLines.filter(Boolean), 'Each run then prunes the target, never a replication base.'].join('<br>');
  }

  // ---- Sanoid ----

  // Which zfs pools leave their snapshots to sanoid, and when that and the schedules
  // run (settings.json).
  let sanoidSettings = null;
  const listSanoidPools = () =>
    $('#sbz-pools select')
      .filter((i, element) => element.value == 'sanoid')
      .map((i, element) => element.dataset.pool)
      .get();
  const readField = (selector) => $(selector).val().trim();
  // Five fields of numbers, * / - and , each in its range (isValidCron in cron.go is the same).
  const CRON_RANGES = [
    [0, 59],
    [0, 23],
    [1, 31],
    [1, 12],
    [0, 7],
  ];
  function isValidCron(cronValue) {
    const fields = cronValue.split(/\s+/);
    if (fields.length != 5) return false;
    const isValidPart = (part, [min, max]) => {
      const match = part.match(/^(?:\*|(\d{1,2})(?:-(\d{1,2}))?)(?:\/(\d{1,2}))?$/);
      if (!match) return false;
      const [, from, to = from, step] = match;
      if (step && (+step < 1 || (from && !match[2]))) return false;
      return !from || (+from >= min && +to <= max && +from <= +to);
    };
    return CRON_RANGES.every((range, i) => fields[i].split(',').every((part) => isValidPart(part, range)));
  }
  // What each field of a good schedule stands for, Sunday as 0.
  const listCronTimes = (cronValue) =>
    cronValue.split(' ').map((field, i) => {
      const values = field.split(',').flatMap((part) => {
        const [range, step = 1] = part.split('/');
        const [from, to = from] = range == '*' ? CRON_RANGES[i] : range.split('-');
        const list = [];
        for (let number = +from; number <= +to; number += +step) list.push(i == 4 ? number % 7 : number);
        return list;
      });
      return [...new Set(values)].sort((a, b) => a - b);
    });
  // Less than 5 minutes between two runs (isValidTimer in cron.go is the same).
  const isTooOften = (cronValue) =>
    listCronTimes(cronValue)[0].some((minute, i, minutes) => (minutes[i + 1] ?? minutes[0] + 60) - minute < 5);
  // What is wrong with when the schedules are checked ('' when nothing is).
  function findTimerProblem(cronValue) {
    if (!cronValue) return '';
    return findCronProblem(cronValue) || (isTooOften(cronValue) ? 'Cannot be less than 5 minutes' : '');
  }
  // What is wrong with a cron schedule ('' when nothing is).
  function findCronProblem(cronValue) {
    return cronValue && isValidCron(cronValue) ? '' : 'Not a cron schedule';
  }
  // Says in words when a good one runs: every day at 4:00, or every Monday and Wednesday every 20 minutes.
  function describeCron(cronValue) {
    const [minutes, hours, dates, months, weekdays] = listCronTimes(cronValue);
    const [, , date, , weekday] = cronValue.split(' ');
    const clock = (hour, minute) => `${hour}:${padTwo(minute)}`;
    const joinWords = (list) => (list.length > 1 ? `${list.slice(0, -1).join(', ')} and ${list.at(-1)}` : `${list[0]}`);
    // The step of a list that goes evenly around (minutes in 60, hours in 24), else 0.
    const findEvenStep = (list, around) => {
      const step = around / list.length;
      return list.every((number, i) => number == list[0] + i * step) ? step : 0;
    };
    const isConsecutive = (list) => list.length > 2 && list.at(-1) - list[0] == list.length - 1;
    const everyUnit = (number, unit) => (number == 1 ? `every ${unit}` : `every ${number} ${unit}s`);

    let timeText;
    let isOften = true; // it says how often: that is every day, without saying so
    const minuteStep = findEvenStep(minutes, 60);
    const spanText = isConsecutive(hours) ? ` from ${clock(hours[0], minutes[0])} to ${clock(hours.at(-1), minutes.at(-1))}` : '';
    if (minuteStep && (hours.length == 24 || spanText)) {
      timeText = minuteStep == 60 ? 'every hour' : everyUnit(minuteStep, 'minute');
      if (hours.length < 24) timeText += spanText;
      else if (minutes[0]) timeText += minuteStep == 60 ? ` at :${padTwo(minutes[0])}` : ` from ${clock(0, minutes[0])}`;
    } else if (minutes.length == 1 && hours.length > 2 && findEvenStep(hours, 24)) {
      timeText = everyUnit(findEvenStep(hours, 24), 'hour');
      if (hours[0] || minutes[0]) timeText += ` from ${clock(hours[0], minutes[0])}`;
    } else if (hours.length == 24) timeText = `every hour at ${joinWords(minutes.map((number) => `:${padTwo(number)}`))}`;
    else {
      isOften = false;
      timeText = `at ${joinWords(hours.flatMap((hour) => minutes.map((number) => clock(hour, number))))}`;
    }

    const DAYS = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday'];
    const weekdaysText = (list) =>
      isConsecutive(list) ? `${DAYS[list[0]]} to ${DAYS[list.at(-1)]}` : `every ${joinWords(list.map((dayIndex) => DAYS[dayIndex]))}`;
    const onDaysText = weekdays.length < 7 ? weekdaysText(weekdays) : '';
    const MONTHS = 'January February March April May June July August September October November December'.split(' ');
    const monthsText = months.length < 12 ? joinWords(months.map((number) => MONTHS[number - 1])) : '';
    // 1st, 2nd, 3rd, 4th, 11th
    const ordinal = (number) => number + (((number < 11 || number > 13) && ['', 'st', 'nd', 'rd'][number % 10]) || 'th');
    let daysText = onDaysText;
    if (dates.length < 31) {
      const isOnce = dates.length == 1 && !onDaysText && !isOften && hours.length * minutes.length == 1;
      const datesText = isConsecutive(dates) ? `${ordinal(dates[0])} to ${ordinal(dates.at(-1))}` : joinWords(dates.map(ordinal));
      const leadText = monthsText ? (isOnce && months.length == 1 ? 'once per year ' : '') : isOnce ? 'once per month ' : 'every month ';
      daysText = `${leadText}on the ${datesText} day${monthsText && ` of ${monthsText}`}`;
      // With both a day and a weekday, cron takes either, unless one begins with *.
      const isEither = date[0] != '*' && weekday[0] != '*';
      if (onDaysText)
        daysText += isEither ? ` and ${onDaysText}${monthsText && ` in ${monthsText}`}` : `, if it is ${onDaysText.replace('every ', '')},`;
    } else if (monthsText) daysText = `${daysText || 'every day'} in ${monthsText}`;
    return `${daysText || (isOften ? '' : 'every day')} ${timeText}`.trim();
  }
  // When the saved schedules are checked, every 15 minutes by default.
  const describeTimer = () => describeCron(serverData.settings.sanoid_cron || '*/15 * * * *');
  // When the schedules and sanoid run, as the fields have it: '' with all of them empty.
  let sanoidCron = '';
  const showTimerNote = () => {
    const emptyText = `runs every 15 minutes${listSanoidPools().length ? '; sanoid is not run from here' : ''}`;
    const problem = findTimerProblem(sanoidCron);
    $('#sbz-cron .sbs-when').html(problem ? warning('', problem) : sanoidCron ? cronNote(sanoidCron) : emptyText);
  };
  // The path of sanoid.conf matters only with a pool left to sanoid.
  const showPath = () => $('#sbz-path').toggle(listSanoidPools().length > 0 || readField('#sbz-conf') != sanoidSettings.conf);
  function showSanoid() {
    const { sanoid: pools, sanoid_conf: confPath, sanoid_cron: cronValue } = serverData.settings;
    sanoidSettings = { pools, conf: confPath, cron: cronValue };
    const zfsPools = Object.keys(serverData.pools).filter((poolId) => serverData.pools[poolId].fs == 'zfs');
    const poolIds = [...zfsPools, ...pools.filter((poolId) => !serverData.pools[poolId])];
    const goneNote = (poolId) => (serverData.pools[poolId] ? '' : warning('This pool is not mounted', 'not mounted'));
    const removedNote = (poolId) =>
      serverData.sanoidgone && pools.includes(poolId)
        ? warning('This pool gets no snapshots. Install sanoid again, or set it to snapshot-browser', SANOID_GONE)
        : '';
    const poolRow = (poolId) => `<tr><td>${escapeHtml(poolName(poolId))}${goneNote(poolId)}</td>
      <td><select data-pool="${escapeHtml(poolId)}">${makeOption('plugin', 'snapshot-browser', !pools.includes(poolId))}
        ${makeOption('sanoid', 'sanoid', pools.includes(poolId))}</select>${removedNote(poolId)}</td></tr>`;
    $('#sbz-pools tbody').html(poolIds.map(poolRow).join(''));
    $('#sbz-conf').val(confPath);
    sanoidCron = cronValue;
    $('#sbz-cron').html(cronInput(cronValue));
    showTimerNote();
    showPath();
    $('#sbz-pools').toggle(poolIds.length > 0);
    $('#sbz-save,#sbz-undo').prop('disabled', true);
  }
  const sanoidChanged = () =>
    !!sanoidSettings &&
    (readField('#sbz-conf') != sanoidSettings.conf ||
      sanoidCron != sanoidSettings.cron ||
      [...listSanoidPools()].sort().join('\n') != [...sanoidSettings.pools].sort().join('\n'));
  $('#sbz').on('input', '.cron input', (event) => {
    sanoidCron = readCron(event.target).trim();
  });
  $('#sbz').on('input change', 'select,#sbz-conf,.cron input', () => {
    showTimerNote();
    showPath();
    $('#sbz-undo').prop('disabled', !sanoidChanged());
    $('#sbz-save').prop('disabled', !!findTimerProblem(sanoidCron) || !sanoidChanged());
  });
  $('#sbz-undo').click(showSanoid);
  // Unraid's file picker, opened by a click in the path: only files named
  // sanoid.conf. A path can still be typed.
  $('#sbz-conf').fileTreeAttach?.({
    pickroot: '/',
    picktop: '/',
    pickmatch: '^(\\/(boot|etc|mnt)\\/|sanoid\\.conf$)',
    pickcloseonfile: true,
  });

  // The editor of sanoid.conf: Unraid's own (Ace), else a plain text box.
  const ACE = '/webGui/javascript/ace/ace.js';
  let editor = null; // { get, set }
  let openedConf = null; // the reply it was opened or last saved with
  const isConfEdited = () => !!openedConf && editor.get() != openedConf.text;
  const showEdited = () => $('#sbz-write').prop('disabled', !isConfEdited());
  function plainEditor() {
    const $box = $('<textarea class="plain" spellcheck="false">').appendTo($('#sbz-text').empty());
    $box.on('input', showEdited);
    return { get: () => $box.val(), set: (text) => $box.val(text) };
  }
  function aceEditor() {
    const { ace } = window;
    ace.config.set('basePath', ACE.replace('/ace.js', ''));
    const box = ace.edit('sbz-text');
    const isDark = /black|gray/i.test(document.documentElement.className);
    box.setTheme(`ace/theme/${isDark ? 'tomorrow_night' : 'tomorrow'}`);
    box.session.setMode('ace/mode/ini');
    box.session.setUseSoftTabs(false);
    box.setOptions({ fontSize: 14, showPrintMargin: false });
    box.on('change', showEdited);
    return { get: () => box.getValue(), set: (text) => box.setValue(text, -1) };
  }
  function withEditor(onReady) {
    const startEditor = () => {
      try {
        editor ??= window.ace ? aceEditor() : plainEditor();
      } catch {
        editor = plainEditor();
      }
      onReady();
    };
    if (editor || window.ace) startEditor();
    else $.ajax({ url: ACE, dataType: 'script', cache: true }).always(startEditor);
  }
  function openConf(reply) {
    openedConf = reply;
    $('#sbz-file').text(reply.path);
    $('#sbz-editor').show();
    withEditor(() => {
      editor.set(reply.text);
      showEdited();
    });
  }
  function closeConf() {
    openedConf = null;
    $('#sbz-editor').hide();
  }
  function confirmDiscard(onDiscard) {
    const text = 'sanoid.conf stays as it was.';
    if (isConfEdited()) askUser({ title: 'Discard your changes?', type: 'warning', confirmButtonText: 'Discard', text }, onDiscard);
    else onDiscard();
  }
  // Edit and Preview use the saved path.
  function withSavedPath(onReady) {
    if (readField('#sbz-conf') == sanoidSettings.conf) onReady();
    else showInfo('Apply first', 'Edit and Preview use the saved path: press Apply first.');
  }
  $('#sbz-edit').click(() => withSavedPath(() => confirmDiscard(() => postCommand({ cmd: 'sanoidconf' }, openConf))));
  $('#sbz-preview').click(() =>
    withSavedPath(() => {
      if (isConfEdited()) showInfo('Save the file first', 'Preview uses the saved sanoid.conf.');
      else postCommand({ cmd: 'sanoidpreview' }, (reply) => showOutput('Preview of sanoid', 'info', reply));
    }),
  );
  $('#sbz-close').click(() => confirmDiscard(closeConf));
  $('#sbz-write').click(() => {
    const text = editor.get();
    postCommand({ cmd: 'savesanoidconf', text, was: openedConf.md5 }, (reply) => {
      // Typed while it was saved: still there, still to save.
      const hasMore = editor.get() != text;
      openedConf = reply;
      if (!hasMore) editor.set(reply.text);
      showEdited();
      showSuccess('Saved', `${reply.path} is saved. Sanoid uses it the next time it runs.`);
      reloadTables();
      reload();
    });
  });
  $('#sbz-save').click(() => {
    const sanoidFields = { conf: readField('#sbz-conf'), cron: sanoidCron };
    postCommand({ cmd: 'sanoid', pools: JSON.stringify(listSanoidPools()), ...sanoidFields }, () => {
      reloadTables();
      sanoidSettings = null;
      reload();
    });
  });

  // ---- Exclusions ----

  // The tables on the Snapshot Browser tab.
  function reloadTables() {
    Object.keys(window)
      .filter((name) => /^sbReload\d+$/.test(name))
      .forEach((name) => window[name]());
  }

  // Exclusions (settings.json) are kept apart from the schedules: excluded is
  // what is saved.
  let excluded = null;
  const readPatterns = () =>
    $('#sbx-hide')
      .val()
      .split('\n')
      .map((line) => line.trim())
      .filter(Boolean);
  function showExclusions(settings) {
    excluded = settings;
    $('#sbx-docker').prop('checked', settings.hide_docker);
    $('#sbx-hide').val(settings.hide.join('\n'));
    $('#sbx-save,#sbx-undo').prop('disabled', true);
  }
  $('#sbx-docker,#sbx-hide').on('input change', () => {
    if (!excluded) return;
    const isSame = $('#sbx-docker').prop('checked') == excluded.hide_docker && readPatterns().join('\n') == excluded.hide.join('\n');
    $('#sbx-save,#sbx-undo').prop('disabled', isSame);
  });
  $('#sbx-undo').click(() => showExclusions(excluded));
  $('#sbx-save').click(() => {
    const isDockerHidden = $('#sbx-docker').prop('checked');
    const patterns = readPatterns();
    const othersText = patterns.map((pattern) => `<b>${escapeHtml(pattern)}</b>`).join(', ') || 'nothing else';
    const text = `Docker image layers: <b>${isDockerHidden ? 'excluded' : 'included'}</b><br>Also excluded: ${othersText}<br><br>
      Excluded ones are left out of the Snapshot Browser tree and recursive schedules. Nothing is deleted.`;
    askUser({ title: 'Apply exclusions?', type: 'info', confirmButtonText: 'Apply', text }, () =>
      postCommand({ cmd: 'settings', hide_docker: isDockerHidden ? 1 : '', hide: patterns.join('\n') }, (reply) => {
        showExclusions(reply.settings);
        reloadTables();
        reload(); // the pickers here
      }),
    );
  });

  // ---- Load ----

  // appliedSection: the one just saved. Others with unsaved changes keep them.
  function reload(appliedSection) {
    postCommand({ cmd: 'schedules' }, (reply) => {
      const keptSections = serverData ? SECTIONS.filter((section) => section != appliedSection && isChanged(section)) : [];
      serverData = reply;
      const pickFields = ({ pool, rel: relPath, enabled, recursive, quiet: isQuiet, policy, own }) => {
        return { pool, rel: relPath, enabled, recursive, quiet: isQuiet, policy, own };
      };
      saved = { policies: { ...reply.policies }, jobs: reply.jobs.map(pickFields), repls: reply.repls };
      SECTIONS.filter((section) => !keptSections.includes(section)).forEach((section) => (edited[section] = cloneValue(saved[section])));
      draw();
      if (!excluded) showExclusions(reply.settings);
      if (!sanoidChanged()) showSanoid();
      $('#sbz-wrong').html(reply.sanoidwrong ? warning(escapeHtml(reply.sanoidwrong), escapeHtml(reply.sanoidwrong)) : '');
    });
  }
  reload();
});
