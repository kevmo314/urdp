export function gatheringComplete(pc) {
  if (pc.iceGatheringState === 'complete') return Promise.resolve();
  return new Promise((resolve) => {
    // Host candidates arrive almost immediately; don't wait on slow STUN.
    const t = setTimeout(resolve, 1000);
    pc.addEventListener('icegatheringstatechange', () => {
      if (pc.iceGatheringState === 'complete') { clearTimeout(t); resolve(); }
    });
  });
}

export function gamepadChannels(pc) {
  const buttons = pc.createDataChannel('gamepad-buttons', { ordered: true, priority: 'high' });
  const motion = pc.createDataChannel('gamepad', { ordered: false, maxRetransmits: 0, priority: 'high' });
  return { buttons, motion };
}
