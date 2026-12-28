// What scripts written for Node.js use most, over QuickJS: require with
// modules of the project, fs, path, os, util, process, Buffer and console.
// The browser agent runs the same file without the file system.
(() => {
  'use strict';
  const g = globalThis, std = g.std, os = g.os;
  const utf8 = (s) => {
    const out = [];
    for (const ch of String(s)) {
      const c = ch.codePointAt(0);
      if (c < 0x80) out.push(c);
      else if (c < 0x800) out.push(0xc0 | (c >> 6), 0x80 | (c & 63));
      else if (c < 0x10000) out.push(0xe0 | (c >> 12), 0x80 | ((c >> 6) & 63), 0x80 | (c & 63));
      else out.push(0xf0 | (c >> 18), 0x80 | ((c >> 12) & 63), 0x80 | ((c >> 6) & 63), 0x80 | (c & 63));
    }
    return out;
  };
  const text = (b) => {
    let out = '', part = [];
    for (let i = 0; i < b.length; ) {
      const c = b[i], n = c < 0x80 ? 1 : c >> 5 === 6 ? 2 : c >> 4 === 14 ? 3 : c >> 3 === 30 ? 4 : 0;
      let v = n === 1 ? c : n ? c & (0xff >> (n + 1)) : 0xfffd, ok = n > 0 && i + n <= b.length;
      for (let k = 1; ok && k < n; k++) (b[i + k] & 0xc0) === 0x80 ? (v = (v << 6) | (b[i + k] & 63)) : (ok = false);
      part.push(ok ? v : 0xfffd);
      i += ok ? n : 1;
      if (part.length > 4096) (out += String.fromCodePoint(...part)), (part = []);
    }
    return out + String.fromCodePoint(...part);
  };
  const digits = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';
  class Buffer extends Uint8Array {
    static from(x, how) {
      if (typeof x !== 'string') return super.from(x instanceof ArrayBuffer ? new Uint8Array(x) : x);
      if (how === 'hex') return super.from((x.match(/../g) || []).map((h) => parseInt(h, 16)));
      if (how === 'base64') {
        const out = [];
        let v = 0, n = 0;
        for (const c of x) {
          const d = digits.indexOf(c);
          if (d < 0) continue;
          v = ((v << 6) | d) & 0xffffff;
          if ((n += 6) >= 8) out.push((v >> (n -= 8)) & 255);
        }
        return super.from(out);
      }
      return super.from(utf8(x));
    }
    static alloc(n) { return new Buffer(n); }
    static isBuffer(x) { return x instanceof Buffer; }
    static byteLength(x) { return typeof x === 'string' ? utf8(x).length : x.length; }
    static concat(list) {
      const out = new Buffer(list.reduce((n, x) => n + x.length, 0));
      let at = 0;
      for (const x of list) out.set(x, at), (at += x.length);
      return out;
    }
    toString(how) {
      if (how === 'hex') return Array.from(this, (b) => b.toString(16).padStart(2, '0')).join('');
      if (how === 'base64') {
        let out = '';
        for (let i = 0; i < this.length; i += 3) {
          const v = (this[i] << 16) | ((this[i + 1] || 0) << 8) | (this[i + 2] || 0);
          out += digits[v >> 18] + digits[(v >> 12) & 63] + (i + 1 < this.length ? digits[(v >> 6) & 63] : '=') + (i + 2 < this.length ? digits[v & 63] : '=');
        }
        return out;
      }
      return text(this);
    }
  }
  g.Buffer ||= Buffer;
  g.TextEncoder ||= class { encode(s = '') { return Uint8Array.from(utf8(s)); } };
  g.TextDecoder ||= class { decode(b = []) { return text(b instanceof ArrayBuffer ? new Uint8Array(b) : b); } };

  /* console prints values the way Node.js does */
  const inspect = (v, depth = 0, seen = []) => {
    if (typeof v === 'string') return depth ? `'${v.replace(/\\/g, '\\\\').replace(/'/g, "\\'").replace(/\n/g, '\\n')}'` : v;
    if (typeof v === 'bigint') return v + 'n';
    if (typeof v === 'function') return `[Function: ${v.name || '(anonymous)'}]`;
    if (v === null || typeof v !== 'object') return Object.is(v, -0) ? '-0' : String(v);
    if (v instanceof Error) return v.stack ? `${v.name}: ${v.message}\n${v.stack}`.trimEnd() : String(v);
    if (v instanceof Date) return v.toISOString();
    if (v instanceof RegExp) return String(v);
    if (seen.includes(v)) return '[Circular *1]';
    if (depth > 3) return Array.isArray(v) ? '[Array]' : '[Object]';
    const next = [...seen, v], show = (x) => inspect(x, depth + 1, next);
    let head = '', items, ends = '{}';
    if (Array.isArray(v) || ArrayBuffer.isView(v)) {
      ends = '[]';
      head = Array.isArray(v) ? '' : `${v.constructor.name}(${v.length}) `;
      items = Array.from(v).slice(0, 100).map(show);
      if (v.length > 100) items.push(`... ${v.length - 100} more items`);
    } else if (v instanceof Map) (head = `Map(${v.size}) `), (items = [...v].map(([k, x]) => `${show(k)} => ${show(x)}`));
    else if (v instanceof Set) (head = `Set(${v.size}) `), (items = [...v].map(show));
    else {
      const name = v.constructor?.name;
      if (name && name !== 'Object') head = name + ' ';
      items = Object.keys(v).map((k) => `${/^[A-Za-z_$][\w$]*$/.test(k) ? k : `'${k}'`}: ${show(v[k])}`);
    }
    if (!items.length) return head + ends;
    const line = `${head}${ends[0]} ${items.join(', ')} ${ends[1]}`;
    if (line.length <= 76 && !line.includes('\n')) return line;
    const pad = '  '.repeat(depth + 1);
    return `${head}${ends[0]}\n${items.map((x) => pad + x).join(',\n')}\n${pad.slice(2)}${ends[1]}`;
  };
  const format = (...a) => {
    if (typeof a[0] === 'string' && a.length > 1 && /%[sdifjoO%]/.test(a[0])) {
      const rest = a.slice(1);
      a = [a[0].replace(/%([sdifjoO%])/g, (m, k) => (k === '%' ? '%' : !rest.length ? m : k === 's' ? inspect(rest.shift()) : k === 'j' ? JSON.stringify(rest.shift()) : /[oO]/.test(k) ? inspect(rest.shift(), 1) : String(k === 'i' ? parseInt(rest.shift()) : Number(rest.shift())))), ...rest];
    }
    return a.map((x) => inspect(x)).join(' ');
  };
  const put = (f, s) => (f.puts(s), f.flush());
  const say = (f) => (...a) => put(f, format(...a) + '\n');
  g.console = { log: say(std.out), info: say(std.out), debug: say(std.out), error: say(std.err), warn: say(std.err), trace: say(std.err), dir: say(std.out), table: say(std.out), time() {}, timeEnd() {}, assert: (ok, ...a) => ok || g.console.error('Assertion failed' + (a.length ? ':' : ''), ...a) };

  /* files */
  const fail = (code, call, name) => Object.assign(new Error(`${code}: ${{ ENOENT: 'no such file or directory', EACCES: 'permission denied' }[code] || 'operation failed'}, ${call} '${name}'`), { code, syscall: call, path: name });
  const codes = { 2: 'ENOENT', 44: 'ENOENT', 13: 'EACCES', 17: 'EEXIST', 20: 'EEXIST', 54: 'ENOTDIR', 31: 'EISDIR', 55: 'ENOTEMPTY', 22: 'EFBIG' };
  const need = (e, call, name) => { if (e) throw fail(codes[Math.abs(e)] || 'EIO', call, name); };
  const encoding = (o) => (typeof o === 'string' ? o : o?.encoding);
  const bytesOf = (f) => {
    const list = [];
    for (;;) {
      const b = new Uint8Array(65536), n = f.read(b.buffer, 0, b.length);
      if (n <= 0) break;
      list.push(b.subarray(0, n));
    }
    return Buffer.concat(list);
  };
  const isInput = (p) => p === 0 || p === '/dev/stdin';
  const open = (p, mode, call) => {
    const e = {}, f = std.open(p, mode, e);
    if (!f) need(e.errno || 2, call, p);
    return f;
  };
  const stat = (p, call = 'stat') => {
    const [s, e] = os.stat(p);
    need(e, call, p);
    const kind = s.mode & 0o170000;
    return { size: s.size, mode: s.mode, mtimeMs: s.mtime, mtime: new Date(s.mtime), isFile: () => kind === 0o100000, isDirectory: () => kind === 0o040000, isSymbolicLink: () => false };
  };
  const has = (p) => os.stat(p)[1] === 0;
  const save = (mode) => (p, data, o) => {
    if (p === 1 || p === 2) return put(p === 1 ? std.out : std.err, String(data));
    const b = typeof data === 'string' ? Buffer.from(data, encoding(o)) : new Uint8Array(data.buffer || data, data.byteOffset || 0, data.byteLength ?? data.length);
    const f = open(p, mode, 'open');
    const n = f.write(b.buffer, b.byteOffset, b.byteLength), broken = f.close();
    if (n !== b.byteLength || broken) throw fail('EFBIG', 'write', p);
  };
  const fs = {
    readFileSync(p, o) {
      let b;
      if (isInput(p)) b = bytesOf(std.in);
      else {
        const f = open(p, 'rb', 'open');
        b = bytesOf(f);
        f.close();
      }
      return encoding(o) ? b.toString(encoding(o)) : b;
    },
    writeFileSync: save('wb'),
    appendFileSync: save('ab'),
    existsSync: has,
    statSync: stat,
    lstatSync: stat,
    accessSync: (p) => void stat(p, 'access'),
    readdirSync(p, o) {
      const [list, e] = os.readdir(p);
      need(e, 'scandir', p);
      const names = list.filter((x) => x !== '.' && x !== '..').sort();
      return o?.withFileTypes ? names.map((name) => ({ name, ...stat(path.join(p, name)) })) : names;
    },
    mkdirSync(p, o) {
      if (!o?.recursive) return need(-os.mkdir(p), 'mkdir', p);
      let at = p.startsWith('/') ? '/' : '';
      for (const x of p.split('/').filter(Boolean)) has((at = path.join(at, x))) || need(-os.mkdir(at), 'mkdir', at);
    },
    unlinkSync: (p) => need(-os.remove(p), 'unlink', p),
    renameSync: (a, b) => need(-os.rename(a, b), 'rename', a),
    copyFileSync: (a, b) => fs.writeFileSync(b, fs.readFileSync(a)),
    rmSync(p, o) {
      if (!has(p)) {
        if (o?.force) return;
        throw fail('ENOENT', 'rm', p);
      }
      if (stat(p).isDirectory() && o?.recursive) for (const x of fs.readdirSync(p)) fs.rmSync(path.join(p, x), o);
      fs.unlinkSync(p);
    },
  };
  fs.promises = Object.fromEntries(['readFile', 'writeFile', 'appendFile', 'stat', 'readdir', 'mkdir', 'unlink', 'rename', 'copyFile', 'rm', 'access'].map((k) => [k, async (...a) => fs[k + 'Sync'](...a)]));
  const path = {
    sep: '/',
    delimiter: ':',
    normalize(p) {
      const out = [], abs = p.startsWith('/');
      for (const x of p.split('/')) if (x === '..') out.length && out.at(-1) !== '..' ? out.pop() : abs || out.push(x); else if (x && x !== '.') out.push(x);
      return (abs ? '/' : '') + out.join('/') || (abs ? '/' : '.');
    },
    join: (...a) => path.normalize(a.filter(Boolean).join('/') || '.'),
    resolve: (...a) => path.normalize('/' + a.reduce((p, x) => (x.startsWith('/') ? x : p + '/' + x), '')),
    isAbsolute: (p) => p.startsWith('/'),
    dirname: (p) => { const d = p.replace(/\/+$/, '').replace(/[^/]*$/, ''); return d === '' ? '.' : d === '/' ? '/' : d.replace(/\/+$/, ''); },
    basename: (p, ext) => { const b = p.replace(/\/+$/, '').replace(/^.*\//, ''); return ext && b !== ext && b.endsWith(ext) ? b.slice(0, -ext.length) : b; },
    extname: (p) => { const b = path.basename(p), i = b.lastIndexOf('.'); return i > 0 ? b.slice(i) : ''; },
    relative: (a, b) => { const x = path.resolve(a).split('/').filter(Boolean), y = path.resolve(b).split('/').filter(Boolean); while (x.length && x[0] === y[0]) x.shift(), y.shift(); return [...x.map(() => '..'), ...y].join('/'); },
  };
  path.posix = path;

  /* process and modules */
  const started = Date.now(), ending = [];
  const env = std.getenviron();
  const leave = (code) => { for (const f of ending.splice(0)) f(code); std.exit(code); };
  const process = {
    env,
    argv: ['node', '/' + String(g.scriptArgs?.[0] || 'main.js').replace(/^\//, '')],
    platform: 'wasi', arch: 'wasm32', pid: 1, version: 'v22.0.0', versions: { node: '22.0.0' }, exitCode: undefined,
    cwd: () => '/',
    exit: (code = process.exitCode || 0) => leave(code),
    on: (what, f) => (what === 'exit' && ending.push(f), process),
    nextTick: (f, ...a) => Promise.resolve().then(() => f(...a)),
    uptime: () => (Date.now() - started) / 1000,
    hrtime: Object.assign((from) => { const t = Date.now() - started, s = Math.floor(t / 1000), n = (t % 1000) * 1e6; return from ? [s - from[0] - (n < from[1] ? 1 : 0), (n - from[1] + 1e9) % 1e9] : [s, n]; }, { bigint: () => BigInt(Date.now() - started) * 1000000n }),
    memoryUsage: () => ({ rss: 0, heapTotal: 0, heapUsed: 0 }),
    stdout: { write: (s) => (typeof s === 'string' ? put(std.out, s) : (std.out.write(s.buffer, s.byteOffset, s.byteLength), std.out.flush()), true), isTTY: false },
    stderr: { write: (s) => (put(std.err, String(s)), true), isTTY: false },
    // The whole input is there at once; listeners get it in one piece.
    stdin: {
      isTTY: false,
      setEncoding: () => process.stdin,
      resume: () => process.stdin,
      on(what, f) {
        if (what === 'data') Promise.resolve().then(() => { const b = fs.readFileSync(0, 'utf8'); b && f(b); });
        if (what === 'end') Promise.resolve().then(() => 0).then(() => f());
        return process.stdin;
      },
      async *[Symbol.asyncIterator]() { const b = fs.readFileSync(0, 'utf8'); if (b) yield b; },
    },
  };
  g.process = process;
  g.global = g;
  g.setImmediate ||= (f, ...a) => g.setTimeout(() => f(...a), 0);
  if (os?.setTimeout && !g.setTimeout) (g.setTimeout = os.setTimeout), (g.clearTimeout = os.clearTimeout);
  const util = { inspect: (v) => inspect(v, 1), format, promisify: (f) => (...a) => new Promise((ok, no) => f(...a, (e, v) => (e ? no(e) : ok(v)))) };
  const readline = {
    createInterface: ({ input } = {}) => {
      const lines = () => { const t = fs.readFileSync(0, 'utf8'); return t ? t.replace(/\r?\n$/, '').split(/\r?\n/) : []; };
      const it = {
        on(what, f) {
          if (what === 'line') Promise.resolve().then(() => lines().forEach((l) => f(l)));
          if (what === 'close') Promise.resolve().then(() => 0).then(() => f());
          return it;
        },
        close() {},
        async *[Symbol.asyncIterator]() { yield* lines(); },
      };
      return it;
    },
  };
  const assert = Object.assign((ok, m) => { if (!ok) throw Error(m || 'The expression evaluated to a falsy value'); }, { equal: (a, b, m) => assert(a == b, m || `${inspect(a, 1)} == ${inspect(b, 1)}`), strictEqual: (a, b, m) => assert(Object.is(a, b), m || `${inspect(a, 1)} !== ${inspect(b, 1)}`), deepStrictEqual: (a, b, m) => assert(inspect(a, 1) === inspect(b, 1), m || 'Expected values to be strictly deep-equal') });
  assert.ok = assert;
  const known = { fs, path, util, process, assert, readline, buffer: { Buffer: g.Buffer }, os: { EOL: '\n', cpus: () => [{}], tmpdir: () => '/', homedir: () => '/', platform: () => 'wasi', hostname: () => 'wasm' }, 'fs/promises': fs.promises, perf_hooks: { performance: g.performance || { now: () => Date.now() - started } } };
  const loaded = {};
  const requireFrom = (dir) => {
    const find = (name) => {
      const at = path.resolve(dir, name);
      for (const x of [at, at + '.js', at + '.cjs', at + '.json', at + '/index.js']) if (has(x) && stat(x).isFile()) return x;
      throw Object.assign(Error(`Cannot find module '${name}'`), { code: 'MODULE_NOT_FOUND' });
    };
    return Object.assign((name) => {
      name = name.replace(/^node:/, '');
      if (known[name]) return known[name];
      if (!/^\.{0,2}\//.test(name)) throw Object.assign(Error(`Cannot find module '${name}': in WebAssembly there are the files of the program and fs, path, os, util, assert, readline, buffer, process`), { code: 'MODULE_NOT_FOUND' });
      const at = find(name);
      if (loaded[at]) return loaded[at].exports;
      const code = fs.readFileSync(at, 'utf8'), module = (loaded[at] = { exports: {}, filename: at });
      if (at.endsWith('.json')) return (module.exports = JSON.parse(code));
      try {
        std.evalScript(`(function (exports, require, module, __filename, __dirname) {${code}\n})`).call(module.exports, module.exports, requireFrom(path.dirname(at)), module, at, path.dirname(at));
      } catch (e) {
        delete loaded[at];
        throw e;
      }
      return module.exports;
    }, { resolve: find });
  };
  g.require = requireFrom(path.dirname(process.argv[1]));
  g.module = { exports: {} };
  g.exports = g.module.exports;
  g.__filename = process.argv[1];
  g.__dirname = path.dirname(process.argv[1]);
})();
