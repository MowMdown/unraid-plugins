// Shared by the Fan and LEDs tabs. Inputs carry data-k="SETTINGS_KEY"; a
// section (.ug-sec, data-sec=...) has its own Apply and Reset, like Snapshot
// Browser. Colors are stored "R G B", brightness 1-255 (shown in %). An
// element with data-k and data-list holds checkboxes; its value is the
// checked boxes' values, space separated ("bay1 cpu").
// Unraid renders all tabs in one page: both tabs load this file and call
// init, so it is set up once and init only adds the status callback.
var UG = window.UG || (function () {
  var url = '/plugins/ugreen-led-fan-ctl/include/actions.php', cfg = {}, statusCb = null, readyCbs = [], started = false;

  function post(args, done) {
    $.post(url, $.extend({ csrf_token: csrf_token }, args), function (r) {
      if (r.error) { swal({ title: 'Not saved', text: r.error, type: 'error' }); return; }
      done(r);
    }, 'json').fail(function () { swal({ title: 'Error', text: 'No answer from the server', type: 'error' }); });
  }
  function toHex(v) {
    return '#' + (v || '0 0 0').split(' ').map(function (n) { return ('0' + (+n).toString(16)).slice(-2); }).join('');
  }
  function fromHex(h) { return [1, 3, 5].map(function (i) { return parseInt(h.substr(i, 2), 16); }).join(' '); }
  function pct(v) { return Math.round(v * 100 / 255); }

  // a list's own checkboxes, not those of a list inside it
  function boxes(el) { return $(el).find('input[type=checkbox]').filter(function () { return $(this).parent().closest('[data-list]')[0] === el; }); }
  function show(el) {
    var $e = $(el), v = cfg[$e.data('k')];
    if (v === undefined) return;
    if ($e.is('[data-list]')) {
      var on = v.split(' ');
      boxes(el).each(function () { this.checked = on.indexOf(this.value) >= 0; });
    } else if ($e.is('[type=color]')) $e.val(toHex(v));
    else if ($e.is('[type=checkbox]')) $e.prop('checked', v == 'true');
    else if ($e.data('scale')) $e.val(v === '' ? '' : pct(v));
    else $e.val(v);
  }
  function value(el) {
    var $e = $(el);
    if ($e.is('[data-list]')) return boxes(el).filter(':checked').map(function () { return this.value; }).get().join(' ');
    if ($e.is('[type=color]')) return fromHex($e.val());
    if ($e.is('[type=checkbox]')) return $e.prop('checked') ? 'true' : 'false';
    if ($e.data('scale')) return $e.val() === '' ? '' : String(Math.max(1, Math.min(255, Math.round($e.val() * 255 / 100))));
    return $.trim($e.val());
  }
  function changed(el) {
    var $e = $(el), c = cfg[$e.data('k')];
    if (c === undefined) return false;
    if ($e.data('scale')) return c === '' ? $e.val() !== '' : pct(c) != $e.val();
    return value(el) !== c;
  }
  // data-show="KEY=a|b": only shown while KEY's input has one of those values
  function toggles() {
    $('[data-show]').each(function () {
      var p = $(this).data('show').split('='), $i = $('[data-k=' + p[0] + ']');
      $(this).toggle(p[1].split('|').indexOf(value($i[0])) >= 0);
    });
  }
  function dirty($sec) {
    var d = false;
    $sec.find('[data-k]').each(function () { if (changed(this)) d = true; });
    $sec.find('.ug-save,.ug-undo').prop('disabled', !d);
  }
  function fill($scope) {
    $scope.find('[data-k]').each(function () { show(this); });
    $('.ug-sec').each(function () { dirty($(this)); });
    toggles();
  }

  function init(opts) {
    if (opts && opts.status) statusCb = opts.status;
    if (opts && opts.ready) readyCbs.push(opts.ready);
    if (started) return;
    started = true;
    post({ cmd: 'get' }, function (r) {
      cfg = r.settings;
      // tabs add their own rows (and defaults for keys not saved yet) first
      readyCbs.forEach(function (cb) { cb(r, cfg); });
      fill($(document));
      if (statusCb) statusCb(r.status);
    });
    $(document).on('input change', '.ug-sec [data-k]', function () {
      dirty($(this).closest('.ug-sec'));
      toggles();
    });
    $('.ug-undo').click(function () { fill($(this).closest('.ug-sec')); });
    $('.ug-save').click(function () {
      var $sec = $(this).closest('.ug-sec'), vals = {}, $b = $sec.find('.ug-save,.ug-undo');
      $sec.find('[data-k]').each(function () { vals[$(this).data('k')] = value(this); });
      $b.prop('disabled', true);
      post({ cmd: 'save', sec: $sec.data('sec'), vals: vals }, function (r) {
        cfg = r.settings;
        fill($sec);
        if (statusCb) setTimeout(refresh, 1500);
        // the LED daemon restarts and writes the bays again: rebuild those rows
        if ($sec.data('reload')) setTimeout(function () {
          post({ cmd: 'get' }, function (g) {
            cfg = g.settings;
            readyCbs.forEach(function (cb) { cb(g, cfg); });
            fill($sec);
          });
        }, 3000);
      });
    });
    setInterval(refresh, 5000);
  }
  function refresh() {
    if (!statusCb || document.hidden) return;
    $.post(url, { csrf_token: csrf_token, cmd: 'status' }, function (r) { if (r.status) statusCb(r.status); }, 'json');
  }
  function esc(t) { return $('<span>').text(t == null ? '' : String(t)).html(); }
  return { init: init, esc: esc, post: post };
})();
