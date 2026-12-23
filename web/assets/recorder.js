export function setupRecorder(video, notify) {
  const record = document.getElementById('record');
  const badge = document.getElementById('record-stop');
  let worker, pc, timer, resolve, done, stopping, failed;

  function label(text) {
    record.textContent = text;
    badge.textContent = text;
  }
  function finish({ file, extension, error }) {
    if (file) {
      const link = document.createElement('a');
      link.href = URL.createObjectURL(file);
      link.download = 'urdp-' + new Date().toISOString().slice(0, 19).replaceAll(':', '-') + extension;
      link.click();
      setTimeout(() => URL.revokeObjectURL(link.href), 60000);
    }
    if (error) notify('Recording failed — ' + error);
    clearInterval(timer);
    label('Record');
    badge.hidden = true;
    record.disabled = false;
    record.setAttribute('aria-pressed', 'false');
    stopping = false;
    resolve?.();
    done = resolve = null;
  }
  function stop() {
    if (done && !stopping) {
      stopping = true;
      clearInterval(timer);
      label('Saving…');
      record.disabled = true;
      worker.postMessage({ stop: true });
    }
    return done;
  }
  badge.onclick = stop;
  record.onclick = async () => {
    if (done) return stop();
    if (!worker) return notify(isSecureContext ? 'Recording needs a browser with WebRTC encoded transforms.' : 'Open URDP over HTTPS to record.');
    if (!video.videoWidth || pc.connectionState !== 'connected') return notify('Waiting for video. Try again once connected.');
    const connection = pc;
    let stats;
    try { stats = await connection.getStats(); }
    catch { return notify('Could not read the stream codecs.'); }
    if (pc !== connection || done) return;
    const options = { start: true, width: video.videoWidth, height: video.videoHeight };
    for (const s of stats.values()) {
      if (s.type !== 'inbound-rtp' || !s.packetsReceived) continue;
      options[s.kind] = stats.get(s.codecId)?.mimeType;
    }
    if (video.srcObject?.getVideoTracks()[0] instanceof (window.MediaStreamTrackGenerator ?? Function)) return notify('Recording needs the WebRTC transport.');
    if (!options.video) return notify('Waiting for video codec. Try again in a moment.');
    done = new Promise(r => { resolve = r; });
    label('Cancel · Waiting for keyframe');
    badge.hidden = false;
    record.setAttribute('aria-pressed', 'true');
    worker.postMessage(options);
  };
  window.addEventListener('beforeunload', event => {
    if (done) event.preventDefault();
  });
  return {
    attach(connection, receivers, reconnect) {
      pc = connection;
      // Chromium bypasses transforms permanently once a receiver starts.
      // Install before negotiating, and only access frame data while recording.
      if (failed || !window.RTCRtpScriptTransform || !receivers.every(r => r && 'transform' in r)) return;
      try {
        worker = new Worker('/assets/record-worker.js', { type: 'module' });
        for (const r of receivers) r.transform = new RTCRtpScriptTransform(worker, r.track.kind);
      } catch (error) {
        failed = true;
        worker?.terminate();
        worker = null;
        throw error; // The next negotiation will skip the unsupported transforms.
      }
      worker.onmessage = ({ data }) => {
        if (!data.started) return finish(data);
        if (stopping) return;
        const start = performance.now();
        function tick() {
          const seconds = Math.floor((performance.now() - start) / 1000);
          label('Stop ' + Math.floor(seconds / 60) + ':' + String(seconds % 60).padStart(2, '0'));
        }
        tick();
        timer = setInterval(tick, 1000);
      };
      worker.onerror = () => {
        if (pc !== connection) return;
        failed = true;
        finish({ error: 'Recording unavailable in this browser.' });
        reconnect();
      };
    },
    async close() {
      const current = worker;
      if (done) await stop();
      if (worker !== current) return;
      worker?.terminate();
      worker = pc = null;
    },
  };
}
