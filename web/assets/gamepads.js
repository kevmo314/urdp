// The browser can assign sparse indices. Keep a stable slot per connected
// controller, including when a lower-index controller disconnects.
export class GamepadForwarder {
  slots = Array(4).fill(null);
  restart = 0; // the last ICE restart; the host ignores states from before it

  // Send transitions on both paths. The first copy wins, and the reliable
  // channel recovers short taps even if both fast snapshots are lost.
  send(state, transition) {
    const i = state.i;
    if (transition) this.edges[i]++;
    if (this.restart) state = { ...state, restart: this.restart };
    const msg = JSON.stringify({ ...state, seq: ++this.seq, edge: this.edges[i] });
    if (transition) this.buttons.send(msg);
    if (this.channel.bufferedAmount < 256) this.channel.send(msg);
  }

  // bind starts over for a new connection's channels.
  bind(channel, buttons) {
    this.channel = channel;
    this.buttons = buttons;
    this.seq = 0;
    this.restart = 0;
    this.edges = this.slots.map(() => 0);
    this.slots.fill(null);
  }

  // rumble plays the host's motor speeds on the pad in slot m.i. The host
  // repeats them every 250ms while a motor runs, so a lost connection can't
  // leave it running.
  rumble(m, browser) {
    const index = this.slots[m.i]?.index;
    const pad = Array.from(browser.getGamepads()).find(gp => gp && gp.index === index);
    const motors = pad?.vibrationActuator;
    if (!motors?.playEffect) return; // no motors, or a browser without the API
    const played = m.strong || m.weak ? motors.playEffect('dual-rumble', {
      duration: 800, strongMagnitude: m.strong / 65535, weakMagnitude: m.weak / 65535,
    }) : motors.reset();
    played.catch(() => {}); // the pad can't play this effect
  }

  poll(channel, buttons, browser, now) {
    if (channel !== this.channel) this.bind(channel, buttons);
    if (channel?.readyState !== 'open' || buttons?.readyState !== 'open') return 'Waiting for the gamepad channel.';
    if (!browser.getGamepads) return 'Gamepad access unavailable. Open the viewer over HTTPS.';
    let devices;
    try {
      devices = Array.from(browser.getGamepads()).filter(gp => gp?.connected && gp.mapping !== 'xr-standard');
    } catch (e) {
      return 'Browser blocked gamepad access. ' + e.message;
    }
    for (const [i, slot] of this.slots.entries()) {
      if (slot && !devices.some(gp => gp.index === slot.index)) {
        this.send({ i, gone: true }, true);
        this.slots[i] = null;
      }
    }
    if (!devices.length) return 'No gamepad detected. Keep this tab focused and press A on the controller.';
    let count = 0, raw = false;
    for (const gp of devices) {
      let i = this.slots.findIndex(slot => slot?.index === gp.index);
      if (i < 0) i = this.slots.indexOf(null);
      if (i < 0) continue;
      count++;
      // Unmapped devices expose hardware order. Use that order as a
      // best effort and tell the viewer the layout may differ.
      raw ||= gp.mapping !== 'standard';
      const b = gp.buttons.slice(0, 17).map(button => +button.value.toFixed(3));
      const a = gp.axes.slice(0, 4).map(axis => +axis.toFixed(3));
      // Analog trigger pressure stays lossy. Protect crossing the threshold
      // and returning to zero without queueing every intermediate value.
      const keys = b.map((v, k) => {
        if (v > 0.5) return 2;
        return (k === 6 || k === 7) && v > 0 ? 1 : 0;
      }).join('');
      const prev = this.slots[i];
      const transition = keys !== prev?.keys;
      // Coalesce motion while SCTP is backed up. Poll again for the latest
      // value instead of queueing positions the player has already passed.
      if (!transition && channel.bufferedAmount >= 256) continue;
      const msg = JSON.stringify([b, a]);
      const changed = msg !== prev?.msg;
      const active = b.some(Boolean) || a.some(Boolean);
      // Repeat a transition on every poll at first. The next one can't be
      // applied before it, and SCTP takes long to repeat a lost one.
      const refresh = now - prev?.transitionAt < 100 ? 10 : active || now - prev?.changedAt < 150 ? 50 : 250;
      if (changed || now - prev.at >= refresh) {
        this.send({ i, b, a }, transition);
        this.slots[i] = {
          index: gp.index, keys, msg, at: now,
          changedAt: changed ? now : prev.changedAt,
          transitionAt: transition ? now : prev.transitionAt,
        };
      }
    }
    return 'Sending ' + count + (count === 1 ? ' gamepad.' : ' gamepads.') +
      (raw ? ' Using device order. Button layout may differ.' : '') +
      (devices.length > count ? ' Only four controllers can be forwarded.' : '');
  }
}
