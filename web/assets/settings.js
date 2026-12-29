const form = document.getElementById('settings-form');
const fields = document.getElementById('settings-fields');
const status = document.getElementById('settings-status');
const startup = document.getElementById('startup');
const fps = document.getElementById('fps');
const bitrate = document.getElementById('bitrate');
const audio = document.getElementById('audio');
const encoder = document.getElementById('encoder');
let startupSupported = false;

async function request(options) {
  const response = await fetch('/api/settings', { cache: 'no-store', ...options });
  if (!response.ok) throw new Error((await response.text()).trim() || `HTTP ${response.status}`);
  return response.json();
}

function render(state) {
  fps.value = state.fps;
  bitrate.value = state.bitrate;
  audio.value = state.audio;
  encoder.value = state.encoder;
  startup.checked = state.startOnStartup;
  startupSupported = state.startupSupported;
  startup.disabled = !startupSupported;
  if (!startupSupported) document.getElementById('startup-hint').textContent = 'On Linux and macOS, run “urdp install” on the host to start urdp automatically.';
  const overrides = document.getElementById('overrides');
  overrides.hidden = !state.overrides?.length;
  overrides.textContent = `Command-line options override saved defaults: ${(state.overrides || []).join(', ')}. Remove these options when launching urdp to use the saved values.`;
  status.textContent = state.restartRequired ? 'Settings saved. Restart urdp to apply streaming defaults.' : 'Settings are up to date.';
}

form.addEventListener('submit', async (event) => {
  event.preventDefault();
  fields.disabled = true;
  status.textContent = 'Saving…';
  try {
    render(await request({
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ fps: Number(fps.value), bitrate: Number(bitrate.value), audio: Number(audio.value), encoder: encoder.value.trim(), startOnStartup: startup.checked }),
    }));
    if (!status.textContent.includes('Restart')) status.textContent = 'Settings saved.';
  } catch (error) {
    status.textContent = `Could not save settings: ${error.message}`;
  } finally {
    fields.disabled = false;
    startup.disabled = !startupSupported;
  }
});

try {
  render(await request());
  fields.disabled = false;
} catch (error) {
  status.textContent = `Could not load settings: ${error.message}. Reload this page to try again.`;
}

const streams = document.getElementById('stream-list');
const refresh = document.getElementById('refresh-streams');
const streamStatus = document.getElementById('stream-status');

async function loadStreams() {
  refresh.disabled = true;
  streamStatus.textContent = 'Loading streams…';
  try {
    const res = await fetch('/api/streams', { cache: 'no-store' });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const peers = await res.json();
    streams.replaceChildren();
    for (const peer of peers) {
      const row = document.createElement('div');
      row.className = 'stream-row';
      const label = document.createElement('div');
      const name = peer.source || 'Entire desktop';
      const time = new Date(peer.started).toLocaleTimeString();
      label.textContent = `${name} · ${peer.codec}`;
      const details = document.createElement('small');
      details.textContent = `${peer.client || 'Viewer'} · Started ${time} · ${peer.id.slice(0, 6)}`;
      label.append(details);
      const end = document.createElement('button');
      end.type = 'button';
      end.textContent = 'End stream';
      end.addEventListener('click', async () => {
        if (!confirm(`End the ${name} stream started at ${time}?`)) return;
        end.disabled = true;
        try {
          const result = await fetch('/api/streams/' + encodeURIComponent(peer.id), { method: 'DELETE' });
          if (!result.ok && result.status !== 404) throw new Error(`HTTP ${result.status}`);
          await loadStreams();
        } catch (error) {
          streamStatus.textContent = `Could not end stream: ${error.message}`;
          end.disabled = false;
        }
      });
      row.append(label, end);
      streams.append(row);
    }
    streamStatus.textContent = peers.length ? '' : 'No active streams.';
  } catch (error) {
    streamStatus.textContent = `Could not list streams: ${error.message}`;
  } finally {
    refresh.disabled = false;
  }
}
refresh.addEventListener('click', loadStreams);
loadStreams();
