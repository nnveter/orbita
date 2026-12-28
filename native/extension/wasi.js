// WASI preview 1 for programs that read stdin and write stdout, as the native
// agent runs them: no network, and no files but those given, only to read.
const EACCES = 2,
  EBADF = 8,
  EINVAL = 28,
  ENOENT = 44,
  ENOSYS = 52,
  ESPIPE = 70;
const maxOutput = 64 << 10; // as in queue.go

class Exit extends Error {
  constructor(code) {
    super(`программа завершилась с кодом ${code}`);
    this.code = code;
  }
}

function sleep(ms) {
  try {
    // Workers may block; the memory gives a buffer to wait on.
    const { buffer } = new WebAssembly.Memory({ initial: 1, maximum: 1, shared: true });
    Atomics.wait(new Int32Array(buffer), 0, 0, ms);
  } catch {
    for (const end = performance.now() + ms; performance.now() < end; );
  }
}

export async function runWasi(module, stdin, write, { args = ['task'], env = [], files } = {}) {
  const argv = args.map((a) => new TextEncoder().encode(a + '\0'));
  // Open files by descriptor; 3 is the folder with all of them.
  const open = new Map(files ? [[3, { dir: true }]] : []);
  const fileAt = (ptr, len) => {
    const path = new TextDecoder().decode(area(ptr, len)).split('/').filter((x) => x && x !== '.').join('/');
    return path === '' ? { dir: true } : Object.hasOwn(files, path) ? { data: files[path], at: 0 } : null;
  };
  const sizes = (list, count, size) => (put32(count, list.length), put32(size, list.reduce((n, b) => n + b.length, 0)), 0);
  const lay = (list, ptrs, buf) => {
    let at = buf >>> 0;
    list.forEach((b, i) => (put32((ptrs >>> 0) + 4 * i, at), area(at, b.length).set(b), (at += b.length)));
    return 0;
  };
  const stat = (ptr, f) => (area(ptr, 64).fill(0), view().setUint8((ptr >>> 0) + 16, f.dir ? 3 : 4), put64((ptr >>> 0) + 24, 1n), put64((ptr >>> 0) + 32, BigInt(f.data?.length || 0)), 0);
  let memory,
    read = 0,
    written = 0;
  const view = () => new DataView(memory.buffer);
  const area = (ptr, len) => new Uint8Array(memory.buffer, ptr >>> 0, len >>> 0);
  const vectors = (ptr, n) => Array.from({ length: n }, (_, i) => area(view().getUint32((ptr >>> 0) + 8 * i, true), view().getUint32((ptr >>> 0) + 8 * i + 4, true)));
  const put32 = (ptr, v) => view().setUint32(ptr >>> 0, v, true);
  const put64 = (ptr, v) => view().setBigUint64(ptr >>> 0, v, true);
  const now = (id) => (id === 0 ? BigInt(Date.now()) * 1_000_000n : BigInt(Math.round(performance.now() * 1e6)));
  const print = (chunk) => {
    const left = maxOutput - written;
    if (left >= 0 && chunk.length > left) {
      write(chunk.slice(0, left));
      write(new TextEncoder().encode('\n[output truncated]'));
      written = maxOutput + 1;
    } else if (left > 0 && chunk.length) {
      write(chunk.slice());
      written += chunk.length;
    }
  };
  const wasi = {
    args_sizes_get: (count, size) => sizes(argv, count, size),
    args_get: (ptrs, buf) => lay(argv, ptrs, buf),
    environ_sizes_get: (count, size) => sizes(env, count, size),
    environ_get: (ptrs, buf) => lay(env, ptrs, buf),
    clock_res_get: (_, ptr) => (put64(ptr, 1000n), 0),
    clock_time_get: (id, _, ptr) => (id < 0 || id > 3 ? EINVAL : (put64(ptr, now(id)), 0)),
    random_get: (ptr, len) => {
      const a = area(ptr, len);
      for (let i = 0; i < a.length; i += 65536) crypto.getRandomValues(a.subarray(i, i + 65536));
      return 0;
    },
    sched_yield: () => 0,
    proc_exit: (code) => {
      throw new Exit(code >>> 0);
    },
    fd_read: (fd, iovs, n, out) => {
      const f = open.get(fd);
      if (fd !== 0 && !f?.data) return EBADF;
      let total = 0;
      for (const a of vectors(iovs, n)) {
        const part = f ? f.data.subarray(f.at, f.at + a.length) : stdin.subarray(read, read + a.length);
        a.set(part);
        f ? (f.at += part.length) : (read += part.length);
        total += part.length;
      }
      put32(out, total);
      return 0;
    },
    fd_write: (fd, iovs, n, out) => {
      if (fd !== 1 && fd !== 2) return EBADF;
      let total = 0;
      for (const a of vectors(iovs, n)) {
        print(a);
        total += a.length;
      }
      put32(out, total);
      return 0;
    },
    fd_close: (fd) => (open.delete(fd) || (fd >= 0 && fd <= 2) ? 0 : EBADF),
    fd_seek: (fd, by, whence, out) => {
      const f = open.get(fd);
      if (!f?.data) return fd >= 0 && fd <= 2 ? ESPIPE : EBADF;
      const at = Number(by) + [0, f.at, f.data.length][whence];
      if (!(at >= 0)) return EINVAL;
      put64(out, BigInt((f.at = at)));
      return 0;
    },
    fd_tell: (fd, out) => (open.get(fd)?.data ? (put64(out, BigInt(open.get(fd).at)), 0) : fd >= 0 && fd <= 2 ? ESPIPE : EBADF),
    path_open: (fd, _, path, len, how, rights, inherit, flags, out) => {
      if (!open.get(fd)?.dir) return EBADF;
      const f = fileAt(path, len);
      if (!f) return how & 1 ? EACCES : ENOENT;
      if (how & 8) return EACCES;
      const id = Math.max(3, ...open.keys()) + 1;
      open.set(id, f);
      put32(out, id);
      return 0;
    },
    path_filestat_get: (fd, _, path, len, out) => {
      if (!open.get(fd)?.dir) return EBADF;
      const f = fileAt(path, len);
      return f ? stat(out, f) : ENOENT;
    },
    fd_fdstat_get: (fd, ptr) => {
      if (open.has(fd)) {
        area(ptr, 24).fill(0);
        view().setUint8(ptr >>> 0, open.get(fd).dir ? 3 : 4);
        put64((ptr >>> 0) + 8, 0x1fffffffn);
        put64((ptr >>> 0) + 16, 0x1fffffffn);
        return 0;
      }
      if (fd < 0 || fd > 2) return EBADF;
      area(ptr, 24).fill(0);
      put64(ptr + 8, fd ? 64n : 2n); // the right to write or to read
      return 0;
    },
    fd_fdstat_set_flags: (fd) => ((fd >= 0 && fd <= 2) || open.has(fd) ? 0 : EBADF),
    fd_filestat_get: (fd, ptr) => (open.has(fd) ? stat(ptr, open.get(fd)) : fd < 0 || fd > 2 ? EBADF : (area(ptr, 64).fill(0), 0)),
    fd_prestat_get: (fd, ptr) => (fd === 3 && files ? (area(ptr, 8).fill(0), put32((ptr >>> 0) + 4, 1), 0) : EBADF),
    fd_prestat_dir_name: (fd, ptr) => (fd === 3 && files ? (area(ptr, 1).set([47]), 0) : EBADF),
    // Sleeping is a wait for a clock; stdin and stdout are always ready.
    poll_oneoff: (subs, events, n, out) => {
      if (!n) return EINVAL;
      const v = view();
      const list = Array.from({ length: n }, (_, i) => {
        const at = (subs >>> 0) + 48 * i;
        const s = { user: v.getBigUint64(at, true), type: v.getUint8(at + 8), left: 0 };
        if (s.type === 0) {
          const t = v.getBigUint64(at + 24, true);
          s.left = Number(v.getUint16(at + 40, true) & 1 ? t - now(v.getUint32(at + 16, true)) : t) / 1e6;
        }
        return s;
      });
      const first = Math.max(0, Math.min(...list.map((s) => s.left)));
      if (first) sleep(first);
      let at = events >>> 0,
        ready = 0;
      for (const s of list) {
        if (s.left > first) continue;
        area(at, 32).fill(0);
        put64(at, s.user);
        v.setUint8(at + 10, s.type);
        at += 32;
        ready++;
      }
      put32(out, ready);
      return 0;
    },
  };
  const imports = {};
  for (const { module: from, name, kind } of WebAssembly.Module.imports(module))
    if (from === 'wasi_snapshot_preview1' && kind === 'function') (imports[from] ||= {})[name] = wasi[name] || (() => ENOSYS);
  const { exports } = await WebAssembly.instantiate(module, imports);
  memory = exports.memory;
  if (!memory || !exports._start) throw new Error('модуль не является программой WASI: нет memory или _start');
  try {
    exports._start();
  } catch (e) {
    if (!(e instanceof Exit) || e.code) throw e;
  }
}

// limitMemory writes the memory limit of the task into the module: the
// program gets an error when it asks for more, as it does natively.
export function limitMemory(module, pages) {
  let at = 8;
  const leb = () => {
    let v = 0;
    for (let shift = 0; ; shift += 7) {
      const b = module[at++];
      if (b === undefined || shift > 35) throw new Error('повреждённый модуль WebAssembly');
      v += (b & 127) * 2 ** shift;
      if (b < 128) return v;
    }
  };
  const enc = (v) => {
    const out = [];
    do {
      out.push((v % 128) | (v > 127 ? 128 : 0));
      v = Math.floor(v / 128);
    } while (v);
    return out;
  };
  while (at < module.length) {
    const start = at;
    const id = module[at++];
    const size = leb();
    const end = at + size;
    if (id === 5 && leb() === 1) {
      const flags = leb();
      const min = leb();
      const max = flags & 1 ? leb() : Infinity;
      if (flags & 4) throw new Error('модули с 64-битной памятью не поддерживаются');
      if (min > pages) throw new Error(`программе нужно ${Math.ceil(min / 16)} МиБ памяти, задаче отведено ${pages / 16}`);
      const body = [1, flags | 1, ...enc(min), ...enc(Math.min(max, pages))];
      const head = [5, ...enc(body.length), ...body];
      const out = new Uint8Array(start + head.length + module.length - end);
      out.set(module.subarray(0, start));
      out.set(head, start);
      out.set(module.subarray(end), start + head.length);
      return out;
    }
    at = end;
  }
  return module;
}
