/* Orbita UI SDK v1. Main puts it into every page of a plugin as window.orbita.
   The page has no origin, network or storage of its own: it asks the panel
   through a channel that belongs to this very frame. Types: orbita-ui.d.ts. */
(() => {
  'use strict';
  // Policies of browsers do not bound direct connections; pages have none.
  for (const name of ['RTCPeerConnection', 'webkitRTCPeerConnection', 'RTCDataChannel', 'WebTransport'])
    Object.defineProperty(window, name, { value: undefined, writable: false, configurable: false });
  if (window.orbita || window.parent === window) return;
  const waiting = new Map(),
    watchers = new Map(),
    listeners = new Map();
  let port = null,
    last = 0,
    context = null,
    started;
  const ready = new Promise((ok) => (started = ok));
  class OrbitaError extends Error {
    constructor(e) {
      super(e?.message || 'Ошибка');
      this.name = 'OrbitaError';
      this.code = e?.code || 'error';
      this.fields = e?.fields || [];
    }
  }
  const emit = (name, value) => {
    for (const f of listeners.get(name) || []) {
      try {
        f(value);
      } catch (e) {
        console.error(e);
      }
    }
  };
  const dress = (look) => {
    if (!look) return;
    const root = document.documentElement;
    root.dataset.theme = look.theme;
    root.style.colorScheme = look.theme;
    if (!root.lang) root.lang = look.locale;
    for (const [k, v] of Object.entries(look.colors || {})) root.style.setProperty('--orbita-' + k, v);
  };
  const hear = ({ data }) => {
    if (!data || typeof data !== 'object') return;
    if (data.type === 'reply') {
      const w = waiting.get(data.id);
      if (!w) return;
      waiting.delete(data.id);
      data.error ? w.no(new OrbitaError(data.error)) : w.ok(data.result);
    } else if (data.type === 'start') {
      context = Object.freeze(data.context);
      dress(context.look);
      started(context);
    } else if (data.type === 'look') {
      context = Object.freeze({ ...context, look: data.look });
      dress(data.look);
      emit('look', data.look);
    } else if (data.type === 'run') watchers.get(data.watch)?.(data.run);
    else if (data.type === 'close') emit('close');
  };
  addEventListener('message', (e) => {
    // Only the panel, only once: the port is the channel from then on.
    if (port || e.source !== window.parent || e.data?.orbita !== 'connect' || !e.ports[0]) return;
    port = e.ports[0];
    port.onmessage = hear;
  });
  window.parent.postMessage({ orbita: 'hello', api: 1 }, '*');

  async function call(method, params = {}) {
    await ready;
    return new Promise((ok, no) => {
      const id = ++last;
      waiting.set(id, { ok, no });
      port.postMessage({ type: 'call', id, method, params });
    });
  }
  const bytes = (text) => Uint8Array.from(atob(text), (c) => c.charCodeAt(0));
  const base64 = (data) => {
    const b = new Uint8Array(data);
    let s = '';
    for (let i = 0; i < b.length; i += 32768) s += String.fromCharCode(...b.subarray(i, i + 32768));
    return btoa(s);
  };
  /* autoHeight tells the panel the height of the page whenever it changes:
     one message at a time, and the last height always gets there. */
  let follow = null;
  function autoHeight() {
    if (follow) return follow.stop;
    const root = document.documentElement,
      style = document.createElement('style');
    let sent = 0,
      busy = false;
    const height = () => Math.ceil(root.getBoundingClientRect().height);
    const tell = async () => {
      if (busy || !follow) return;
      busy = true;
      while (follow && height() !== sent) {
        const next = height();
        // Past the tallest frame the page scrolls by itself.
        root.style.overflowY = next > 20000 ? '' : 'hidden';
        let rest = 60;
        try {
          await call('ui.resize', { height: next });
          sent = next;
        } catch {
          rest = 1000; // too many calls: it goes with the next turn
        }
        await new Promise((ok) => setTimeout(ok, rest));
      }
      busy = false;
    };
    // A page as tall as its frame would never let the frame shrink.
    style.textContent = 'html, body { height: auto !important; min-height: 0 !important; }';
    document.head.append(style);
    const watch = new ResizeObserver(tell);
    follow = {
      stop() {
        if (!follow) return;
        follow = null;
        watch.disconnect();
        style.remove();
        root.style.overflowY = '';
      },
    };
    watch.observe(root);
    return follow.stop;
  }
  const over = (r) => !['pending', 'running'].includes(r.state);

  const runs = {
    get: (id) => call('runs.get', { id }),
    /* list continues after the last run of an earlier answer. */
    list: ({ before = null, limit = 50 } = {}) => call('runs.list', { before: before && { id: before.id, created: before.created }, limit }),
    log: (id) => call('runs.log', { id }),
    cancel: (id) => call('runs.cancel', { id }),
    /* watch calls back with every change of a run and returns how to stop. */
    watch(id, f) {
      const watch = 'w' + ++last;
      let on = true;
      watchers.set(watch, (r) => {
        if (!on) return;
        if (over(r)) stop();
        f(r);
      });
      const stop = () => {
        if (!on) return;
        on = false;
        watchers.delete(watch);
        call('runs.unwatch', { watch }).catch(() => {});
      };
      call('runs.watch', { id, watch }).catch((e) => {
        stop();
        f({ id, state: 'failed', error: e.message });
      });
      return stop;
    },
    /* wait resolves with a run that is done and fails with one that is not. */
    wait: (id, f) =>
      new Promise((ok, no) =>
        runs.watch(id, (r) => {
          f?.(r);
          if (r.state === 'done') ok(r);
          else if (over(r)) no(new OrbitaError({ code: r.state, message: r.error || 'Запуск отменён' }));
        }),
      ),
  };
  window.orbita = Object.freeze({
    version: 1,
    ready,
    get context() {
      return context;
    },
    on(name, f) {
      if (!listeners.has(name)) listeners.set(name, new Set());
      listeners.get(name).add(f);
      return () => listeners.get(name).delete(f);
    },
    files: Object.freeze({
      pick: (options = {}) => call('files.pick', options),
      upload: (options = {}) => call('files.upload', options),
      info: (ids) => call('files.info', { ids: [].concat(ids) }),
      granted: () => call('files.granted'),
      forget: (ids) => call('files.forget', { ids: [].concat(ids) }),
      list: (folder) => call('files.list', { id: folder }),
      read: async (id, offset = 0, length = 0) => {
        const r = await call('files.read', { id, offset, length });
        return { bytes: bytes(r.data), offset: r.offset, size: r.size };
      },
      text: async (id, most = 8 << 20) => {
        const d = new TextDecoder();
        let out = '',
          at = 0,
          size = 1;
        while (at < size && at < most) {
          const r = await call('files.read', { id, offset: at });
          const b = bytes(r.data);
          if (!b.length) break;
          at += b.length;
          size = r.size;
          out += d.decode(b, { stream: at < size });
        }
        return out;
      },
      url: (id) => call('files.url', { id }),
      save: (name, data) => call('files.save', typeof data === 'string' ? { name, text: data } : { name, data: base64(data) }),
      download: (id) => call('files.download', { id }),
    }),
    tools: Object.freeze({ run: (tool, params = {}, options = {}) => call('tools.run', { tool, params, name: options.name || '', requestId: options.requestId || crypto.getRandomValues(new Uint32Array(4)).join('-') }),
      /* runMany asks the person once and starts up to 100 runs. What cannot
         start comes back as { error } in its place. */
      runMany: async (items) => (await call('tools.runMany', { items: items.map((x) => ({ tool: x.tool, params: x.params || {}, name: x.name || '', requestId: x.requestId || crypto.getRandomValues(new Uint32Array(4)).join('-') })) })).map((x) => (x.error ? { error: new OrbitaError(x.error) } : x)),
      requirements: () => call('tools.requirements'),
    }),
    runs: Object.freeze(runs),
    store: Object.freeze({
      get: (key) => call('store.get', { key }),
      set: (key, value) => call('store.set', { key, value }),
      remove: (key) => call('store.remove', { key }),
      keys: () => call('store.keys'),
    }),
    ui: Object.freeze({
      toast: (text) => call('ui.toast', { text }),
      confirm: (title, text = '', action = 'Продолжить') => call('ui.confirm', { title, text, action }),
      openTool: (tool, params = {}) => call('ui.openTool', { tool, params }),
      openDialog: (page, data = null) => call('ui.openDialog', { page, data }),
      closeDialog: (result = null) => call('ui.closeDialog', { result }),
      openRequirements: (tool = '') => call('ui.openRequirements', { tool }),
      resize: (height) => call('ui.resize', { height }),
      autoHeight,
      scrollTo: (y = 0) => call('ui.scrollTo', { y }),
    }),
  });
})();
