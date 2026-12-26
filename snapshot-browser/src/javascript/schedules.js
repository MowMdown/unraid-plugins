// The Schedules tab: scheduled snapshots (jobs), scheduled replication
// (repls), retention policies and exclusions.
$(() => {
  const { esc, icon, option, poolName, two, later, info, success, ask, post } = sb;

  const PERIODS = ['frequent', 'hourly', 'daily', 'weekly', 'monthly', 'yearly'];
  // What a policy counts: newest is how many are never pruned, of any period.
  const COUNTS = [...PERIODS, 'newest'];
  const EVERY = { frequent: 'frequently', hourly: 'hourly', daily: 'daily', weekly: 'weekly', monthly: 'monthly', script: 'user script' };
  // A replication's interval is one of those (script: only by COMMAND), or a cron schedule.
  const everyText = (every) => EVERY[every] || `cron ${every}`;
  const COMMAND = '/usr/local/emhttp/plugins/snapshot-browser/scripts/autosnap replicate --job';
  // Each section is applied and reset on its own.
  const SECTIONS = ['jobs', 'policies', 'repls'];

  let server = null; // the last reply to cmd schedules
  let saved = {}; // what is saved for each section
  const edited = {}; // what the page shows, with unsaved changes

  const copy = (value) => JSON.parse(JSON.stringify(value));
  const changed = (section) => JSON.stringify(edited[section]) != JSON.stringify(saved[section]);
  const defaultKeep = () => ({ ...server.defaults.default });

  // ---- How things show ----

  const label = (job) => poolName(job.pool) + (job.rel === '' ? '' : `/${job.rel}`);
  // Names as the scripts know them (replstate): the full pool id,
  // disks/ included (label in snapshots.go, key in replicate.go).
  const jobKey = (job) => job.pool + (job.rel === '' ? '' : `/${job.rel}`);
  const replKey = (repl) => `${jobKey(repl)}>${repl.target}`;
  // A target is a pool here, or remote:<server>:<pool> on a remote server.
  function targetName(target) {
    const m = /^remote:([^:]+):(.+)$/.exec(target);
    return m ? `${m[1]}:${poolName(m[2])}` : poolName(target);
  }
  const keepOf = (job, policies) => (job.policy == 'custom' ? job.own : policies[job.policy] || {});
  function keepText(keep) {
    const kept = COUNTS.filter((p) => keep[p] > 0).map((p) => `${keep[p]} ${p}`);
    return kept.join(', ') || 'nothing';
  }
  function ago(time) {
    const d = new Date(time * 1000);
    const date = d.toDateString() == new Date().toDateString() ? 'today' : d.toLocaleDateString();
    return `${date} ${two(d.getHours())}:${two(d.getMinutes())}`;
  }
  const SANOID_GONE = "Sanoid was removed and won't run";
  // Sanoid takes the snapshots of this pool (as saved), so its schedules rest.
  const bySanoid = (pool) => server.pools[pool]?.fs == 'zfs' && server.settings.sanoid.includes(pool);
  const shorten = (text) => (text.length > 50 ? `${text.slice(0, 50)}…` : text);

  // Pools of the same kind as this one, then those of the remote servers.
  function targetsOf(pool) {
    const { pools, remotes } = server;
    const fs = pools[pool]?.fs;
    const here = Object.keys(pools).filter((p) => p != pool && pools[p].fs == fs);
    return [...here, ...Object.keys(remotes?.[fs] || {})];
  }
  // The snapshot schedule in jobs that a replication's source goes by, on or
  // off (as jobFor in snapshots.go): its own, else the closest
  // recursive one above it.
  function scheduleOf(jobs, { pool, rel }) {
    const covers = (job) => job.rel == rel || (job.recursive && (job.rel === '' || rel.startsWith(`${job.rel}/`)));
    const closest = (a, b) => b.rel.length - a.rel.length;
    return jobs.filter((job) => job.pool == pool && covers(job)).sort(closest)[0];
  }

  // ---- Tables ----

  const checkbox = (field, on, title = '') =>
    `<td><input type="checkbox" data-field="${field}"${on ? ' checked' : ''}${title && ` title="${title}"`}></td>`;
  const button = (does, glyph, title) => icon(`${glyph} act`, `data-does="${does}" title="${title}"`);
  const warning = (title, text = '') =>
    ` <span class="sb-warn" title="${title}">${icon('exclamation-triangle')}${text && ` ${text}`}</span>`;
  // of: whose counts these are, a policy's name or a job's index.
  const countInputs = (keep, of) =>
    COUNTS.map(
      (p) => `<td><input class="n" type="number" min="0" max="10000" ${of} data-period="${p}" value="${keep[p]}"></td>`,
    ).join('');

  function policyRow(name) {
    const used = edited.jobs.some((job) => job.policy == name);
    const of = `data-policy="${esc(name)}"`;
    return `<tr><td><input type="text" class="pn" value="${esc(name)}" ${of}></td>
      ${countInputs(edited.policies[name], of)}
      <td>${used ? '' : icon('trash act', `${of} title="Remove policy"`)}</td></tr>`;
  }

  function jobRow(job, i) {
    const custom = job.policy == 'custom';
    const policies = Object.keys(edited.policies).map((name) => option(name, name, name == job.policy));
    const own = `<table class="sbs-own"><tr>${COUNTS.map((p) => `<td>${p == 'newest' ? 'number' : p}</td>`).join('')}</tr>
      <tr>${countInputs(job.own, `data-job="${i}"`)}</tr></table>`;
    const recursive =
      'Also snapshots and prunes every child under it, except received copies, anything under Exclusions and what a ' +
      'closer schedule covers';
    // Grayed out while sanoid takes the snapshots of its pool (draw). Its own
    // policy stays saved.
    const rests = bySanoid(job.pool);
    const picks = rests ? option('', 'sanoid', true) : policies.join('') + option('custom', 'custom…', custom);
    const why = server.sanoidgone ? SANOID_GONE : 'Sanoid takes the snapshots of this pool';
    const note = rests ? warning(`${why}: this does not run`) : '';
    const keeps = custom ? own : esc(keepText(keepOf(job, edited.policies)));
    return `<tr data-i="${i}"${rests ? ' class="sbs-rests"' : ''}>${checkbox('enabled', job.enabled)}
      <td>${esc(label(job))}${missing(job)}</td>
      ${checkbox('recursive', job.recursive, recursive)}
      ${checkbox('quiet', job.quiet, "Skip while the pool's disks sleep")}
      <td><select data-field="policy">${picks}</select></td>
      <td>${rests ? 'set in sanoid.conf' : keeps}</td>
      <td>${button('preview', 'eye', 'Preview: what a run now would take and prune')}
        ${button('run', 'play', 'Run now')}
        ${button('remove', 'trash', 'Remove schedule (its snapshots stay)')}${note}</td></tr>`;
  }
  function missing(job) {
    const pool = server.pools[job.pool];
    if (pool?.bad) return warning('This pool could not be read', 'pool unreadable');
    return pool?.rels.includes(job.rel) ? '' : warning('Not mounted or no longer there', 'not found');
  }

  function replRow(repl, i) {
    const targets = targetsOf(repl.pool);
    if (!targets.includes(repl.target)) targets.unshift(repl.target);
    const prune = ['mirror', ...Object.keys(edited.policies)];
    if (!prune.includes(repl.dst)) prune.push(repl.dst);
    const select = (field, options) => `<td><select data-field="${field}">${options.join('')}</select></td>`;
    const whole = repl.rel === '';
    const recursive = whole
      ? 'Everything in the pool, each sent on its own, except received copies and anything under Exclusions'
      : 'Also every child under it, each sent on its own, except received copies and anything under Exclusions';
    return `<tr data-i="${i}">${checkbox('enabled', repl.enabled)}
      <td>${esc(label(repl))}${whole ? ' (whole pool)' : ''}${sourceNote(repl)}</td><td>${icon('long-arrow-right')}</td>
      ${select(
        'target',
        targets.map((t) => option(t, targetName(t), t == repl.target)),
      )}
      ${whole ? checkbox('recursive', true, recursive).replace('<input', '<input disabled') : checkbox('recursive', repl.recursive, recursive)}
      ${checkbox('quiet', repl.quiet, 'Skip while the source or target disks sleep')}
      <td><select data-field="every">${Object.keys(EVERY).map((e) => option(e, EVERY[e], e == repl.every)).join('')}
        ${option('custom', 'custom (cron)', !EVERY[repl.every])}</select>${EVERY[repl.every] ? '' : cronInput(repl.every)}
        ${repl.every == 'script' ? button('command', 'terminal', 'The command for your script') : ''}</td>
      ${select(
        'dst',
        prune.map((p) => option(p, p == 'mirror' ? 'Mirror source' : p, p == repl.dst)),
      )}
      <td>${button('preview', 'eye', 'Preview: what a run now would send and prune')}
        ${button('run', 'play', 'Run now')}
        ${button('remove', 'trash', 'Remove replication schedule (the replications stay)')}</td>
      <td>${lastRun(repl)}</td></tr>`;
  }
  // A field for each part of a cron schedule, and what it comes to in words. readCron
  // gives what is in them, after a change in one.
  function cronInput(when) {
    const parts = when.split(' ');
    const field = (name, i) => {
      const [min, max] = CRON_RANGES[i];
      const title = `${min} to ${max}${name == 'Weekday' ? ' (0 and 7 are Sunday)' : ''}, * for every, */2 for every 2nd, 1-5 or 1,3`;
      return `<label>${name}<input type="text" value="${esc(parts[i] ?? '')}" title="${title}"></label>`;
    };
    return `<div class="cron">${['Minute', 'Hour', 'Day', 'Month', 'Weekday'].map(field).join('')}</div>
      <div class="sbs-when">${cronNote(when)}</div>`;
  }
  function readCron(field) {
    const $fields = $(field).closest('.cron').find('input');
    // A whole schedule pasted into one goes into all five.
    const pasted = field.value.trim().split(/\s+/);
    if (pasted.length == 5) $fields.each((i, one) => $(one).val(pasted[i]));
    return $fields.get().map((one) => one.value.replace(/\s/g, '')).join(' ');
  }
  const cronNote = (when) => (cronBad(when) ? warning('', cronBad(when)) : `runs ${cronText(when)}`);
  // What a replication sends: for a whole pool, all that is in it.
  const sourcesOf = ({ pool, rel }) =>
    (rel === '' ? (server.pools[pool]?.rels || []).filter((one) => one !== '') : [rel]).map((one) => ({ pool, rel: one }));
  // What the source of a replication keeps when no snapshot schedule prunes it.
  function sourceNote(repl) {
    if (bySanoid(repl.pool)) return '';
    if (repl.rel === '') {
      const rels = sourcesOf(repl).filter((one) => !scheduleOf(saved.jobs, one)?.enabled);
      return rels.length ? warning(`No snapshot schedule is on for ${esc(rels.map((one) => one.rel).join(', '))}, so their autosnaps are never pruned.`) : '';
    }
    const job = scheduleOf(saved.jobs, repl);
    if (job?.enabled) return '';
    const name = esc(label(repl));
    return warning(
      job
        ? `The snapshot schedule of ${name} is off: replication still takes and sends an autosnap each time, and none are pruned on the source until it is on again`
        : 'No snapshot schedule for this source, so its autosnaps are never pruned.',
    );
  }
  function lastRun(repl) {
    const last = server.replstate?.[replKey(repl)];
    if (server.replrunning.includes(replKey(repl))) return `${icon('spinner fa-spin')} running`;
    if (!last) return '<span class="sbs-empty">never</span>';
    const mark = last.ok ? icon('check', 'style="color:#3c3"') : icon('exclamation-triangle sb-warn');
    const took = last.secs >= 60 ? `, ${Math.round(last.secs / 60)} min` : '';
    return `${mark} ${esc(ago(last.time))}${took}
      <span class="sbs-empty" title="${esc(last.msg)}">${esc(shorten(last.msg))}</span>`;
  }

  function draw() {
    const empty = (columns, text) => `<tr><td colspan="${columns}" class="sbs-empty">${text}</td></tr>`;
    const noJobs = 'No schedules yet. Pick a subvolume or dataset below and add one.';
    const noRepls = 'No scheduled replications yet. Pick a source and target below and add one.';
    $('#sbs-policies tbody').html(Object.keys(edited.policies).map(policyRow).join(''));
    $('#sbs-jobs tbody').html(edited.jobs.map(jobRow).join('') || empty(7, noJobs));
    $('#sbs-jobs .sbs-rests').find('input,select').prop('disabled', true);
    $('#sbs-repls tbody').html(edited.repls.map(replRow).join('') || empty(10, noRepls));
    fillPools(
      $('#sbs-pool'),
      Object.keys(server.pools).filter((id) => !bySanoid(id)),
    );
    fillJobRels();
    fillPools($('#sbr-pool'));
    fillReplRels();
    showChanges();
  }

  // Apply and Reset light up once their section changes. Preview, Run now and
  // the command work with what is saved, so they are off until then.
  function showChanges() {
    SECTIONS.forEach((s) =>
      $(`.sbs-save[data-section=${s}],.sbs-undo[data-section=${s}]`).prop('disabled', !changed(s)),
    );
    const runs = (table) => $(table).find('[data-does=run],[data-does=preview],[data-does=command]');
    runs('#sbs-jobs').toggleClass('off', changed('jobs') || changed('policies'));
    runs('#sbs-repls').toggleClass('off', changed('repls'));
  }

  // ---- Add rows ----

  function fillPools($select, ids = Object.keys(server.pools)) {
    const { pools } = server;
    const was = $select.val();
    const text = (id) => `${poolName(id)} (${pools[id].fs}${pools[id].bad ? ', unreadable' : ''})`;
    $select.html(
      ids.map((id) => option(id, text(id), id == was)).join(''),
    );
  }
  // What has no snapshot schedule yet.
  function fillJobRels() {
    const pool = $('#sbs-pool').val();
    const taken = edited.jobs.filter((job) => job.pool == pool).map((job) => job.rel);
    const rels = (server.pools[pool]?.rels || []).filter((rel) => !taken.includes(rel));
    $('#sbs-rel').html(rels.map((rel) => option(rel, rel || '(whole pool)')).join(''));
    $('#sbs-add').prop('disabled', !rels.length);
  }
  function fillReplRels() {
    const pool = $('#sbr-pool').val();
    const rels = server.pools[pool]?.rels || [];
    const targets = targetsOf(pool);
    $('#sbr-rel').html(rels.map((rel) => option(rel, rel || '(whole pool)')).join(''));
    $('#sbr-target').html(targets.map((t) => option(t, targetName(t))).join(''));
    $('#sbr-add').prop('disabled', !rels.length || !targets.length);
  }
  $('#sbs-pool').change(fillJobRels);
  $('#sbr-pool').change(fillReplRels);

  const NEW = { enabled: true, recursive: false, quiet: false };
  $('#sbs-add').click(() => {
    const policy = Object.keys(edited.policies)[0] || 'custom';
    edited.jobs.push({ pool: $('#sbs-pool').val(), rel: $('#sbs-rel').val(), ...NEW, policy, own: defaultKeep() });
    draw();
  });
  $('#sbr-add').click(() => {
    const target = $('#sbr-target').val();
    const rel = $('#sbr-rel').val();
    const repl = {
      pool: $('#sbr-pool').val(),
      rel,
      target,
      ...NEW,
      recursive: rel === '',
      every: 'daily',
      dst: 'mirror',
    };
    if (edited.repls.some((r) => replKey(r) == replKey(repl))) {
      info('Already there', `${label(repl)} to ${targetName(target)} is already scheduled.`);
      return;
    }
    edited.repls.push(repl);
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
  const rowIndex = (el) => +$(el).closest('tr[data-i]').attr('data-i');
  ['jobs', 'repls'].forEach((section) =>
    $(`#sbs-${section}`).on('change', '[data-field]', (e) => {
      const { field } = e.target.dataset;
      edited[section][rowIndex(e.target)][field] = e.target.type == 'checkbox' ? e.target.checked : e.target.value;
      if (e.target.value == 'custom' && field == 'every') edited[section][rowIndex(e.target)].every = '*/15 * * * *';
      // Another policy keeps other counts, and a custom interval has a field.
      if (['policy', 'every'].includes(field)) draw();
      else showChanges();
    }),
  );
  $('#sbs-repls').on('input', '.cron input', (e) => {
    const every = readCron(e.target);
    edited.repls[rowIndex(e.target)].every = every;
    $(e.target).closest('td').find('.sbs-when').html(cronNote(every));
    showChanges();
  });
  // Counts: a policy's, or a custom schedule's own. Only digits go in, typed or pasted.
  $('#sbs-jobs,#sbs-policies').on('beforeinput', '[data-period]', (e) => {
    if (/\D/.test(e.originalEvent.data || '')) e.preventDefault();
  });
  $('#sbs-jobs,#sbs-policies').on('input change', '[data-period]', (e) => {
    const { policy, job, period } = e.target.dataset;
    const keep = policy === undefined ? edited.jobs[job].own : edited.policies[policy];
    keep[period] = Math.max(0, Math.min(10000, parseInt(e.target.value, 10) || 0));
    // The schedules above show their policy's counts.
    if (policy !== undefined && e.type == 'change') draw();
    else showChanges();
  });

  // Rename a policy: schedules and replications that use it follow.
  $('#sbs-policies').on('change', '.pn', (e) => {
    const old = e.target.dataset.policy;
    const name = e.target.value.trim();
    const reserved = ['custom', 'mirror'].includes(name);
    if (!/^[A-Za-z0-9_.-]{1,32}$/.test(name) || reserved || (name != old && edited.policies[name])) {
      e.target.value = old;
      return;
    }
    const renamed = Object.entries(edited.policies).map(([n, keep]) => [n == old ? name : n, keep]);
    edited.policies = Object.fromEntries(renamed);
    edited.jobs.filter((job) => job.policy == old).forEach((job) => (job.policy = name));
    edited.repls.filter((repl) => repl.dst == old).forEach((repl) => (repl.dst = name));
    draw();
  });
  $('#sbs-policies').on('click', '.act', (e) => {
    delete edited.policies[e.target.dataset.policy];
    draw();
  });

  // ---- Run now and Preview ----

  // showOutput: what the run or preview printed. type: the popup's when it
  // went well.
  function showOutput(title, type, reply, html = esc(reply.out)) {
    const text = `<pre class="sb-output">${html}</pre>`;
    later(() => swal({ title, type: reply.ok ? type : 'error', html: true, text }));
  }
  // planHtml: what a dry run printed, as lists. about: the name its lines start with. A line
  // that isn't known shows as it is.
  function planHtml(out, about) {
    const sends = [];
    const takes = [];
    const gone = {}; // where: the snapshots
    const other = [];
    let ok = false;
    out.split('\n').forEach((line) => {
      const said = line.replace(/^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d /, '');
      const text = said.startsWith(`${about}: `) ? said.slice(about.length + 2) : said;
      const [, does, what] = /^(replicate|take|prune|ok,) (.+)$/.exec(text) || [];
      if (does == 'replicate') sends.push(what);
      else if (does == 'take') takes.push(what);
      else if (does == 'prune') {
        const [snap, where = about] = what.split(' @ ').reverse();
        (gone[where] ??= []).push(snap);
      } else if (does) ok = true;
      else if (text) other.push(text);
    });
    const list = (title, items) => `<b>${esc(title)}</b>\n${items.map((item) => `  ${esc(item)}`).join('\n')}`;
    const parts = Object.entries(gone).map(([where, snaps]) => list(`Prunes ${snaps.length} from ${where}`, snaps));
    if (ok && !parts.length) parts.push('<b>Prunes nothing</b>');
    if (sends.length) parts.unshift(list('Sends the new snapshots of', sends));
    else if (takes.length) parts.unshift(list('Takes', takes));
    else if (ok) parts.unshift('<b>Takes nothing</b>, none are due');
    if (other.length) parts.unshift(esc(other.join('\n')));
    return parts.join('\n\n');
  }
  function runJob(job, preview) {
    const args = { cmd: 'runschedule', job: jobKey(job) };
    if (preview) {
      post({ ...args, dry: 1 }, (reply) => {
        showOutput(`Preview of ${esc(label(job))}`, 'info', reply, planHtml(reply.out, jobKey(job)));
      });
      return;
    }
    const text = `Takes the autosnap_ snapshots that are due and prunes the ones past the keep counts
      (${esc(keepText(keepOf(job, edited.policies)))}).`;
    ask({ title: `Run ${esc(label(job))} now?`, type: 'info', confirmButtonText: 'Run', text }, () =>
      post(args, (reply) => showOutput(esc(label(job)), 'success', reply)),
    );
  }
  function runRepl(repl, preview) {
    const name = `${label(repl)} to ${targetName(repl.target)}`;
    const args = { cmd: 'runrepl', job: replKey(repl) };
    if (preview) {
      const about = `${jobKey(repl)} -> ${repl.target.replace(/^remote:([^:]+):/, '$1/')}`;
      post({ ...args, dry: 1 }, (reply) => {
        showOutput(`Preview of ${esc(name)}`, 'info', reply, planHtml(reply.out, about));
      });
      return;
    }
    const keeps = repl.dst == 'mirror' ? `mirror ${poolName(repl.pool)}` : `policy ${repl.dst}`;
    const text = `Sends the new autosnaps (taking one if there is none), then prunes ${esc(targetName(repl.target))}
      to ${esc(keeps)} (never the replication base).`;
    ask({ title: `Replicate ${esc(name)} now?`, type: 'info', confirmButtonText: 'Run', text }, () =>
      post(args, () => {
        const where = 'Its progress goes to the Log tab, and the result to Last run.';
        success('Replication started', `${name} is running in the background. ${where}`);
        reload();
      }),
    );
  }
  // The names as --job takes them (args in replicate.go), quoted when they have a space.
  function commandOf(repl) {
    const m = /^remote:([^:]+):(.+)$/.exec(repl.target);
    const names = [`source:${jobKey(repl)}`, m ? `remote:${m[1]}/${m[2]}` : `target:${repl.target}`];
    return `${COMMAND} ${names.map((name) => (name.includes(' ') ? `'${name}'` : name)).join(' ')} --quiet >/dev/null 2>&1`;
  }
  function showCommand(repl) {
    const text = `<pre class="sb-output">${esc(commandOf(repl))}</pre>
      It waits when this same replication is still running, and exits with 0 only when everything was sent and pruned.`;
    swal({ title: 'Send from a user script', html: true, text });
  }
  [
    ['jobs', runJob],
    ['repls', runRepl],
  ].forEach(([section, run]) =>
    $(`#sbs-${section}`).on('click', '[data-does]', (e) => {
      const i = rowIndex(e.target);
      const { does } = e.target.dataset;
      if ($(e.target).closest('.sbs-rests').length) return;
      if (does == 'remove') {
        edited[section].splice(i, 1);
        draw();
      } else if ($(e.target).hasClass('off')) info('Apply first', 'This uses the saved schedules.');
      else if (does == 'command') showCommand(edited[section][i]);
      else run(edited[section][i], does == 'preview');
    }),
  );

  // ---- Apply and Reset ----

  const APPLY = { jobs: applyJobs, policies: applyPolicies, repls: applyRepls };
  $('.sbs-save').click((e) => {
    const { section } = e.target.dataset;
    // What is saved, with only this section changed.
    const next = { ...copy(saved), [section]: copy(edited[section]) };
    const popup = APPLY[section](next);
    if (!popup) return;
    ask({ type: 'info', confirmButtonText: 'Apply', ...popup }, () => {
      // A custom schedule's own counts are saved as its keep.
      const jobs = next.jobs.map((job) => ({ keep: job.own, ...job }));
      const args = { policies: next.policies, jobs, repls: next.repls };
      const json = Object.fromEntries(Object.entries(args).map(([name, value]) => [name, JSON.stringify(value)]));
      post({ cmd: 'saveschedules', ...json }, () => reload(section));
    });
  });
  $('.sbs-undo').click((e) => {
    const { section } = e.target.dataset;
    edited[section] = copy(saved[section]);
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
        const was = saved.jobs.find((s) => jobKey(s) == jobKey(job));
        job.policy = policies[was?.policy] ? was.policy : Object.keys(policies)[0] || 'custom';
      });
  }

  // Each of these gives the popup that asks to apply its section, or nothing
  // when it can't be applied yet. next is what would be saved.
  const isSaved = (policy, next) => ['custom', 'mirror'].includes(policy) || !!next.policies[policy];
  function applyPoliciesFirst(policy) {
    info('Apply policies first', `Policy ${policy} is not saved yet: apply Retention policies first.`);
  }
  const flags = (item) => [item.enabled ? '' : 'off', item.quiet ? 'quiet' : ''].filter(Boolean);

  function applyPolicies(next) {
    // Saved schedules and replications follow a renamed policy.
    next.jobs
      .filter((job) => !isSaved(job.policy, next))
      .forEach((job) => {
        const now = edited.jobs.find((j) => jobKey(j) == jobKey(job));
        if (now && next.policies[now.policy]) job.policy = now.policy;
      });
    next.repls
      .filter((repl) => !isSaved(repl.dst, next))
      .forEach((repl) => {
        const now = edited.repls.find((r) => replKey(r) == replKey(repl));
        if (now && isSaved(now.dst, next)) repl.dst = now.dst;
      });
    const lines = Object.entries(edited.policies).map(([name, keep]) => `<b>${esc(name)}</b>: ${esc(keepText(keep))}`);
    return {
      title: 'Apply retention policies?',
      text: `${lines.join('<br>')}<br><br>Schedules using them prune autosnap_ snapshots past these counts at the next
        check.`,
    };
  }

  function applyJobs(next) {
    const unsaved = edited.jobs.find((job) => !isSaved(job.policy, next));
    if (unsaved) {
      applyPoliciesFirst(unsaved.policy);
      return null;
    }
    const lines = edited.jobs.map((job) => {
      const keeps = keepText(keepOf(job, edited.policies));
      const what = [...flags(job), job.policy == 'custom' ? keeps : `${job.policy} = ${keeps}`];
      return `<b>${esc(label(job))}</b>${job.recursive ? ' (recursive)' : ''}: ${esc(what.join(', '))}`;
    });
    const text = `${lines.join('<br>') || 'none'}<br><br>The next check (${checkText()}) takes what is due, then
      prunes autosnap_ snapshots past these counts, never a replication base.`;
    // Nothing prunes a source that is still replicated without one.
    const lost = next.repls.filter(
      (r) => r.enabled && sourcesOf(r).some((one) => scheduleOf(saved.jobs, one) && !scheduleOf(next.jobs, one)),
    );
    return {
      title: 'Apply scheduled snapshots?',
      type: lost.length ? 'warning' : 'info',
      text: text + (lost.length ? lostWarning(lost) : ''),
    };
  }
  function lostWarning(repls) {
    const lines = repls.map((repl) => `<b>${esc(label(repl))}</b> → <b>${esc(targetName(repl.target))}</b>`);
    return `<br><br><b>These are still replicated, with no snapshot schedule left, so their autosnaps are never
      pruned on the source:</b><br>${lines.join('<br>')}`;
  }

  function applyRepls(next) {
    const unsaved = edited.repls.find((repl) => !isSaved(repl.dst, next));
    if (unsaved) {
      applyPoliciesFirst(unsaved.dst);
      return null;
    }
    const bad = edited.repls.find(({ every }) => !EVERY[every] && cronBad(every));
    if (bad) {
      info(`Can't use ${bad.every.trim() || 'an empty schedule'}`, `${label(bad)}: ${cronBad(bad.every)}. Each field takes numbers, * / - and , such as */15 or 1-5`);
      return null;
    }
    const lines = edited.repls.map((repl) => {
      const prune = repl.dst == 'mirror' ? 'target mirrors source' : `target policy ${repl.dst}`;
      const what = [...flags(repl), everyText(repl.every), prune];
      return `<b>${esc(label(repl))}</b> → <b>${esc(targetName(repl.target))}</b>${repl.recursive ? ' (recursive)' : ''}:
        ${esc(what.join(', '))}`;
    });
    return { title: 'Apply scheduled replication?', text: `${lines.join('<br>') || 'none'}<br><br>${whenText(edited.repls)}` };
  }
  // When the ones that are on run, by the kinds there are.
  function whenText(repls) {
    const on = repls.filter((repl) => repl.enabled).map(({ every }) => (every == 'script' || !EVERY[every] ? every : ''));
    if (!on.length) return 'None are on, so nothing is sent.';
    const when = [
      on.includes('') && `The next check (${checkText()}) sends what is due.`,
      on.some((every) => !EVERY[every] && every) && 'Custom ones run at their own cron times.',
      on.includes('script') && 'User script ones run when your script starts them.',
    ];
    return [...when.filter(Boolean), 'Each run then prunes the target, never a replication base.'].join('<br>');
  }

  // ---- Sanoid ----

  // Which zfs pools leave their snapshots to sanoid, and when that and the schedules
  // run (settings.json).
  let sanoid = null;
  const sanoidPicked = () =>
    $('#sbz-pools select')
      .filter((i, el) => el.value == 'sanoid')
      .map((i, el) => el.dataset.pool)
      .get();
  const typed = (id) => $(id).val().trim();
  // cronOk: five fields of numbers, * / - and , each in its range (cronOK in
  // sanoid.go is the same).
  const CRON_RANGES = [[0, 59], [0, 23], [1, 31], [1, 12], [0, 7]];
  function cronOk(when) {
    const fields = when.split(/\s+/);
    if (fields.length != 5) return false;
    const partOk = (part, [min, max]) => {
      const m = part.match(/^(?:\*|(\d{1,2})(?:-(\d{1,2}))?)(?:\/(\d{1,2}))?$/);
      if (!m) return false;
      const [, from, to = from, step] = m;
      if (step && (+step < 1 || (from && !m[2]))) return false;
      return !from || (+from >= min && +to <= max && +from <= +to);
    };
    return CRON_RANGES.every((range, i) => fields[i].split(',').every((part) => partOk(part, range)));
  }
  // cronTimes lists what each field of a good one stands for, Sunday as 0.
  const cronTimes = (when) =>
    when.split(' ').map((field, i) => {
      const all = field.split(',').flatMap((part) => {
        const [range, step = 1] = part.split('/');
        const [from, to = from] = range == '*' ? CRON_RANGES[i] : range.split('-');
        const list = [];
        for (let n = +from; n <= +to; n += +step) list.push(i == 4 ? n % 7 : n);
        return list;
      });
      return [...new Set(all)].sort((a, b) => a - b);
    });
  // tooOften: less than 5 minutes between two runs (checkOK in sanoid.go is the same).
  const tooOften = (when) =>
    cronTimes(when)[0].some((minute, i, all) => (all[i + 1] ?? all[0] + 60) - minute < 5);
  // checkBad says what is wrong with when the schedules are checked ('' when nothing is).
  function checkBad(when) {
    if (!when) return '';
    return cronBad(when) || (tooOften(when) ? 'Cannot be less than 5 minutes' : '');
  }
  // cronBad says what is wrong with one ('' when nothing is).
  function cronBad(when) {
    return when && cronOk(when) ? '' : 'Not a cron schedule';
  }
  // cronText says in words when a good one runs: every day at 4:00, or every Monday
  // and Wednesday every 20 minutes.
  function cronText(when) {
    const [minutes, hours, dates, months, weekdays] = cronTimes(when);
    const [, , date, , weekday] = when.split(' ');
    const clock = (h, m) => `${h}:${two(m)}`;
    const and = (list) => (list.length > 1 ? `${list.slice(0, -1).join(', ')} and ${list.at(-1)}` : `${list[0]}`);
    // The step of a list that goes evenly around (minutes in 60, hours in 24), else 0.
    const even = (list, around) => {
      const step = around / list.length;
      return list.every((n, i) => n == list[0] + i * step) ? step : 0;
    };
    const inRow = (list) => list.length > 2 && list.at(-1) - list[0] == list.length - 1;
    const every = (n, unit) => (n == 1 ? `every ${unit}` : `every ${n} ${unit}s`);

    let time;
    let often = true; // it says how often: that is every day, without saying so
    const perHour = even(minutes, 60);
    const span = inRow(hours) ? ` from ${clock(hours[0], minutes[0])} to ${clock(hours.at(-1), minutes.at(-1))}` : '';
    if (perHour && (hours.length == 24 || span)) {
      time = perHour == 60 ? 'every hour' : every(perHour, 'minute');
      if (hours.length < 24) time += span;
      else if (minutes[0]) time += perHour == 60 ? ` at :${two(minutes[0])}` : ` from ${clock(0, minutes[0])}`;
    } else if (minutes.length == 1 && hours.length > 2 && even(hours, 24)) {
      time = every(even(hours, 24), 'hour');
      if (hours[0] || minutes[0]) time += ` from ${clock(hours[0], minutes[0])}`;
    } else if (hours.length == 24) time = `every hour at ${and(minutes.map((m) => `:${two(m)}`))}`;
    else {
      often = false;
      time = `at ${and(hours.flatMap((h) => minutes.map((m) => clock(h, m))))}`;
    }

    const DAYS = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday'];
    const names = (list) => (inRow(list) ? `${DAYS[list[0]]} to ${DAYS[list.at(-1)]}` : `every ${and(list.map((d) => DAYS[d]))}`);
    const onDays = weekdays.length < 7 ? names(weekdays) : '';
    const year = 'January February March April May June July August September October November December'.split(' ');
    const some = months.length < 12 ? and(months.map((m) => year[m - 1])) : '';
    // 1st, 2nd, 3rd, 4th, 11th
    const nth = (n) => n + ((n < 11 || n > 13) && ['', 'st', 'nd', 'rd'][n % 10] || 'th');
    let days = onDays;
    if (dates.length < 31) {
      const once = dates.length == 1 && !onDays && !often && hours.length * minutes.length == 1;
      const which = inRow(dates) ? `${nth(dates[0])} to ${nth(dates.at(-1))}` : and(dates.map(nth));
      const lead = some ? (once && months.length == 1 ? 'once per year ' : '') : once ? 'once per month ' : 'every month ';
      days = `${lead}on the ${which} day${some && ` of ${some}`}`;
      // With both a day and a weekday, cron takes either, unless one begins with *.
      const either = date[0] != '*' && weekday[0] != '*';
      if (onDays) days += either ? ` and ${onDays}${some && ` in ${some}`}` : `, if it is ${onDays.replace('every ', '')},`;
    } else if (some) days = `${days || 'every day'} in ${some}`;
    return `${days || (often ? '' : 'every day')} ${time}`.trim();
  }
  // checkText: when the saved schedules are checked, every 15 minutes by default.
  const checkText = () => cronText(server.settings.sanoid_cron || '*/15 * * * *');
  // When the schedules and sanoid run, as the fields have it: '' with all of them empty.
  let sanoidCron = '';
  const showWhen = () => {
    const empty = `runs every 15 minutes${sanoidPicked().length ? '; sanoid is not run from here' : ''}`;
    const bad = checkBad(sanoidCron);
    $('#sbz-cron .sbs-when').html(bad ? warning('', bad) : sanoidCron ? cronNote(sanoidCron) : empty);
  };
  // The path of sanoid.conf matters only with a pool left to sanoid.
  const showPath = () => $('#sbz-path').toggle(sanoidPicked().length > 0 || typed('#sbz-conf') != sanoid.conf);
  function showSanoid() {
    const { sanoid: pools, sanoid_conf: conf, sanoid_cron: cron } = server.settings;
    sanoid = { pools, conf, cron };
    const zfs = Object.keys(server.pools).filter((id) => server.pools[id].fs == 'zfs');
    const ids = [...zfs, ...pools.filter((id) => !server.pools[id])];
    const gone = (id) => (server.pools[id] ? '' : warning('This pool is not mounted', 'not mounted'));
    const removed = (id) =>
      server.sanoidgone && pools.includes(id)
        ? warning('This pool gets no snapshots. Install sanoid again, or set it to snapshot-browser', SANOID_GONE)
        : '';
    const row = (id) => `<tr><td>${esc(poolName(id))}${gone(id)}</td>
      <td><select data-pool="${esc(id)}">${option('plugin', 'snapshot-browser', !pools.includes(id))}
        ${option('sanoid', 'sanoid', pools.includes(id))}</select>${removed(id)}</td></tr>`;
    $('#sbz-pools tbody').html(ids.map(row).join(''));
    $('#sbz-conf').val(conf);
    sanoidCron = cron;
    $('#sbz-cron').html(cronInput(cron));
    showWhen();
    showPath();
    $('#sbz-pools').toggle(ids.length > 0);
    $('#sbz-save,#sbz-undo').prop('disabled', true);
  }
  const sanoidChanged = () =>
    !!sanoid &&
    (typed('#sbz-conf') != sanoid.conf ||
      sanoidCron != sanoid.cron ||
      [...sanoidPicked()].sort().join('\n') != [...sanoid.pools].sort().join('\n'));
  $('#sbz').on('input', '.cron input', (e) => {
    sanoidCron = readCron(e.target).trim();
  });
  $('#sbz').on('input change', 'select,#sbz-conf,.cron input', () => {
    showWhen();
    showPath();
    $('#sbz-undo').prop('disabled', !sanoidChanged());
    $('#sbz-save').prop('disabled', !!checkBad(sanoidCron) || !sanoidChanged());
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
  let opened = null; // the reply it was opened or last saved with
  const confEdited = () => !!opened && editor.get() != opened.text;
  const showEdited = () => $('#sbz-write').prop('disabled', !confEdited());
  function plainEditor() {
    const $box = $('<textarea class="plain" spellcheck="false">').appendTo($('#sbz-text').empty());
    $box.on('input', showEdited);
    return { get: () => $box.val(), set: (text) => $box.val(text) };
  }
  function aceEditor() {
    const { ace } = window;
    ace.config.set('basePath', ACE.replace('/ace.js', ''));
    const box = ace.edit('sbz-text');
    const dark = /black|gray/i.test(document.documentElement.className);
    box.setTheme(`ace/theme/${dark ? 'tomorrow_night' : 'tomorrow'}`);
    box.session.setMode('ace/mode/ini');
    box.session.setUseSoftTabs(false);
    box.setOptions({ fontSize: 14, showPrintMargin: false });
    box.on('change', showEdited);
    return { get: () => box.getValue(), set: (text) => box.setValue(text, -1) };
  }
  function withEditor(go) {
    const start = () => {
      try {
        editor ??= window.ace ? aceEditor() : plainEditor();
      } catch {
        editor = plainEditor();
      }
      go();
    };
    if (editor || window.ace) start();
    else $.ajax({ url: ACE, dataType: 'script', cache: true }).always(start);
  }
  function openConf(reply) {
    opened = reply;
    $('#sbz-file').text(reply.path);
    $('#sbz-editor').show();
    withEditor(() => {
      editor.set(reply.text);
      showEdited();
    });
  }
  function closeConf() {
    opened = null;
    $('#sbz-editor').hide();
  }
  function discard(go) {
    const text = 'sanoid.conf stays as it was.';
    if (confEdited()) ask({ title: 'Discard your changes?', type: 'warning', confirmButtonText: 'Discard', text }, go);
    else go();
  }
  // Edit and Preview use the saved path.
  function withSavedPath(go) {
    if (typed('#sbz-conf') == sanoid.conf) go();
    else info('Apply first', 'Edit and Preview use the saved path: press Apply first.');
  }
  $('#sbz-edit').click(() => withSavedPath(() => discard(() => post({ cmd: 'sanoidconf' }, openConf))));
  $('#sbz-preview').click(() =>
    withSavedPath(() => {
      if (confEdited()) info('Save the file first', 'Preview uses the saved sanoid.conf.');
      else post({ cmd: 'sanoidpreview' }, (reply) => showOutput('Preview of sanoid', 'info', reply));
    }),
  );
  $('#sbz-close').click(() => discard(closeConf));
  $('#sbz-write').click(() => {
    const text = editor.get();
    post({ cmd: 'savesanoidconf', text, was: opened.md5 }, (reply) => {
      // Typed while it was saved: still there, still to save.
      const more = editor.get() != text;
      opened = reply;
      if (!more) editor.set(reply.text);
      showEdited();
      success('Saved', `${reply.path} is saved. Sanoid uses it the next time it runs.`);
      reloadTables();
      reload();
    });
  });
  $('#sbz-save').click(() => {
    const sent = { conf: typed('#sbz-conf'), cron: sanoidCron };
    post({ cmd: 'sanoid', pools: JSON.stringify(sanoidPicked()), ...sent }, () => {
      reloadTables();
      sanoid = null;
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
  const patterns = () =>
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
    const same =
      $('#sbx-docker').prop('checked') == excluded.hide_docker && patterns().join('\n') == excluded.hide.join('\n');
    $('#sbx-save,#sbx-undo').prop('disabled', same);
  });
  $('#sbx-undo').click(() => showExclusions(excluded));
  $('#sbx-save').click(() => {
    const docker = $('#sbx-docker').prop('checked');
    const list = patterns();
    const others = list.map((p) => `<b>${esc(p)}</b>`).join(', ') || 'nothing else';
    const text = `Docker image layers: <b>${docker ? 'excluded' : 'included'}</b><br>Also excluded: ${others}<br><br>
      Excluded ones are left out of the Snapshot Browser tree and recursive schedules. Nothing is deleted.`;
    ask({ title: 'Apply exclusions?', type: 'info', confirmButtonText: 'Apply', text }, () =>
      post({ cmd: 'settings', hide_docker: docker ? 1 : '', hide: list.join('\n') }, (reply) => {
        showExclusions(reply.settings);
        reloadTables();
        reload(); // the pickers here
      }),
    );
  });

  // ---- Load ----

  // applied: the section just saved. Others with unsaved changes keep them.
  function reload(applied) {
    post({ cmd: 'schedules' }, (reply) => {
      const keep = server ? SECTIONS.filter((s) => s != applied && changed(s)) : [];
      server = reply;
      const job = ({ pool, rel, enabled, recursive, quiet, policy, own }) => {
        return { pool, rel, enabled, recursive, quiet, policy, own };
      };
      saved = { policies: { ...reply.policies }, jobs: reply.jobs.map(job), repls: reply.repls };
      SECTIONS.filter((s) => !keep.includes(s)).forEach((s) => (edited[s] = copy(saved[s])));
      draw();
      if (!excluded) showExclusions(reply.settings);
      if (!sanoidChanged()) showSanoid();
      $('#sbz-wrong').html(reply.sanoidwrong ? warning(esc(reply.sanoidwrong), esc(reply.sanoidwrong)) : '');
    });
  }
  reload();
});
