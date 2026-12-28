// One computation in a thread of its own, so it can be stopped at any time.
import { runWasi } from './wasi.js';
import { grep } from './grep.js';

function pi({ steps, part, parts }) {
  let sum = 0;
  for (let i = Math.floor((part * steps) / parts), end = Math.floor(((part + 1) * steps) / parts); i < end; i++) {
    const x = (i + 0.5) / steps;
    sum += 4 / (1 + x * x);
  }
  return sum;
}

onmessage = async ({ data }) => {
  try {
    let value = null;
    if (data.kind === 'pi') value = pi(data);
    else if (data.kind === 'grep') value = await grep(data.input, data.pattern, data.all);
    else await runWasi(data.module, data.stdin, (output) => postMessage({ output }), data);
    postMessage({ value });
  } catch (e) {
    postMessage({ error: String(e?.message || e) });
  }
};
