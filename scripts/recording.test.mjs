import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createRecording, mediaClock, primaryOpus } from '../web/assets/recording.js';

test('extracts only the primary Opus packet from RED', () => {
  const data = Uint8Array.of(0xf4, 0xad, 0x25);
  assert.deepEqual(primaryOpus(Uint8Array.of(111, ...data)), data);
  // Two redundant blocks including a 10-bit size.
  const headers = [239, 15, 1, 2, 239, 7, 128, 2, 111];
  assert.deepEqual(primaryOpus(Uint8Array.of(...headers, ...new Uint8Array(260), ...data)), data);
  for (const bad of [[], [239], [111], [239, 0, 0, 1, 111, 0]]) {
    assert.throws(() => primaryOpus(Uint8Array.from(bad)), /Invalid RED/);
  }
});

test('independent RTP clocks handle wrap, duplicates, jitter and gaps', () => {
  const video = mediaClock(90000), audio = mediaClock(48000);
  assert.equal(video(2 ** 32 - 900, 0), 0);
  assert.equal(audio(175, 0.01), 0.01);
  assert.equal(video(0, 0.03), 0.01);
  assert.equal(audio(655, 0.06), 0.02);
  assert.equal(video(0, 0.03), null);
  assert.equal(video(2 ** 32 - 90, 0.04), null);
  assert.equal(video(8100, 0.15), 0.1);
});

for (const audio of [false, true]) {
  test('MP4 preserves VP8 payload and ' + (audio ? 'primary Opus bytes' : 'video-only track'), async () => {
    // Black 16x16 keyframe from libvpx.
    const bytes = Buffer.from('EAIAnQEqEAAQAABHCIWFiIWEiAICAAwNYAD+/6tQgA==', 'base64');
    const first = { video: true, codec: 'vp8', type: 'key', width: 16, height: 16, bytes, arrival: 20, timestamp: 100 };
    const mux = await createRecording(first, audio);
    await mux.add(first);
    const opus = Uint8Array.of(0xf4, 0xff, 0xfe);
    if (audio) await mux.add({ video: false, codec: 'red', arrival: 25, timestamp: 900, bytes: Uint8Array.of(111, ...opus) });
    const { file, extension } = await mux.finish(1020);
    const mp4 = Buffer.from(await file.arrayBuffer());
    assert.equal(extension, '.mp4');
    assert.equal(file.type, 'video/mp4');
    assert.equal(mp4.toString('ascii', 4, 8), 'ftyp');
    assert.ok(mp4.includes('moov') && mp4.includes('vp08') && mp4.includes(bytes));
    assert.equal(mp4.includes('Opus'), audio);
    if (audio) assert.ok(mp4.includes(opus));
  });
}
