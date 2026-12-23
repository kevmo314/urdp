// Nothing else here loads app.js, so a merge can break the page unnoticed.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readdirSync, readFileSync } from 'node:fs';
import test from 'node:test';

const dir = new URL('../web/assets/', import.meta.url);
for (const name of readdirSync(dir).filter((f) => f.endsWith('.js'))) {
  test(`${name} parses`, () => {
    assert.doesNotThrow(() => execFileSync(process.execPath, ['--input-type=module', '--check'], { input: readFileSync(new URL(name, dir)), stdio: 'pipe' }));
  });
}
