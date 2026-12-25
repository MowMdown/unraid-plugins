// In Unraid's footer, on every page: the copies that go to a remote server now, or come from one,
// those one gets back for a restore there, and rewrites. The engine sends a message for each every 2 seconds
// (showMoving in remote.go).
(() => {
  const opened = Number(document.currentScript.dataset.now); // the server's time
  const LOST = 10000; // ms without a message: it is no longer going, or its end was shown
  const copies = new Map(); // id => the last message

  $(() => {
    if (typeof NchanSubscriber === 'undefined' || !$('#statusraid').length) return;
    const $line = $('<span id="sb-moving" class="hand" style="margin-left:12px" title="Open the Snapshot Browser"></span>')
      .hide().insertAfter('#statusraid')
      .on('click', () => { location.href = '/Settings/SnapshotManager'; });

    const text = ({ peer, back, name, size, speed, percent, done }) => {
      if (percent !== undefined) {
        if (done === 'failed') return `Rewriting ${name} failed`;
        return done ? `Rewrote ${name}` : `Rewriting ${name}: ${percent}%`;
      }
      const what = back ? `${name} to ${peer}` : `${name} from ${peer}`;
      if (done === 'failed') return `${back ? 'Sending' : 'Receiving'} ${what} failed`;
      if (done) return `${back ? 'Sent' : 'Received'} ${what} (${size})`;
      return `${back ? 'Sending' : 'Receiving'} ${what}: ${size}, ${speed}/s`;
    };
    const draw = () => {
      const list = [...copies.values()];
      $line.empty().toggle(list.length > 0);
      list.forEach((copy, i) => {
        const kind = copy.percent !== undefined ? 'clone' : copy.back ? 'upload' : 'download';
        const icon = `${i ? ' • ' : ''}<i class="fa fa-${kind}"></i> `;
        $line.append(icon, document.createTextNode(text(copy)));
      });
    };

    const messages = new NchanSubscriber('/sub/snapshot-browser-moving', { subscriber: 'websocket', reconnectTimeout: 5000 });
    messages.on('message', (raw) => {
      let copy;
      try { copy = JSON.parse(raw); } catch { return; }
      if (copy.at < opened - LOST / 1000) return; // the last one of before
      clearTimeout(copies.get(copy.id)?.timer);
      copy.timer = setTimeout(() => { copies.delete(copy.id); draw(); }, LOST);
      copies.set(copy.id, copy);
      draw();
    });
    messages.start();
  });
})();
