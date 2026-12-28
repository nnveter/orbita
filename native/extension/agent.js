// The agent: asks Main for work and hands it to computing workers. It speaks
// the same protocol as the native agent (worker.go), but takes only what runs
// inside the browser's sandbox: WebAssembly, text search and the π test.
import { limitMemory } from './wasi.js';

const waitMS = 5000;
const leaseTTL = 30_000;
const kinds = ['', 'pi', 'wasm', 'grep'];

let settings = null;
let current = null; // identity of the running loop
let active = new Map(); // task ID -> { job, abort }
let results = new Map();
let wake = null; // aborts a poll that waits for new work
let remote = { Rev: 0 }; // settings from the panel
let done = 0;
let shown = '';

function report(state, error = '') {
  const { CPU, MiB } = node();
  const s = { state, error, done, limits: { cpu: CPU, mib: MiB }, tasks: active.size, list: [...active.values()].map((a) => ({ name: a.job.Name || 'Задача', cpu: a.job.CPU })) };
  if (JSON.stringify(s) === shown) return;
  shown = JSON.stringify(s);
  postMessage(s);
}
const sum = (field) => [...active.values()].reduce((n, a) => n + a.job[field], 0);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

onmessage = (e) => {
  const old = settings;
  settings = e.data;
  if (current && ['server', 'key', 'name', 'session'].every((k) => old[k] === settings[k])) return wake?.abort();
  stopAll();
  current = {};
  loop(current);
};

function stopAll() {
  for (const a of active.values()) a.abort.abort();
  active.clear();
  results.clear();
}

// node describes this device to Main (the Node structure in queue.go).
function node() {
  const s = settings;
  return {
    Name: s.name,
    Session: s.session,
    OS: 'browser',
    Arch: 'wasm',
    Version: s.version,
    Level: s.level,
    NoUpdate: 'Скачайте расширение заново: «Подключить устройство» → «Браузер»',
    CPU: Math.min(remote.CPU || s.cpu, s.capacity.CPU),
    MiB: Math.max(128, Math.min(remote.MiB || s.mib, s.capacity.MiB)),
    Capacity: s.capacity,
    ConfigRev: remote.Rev,
    InputStream: true,
    Engines: s.engine ? [s.engine] : [],
    ReadsBlobs: true,
    UsedCPU: sum('CPU'),
    UsedMiB: sum('MiB'),
  };
}

async function request(path, body, signal) {
  const r = await fetch(settings.server + '/' + path, {
    method: 'POST',
    headers: { Authorization: 'Bearer ' + settings.key, 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
    signal,
    cache: 'no-store',
    credentials: 'omit',
    redirect: 'error',
  });
  if (!r.ok) throw Object.assign(new Error((await r.text()).slice(0, 300).trim() || `Main ответил ${r.status}`), { status: r.status });
  return r;
}

async function loop(me) {
  let last = 0,
    checked = 0;
  report('connecting');
  while (me === current) {
    const started = Date.now();
    if (started - checked > 5000) {
      checked = started;
      // An older Main or no connection: keep the current settings.
      const cfg = await request('config', node(), AbortSignal.timeout(5000)).then((r) => r.json()).catch(() => null);
      if (me !== current) return;
      if (cfg) remote = cfg;
    }
    const sent = Object.fromEntries(results);
    // Results are delivered at once, and such a request is never aborted.
    const wait = results.size ? 0 : waitMS;
    wake = wait ? new AbortController() : null;
    const signals = [AbortSignal.timeout(wait + 15_000), ...(wake ? [wake.signal] : [])];
    let jobs;
    try {
      jobs = await (await request('poll', { ...node(), Results: sent, Active: [...active.keys()].sort(), WaitMS: wait }, AbortSignal.any(signals))).json();
    } catch (e) {
      if (me !== current) return;
      if (wake?.signal.aborted) continue; // a task finished or the settings changed
      if (e.status === 401 || Date.now() - last > leaseTTL) stopAll();
      if (e.status === 401) {
        current = null;
        return report('denied', 'Main не принимает ключ: он отозван или выдан другому устройству');
      }
      report('offline', e.status ? e.message : 'Нет связи с Main');
      await sleep(3000);
      continue;
    }
    if (me !== current) return;
    wake = null;
    last = Date.now();
    for (const id of Object.keys(sent)) results.delete(id);
    assign(jobs || []);
    report('online');
    // At most one request a second, unless there is a result to deliver.
    for (let left; !results.size && me === current && (left = 1000 - (Date.now() - started)) > 0; ) await sleep(Math.min(100, left));
  }
}

function assign(jobs) {
  const wanted = new Set(jobs.map((j) => j.ID));
  for (const [id, a] of active)
    if (!wanted.has(id)) {
      a.abort.abort();
      active.delete(id);
    }
  const { CPU, MiB } = node();
  for (const job of jobs) {
    // A result that is not delivered yet: the task is not to run again.
    if (active.has(job.ID) || results.has(job.ID)) continue;
    const problem = !kinds.includes(job.Kind || '')
      ? 'агент в браузере выполняет только WebAssembly, поиск текста и расчёт π'
      : job.CPU > CPU - sum('CPU') || job.MiB > MiB - sum('MiB')
        ? 'назначение превышает свободные ресурсы агента'
        : '';
    if (problem) {
      results.set(job.ID, { Error: problem });
      continue;
    }
    const a = { job, abort: new AbortController() };
    active.set(job.ID, a);
    execute(job, a.abort).then((r) => {
      if (active.get(job.ID) !== a) return; // stopped meanwhile
      active.delete(job.ID);
      results.set(job.ID, r);
      done++;
      wake?.abort();
    });
  }
}

/* Running one task */

async function execute(job, abort) {
  const started = performance.now();
  const output = [];
  const result = { Output: '', Error: '' };
  const timer = setTimeout(() => abort.abort(new Error('context deadline exceeded')), Math.min(2 ** 31 - 1, Math.max(1, job.Timeout) * 1000));
  try {
    if (job.Kind === 'wasm') {
      const [module, stdin, script] = await Promise.all([moduleOf(job, abort.signal), inputBytes(job, abort.signal), job.Engine ? scriptOf(job, abort.signal) : null]);
      await compute({ kind: 'wasm', module, stdin, ...script }, [stdin.buffer], abort.signal, output);
    } else if (job.Kind === 'grep') {
      // A large input is searched as it arrives, without keeping it.
      const input = job.Stream ? (await request('input?id=' + job.ID, node(), abort.signal)).body : (await inputBytes(job, abort.signal)).buffer;
      const n = await compute({ kind: 'grep', input, pattern: job.Pattern, all: job.Count === 'matches' }, [input], abort.signal, output);
      output.push(new TextEncoder().encode(String(n)));
    } else {
      const parts = await Promise.all(Array.from({ length: job.CPU }, (_, k) => compute({ kind: 'pi', steps: job.Steps, part: k, parts: job.CPU }, [], abort.signal, output)));
      result.Pi = parts.reduce((a, b) => a + b, 0) / job.Steps;
      output.push(new TextEncoder().encode(result.Pi.toFixed(15)));
    }
  } catch (e) {
    const why = abort.signal.aborted ? abort.signal.reason : e;
    result.Error = String(why?.message || why).slice(0, 1000);
    if (job.Engine && !abort.signal.aborted) {
      // The script names its error itself, as in tools.go.
      const said = (await new Blob(output).text()).split('\n').filter((l) => /^(Uncaught )?([A-Z][A-Za-z]*)?(Error|Exception)(: .|$)/.test(l)).at(-1);
      if (said) result.Error = `${said.slice(0, 500)} (${result.Error})`;
    }
  }
  clearTimeout(timer);
  abort.abort(); // ends the other workers of a failed task
  result.Output = (await new Blob(output).text()).replaceAll('\ufffd', '?');
  result.DurationMS = Math.round(performance.now() - started);
  return result;
}

// compute runs one step in a worker of its own and ends it with the task.
function compute(message, transfer, signal, output) {
  return new Promise((resolve, reject) => {
    signal.throwIfAborted();
    const w = new Worker('compute.js', { type: 'module' });
    const finish = (f, v) => {
      w.terminate();
      f(v);
    };
    signal.addEventListener('abort', () => finish(reject, signal.reason), { once: true });
    w.onmessage = ({ data }) => {
      if (data.output) output.push(data.output);
      else if (data.error != null) finish(reject, new Error(data.error));
      else finish(resolve, data.value);
    };
    w.onerror = (e) => finish(reject, new Error(e.message || 'поток вычислений завершился аварийно'));
    w.postMessage(message, transfer);
  });
}

const hex = (s) => Uint8Array.from(s.match(/../g) || [], (b) => parseInt(b, 16));

async function inputBytes(job, signal) {
  if (!job.Blob && !job.Stream && !job.InputFrom) return new TextEncoder().encode(job.Input || '');
  const r = await request((job.Blob ? 'storage/blob?id=' : 'input?id=') + job.ID, node(), signal);
  if (+r.headers.get('Content-Length') > job.MiB * 2 ** 20) throw new Error('входные данные не помещаются в память, выделенную задаче');
  const data = await r.arrayBuffer();
  if (!job.Blob || !job.BlobKey) return new Uint8Array(data);
  const key = await crypto.subtle.importKey('raw', hex(job.BlobKey), 'AES-CTR', false, ['decrypt']);
  return new Uint8Array(await crypto.subtle.decrypt({ name: 'AES-CTR', counter: hex(job.BlobIV), length: 128 }, key, data));
}

async function checked(path, want, signal) {
  const data = await (await request(path, node(), signal)).arrayBuffer();
  const sum = new Uint8Array(await crypto.subtle.digest('SHA-256', data));
  if (Array.from(sum, (b) => b.toString(16).padStart(2, '0')).join('') !== want) throw new Error('контрольная сумма модуля не совпадает');
  return data;
}

// A script in JavaScript: the interpreter gets it as a file, with the names
// Node.js has (node.js) loaded first.
async function scriptOf(job, signal) {
  const text = new TextEncoder();
  const [script, like] = await Promise.all([checked('module?raw=1&id=' + job.ID, job.Module, signal), fetch('node.js').then((r) => r.arrayBuffer())]);
  const env = { CLUSTER_CPU: 1, CLUSTER_MEMORY_MIB: job.MiB, CLUSTER_PART: job.Index || 0, CLUSTER_TASK: job.ID, CLUSTER_WASM: 1, ...job.Env, ...job.SecretEnv };
  return {
    args: ['qjs', '--std', '-I', '/.engine/node.js', '/' + job.File],
    env: Object.entries(env).map(([k, v]) => text.encode(`${k}=${v}\0`)),
    files: { '.engine/node.js': new Uint8Array(like), [job.File]: new Uint8Array(script) },
  };
}

// Parts of one task share a module: it is loaded and compiled once.
const modules = new Map();
async function moduleOf(job, signal) {
  const pages = Math.min(job.MiB - 64, 4096) * 16;
  const [path, want] = job.Engine ? [`engine?name=${job.Engine}&sum=${settings.engineSum}`, settings.engineSum] : ['module?raw=1&id=' + job.ID, job.Module];
  const id = want + ':' + pages;
  let m = modules.get(id);
  modules.delete(id);
  if (!m) {
    m = (async () => {
      return WebAssembly.compile(limitMemory(new Uint8Array(await checked(path, want, signal)), pages));
    })();
  }
  modules.set(id, m);
  if (modules.size > 8) modules.delete(modules.keys().next().value);
  try {
    return await m;
  } catch (e) {
    if (modules.get(id) === m) modules.delete(id);
    // Another part started this download and was stopped: load it again.
    if (e.name === 'AbortError' && !signal.aborted) return moduleOf(job, signal);
    throw e;
  }
}
