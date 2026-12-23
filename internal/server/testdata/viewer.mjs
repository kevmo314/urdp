// Runs the web viewer's receiver for framelink_test.go: one JSON message in,
// one out.
import { createInterface } from 'node:readline';
import { pathToFileURL } from 'node:url';

const { FrameReceiver } = await import(pathToFileURL(process.argv[2]));
const rx = new FrameReceiver();
for await (const line of createInterface({ input: process.stdin })) {
  const m = JSON.parse(line);
  const out = { frames: [] };
  if (m.packet) {
    out.frames = rx.receive(new Uint8Array(Buffer.from(m.packet, 'base64')), m.now)
      .map((f) => ({ id: f.id, key: f.key, refs: f.refs, data: Buffer.from(f.data).toString('base64') }));
  }
  for (const f of out.frames) rx.confirm(f.id);
  if (m.reset) rx.decoderReset();
  if (m.feedback) {
    const b = rx.feedback(m.now);
    if (b) out.feedback = Buffer.from(b).toString('base64');
  }
  out.missing = rx.missing().length;
  console.log(JSON.stringify(out));
}
