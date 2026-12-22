'use strict';
const $ = (id) => document.getElementById(id);
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => '&#' + c.charCodeAt(0) + ';');
const states = { running: 'Выполняется', pending: 'В очереди', done: 'Готово', failed: 'Ошибка', cancelled: 'Отменена' };
const kinds = { pi: 'Расчёт π', wasm: 'WebAssembly', local: 'Профиль', program: 'Собственный код', grep: 'Поиск текста', image: 'Образ контейнера' };
const merges = { pi: 'сумма вкладов π', json: 'массив JSON', sum: 'сумма чисел', lines: 'по строкам' };
const audits = {
  submit: 'Новая задача',
  cancel: 'Отмена задачи',
  delete: 'Удаление задачи',
  repeat: 'Повтор задачи',
  'repeat-failed': 'Повтор неудачных запусков',
  'notify-test': 'Проверка уведомлений',
  priority: 'Смена приоритета',
  pause: 'Пауза устройства',
  resume: 'Возобновление устройства',
  issue: 'Выпуск ключа',
  revoke: 'Отзыв ключа',
  'join-issue': 'Выпуск общего токена',
  'join-revoke': 'Отзыв общего токена',
  purge: 'Очистка истории',
  denied: 'Отказ во входе',
  configure: 'Настройки устройства',
  'configure-reset': 'Сброс настроек устройства',
  'reload-profiles': 'Перечитывание профилей',
  'group-pause': 'Пауза группы устройств',
  'group-resume': 'Возобновление группы устройств',
  'group-share': 'Доступ группы для пользователей',
  'group-unshare': 'Закрытие группы для пользователей',
  'group-configure': 'Настройки группы устройств',
  'group-maintenance': 'Обслуживание хранилища группы',
  'group-drain': 'Очистка хранилища группы',
  'group-return': 'Возврат хранилища группы',
  'schedule-pause': 'Пауза расписания',
  'schedule-resume': 'Возобновление расписания',
  'schedule-delete': 'Удаление расписания',
  join: 'Регистрация пользователя',
  'join-denied': 'Отказ в регистрации',
  'hosting-invite': 'Приглашение',
  'hosting-revoke-invite': 'Отзыв приглашения',
  'hosting-tenant': 'Изменение пользователя',
  'hosting-delete-tenant': 'Удаление пользователя',
  'hosting-share': 'Доступ устройства для пользователей',
  'hosting-role-save': 'Изменение роли',
  'hosting-tenant-2fa-off': 'Отключение входа с кодом у пользователя',
  'hosting-require-staff-2fa': 'Правило входа с кодом для ролей',
  'hosting-role-delete': 'Удаление роли',
  'hosting-role-move': 'Порядок ролей',
  'hosting-tenant-roles': 'Выдача ролей',
  'hosting-require-disk-crypt': 'Правило шифрования дисков',
  'hosting-settings': 'Настройки хостинга',
  'service-scale': 'Число копий сервиса',
  'service-restart': 'Перезапуск сервиса',
  'service-delete': 'Удаление сервиса',
  'service-load': 'Загрузка сервиса',
  'project-create': 'Создание проекта',
  'project-settings': 'Настройки проекта',
  'project-deploy': 'Развёртывание',
  'project-redeploy': 'Повторное развёртывание',
  'project-update': 'Обновление проекта',
  'project-promote': 'Публикация версии',
  'project-cancel': 'Отмена сборки',
  'project-stop': 'Остановка проекта',
  'project-start': 'Запуск проекта',
  'project-delete': 'Удаление проекта',
  'project-domain-add': 'Добавление домена',
  'project-domain-remove': 'Удаление домена',
  'project-domain-verify': 'Проверка домена',
  'project-patch': 'Настройки проекта',
  'project-restart': 'Перезапуск проекта',
  'project-hook': 'Развёртывание по хуку',
  'project-hook-create': 'Адрес для развёртывания',
  'project-hook-delete': 'Отключение адреса развёртывания',
  'project-notify-test': 'Проверка уведомлений',
  'storage-version-delete': 'Удаление старых версий',
  'storage-unknown-delete': 'Очистка лишних данных устройства',
  'storage-upload': 'Загрузка файла',
  'storage-mkdir': 'Создание папки',
  'storage-folder-settings': 'Настройки папки',
  'storage-move': 'Перемещение файлов',
  'storage-copy': 'Копирование файлов',
  'storage-rename': 'Переименование',
  'storage-delete': 'Удаление в корзину',
  'storage-restore': 'Восстановление из корзины',
  'storage-purge': 'Окончательное удаление',
  'storage-empty-trash': 'Очистка корзины',
  'storage-version-restore': 'Восстановление версии',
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
const jobName = (j) => j.Name || j.File || j.Image || j.Profile || kinds[j.Kind] || j.ID;
const kindIcon = (j) => (j.GPU ? 'gpu' : j.Kind === 'program' ? 'upload' : j.Kind === 'grep' ? 'search' : j.Kind === 'image' ? 'docker' : j.Kind || 'pi');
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
  if (state?.type !== 'job') $('sheet').classList.remove('foreign');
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
      const res = await fetch('/events?delta=1', {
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
            const d = JSON.parse(chunk.slice(6));
            apply(d.Delta ? merge(data, d.Delta) : d, !d.Delta || !!d.Delta.Set?.Now);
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
let rightsKey = '';
// merge makes the next state out of the current one and what changed in it.
function merge(old, d) {
  const next = { ...old, ...d.Set };
  for (const k of d.Gone || []) delete next[k];
  if (next.Storage) next.Storage = { ...next.Storage, Files: d.Files || old.Storage?.Files || [] };
  if (d.AllJobs) next.Jobs = d.AllJobs;
  else if (d.Jobs || d.JobsGone) {
    const jobs = new Map(old.Jobs.map((j) => [j.ID, j]));
    for (const id of d.JobsGone || []) jobs.delete(id);
    for (const j of d.Jobs || []) jobs.set(j.ID, j);
    next.Jobs = [...jobs.values()];
  }
  return next;
}
function apply(d, fresh = true) {
  const first = !seen;
  if (fresh) skew = d.Now - Date.now();
  data = d;
  if (first) {
    $('login').hidden = true;
    $('app').hidden = false;
    sessionStorage.setItem('admin', key);
    $('token').value = '';
    seen = new Set(d.Jobs.map((j) => j.ID));
  }
  setLive(true, 'Данные актуальны');
  // Rights may change while the panel is open: a role given, taken or edited.
  const rights = JSON.stringify([d.Me?.Role, d.Me?.Perms, d.Account?.Quota?.Access, d.Me?.Owner]);
  if (rights !== rightsKey) {
    rightsKey = rights;
    if (d.Me) role = d.Me.Role;
    sessionStorage.setItem('role', role);
    if (d.Account) sessionStorage.setItem('access', JSON.stringify(d.Account.Quota.Access || []));
    document.body.classList.toggle('tenant', role === 'tenant');
    syncAccess();
    for (const j of d.Jobs) seen.add(j.ID);
    return route();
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
// pendingKey is the admin key waiting for its code (two-step login).
let pendingKey = '';
function codeStep(on) {
  $('codeStep').hidden = !on;
  $('token').closest('.field').hidden = on;
  $('token').required = !on;
  $('otp').required = on;
  $('otp').value = '';
  $('loginLead').innerHTML = on
    ? 'Включён вход с кодом подтверждения. Введите шестизначный код из приложения-аутентификатора.'
    : 'Введите ключ доступа. Ключ администратора указан в файле <code>main.env</code> после знака «=».';
  if (on) $('otp').focus();
  else pendingKey = '';
}
$('backToKey').onclick = () => {
  codeStep(false);
  $('problem').textContent = '';
  $('token').focus();
};
$('auth').onsubmit = async (e) => {
  e.preventDefault();
  $('problem').textContent = '';
  $('enter').disabled = true;
  try {
    if (pendingKey) {
      const res = await fetch('/auth/login', {
        method: 'POST',
        headers: { Authorization: 'Bearer ' + pendingKey, 'Content-Type': 'application/json' },
        body: JSON.stringify({ Code: $('otp').value }),
      });
      if (!res.ok) {
        $('otp').value = '';
        $('otp').focus();
        throw Error((await res.text()).trim() || 'Код не принят');
      }
      const out = await res.json();
      key = out.Token;
      codeStep(false);
      if (out.RecoveryLeft !== undefined && out.RecoveryLeft < 3) setTimeout(() => toast(`Осталось резервных кодов: ${out.RecoveryLeft}. Выпустите новые в «Настройках».`), 1500);
    } else {
      key = $('token').value.trim().replace(/^CLUSTER_ADMIN_TOKEN=/, '');
      const probe = await fetch('/hosting/whoami', { method: 'POST', headers: { Authorization: 'Bearer ' + key } }).catch(() => null);
      if (probe?.status === 401 && probe.headers.get('X-Orbita-2FA') === 'required') {
        pendingKey = key;
        key = '';
        $('token').value = '';
        codeStep(true);
        return;
      }
    }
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
  rightsKey = '';
  codeStep(false);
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
let settingsDirty = false;
const titles = { new: 'Новая задача', home: 'Обзор', jobs: 'Задачи', hosting: 'Хостинг', storage: 'Хранилище', nodes: 'Устройства', users: 'Пользователи', log: 'Журнал', account: 'Мой доступ', settings: 'Настройки' };
// views returns the sections the current role may open.
const views = () =>
  role === 'tenant'
    ? [
        ['jobs', can('compute') || may('tasks.view')],
        ['new', can('compute')],
        ['hosting', can('hosting') || may('hosting.view')],
        ['storage', can('storage') || may('storage.files') || may('storage.manage')],
        ['nodes', may('devices.view')],
        ['users', may('users.view')],
        ['log', may('audit.view')],
        ['settings', may('settings.manage')],
        ['account', true],
      ]
        .filter(([, open]) => open)
        .map(([v]) => v)
    : ['home', 'jobs', 'hosting', 'storage', 'nodes', 'users', 'log', 'settings', 'new'];
function route() {
  const allowed = views();
  const was = view;
  // A section may have pages of its own: #hosting/ID/tab, #new/files.
  view = location.hash.slice(1).split('/')[0];
  if (!allowed.includes(view)) view = allowed[0];
  // Each section offers its own main action.
  const inner = location.hash.includes('/') && location.hash !== '#hosting/devices';
  $('new').hidden = !(view === 'home' || view === 'jobs') || (role === 'tenant' && !can('compute'));
  $('newProject').hidden = view !== 'hosting' || inner;
  $('add').hidden = !may('devices.connect') || !(view === 'home' || view === 'nodes');
  $('add').classList.toggle('primary', view === 'nodes');
  $('titleRow').hidden = view === 'hosting' && inner;
  settingsDirty = false;
  page = 0;
  for (const a of document.querySelectorAll('.rail nav a'))
    a.hash === '#' + (view === 'new' ? 'jobs' : view) ? a.setAttribute('aria-current', 'page') : a.removeAttribute('aria-current');
  for (const v of Object.keys(titles)) $('view-' + v).hidden = v !== view;
  $('page').textContent = titles[view];
  document.title = titles[view] + ' · Орбита';
  clearInterval(auditTimer);
  if (view === 'log') {
    loadAudit();
    auditTimer = setInterval(loadAudit, 10000);
  }
  render();
  if (was !== view || !inner) scrollTo(0, 0);
}
addEventListener('hashchange', () => {
  // Back and forward leave an open card behind.
  if (sheetState && $('sheet').open) closeLayer($('sheet'));
  route();
});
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
    if (!n) return 'Подключите первое устройство, чтобы запускать задачи.';
    const failed = data.Jobs.filter((j) => j.State === 'failed' && now() / 1000 - j.Finished < 86400).length;
    const work = c.running ? `выполняется ${count(c.running, 'задача', 'задачи', 'задач')}` : 'задач в работе нет';
    return `${count(n, 'устройство', 'устройства', 'устройств')} в сети, ${work}${c.pending ? `, ${c.pending} в очереди` : ''}.${failed ? ` <b class="badText">${count(failed, 'ошибка', 'ошибки', 'ошибок')} за сутки.</b>` : ''}`;
  }
  if (view === 'nodes') {
    if (!n) return 'Подключите первое устройство: на нём будут выполняться задачи, храниться файлы и работать сайты.';
    const plain = data.Nodes.filter((x) => x.DiskCrypt !== 'on').length;
    const rule = data.RequireDiskCrypt && plain ? ` <b class="warnText">Код выполняется только на зашифрованных дисках; без шифрования: ${plain} из ${n}.</b>` : '';
    return `${count(n, 'устройство', 'устройства', 'устройств')} в сети: <b>${nf(t.cpu, 0)} CPU</b> и <b>${mib(t.mem)}</b>. Сейчас нагрузка ${nf(t.usedCPU)} CPU, свободно для новых задач ${nf(t.freeCPU, 0)} CPU.${rule}`;
  }
  if (view === 'hosting') return hostingLede();
  if (view === 'users') return usersLede();
  if (view === 'storage') return storageLede();
  if (view === 'account') return accountLede();
  if (view === 'settings') return settingsLede();
  if (view === 'new') return location.hash.includes('/') ? 'Справа видно, как задача выполнится.' : 'Что нужно сделать?';
  if (view === 'jobs') {
    const base = `${count(data.Jobs.length, 'задача', 'задачи', 'задач')} в истории, ${c.running} выполняется, ${c.pending} в очереди.`;
    if (role !== 'tenant' || !data.Account) return base;
    const q = data.Account.Quota,
      u = data.Account.Usage;
    return `${base} Пул: ${u.PoolCPU} из ${lim(q.CPU)} CPU, ${mib(u.PoolMiB)} из ${lim(q.MiB, mib)}; CPU-часов за 24 часа ${nf(u.ComputeHours)} из ${lim(q.CPUHours)}.`;
  }
  return 'Действия администратора и отклонённые попытки входа, сначала новые.';
}
function render() {
  if (!seen) return;
  if (role === 'tenant') {
    const c = tally();
    $('navJobs').textContent = c.running + c.pending || '';
    $('lede').innerHTML = lede();
    if (view === 'jobs') renderJobs(c);
    if (view === 'new') renderNew();
    if (view === 'hosting') renderHosting();
    if (view === 'storage') renderStorage();
    if (view === 'account') renderAccount();
    if (view === 'nodes') renderNodes();
    if (view === 'users') renderUsers();
    if (view === 'settings') renderSettings();
    $('navNodes').textContent = may('devices.view') ? data.Nodes.length || '' : '';
    $('navUsers').textContent = may('users.view') ? data.Hosting?.Tenants?.length || '' : '';
    markSelected();
    return;
  }
  const c = tally();
  $('navJobs').textContent = c.running + c.pending || '';
  $('navNodes').textContent = data.Nodes.length || '';
  $('lede').innerHTML = lede();
  if (view === 'home') renderHome(c);
  if (view === 'jobs') renderJobs(c);
  if (view === 'new') renderNew();
  if (view === 'nodes') renderNodes();
  if (view === 'hosting') renderHosting();
  if (view === 'users') renderUsers();
  if (view === 'storage') renderStorage();
  if (view === 'settings') renderSettings();
  $('navUsers').textContent = data.Hosting?.Tenants?.length || '';
  markSelected();
  maybeWizard();
}
const rank = (j) => ({ running: 0, pending: 1 })[j.State] ?? 2;
// ownerName0 names a user by ID, or returns '' when the ID is no user's.
const ownerName0 = (id) => data.Hosting?.Tenants?.find((t) => t.ID === id)?.Name || '';
const ownerName = (id) => data.Hosting?.Tenants?.find((t) => t.ID === id)?.Name || 'пользователь';
document.addEventListener('change', async (e) => {
  const c = e.target.closest('[data-diskcrypt]');
  if (!c) return;
  try {
    await api('hosting/admin', { Action: 'require-disk-crypt', Shared: c.checked });
    toast(c.checked ? 'Код будет выполняться только на устройствах с зашифрованным диском' : 'Код может выполняться на любых устройствах');
  } catch (err) {
    c.checked = !c.checked;
    fail(err);
  }
});
// machineGroups lists computers with two or more agents online. A group is
// called by the administrator's name for the computer, else by its number.
const groupHues = [222, 300, 182, 325, 268, 196];
function machineGroups() {
  const by = Map.groupBy(
    data.Nodes.filter((n) => n.Machine),
    (n) => n.Machine,
  );
  let i = 0;
  return [...by]
    .filter(([, nodes]) => nodes.length > 1)
    .map(([key, nodes]) => ({ key, nodes: nodes.toSorted((a, b) => a.Name.localeCompare(b.Name)) }))
    .sort((a, b) => a.nodes[0].Name.localeCompare(b.nodes[0].Name))
    .map((g, at) => ({ ...g, hue: groupHues[at % groupHues.length], name: g.key.startsWith('label:') ? g.key.slice(6) : `Группа ${++i}` }));
}
// groupTag marks a device that shares its computer with other agents.
function groupTag(n, groups = machineGroups()) {
  const g = groups.find((x) => x.key === n.Machine);
  return g ? `<span class="groupTag" style="--h:${g.hue}" title="На одном компьютере: ${esc(g.nodes.map((x) => x.Name).join(', '))}">${esc(g.name)}</span>` : '';
}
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
const lowerFirst = (s) => s[0].toLowerCase() + s.slice(1);
const nodeState = (n) => (n.Paused ? 'paused' : n.Running ? 'busy' : 'idle');
const nodeLabel = (n) =>
  n.Paused ? 'Пауза' : n.Running ? count(n.Tasks?.length || 0, 'задача', 'задачи', 'задач') : 'Свободно';
// stateText is the state inside a line of text; a pause stands out.
const stateText = (n) => (n.Paused ? '<span class="warnTag">пауза</span>' + (n.Tasks?.length ? `, завершает ${count(n.Tasks.length, 'задачу', 'задачи', 'задач')}` : '') : nodeLabel(n).toLowerCase());
// outdated tells an agent built before Main; it lacks newer abilities.
const outdated = (n) => {
  const build = data.AgentBuilds?.[`${n.OS}-${n.Arch || 'amd64'}`];
  return n.Version !== data.Version || (n.Level || 0) < (data.AgentLevel || 0) || !!(n.Build && build && n.Build !== build);
};
// autoUpdates tells an outdated agent that will update itself.
const autoUpdates = (n) => (n.Level || 0) >= 8 && !n.NoUpdate && data.Settings?.AgentUpdates !== false;
const osName = (os) => ({ windows: 'Windows', linux: 'Linux', darwin: 'macOS', android: 'Android', browser: 'Браузер' })[os] || os;
function meters(n) {
  const tasks = n.Tasks || [];
  const cpu = tasks.map((t) => ({ id: t.ID, svc: t.Service, name: (t.Service ? 'Сервис ' : '') + (t.Name || 'Задача'), v: t.CPU, gpu: t.GPU, label: t.CPU + ' CPU' }));
  const mem = tasks.map((t) => ({ id: t.ID, svc: t.Service, name: (t.Service ? 'Сервис ' : '') + (t.Name || 'Задача'), v: t.MiB, label: mib(t.MiB) }));
  return `<div class="meters">${track(n.Total.CPU, cpu, n.UsedCPU, 'cpu', true)}${track(n.Total.MiB, mem, null, 'mem')}</div>`;
}
function lanes(ns) {
  if (!ns.length)
    return `<div class="empty"><p>Устройств пока нет.</p><p><button class="link" data-pair>Подключить устройство</button></p></div>`;
  const groups = machineGroups();
  const place = (n) => (groups.findIndex((g) => g.key === n.Machine) + 1 || groups.length + 1);
  return ns
    .toSorted((a, b) => place(a) - place(b))
    .map(
      (n) => `<div class="lane" data-node="${esc(n.Name)}" role="button" tabindex="0" data-focus="lane-${esc(n.Name)}" aria-label="${esc(n.Name)}">
  <div class="who" title="${esc(n.Name)}"><b><i class="dot ${nodeState(n)}"></i><span>${esc(n.Name)}</span></b><div class="sub"><small>${esc(osName(n.OS))}, ${stateText(n)}</small>${groupTag(n, groups)}</div></div>
  ${meters(n)}
  <div class="nums"><b>${nf(n.UsedCPU)} / ${n.Total.CPU} CPU</b><span>${mib(n.UsedMiB)} / ${mib(n.Total.MiB)}</span>${n.GPUMiB ? `<span title="Видеопамять">видео ${mib(n.GPUUsedMiB)} / ${mib(n.GPUMiB)}</span>` : ''}</div>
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
  disk: { pick: (h) => h.UsedDiskMiB || 0, max: (h) => h.DiskMiB || 0, fmt: (v) => gib(v) },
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
  // Disk: what tasks, project copies and stored chunks take of the space
  // the devices offer; the volumes' real free space is shown too.
  const diskTotal = data.Nodes.reduce((s, n) => s + (n.DiskMiB || 0), 0);
  const diskUsed = data.Nodes.reduce((s, n) => s + (n.DiskHeld || 0), 0);
  // Agents of one computer share its disks: count each computer once.
  const perMachine = new Map();
  for (const n of data.Nodes) perMachine.set(n.Machine || n.Name, Math.max(perMachine.get(n.Machine || n.Name) || 0, n.FreeDiskMiB || 0));
  const volFree = [...perMachine.values()].reduce((s, v) => s + v, 0);
  const stored = (data.Storage?.Devices || []).reduce((s, d) => s + (d.StoredMiB || 0), 0);
  const [dv, du] = gib(diskUsed).split(' ');
  const diskNote = diskTotal
    ? `${stored ? `хранилище ${gib(stored)}, ` : ''}свободно на дисках ${gib(volFree)}`
    : 'Устройства не сообщают сведения о диске';
  return [
    tile('cpu', 'Нагрузка процессоров', nf(t.usedCPU), `из ${nf(t.cpu, 0)} CPU`, t.cpu ? `${pct}%, свободно для задач ${nf(t.freeCPU, 0)} CPU` : 'Нет устройств', spark(pts('cpu'), peak('cpu'), 'cpu')),
    tile('mem', 'Память агентов', mv, `${mu} из ${mib(t.mem)}`, 'Фактическое потребление на устройствах', spark(pts('mem'), peak('mem'), 'mem')),
    tile('disk', 'Диск', dv, `${du} из ${gib(diskTotal)}`, diskNote, spark(pts('disk'), peak('disk'), 'disk')),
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

// attentionItems lists everything that needs the administrator; the
// overview shows the first few and the header opens the rest.
const attentionShown = 4;
function attentionItems() {
  const items = [];
  const add = (level, title, text, attrs, action) => items.push({ level, title, text, attrs, action });
  const day = data.Jobs.filter((j) => j.State === 'failed' && now() / 1000 - j.Finished < 86400).sort((a, b) => b.Finished - a.Finished);
  for (const j of day) add('bad', 'Ошибка: ' + jobName(j), (j.Error || '').split('\n')[0], `data-open="${j.ID}"`, 'Открыть');
  for (const j of data.Jobs.filter((j) => j.State === 'pending' && !j.Running)) {
    const w = why(groupNeed(j));
    if (w.blocked) add('warn', 'Не запустится: ' + jobName(j), w.text, `data-open="${j.ID}"`, 'Открыть');
  }
  const md = data.MainDisk;
  if (md?.Total && md.Free < Math.max(5120, md.Total / 20))
    add('bad', 'На Main заканчивается место', `Свободно ${gib(md.Free)} из ${gib(md.Total)}. Удалите старые задачи и результаты, иначе Main перестанет принимать данные.`, 'data-go="jobs"', 'Задачи');
  for (const n of data.Nodes.filter((n) => n.DiskMiB && n.FreeDiskMiB < Math.max(2048, n.DiskMiB / 20)))
    add('warn', `На ${n.Name} недостаточно места на диске`, `Свободно ${gib(n.FreeDiskMiB)}. Задачи, требующие дискового пространства, на это устройство не направляются.`, `data-agent-settings="${esc(n.Name)}"`, 'Настройки');
  // A computer whose agents are all in one state takes one line.
  const groups = machineGroups();
  const whole = (f) => groups.filter((g) => g.nodes.every(f));
  const rest = (gs) => data.Nodes.filter((n) => !gs.some((g) => g.nodes.includes(n)));
  const pausedGroups = whole((n) => n.Paused);
  for (const g of pausedGroups)
    add('warn', `${g.name} на паузе`, `Новые задачи не направляются ни одному из ${count(g.nodes.length, 'агента', 'агентов', 'агентов')} этого компьютера.`, `data-gop="resume" data-gkey="${esc(g.key)}"`, 'Возобновить');
  // Storage moved away for good is a finished job, not a problem.
  const out = (n) => {
    const s = storeState(storeOf(n.Name));
    return s?.kind === 'empty' ? null : s;
  };
  const outGroups = whole(out);
  for (const g of outGroups)
    for (const s of groupStatuses(g).filter((s) => s.kind && s.kind !== 'empty')) add(s.tone === 'bad' ? 'bad' : s.kind === 'rest' ? 'warn' : 'info', `${g.name}: ${lowerFirst(s.text)}`, s.title + '.', `data-gop="return" data-gkey="${esc(g.key)}"`, 'Вернуть');
  for (const n of rest(outGroups).filter(out)) {
    const s = out(n);
    add(s.tone === 'bad' ? 'bad' : s.kind === 'rest' ? 'warn' : 'info', `${n.Name}: ${lowerFirst(s.text)}`, s.title + '.', 'data-go="nodes"', 'Устройства');
  }
  for (const n of rest(pausedGroups).filter((n) => n.Paused))
    add('warn', `${n.Name} на паузе`, 'Новые задачи на это устройство не направляются.', `data-do="resume" data-name="${esc(n.Name)}"`, 'Возобновить');
  for (const n of data.Nodes.filter((x) => outdated(x) && !autoUpdates(x)))
    add('info', `Агент ${n.Name} устарел`, `Агент собран раньше Main и не поддерживает часть возможностей, например хранение данных. Запустите установщик устройства ещё раз.`, `data-node="${esc(n.Name)}"`, 'Подробнее');
  for (const k of data.Keys.filter((k) => !data.Nodes.some((n) => n.Name === k)))
    add('info', `${k} не в сети`, 'Устройство выключено или потеряло связь.', 'data-go="nodes"', 'Устройства');
  return items;
}
const alertRow = (i) =>
  `<div class="alert ${i.level}"><i aria-hidden="true"></i><div><b>${esc(i.title)}</b>${i.text ? `<span>${esc(i.text)}</span>` : ''}</div><button ${i.attrs}>${i.action}</button></div>`;
function attention() {
  const items = attentionItems();
  const all = $('attnAll');
  all.hidden = items.length <= attentionShown;
  all.textContent = `Все (${items.length})`;
  if (!items.length) return `<div class="calm">${icon('check', 20)}<div><b>Замечаний нет</b><span>Ошибок нет, устройства и задачи в порядке.</span></div></div>`;
  return items.slice(0, attentionShown).map(alertRow).join('');
}
document.addEventListener('click', (e) => {
  if (e.target.closest('#attnAll')) {
    modal('Требует внимания', `<div class="attention" id="attnFull">${attentionItems().map(alertRow).join('')}</div>`);
    // An action in the list leaves the list.
    $('attnFull').addEventListener('click', (ev) => ev.target.closest('button') && closeLayer($('modal')), { capture: true });
  }
});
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
      : `<small>${jobSize(j)}</small>`;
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
    [data.Jobs.length > 0, 'Запустите тестовую задачу', 'Расчёт числа π позволяет проверить распределение задач по устройствам.', '<a class="button" href="#new/check">Проверить кластер</a>'],
    [data.Jobs.some((j) => j.State === 'done'), 'Ознакомьтесь с результатом', 'Результат доступен в карточке завершённой задачи.', ''],
  ];
  return `<div class="head"><h2>Начало работы</h2><button type="button" class="ghost" data-hidestart>Скрыть</button></div><ol>${steps
    .map(
      ([ok, t, d, b], i) =>
        `<li class="${ok ? 'ok' : ''}"><span class="n">${ok ? icon('check', 16) : i + 1}</span><div><b>${t}</b><span>${d}</span></div>${ok ? '' : b}</li>`,
    )
    .join('')}</ol>`;
}
function renderHome(c) {
  // Main remembers that the first steps are behind, whatever happens to the
  // history of tasks.
  const fresh = !data.Settings?.Onboarded;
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
      `<p class="quiet">Задачи не выполняются. <button class="link" data-create>Запустить задачу</button></p>`) +
      (c.pending ? `<button class="ghost queued" data-status="pending">${count(c.pending, 'задача ждёт', 'задачи ждут', 'задач ждут')} в очереди</button>` : ''),
  );
  const done = data.Jobs.filter((j) => j.Finished && ['done', 'failed', 'cancelled'].includes(j.State))
    .sort((a, b) => b.Finished - a.Finished)
    .slice(0, 6);
  put($('recent'), done.map((j) => feedRow(j, false)).join('') || '<p class="quiet">Завершённых задач пока нет.</p>');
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
// jobSize: what one run takes, and how many runs there are.
const jobSize = (j) => `${j.Plan ? `${j.Plan.Parts} × ` : ''}${j.Plan ? j.Plan.PartCPU || 1 : j.CPU} CPU, ${mib(j.Plan ? j.Plan.PartMiB : j.MiB)}${j.GPU ? `, видео ${j.GPUMiB ? mib(j.GPUMiB) : 'карта'}` : ''}`;
const prio = (p) => (p > 0 ? `<span class="prio up">+${p}</span>` : p < 0 ? `<span class="prio low">−${-p}</span>` : '<span class="muted">—</span>');
function rows(list, full) {
  if (!list.length)
    return `<tr><td colspan="7" class="empty">${
      data.Jobs.length
        ? 'Совпадений не найдено. <button class="link" data-reset>Сбросить фильтр</button>'
        : 'Задач пока нет. <button class="link" data-create>Создать первую</button>'
    }</td></tr>`;
  return list
    .map((j) => {
      const running = j.State === 'running';
      const fresh = seen && !seen.has(j.ID) ? ' fresh' : '';
      return `<tr data-job="${j.ID}" class="${fresh}" tabindex="0" data-focus="job-${j.ID}">
<td><div class="task"><span class="kind${running ? ' tint' : ''}" ${running ? `style="--h:${hue(j.ID)};color:#fff"` : ''}>${icon(kindIcon(j), 16)}</span><div><b>${esc(jobName(j))}</b><small>${j.Owner && j.Owner !== me().ID && may('tasks.view') ? `<span class="ownerTag">${esc(ownerName(j.Owner))}</span> ` : ''}${esc(j.Profile || kinds[j.Kind] || '')}${j.Plan ? ', ' + count(j.Plan.Parts, 'часть', 'части', 'частей') : ''}</small></div></div></td>
<td>${stateCell(j)}</td>
<td data-label="Устройство:">${where(j)}</td>
<td data-label="Ресурсы:">${jobSize(j)}${j.DiskMiB ? ', диск ' + gib(j.DiskMiB) : ''}</td>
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
// usageRow is one resource of a device: what is in use of what it offers.
function usageRow(label, used, total, f, note = '') {
  const pct = total ? Math.min(100, (100 * used) / total) : 0;
  return `<div class="res"><span>${label}</span><div class="track thin" role="img" aria-label="${label}: ${Math.round(pct)}%"><span class="seg ${pct > 90 ? 'hot' : ''}" style="left:0;width:${pct}%;--h:222"></span></div><b>${f(used)} <small>из ${f(total)}</small></b>${note ? `<small class="note">${note}</small>` : ''}</div>`;
}
function deviceResources(n) {
  const cpu = (v) => nf(v),
    held = (n.DiskMiB || 0) - diskFree(n);
  return `<div class="resources">${usageRow('Процессор', n.UsedCPU, n.Total.CPU, (v) => cpu(v) + ' CPU')}${usageRow('Память', n.UsedMiB, n.Total.MiB, mib)}${n.DiskMiB ? usageRow('Диск', Math.max(0, held), n.DiskMiB, gib) : ''}${
    n.GPUFound || n.GPU
      ? n.GPUMiB
        ? usageRow('Видеопамять', n.GPUUsedMiB, n.GPUMiB, mib, `${esc(n.GPUFound || n.GPU)}${n.GPU ? (n.GPUHeldMiB ? `, задачам отдано ${mib(n.GPUHeldMiB)}` : '') : ', не разрешена для задач'}`)
        : `<div class="res"><span>Видеокарта</span><b class="wide">${esc(n.GPU || n.GPUFound)}</b></div>`
      : ''
  }</div>`;
}
const canDo = (n) =>
  [
    [n.Code, 'Свой код'],
    [n.Builders?.length, 'Docker'],
    [n.GPU, 'Видеокарта'],
    [n.Hosting, 'Хостинг'],
    [n.DiskMiB && !storeState(storeOf(n.Name)), 'Хранение'],
    [n.Profiles?.length, 'Готовые программы'],
  ]
    .filter(([on]) => on)
    .map(([, t]) => `<span class="chipTag">${t}</span>`)
    .join('') + [storeState(storeOf(n.Name))].filter(Boolean).map(statusTag).join('');
function renderNodes() {
  const groups = machineGroups();
  const card = (n) => `<article class="devCard">
  <header><i class="dot ${nodeState(n)}"></i><div><h2 title="${esc(n.Name)}">${esc(n.Name)}</h2><small>${esc(osName(n.OS))}, ${stateText(n)}${outdated(n) ? (autoUpdates(n) ? ', <span class="muted" title="Когда на нём не будет задач">агент обновится сам</span>' : ` <span class="warnTag" title="${esc(n.NoUpdate || 'Запустите установщик устройства ещё раз')}">обновите агент</span>`) : ''}</small></div>
  <button class="ghost icon" data-do="${n.Paused ? 'resume' : 'pause'}" data-name="${esc(n.Name)}" data-focus="p-${esc(n.Name)}" title="${n.Paused ? 'Снова выдавать задачи' : 'Пауза: не выдавать новые задачи, текущие доработают'}" aria-label="${n.Paused ? 'Возобновить' : 'Пауза'}">${icon(n.Paused ? 'play' : 'pause', 16)}</button></header>
  ${deviceResources(n)}
  <div class="caps">${canDo(n)}</div>
  <footer><button data-node="${esc(n.Name)}">Подробнее</button><button class="ghost" data-agent-settings="${esc(n.Name)}">${icon('settings', 16)}Настроить</button><label class="check" title="Выполнять задачи и проекты приглашённых пользователей"><input type="checkbox" data-share="${esc(n.Name)}" ${n.Shared ? 'checked' : ''}>Для пользователей</label></footer>
</article>`;
  const grouped = groups
    .map(
      (g) => `<section class="devGroup" style="--h:${g.hue}" aria-label="${esc(g.name)}">
<header><div><div class="titleRow"><h2>${esc(g.name)}</h2>${groupStatuses(g).map(statusTag).join('')}</div><small>${groupSummary(g)}</small></div>${groupOps(g)}</header>
<div class="devCards">${g.nodes.map(card).join('')}</div></section>`,
    )
    .join('');
  const single = data.Nodes.filter((n) => !groups.some((g) => g.key === n.Machine));
  put(
    $('nodeList'),
    data.Nodes.length
      ? grouped + single.map(card).join('')
      : lanes([]),
  );
  for (const c of document.querySelectorAll('[data-gshare]')) c.indeterminate = c.dataset.mixed === '1';
  put(
    $('keyList'),
    data.Keys.map((k) => {
      const online = data.Nodes.some((n) => n.Name === k);
      return `<div class="key">${icon('key')}<b>${esc(k)}</b><span>${online ? 'В сети' : 'Не в сети'}</span><button class="ghost danger" data-do="revoke" data-name="${esc(k)}">Отозвать</button></div>`;
    })
      .concat(
        (data.JoinTokens || []).map((t) => {
          const devices = t.Devices || [],
            online = devices.filter((d) => data.Nodes.some((n) => n.Name === d)).length;
          return `<div class="key" title="${esc(devices.join(', '))}">${icon('users')}<b>${esc(t.Name)}</b><span>Общий токен, ${devices.length ? `в сети ${online} из ${devices.length}` : 'устройств пока нет'}</span><button class="ghost danger" data-do="join-revoke" data-name="${esc(t.Name)}">Отозвать</button></div>`;
        }),
      )
      .join('') || '<p class="empty">Ключей пока нет: они появляются при подключении устройств.</p>',
  );
}
// Managing all agents of one computer together
// storeState tells what the storage of a device does when it is not simply on.
const untilText = (t) => {
  const d = new Date(t * 1000);
  const today = d.toDateString() === new Date().toDateString();
  return 'до ' + d.toLocaleString('ru-RU', today ? { hour: '2-digit', minute: '2-digit' } : { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' });
};
const storeOf = (name) => (data.Storage?.Devices || []).find((d) => d.Name === name);
function storeState(d) {
  if (!d) return null;
  if (d.Maintenance)
    return { kind: 'rest', tone: 'warn', text: 'Хранение приостановлено' + (d.MaintenanceUntil ? ' ' + untilText(d.MaintenanceUntil) : ''), title: 'Данные остаются на месте, новые сюда не записываются' };
  if (!d.Draining) return null;
  if (d.Blocked) return { kind: 'blocked', tone: 'bad', text: 'Некуда перенести данные', title: 'Подключите другой компьютер или бакет S3. Единственные копии не удаляются' };
  const left = d.StoredMiB + d.UnknownMiB;
  if (left || d.Files || d.Unknown) return { kind: 'drain', tone: 'busy', text: 'Данные переносятся' + (left ? ', осталось ' + gib(left) : ''), title: 'Не отключайте устройство, пока перенос не закончится' };
  return { kind: 'empty', tone: 'ok', text: 'Выведено из хранения', title: 'Данных хранилища здесь не осталось. Если нет задач и сайтов, устройство можно отключать' };
}
const statusTag = (s) => `<span class="statusTag ${s.tone}" title="${esc(s.title || '')}">${esc(s.text)}</span>`;
// groupStatuses sums up the agents: a state all of them share is named as is,
// otherwise with the number of agents in it.
function groupStatuses(g) {
  const total = g.nodes.length,
    paused = g.nodes.filter((n) => n.Paused).length,
    tasks = g.nodes.reduce((s, n) => s + (n.Tasks?.length || 0), 0);
  const list = [];
  if (tasks) list.push({ tone: 'busy', text: count(tasks, 'задача', 'задачи', 'задач') + ' в работе', title: 'Задачи и сайты на всех агентах группы' });
  if (paused) list.push({ tone: 'warn', text: paused === total ? 'Пауза' : `На паузе ${paused} из ${total}`, title: 'Новые задачи не выдаются: ' + g.nodes.filter((n) => n.Paused).map((n) => n.Name).join(', ') });
  if (!list.length) list.push({ tone: 'ok', text: 'Свободно', title: 'Готово принимать задачи' });
  const stores = groupStores(g);
  const by = Map.groupBy(stores.map((d) => ({ d, s: storeState(d) })).filter((x) => x.s), (x) => x.s.kind);
  for (const [kind, xs] of by) {
    const left = xs.reduce((s, x) => s + x.d.StoredMiB + x.d.UnknownMiB, 0);
    const same = xs.every((x) => x.s.text === xs[0].s.text);
    const text = kind === 'drain' ? 'Данные переносятся' + (left ? ', осталось ' + gib(left) : '') : same ? xs[0].s.text : 'Хранение приостановлено';
    const part = xs.length < stores.length ? ` (${xs.length} из ${stores.length})` : '';
    list.push({ ...xs[0].s, text: text + part, title: xs[0].s.title + '. Агенты: ' + xs.map((x) => x.d.Name).join(', ') });
  }
  return list;
}
function groupSummary(g) {
  const sum = (f) => g.nodes.reduce((s, n) => s + f(n), 0);
  return `${count(g.nodes.length, 'агент', 'агента', 'агентов')} на одном компьютере, ${nf(sum((n) => n.UsedCPU))} из ${sum((n) => n.Total.CPU)} CPU, ${mib(sum((n) => n.UsedMiB))} из ${mib(sum((n) => n.Total.MiB))}`;
}
const groupStores = (g) => (data.Storage?.Devices || []).filter((d) => g.nodes.some((n) => n.Name === d.Name));
function groupOps(g) {
  const paused = g.nodes.filter((n) => n.Paused).length,
    shared = g.nodes.filter((n) => n.Shared).length;
  const stores = groupStores(g),
    resting = stores.filter((d) => d.Draining || d.Maintenance).length;
  const btn = (op, ic, text, title) => `<button class="ghost" data-gop="${op}" data-gkey="${esc(g.key)}" data-focus="g-${op}-${esc(g.key)}" title="${title}">${icon(ic, 16)}${text}</button>`;
  return `<div class="groupOps"><label class="check" title="Выполнять на всей группе задачи и проекты приглашённых пользователей"><input type="checkbox" data-gshare="${esc(g.key)}" data-focus="gs-${esc(g.key)}" data-mixed="${shared && shared < g.nodes.length ? 1 : 0}" ${shared === g.nodes.length ? 'checked' : ''}>Для пользователей</label>
${paused ? btn('resume', 'play', 'Возобновить', 'Снова выдавать задачи всем агентам группы') : ''}${paused === g.nodes.length ? '' : btn('pause', 'pause', 'Пауза', 'Не выдавать новые задачи всей группе, текущие доработают')}
${resting ? btn('return', 'repeat', 'Вернуть хранение', 'Снова хранить данные на этом компьютере') : ''}${resting === stores.length ? '' : btn('store', 'storage', 'Хранение…', 'Приостановить хранение данных на этом компьютере или очистить его')}
${btn('settings', 'settings', 'Настроить', 'Название, метки и возможности всей группы')}</div>`;
}
const groupByKey = (key) => {
  const g = machineGroups().find((x) => x.key === key);
  if (!g) throw Error('Состав группы изменился. Повторите действие.');
  return g;
};
const groupAct = (g, Op, props = {}) => act('group', { Group: { Names: g.nodes.map((n) => n.Name), Op, ...props } });
async function groupClick(op, key) {
  const g = groupByKey(key);
  if (op === 'settings') return groupSettings(g);
  if (op === 'store') return outDialog(g.name, '', g);
  await groupAct(g, op);
  toast({ pause: 'Выдача задач группе приостановлена', resume: 'Выдача задач группе возобновлена', return: 'Компьютер снова хранит данные' }[op]);
}
document.addEventListener('change', async (e) => {
  const c = e.target.closest('[data-gshare]');
  if (!c) return;
  const on = c.checked;
  try {
    await groupAct(groupByKey(c.dataset.gshare), on ? 'share' : 'unshare');
    toast(on ? 'Группа открыта для пользователей' : 'Группа закрыта для пользователей, их проекты будут перенесены');
  } catch (err) {
    c.checked = !on;
    fail(err);
  }
});
function groupSettings(g) {
  const names = g.nodes.map((n) => n.Name);
  const set = g.nodes.map((n) => data.Agents?.[n.Name] || {});
  const label = g.key.startsWith('label:') ? g.key.slice(6) : '';
  const common = (set[0].Labels || []).filter((l) => set.every((s) => (s.Labels || []).includes(l)));
  // A switch with different values stays empty and changes nothing.
  const row = (id, field, title, hint, can) => {
    const able = g.nodes.filter(can);
    const values = new Set(set.filter((_, i) => can(g.nodes[i])).map((s) => s[field] || ''));
    const cur = values.size === 1 ? [...values][0] : null;
    const note = !able.length
      ? '<span class="warnText">Недоступно: не разрешено при запуске агентов</span>'
      : hint + (able.length < g.nodes.length ? ` Доступно: ${esc(able.map((n) => n.Name).join(', '))}.` : '') + (cur === null ? ' <span class="warnText">Сейчас у агентов по-разному; без выбора так и останется.</span>' : '');
    return setRow(title, note, triSwitch(id, cur, able.length > 0));
  };
  formModal(
    label ? `Группа «${label}»` : g.name,
    `<form class="devSet">
<div class="devHead"><span>${icon('devices', 16)}${esc(names.join(', '))}</span></div>
<section class="setSection"><header><h2>Группа</h2></header><div class="setRows">
${setRow('Название', 'Видно на теге у каждого агента. Пустое поле — группа определяется по оборудованию. Агенты не в сети название не получат.', `<input id="gName" maxlength="64" value="${esc(label)}" placeholder="${label ? 'Автоматически' : esc(g.name)}" autocomplete="off">`, 'gName')}
${setRow('Метки', 'Общие для всех агентов: задачу с такой меткой можно направить на этот компьютер. Собственные метки агентов не меняются.', `<input id="gLabels" value="${esc(common.join(', '))}" placeholder="ssd, fast-net" autocomplete="off">`, 'gLabels')}
</div></section>
<section class="setSection"><header><h2>Возможности</h2><p>Процессор, память и диск задаются у каждого агента отдельно.</p></header><div class="setRows">
${row('gCode', 'Code', 'Собственный код', 'Программы, скрипты и сборки проектов.', (n) => n.CanCode)}
${row('gHosting', 'Hosting', 'Хостинг', 'Копии сайтов и приложений.', (n) => n.CanHosting)}
${row('gGPU', 'GPU', 'Видеокарта', 'Задачи с видеокартой.', (n) => !!n.GPUName)}
</div></section>
<div class="devActions"><span class="grow"></span><button class="primary">Сохранить для ${count(names.length, 'агента', 'агентов', 'агентов')}</button></div></form>`,
    async () => {
      const name = $('gName').value.trim();
      if (name && name !== label && data.Nodes.some((n) => n.Machine === 'label:' + name && !names.includes(n.Name))) throw Error('Так уже назван другой компьютер. Выберите другое название.');
      const labels = $('gLabels').value.split(',').map((x) => x.trim()).filter(Boolean);
      const pick = (id) => $('modal').querySelector(`input[name=${id}]:checked:not(:disabled)`)?.value;
      await groupAct(g, 'configure', {
        Machine: name === label ? undefined : name,
        Code: pick('gCode'),
        Hosting: pick('gHosting'),
        GPU: pick('gGPU'),
        AddLabels: labels.filter((l) => !common.includes(l)),
        DropLabels: common.filter((l) => !labels.includes(l)),
      });
      toast('Настройки отправлены всем агентам группы');
      closeLayer($('modal'));
    },
  );
}
function markSelected() {
  const id = sheetState?.type === 'job' ? sheetState.id : null;
  for (const tr of document.querySelectorAll('tr[data-job]')) tr.classList.toggle('selected', tr.dataset.job === id);
}
setInterval(() => {
  for (const el of document.querySelectorAll('[data-since]')) el.textContent = span(now() / 1000 - +el.dataset.since);
}, 1000);

const auditDetail = (s) => s.replace(/^(pi|wasm|local|program|grep|image)\b/, (k) => kinds[k].toLowerCase()).replace(/кусков/g, 'частей');
// auditTarget shows a name; an identifier only when there is nothing else.
const auditTarget = (e) => {
  const id = e.Target || '';
  const name = e.Name || ownerName0(id) || data.Jobs.find((j) => j.ID === id)?.Name || hs().Projects?.find((p) => p.ID === id)?.Name || data.Storage?.Files?.find((f) => f.ID === id)?.Name;
  return name ? `<span title="${esc(id)}">${esc(name)}</span>` : /^[A-Z0-9]{26}$/.test(id) ? `<span class="muted" title="${esc(id)}">${id.slice(0, 8)}…</span>` : esc(id);
};
async function loadAudit() {
  try {
    const list = await act('audit');
    put(
      $('auditList'),
      list
        .map(
          (e) =>
            `<tr><td class="nowrap">${stamp(e.Time)}</td><td>${e.By ? esc(e.By) : ['denied', 'join', 'join-denied'].includes(e.Action) ? '<span class="muted">—</span>' : 'владелец'}</td><td>${esc(audits[e.Action] || e.Action)}</td><td>${auditTarget(e)}${e.Detail ? `<span class="muted"> ${esc(auditDetail(e.Detail))}</span>` : ''}</td><td class="muted">${esc(e.From || '')}</td></tr>`,
        )
        .join('') || '<tr><td colspan="5" class="empty">Записи отсутствуют.</td></tr>',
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
  if (data.RequireDiskCrypt && j.Kind !== 'fetch' && j.Kind !== 'grep') {
    if (!c.some((n) => n.DiskCrypt === 'on'))
      return r('Код выполняется только на устройствах с зашифрованным диском, а у подходящих устройств диск не зашифрован. Включите BitLocker, FileVault или LUKS на устройстве либо снимите правило на вкладке «Устройства».', 'Нет устройств с шифрованием диска', true);
    c = c.filter((n) => n.DiskCrypt === 'on');
  }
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
  if (j.GPUMiB && !c.some((n) => n.GPU && n.GPUMiB >= j.GPUMiB)) return r(`Ни у одной видеокарты нет ${mib(j.GPUMiB)} памяти.`, `Нужно ${mib(j.GPUMiB)} видеопамяти`, true);
  if (j.GPU && !c.some((n) => n.GPUFree)) return r('Видеокарта занята другой задачей.', 'Видеокарта занята');
  if (j.GPUMiB && !c.some((n) => n.GPU && n.GPUMiB - Math.max(n.GPUHeldMiB, n.GPUUsedMiB) >= j.GPUMiB)) return r('Свободной видеопамяти пока не хватает.', 'Ждёт видеопамяти');
  if (j.DiskMiB && !c.some((n) => (n.DiskMiB || 0) >= j.DiskMiB))
    return r(`Ни одно устройство не отдаёт ${gib(j.DiskMiB)} диска. Увеличьте диск в настройках устройства или уменьшите запрос.`, `Нужно ${gib(j.DiskMiB)} диска`, true);
  if (j.DiskMiB && !c.some((n) => diskFree(n) >= j.DiskMiB)) return r('На подходящих устройствах в настоящее время недостаточно свободного места на диске.', 'Ждёт места на диске');
  if (!c.some((n) => n.Total.CPU >= j.CPU && n.Total.MiB >= j.MiB))
    return r('Требования задачи превышают ресурсы любого из устройств. Уменьшите лимиты или выберите распределённый режим.', 'Больше любого устройства', true);
  if (!c.some((n) => n.Free.CPU >= j.CPU && n.Free.MiB >= j.MiB))
    return r('Подходящие устройства заняты. Задача будет запущена после освобождения ресурсов.', 'Ждёт свободных ресурсов');
  return r('Задача будет передана при следующем обращении устройства к Main.', 'Ожидает запуска');
}
const groupNeed = (j) => (j.Plan ? { ...j, CPU: j.Plan.PartCPU || 1, MiB: j.Plan.PartMiB } : j);
const reason = (j) => why(j).text;
const jobStamp = (j) => j && [j.State, j.Completed, j.Failed, j.Running, j.Worker, j.Attempts, j.Priority, j.Finished].join(':') + ':' + JSON.stringify((data.Schedules || []).filter((x) => x.Job === j.ID));
const gpuText = (j) => `, видеокарта ${j.GPUMiB ? mib(j.GPUMiB) : 'целиком'}`;
let detailBusy = false;
async function openJob(id, keep = false) {
  const summary = data.Jobs.find((j) => j.ID === id);
  if (detailBusy && keep) return;
  detailBusy = true;
  try {
    const j = await act('detail', { ID: id });
    if (keep && sheetState?.id !== id) return;
    // Someone else's task with a role that only lets look.
    $('sheet').classList.toggle('foreign', role === 'tenant' && j.Owner !== me().ID && !may('tasks.manage'));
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
      html += `<div class="bigProgress ${state}"><div class="line"><strong>${pct}%</strong><span class="muted">${j.Completed} из ${j.Plan.Parts} готово${j.Failed ? `, <b class="badText">не удалось ${j.Failed}</b>` : ''}${j.Running ? `, в работе ${j.Running}` : ''}${active && eta(s) ? `, осталось ${eta(s)}` : ''}</span></div>
<span class="progress"><i style="width:${pct}%"></i></span>
<div class="parts" role="img" aria-label="Состояние частей">${items.map((p) => `<i class="${p.State}${p.Attempts ? ' retry' : ''}" title="Часть ${p.Index}: ${states[p.State]}${p.Worker ? ', ' + esc(p.Worker) : ''}${p.Attempts ? ', попыток ' + (p.Attempts + 1) : ''}${p.Error ? '\n' + esc(p.Error) : ''}"></i>`).join('')}</div>
<div class="byWorker">${[...per].map(([w, v]) => `<div><b>${esc(w)}</b><span>готово ${v.done}${v.running ? `, в работе ${v.running}` : ''}</span></div>`).join('')}</div></div>`;
    }
    if (state === 'pending') html += `<p class="fit wait">${esc(reason(j.Plan ? { ...j, CPU: 1, MiB: j.Plan.PartMiB } : j))}</p>`;
    if (j.FailedParts) html += `<p class="fit wait">Не удалось ${count(j.FailedParts, 'запуск', 'запуска', 'запусков')} из ${j.Plan.Parts}; результат собран из остальных. Первая ошибка: ${esc(j.LastError || '')}</p>`;
    if (j.LastError && active) html += `<h3>Последняя ошибка, задача повторяется</h3><pre class="bad">${esc(j.LastError)}</pre>`;
    if (j.Error) html += `<h3>Ошибка</h3><pre class="bad">${esc(j.Error)}</pre>`;
    if (j.Outputs?.length)
      html += `<h3>Файлы результата</h3><div class="tableWrap"><table class="files chunks"><tbody>${j.Outputs.slice(0, 200)
        .map((o) => `<tr data-fopen="${o.File}" tabindex="0"><td><b>${esc(o.Name)}</b>${o.Part ? `<small class="muted">часть ${o.Part}</small>` : ''}</td><td>${gib(o.Size / 1048576)}</td><td><div class="ops"><button class="ghost" data-fget="${o.File}" title="Скачать">${icon('download', 16)}</button></div></td></tr>`)
        .join('')}</tbody></table></div>${j.Outputs.length > 200 ? `<p class="hint">Показаны первые 200 из ${j.Outputs.length}; все файлы доступны на вкладке «Хранилище».</p>` : ''}`;
    const out = j.Output || (j.Pi ? String(j.Pi) : '');
    const streaming = active && ['local', 'wasm', 'program'].includes(j.Kind) && !j.Plan;
    const pre = $('output');
    const follow = !pre || pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 20;
    if (streaming)
      html += `<h3>Вывод программы</h3><pre id="output" class="log live">${esc(out.slice(-200000)) || 'Вывод пока отсутствует'}</pre>`;
    else if (out || state === 'done')
      html += `<h3>Результат</h3><pre id="output">${esc(out.slice(0, 200000)) || 'Пустой вывод'}</pre>${out.length > 200000 ? '<p class="hint">Показана начальная часть результата. Полный результат доступен для скачивания.</p>' : ''}
<div class="row"><button data-download="${j.ID}">${icon('download', 16)}Скачать</button><button data-copy="output">${icon('copy', 16)}Скопировать</button></div>`;
    if (j.Input) html += `<h3>Входные данные</h3><pre>${esc(j.Input.slice(0, 20000))}</pre>`;
    const facts = [
      ['Тип', esc(j.Profile ? `Профиль ${j.Profile}` : kinds[j.Kind])],
      j.Kind === 'program' ? ['Код', `<code>${esc(j.File)}</code>${j.Command ? `, команда <code>${esc(j.Command)}</code>` : ''}`] : null,
      j.Kind === 'image' ? ['Образ', `<code>${esc(j.Image)}</code>${j.Args?.length ? `, команда <code>${esc(j.Args.join(' '))}</code>` : ''}`] : null,
      j.Kind === 'grep' ? ['Поиск', `«${esc(j.Pattern)}», ${j.Count === 'matches' ? 'все вхождения' : 'строки с текстом'}`] : null,
      j.Dataset ? ['Файл', esc(data.Storage?.Files?.find((x) => x.ID === j.Dataset)?.Name || j.Dataset)] : null,
      j.After?.length ? ['После', j.After.map((id) => `<button class="link" data-open="${id}">${esc(jobName(data.Jobs.find((x) => x.ID === id) || { ID: id }))}</button>`).join(', ') + (j.InputFrom ? ', получает её результат' : '')] : null,
      j.Labels?.length ? ['Метки устройств', esc(j.Labels.join(', '))] : null,
      j.Env && Object.keys(j.Env).length ? ['Переменные', `<code>${esc(Object.keys(j.Env).join(', '))}</code>`] : null,
      j.Notify ? ['Уведомление', `<code>${esc(j.Notify)}</code>${j.Notified ? ', отправлено' : ''}`] : null,
      ['Ресурсы', j.Plan ? `на запуск ${j.Plan.PartCPU || 1} CPU и ${mib(j.Plan.PartMiB)}, одновременно до ${Math.min(Math.floor(j.CPU / (j.Plan.PartCPU || 1)), Math.floor(j.MiB / j.Plan.PartMiB))}${j.GPU ? gpuText(j) : ''}` : `${j.CPU} CPU, ${mib(j.MiB)}${j.GPU ? gpuText(j) : ''}`],
      j.Plan && j.Plan.Merge ? ['Объединение', merges[j.Plan.Merge]] : null,
      j.Attach?.length ? ['Приложенные файлы', j.Attach.map((a) => esc(a.Name)).slice(0, 10).join(', ') + (j.Attach.length > 10 ? ` и ещё ${j.Attach.length - 10}` : '')] : null,
      j.Packages?.length ? ['Библиотеки', esc(j.Packages.join(', '))] : null,
      ['Не дольше', span(j.Timeout || 300) + (j.Plan ? ' на запуск' : '')],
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
    html += `<h3>Параметры</h3><dl class="facts">${facts.map(([k, v]) => `<dt>${k}</dt><dd>${v}</dd>`).join('')}</dl>`;
    const scheds = (data.Schedules || []).filter((x) => x.Job === j.ID);
    html += `<h3>Расписание</h3>${
      scheds.length
        ? scheds
            .map(
              (x) =>
                `<div class="sched"><code>${esc(x.Cron)}</code><span class="muted">${x.Paused ? 'приостановлено' : `следующий запуск ${stamp(x.Next)}`}${x.Runs ? `, запусков ${x.Runs}` : ''}</span>${x.Error ? `<span class="badText">${esc(x.Error)}</span>` : ''}<span class="row" style="margin:0"><button class="ghost" data-sched="${x.Paused ? 'schedule-resume' : 'schedule-pause'}" data-sid="${x.ID}">${x.Paused ? 'Возобновить' : 'Приостановить'}</button><button class="ghost danger" data-sched="schedule-delete" data-sid="${x.ID}">Удалить</button></span></div>`,
            )
            .join('')
        : `<form id="schedForm" class="addline"><input id="schedCron" placeholder="Формат cron, например 0 3 * * *" autocomplete="off" spellcheck="false" aria-label="Расписание cron"><button>Добавить расписание</button></form>`
    }`;
    html += `<div class="actions">${active ? `<button class="danger" data-do="cancel" data-job="${j.ID}">${icon('stop', 16)}Отменить</button>` : `<button class="danger" data-do="delete" data-job="${j.ID}">${icon('trash', 16)}Удалить</button>`}${!active && j.Plan && j.Kind !== 'pi' && (j.Failed || (j.Items || []).some((p) => p.State === 'cancelled')) ? `<button data-do="repeat-failed" data-job="${j.ID}">${icon('repeat', 16)}Повторить неудачные</button>` : ''}<button data-ntedit="${j.ID}" ${['build', 'fetch'].includes(j.Kind) ? 'hidden' : ''}>${icon('settings', 16)}Изменить и запустить</button><button class="primary" data-do="repeat" data-job="${j.ID}">${icon('repeat', 16)}Повторить</button></div>`;
    sheet(jobName(j), html, { type: 'job', id, stamp: jobStamp(s), priority: j.Priority || 0, live: streaming && state === 'running' });
    const sf = $('schedForm');
    if (sf)
      sf.onsubmit = async (e) => {
        e.preventDefault();
        try {
          await act('schedule', { ID: j.ID, Cron: $('schedCron').value.trim() });
          toast('Расписание создано');
        } catch (err) {
          fail(err);
        }
      };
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
${deviceResources(n)}
<dl class="facts" style="margin-top:20px">
<dt>Свободно для задач</dt><dd>${n.Free.CPU} CPU, ${mib(n.Free.MiB)}</dd>
<dt>Компьютер</dt><dd>${groupTag(n)} ${esc(machineText(n))}</dd>
<dt>Шифрование диска</dt><dd>${{ on: 'включено', off: '<span class="warnText">выключено</span>' }[n.DiskCrypt] || 'не определено'}</dd>
<dt>Диск</dt><dd>${n.DiskMiB ? `для задач ${gib(n.DiskMiB)}, занято ${gib(n.DiskHeld || 0)}, свободно на томе ${gib(n.FreeDiskMiB || 0)}` : n.OS === 'browser' ? 'агент в браузере не использует диск' : 'агент не передаёт сведения; требуется обновление агента'}</dd>
${storeOf(n.Name) ? `<dt>Хранение</dt><dd>${storeState(storeOf(n.Name)) ? statusTag(storeState(storeOf(n.Name))) : 'включено'}</dd>` : ''}
<dt>Настройки</dt><dd>${settingsState(n)}</dd>
<dt>Видеокарта</dt><dd>${n.GPU ? `${esc(n.GPU)}${n.GPUMiB ? `, память ${mib(n.GPUMiB)}, свободно ${mib(Math.max(0, n.GPUMiB - Math.max(n.GPUUsedMiB, n.GPUHeldMiB)))}` : ''}` : n.GPUFound ? `${esc(n.GPUFound)}: задачи её не используют, агент запущен без <code>-gpu</code>` : 'нет'}</dd>
<dt>Профили</dt><dd>${esc((n.Profiles || []).join(', ')) || 'нет'}</dd>
<dt>Собственный код</dt><dd>${n.Code ? 'разрешён' : n.OS === 'browser' ? 'в браузере выполняется только WebAssembly' : 'запрещён, агент запущен без -allow-code'}</dd>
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
// triSwitch is a three-way choice: as launched, on or off; null picks none.
const triSwitch = (id, cur, can) =>
  `<span class="tri" role="radiogroup">${[
    ['', 'Как при запуске'],
    ['on', 'Вкл.'],
    ['off', 'Выкл.'],
  ]
    .map(([v, t]) => `<label><input type="radio" name="${id}" value="${v}" ${cur === v ? 'checked' : ''} ${can ? '' : 'disabled'}>${t}</label>`)
    .join('')}</span>`;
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
  const capDisk = n.CapacityDiskMiB ? Math.floor(n.CapacityDiskMiB / 1024) : 0;
  const gb = (m) => Math.round((m / 1024) * 100) / 100;
  const tri = (id, cur, can) => triSwitch(id, cur || '', can);
  const inBrowser = n.OS === 'browser';
  const ability = (id, label, can, cur, ok, why) => setRow(label, can ? ok : `<span class="warnText">Недоступно: ${why}</span>`, tri(id, cur, can));
  const state = settingsState(n);
  modal(
    'Устройство ' + name,
    `<form id="agentForm" class="devSet">
<div class="devHead"><span>${icon({ windows: 'windows', darwin: 'apple', android: 'android', browser: 'globe' }[n.OS] || 'linux', 16)}${esc(osName(n.OS))}</span><span>агент ${esc(n.Version || 'до 1.3')}</span><span class="${state.startsWith('применяются') ? 'warnText' : 'muted'}">настройки ${state}</span></div>
<section class="setSection"><header><h2>Ресурсы для кластера</h2><p>Пустое поле — значение, заданное при запуске агента.</p></header><div class="setRows">
${setRow('Процессор', `При запуске ${n.Total.CPU}, максимум ${cap.CPU}.`, unitInput('aCPU', s.CPU || '', 'CPU', `min="1" max="${cap.CPU}" placeholder="${n.Total.CPU}"`), 'aCPU')}
${setRow('Память', `При запуске ${mib(n.Total.MiB)}, максимум ${mib(cap.MiB)}.`, unitInput('aMiB', s.MiB ? gb(s.MiB) : '', 'ГиБ', `min="0.125" step="0.125" max="${gb(cap.MiB)}" placeholder="${gb(n.Total.MiB)}"`), 'aMiB')}
${setRow('Диск', capDisk ? `Общий для хранилища и задач. При запуске ${gib(n.DiskMiB || 0)}, максимум ${capDisk} ГиБ.` : n.OS === 'browser' ? 'Агент в браузере не использует диск.' : 'Агент не сообщает объём диска; требуется обновление.', unitInput('aDisk', s.DiskMiB ? Math.round(s.DiskMiB / 1024) : '', 'ГиБ', `min="0" step="1" ${capDisk ? `max="${capDisk}"` : 'disabled'} placeholder="${Math.round((n.DiskMiB || 0) / 1024)}"`), 'aDisk')}
</div></section>
<section class="setSection"><header><h2>Возможности</h2><p>Включаются только в пределах разрешений, заданных при запуске агента.</p></header><div class="setRows">
${ability('aCode', 'Собственный код', n.CanCode, s.Code, 'Программы, скрипты и сборки проектов.', inBrowser ? 'агент работает в браузере' : 'агент запущен без -allow-code')}
${ability('aHosting', 'Хостинг', n.CanHosting, s.Hosting, 'Копии сайтов и приложений; при выключении они переносятся на другие устройства.', inBrowser ? 'агент работает в браузере' : 'агент запущен без -allow-hosting')}
${ability('aGPU', 'Видеокарта', !!n.GPUName, s.GPU, esc(n.GPUName || '') + (n.GPUMiB ? ', ' + mib(n.GPUMiB) : ''), inBrowser ? 'агент работает в браузере' : n.GPUFound ? `${esc(n.GPUFound)} найдена, но агент запущен без -gpu` : 'видеокарта не обнаружена')}
</div></section>
<section class="setSection"><header><h2>Размещение</h2></header><div class="setRows">
${setRow('Для пользователей', 'Задачи, проекты и файлы приглашённых пользователей.', toggle('aShared', n.Shared, 'Для пользователей'), 'aShared')}
${setRow('Физический компьютер', `Определяется по оборудованию: ${esc(machineText(n))}. Укажите одно название для агентов одного компьютера, если оно не определилось (например, в Docker Desktop).`, `<input id="aMachine" maxlength="64" value="${esc(s.Machine || '')}" placeholder="Автоматически" autocomplete="off">`, 'aMachine')}
${setRow('Метки', 'Задачи с метками выполняются только на устройствах с ними.', `<input id="aLabels" value="${esc((s.Labels || []).join(', '))}" placeholder="ssd, fast-net" autocomplete="off">`, 'aLabels')}
</div></section>
<div class="devActions"><button type="button" class="ghost" data-agent-action="reload-profiles" title="Агент заново прочитает файл профилей программ">${icon('repeat', 16)}Перечитать профили</button><button type="button" class="ghost" data-agent-action="configure-reset">Сбросить к параметрам запуска</button><span class="grow"></span><button class="primary">Сохранить</button></div></form>`,
  );
  const f = $('agentForm');
  const send = async (action, agent) => {
    await act(action, { Name: name, Agent: agent });
    toast({ configure: 'Настройки отправлены устройству', 'configure-reset': 'Будут восстановлены параметры запуска', 'reload-profiles': 'Устройство повторно загрузит профили' }[action]);
    closeLayer($('modal'));
  };
  const pick = (id) => f.querySelector(`input[name=${id}]:checked`)?.value || '';
  f.onsubmit = async (e) => {
    e.preventDefault();
    try {
      if ($('aShared').checked !== !!n.Shared) await api('hosting/admin', { Action: 'share', Name: name, Shared: $('aShared').checked });
      await send('configure', {
        CPU: +$('aCPU').value || 0,
        MiB: $('aMiB').value ? Math.round(+$('aMiB').value * 1024) : 0,
        DiskMiB: Math.round((+$('aDisk').value || 0) * 1024),
        Code: pick('aCode'),
        Hosting: pick('aHosting'),
        GPU: pick('aGPU'),
        Machine: $('aMachine').value.trim(),
        Labels: $('aLabels').value.split(',').map((x) => x.trim()).filter(Boolean),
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
/* Pairing a device: issue a key and hand out ready-to-run commands */
// pairSteps marks the step of the pairing dialog.
const pairSteps = (n) =>
  `<ol class="steps">${['Что отдать кластеру', 'Где запустить'].map((t, i) => `<li class="${i + 1 < n ? 'done' : i + 1 === n ? 'now' : ''}"><span>${i + 1 < n ? icon('check', 14) : i + 1}</span>${t}</li>`).join('')}</ol>`;

const pairPlatforms = {
  windows: ['Windows', 'windows', '10, 11, Server'],
  macos: ['macOS', 'apple', 'Apple Silicon и Intel'],
  linux: ['Linux', 'linux', 'x86-64 и ARM64'],
  android: ['Android', 'android', 'приложение или Termux'],
  docker: ['Docker', 'docker', 'в контейнере'],
  browser: ['Браузер', 'globe', 'Chrome, Edge, Яндекс'],
};
const thisPlatform = () => {
  const ua = navigator.userAgent;
  return /Android/.test(ua) ? 'android' : /Windows/.test(ua) ? 'windows' : /Mac OS/.test(ua) ? 'macos' : 'linux';
};
function pair(o = {}) {
  modal(
    'Подключить устройство',
    `${pairSteps(1)}<form id="pairForm" class="grid">
<div class="sizeCards" role="radiogroup" aria-label="Сколько устройств подключить">${[
      ['', 'Одно устройство', 'Собственный ключ'],
      ['1', 'Несколько устройств', 'Общий токен на всех'],
    ]
      .map(([v, t, d]) => `<label><input type="radio" name="pShared" value="${v}" ${!!v === !!o.shared ? 'checked' : ''} ${o.key ? 'disabled' : ''}><span><b>${t}</b><small>${d}</small></span></label>`)
      .join('')}</div>
<label><span id="pNameLabel"></span><input id="pName" maxlength="64" required pattern="[\\p{L}0-9._\\-]{1,64}" value="${esc(o.name || '')}" ${o.key ? 'readonly' : ''} autocomplete="off"></label>
<p class="hint" id="pSharedHint" hidden>Один установщик подходит для любого числа устройств. Имя каждое получит само: от названия компьютера.</p>
<section class="pairGroup"><h4>Сколько отдать кластеру</h4>
<label class="check"><input type="checkbox" id="pMax" ${o.max === false ? '' : 'checked'}>Все ресурсы, кроме небольшого запаса для системы</label>
<div class="cols" id="pLimits" hidden><label>CPU<input id="pCPU" type="number" value="${o.cpu || 2}" min="1" max="4096"></label><label>Память, МиБ<input id="pMem" type="number" value="${o.mem || 2048}" min="128"></label></div></section>
<section class="pairGroup"><h4>Что разрешить</h4>
<label class="check"><input type="checkbox" id="pCode" ${o.code ? 'checked' : ''}>Выполнять код: программы, скрипты, сборку проектов</label>
<p class="hint" id="pCodeHint" hidden>Код работает с правами пользователя, под которым запущен агент. Включайте на устройствах, которым доверяете.</p>
<label class="check"><input type="checkbox" id="pHost" ${o.host ? 'checked' : ''}>Размещать сайты и приложения</label>
<div class="pairSub" id="pHostRow" hidden><label>Порт для прямого доступа<input id="pPort" type="number" min="1" max="65535" value="${o.port || ''}" placeholder="Необязательно: без порта трафик идёт через туннель"></label></div>
<label class="check"><input type="checkbox" id="pDocker" ${o.docker ? 'checked' : ''}>Запускать контейнеры, если установлен Docker</label>
<label class="check"><input type="checkbox" id="pGPU" ${o.gpu ? 'checked' : ''}>Использовать видеокарту NVIDIA</label></section>
<label>Папка для данных<input id="pWork" value="${esc(o.work || '')}" placeholder="По умолчанию в папке пользователя" autocomplete="off" spellcheck="false"></label>
<div class="actions"><button class="primary">Продолжить</button></div></form>`,
  );
  const f = $('pairForm');
  const shared = () => !!f.elements.pShared.value;
  const sync = () => {
    $('pNameLabel').textContent = shared() ? 'Название токена' : 'Имя устройства';
    $('pName').placeholder = shared() ? 'Например: Office' : 'Например: Home-PC';
    $('pSharedHint').hidden = !shared();
    $('pLimits').hidden = $('pMax').checked;
    $('pCodeHint').hidden = !$('pCode').checked;
    $('pHostRow').hidden = !$('pHost').checked;
  };
  f.oninput = sync;
  sync();
  if (!o.key) $('pName').focus();
  f.onsubmit = async (e) => {
    e.preventDefault();
    const btn = f.querySelector('button.primary');
    btn.disabled = true;
    try {
      const next = {
        os: o.os,
        termux: o.termux,
        key: o.key,
        name: $('pName').value.trim(),
        shared: shared(),
        max: $('pMax').checked,
        cpu: +$('pCPU').value,
        mem: +$('pMem').value,
        gpu: $('pGPU').checked,
        code: $('pCode').checked,
        host: $('pHost').checked,
        work: $('pWork').value.trim(),
        docker: $('pDocker').checked,
        port: $('pHost').checked ? +$('pPort').value || 0 : 0,
      };
      // Going back keeps the key: it belongs to the name.
      next.key ||= (await act(next.shared ? 'join-issue' : 'issue', { Name: next.name })).Token;
      showPairing(next);
    } catch (err) {
      fail(err);
    } finally {
      btn.disabled = false;
    }
  };
}

// forPlatform drops what a system cannot do and says so.
function forPlatform(o, os) {
  const out = { ...o, os },
    notes = [];
  if (o.gpu && (os === 'macos' || os === 'android')) (out.gpu = false), notes.push('Видеокарта NVIDIA здесь не используется.');
  if (o.docker && (os === 'android' || os === 'docker')) (out.docker = false), notes.push(os === 'docker' ? 'Агент в контейнере сам контейнеры не запускает.' : 'Контейнеры на Android не запускаются.');
  if (os === 'android' && o.max) Object.assign(out, { max: false, cpu: 'max', mem: 1024 }), notes.push('Android останавливает программы, которые занимают много памяти, поэтому отдаётся 1 ГиБ. Другой объём можно задать на прошлом шаге.');
  if (os === 'browser') {
    const extra = [o.code && 'код и сборки', o.host && 'сайты', o.docker && 'контейнеры', o.gpu && 'видеокарта'].filter(Boolean);
    if (extra.length) notes.push(`В браузере недоступны: ${extra.join(', ')}.`);
  }
  if (os === 'android' && !o.termux) {
    if (o.code) notes.push('Приложение запускает готовые программы и скрипты sh. Для Python и Node.js выберите Termux.');
    if (o.work) notes.push('Приложение хранит данные в своей папке.');
  }
  return [out, notes];
}

// connectLink is what the Android app and /connect read; the format is
// described in android/app/java/org/orbita/agent/Link.java.
function connectLink(o, key, base) {
  const name = btoa(String.fromCharCode(...new TextEncoder().encode(o.name))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  const flags = (o.shared ? 's' : '') + (o.code ? 'c' : '') + (o.host ? 'h' : '');
  return `${base}/connect#1.${key}.${name}.${o.max ? 'max' : o.cpu}.${o.max ? 'max' : o.mem}.${flags}.${o.port || ''}`;
}

const shq = (s) => "'" + String(s).replace(/'/g, "'\\''") + "'";
function pairingCommands(o, key) {
  const local = location.protocol === 'http:';
  const base = local ? 'http://127.0.0.1:' + location.port : location.origin;
  const args = (server, extra = '') =>
    `worker -server ${server} -name ${o.shared ? 'auto' : o.name} ${o.max ? '-cpu max -memory-mib max' : `-cpu ${o.cpu} -memory-mib ${o.mem}`}${o.gpu ? ' -gpu' : ''}${o.code ? ' -allow-code' : ''}${o.host ? ' -allow-hosting' : ''}${o.docker ? ' -allow-docker' : ''}${o.port ? ` -host-listen :${o.port}` : ''}${o.work ? ` -work-dir "${o.work.replace(/["$`\\]/g, (c) => (c === '\\' ? c : ''))}"` : ''}${extra}`;
  const ps = (s) => s.replace(/'/g, "''");
  const win = {
    script: [
      '@echo off',
      'chcp 65001 >nul',
      'rem Orbita agent. Keep this file private: it contains the key.',
      'cd /d "%~dp0"',
      'set "CLUSTER_WORKER_TOKEN=' + key + '"',
      'rem The agent is downloaded on every start, so it matches Main; the old one stays if Main cannot be reached.',
      'echo Downloading the agent from Main...',
      `powershell -NoProfile -Command "try { Invoke-WebRequest -UseBasicParsing -Headers @{Authorization='Bearer %CLUSTER_WORKER_TOKEN%'} -Uri '${base}/agent/windows-amd64' -OutFile '%~dp0cluster.new.exe'; Move-Item -Force '%~dp0cluster.new.exe' '%~dp0cluster.exe' } catch { Write-Host $_.Exception.Message }"`,
      'if not exist "%~dp0cluster.exe" (echo The agent could not be downloaded & pause & exit /b 1)',
      '"%~dp0cluster.exe" ' + args(base),
      'pause',
      '',
    ].join('\r\n'),
    oneLiner: `$env:CLUSTER_WORKER_TOKEN='${ps(key)}'; Invoke-WebRequest -UseBasicParsing -Headers @{Authorization="Bearer $env:CLUSTER_WORKER_TOKEN"} -Uri '${base}/agent/windows-amd64' -OutFile cluster.exe; .\\cluster.exe ${args(base)}`,
  };
  // One script for macOS, Linux and Termux: it picks the build for the
  // processor, keeps the key in a private file and starts with the system.
  const platform = { macos: 'darwin', android: 'android' }[o.os] || 'linux';
  const script = `#!/bin/sh
# Агент Орбиты для «${o.name}». Храните файл в секрете: в нём ${o.shared ? 'общий токен' : 'ключ устройства'}.
# Запуск: sh ${'orbita-' + o.name}.sh          установить и включить автозапуск
#         sh ${'orbita-' + o.name}.sh remove   остановить и убрать
set -eu
umask 077
DIR="$HOME/.orbita-agent"
case "$(uname -m)" in x86_64|amd64) ARCH=amd64;; aarch64|arm64) ARCH=arm64;; *) echo "Процессор $(uname -m) не поддерживается"; exit 1;; esac
${platform === 'android' ? '[ "$ARCH" = arm64 ] || { echo "Нужен телефон с 64-битным процессором ARM"; exit 1; }\n' : ''}remove() {
${
  platform === 'darwin'
    ? '  launchctl bootout "gui/$(id -u)/org.orbita.agent" 2>/dev/null || true\n  rm -f "$HOME/Library/LaunchAgents/org.orbita.agent.plist"'
    : platform === 'android'
      ? '  [ -f "$DIR/pid" ] && kill "$(cat "$DIR/pid")" 2>/dev/null || true\n  pkill -f "$DIR/agent worker" 2>/dev/null || true\n  rm -f "$HOME/.termux/boot/orbita"'
      : '  if [ "$(id -u)" = 0 ]; then systemctl disable --now orbita-agent-user 2>/dev/null || true; rm -f /etc/systemd/system/orbita-agent-user.service; else systemctl --user disable --now orbita-agent 2>/dev/null || true; rm -f "$HOME/.config/systemd/user/orbita-agent.service"; fi'
}
}
if [ "\${1:-}" = remove ]; then remove; echo "Агент остановлен. Данные остались в $DIR"; exit 0; fi
remove
mkdir -p "$DIR"
echo "Загрузка агента ($ARCH)..."
curl -fsSL -H "Authorization: Bearer ${key}" "${base}/agent/${platform}-$ARCH" -o "$DIR/agent.new"
chmod 700 "$DIR/agent.new"
mv "$DIR/agent.new" "$DIR/agent"
cat >"$DIR/run.sh" <<'ORBITA'
#!/bin/sh
export CLUSTER_WORKER_TOKEN=${shq(key)}
exec "$HOME/.orbita-agent/agent" ${args(base)}
ORBITA
chmod 700 "$DIR/run.sh"
${
  platform === 'darwin'
    ? `mkdir -p "$HOME/Library/LaunchAgents"
cat >"$HOME/Library/LaunchAgents/org.orbita.agent.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>org.orbita.agent</string>
<key>ProgramArguments</key><array><string>/bin/sh</string><string>$DIR/run.sh</string></array>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string></dict>
<key>RunAtLoad</key><true/><key>KeepAlive</key><true/>
<key>StandardOutPath</key><string>$DIR/agent.log</string><key>StandardErrorPath</key><string>$DIR/agent.log</string>
</dict></plist>
PLIST
launchctl bootstrap "gui/$(id -u)" "$HOME/Library/LaunchAgents/org.orbita.agent.plist"
echo "Готово: агент работает и запускается при входе в систему. Журнал: $DIR/agent.log"`
    : platform === 'android'
      ? `mkdir -p "$HOME/.termux/boot"
printf '#!/data/data/com.termux/files/usr/bin/sh\\ntermux-wake-lock\\nsh "%s/run.sh" >>"%s/agent.log" 2>&1 &\\necho $! >"%s/pid"\\n' "$DIR" "$DIR" "$DIR" >"$HOME/.termux/boot/orbita"
chmod 700 "$HOME/.termux/boot/orbita"
sh "$HOME/.termux/boot/orbita"
echo "Готово: агент работает в фоне. Журнал: $DIR/agent.log"
echo "Чтобы он запускался вместе с телефоном, установите приложение Termux:Boot и откройте его один раз."`
      : `if ! command -v systemctl >/dev/null || [ ! -d /run/systemd/system ]; then
  echo "systemd не найден: агент работает, пока открыт терминал."
  exec sh "$DIR/run.sh"
fi
if [ "$(id -u)" = 0 ]; then UNIT=/etc/systemd/system/orbita-agent-user.service; WANT=multi-user.target; else UNIT="$HOME/.config/systemd/user/orbita-agent.service"; WANT=default.target; mkdir -p "$HOME/.config/systemd/user"; fi
cat >"$UNIT" <<UNITFILE
[Unit]
Description=Orbita agent
After=network-online.target

[Service]
Environment=HOME=$HOME
ExecStart=/bin/sh $DIR/run.sh
Restart=always
RestartSec=5

[Install]
WantedBy=$WANT
UNITFILE
if [ "$(id -u)" = 0 ]; then systemctl daemon-reload; systemctl enable --now orbita-agent-user
else
  systemctl --user daemon-reload; systemctl --user enable --now orbita-agent
  loginctl enable-linger "$(id -un)" 2>/dev/null || echo "Агент остановится после выхода из системы. Чтобы он работал всегда: sudo loginctl enable-linger $(id -un)"
fi
echo "Готово: агент работает и запускается вместе с системой."`
}
`;
  // Pasting: the same script, without a file to carry around.
  const b64 = btoa(String.fromCharCode(...new TextEncoder().encode(script)));
  const paste = `printf %s '${b64}' | base64 -d >orbita-agent.sh && sh orbita-agent.sh`;
  const manual = [`export CLUSTER_WORKER_TOKEN=${shq(key)}`, `curl -fsSL -H "Authorization: Bearer $CLUSTER_WORKER_TOKEN" ${base}/agent/${platform}-$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/') -o orbita-agent && chmod +x orbita-agent`, './orbita-agent ' + args(base)].join('\n');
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
    `local/cluster-node:${data.Version || '1.7'} ${args(dockerServer)} -profiles /opt/orbita/docker.json`,
  ].join(' ');
  return { local, base, win, script, paste, manual, docker };
}

function showPairing(all) {
  const key = all.key;
  const os = all.os || thisPlatform();
  const [o, notes] = forPlatform(all, os);
  const c = pairingCommands(o, key);
  const link = connectLink(o, key, c.base);
  const onPhone = thisPlatform() === 'android';
  const block = (id, title, text, note = '') =>
    `<h4>${title}</h4>${note ? `<p class="hint">${note}</p>` : ''}<div class="cmdbox"><pre id="${id}" class="cmd">${esc(text)}</pre><button type="button" class="ghost icon" data-copy="${id}" title="Скопировать" aria-label="Скопировать">${icon('copy', 16)}</button></div>`;
  const unix = (where, note) => `<ol class="todo"><li><b>Скачайте установщик</b> на устройство<div class="row"><button type="button" class="primary" data-file="sh">${icon('download', 16)}Скачать установщик</button></div></li>
<li><b>${where}</b><div class="cmdbox"><pre id="unixRun" class="cmd">${esc(`sh ~/Downloads/orbita-${o.name}.sh`)}</pre><button type="button" class="ghost icon" data-copy="unixRun" aria-label="Скопировать" title="Скопировать">${icon('copy', 16)}</button></div></li></ol>
<p class="hint">${note}</p>
<details class="more"><summary>Без файла: одной командой</summary>${block('unixPaste', 'Вставьте в терминал устройства', c.paste)}${block('unixManual', 'Запустить один раз, без автозапуска', c.manual)}</details>`;
  const termux = () => `<ol class="todo"><li><b>Установите Termux</b> из <a href="https://f-droid.org/packages/com.termux/" target="_blank" rel="noopener">F-Droid</a>. Версия из Google Play не подходит.</li>
<li><b>Откройте Termux и вставьте команду</b><div class="cmdbox"><pre id="andCmd" class="cmd">${esc(`pkg install -y curl${o.code ? ' python' : ''} && ${c.paste}`)}</pre><button type="button" class="ghost icon" data-copy="andCmd" aria-label="Скопировать" title="Скопировать">${icon('copy', 16)}</button></div></li>
<li><b>Отключите для Termux экономию заряда</b> в настройках Android, иначе система остановит агент в фоне.</li></ol>
<p class="hint">Удобнее всего открыть эту панель прямо на телефоне. Для запуска вместе с телефоном поставьте Termux:Boot. Убрать агент: <code>sh orbita-agent.sh remove</code>.</p>`;
  const app = () =>
    !data.AgentBuilds?.['android-apk']
      ? '<p class="fit wait">На Main нет файла orbita.apk. Обновите комплект Орбиты или выберите Termux.</p>'
      : onPhone
        ? `<ol class="todo"><li><b>Откройте страницу подключения</b>. На ней можно скачать приложение и передать ему ключ.<div class="row"><a class="button primary" href="${esc(link)}" target="_blank" rel="noopener">Открыть</a></div></li></ol>
<p class="hint">Android 8 и новее, 64-битный процессор ARM.</p>`
        : `<div class="tfaPair"><div class="qr" id="appQR" role="img" aria-label="QR-код страницы подключения"></div>
<ol class="tfaSteps"><li><b>Отсканируйте код камерой телефона</b><span>Откроется страница Main. Код содержит ключ: не показывайте его посторонним.</span></li>
<li><b>Скачайте и установите приложение</b><span>Android попросит разрешить установку из браузера, а Play Защита может предупредить о неизвестном приложении.</span></li>
<li><b>Нажмите «Подключить» на той же странице</b><span>и разрешите приложению работать в фоне.</span></li></ol></div>
<p class="hint">Android 8 и новее, 64-битный процессор ARM. Агент работает в фоне, запускается вместе с телефоном и обновляется сам.</p>
<details class="more"><summary>Без камеры: ссылка и файл</summary>${block('appLink', 'Ссылка подключения', link, 'Откройте её на телефоне или вставьте в приложение.')}<div class="row"><button type="button" data-file="apk">${icon('download', 16)}Скачать APK</button></div></details>`;
  const panel = {
    windows: () => `<ol class="todo"><li><b>Скачайте установщик</b> на это устройство<div class="row"><button type="button" class="primary" data-file="win">${icon('download', 16)}Скачать установщик</button></div></li><li><b>Откройте его двойным щелчком.</b> Он загрузит агент с Main и подключит устройство. Окно должно оставаться открытым.</li></ol>
<details class="more"><summary>Без файла: одной командой</summary>${block('winCmd', 'PowerShell', c.win.oneLiner)}</details>`,
    macos: () => unix('Запустите его в приложении «Терминал»', 'Агент будет работать в фоне и запускаться при входе в систему. Остановить и убрать: та же команда со словом <code>remove</code> в конце.'),
    linux: () => unix('Запустите его в терминале', 'Агент станет службой systemd и будет запускаться вместе с системой. Убрать: та же команда со словом <code>remove</code> в конце.'),
    android: () => `<div class="sizeCards" role="radiogroup" aria-label="Способ установки">${[
      ['', 'Приложение', 'Файл APK, ничего вводить не нужно'],
      ['1', 'Termux', 'Командой; доступны Python и Node.js'],
    ]
      .map(([v, t, d]) => `<label><input type="radio" name="pTermux" value="${v}" ${!!v === !!o.termux ? 'checked' : ''}><span><b>${t}</b><small>${d}</small></span></label>`)
      .join('')}</div>${o.termux ? termux() : app()}`,
    docker: () => block('dockerCmd', 'Команда для устройства с Docker', c.docker, 'Образ входит в комплект Орбиты: <code>docker load -i bin/cluster-amd64.tar</code>. Контейнер запускается вместе с Docker.'),
    browser: () => `<ol class="todo"><li><b>Скачайте расширение</b> и распакуйте архив в постоянную папку<div class="row"><button type="button" class="primary" data-file="ext">${icon('download', 16)}Скачать расширение</button></div></li>
<li><b>Откройте страницу расширений</b><div class="cmdbox"><pre id="extPage" class="cmd">chrome://extensions</pre><button type="button" class="ghost icon" data-copy="extPage" aria-label="Скопировать" title="Скопировать">${icon('copy', 16)}</button></div></li>
<li><b>Включите «Режим разработчика»</b>, нажмите «Загрузить распакованное расширение» и выберите папку.</li></ol>
<p class="hint">Подходят Chrome, Edge, Яндекс Браузер, Opera и Brave на компьютере. Агент работает, пока открыт браузер, и выполняет модули WebAssembly, поиск текста и расчёт π; остальные задачи получают другие устройства. Включить и выключить агент можно по щелчку на значке расширения, лимиты меняются здесь, в настройках устройства.</p>`,
  }[o.os]();
  const other = c.local && o.os === 'android';
  modal(
    'Подключить ' + o.name,
    `${pairSteps(2)}
<div class="platforms" role="radiogroup" aria-label="Где запустить">${Object.entries(pairPlatforms)
      .map(([k, [t, ic, d]]) => `<label><input type="radio" name="pOS" value="${k}" ${k === os ? 'checked' : ''}><span>${icon(ic, 22)}<b>${t}</b><small>${d}</small></span></label>`)
      .join('')}</div>
${notes.length ? `<p class="fit wait">${notes.join(' ')}</p>` : ''}
${c.local ? `<p class="fit wait">Панель открыта по локальному адресу, поэтому подключится только этот компьютер.${o.shared ? ' Общий токен пригодится здесь лишь для нескольких агентов на нём.' : ''}${other ? ' Телефону он недоступен.' : ''} Для других устройств откройте панель по публичному адресу Main.</p>` : ''}
<div id="pairPanel" class="pairPanel">${panel}</div>
<div class="pairWait" id="pairWait"><span class="spinner" aria-hidden="true"></span>${o.shared ? 'Ждём подключения устройств' : `Ждём подключения ${esc(o.name)}`}…</div>
<details class="more"><summary>${o.shared ? 'Общий токен' : 'Ключ устройства'}</summary><p class="hint">Он уже вписан в установщик и команды. Показывается один раз.</p><div class="keyline"><pre id="secret" class="secret">${esc(key)}</pre><button type="button" class="ghost icon" data-copy="secret" title="Скопировать ключ" aria-label="Скопировать ключ">${icon('copy', 16)}</button></div></details>
<div class="actions"><button type="button" id="pBack">Назад</button><button type="button" class="primary" data-close-modal>Готово</button></div>`,
  );
  $('pBack').onclick = () => pair({ ...all, os });
  if ($('appQR'))
    act('connect-qr', { Input: link })
      .then((r) => $('appQR') && ($('appQR').innerHTML = r.QR))
      // A long name or address does not fit into the code; the link remains.
      .catch(() => $('appQR') && ($('appQR').textContent = 'Ссылка слишком длинная для QR-кода. Возьмите её ниже.'));
  for (const r of $('modalBody').querySelectorAll('[name=pTermux]'))
    r.onchange = () => (showPairing({ ...all, os, termux: !!r.value }), $('modalBody').querySelector('[name=pTermux]:checked').focus());
  for (const r of $('modalBody').querySelectorAll('[name=pOS]')) r.onchange = () => (showPairing({ ...all, os: r.value }), $('modalBody').querySelector('[name=pOS]:checked').focus());
  // The dialog notices when the agent connects.
  const watch = setInterval(() => {
    const w = $('pairWait');
    if (!w || !$('modal').open) return clearInterval(watch);
    if (o.shared) {
      // More devices may follow, so it keeps counting.
      const joined = data.JoinTokens?.find((t) => t.Name === o.name)?.Devices || [];
      const online = joined.filter((d) => data.Nodes.some((n) => n.Name === d));
      if (online.length) w.classList.add('ok'), put(w, `${icon('check', 16)}Подключено: ${online.length} (${esc(online.join(', '))})`);
    } else if (data.Nodes.some((n) => n.Name === o.name)) {
      w.classList.add('ok');
      w.innerHTML = `${icon('check', 16)}Устройство ${esc(o.name)} подключено`;
      clearInterval(watch);
    }
  }, 1000);
  const save = (name, text, type) => {
    const a = document.createElement('a');
    a.href = URL.createObjectURL(new Blob([text], { type }));
    a.download = name;
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 2000);
  };
  $('modalBody').onclick = async (e) => {
    const b = e.target.closest('button');
    if (b?.dataset.file === 'ext') {
      const q = new URLSearchParams({ server: c.base, name: o.name, ...(o.max ? {} : { cpu: o.cpu, mib: o.mem }) });
      b.disabled = true;
      try {
        const r = await fetch('/agent/browser?' + q, { headers: { Authorization: 'Bearer ' + key } });
        if (!r.ok) throw new Error(await r.text());
        save(`orbita-${o.name}-browser.zip`, await r.arrayBuffer(), 'application/zip');
      } catch (err) {
        fail(err);
      } finally {
        b.disabled = false;
      }
    }
    if (b?.dataset.file === 'apk') {
      b.disabled = true;
      try {
        const r = await fetch('/agent/android-apk', { headers: { Authorization: 'Bearer ' + key } });
        if (!r.ok) throw new Error(await r.text());
        save('orbita.apk', await r.arrayBuffer(), 'application/vnd.android.package-archive');
      } catch (err) {
        fail(err);
      } finally {
        b.disabled = false;
      }
    }
    if (b?.dataset.file === 'win') save(`orbita-${o.name}.cmd`, c.win.script, 'application/octet-stream');
    if (b?.dataset.file === 'sh') save(`orbita-${o.name}.sh`, c.script, 'text/x-sh');
  };
}

function help() {
  modal(
    'Справка',
    `<h3 style="margin-top:0">Клавиши</h3><dl class="facts"><dt><kbd>N</kbd></dt><dd>Новая задача</dd><dt><kbd>/</kbd></dt><dd>Поиск по задачам</dd><dt><kbd>1</kbd>–<kbd>8</kbd></dt><dd>Разделы</dd><dt><kbd>Esc</kbd></dt><dd>Закрыть панель</dd></dl>
<h3>Живое обновление</h3><p>Main передаёт состояние кластера при каждом изменении и не реже одного раза в две секунды. Агент считается отключённым после 30 секунд без связи; его задачи возвращаются в очередь.</p>
<h3>Дорожки устройств</h3><p>Каждая ячейка соответствует одному CPU устройства; цветом обозначены занимающие его задачи. Тонкая линия под ячейками отражает фактическую нагрузку, отдельная полоса — использование памяти.</p>
<h3>Мониторинг</h3><p>Метрики Prometheus доступны по адресу <code>/metrics</code> с заголовком <code>Authorization: Bearer</code> и ключом администратора; при включённом входе с кодом — с токеном доступа.</p>
<p class="hint">Main ${esc(data.Version || '')}, ${esc(location.host)}</p>`,
  );
}

/* Events */
$('new').onclick = () => {
  draft = freshDraft();
  createJob();
};
$('add').onclick = () => pair();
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
    $('new').onclick();
  } else if (e.key === '/') {
    e.preventDefault();
    go('jobs');
    $('query').focus();
  } else if (e.key === '?') help();
  else if (/^[1-8]$/.test(e.key) && views()[+e.key - 1]) go(views()[+e.key - 1]);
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
    if (d.gop) {
      b.disabled = true;
      try {
        return await groupClick(d.gop, d.gkey);
      } finally {
        b.disabled = false;
      }
    }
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
    if (d.sched) {
      if (d.sched === 'schedule-delete' && !(await ask('Удалить расписание?', 'Задача больше не будет повторяться. Уже выполненные запуски сохранятся.', 'Удалить'))) return;
      await act(d.sched, { ID: d.sid });
      return toast({ 'schedule-pause': 'Расписание приостановлено', 'schedule-resume': 'Расписание возобновлено', 'schedule-delete': 'Расписание удалено' }[d.sched]);
    }
    if (d.hidestart !== undefined) {
      await saveSettings({ Onboarded: true });
      return;
    }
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
        'join-revoke': ['Отозвать общий токен ' + d.name + '?', 'Все устройства, подключённые по нему, немедленно утратят доступ.', 'Отозвать'],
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
          'repeat-failed': 'Неудачные запуски поставлены в очередь',
          cancel: 'Задача отменена',
          delete: 'Задача удалена',
          revoke: 'Ключ отозван',
          'join-revoke': 'Общий токен отозван',
        }[d.do],
      );
      if (view === 'log') loadAudit();
    }
  } catch (err) {
    fail(err);
  }
});

// Startup continues in hosting.js, which knows about invited users.
