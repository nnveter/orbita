// Checks the WASI layer and the text search of the browser extension.
// Run by TestExtensionCompute, which passes what the native agent printed.
import { readFileSync } from 'node:fs';
import assert from 'node:assert/strict';
import { runWasi, limitMemory } from '../extension/wasi.js';
import { grep } from '../extension/grep.js';

const enc = (s) => new TextEncoder().encode(s);
const run = async (file, input, pages) => {
  const out = [];
  await runWasi(await WebAssembly.compile(limitMemory(new Uint8Array(readFileSync(file)), pages)), enc(input), (b) => out.push(b));
  return new Blob(out).text();
};
assert.equal(await run('kernels/pi.wasm', '1000 0 1000', 64 * 16), process.argv[2]);
assert.equal(await run('examples/sum.wasm', '2 3 4.5', 192 * 16), process.argv[3]);
await assert.rejects(run('examples/sum.wasm', 'x', 192 * 16), /с кодом 1/);
await assert.rejects(run('examples/sum.wasm', '1', 1), /МиБ памяти/);

const text = enc('кот и кот\nпёс\nкот\n' + 'a'.repeat(100) + 'кот');
assert.equal(await grep(text.buffer, 'кот', false), 3);
assert.equal(await grep(text.buffer, 'кот', true), 4);
const pieces = new ReadableStream({
  start(c) {
    for (let i = 0; i < text.length; i += 7) c.enqueue(text.slice(i, i + 7));
    c.close();
  },
});
assert.equal(await grep(pieces, 'кот', true), 4);

// A script for Node.js in the interpreter the browser agent uses.
const script = async (text, input = '') => {
  const out = [];
  const files = { '.engine/node.js': readFileSync('engines/node.js'), 'main.js': enc(text) };
  const args = ['qjs', '--std', '-I', '/.engine/node.js', '/main.js'];
  await runWasi(await WebAssembly.compile(limitMemory(new Uint8Array(readFileSync('engines/qjs.wasm')), 192 * 16)), enc(input), (b) => out.push(b), { args, env: [enc('NAME=да\0')], files });
  return Buffer.concat(out).toString();
};
assert.equal(await script("const fs = require('node:fs');\nconsole.log(fs.readFileSync(0, 'utf8').trim(), process.env.NAME, { a: [1, 'б'] }, fs.existsSync('/etc'))", 'мир\n'), "мир да { a: [ 1, 'б' ] } false\n");
await assert.rejects(script("require('fs').writeFileSync('x', '1')"), /с кодом 1/);
