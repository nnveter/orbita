'use strict';
const $ = (id) => document.getElementById(id);
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => '&#' + c.charCodeAt(0) + ';');
const states = { running: 'Выполняется', pending: 'В очереди', done: 'Готово', failed: 'Ошибка', cancelled: 'Отменена' };
const kinds = { pi: 'Расчёт π', wasm: 'WebAssembly', local: 'Профиль', program: 'Собственный код', grep: 'Поиск текста' };
const merges = { pi: 'сумма вкладов π', json: 'массив JSON', sum: 'сумма чисел', lines: 'по строкам' };
const audits = {
  submit: 'Новая задача',
  cancel: 'Отмена задачи',
  delete: 'Удаление задачи',
  repeat: 'Повтор задачи',
  priority: 'Смена приоритета',
  pause: 'Пауза устройства',
  resume: 'Возобновление устройства',
  issue: 'Выпуск ключа',
  revoke: 'Отзыв ключа',
  purge: 'Очистка истории',
  denied: 'Отказ во входе',
};
const nf = (n, d = 1) => Number(n || 0).toLocaleString('ru-RU', { maximumFractionDigits: d });
const mib = (m) => (m >= 1024 ? nf(m / 1024) + ' ГиБ' : nf(m, 0) + ' МиБ');
const gib = (m) => (m >= 1 << 20 ? nf(m / (1 << 20)) + ' ТиБ' : m >= 1024 ? nf(m / 1024, 0) + ' ГиБ' : nf(m, 0) + ' МиБ');
// Disk the scheduler can still hand out: budget minus held, never above what is free.
const diskFree = (n) => Math.max(0, Math.min((n.DiskMiB || 0) - (n.DiskHeld || 0), n.FreeDiskMiB || 0));
const plural = (n, one, few, many) => {
  const a = Math.abs(n) % 100,
    b = a % 10;
  return a > 10 && a < 20 ? many : b === 1 ? one : b > 1 && b < 5 ? few : many;
};
const count = (n, one, few, many) => nf(n, 0) + ' ' + plural(n, one, few, many);
const hue = (id) => {
  let h = 0;
  for (const c of String(id)) h = (h * 31 + c.charCodeAt(0)) >>> 0;
  // Hand-picked hues that stay legible in both themes.
  // Reds, greens and ambers are left to statuses.
  return [268, 222, 196, 300, 245, 325, 182, 285][h % 8];
};
let skew = 0;
const now = () => Date.now() + skew;
const span = (sec) => {
  sec = Math.max(0, Math.floor(sec));
  if (sec < 60) return sec + ' с';
  if (sec < 3600) return Math.floor(sec / 60) + ' мин' + (sec % 60 ? ' ' + (sec % 60) + ' с' : '');
  return Math.floor(sec / 3600) + ' ч ' + Math.floor((sec % 3600) / 60) + ' мин';
};
const ms = (v) => (v < 1000 ? v + ' мс' : v < 60000 ? nf(v / 1000) + ' с' : span(v / 1000));
const ago = (t) => {
  const s = Math.max(0, now() / 1000 - t);
  if (s < 45) return 'только что';
  if (s < 3600) return Math.round(s / 60) + ' мин назад';
  if (s < 86400) return Math.round(s / 3600) + ' ч назад';
  return new Date(t * 1000).toLocaleDateString('ru-RU', { day: 'numeric', month: 'short' });
};
const stamp = (t) => (t ? new Date(t * 1000).toLocaleString('ru-RU', { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', second: '2-digit' }) : '—');
const jobName = (j) => j.Name || kinds[j.Kind] || j.ID;
const kindIcon = (j) => (j.GPU ? 'gpu' : j.Kind === 'program' ? 'upload' : j.Kind === 'grep' ? 'search' : j.Kind || 'pi');
// Duration text. Running tasks tick every second through data-since.
function elapsed(j) {
  if (j.State === 'running' && j.Started) return `<span data-since="${j.Started}">${span(now() / 1000 - j.Started)}</span>`;
  if (j.State === 'done' || j.State === 'failed') return ms(j.DurationMS);
  return '—';
}

let key = sessionStorage.getItem('admin') || '';
let role = sessionStorage.getItem('role') || 'admin';
let data = { Nodes: [], Jobs: [], Keys: [] };
let view = 'home',
  page = 0,
  filter = '',
  seen = null,
  sheetState = null,
  stream = null,
  auditTimer = null;

/* Theme: two-state toggle that can always return to the system default. */
const meta = document.querySelector('meta[name="color-scheme"]');
const systemDark = matchMedia('(prefers-color-scheme: dark)');
const rendered = () => (meta.content === 'light dark' ? (systemDark.matches ? 'dark' : 'light') : meta.content);
function paintThemeButton() {
  const dark = rendered() === 'dark';
  $('theme').innerHTML = icon(dark ? 'sun' : 'moon');
  $('theme').title = $('theme').ariaLabel = dark ? 'Светлая тема' : 'Тёмная тема';
}
$('theme').onclick = () => {
  const target = rendered() === 'dark' ? 'light' : 'dark';
  const system = systemDark.matches ? 'dark' : 'light';
  try {
    if (target === system) localStorage.removeItem('color-scheme');
    else localStorage.setItem('color-scheme', target);
  } catch {}
  meta.content = target === system ? 'light dark' : target;
  paintThemeButton();
};
systemDark.addEventListener('change', paintThemeButton);
addEventListener('storage', (e) => {
  if (e.key === 'color-scheme') {
    meta.content = e.newValue ?? 'light dark';
    paintThemeButton();
  }
});
paintThemeButton();

/* Dialogs: light dismiss and animated exit everywhere. */
let displayTransitions;
function canTransitionDisplay() {
  if (displayTransitions !== undefined) return displayTransitions;
  if (!window.CSS?.supports?.('transition-behavior', 'allow-discrete')) return (displayTransitions = false);
  const probe = document.createElement('div');
  probe.style.cssText = 'transition: display 1s allow-discrete !important; display: block;';
  document.body.appendChild(probe);
  getComputedStyle(probe).display;
  probe.style.display = 'none';
  displayTransitions = getComputedStyle(probe).display === 'block';
  probe.remove();
  return displayTransitions;
}
async function closeLayer(el) {
  if (!el.open) return;
  if (!(window.CSS?.supports?.('overlay', 'auto') && canTransitionDisplay())) {
    el.setAttribute('data-closing', '');
    const animations = el.getAnimations({ subtree: true });
    if (animations.length)
      await Promise.race([Promise.allSettled(animations.map((a) => a.finished)), new Promise((r) => setTimeout(r, 400))]);
    if (!el.hasAttribute('data-closing')) return;
    el.removeAttribute('data-closing');
  }
  el.close();
}
for (const el of document.querySelectorAll('dialog')) {
  el.addEventListener('cancel', (e) => {
    e.preventDefault();
    closeLayer(el);
  });
  el.querySelector('.close')?.addEventListener('click', () => closeLayer(el));
  if (!('closedBy' in HTMLDialogElement.prototype))
    el.addEventListener('click', (e) => {
      if (e.target !== el) return;
      const r = el.getBoundingClientRect();
      if (r.top <= e.clientY && e.clientY <= r.bottom && r.left <= e.clientX && e.clientX <= r.right) return;
      closeLayer(el);
    });
}
$('sheet').addEventListener('close', () => {
  sheetState = null;
  $('sheetBody').replaceChildren();
  markSelected();
});
$('modal').addEventListener('close', () => $('modalBody').replaceChildren());
function show(el, title, html) {
  el.removeAttribute('data-closing');
  el.querySelector('h2').textContent = title;
  el.querySelector('.body').innerHTML = html;
  el.querySelector('.error').textContent = '';
  if (!el.open) el.showModal();
}
const sheet = (title, html, state) => {
  sheetState = state;
  show($('sheet'), title, html);
  markSelected();
};
const modal = (title, html) => show($('modal'), title, html);
function ask(title, body, action) {
  const el = $('confirm');
  $('question').textContent = title;
  $('consequence').textContent = body;
  $('yes').textContent = action;
  el.returnValue = '';
  el.showModal();
  return new Promise((ok) => el.addEventListener('close', () => ok(el.returnValue === 'yes'), { once: true }));
}
let toastTimer;
function toast(text) {
  const t = $('toast');
  t.hidden = false;
  t.textContent = text;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => (t.hidden = true), 3200);
}
function fail(err) {
  const open = [$('modal'), $('sheet')].find((d) => d.open);
  if (open) open.querySelector('.error').textContent = err.message;
  else toast(err.message);
}

/* Main API */
async function api(path, body = {}, raw = false) {
  const current = key;
  let res;
  try {
    res = await fetch('/' + path, {
      method: 'POST',
      headers: { Authorization: 'Bearer ' + current, 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(30000),
    });
  } catch {
    throw Error('Main не отвечает. Проверьте сетевое подключение.');
  }
  if (current !== key) throw Error('Сеанс завершён');
  if (res.status === 401) {
    logout();
    throw Error('Ключ не принят. Укажите значение, следующее за знаком «=».');
  }
  if (!res.ok) throw Error((await res.text()).slice(0, 300) || 'Ошибка Main');
  return raw ? res : res.json();
}
const act = (Action, props = {}) => api('action', { Action, ...props });

/* Live stream of cluster state (server-sent events over fetch). */
function setLive(on, text) {
  $('live').className = 'ghost live ' + (on ? 'on' : 'off');
  $('live').lastElementChild.textContent = text;
  $('offline').hidden = on;
  if (!on) $('offline').textContent = 'Связь с Main прервана. Отображаются последние полученные данные, выполняется повторное подключение.';
}
async function connect() {
  stream?.abort();
  const ctl = new AbortController();
  stream = ctl;
  let delay = 1000;
  while (!ctl.signal.aborted && key) {
    try {
      const res = await fetch('/events', {
        method: 'POST',
        headers: { Authorization: 'Bearer ' + key },
        signal: ctl.signal,
      });
      if (res.status === 401) {
        logout();
        $('problem').textContent = 'Ключ не принят. Укажите значение, следующее за знаком «=».';
        return;
      }
      if (!res.ok || !res.body) throw Error(res.statusText);
      const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
      let buf = '';
      for (;;) {
        // The server sends a snapshot at least every 2 seconds.
        const timer = setTimeout(() => ctl.abort('stale'), 8000);
        const { value, done } = await reader.read().finally(() => clearTimeout(timer));
        if (done) break;
        buf += value;
        let cut;
        while ((cut = buf.indexOf('\n\n')) >= 0) {
          const chunk = buf.slice(0, cut);
          buf = buf.slice(cut + 2);
          if (chunk.startsWith('data: ')) {
            apply(JSON.parse(chunk.slice(6)));
            delay = 1000;
          }
        }
      }
    } catch (e) {
      if (ctl.signal.aborted && ctl.signal.reason !== 'stale') return;
    }
    if (stream !== ctl || !key) return;
    if (ctl.signal.aborted) return connect();
    setLive(false, 'Нет связи');
    await new Promise((r) => setTimeout(r, delay));
    delay = Math.min(delay * 2, 10000);
  }
}
function apply(d) {
  const first = !seen;
  skew = d.Now - Date.now();
  data = d;
  if (first) {
    $('login').hidden = true;
    $('app').hidden = false;
    sessionStorage.setItem('admin', key);
    $('token').value = '';
    seen = new Set(d.Jobs.map((j) => j.ID));
  }
  setLive(true, 'Данные актуальны');
  if (role === 'tenant' && d.Account) {
    const access = JSON.stringify(d.Account.Quota.Access || []);
    if (access !== sessionStorage.getItem('access')) {
      sessionStorage.setItem('access', access);
      syncAccess();
      return route();
    }
  }
  render();
  for (const j of d.Jobs) seen.add(j.ID);
  refreshSheet();
}

/* Login */
$('reveal').onclick = () => {
  const hidden = $('token').type === 'password';
  $('token').type = hidden ? 'text' : 'password';
  $('reveal').innerHTML = icon(hidden ? 'hide' : 'eye');
  $('reveal').ariaLabel = hidden ? 'Скрыть ключ' : 'Показать ключ';
};
$('auth').onsubmit = async (e) => {
  e.preventDefault();
  key = $('token').value.trim().replace(/^CLUSTER_ADMIN_TOKEN=/, '');
  $('problem').textContent = '';
  $('enter').disabled = true;
  try {
    const who = await api('hosting/whoami');
    role = who.Role === 'tenant' ? 'tenant' : 'admin';
    sessionStorage.setItem('role', role);
    if (role === 'tenant') startTenant(who.Access || []);
    else connect();
  } catch (err) {
    $('problem').textContent = err.message;
    key = '';
  } finally {
    $('enter').disabled = false;
  }
};
function logout() {
  key = '';
  seen = null;
  stream?.abort();
  stopTenant();
  role = 'admin';
  document.body.classList.remove('tenant');
  sessionStorage.removeItem('admin');
  sessionStorage.removeItem('role');
  for (const d of document.querySelectorAll('dialog')) d.close();
  $('app').hidden = true;
  $('login').hidden = false;
  data = { Nodes: [], Jobs: [], Keys: [] };
}
$('logout').onclick = logout;
document.querySelectorAll('.host').forEach((n) => (n.textContent = location.host));

/* Navigation */
const titles = { home: 'Обзор', jobs: 'Задачи', hosting: 'Хостинг', storage: 'Хранилище', nodes: 'Устройства', users: 'Пользователи', log: 'Журнал', account: 'Лимиты' };
// views returns the sections the current role may open.
const views = () =>
  role === 'tenant'
    ? [...(can('compute') ? ['jobs'] : []), ...(can('hosting') ? ['hosting'] : []), ...(can('compute') ? ['storage'] : []), 'account']
    : ['home', 'jobs', 'hosting', 'storage', 'nodes', 'users', 'log'];
function route() {
  const allowed = views();
  view = location.hash.slice(1);
  if (!allowed.includes(view)) view = allowed[0];
  $('new').hidden = !(view === 'home' || view === 'jobs' || view === 'nodes' || view === 'log') || (role === 'tenant' && !can('compute'));
  $('newProject').hidden = view !== 'hosting';
  $('add').hidden = role === 'tenant' || view === 'users';
  page = 0;
  for (const a of document.querySelectorAll('.rail nav a'))
    a.hash === '#' + view ? a.setAttribute('aria-current', 'page') : a.removeAttribute('aria-current');
  for (const v of Object.keys(titles)) $('view-' + v).hidden = v !== view;
  $('page').textContent = titles[view];
  document.title = titles[view] + ' · Орбита';
  clearInterval(auditTimer);
  if (view === 'log') {
    loadAudit();
    auditTimer = setInterval(loadAudit, 10000);
  }
  render();
  scrollTo(0, 0);
}
addEventListener('hashchange', route);
function go(name) {
  if (location.hash.slice(1) === name) route();
  else location.hash = name;
}

/* Rendering */
function put(el, html) {
  if (el._html === html) return;
  const focused = el.contains(document.activeElement) ? document.activeElement.dataset.focus : null;
  el.innerHTML = html;
  el._html = html;
  if (focused) el.querySelector(`[data-focus="${CSS.escape(focused)}"]`)?.focus({ preventScroll: true });
}
const totals = () => {
  const ns = data.Nodes;
  const sum = (f) => ns.reduce((s, n) => s + f(n), 0);
  return {
    cpu: sum((n) => n.Total.CPU),
    mem: sum((n) => n.Total.MiB),
    usedCPU: sum((n) => n.UsedCPU),
    freeCPU: sum((n) => (n.Paused ? 0 : n.Free.CPU)),
  };
};
const tally = () => {
  const c = { running: 0, pending: 0, done: 0, failed: 0, cancelled: 0 };
  for (const j of data.Jobs) c[j.State]++;
  return c;
};
function lede() {
  const t = totals(),
    c = tally(),
    n = data.Nodes.length;
  if (view === 'home') {
    if (!n) return 'Для запуска задач необходимо подключить хотя бы одно устройство.';
    const failed = data.Jobs.filter((j) => j.State === 'failed' && now() / 1000 - j.Finished < 86400).length;
    const work = c.running ? `выполняется ${count(c.running, 'задача', 'задачи', 'задач')}` : 'задач в работе нет';
    return `${count(n, 'устройство', 'устройства', 'устройств')} в сети, ${work}${c.pending ? `, ${c.pending} в очереди` : ''}.${failed ? ` <b class="badText">${count(failed, 'ошибка', 'ошибки', 'ошибок')} за сутки.</b>` : ''}`;
  }
  if (view === 'nodes') {
    if (!n) return 'Подключённые устройства отсутствуют. Для запуска задач необходимо подключить хотя бы одно устройство.';
    return `${count(n, 'устройство', 'устройства', 'устройств')} в сети: <b>${nf(t.cpu, 0)} CPU</b> и <b>${mib(t.mem)}</b>. Сейчас нагрузка ${nf(t.usedCPU)} CPU, свободно для новых задач ${nf(t.freeCPU, 0)} CPU.`;
  }
  if (view === 'hosting') return hostingLede();
  if (view === 'users') return usersLede();
  if (view === 'storage') return storageLede();
  if (view === 'account') return accountLede();
  if (view === 'jobs') {
    const base = `${count(data.Jobs.length, 'задача', 'задачи', 'задач')} в истории, ${c.running} выполняется, ${c.pending} в очереди.`;
    if (role !== 'tenant' || !data.Account) return base;
    const q = data.Account.Quota,
      u = data.Account.Usage;
    return `${base} Пул: ${u.PoolCPU} из ${lim(q.CPU)} CPU, ${mib(u.PoolMiB)} из ${lim(q.MiB, mib)}; CPU-часов за 24 часа ${nf(u.ComputeHours)} из ${lim(q.CPUHours)}.`;
  }
  return 'Действия администратора и отклонённые попытки входа в обратном хронологическом порядке.';
}
function render() {
  if (!seen) return;
  if (role === 'tenant') {
    const c = tally();
    $('navJobs').textContent = c.running + c.pending || '';
    $('lede').innerHTML = lede();
    if (view === 'jobs') renderJobs(c);
    if (view === 'hosting') renderHosting();
    if (view === 'storage') renderStorage();
    if (view === 'account') renderAccount();
    markSelected();
    return;
  }
  const c = tally();
  $('navJobs').textContent = c.running + c.pending || '';
  $('navNodes').textContent = data.Nodes.length || '';
  $('lede').innerHTML = lede();
  if (view === 'home') renderHome(c);
  if (view === 'jobs') renderJobs(c);
  if (view === 'nodes') renderNodes();
  if (view === 'hosting') renderHosting();
  if (view === 'users') renderUsers();
  if (view === 'storage') renderStorage();
  $('navUsers').textContent = data.Hosting?.Tenants?.length || '';
  markSelected();
}
const rank = (j) => ({ running: 0, pending: 1 })[j.State] ?? 2;
const ownerName = (id) => data.Hosting?.Tenants?.find((t) => t.ID === id)?.Name || 'пользователь';
// machineText names a device's physical computer and the agents sharing it.
function machineText(n) {
  const label = n.Machine?.startsWith('label:') ? n.Machine.slice(6) : '';
  const peers = data.Nodes.filter((x) => x.Name !== n.Name && x.Machine && x.Machine === n.Machine).map((x) => x.Name);
  if (label) return label + (peers.length ? ` (вместе с ${peers.join(', ')})` : '');
  if (peers.length) return 'общий с ' + peers.join(', ');
  return n.Machine?.startsWith('hwid:') ? 'отдельный, определён по оборудованию' : 'не определён';
}
function chips(c, home) {
  const list = home ? ['running', 'pending', 'failed', 'done'] : ['', 'running', 'pending', 'done', 'failed', 'cancelled'];
  return list
    .map((s) => {
      const n = s ? c[s] : data.Jobs.length;
      if (home && !n && s !== 'running' && s !== 'pending') return '';
      return `<button data-status="${s}" data-focus="st-${s}" aria-pressed="${!home && filter === s}"><span>${s ? states[s] : 'Все'}</span><b>${n}</b></button>`;
    })
    .join('');
}

function track(total, parts, used, unit, ticks) {
  let x = 0;
  const segs = parts
    .map((p) => {
      const w = total ? Math.min(100 - x, (p.v / total) * 100) : 0;
      const html = `<span class="seg${p.gpu ? ' gpu' : ''}" ${p.svc ? 'data-svc' : 'data-open'}="${p.id}" style="left:${x}%;width:${w}%;--h:${hue(p.id)}" title="${esc(p.name)}: ${p.label}"></span>`;
      x += w;
      return html;
    })
    .join('');
  const tick = ticks && total > 1 && total <= 96;
  return `<div class="track${tick ? ' ticks' : ''}${unit === 'mem' ? ' thin' : ''}" style="--n:${total}">${segs}${used != null ? `<span class="use" style="width:${Math.min(100, total ? (used / total) * 100 : 0)}%"></span>` : ''}</div>`;
}
const nodeState = (n) => (n.Paused ? 'paused' : n.Running ? 'busy' : 'idle');
const nodeLabel = (n) =>
  n.Paused ? 'Пауза' : n.Running ? count(n.Tasks?.length || 0, 'задача', 'задачи', 'задач') : 'Свободно';
const osName = (os) => ({ windows: 'Windows', linux: 'Linux', darwin: 'macOS' })[os] || os;
function meters(n) {
  const tasks = n.Tasks || [];
  const cpu = tasks.map((t) => ({ id: t.ID, svc: t.Service, name: (t.Service ? 'Сервис ' : '') + (t.Name || 'Задача'), v: t.CPU, gpu: t.GPU, label: t.CPU + ' CPU' }));
  const mem = tasks.map((t) => ({ id: t.ID, svc: t.Service, name: (t.Service ? 'Сервис ' : '') + (t.Name || 'Задача'), v: t.MiB, label: mib(t.MiB) }));
  return `<div class="meters">${track(n.Total.CPU, cpu, n.UsedCPU, 'cpu', true)}${track(n.Total.MiB, mem, null, 'mem')}</div>`;
}
function lanes(ns) {
  if (!ns.length)
    return `<div class="empty"><p>Подключённые устройства отсутствуют.</p><p><button class="link" data-pair>Подключить устройство</button></p></div>`;
  return ns
    .map(
      (n) => `<div class="lane" data-node="${esc(n.Name)}" role="button" tabindex="0" data-focus="lane-${esc(n.Name)}" aria-label="${esc(n.Name)}">
  <div class="who" title="${esc(n.Name)}"><b><i class="dot ${nodeState(n)}"></i><span>${esc(n.Name)}</span></b><small>${esc(osName(n.OS))}, ${nodeLabel(n).toLowerCase()}</small></div>
  ${meters(n)}
  <div class="nums"><b>${nf(n.UsedCPU)} / ${n.Total.CPU} CPU</b><span>${mib(n.UsedMiB)} / ${mib(n.Total.MiB)}</span>${n.DiskMiB ? `<span title="Свободно для задач на диске">диск ${gib(diskFree(n))}</span>` : ''}</div>
</div>`,
    )
    .join('');
}

/* Overview */
const historyLen = 240;
let hover = null;
const series = {
  cpu: { pick: (h) => h.UsedCPU, max: (h) => h.CPU, fmt: (v) => nf(v) + ' CPU' },
  mem: { pick: (h) => h.UsedMiB, max: (h) => h.MiB, fmt: (v) => mib(v) },
  run: { pick: (h) => h.Running, max: () => 1, fmt: (v) => count(v, 'запуск', 'запуска', 'запусков') + ' в работе' },
};
function spark(points, max, key) {
  const W = 240,
    H = 44;
  if (points.length < 2)
    return `<svg class="spark" viewBox="0 0 ${W} ${H}" preserveAspectRatio="none" aria-hidden="true"><line class="base" x1="0" y1="${H - 1}" x2="${W}" y2="${H - 1}" vector-effect="non-scaling-stroke"/></svg>`;
  const top = Math.max(max, ...points.map((p) => p.v), 1e-9);
  const step = W / (historyLen - 1);
  const off = (historyLen - points.length) * step;
  const xy = points.map((p, i) => [off + i * step, H - 2 - (p.v / top) * (H - 6)]);
  const line = xy.map(([x, y], i) => (i ? 'L' : 'M') + x.toFixed(1) + ' ' + y.toFixed(1)).join('');
  const [lx, ly] = xy.at(-1);
  return `<svg class="spark" viewBox="0 0 ${W} ${H}" preserveAspectRatio="none" data-spark="${key}" role="img" aria-label="График за последние 20 минут"><line class="base" x1="0" y1="${H - 1}" x2="${W}" y2="${H - 1}" vector-effect="non-scaling-stroke"/><path class="area" d="${line}L${lx.toFixed(1)} ${H}L${off.toFixed(1)} ${H}Z"/><path class="line" d="${line}" vector-effect="non-scaling-stroke"/><line class="now" x1="${lx.toFixed(1)}" x2="${lx.toFixed(1)}" y1="${ly.toFixed(1)}" y2="${ly.toFixed(1)}" vector-effect="non-scaling-stroke"/></svg>`;
}
function kpis(c) {
  const t = totals(),
    h = data.History || [];
  const pct = t.cpu ? Math.round((100 * t.usedCPU) / t.cpu) : 0;
  const memUsed = data.Nodes.reduce((s, n) => s + n.UsedMiB, 0);
  const hour = data.Jobs.filter((j) => j.Finished && now() / 1000 - j.Finished < 3600);
  const done = hour.filter((j) => j.State === 'done').length,
    failed = hour.filter((j) => j.State === 'failed').length;
  const tile = (key, label, value, unit, note, chart) =>
    `<div class="kpi" data-kpi="${key}"><span class="label">${label}</span><div class="value"><b>${value}</b>${unit ? `<span>${unit}</span>` : ''}</div><span class="note">${note}</span>${chart || ''}${chart?.startsWith('<svg') ? '<span class="axis" aria-hidden="true"><span>20 мин назад</span><span>сейчас</span></span>' : ''}</div>`;
  const pts = (k) => h.map((x) => ({ v: series[k].pick(x), t: x.T }));
  const peak = (k) => Math.max(0, ...h.map(series[k].max));
  const [mv, mu] = mib(memUsed).split(' ');
  return [
    tile('cpu', 'Нагрузка процессоров', nf(t.usedCPU), `из ${nf(t.cpu, 0)} CPU`, t.cpu ? `${pct}%, свободно для задач ${nf(t.freeCPU, 0)} CPU` : 'Нет устройств', spark(pts('cpu'), peak('cpu'), 'cpu')),
    tile('mem', 'Память агентов', mv, `${mu} из ${mib(t.mem)}`, 'Фактическое потребление на устройствах', spark(pts('mem'), peak('mem'), 'mem')),
    tile('run', 'Задачи', String(c.running), plural(c.running, 'выполняется', 'выполняются', 'выполняются'), c.pending ? `В очереди ещё ${c.pending}` : 'Очередь пуста', spark(pts('run'), 1, 'run')),
    tile(
      'hour',
      'За последний час',
      String(done),
      plural(done, 'готова', 'готовы', 'готово'),
      failed ? `<span class="badText">${count(failed, 'ошибка', 'ошибки', 'ошибок')}</span>` : 'Без ошибок',
      `<div class="ratio" role="img" aria-label="Готово ${done}, ошибок ${failed}">${done + failed ? `<i class="ok" style="flex:${done}"></i><i class="bad" style="flex:${failed}"></i>` : '<i></i>'}</div>`,
    ),
  ].join('');
}
// The probe shows the value under the pointer and survives live re-renders.
function showHover() {
  if (!hover) return;
  const el = document.querySelector(`[data-kpi="${hover.key}"]`);
  const h = data.History || [];
  if (!el || h.length < 2) return;
  const start = historyLen - h.length;
  const i = Math.max(0, Math.min(h.length - 1, Math.round(hover.f * (historyLen - 1)) - start));
  const p = h[i];
  const s = series[hover.key];
  el.querySelector('.note').textContent = new Date(p.T * 1000).toLocaleTimeString('ru-RU') + ', ' + s.fmt(s.pick(p));
  const x = ((start + i) / (historyLen - 1)) * 240;
  el.querySelector('svg').insertAdjacentHTML('beforeend', `<line class="probe" x1="${x}" x2="${x}" y1="0" y2="44" vector-effect="non-scaling-stroke"/>`);
}
$('kpis').addEventListener('pointermove', (e) => {
  const svg = e.target.closest('svg[data-spark]');
  if (!svg) return;
  const r = svg.getBoundingClientRect();
  hover = { key: svg.dataset.spark, f: (e.clientX - r.left) / r.width };
  $('kpis')._html = null;
  render();
});
$('kpis').addEventListener('pointerleave', () => {
  hover = null;
  $('kpis')._html = null;
  render();
});

function attention() {
  const items = [];
  const add = (level, title, text, attrs, action) => items.push({ level, title, text, attrs, action });
  const day = data.Jobs.filter((j) => j.State === 'failed' && now() / 1000 - j.Finished < 86400).sort((a, b) => b.Finished - a.Finished);
  for (const j of day.slice(0, 3)) add('bad', 'Ошибка: ' + jobName(j), (j.Error || '').split('\n')[0], `data-open="${j.ID}"`, 'Открыть');
  if (day.length > 3) add('bad', `Ещё ${count(day.length - 3, 'ошибка', 'ошибки', 'ошибок')} за сутки`, '', 'data-status="failed"', 'Показать');
  for (const j of data.Jobs.filter((j) => j.State === 'pending' && !j.Running)) {
    const w = why(groupNeed(j));
    if (w.blocked) add('warn', 'Не запустится: ' + jobName(j), w.text, `data-open="${j.ID}"`, 'Открыть');
  }
  const md = data.MainDisk;
  if (md?.Total && md.Free < Math.max(5120, md.Total / 20))
    add('bad', 'На Main заканчивается место', `Свободно ${gib(md.Free)} из ${gib(md.Total)}. Рекомендуется удалить устаревшие задачи и результаты, в противном случае Main не сможет принимать новые данные.`, 'data-go="jobs"', 'Задачи');
  for (const n of data.Nodes.filter((n) => n.DiskMiB && n.FreeDiskMiB < Math.max(2048, n.DiskMiB / 20)))
    add('warn', `На ${n.Name} недостаточно места на диске`, `Свободно ${gib(n.FreeDiskMiB)}. Задачи, требующие дискового пространства, на это устройство не направляются.`, `data-agent-settings="${esc(n.Name)}"`, 'Настройки');
  for (const n of data.Nodes.filter((n) => n.Paused))
    add('warn', `${n.Name} на паузе`, 'Новые задачи на это устройство не направляются.', `data-do="resume" data-name="${esc(n.Name)}"`, 'Возобновить');
  for (const n of data.Nodes.filter((n) => n.Version !== data.Version))
    add('info', `Агент ${n.Name} устарел`, `Версия ${n.Version || 'до 1.3'}, у Main ${data.Version}. Обновите агент на устройстве.`, `data-node="${esc(n.Name)}"`, 'Подробнее');
  for (const k of data.Keys.filter((k) => !data.Nodes.some((n) => n.Name === k)))
    add('info', `${k} не в сети`, 'Ключ выпущен, однако устройство в настоящее время не подключено.', 'data-go="nodes"', 'Устройства');
  if (!items.length)
    return `<div class="calm">${icon('check', 20)}<div><b>Замечаний нет</b><span>Ошибки, приостановленные устройства и заблокированные задачи отсутствуют.</span></div></div>`;
  return items
    .slice(0, 7)
    .map(
      (i) =>
        `<div class="alert ${i.level}"><i aria-hidden="true"></i><div><b>${esc(i.title)}</b>${i.text ? `<span>${esc(i.text)}</span>` : ''}</div><button ${i.attrs}>${i.action}</button></div>`,
    )
    .join('');
}
function eta(j) {
  if (!j.Plan || j.Completed < 3 || j.Completed >= j.Plan.Parts) return '';
  const spent = now() / 1000 - j.Created;
  const left = ((j.Plan.Parts - j.Completed) * spent) / j.Completed;
  return left < 60 ? 'меньше минуты' : 'около ' + span(Math.round(left / 60) * 60);
}
function feedRow(j, live) {
  const pct = j.Plan ? Math.floor((100 * j.Completed) / j.Plan.Parts) : null;
  const kind = live ? `<span class="kind tint" style="--h:${hue(j.ID)}">` : '<span class="kind">';
  const right = live
    ? `<span class="t">${elapsed(j)}</span>${eta(j) ? `<small>осталось ${eta(j)}</small>` : ''}`
    : `<span class="t">${j.State === 'done' || j.State === 'failed' ? ms(j.DurationMS) : '—'}</span><small title="${stamp(j.Finished)}">${ago(j.Finished)}</small>`;
  const progress =
    pct != null && live
      ? `<span class="progress wide" aria-hidden="true"><i style="width:${pct}%"></i></span><small>${pct}%, ${j.Completed} из ${j.Plan.Parts}${live && j.Running ? `, в работе ${j.Running}` : ''}</small>`
      : `<small>${j.Plan ? count(j.Plan.Parts, 'часть', 'части', 'частей') + ', ' : ''}${j.CPU} CPU, ${mib(j.MiB)}${j.GPU ? ', GPU' : ''}</small>`;
  return `<div class="item" data-open="${j.ID}" role="button" tabindex="0" data-focus="f-${j.ID}">
  ${kind}${icon(kindIcon(j), 16)}</span>
  <div class="what"><b>${esc(jobName(j))}${j.Priority ? ` <span class="prio ${j.Priority > 0 ? 'up' : 'low'}" title="Приоритет">${j.Priority > 0 ? '+' : '−'}${Math.abs(j.Priority)}</span>` : ''}</b><small>${live ? '' : `<span class="state ${j.State}">${states[j.State]}</span> `}${where(j)}</small></div>
  <div class="how">${progress}</div>
  <div class="when">${right}</div>
</div>`;
}
function startGuide() {
  const steps = [
    [data.Nodes.length > 0, 'Подключите устройство', 'Выпустите ключ и запустите агент на компьютере, предназначенном для вычислений.', '<button class="primary" data-pair>Подключить устройство</button>'],
    [data.Jobs.length > 0, 'Запустите тестовую задачу', 'Расчёт числа π позволяет проверить распределение задач по устройствам.', '<button data-create>Новая задача</button>'],
    [data.Jobs.some((j) => j.State === 'done'), 'Ознакомьтесь с результатом', 'Результат доступен в карточке завершённой задачи.', ''],
  ];
  return `<h2>Начало работы</h2><ol>${steps
    .map(
      ([ok, t, d, b], i) =>
        `<li class="${ok ? 'ok' : ''}"><span class="n">${ok ? icon('check', 16) : i + 1}</span><div><b>${t}</b><span>${d}</span></div>${ok ? '' : b}</li>`,
    )
    .join('')}</ol>`;
}
function renderHome(c) {
  const fresh = !data.Nodes.length || !data.Jobs.some((j) => j.State === 'done');
  $('start').hidden = !fresh;
  if (fresh) put($('start'), startGuide());
  put($('kpis'), kpis(c));
  showHover();
  put($('lanes'), lanes(data.Nodes));
  put($('attention'), attention());
  const active = data.Jobs.filter((j) => j.State === 'running').sort((a, b) => (b.Priority || 0) - (a.Priority || 0) || a.Created - b.Created);
  put(
    $('active'),
    (active.map((j) => feedRow(j, true)).join('') ||
      `<p class="quiet">В настоящее время задачи не выполняются. <button class="link" data-create>Запустить задачу</button></p>`) +
      (c.pending ? `<button class="ghost queued" data-status="pending">${count(c.pending, 'задача ждёт', 'задачи ждут', 'задач ждут')} в очереди</button>` : ''),
  );
  const done = data.Jobs.filter((j) => j.Finished && ['done', 'failed', 'cancelled'].includes(j.State))
    .sort((a, b) => b.Finished - a.Finished)
    .slice(0, 6);
  put($('recent'), done.map((j) => feedRow(j, false)).join('') || '<p class="quiet">Завершённые задачи отсутствуют.</p>');
}

function where(j) {
  if (j.Workers?.length > 1) return count(j.Workers.length, 'устройство', 'устройства', 'устройств');
  return esc(j.Worker || j.Target) || '<span class="muted">Любое</span>';
}
function stateCell(j) {
  let html = `<span class="state ${j.State}">${states[j.State]}</span>`;
  if (j.Plan) {
    const pct = (100 * j.Completed) / j.Plan.Parts;
    html += `<span class="progress" aria-hidden="true"><i style="width:${pct}%"></i></span><span class="sub">${j.Completed} из ${j.Plan.Parts}${j.Running ? `, в работе ${j.Running}` : ''}</span>`;
  } else if (j.Attempts && (j.State === 'pending' || j.State === 'running'))
    html += `<span class="sub">Попытка ${j.Attempts + 1} из ${j.Retries + 1}</span>`;
  if (j.State === 'pending' && !j.Running) {
    const w = why(groupNeed(j));
    html += `<span class="sub${w.blocked ? ' warnText' : ''}">${esc(w.short)}</span>`;
  }
  return html;
}
const prio = (p) => (p > 0 ? `<span class="prio up">+${p}</span>` : p < 0 ? `<span class="prio low">−${-p}</span>` : '<span class="muted">—</span>');
function rows(list, full) {
  if (!list.length)
    return `<tr><td colspan="7" class="empty">${
      data.Jobs.length
        ? 'Совпадений не найдено. <button class="link" data-reset>Сбросить фильтр</button>'
        : 'Задачи отсутствуют. <button class="link" data-create>Создать первую</button>'
    }</td></tr>`;
  return list
    .map((j) => {
      const running = j.State === 'running';
      const fresh = seen && !seen.has(j.ID) ? ' fresh' : '';
      return `<tr data-job="${j.ID}" class="${fresh}" tabindex="0" data-focus="job-${j.ID}">
<td><div class="task"><span class="kind${running ? ' tint' : ''}" ${running ? `style="--h:${hue(j.ID)};color:#fff"` : ''}>${icon(kindIcon(j), 16)}</span><div><b>${esc(jobName(j))}</b><small>${j.Owner && role === 'admin' ? `<span class="ownerTag">${esc(ownerName(j.Owner))}</span> ` : ''}${esc(j.Profile || kinds[j.Kind] || '')}${j.Plan ? ', ' + count(j.Plan.Parts, 'часть', 'части', 'частей') : ''}</small></div></div></td>
<td>${stateCell(j)}</td>
<td data-label="Устройство:">${where(j)}</td>
<td data-label="Ресурсы:">${j.CPU} CPU, ${mib(j.MiB)}${j.GPU ? ', GPU' : ''}${j.DiskMiB ? ', диск ' + gib(j.DiskMiB) : ''}</td>
${full ? `<td data-label="Приоритет:">${prio(j.Priority || 0)}</td><td data-label="Создана:" title="${stamp(j.Created)}">${ago(j.Created)}</td>` : ''}
<td data-label="Время:">${elapsed(j)}</td></tr>`;
    })
    .join('');
}
function renderJobs(c) {
  put($('states'), chips(c, false));
  const q = $('query').value.trim().toLowerCase();
  let list = data.Jobs.filter(
    (j) => (!filter || j.State === filter) && (!q || [j.Name, j.ID, j.Worker, j.Target, j.Profile, kinds[j.Kind], ...(j.Workers || [])].join(' ').toLowerCase().includes(q)),
  );
  const sort = $('sort').value;
  if (sort !== 'old') list.reverse();
  if (sort === 'active') list.sort((a, b) => rank(a) - rank(b));
  if (sort === 'priority') list.sort((a, b) => (b.Priority || 0) - (a.Priority || 0) || rank(a) - rank(b));
  const size = 25,
    pages = Math.max(1, Math.ceil(list.length / size));
  page = Math.min(page, pages - 1);
  put($('jobList'), rows(list.slice(page * size, page * size + size), true));
  put(
    $('pager'),
    pages > 1
      ? `<button data-page="-1" ${page ? '' : 'disabled'}>Назад</button><span>${page + 1} из ${pages}</span><button data-page="1" ${page + 1 < pages ? '' : 'disabled'}>Далее</button>`
      : '',
  );
}
function renderNodes() {
  put(
    $('nodeList'),
    data.Nodes.length
      ? data.Nodes.map(
          (n) => `<div class="device">
  <div class="who"><b><i class="dot ${nodeState(n)}"></i>${esc(n.Name)}</b><small>${esc(osName(n.OS))}, ${nodeLabel(n).toLowerCase()}</small></div>
  <div>${meters(n)}<div class="facts">
    <span>CPU <b>${nf(n.UsedCPU)} / ${n.Total.CPU}</b></span>
    <span>Память <b>${mib(n.UsedMiB)} / ${mib(n.Total.MiB)}</b></span>
    <span>Свободно <b>${n.Paused ? 0 : n.Free.CPU} CPU, ${mib(n.Paused ? 0 : n.Free.MiB)}</b></span>
    <span>Диск <b>${n.DiskMiB ? gib(diskFree(n)) + ' из ' + gib(n.DiskMiB) : 'не сообщается'}</b></span>
    <span>GPU <b>${esc(n.GPU) || 'нет'}</b>${n.GPU && !n.GPUFree ? ' занята' : ''}</span>
    <span>Профили <b>${esc((n.Profiles || []).join(', ')) || 'нет'}</b></span>
    <span>Собственный код <b>${n.Code ? 'разрешён' : 'запрещён'}</b></span>
    <span>Агент <b>${esc(n.Version || 'до 1.3')}</b>${n.Version !== data.Version ? ' <span class="warnTag">обновите</span>' : ''}</span>
    <span>Компьютер <b>${esc(machineText(n))}</b></span>
  </div></div>
  <div class="ops">
    <button data-do="${n.Paused ? 'resume' : 'pause'}" data-name="${esc(n.Name)}" data-focus="p-${esc(n.Name)}" title="${n.Paused ? 'Снова выдавать задачи этому устройству' : 'Не выдавать новые задачи, текущие доработают'}">${icon(n.Paused ? 'play' : 'pause', 16)}${n.Paused ? 'Возобновить' : 'Пауза'}</button>
    <button class="ghost" data-agent-settings="${esc(n.Name)}">Настройки</button>
    <button class="ghost" data-node="${esc(n.Name)}">Подробнее</button>
    <label class="check" title="Выполнять задачи и проекты приглашённых пользователей"><input type="checkbox" data-share="${esc(n.Name)}" ${n.Shared ? 'checked' : ''}>Для пользователей</label>
  </div>
</div>`,
        ).join('')
      : lanes([]),
  );
  put(
    $('keyList'),
    data.Keys.map((k) => {
      const online = data.Nodes.some((n) => n.Name === k);
      return `<div class="key">${icon('key')}<b>${esc(k)}</b><span>${online ? 'В сети' : 'Не в сети'}</span><button class="ghost danger" data-do="revoke" data-name="${esc(k)}">Отозвать</button></div>`;
    }).join('') || '<p class="empty">Ключи отсутствуют. Ключ выпускается при подключении устройства.</p>',
  );
}
function markSelected() {
  const id = sheetState?.type === 'job' ? sheetState.id : null;
  for (const tr of document.querySelectorAll('tr[data-job]')) tr.classList.toggle('selected', tr.dataset.job === id);
}
setInterval(() => {
  for (const el of document.querySelectorAll('[data-since]')) el.textContent = span(now() / 1000 - +el.dataset.since);
}, 1000);

async function loadAudit() {
  try {
    const list = await act('audit');
    put(
      $('auditList'),
      list
        .map(
          (e) =>
            `<tr><td title="${stamp(e.Time)}">${stamp(e.Time)}</td><td>${esc(audits[e.Action] || e.Action)}</td><td>${esc(e.Name || '')}${e.Name && e.Target ? ' ' : ''}<span class="muted">${esc(e.Target || '')}${e.Detail ? ', ' + esc(e.Detail.replace(/^(pi|wasm|local)/, (k) => kinds[k].toLowerCase())) : ''}</span></td><td class="muted">${esc(e.From || '')}</td></tr>`,
        )
        .join('') || '<tr><td colspan="4" class="empty">Записи отсутствуют.</td></tr>',
    );
  } catch (e) {
    fail(e);
  }
}

/* Task details in the side sheet, refreshed live */
// why explains a queued task. blocked means it cannot start without a change.
function why(j) {
  const r = (text, short, blocked = false) => ({ text, short, blocked });
  let c = data.Nodes.filter((n) => !j.Target || j.Target === n.Name);
  if (!c.length)
    return j.Target ? r(`Устройство ${j.Target} не в сети.`, `${j.Target} не в сети`, true) : r('Нет подключённых устройств.', 'Нет устройств', true);
  if (c.every((n) => n.Paused)) return r('Выдача задач приостановлена на всех подходящих устройствах.', 'Устройства на паузе', true);
  c = c.filter((n) => !n.Paused);
  if (j.Kind === 'local' && !c.some((n) => n.Profiles?.includes(j.Profile)))
    return r(`Ни на одном устройстве нет профиля ${j.Profile}.`, `Нет профиля ${j.Profile}`, true);
  if (j.Kind === 'local') c = c.filter((n) => n.Profiles?.includes(j.Profile));
  const code = j.Kind === 'program' || j.Kind === 'build';
  if (code && !c.some((n) => n.Code))
    return r('Ни одно подходящее устройство не допускает выполнение кода. Включите параметр «Собственный код» в настройках устройства или запустите агент с флагом -allow-code.', 'Нет устройств для кода', true);
  if (code) c = c.filter((n) => n.Code);
  if (j.Shared) {
    if (!c.some((n) => n.Shared))
      return r('Задача пользователя выполняется только на устройствах с отметкой «Для пользователей» (вкладка «Устройства»); такие устройства не подключены.', 'Нет устройств для пользователей', true);
    c = c.filter((n) => n.Shared);
  }
  const owner = j.Owner && (data.Account || data.Hosting?.Tenants?.find((t) => t.ID === j.Owner));
  if (owner) {
    const q = owner.Quota,
      u = owner.Usage,
      over = (limit, used, need) => limit !== -1 && used + need > limit;
    if (owner.Suspended) return r('Учётная запись пользователя приостановлена.', 'Пользователь приостановлен', true);
    if (q.CPUHours !== -1 && u.ComputeHours >= q.CPUHours) return r(`Исчерпан лимит процессорного времени пользователя: ${nf(u.ComputeHours)} из ${q.CPUHours} CPU-часов за 24 часа.`, 'Исчерпан лимит CPU-часов');
    if (over(q.CPU, u.PoolCPU, j.CPU) || over(q.MiB, u.PoolMiB, j.MiB) || over(q.DiskMiB, u.PoolDiskMiB, j.DiskMiB || 0))
      return r('Пул ресурсов пользователя занят другими задачами и проектами. Задача будет запущена после освобождения ресурсов в пределах лимита.', 'Ждёт лимита пользователя');
  }
  if (j.GPU && !c.some((n) => n.GPU)) return r('Нет устройства с видеокартой.', 'Нет видеокарты', true);
  if (j.GPU && !c.some((n) => n.GPUFree)) return r('Видеокарта занята другой задачей.', 'Видеокарта занята');
  if (j.DiskMiB && !c.some((n) => (n.DiskMiB || 0) >= j.DiskMiB))
    return r(`Ни одно устройство не отдаёт ${gib(j.DiskMiB)} диска. Увеличьте диск в настройках устройства или уменьшите запрос.`, `Нужно ${gib(j.DiskMiB)} диска`, true);
  if (j.DiskMiB && !c.some((n) => diskFree(n) >= j.DiskMiB)) return r('На подходящих устройствах в настоящее время недостаточно свободного места на диске.', 'Ждёт места на диске');
  if (!c.some((n) => n.Total.CPU >= j.CPU && n.Total.MiB >= j.MiB))
    return r('Требования задачи превышают ресурсы любого из устройств. Уменьшите лимиты или выберите распределённый режим.', 'Больше любого устройства', true);
  if (!c.some((n) => n.Free.CPU >= j.CPU && n.Free.MiB >= j.MiB))
    return r('Подходящие устройства заняты. Задача будет запущена после освобождения ресурсов.', 'Ждёт свободных ресурсов');
  return r('Задача будет передана при следующем обращении устройства к Main.', 'Ожидает запуска');
}
const groupNeed = (j) => (j.Plan ? { ...j, CPU: 1, MiB: j.Plan.PartMiB } : j);
const reason = (j) => why(j).text;
const jobStamp = (j) => j && [j.State, j.Completed, j.Running, j.Worker, j.Attempts, j.Priority, j.Finished].join(':');
let detailBusy = false;
async function openJob(id, keep = false) {
  const summary = data.Jobs.find((j) => j.ID === id);
  if (detailBusy && keep) return;
  detailBusy = true;
  try {
    const j = await act('detail', { ID: id });
    if (keep && sheetState?.id !== id) return;
    const s = summary || j;
    const state = s.State;
    const active = state === 'pending' || state === 'running';
    const scroll = $('sheet').scrollTop;
    let html = `<div class="sheetHead"><span class="state ${state}">${states[state]}</span><span>${where(s)}</span><span>${elapsed(s)}</span></div>`;
    if (j.Plan) {
      const items = j.Items || [];
      const pct = Math.floor((100 * j.Completed) / j.Plan.Parts);
      const per = new Map();
      for (const p of items) {
        if (!p.Worker) continue;
        const v = per.get(p.Worker) || { done: 0, running: 0 };
        if (p.State === 'done') v.done++;
        if (p.State === 'running') v.running++;
        per.set(p.Worker, v);
      }
      html += `<div class="bigProgress ${state}"><div class="line"><strong>${pct}%</strong><span class="muted">${j.Completed} из ${j.Plan.Parts} готово${j.Running ? `, в работе ${j.Running}` : ''}${active && eta(s) ? `, осталось ${eta(s)}` : ''}</span></div>
<span class="progress"><i style="width:${pct}%"></i></span>
<div class="parts" role="img" aria-label="Состояние частей">${items.map((p) => `<i class="${p.State}${p.Attempts ? ' retry' : ''}" title="Часть ${p.Index}: ${states[p.State]}${p.Worker ? ', ' + esc(p.Worker) : ''}${p.Attempts ? ', попыток ' + (p.Attempts + 1) : ''}${p.Error ? '\n' + esc(p.Error) : ''}"></i>`).join('')}</div>
<div class="byWorker">${[...per].map(([w, v]) => `<div><b>${esc(w)}</b><span>готово ${v.done}${v.running ? `, в работе ${v.running}` : ''}</span></div>`).join('')}</div></div>`;
    }
    const facts = [
      ['Тип', esc(j.Profile ? `Профиль ${j.Profile}` : kinds[j.Kind])],
      j.Kind === 'program' ? ['Код', `<code>${esc(j.File)}</code>${j.Command ? `, команда <code>${esc(j.Command)}</code>` : ''}`] : null,
      ['Ресурсы', `${j.CPU} CPU, ${mib(j.MiB)}${j.GPU ? ', GPU' : ''}${j.Plan ? `, по ${mib(j.Plan.PartMiB)} на часть` : ''}`],
      j.Plan && j.Plan.Merge ? ['Объединение', merges[j.Plan.Merge]] : null,
      ['Тайм-аут', span(j.Timeout || 300) + (j.Plan ? ' на часть' : '')],
      ['Повторы', j.Retries ? `до ${j.Retries}${j.Attempts ? `, использовано ${j.Attempts}` : ''}` : 'нет'],
      [
        'Приоритет',
        active
          ? `<span class="row" style="margin:0;align-items:center"><button class="icon" data-prio="-1" aria-label="Понизить приоритет">${icon('down', 16)}</button><b style="min-width:2ch;text-align:center">${j.Priority || 0}</b><button class="icon" data-prio="1" aria-label="Повысить приоритет">${icon('up', 16)}</button></span>`
          : String(j.Priority || 0),
      ],
      j.Kind === 'pi' ? ['Шагов', nf(j.Steps, 0)] : null,
      ['Создана', stamp(j.Created)],
      j.Finished ? ['Завершена', stamp(j.Finished)] : null,
      ['ID', `<code>${j.ID}</code>`],
    ].filter(Boolean);
    html += `<dl class="facts">${facts.map(([k, v]) => `<dt>${k}</dt><dd>${v}</dd>`).join('')}</dl>`;
    if (state === 'pending') html += `<p class="fit wait">${esc(reason(j.Plan ? { ...j, CPU: 1, MiB: j.Plan.PartMiB } : j))}</p>`;
    if (j.LastError && active) html += `<h3>Последняя ошибка, задача повторяется</h3><pre class="bad">${esc(j.LastError)}</pre>`;
    if (j.Input) html += `<h3>Входные данные</h3><pre>${esc(j.Input.slice(0, 20000))}</pre>`;
    if (j.Error) html += `<h3>Ошибка</h3><pre class="bad">${esc(j.Error)}</pre>`;
    const out = j.Output || (j.Pi ? String(j.Pi) : '');
    const streaming = active && ['local', 'wasm', 'program'].includes(j.Kind) && !j.Plan;
    const pre = $('output');
    const follow = !pre || pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 20;
    if (streaming)
      html += `<h3>Вывод программы</h3><p class="hint" style="margin:0 0 8px">${state === 'running' ? 'Обновляется в реальном времени.' : 'Появится после запуска на устройстве.'}</p><pre id="output" class="log live">${esc(out.slice(-200000)) || 'Вывод пока отсутствует'}</pre>`;
    else if (out || state === 'done')
      html += `<h3>Результат</h3><pre id="output">${esc(out.slice(0, 200000)) || 'Пустой вывод'}</pre>${out.length > 200000 ? '<p class="hint">Показана начальная часть результата. Полный результат доступен для скачивания.</p>' : ''}
<div class="row"><button data-download="${j.ID}">${icon('download', 16)}Скачать</button><button data-copy="output">${icon('copy', 16)}Скопировать</button></div>`;
    html += `<div class="actions">${active ? `<button class="danger" data-do="cancel" data-job="${j.ID}">${icon('stop', 16)}Отменить</button>` : `<button class="danger" data-do="delete" data-job="${j.ID}">${icon('trash', 16)}Удалить</button>`}<button class="primary" data-do="repeat" data-job="${j.ID}">${icon('repeat', 16)}Повторить</button></div>`;
    sheet(jobName(j), html, { type: 'job', id, stamp: jobStamp(s), priority: j.Priority || 0, live: streaming && state === 'running' });
    if (keep) $('sheet').scrollTop = scroll;
    if (streaming && follow && $('output')) $('output').scrollTop = $('output').scrollHeight;
  } finally {
    detailBusy = false;
  }
}
function refreshSheet() {
  if (!sheetState || !$('sheet').open) return;
  if (sheetState.type === 'job') {
    const j = data.Jobs.find((x) => x.ID === sheetState.id);
    if (j && (jobStamp(j) !== sheetState.stamp || sheetState.live)) openJob(j.ID, true).catch(() => {});
  }
  if (sheetState.type === 'node') {
    const n = data.Nodes.find((x) => x.Name === sheetState.id);
    if (n) openNode(n.Name, true);
  }
  if (sheetState.type === 'new') sheetState.update?.();
  sheetState.refresh?.();
}

function openNode(name, keep = false) {
  const n = data.Nodes.find((x) => x.Name === name);
  if (!n) return toast('Устройство отключилось');
  const tasks = (n.Tasks || [])
    .map(
      (t) =>
        `<div><b><span class="dot tint" style="display:inline-block;margin-right:8px;--h:${hue(t.ID)}"></span>${esc(t.Name || 'Задача')}</b><span>${t.CPU} CPU, ${mib(t.MiB)}${t.Parts > 1 ? ', частей ' + t.Parts : ''}</span></div>`,
    )
    .join('');
  const html = `<div class="sheetHead"><span class="state ${n.Paused ? 'pending' : n.Running ? 'running' : 'done'}">${n.Paused ? 'Пауза' : n.Running ? 'Работает' : 'Свободно'}</span><span>${esc(osName(n.OS))}</span><span>агент ${esc(n.Version || 'до 1.3')}</span></div>
${meters(n)}
<dl class="facts" style="margin-top:20px">
<dt>Процессор</dt><dd>нагрузка ${nf(n.UsedCPU)} из ${n.Total.CPU} CPU, свободно ${n.Free.CPU}</dd>
<dt>Память</dt><dd>${mib(n.UsedMiB)} из ${mib(n.Total.MiB)}, свободно ${mib(n.Free.MiB)}</dd>
<dt>Диск</dt><dd>${n.DiskMiB ? `для задач ${gib(n.DiskMiB)}, занято ${gib(n.DiskHeld || 0)}, свободно на томе ${gib(n.FreeDiskMiB || 0)}` : 'агент не передаёт сведения; требуется обновление агента'}</dd>
<dt>Настройки</dt><dd>${settingsState(n)}</dd>
<dt>Видеокарта</dt><dd>${esc(n.GPU) || 'нет'}${n.GPU && !n.GPUFree ? ', занята' : ''}</dd>
<dt>Профили</dt><dd>${esc((n.Profiles || []).join(', ')) || 'нет'}</dd>
<dt>Собственный код</dt><dd>${n.Code ? 'разрешён' : 'запрещён, агент запущен без -allow-code'}</dd>
<dt>Большие входы</dt><dd>${n.InputStream ? 'поддерживаются' : 'не поддерживаются; требуется обновление агента'}</dd>
<dt>Последний ответ</dt><dd>${ago(n.Seen)}</dd>
</dl>
<h3>Выполняется</h3>${tasks ? `<div class="byWorker">${tasks}</div>` : '<p class="muted">Задачи не выполняются</p>'}
<div class="actions"><button data-agent-settings="${esc(n.Name)}">${icon('settings', 16)}Настройки</button><button data-history="${esc(n.Name)}">${icon('tasks', 16)}Задачи устройства</button><button data-do="${n.Paused ? 'resume' : 'pause'}" data-name="${esc(n.Name)}">${icon(n.Paused ? 'play' : 'pause', 16)}${n.Paused ? 'Возобновить' : 'Пауза'}</button><button class="primary" data-create="${esc(n.Name)}">${icon('plus', 16)}Задача на этом устройстве</button></div>`;
  if (keep) {
    put($('sheetBody'), html);
    return;
  }
  $('sheetBody')._html = html;
  sheet(n.Name, html, { type: 'node', id: name });
}

/* Device settings changed live from the panel */
function settingsState(n) {
  const s = data.Agents?.[n.Name];
  if (!s || !s.Rev) return 'как при запуске';
  return n.ConfigRev === s.Rev ? 'изменены в панели, применены' : 'применяются…';
}
function agentSettings(name) {
  const n = data.Nodes.find((x) => x.Name === name);
  if (!n) return toast('Устройство не в сети, настройки применятся при подключении');
  const s = data.Agents?.[name] || {};
  const cap = n.Capacity || n.Total;
  const sw = (id, label, can, cur, why) => `<label>${label}<select id="${id}" ${can ? '' : 'disabled'} style="width:100%">
<option value="">Как при запуске</option><option value="on" ${cur === 'on' ? 'selected' : ''}>Включено</option><option value="off" ${cur === 'off' ? 'selected' : ''}>Выключено</option></select>${can ? '' : `<small class="muted">${why}</small>`}</label>`;
  modal(
    'Настройки ' + name,
    `<form id="agentForm" class="grid">
<p class="hint" style="margin:0">Изменения применяются без перезапуска агента в течение нескольких секунд. Выполняющиеся задачи завершаются с прежними ресурсами. Пустое поле сохраняет значение, заданное при запуске.</p>
<div class="cols"><label>CPU, до ${cap.CPU}<input id="aCPU" type="number" min="1" max="${cap.CPU}" value="${s.CPU || ''}" placeholder="${n.Total.CPU}"></label>
<label>Память, МиБ, до ${cap.MiB}<input id="aMiB" type="number" min="128" max="${cap.MiB}" value="${s.MiB || ''}" placeholder="${n.Total.MiB}"></label>
<label>Диск, ГиБ${n.CapacityDiskMiB ? ', до ' + Math.floor(n.CapacityDiskMiB / 1024) : ''}<input id="aDisk" type="number" min="0" step="1" ${n.CapacityDiskMiB ? `max="${Math.floor(n.CapacityDiskMiB / 1024)}"` : 'disabled'} value="${s.DiskMiB ? Math.round(s.DiskMiB / 1024) : ''}" placeholder="${Math.round((n.DiskMiB || 0) / 1024)}"></label></div>
<div class="cols">${sw('aCode', 'Собственный код', n.CanCode, s.Code, 'агент запущен без -allow-code')}${sw('aHosting', 'Хостинг', n.CanHosting, s.Hosting, 'агент запущен без -allow-hosting')}${sw('aGPU', 'Видеокарта', !!n.GPUName, s.GPU, 'видеокарта не включена при запуске')}</div>
<p class="hint">Включение собственного кода и хостинга возможно только в пределах разрешений, заданных владельцем устройства при запуске агента. При отключении хостинга копии сервисов переносятся на другие устройства.</p>
<label>Физический компьютер<input id="aMachine" maxlength="64" value="${esc(s.Machine || '')}" placeholder="${esc(machineText(n))}"></label>
<p class="hint">Агенты одного компьютера определяются автоматически по идентификатору оборудования. Если автоматическое определение невозможно, например для агента в Docker Desktop, укажите одинаковое название у всех агентов этого компьютера: копии данных хранилища не размещаются на одном компьютере дважды.</p>
<div class="actions"><button type="button" data-agent-action="reload-profiles">${icon('repeat', 16)}Перечитать профили</button><button type="button" data-agent-action="configure-reset">Как при запуске</button><button class="primary">Применить</button></div></form>`,
  );
  const f = $('agentForm');
  const send = async (action, agent) => {
    await act(action, { Name: name, Agent: agent });
    toast({ configure: 'Настройки отправлены устройству', 'configure-reset': 'Будут восстановлены параметры запуска', 'reload-profiles': 'Устройство повторно загрузит профили' }[action]);
    closeLayer($('modal'));
  };
  f.onsubmit = async (e) => {
    e.preventDefault();
    try {
      await send('configure', {
        CPU: +$('aCPU').value || 0,
        MiB: +$('aMiB').value || 0,
        DiskMiB: Math.round((+$('aDisk').value || 0) * 1024),
        Code: $('aCode').value,
        Hosting: $('aHosting').value,
        GPU: $('aGPU').value,
        Machine: $('aMachine').value.trim(),
      });
    } catch (err) {
      fail(err);
    }
  };
  for (const b of f.querySelectorAll('[data-agent-action]'))
    b.onclick = async () => {
      try {
        await send(b.dataset.agentAction);
      } catch (err) {
        fail(err);
      }
    };
}

/* New task */
async function base64(file) {
  const bytes = new Uint8Array(await file.arrayBuffer());
  let bin = '';
  for (let i = 0; i < bytes.length; i += 0x8000) bin += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
  return btoa(bin);
}
function createJob(target = '', dataset = '') {
  if (role === 'tenant' && !can('compute')) return;
  const profiles = [...new Set(data.Nodes.flatMap((n) => n.Profiles || []))].sort();
  const quota = role === 'tenant' ? data.Account?.Quota : null;
  sheet(
    'Новая задача',
    `<form id="jobForm" class="grid">
<div class="segmented" role="radiogroup" aria-label="Тип">
  <label title="Проверочный расчёт числа π"><input type="radio" name="kind" value="pi" ${dataset ? '' : 'checked'}>${icon('pi', 16)}Тест</label>
  <label title="Подсчёт строк, содержащих заданный текст, без собственного кода"><input type="radio" name="kind" value="grep" ${dataset ? 'checked' : ''}>${icon('search', 16)}Поиск</label>
  <label title="Загрузить программу, скрипт или zip-архив проекта"><input type="radio" name="kind" value="program">${icon('upload', 16)}Собственный код</label>
  <label title="Программа, заранее установленная на устройстве"><input type="radio" name="kind" value="local">${icon('local', 16)}Профиль</label>
  <label title="Модуль WebAssembly, работает на любом агенте"><input type="radio" name="kind" value="wasm">${icon('wasm', 16)}WASM</label>
</div>
<p class="hint" id="kindHint"></p>
<label>Название<input id="fName" maxlength="120" placeholder="Например, обработка выборки"></label>
<div id="piFields"><label>Число шагов<input id="fSteps" type="number" value="10000000" min="2" max="10000000000"></label></div>
<div id="programFields" hidden style="display:grid;gap:16px"><label>Файл программы или zip с проектом, до 32 МиБ<input id="fCode" type="file"></label>
<label>Команда запуска<input id="fCommand" placeholder="Например: python main.py" autocomplete="off" spellcheck="false"></label>
<p class="hint">Для одного файла .py, .exe, .sh, .bat или .js команду можно не указывать. Команда выполняется в папке проекта. Программа получает строку входа в stdin и пишет ответ в stdout. Номер части лежит в CLUSTER_PART, временная папка — в CLUSTER_TMP. Запускается только на устройствах, где разрешён загружаемый код.</p></div>
<div id="localFields" hidden><label>Профиль программы<input id="fProfile" list="profileList" autocomplete="off" placeholder="${esc(profiles[0] || 'stats')}"></label><datalist id="profileList">${profiles.map((p) => `<option value="${esc(p)}">`).join('')}</datalist></div>
<label class="check" id="gpuRow" hidden><input type="checkbox" id="fGPU">Нужна видеокарта NVIDIA</label>
<div id="wasmFields" hidden><label>Модуль WASI, до 8 МиБ<input id="fWasm" type="file" accept=".wasm"></label></div>
<div id="grepFields" hidden class="cols"><label>Искомый текст<input id="fPattern" maxlength="1024" placeholder="Например: /me" autocomplete="off" spellcheck="false"></label><label>Считать<select id="fCount" style="width:100%"><option value="lines">Строки, содержащие текст</option><option value="matches">Все вхождения</option></select></label></div>
<div id="inputFields" hidden style="display:grid;gap:12px">
<div class="segmented" role="radiogroup" aria-label="Источник данных"><label><input type="radio" name="src" value="text" ${dataset ? '' : 'checked'}>Текст</label><label><input type="radio" name="src" value="file" ${dataset ? 'checked' : ''}>Файл из хранилища</label></div>
<label id="textRow">Входные данные, stdin<textarea id="fInput" rows="4" placeholder="Текст или JSON. Для распределения: одна строка — одна часть."></textarea></label>
<div id="fileRow" hidden><label>Файл<select id="fDataset" style="width:100%">${(data.Storage?.Files || []).map((x) => `<option value="${x.ID}" ${x.ID === dataset ? 'selected' : ''}>${esc(x.Name)}, ${gib(x.Size / 1048576)}, ${count(x.Chunks, 'кусок', 'куска', 'кусков')}</option>`).join('') || '<option value="">Хранилище пусто</option>'}</select></label>
<p class="hint">Каждый кусок файла обрабатывается отдельной частью, по возможности на устройстве, где этот кусок хранится. Программа получает кусок в stdin; кусок всегда заканчивается на границе строки.</p></div>
</div>
<label>Выполнение<select id="fMode" style="width:100%">
  <option value="auto">Автоматически</option>
  <option value="single">Целиком на одном устройстве</option>
  <option value="distributed">Распределённо, общий результат</option>
  <option value="parallel" id="parallelOpt">Отдельной задачей на каждую строку</option>
</select></label>
<p class="hint" id="fHint"></p>
<div id="groupFields" hidden class="cols"><label>Памяти на часть, МиБ<input id="fPart" type="number" min="128" value="256"></label><label id="partsRow">Число частей<input id="fParts" type="number" min="2" max="512" placeholder="Авто"></label><label id="mergeRow">Объединение<select id="fMerge" style="width:100%"><option value="json">Массив JSON</option><option value="lines">По строкам</option><option value="sum">Сумма чисел</option></select></label></div>
<div class="cols"><label><span id="cpuLbl">CPU</span><input id="fCPU" type="number" min="1" max="4096" value="1" required></label><label><span id="memLbl">Память, МиБ</span><input id="fMem" type="number" min="128" value="512" required></label><label><span id="toLbl">Тайм-аут, с</span><input id="fTimeout" type="number" min="1" max="86400" value="300" required></label></div>
<label>Устройство<select id="fTarget" style="width:100%"><option value="">Любое подходящее</option>${data.Nodes.map((n) => `<option value="${esc(n.Name)}">${esc(n.Name)}, свободно ${n.Free.CPU} CPU и ${mib(n.Free.MiB)}${n.Paused ? ', пауза' : ''}</option>`).join('')}</select></label>
<details class="more"><summary>Диск, повторы и приоритет</summary><div class="cols"><label>Диск на запуск или часть, ГиБ<input id="fDisk" type="number" min="0" step="0.5" value="0"></label><label>Повторов при ошибке<input id="fRetries" type="number" min="0" max="10" value="0"></label><label>Приоритет, от −10 до 10<input id="fPriority" type="number" min="-10" max="10" value="0"></label></div><p class="hint">Диск — место для данных одного запуска. Main отправит задачу только на устройство, где оно есть. Для распределённой задачи место нужно каждой части.</p><p class="hint">Повтор запускается на другом устройстве, если оно есть. Задачи с большим приоритетом получают ресурсы первыми.</p></details>
<p id="fFit" class="fit" role="status"></p>
<div class="actions"><button type="button" class="close-form">Отмена</button><button class="primary">Поставить в очередь</button></div>
</form>`,
    { type: 'new' },
  );
  const f = $('jobForm');
  if (quota) {
    // Kinds and devices the user's limits allow.
    if (!quota.Programs) for (const v of ['program', 'wasm']) f.querySelector(`input[name=kind][value=${v}]`).closest('label').hidden = true;
    if (!quota.GPU) $('gpuRow').style.display = 'none'; // stays unchecked
    f.insertAdjacentHTML('afterbegin', `<p class="hint">Задача выполняется в пределах лимитов учётной записи: ${lim(quota.CPU)} CPU и ${lim(quota.MiB, mib)} на все задачи и проекты одновременно, ${lim(quota.CPUHours)} CPU-часов за 24 часа.</p>`);
  }
  const kind = () => f.kind.value;
  const fromFile = () => kind() !== 'pi' && f.src.value === 'file';
  const chosen = () => (data.Storage?.Files || []).find((x) => x.ID === $('fDataset').value);
  const group = () => {
    const m = $('fMode').value;
    return fromFile() || m === 'distributed' || (m === 'auto' && kind() !== 'pi' && lines().length > 1);
  };
  const lines = () => $('fInput').value.split(/\r?\n/).filter((s) => s.trim());
  let retriesTouched = false,
    budgetTouched = false,
    mergeTouched = false;
  $('fMerge').oninput = () => (mergeTouched = true);
  $('fRetries').oninput = () => (retriesTouched = true);
  $('fCPU').addEventListener('input', () => (budgetTouched = true));
  $('fMem').addEventListener('input', () => (budgetTouched = true));
  function sync() {
    const k = kind(),
      m = $('fMode').value,
      pi = k === 'pi';
    $('piFields').hidden = !pi;
    $('localFields').hidden = k !== 'local';
    $('programFields').hidden = k !== 'program';
    $('gpuRow').hidden = k !== 'local' && k !== 'program';
    $('wasmFields').hidden = k !== 'wasm';
    $('grepFields').hidden = k !== 'grep';
    const file = !pi && f.src.value === 'file';
    $('textRow').hidden = file;
    $('fileRow').hidden = !file;
    $('fMode').closest('label').hidden = file;
    if (k === 'grep' && !mergeTouched) $('fMerge').value = 'sum';
    $('kindHint').textContent = {
      pi: 'Проверочный расчёт числа π, позволяющий убедиться в распределении задач по устройствам.',
      program: 'Собственная программа: exe-файл, скрипт или zip-архив проекта. Каждая строка входных данных может обрабатываться отдельной частью на разных устройствах.',
      local: 'Программа, заранее описанная владельцем устройства в файле profiles.json.',
      wasm: 'Модуль WebAssembly (WASI), выполняемый в изолированной среде на любом агенте.',
      grep: 'Встроенная операция: подсчёт строк или вхождений заданного текста. Собственный код не требуется; результаты частей суммируются.',
    }[k];
    $('inputFields').hidden = pi;
    $('parallelOpt').disabled = pi;
    if (pi && m === 'parallel') $('fMode').value = 'auto';
    const g = group() || (pi && m === 'distributed');
    $('groupFields').hidden = !g;
    $('partsRow').hidden = !pi;
    $('mergeRow').hidden = pi;
    $('fCPU').disabled = k === 'wasm' && !g;
    if ($('fCPU').disabled) $('fCPU').value = 1;
    $('cpuLbl').textContent = g ? 'CPU на всю группу' : 'CPU';
    $('memLbl').textContent = g ? 'Памяти на группу, МиБ' : 'Память, МиБ';
    $('toLbl').textContent = g ? 'Тайм-аут части, с' : 'Тайм-аут, с';
    if (!retriesTouched) $('fRetries').value = g ? 2 : 0;
    // For a group the CPU field is a budget; default to enough slots for all parts.
    if (!budgetTouched && g && k !== 'pi') {
      const per = +$('fPart').value || 256;
      const free = data.Nodes.filter((n) => !n.Paused && (k !== 'program' || n.Code)).reduce((s, n) => s + n.Free.CPU, 0);
      const cpu = Math.max(2, Math.min(fromFile() ? chosen()?.Chunks || 2 : lines().length, free || 2, 512));
      $('fCPU').value = cpu;
      $('fMem').value = cpu * per;
    }
    $('fHint').textContent = fromFile()
      ? 'Части обрабатываются параллельно, результаты объединяются выбранным способом. Каждая часть использует 1 CPU.'
      : m === 'parallel'
        ? 'Каждая непустая строка образует отдельную задачу с собственным результатом.'
        : g
          ? pi
            ? 'Main разделит интервал на части и суммирует их вклады. Каждая часть использует 1 CPU.'
            : 'Каждая строка обрабатывается отдельно, результаты объединяются в исходном порядке. Каждая часть использует 1 CPU.'
          : m === 'auto'
            ? pi
              ? 'Если задача не помещается на одном устройстве, Main разделит её автоматически (при запросе от 2 CPU и 256 МиБ).'
              : 'Несколько строк входных данных будут распределены по устройствам.'
            : 'Задача целиком выполняется на одном устройстве.';
    fit();
  }
  function fit() {
    const t = { Kind: kind(), CPU: +$('fCPU').value, MiB: +$('fMem').value, Profile: $('fProfile').value.trim(), GPU: !$('gpuRow').hidden && $('fGPU').checked, Target: $('fTarget').value, DiskMiB: Math.round((+$('fDisk').value || 0) * 1024) };
    const nodes = data.Nodes.filter(
      (n) =>
        !n.Paused &&
        (!t.Target || n.Name === t.Target) &&
        (!t.GPU || n.GPUFree) &&
        (t.Kind !== 'local' || n.Profiles?.includes(t.Profile)) &&
        (t.Kind !== 'program' || n.Code) &&
        (!t.DiskMiB || diskFree(n) >= t.DiskMiB),
    );
    const g = !$('groupFields').hidden;
    const per = +$('fPart').value || 256;
    const size = t.Kind === 'pi' ? +$('fParts').value || Math.min(512, Math.max(2, 2 * Math.min(t.CPU, Math.floor(t.MiB / per)))) : fromFile() ? chosen()?.Chunks || 0 : lines().length;
    const slots = Math.min(size, t.CPU, Math.floor(t.MiB / per), nodes.reduce((s, n) => s + Math.min(32, n.Free.CPU, Math.floor(n.Free.MiB / per), t.GPU ? 1 : Infinity), 0));
    let ok = true,
      text;
    if (t.Kind === 'local' && !t.Profile) [ok, text] = [false, 'Укажите профиль программы.'];
    else if (t.Kind === 'program' && !data.Nodes.some((n) => n.Code))
      [ok, text] = [false, 'Ни одно устройство не допускает выполнение загружаемого кода. При подключении устройства отметьте соответствующий параметр или запустите агент с флагом -allow-code.'];
    else if (fromFile() && !chosen()) [ok, text] = [false, 'Выберите файл из хранилища или загрузите его на вкладке «Хранилище».'];
    else if (g && !fromFile() && (size < 2 || size > 512)) [ok, text] = [false, 'Нужно от 2 до 512 частей.'];
    else if (g && !slots) [ok, text] = [false, 'В настоящее время нет ресурсов даже для одной части. Группа будет ожидать в очереди.'];
    else if (g) text = `${count(size, 'часть', 'части', 'частей')}, одновременно до ${slots}.`;
    else if (!nodes.some((n) => t.CPU <= n.Free.CPU && t.MiB <= n.Free.MiB)) [ok, text] = [false, reason(t) + ' Задача будет ожидать в очереди.'];
    else text = 'Задача может быть запущена немедленно.';
    $('fFit').className = 'fit' + (ok ? '' : ' wait');
    $('fFit').textContent = text;
  }
  sheetState.update = fit;
  f.oninput = (e) => (e.target.name === 'kind' || e.target.name === 'src' || e.target.id === 'fDataset' || e.target.id === 'fMode' || e.target.id === 'fInput' ? sync() : fit());
  f.querySelector('.close-form').onclick = () => closeLayer($('sheet'));
  $('fTarget').value = target;
  sync();
  $('fName').focus();
  f.onsubmit = async (e) => {
    e.preventDefault();
    const btn = f.querySelector('button.primary');
    btn.disabled = true;
    try {
      const k = kind(),
        g = !$('groupFields').hidden;
      const t = {
        Mode: $('fMode').value,
        Kind: k,
        CPU: +$('fCPU').value,
        MiB: +$('fMem').value,
        Target: $('fTarget').value,
        Timeout: +$('fTimeout').value,
        Name: $('fName').value.trim(),
        Steps: +$('fSteps').value || 0,
        Retries: +$('fRetries').value || 0,
        DiskMiB: Math.round((+$('fDisk').value || 0) * 1024),
        Priority: +$('fPriority').value || 0,
        PartMiB: g ? +$('fPart').value : 0,
        Parts: g && k === 'pi' ? +$('fParts').value || 0 : 0,
        Merge: g && k !== 'pi' ? $('fMerge').value : '',
      };
      if (k === 'wasm') {
        const file = $('fWasm').files[0];
        if (!file || file.size > 8 << 20) throw Error('Выберите модуль .wasm до 8 МиБ');
        t.Binary = await base64(file);
        t.Name ||= file.name;
      }
      if (k === 'program') {
        const file = $('fCode').files[0];
        if (!file || file.size > 32 << 20) throw Error('Выберите программу или zip-архив до 32 МиБ');
        t.Binary = await base64(file);
        t.File = file.name;
        t.Command = $('fCommand').value.trim();
        t.GPU = $('fGPU').checked;
        t.Name ||= file.name;
      }
      if (k === 'local') {
        t.Profile = $('fProfile').value.trim();
        if (!t.Profile) throw Error('Укажите профиль программы');
        t.GPU = $('fGPU').checked;
        t.Name ||= t.Profile;
      }
      if (k === 'grep') {
        t.Pattern = $('fPattern').value;
        if (!t.Pattern) throw Error('Укажите искомый текст');
        t.Count = $('fCount').value;
        t.Name ||= 'Поиск «' + t.Pattern + '»';
      }
      if (fromFile()) {
        const file = chosen();
        if (!file) throw Error('Выберите файл из хранилища');
        Object.assign(t, { Dataset: file.ID, Mode: 'distributed', Merge: $('fMerge').value });
        t.Name ||= file.Name;
      } else if (k !== 'pi') {
        const rows = lines();
        if (g || t.Mode === 'parallel') {
          if (rows.length < 2) throw Error('Требуется не менее двух непустых строк');
          t.Batch = rows;
        } else t.Input = $('fInput').value;
      }
      const job = await api('submit', t);
      closeLayer($('sheet'));
      toast(job.Plan ? `Задача поставлена, ${count(job.Plan.Parts, 'часть', 'части', 'частей')}` : t.Batch ? `Поставлено задач: ${t.Batch.length}` : 'Задача поставлена в очередь');
      if (view !== 'home') go('jobs');
    } catch (err) {
      fail(err);
    } finally {
      btn.disabled = false;
    }
  };
}

/* Pairing a device: issue a key and hand out ready-to-run commands */
function pair() {
  modal(
    'Подключить устройство',
    `<form id="pairForm" class="grid">
<label>Имя устройства<input id="pName" maxlength="64" placeholder="Home-PC" required pattern="[\\p{L}0-9._\\-]{1,64}" autocomplete="off"></label>
<div class="lbl">Где будет работать агент
<div class="segmented" role="radiogroup" aria-label="Платформа">
  <label><input type="radio" name="platform" value="windows" checked>${icon('windows', 16)}Windows</label>
  <label><input type="radio" name="platform" value="linux">${icon('linux', 16)}Linux</label>
  <label><input type="radio" name="platform" value="docker">${icon('docker', 16)}Docker</label>
</div></div>
<label class="check"><input type="checkbox" id="pMax" checked>Отдать кластеру все ресурсы устройства</label>
<div class="cols" id="pLimits" hidden><label>CPU<input id="pCPU" type="number" value="2" min="1" max="4096"></label><label>Память, МиБ<input id="pMem" type="number" value="2048" min="128"></label></div>
<p class="hint" id="pMaxHint">Агенту будут предоставлены все процессоры и вся память за вычетом резерва до 2 ГиБ для операционной системы.</p>
<label>Папка для данных и кэша<input id="pWork" placeholder="Необязательно, например D:\\orbita или /data/orbita" autocomplete="off" spellcheck="false"></label>
<p class="hint">В этой папке агент размещает временные файлы задач, результаты сборок и кэш кода; свободное место соответствующего диска предоставляется кластеру. Для обработки больших объёмов данных рекомендуется выбрать диск достаточной ёмкости.</p>
<label class="check"><input type="checkbox" id="pGPU">Есть видеокарта NVIDIA, разрешить задачи с GPU</label>
<label class="check"><input type="checkbox" id="pCode">Разрешить загружаемый код (exe, скрипты, проекты)</label>
<label class="check"><input type="checkbox" id="pHost">Разрешить хостинг сайтов и приложений</label>
<label class="check" id="pDockerRow"><input type="checkbox" id="pDocker">Разрешить контейнерные проекты (требуется установленный Docker)</label>
<div class="cols" id="pHostRow" hidden><label>Порт для прямого доступа с Main<input id="pPort" type="number" min="1" max="65535" placeholder="Необязательно, например 8790"></label></div>
<p class="hint" id="pHostHint" hidden>Без открытого порта трафик передаётся через исходящий туннель, публичный IP-адрес не требуется. При открытом порте Main проверяет прямую доступность устройства и подключается к нему напрямую, что сокращает задержку.</p>
<p class="hint" id="pCodeHint" hidden>Агент будет выполнять загружаемые через панель программы с правами своей учётной записи. Параметр рекомендуется включать только на доверенных устройствах; наиболее надёжным является запуск агента в контейнере Docker.</p>
<div class="actions"><button class="primary">Выпустить ключ и получить команды</button></div></form>`,
  );
  const f = $('pairForm');
  const sync = () => {
    $('pLimits').hidden = $('pMax').checked;
    $('pMaxHint').hidden = !$('pMax').checked;
    $('pCodeHint').hidden = !$('pCode').checked;
    $('pHostRow').hidden = $('pHostHint').hidden = !$('pHost').checked;
    // An agent inside a container has no Docker of its own.
    $('pDockerRow').hidden = !$('pHost').checked || f.platform.value === 'docker';
  };
  f.oninput = sync;
  sync();
  $('pName').focus();
  f.onsubmit = async (e) => {
    e.preventDefault();
    const btn = f.querySelector('button.primary');
    btn.disabled = true;
    try {
      const o = {
        name: $('pName').value.trim(),
        platform: f.platform.value,
        max: $('pMax').checked,
        cpu: +$('pCPU').value,
        mem: +$('pMem').value,
        gpu: $('pGPU').checked,
        code: $('pCode').checked,
        host: $('pHost').checked,
        work: $('pWork').value.trim(),
        docker: $('pHost').checked && f.platform.value !== 'docker' && $('pDocker').checked,
        port: $('pHost').checked ? +$('pPort').value || 0 : 0,
      };
      const res = await act('issue', { Name: o.name });
      showPairing(o, res.Token);
    } catch (err) {
      fail(err);
    } finally {
      btn.disabled = false;
    }
  };
}

function pairingCommands(o, key) {
  const local = location.protocol === 'http:';
  const base = local ? 'http://127.0.0.1:' + location.port : location.origin;
  const res = o.max ? '-cpu max -memory-mib max' : `-cpu ${o.cpu} -memory-mib ${o.mem}`;
  const extra = (o.gpu ? ' -gpu' : '') + (o.code ? ' -allow-code' : '') + (o.host ? ' -allow-hosting' : '') + (o.docker ? ' -allow-docker' : '') + (o.port ? ` -host-listen :${o.port}` : '') + (o.work ? ` -work-dir "${o.work.replace(/"/g, '')}"` : '');
  const args = (server) => `worker -server ${server} -name ${o.name} ${res}${extra}`;
  const ps = (s) => s.replace(/'/g, "''");
  const win = {
    script: [
      '@echo off',
      'rem Orbita agent for ' + o.name + '. Keep this file private: it contains the device key.',
      'cd /d "%~dp0"',
      'set "CLUSTER_WORKER_TOKEN=' + key + '"',
      'if not exist "%~dp0cluster.exe" (',
      '  echo Downloading the agent from Main...',
      `  powershell -NoProfile -Command "Invoke-WebRequest -UseBasicParsing -Headers @{Authorization='Bearer %CLUSTER_WORKER_TOKEN%'} -Uri '${base}/agent/windows-amd64' -OutFile '%~dp0cluster.exe'"`,
      ')',
      '"%~dp0cluster.exe" ' + args(base),
      'pause',
      '',
    ].join('\r\n'),
    oneLiner: `$env:CLUSTER_WORKER_TOKEN='${ps(key)}'; Invoke-WebRequest -UseBasicParsing -Headers @{Authorization="Bearer $env:CLUSTER_WORKER_TOKEN"} -Uri '${base}/agent/windows-amd64' -OutFile cluster.exe; .\\cluster.exe ${args(base)}`,
  };
  const linux = [
    "export CLUSTER_WORKER_TOKEN='" + key + "'",
    `curl -fsSL -H "Authorization: Bearer $CLUSTER_WORKER_TOKEN" ${base}/agent/linux-amd64 -o orbita-agent && chmod +x orbita-agent`,
    './orbita-agent ' + args(base),
  ].join('\n');
  // A local Main in Docker shares its network with the agent; a Main running
  // on the host is reached through host.docker.internal.
  const joined = local && data.InDocker;
  const dockerServer = !local ? base : joined ? 'http://127.0.0.1:8080' : `http://host.docker.internal:${location.port || 80}`;
  const limits = o.max ? '' : ` --cpus=${o.cpu} --memory=${o.mem}m --memory-swap=${o.mem}m`;
  // One line: it pastes the same into PowerShell, cmd and POSIX shells.
  const docker = [
    `docker run -d --name orbita-${o.name.toLowerCase()} --restart unless-stopped${joined ? ' --network container:orbita-main' : local ? ' --add-host=host.docker.internal:host-gateway' : ''}${o.port && !joined ? ` -p ${o.port}:${o.port}` : ''}${limits}${o.gpu ? ' --gpus all' : ''}`,
    `--read-only --tmpfs /tmp:exec,size=2g -v orbita-${o.name.toLowerCase()}-data:/data -v /etc/machine-id:/etc/host-machine-id:ro --cap-drop=ALL --security-opt=no-new-privileges`,
    `-e CLUSTER_WORKER_TOKEN=${key}`,
    `local/cluster-node:${data.Version || '1.3'} ${args(dockerServer)} -profiles /opt/orbita/docker.json`,
  ].join(' ');
  return { local, base, win, linux, docker };
}

function showPairing(o, key) {
  const c = pairingCommands(o, key);
  const block = (id, title, text, note = '') =>
    `<h3>${title}</h3>${note ? `<p class="hint" style="margin:0 0 10px">${note}</p>` : ''}<pre id="${id}" class="cmd">${esc(text)}</pre><div class="row"><button type="button" data-copy="${id}">${icon('copy', 16)}Скопировать</button></div>`;
  let html = `<p class="hint" style="margin:0 0 12px">Ключ отображается однократно и уже включён в приведённые ниже команды.</p>
<div class="keyline"><pre id="secret" class="secret">${esc(key)}</pre><button type="button" data-copy="secret" title="Скопировать ключ">${icon('copy', 16)}</button></div>`;
  if (c.local)
    html += `<p class="fit wait">Main открыт по локальному адресу, поэтому команды применимы только на этом компьютере. Для подключения других устройств откройте панель по HTTPS-адресу сервера.</p>`;
  if (o.platform === 'windows')
    html += `<h3>Рекомендуемый способ</h3><p class="hint" style="margin:0 0 10px">Скачайте установщик на устройство и запустите его двойным щелчком. Установщик самостоятельно загрузит агент с Main и подключит устройство.</p>
<div class="row"><button type="button" class="primary" data-file="win">${icon('download', 16)}Скачать установщик orbita-${esc(o.name)}.cmd</button><button type="button" data-agent="windows-amd64">${icon('download', 16)}cluster.exe</button></div>
${block('winCmd', 'Или одной командой в PowerShell', c.win.oneLiner)}`;
  if (o.platform === 'linux')
    html += `<div class="row"><button type="button" class="primary" data-file="sh">${icon('download', 16)}Скачать скрипт orbita-${esc(o.name)}.sh</button><button type="button" data-agent="linux-amd64">${icon('download', 16)}Агент для Linux</button></div>
${block('linuxCmd', 'Команды для терминала', c.linux, 'Агент работает, пока открыт терминал. Для постоянной работы рекомендуется оформить его как службу systemd или использовать Docker.')}`;
  if (o.platform === 'docker')
    html += block(
      'dockerCmd',
      'Команда Docker',
      c.docker,
      'Предварительно загрузите образ из комплекта командой docker load -i bin/cluster-amd64.tar. Контейнер перезапускается автоматически вместе с Docker.' +
        (o.max ? ' Лимиты не заданы, поэтому контейнеру доступны все ресурсы, выделенные Docker.' : ''),
    );
  html += `<p class="hint" style="margin-top:20px">Устройство появится на вкладке «Устройства» в течение нескольких секунд после запуска агента.</p>`;
  modal('Подключение ' + o.name, html);
  const save = (name, text, type) => {
    const a = document.createElement('a');
    a.href = URL.createObjectURL(new Blob([text], { type }));
    a.download = name;
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 2000);
  };
  $('modalBody').onclick = async (e) => {
    const b = e.target.closest('button');
    if (!b) return;
    if (b.dataset.file === 'win') save(`orbita-${o.name}.cmd`, c.win.script, 'application/octet-stream');
    if (b.dataset.file === 'sh') save(`orbita-${o.name}.sh`, '#!/bin/sh\nset -e\n' + c.linux + '\n', 'text/x-sh');
    if (b.dataset.agent) {
      b.disabled = true;
      try {
        const r = await fetch('/agent/' + b.dataset.agent, { headers: { Authorization: 'Bearer ' + key } });
        if (!r.ok) throw Error((await r.text()).slice(0, 200) || 'Агент недоступен');
        save(b.dataset.agent === 'windows-amd64' ? 'cluster.exe' : 'orbita-agent', await r.blob(), 'application/octet-stream');
      } catch (err) {
        fail(err);
      } finally {
        b.disabled = false;
      }
    }
  };
}

function help() {
  modal(
    'Справка',
    `<h3 style="margin-top:0">Клавиши</h3><dl class="facts"><dt><kbd>N</kbd></dt><dd>Новая задача</dd><dt><kbd>/</kbd></dt><dd>Поиск по задачам</dd><dt><kbd>1</kbd>–<kbd>4</kbd></dt><dd>Разделы</dd><dt><kbd>Esc</kbd></dt><dd>Закрыть панель</dd></dl>
<h3>Живое обновление</h3><p>Main передаёт состояние кластера при каждом изменении и не реже одного раза в две секунды. Агент считается отключённым после 30 секунд без связи; его задачи возвращаются в очередь.</p>
<h3>Дорожки устройств</h3><p>Каждая ячейка соответствует одному CPU устройства; цветом обозначены занимающие его задачи. Тонкая линия под ячейками отражает фактическую нагрузку, отдельная полоса — использование памяти.</p>
<h3>Мониторинг</h3><p>Метрики Prometheus доступны по адресу <code>/metrics</code> с заголовком <code>Authorization: Bearer</code> и ключом администратора.</p>
<p class="hint">Main ${esc(data.Version || '')}, ${esc(location.host)}</p>`,
  );
}

/* Events */
$('new').onclick = () => createJob();
$('add').onclick = pair;
$('help').onclick = help;
$('live').onclick = help;
$('query').oninput = () => {
  page = 0;
  render();
};
$('sort').onchange = () => render();
$('purge').onclick = async () => {
  const c = tally();
  const n = c.done + c.failed + c.cancelled;
  if (!n) return toast('Завершённые задачи отсутствуют');
  if (!(await ask('Очистить историю?', `Будет удалено ${count(n, 'завершённая задача', 'завершённые задачи', 'завершённых задач')} вместе с результатами. Задачи в очереди и выполняющиеся задачи сохраняются.`, 'Удалить')))
    return;
  try {
    const removed = await act('purge');
    toast(`Удалено задач: ${removed}`);
  } catch (err) {
    fail(err);
  }
};

document.addEventListener('keydown', (e) => {
  const open = [...document.querySelectorAll('dialog')].some((d) => d.open);
  if (e.key === 'Enter' && e.target.matches('tr[data-job], .lane, .item[data-open]')) {
    e.target.click();
    return;
  }
  if (e.ctrlKey || e.altKey || e.metaKey || e.repeat || open || $('app').hidden || e.target.matches('input,textarea,select')) return;
  if (e.code === 'KeyN') {
    e.preventDefault();
    createJob();
  } else if (e.key === '/') {
    e.preventDefault();
    go('jobs');
    $('query').focus();
  } else if (e.key === '?') help();
  else if (/^[1-7]$/.test(e.key) && views()[+e.key - 1]) go(views()[+e.key - 1]);
});

document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-open], button, tr[data-job], .lane, a[data-status]');
  if (!b) return;
  const d = b.dataset;
  try {
    if (d.svc) {
      e.preventDefault();
      return openServiceById(d.svc);
    }
    if (d.open) {
      e.preventDefault();
      return await openJob(d.open);
    }
    if (d.go) return go(d.go);
    if (d.agentSettings) return agentSettings(d.agentSettings);
    if (d.job && b.tagName === 'TR') return await openJob(d.job);
    if (d.node && !d.do) return openNode(d.node);
    if (d.status !== undefined) {
      e.preventDefault();
      filter = d.status;
      page = 0;
      if (view !== 'jobs') go('jobs');
      else render();
      return;
    }
    if (d.page) {
      page += +d.page;
      render();
      return scrollTo({ top: 0 });
    }
    if (d.reset !== undefined) {
      filter = '';
      $('query').value = '';
      return render();
    }
    if (d.create !== undefined) return createJob(d.create || '');
    if (d.pair !== undefined) return pair();
    if (d.history) {
      closeLayer($('sheet'));
      filter = '';
      $('query').value = d.history;
      return go('jobs');
    }
    if (d.copy) {
      try {
        await navigator.clipboard.writeText($(d.copy).textContent);
        toast('Скопировано');
      } catch {
        throw Error('Не удалось скопировать текст. Выделите и скопируйте его вручную.');
      }
      return;
    }
    if (d.download) {
      const res = await api('download', { ID: d.download }, true);
      const a = document.createElement('a');
      a.href = URL.createObjectURL(await res.blob());
      a.download = 'orbita-' + d.download + '.txt';
      a.click();
      setTimeout(() => URL.revokeObjectURL(a.href), 2000);
      return;
    }
    if (d.prio) {
      const next = Math.max(-10, Math.min(10, (sheetState?.priority || 0) + +d.prio));
      await act('priority', { ID: sheetState.id, Priority: next });
      sheetState.stamp = '';
      return;
    }
    if (d.do) {
      const confirmText = {
        delete: ['Удалить задачу?', 'Задача и её результат будут удалены из истории.', 'Удалить'],
        cancel: ['Отменить задачу?', 'Устройства прекратят вычисление при следующем обращении к Main.', 'Отменить задачу'],
        revoke: ['Отозвать ключ ' + d.name + '?', 'Устройство немедленно утратит доступ. Для повторного подключения потребуется новый ключ.', 'Отозвать'],
      }[d.do];
      if (confirmText && !(await ask(...confirmText))) return;
      b.disabled = true;
      try {
        await act(d.do, { ID: d.job, Name: d.name });
      } finally {
        b.disabled = false;
      }
      if (['delete', 'revoke'].includes(d.do)) closeLayer($('sheet'));
      if (d.do === 'cancel' && sheetState) sheetState.stamp = '';
      toast(
        {
          pause: 'Выдача задач приостановлена',
          resume: 'Выдача задач возобновлена',
          repeat: 'Задача повторно поставлена в очередь',
          cancel: 'Задача отменена',
          delete: 'Задача удалена',
          revoke: 'Ключ отозван',
        }[d.do],
      );
      if (view === 'log') loadAudit();
    }
  } catch (err) {
    fail(err);
  }
});

// Startup continues in hosting.js, which knows about invited users.
