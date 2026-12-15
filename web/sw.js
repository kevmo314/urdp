// Never store desktop data or serve an old client to an upgraded host.
self.addEventListener('fetch', event => {
  const req = event.request;
  if (req.mode !== 'navigate' || new URL(req.url).pathname.startsWith('/api/')) return;
  event.respondWith(fetch(req).catch(() => new Response(
    '<!doctype html><meta name="viewport" content="width=device-width"><title>URDP</title>' +
    '<body style="background:#0d0d0d;color:white;font:18px system-ui;padding:8%">' +
    '<h1>URDP</h1><p>Cannot reach the host. Check your connection.</p><a style="color:#78a8ff" href="">Retry</a>',
    { status: 503, headers: { 'Content-Type': 'text/html; charset=utf-8' } }
  )));
});
