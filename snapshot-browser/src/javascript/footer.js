// In Unraid's footer, on every page: the copies that go to or come from a remote server now, and rewrites. A
// message comes for each every 2 seconds (showTransferProgress in remote.go).
(() => {
  const openedTime = Number(document.currentScript.dataset.now); // the server's time
  const LOST_AFTER = 10000; // ms without a message: it is no longer going, or its end was shown
  const transfers = new Map(); // id => the last message

  $(() => {
    if (typeof NchanSubscriber === 'undefined' || !$('#statusraid').length) return;
    const $line = $('<span id="sb-moving" class="hand" style="margin-left:12px" title="Open the Snapshot Browser"></span>')
      .hide()
      .insertAfter('#statusraid')
      .on('click', () => {
        location.href = '/Settings/SnapshotManager';
      });

    const describeTransfer = ({ peer: peerName, back: isToPeer, name, size, speed, percent, done: result }) => {
      if (percent !== undefined) {
        if (result === 'failed') return `Rewriting ${name} failed`;
        return result ? `Rewrote ${name}` : `Rewriting ${name}: ${percent}%`;
      }
      const transferText = isToPeer ? `${name} to ${peerName}` : `${name} from ${peerName}`;
      if (result === 'failed') return `${isToPeer ? 'Sending' : 'Receiving'} ${transferText} failed`;
      if (result) return `${isToPeer ? 'Sent' : 'Received'} ${transferText} (${size})`;
      return `${isToPeer ? 'Sending' : 'Receiving'} ${transferText}: ${size}, ${speed}/s`;
    };
    const drawTransfers = () => {
      const shownTransfers = [...transfers.values()];
      $line.empty().toggle(shownTransfers.length > 0);
      shownTransfers.forEach((transfer, i) => {
        const iconName = transfer.percent !== undefined ? 'clone' : transfer.back ? 'upload' : 'download';
        const iconHtml = `${i ? ' • ' : ''}<i class="fa fa-${iconName}"></i> `;
        $line.append(iconHtml, document.createTextNode(describeTransfer(transfer)));
      });
    };

    const messages = new NchanSubscriber('/sub/snapshot-browser-moving', {
      subscriber: 'websocket',
      reconnectTimeout: 5000,
    });
    messages.on('message', (rawMessage) => {
      let transfer;
      try {
        transfer = JSON.parse(rawMessage);
      } catch {
        return;
      }
      if (transfer.at < openedTime - LOST_AFTER / 1000) return; // the last one of before
      clearTimeout(transfers.get(transfer.id)?.timer);
      transfer.timer = setTimeout(() => {
        transfers.delete(transfer.id);
        drawTransfers();
      }, LOST_AFTER);
      transfers.set(transfer.id, transfer);
      drawTransfers();
    });
    messages.start();
  });
})();
