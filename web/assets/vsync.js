// Median of how long frames waited for the display (ms) and how far their
// phase against the refresh strays from typical. Waits wrap at one refresh
// period, so the phase is averaged around a circle.
export function vsyncReport(waits, period, span) {
  let x = 0, y = 0;
  for (const w of waits) {
    x += Math.cos(2 * Math.PI * w / period);
    y += Math.sin(2 * Math.PI * w / period);
  }
  const mean = Math.atan2(y, x) * period / (2 * Math.PI);
  const deviation = waits.map((w) => {
    const d = (w - mean) / period;
    return Math.abs(d - Math.round(d)) * period;
  }).sort((a, b) => a - b);
  const sorted = [...waits].sort((a, b) => a - b);
  return { period, span, frames: waits.length, wait: sorted[sorted.length >> 1], spread: deviation[Math.floor(deviation.length * 0.9)] };
}

// The refresh interval from consecutive animation frame times, or undefined
// if it isn't fixed (variable refresh rate, or a page too busy to tell).
export function refreshPeriod(ticks) {
  const gaps = ticks.slice(1).map((t, i) => t - ticks[i]).sort((a, b) => a - b);
  const median = gaps[gaps.length >> 1];
  const steady = gaps.filter((g) => Math.abs(g - median) < median * 0.1);
  if (steady.length < gaps.length * 0.8) return undefined;
  return steady.reduce((a, b) => a + b, 0) / steady.length;
}

// Calls report about four times a second while video is playing.
export function reportVsync(video, report) {
  let period, measured = -Infinity, waits = [], start;
  const measure = () => {
    const ticks = [];
    const tick = (now) => {
      ticks.push(now);
      if (ticks.length < 120) requestAnimationFrame(tick);
      else period = refreshPeriod(ticks);
    };
    requestAnimationFrame(tick);
  };
  const frame = (now, meta) => {
    video.requestVideoFrameCallback(frame);
    if (now - measured > 30000) { measured = now; measure(); }
    start ??= now;
    waits.push(meta.expectedDisplayTime - meta.presentationTime);
    const span = now - start;
    if (span < 250) return;
    if (period && span < 1000) report(vsyncReport(waits, period, span));
    waits = [];
    start = now;
  };
  video.requestVideoFrameCallback(frame);
}
