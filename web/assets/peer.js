// again: call before setting an ICE restart offer, while the state may still
// say the previous gathering is complete.
export function gatheringComplete(pc, again = false) {
  if (!again && pc.iceGatheringState === 'complete') return Promise.resolve();
  return new Promise((resolve) => {
    const done = () => {
      clearTimeout(t);
      pc.removeEventListener('icegatheringstatechange', check);
      resolve();
    };
    // Don't take the end of an earlier, slow gathering for this one's.
    let started = !again || pc.iceGatheringState === 'gathering';
    const check = () => {
      if (pc.iceGatheringState === 'gathering') started = true;
      if (pc.iceGatheringState === 'complete' && started) done();
    };
    // Host candidates arrive almost immediately; don't wait on slow STUN.
    const t = setTimeout(done, 1000);
    pc.addEventListener('icegatheringstatechange', check);
  });
}

export function gamepadChannels(pc) {
  const buttons = pc.createDataChannel('gamepad-buttons', { ordered: true, priority: 'high' });
  const motion = pc.createDataChannel('gamepad', { ordered: false, maxRetransmits: 0, priority: 'high' });
  return { buttons, motion };
}
