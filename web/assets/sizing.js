// CSS pixels already include client display scaling and browser zoom.
// Only explicitly pixel-matched modes use physical device pixels.
export function clientSize(width, height, zoom, dpr) {
  const factor = zoom === 'device' ? dpr : 100 / Number(zoom);
  const pixels = n => Math.round(n * factor / 2) * 2;
  return { width: pixels(width), height: pixels(height) };
}

export function popupSize(win, screen, scale) {
  const ratio = Math.min(scale, screen.availWidth * .95 / win.width,
    screen.availHeight * .9 / win.height);
  return {
    width: Math.max(320, Math.round(win.width * ratio)),
    height: Math.max(240, Math.round(win.height * ratio)),
  };
}
