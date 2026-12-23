export const iceUfrag = (sdp) => /^a=ice-ufrag:(\S+)/m.exec(sdp)?.[1];

// For an ICE restart, call this before setting the offer and pass its ufrag:
// an earlier gathering may be complete already, or complete only now.
export function gatheringComplete(pc, ufrag) {
  if (!ufrag && pc.iceGatheringState === 'complete') return Promise.resolve();
  return new Promise((resolve) => {
    const done = () => {
      clearTimeout(t);
      pc.removeEventListener('icegatheringstatechange', check);
      resolve();
    };
    let started = false;
    const check = () => {
      if (pc.iceGatheringState === 'gathering') started = true;
      if (pc.iceGatheringState !== 'complete') return;
      // There's no new "gathering" event if the earlier one was still going.
      const sdp = pc.localDescription?.sdp;
      if (!ufrag || iceUfrag(sdp) === ufrag && (started || /^a=candidate:/m.test(sdp))) done();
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
