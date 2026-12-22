// The Log tab: the end of the log that the scheduled runs write.
$(() => {
  function show() {
    sb.post({ cmd: 'schedules' }, ({ log }) => {
      const $log = $('#sbl-log').text(log?.length ? log.join('\n') : '(empty)');
      $log.scrollTop($log[0].scrollHeight);
    });
  }
  $('#sbl-ref').click(show);
  show();
});
