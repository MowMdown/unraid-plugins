// The Log tab: the end of the log that the scheduled runs write.
$(() => {
  function showLog() {
    sb.postCommand({ cmd: 'schedules' }, ({ log: lines }) => {
      const $log = $('#sbl-log').text(lines?.length ? lines.join('\n') : '(empty)');
      $log.scrollTop($log[0].scrollHeight);
    });
  }
  $('#sbl-ref').click(showLog);
  showLog();
});
