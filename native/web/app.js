'use strict';
const $ = (id) => document.getElementById(id);
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => '&#' + c.charCodeAt(0) + ';');
const states = { running: 'Выполняется', pending: 'В очереди', done: 'Готово', failed: 'Ошибка', cancelled: 'Отменена' };
const kinds = { pi: 'Расчёт π', wasm: 'WebAssembly', local: 'Профиль', program: 'Собственный код', grep: 'Поиск текста', image: 'Образ контейнера' };
const merges = { pi: 'сумма вкладов π', json: 'массив JSON', sum: 'сумма чисел', lines: 'по строкам', table: 'таблица CSV' };
const audits = {
  'work-launch': 'Запуск по описанию',
  'work-relaunch': 'Повторный запуск',
  'work-schedule': 'Новое расписание',
  'schedule-run': 'Запуск вне расписания',
  'schedule-update': 'Изменение расписания',
  'work-template-save': 'Сохранение шаблона',
  'work-template-copy': 'Копия шаблона',
  'work-template-restore': 'Восстановление версии шаблона',
  'work-template-access': 'Доступ к шаблону',
  'work-template-approve': 'Утверждение шаблона',
  'work-template-unapprove': 'Снятие утверждения шаблона',
  'work-template-delete': 'Удаление шаблона',
  'work-chain-cancel': 'Отмена цепочки',
  'work-chain-pause': 'Пауза цепочки',
  'work-chain-resume': 'Продолжение цепочки',
  'work-chain-retry': 'Повтор этапа',
  'work-chain-skip': 'Пропуск этапа',
  'work-chain-delete': 'Удаление запуска цепочки',
  'work-chain-answer': 'Решение в цепочке',
  'work-secret-save': 'Сохранение секрета',
  'work-secret-delete': 'Отзыв секрета',
  'work-rule-save': 'Правило событий',
  'work-rule-key': 'Новый ключ правила',
  'work-rule-on': 'Включение правила',
  'work-rule-off': 'Отключение правила',
  'work-rule-delete': 'Удаление правила',
  'work-project-set': 'Проект задачи',
  'work-rerun-one': 'Повтор одного запуска',
  'work-life-save': 'Правило хранения файлов',
  'work-life-run': 'Запуск правила хранения',
  'work-life-on': 'Включение правила хранения',
  'work-life-off': 'Отключение правила хранения',
  'work-life-delete': 'Удаление правила хранения',
  'work-sync-save': 'Синхронизация папки',
  'work-sync-confirm': 'Начало синхронизации',
  'work-sync-allow': 'Подтверждение удаления файлов',
  'work-sync-pause': 'Пауза синхронизации',
  'work-sync-resume': 'Продолжение синхронизации',
  'work-sync-delete': 'Удаление синхронизации',
  hold: 'Приостановка выдачи запусков',
  release: 'Продолжение выдачи запусков',
  continue: 'Продолжение с контрольной точки',
  schedule: 'Новое расписание',
  trust: 'Устройство отмечено доверенным',
  untrust: 'Снято доверие к устройству',
  'device-rules': 'Правила доступности устройства',
  bench: 'Тест производительности',
  'disk-create': 'Создание диска',
  'disk-resize': 'Размер диска',
  'disk-move': 'Перенос диска',
  'keep-backup': 'Резервная копия диска или базы',
  'keep-restore': 'Восстановление из копии',
  'keep-plan': 'Расписание копий',
  'keep-copy-delete': 'Удаление резервной копии',
  'keep-cancel': 'Отмена операции',
  'keep-delete': 'Удаление диска или базы',
  'db-create': 'Создание базы',
  'db-update': 'Настройки базы',
  'db-stop': 'Остановка базы',
  'db-start': 'Запуск базы',
  'db-password': 'Смена пароля базы',
  'compose-deploy': 'Публикация Compose',
  'project-rollout': 'Правила публикации',
  'project-attach': 'Диски и секреты проекта',
  'project-canary-start': 'Начало постепенной публикации',
  'project-canary-set': 'Доля новой версии',
  'project-canary-finish': 'Публикация новой версии целиком',
  'project-canary-abort': 'Отмена постепенной публикации',
  submit: 'Новая задача',
  cancel: 'Отмена задачи',
  delete: 'Удаление задачи',
  repeat: 'Повтор задачи',
  'repeat-failed': 'Повтор неудачных запусков',
  'notify-test': 'Проверка уведомлений',
  leader: 'Смена активного Main',
  'standby-ready': 'Резервный Main готов',
  'standby-lost': 'Резервных Main не осталось',
  'gateway-lost': 'Шлюз не отвечает',
  'gateway-back': 'Связь со шлюзом восстановлена',
  'gateway-issue': 'Новый шлюз',
  'gateway-device': 'Шлюз на устройстве',
  'gateway-revoke': 'Отзыв ключа шлюза',
  'peer-check': 'Проверка портов обмена',
  'peer-closed': 'Порт обмена закрыт',
  'peer-open': 'Порт обмена открыт',
  'mesh-lost': 'Потеря устройства, ведущего обмен задачи',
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
  'cluster-settings': 'Настройки кластера',
  backup: 'Резервная копия',
  'service-create': 'Создание сервиса',
  'service-update': 'Обновление сервиса',
  'service-stop': 'Остановка сервиса',
  'service-start': 'Запуск сервиса',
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
  'project-hook-create': 'Создание адреса развёртывания',
  'project-hook-delete': 'Отключение адреса развёртывания',
  'project-notify-test': 'Проверка уведомлений',
  'storage-version-delete': 'Удаление старых версий',
  'storage-code-delete': 'Удаление кода и сборок',
  'storage-away-forget': 'Отказ от ожидания устройства',
  'storage-unknown-delete': 'Удаление неучтённых данных устройства',
  'storage-s3-target': 'Подключение хранилища S3',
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
// Tabs wider than the screen are scrolled to the chosen one.
const showTab = (bar) => {
  const t = bar?.querySelector('[aria-selected=true], [aria-pressed=true]');
  if (t) bar.scrollLeft = t.offsetLeft - bar.offsetLeft - (bar.clientWidth - t.offsetWidth) / 2;
};
const nf = (n, d = 1) => Number(n || 0).toLocaleString(LOCALE, { maximumFractionDigits: d });
const mib = (m) => (m >= 1024 ? nf(m / 1024) + ' ГиБ' : nf(m, 0) + ' МиБ');
const gib = (m) => (m >= 1 << 20 ? nf(m / (1 << 20)) + ' ТиБ' : m >= 1024 ? nf(m / 1024, 0) + ' ГиБ' : nf(m, 0) + ' МиБ');
// Disk the scheduler can still hand out: budget minus held, never above what is free.
const diskFree = (n) => Math.max(0, Math.min((n.DiskMiB || 0) - (n.DiskHeld || 0), n.FreeDiskMiB || 0));
// Forms are given as Russian has them; a language with two uses one and many.
const plurals = new Intl.PluralRules(LANG);
const plural = (n, one, few, many) => {
  if (LANG !== 'ru') return { one, few }[plurals.select(Math.abs(n))] ?? many;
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
  return new Date(t * 1000).toLocaleDateString(LOCALE, { day: 'numeric', month: 'short' });
};
const stamp = (t) => (t ? new Date(t * 1000).toLocaleString(LOCALE, { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', second: '2-digit' }) : '—');
// A stage is called by its own name; that of its chain stands beside it.
const chainOf = (j) => (j.Chain ? (data.Chains || []).find((c) => c.ID === j.Chain)?.Name || '' : '');
const stageName = (j) => {
  const c = chainOf(j);
  return c && j.Name?.startsWith(c + ': ') ? j.Name.slice(c.length + 2) : jobName(j);
};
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

/* Language: Main sends the panel translated, so a new choice opens it anew. */
for (const box of document.querySelectorAll('.langPick')) {
  const list = box.querySelector('select');
  box.hidden = LANGUAGES.length < 2;
  list.replaceChildren(...LANGUAGES.map(([id, name]) => Object.assign(new Option(name, id, id === LANG, id === LANG), { lang: id })));
  list.onchange = () => {
    document.cookie = `orbita_lang=${list.value}; path=/; max-age=31536000; samesite=lax${location.protocol === 'https:' ? '; secure' : ''}`;
    location.reload();
  };
}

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
// The event comes a moment later: a dialog opened again by then keeps its content.
$('sheet').addEventListener('close', () => {
  if ($('sheet').open) return;
  sheetState = null;
  $('sheetBody').replaceChildren();
  markSelected();
});
$('modal').addEventListener('close', () => $('modal').open || $('modalBody').replaceChildren());
function show(el, title, html, again = false) {
  el.removeAttribute('data-closing');
  const head = el.querySelector('h2'),
    body = el.querySelector('.body');
  if (head.textContent !== title) head.textContent = title;
  if (!again || !el.open) body.replaceChildren(), (body._html = undefined);
  put(body, html);
  el.querySelector('.error').textContent = '';
  if (!el.open) {
    el.showModal();
    // The heading is read out first; the close button keeps no focus ring.
    el.querySelector('h2').focus();
  }
}
const sheet = (title, html, state) => {
  if (state?.type !== 'job') $('sheet').classList.remove('foreign');
  // The same card with new figures is brought up to date in its place.
  const again = !!state && sheetState?.type === state.type && sheetState?.id === state.id && sheetState?.tab === state.tab;
  sheetState = state;
  show($('sheet'), title, html, again);
  markSelected();
};
const modal = (title, html) => show($('modal'), title, html);
// ask: a step that destroys or takes something away has a red button.
const mildSteps = /^(Установить|Разрешить|Запустить|Повторить|Выполнить|Начать|Продолжить|Утвердить|Вернуть|Переустановить|Восстановить)/;
function ask(title, body, action, danger = !mildSteps.test(action)) {
  const el = $('confirm');
  $('question').textContent = title;
  $('consequence').textContent = body;
  $('yes').textContent = action;
  $('yes').className = danger ? 'danger' : 'primary';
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
  if (open) tellError(open.querySelector('.error'), err);
  else toast(err.message);
}
// tellError shows a refusal, and the technical reason for those who unfold it.
function tellError(el, err) {
  el.textContent = err.message;
  if (!err.detail) return;
  const more = document.createElement('details'),
    head = document.createElement('summary'),
    text = document.createElement('code');
  head.textContent = 'Техническая причина';
  text.textContent = err.detail;
  more.append(head, text);
  el.append(more);
}
const refusalOf = async (res, most = 300) => {
  let detail = '';
  try {
    detail = decodeURIComponent((res.headers.get('X-Orbita-Detail') || '').replaceAll('+', ' '));
  } catch {}
  return Object.assign(Error((await res.text()).trim().slice(0, most) || 'Ошибка Main'), { detail });
};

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
    throw Object.assign(Error('Main не отвечает. Проверьте сетевое подключение.'), { offline: true });
  }
  if (current !== key) throw Error('Сеанс завершён');
  if (res.status === 401) {
    logout();
    throw Error('Ключ не принят. Укажите значение, следующее за знаком «=».');
  }
  if (!res.ok) throw await refusalOf(res);
  return raw ? res : res.json();
}
const act = (Action, props = {}) => api('action', { Action, ...props });

/* Live stream of cluster state (server-sent events over fetch). */
function setLive(on, text) {
  $('live').className = 'ghost live ' + (on ? 'on' : 'off');
  $('live').lastElementChild.textContent = text;
  $('offline').hidden = on;
  if (!on) {
    linkLost();
    const text = lostText();
    // The same words again would be read out again.
    if ($('offline')._html !== text) put($('offline'), text);
  }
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
            const next = d.Delta ? merge(data, d.Delta) : d;
            try {
              apply(next, !d.Delta || !!d.Delta.Set?.Now);
            } catch (e) {
              console.error(e); // a fault of the page is not a lost connection
            }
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
    delay = Math.min(delay * 2, spares().length ? 2000 : 10000);
  }
}
let rightsKey = '';
// merge makes the next state out of the current one and what changed in it.
function merge(old, d) {
  const next = { ...old, ...d.Set };
  for (const k of d.Gone || []) delete next[k];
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
  linkBack();
  setLive(true, 'Подключено');
  // Rights may change while the panel is open: a role given, taken or edited.
  const rights = JSON.stringify([d.Me?.Role, d.Me?.Perms, d.Account?.Quota?.Access, d.Me?.Owner, !!d.Plugins?.length]);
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
  stopUploads();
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
// On a phone the bar holds four sections; the rest unfold above it.
const foldNav = (open) => {
  document.querySelector('.rail').classList.toggle('open', open);
  $('navMore').ariaExpanded = open;
};
$('navMore').onclick = () => foldNav(!document.querySelector('.rail').classList.contains('open'));
document.addEventListener('click', (e) => !e.target.closest('#navMore') && foldNav(false));
document.addEventListener('keydown', (e) => e.key === 'Escape' && foldNav(false));
let settingsDirty = false;
const titles = { new: 'Новая задача', home: 'Обзор', jobs: 'Задачи', hosting: 'Хостинг', storage: 'Хранилище', nodes: 'Устройства', users: 'Пользователи', log: 'Журнал', account: 'Мой доступ', network: 'Сеть', settings: 'Настройки', plugins: 'Плагины' };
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
        ['network', may('settings.manage')],
        ['settings', may('settings.manage')],
        ['plugins', mayPlugins()],
        ['account', true],
      ]
        .filter(([, open]) => open)
        .map(([v]) => v)
    : ['home', 'jobs', 'hosting', 'storage', 'nodes', 'network', 'users', 'log', 'settings', 'plugins', 'new'];
function route() {
  const allowed = views();
  const was = view;
  // A section may have pages of its own: #hosting/ID/tab, #new/files.
  if (location.hash === '#settings/network') return void location.replace('#network');
  view = location.hash.slice(1).split('/')[0];
  if (!allowed.includes(view)) {
    // The address names the section that is really open.
    if (seen && view) history.replaceState(null, '', '#' + allowed[0]);
    view = allowed[0];
  }
  // Each section offers its own main action.
  const inner = location.hash.includes('/') && !['#hosting/devices', '#hosting/data'].includes(location.hash);
  $('new').hidden = !(view === 'home' || view === 'jobs') || (role === 'tenant' && !can('compute'));
  $('newProject').hidden = view !== 'hosting' || inner;
  $('add').hidden = !may('devices.connect') || !(view === 'home' || view === 'nodes');
  $('add').classList.toggle('primary', view === 'nodes');
  $('titleRow').hidden = (view === 'hosting' || view === 'plugins') && inner;
  if (was !== view) settingsDirty = gitAsked = false;
  if (was === 'plugins' && view !== was) leavePlugins();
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
// put brings a block to the given markup and touches only what differs.
function put(el, html, reset = false) {
  if (el._html === html && !reset) return;
  morph(el, html, reset);
  el._html = html;
}
// tip folds an explanation into one button beside its heading. It opens under
// the pointer, on focus and on a tap.
const tip = (text) => {
  let n = 0;
  for (const c of text) n = (n * 31 + c.codePointAt(0)) >>> 0;
  const id = 'tip' + n.toString(36);
  return `<button type="button" class="tip" interestfor="${id}" popovertarget="${id}" popovertargetaction="show" aria-expanded="false" aria-label="Пояснение">?</button><span id="${id}" class="tipBox" role="tooltip" popover="hint">${text}</span>`;
};
// note keeps a short remark in sight and folds a long one into a tip; what
// has to be acted on, a link or a warning, is never hidden.
const noteFits = 72;
const folds = (html) => !!html && html.replace(/<[^>]+>/g, '').length > noteFits && !/<(a|button)\b|(warn|bad)(Text|Tag)/.test(html);
const label = (html, hint, id = '') => `<span class="lblRow"><label ${id ? `for="${id}"` : ''}>${html}</label>${folds(hint) ? tip(hint) : ''}</span>`;
// titled is a caption inside its <label> with the explanation folded.
const titled = (text, hint) => `<span class="lblRow">${text}${tip(hint)}</span>`;
const note = (hint, cls = 'hint') => (hint && !folds(hint) ? `<small class="${cls}">${hint}</small>` : '');
// The same words may explain two places: every button opens its own box.
const ownBox = (e) => {
  const b = e.target.closest?.('.tip'),
    box = b?.nextElementSibling;
  if (!box?.matches('.tipBox') || document.getElementById(box.id) === box) return b;
  b.popoverTargetElement = box;
  if ('interestForElement' in b) b.interestForElement = box;
  return b;
};
for (const type of ['pointerover', 'focusin', 'click']) document.addEventListener(type, ownBox, true);
if (!(window.HTMLButtonElement && 'interestForElement' in HTMLButtonElement.prototype)) {
  // Browsers without interest invokers: the same behaviour in a few lines.
  let timer;
  const over = (e) => {
    const b = ownBox(e),
      at = b || e.target.closest?.('.tipBox');
    clearTimeout(timer);
    if (b && e.pointerType !== 'touch') timer = setTimeout(() => b.isConnected && !b.nextElementSibling.matches(':popover-open') && b.nextElementSibling.showPopover(), 200);
    else if (!at) timer = setTimeout(() => document.querySelectorAll('.tipBox:popover-open').forEach((x) => x.hidePopover()), 200);
  };
  document.addEventListener('pointerover', over);
  document.addEventListener('focusin', (e) => e.target.matches?.('.tip:focus-visible') && over(e));
}
const hintWorks = (() => {
  const x = document.createElement('div');
  x.popover = 'hint';
  return x.popover === 'hint';
})();
document.addEventListener(
  'toggle',
  (e) => e.target.matches?.('.tipBox') && e.target.previousElementSibling?.setAttribute('aria-expanded', e.newState === 'open'),
  true,
);
// Escape closes the explanation and leaves the dialog under it open.
document.addEventListener(
  'keydown',
  (e) => {
    const box = e.key === 'Escape' && document.querySelector('.tipBox:popover-open');
    if (!box) return;
    e.preventDefault();
    e.stopPropagation();
    box.hidePopover();
  },
  true,
);
// The box is given its place just before it opens.
document.addEventListener(
  'beforetoggle',
  (e) => {
    const box = e.target,
      b = box.matches?.('.tipBox') && e.newState === 'open' && box.previousElementSibling;
    if (!b) return;
    if (!hintWorks) box.popover = 'auto';
    const at = b.getBoundingClientRect(),
      w = Math.min(340, innerWidth - 24),
      up = at.bottom > innerHeight * 0.65;
    Object.assign(box.style, { width: w + 'px', left: Math.max(12, Math.min(at.left - 12, innerWidth - w - 12)) + 'px', top: up ? 'auto' : at.bottom + 8 + 'px', bottom: up ? innerHeight - at.top + 8 + 'px' : 'auto' });
  },
  true,
);
// A name cut short is told in full under the pointer.
document.addEventListener('pointerover', (e) => {
  const t = e.target;
  if (t.nodeType !== 1 || (t.title && !t._cut)) return;
  const s = getComputedStyle(t);
  const cut = (s.textOverflow === 'ellipsis' && t.scrollWidth > t.clientWidth) || (s.webkitLineClamp !== 'none' && t.scrollHeight > t.clientHeight + 1);
  if (cut && (t._cut || !t.closest('[title]'))) {
    t.title = t.textContent.trim().replace(/\s+/g, ' ');
    t._cut = true;
  } else if (t._cut) {
    t.removeAttribute('title');
    t._cut = false;
  }
});
// Answers given before are offered again: remember keeps them in this browser
// for the person who gave them.
const memoryKey = (what) => `orbita.last.${me().ID || 'owner'}.${what}`;
const remember = (what, value) => {
  try {
    value == null ? localStorage.removeItem(memoryKey(what)) : localStorage.setItem(memoryKey(what), JSON.stringify(value));
  } catch {}
};
const remembered = (what) => {
  try {
    return JSON.parse(localStorage.getItem(memoryKey(what)));
  } catch {
    return null;
  }
};
// Shown only when the answer takes a while: a quick one must not blink.
const loading = '<p class="quiet loading" role="status">Загрузка…</p>';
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
    if (!n) return 'Для запуска задач требуется подключить устройство.';
    const failed = data.Jobs.filter((j) => j.State === 'failed' && now() / 1000 - j.Finished < 86400).length;
    const work = c.running ? `выполняется ${count(c.running, 'задача', 'задачи', 'задач')}` : 'активных задач нет';
    return `${count(n, 'устройство', 'устройства', 'устройств')} в сети, ${work}${c.pending ? `, ${c.pending} в очереди` : ''}.${failed ? ` <b class="badText">${count(failed, 'ошибка', 'ошибки', 'ошибок')} за сутки.</b>` : ''}`;
  }
  if (view === 'nodes') {
    if (!n) return 'Для выполнения задач, хранения файлов и размещения проектов требуется подключить устройство.';
    const plain = data.Nodes.filter((x) => x.DiskCrypt !== 'on').length;
    const rule = data.RequireDiskCrypt && plain ? ` <b class="warnText">Код выполняется только на зашифрованных дисках; без шифрования: ${plain} из ${n}.</b>` : '';
    return `${count(n, 'устройство', 'устройства', 'устройств')} в сети. Доступно задачам ${nf(t.freeCPU, 0)} из ${nf(t.cpu, 0)} CPU.${rule}`;
  }
  if (view === 'hosting') return hostingLede();
  if (view === 'users') return usersLede();
  if (view === 'storage') return storageLede();
  if (view === 'account') return accountLede();
  if (view === 'network') return networkLede();
  if (view === 'settings') return settingsLede();
  if (view === 'new') return '';
  if (view === 'jobs') {
    if (role !== 'tenant' || !data.Account) return '';
    const q = data.Account.Quota,
      u = data.Account.Usage;
    return `Пул: ${u.PoolCPU} из ${lim(q.CPU)} CPU, ${mib(u.PoolMiB)} из ${lim(q.MiB, mib)}; CPU-часов за 24 часа ${nf(u.ComputeHours)} из ${lim(q.CPUHours)}.`;
  }
  return '';
}
function render() {
  if (!seen) return;
  pluginNav();
  if (view === 'plugins') renderPlugins();
  if (role === 'tenant') {
    const c = tally();
    $('navJobs').textContent = c.running + c.pending || '';
    put($('lede'), lede());
    if (view === 'jobs') renderJobs(c);
    if (view === 'new') renderNew();
    if (view === 'hosting') renderHosting();
    if (view === 'storage') renderStorage();
    if (view === 'account') renderAccount();
    if (view === 'nodes') renderNodes();
    if (view === 'users') renderUsers();
    if (view === 'network') renderNetwork();
    if (view === 'settings') renderSettings();
    $('navNodes').textContent = may('devices.view') ? data.Nodes.length || '' : '';
    $('navUsers').textContent = may('users.view') ? data.Hosting?.Tenants?.length || '' : '';
    markSelected();
    return;
  }
  const c = tally();
  $('navJobs').textContent = c.running + c.pending || '';
  $('navNodes').textContent = data.Nodes.length || '';
  put($('lede'), lede());
  if (view === 'home') renderHome(c);
  if (view === 'jobs') renderJobs(c);
  if (view === 'new') renderNew();
  if (view === 'nodes') renderNodes();
  if (view === 'hosting') renderHosting();
  if (view === 'users') renderUsers();
  if (view === 'storage') renderStorage();
  if (view === 'network') renderNetwork();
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
    toast(c.checked ? 'Код выполняется только на устройствах с зашифрованным диском' : 'Код выполняется на любых устройствах');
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
      if (!n && s && filter !== s) return ''; // an empty filter leads nowhere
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
  n.Paused ? 'Приостановлено' : n.Running ? count(n.Tasks?.length || 0, 'задача', 'задачи', 'задач') : 'Свободно';
// stateText is the state inside a line of text; a pause stands out.
const stateText = (n) => (n.Paused ? '<span class="warnTag">приостановлено</span>' + (n.Tasks?.length ? `, завершает ${count(n.Tasks.length, 'задачу', 'задачи', 'задач')}` : '') : nodeLabel(n).toLowerCase());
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
/* Overview */
const historyLen = 240;
let hover = null;
const series = {
  cpu: { pick: (h) => h.UsedCPU, max: (h) => h.CPU, fmt: (v) => nf(v) + ' CPU' },
  mem: { pick: (h) => h.UsedMiB, max: (h) => h.MiB, fmt: (v) => mib(v) },
  disk: { pick: (h) => h.UsedDiskMiB || 0, max: (h) => h.DiskMiB || 0, fmt: (v) => gib(v) },
  gpu: { pick: (h) => h.UsedGPUMiB || 0, max: (h) => h.GPUMiB || 0, fmt: (v) => mib(v) },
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
  const memUsed = data.Nodes.reduce((s, n) => s + n.UsedMiB, 0);
  const hour = data.Jobs.filter((j) => j.Finished && now() / 1000 - j.Finished < 3600);
  const done = hour.filter((j) => j.State === 'done').length,
    failed = hour.filter((j) => j.State === 'failed').length;
  const tile = (key, label, value, unit, note, chart) =>
    `<div class="kpi" data-kpi="${key}"><span class="label">${label}</span><div class="value"><b>${value}</b>${unit ? `<span>${unit}</span>` : ''}</div><span class="note">${note}</span>${chart || ''}</div>`;
  const pts = (k) => h.map((x) => ({ v: series[k].pick(x), t: x.T }));
  const peak = (k) => Math.max(0, ...h.map(series[k].max));
  const [mv, mu] = mib(memUsed).split(' ');
  // Disk: what tasks, project copies and stored chunks take of the space
  // the devices offer.
  const diskTotal = data.Nodes.reduce((s, n) => s + (n.DiskMiB || 0), 0);
  const diskUsed = data.Nodes.reduce((s, n) => s + (n.DiskHeld || 0), 0);
  const stored = (data.Storage?.Devices || []).reduce((s, d) => s + (d.StoredMiB || 0), 0);
  const [dv, du] = gib(diskUsed).split(' ');
  const cards = data.Nodes.filter((n) => n.GPU && n.GPUMiB);
  const video = cards.reduce((s, n) => s + n.GPUMiB, 0);
  const [vv, vu] = mib(cards.reduce((s, n) => s + n.GPUUsedMiB, 0)).split(' ');
  $('kpis').style.setProperty('--cols', video ? 5 : 4);
  const diskNote = diskTotal
    ? `файлы хранилища ${gib(stored)}`
    : 'нет данных';
  return [
    tile('cpu', 'Процессор', nf(t.usedCPU), `из ${nf(t.cpu, 0)} CPU`, t.cpu ? `доступно задачам ${nf(t.freeCPU, 0)} CPU` : 'нет данных', spark(pts('cpu'), peak('cpu'), 'cpu')),
    tile('mem', 'Память', mv, `${mu} из ${mib(t.mem)}`, t.mem ? `загрузка ${Math.round((100 * memUsed) / t.mem)}%` : 'нет данных', spark(pts('mem'), peak('mem'), 'mem')),
    tile('disk', 'Диск', dv, `${du} из ${gib(diskTotal)}`, diskNote, spark(pts('disk'), peak('disk'), 'disk')),
    ...(video ? [tile('gpu', 'Видеопамять', vv, `${vu} из ${mib(video)}`, count(cards.length, 'видеокарта', 'видеокарты', 'видеокарт'), spark(pts('gpu'), peak('gpu'), 'gpu'))] : []),
    tile('run', 'Задачи', String(c.running), plural(c.running, 'выполняется', 'выполняются', 'выполняются'), `${c.pending ? `в очереди ${c.pending}, ` : ''}за час ${done}${failed ? `, <span class="badText">ошибок ${failed}</span>` : ''}`, spark(pts('run'), 1, 'run')),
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
  el.querySelector('.note').textContent = new Date(p.T * 1000).toLocaleTimeString(LOCALE) + ', ' + s.fmt(s.pick(p));
  const x = ((start + i) / (historyLen - 1)) * 240;
  el.querySelector('.probe')?.remove();
  el.querySelector('svg').insertAdjacentHTML('beforeend', `<line class="probe" x1="${x}" x2="${x}" y1="0" y2="44" vector-effect="non-scaling-stroke"/>`);
}
$('kpis').addEventListener('pointermove', (e) => {
  const svg = e.target.closest('svg[data-spark]');
  if (!svg) return;
  const r = svg.getBoundingClientRect();
  const same = hover?.key === svg.dataset.spark;
  hover = { key: svg.dataset.spark, f: (e.clientX - r.left) / r.width };
  // Along one chart only its mark and note move.
  if (same) return showHover();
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
  // The same failure of the same task takes one line and opens the last one.
  const same = new Map();
  for (const j of day) {
    const text = (j.Error || '').split('\n')[0],
      k = jobName(j) + '\n' + text;
    same.has(k) ? same.get(k).n++ : same.set(k, { j, text, n: 1 });
  }
  for (const { j, text, n } of same.values()) add('bad', 'Ошибка: ' + jobName(j) + (n > 1 ? ` (${count(n, 'раз', 'раза', 'раз')} за сутки)` : ''), text, `data-open="${j.ID}"`, 'Открыть');
  for (const j of data.Jobs.filter((j) => j.State === 'pending' && !j.Running)) {
    const w = why(groupNeed(j));
    if (w.blocked) add('warn', 'Не запустится: ' + jobName(j), w.text, `data-open="${j.ID}"`, 'Открыть');
  }
  netAttention(add);
  const md = data.MainDisk;
  if (md?.Total && md.Free < Math.max(5120, md.Total / 20))
    add('bad', 'Недостаточно свободного места на Main', `Свободно ${gib(md.Free)} из ${gib(md.Total)}. При исчерпании места приём данных прекратится. Рекомендуется удалить завершённые задачи.`, 'data-go="jobs"', 'Задачи');
  for (const n of data.Nodes.filter((n) => n.DiskMiB && n.FreeDiskMiB < Math.max(2048, n.DiskMiB / 20)))
    add('warn', `На ${n.Name} недостаточно места на диске`, `Свободно ${gib(n.FreeDiskMiB)}. Задачи, требующие дискового пространства, не назначаются.`, `data-agent-settings="${esc(n.Name)}"`, 'Настройки');
  // A computer whose agents are all in one state takes one line.
  const groups = machineGroups();
  const whole = (f) => groups.filter((g) => g.nodes.every(f));
  const rest = (gs) => data.Nodes.filter((n) => !gs.some((g) => g.nodes.includes(n)));
  const pausedGroups = whole((n) => n.Paused);
  for (const g of pausedGroups)
    add('warn', `${g.name}: назначение задач приостановлено`, `Новые задачи не назначаются ни одному из ${count(g.nodes.length, 'агента', 'агентов', 'агентов')} этого компьютера.`, `data-gop="resume" data-gkey="${esc(g.key)}"`, 'Возобновить');
  // Storage moved away for good is a finished job, not a problem.
  const out = (n) => {
    const s = storeState(storeOf(n.Name));
    return s?.kind === 'empty' ? null : s;
  };
  const outGroups = whole(out);
  for (const g of outGroups)
    for (const s of groupStatuses(g).filter((s) => s.kind && s.kind !== 'empty')) add(s.tone === 'bad' ? 'bad' : s.kind === 'rest' ? 'warn' : 'info', `${g.name}: ${lowerFirst(s.text)}`, s.title + '.', ...(s.kind === 'full' ? ['data-go="nodes"', 'Устройства'] : [`data-gop="return" data-gkey="${esc(g.key)}"`, 'Вернуть']));
  for (const n of rest(outGroups).filter(out)) {
    const s = out(n);
    add(s.tone === 'bad' ? 'bad' : s.kind === 'rest' ? 'warn' : 'info', `${n.Name}: ${lowerFirst(s.text)}`, s.title + '.', 'data-go="nodes"', 'Устройства');
  }
  for (const n of rest(pausedGroups).filter((n) => n.Paused))
    add('warn', `${n.Name} приостановлено`, 'Новые задачи не назначаются.', `data-do="resume" data-name="${esc(n.Name)}"`, 'Возобновить');
  // The same message about several devices is one line.
  const some = (names, one, many, text, attrs) => {
    if (names.length === 1) add('info', one(names[0]), text, attrs(names[0]), 'Подробнее');
    else if (names.length) add('info', many(names.length), names.slice(0, 6).join(', ') + (names.length > 6 ? ` и ещё ${names.length - 6}` : ''), 'data-go="nodes"', 'Устройства');
  };
  some(data.Nodes.filter((x) => outdated(x) && !autoUpdates(x)).map((n) => n.Name), (n) => `Требуется обновление агента: ${n}`, (k) => `Требуется обновление агентов: ${k}`, 'Повторно запустите установщик на устройстве.', (n) => `data-node="${esc(n)}"`);
  some(data.Keys.filter((k) => !data.Nodes.some((n) => n.Name === k)), (n) => `${n}: нет связи`, (k) => `Устройств без связи: ${k}`, '', () => 'data-go="nodes"');
  return items;
}
const alertRow = (i) =>
  `<div class="alert ${i.level}"><i aria-hidden="true"></i><div><b>${esc(i.title)}</b>${i.text ? `<span>${esc(i.text)}</span>` : ''}</div><button ${i.attrs}>${i.action}</button></div>`;
document.addEventListener('click', (e) => {
  if (e.target.closest('#attnAll')) {
    modal('Требует внимания', `<div class="attention" id="attnFull">${attentionItems().map(alertRow).join('')}</div>`);
    // An action in the list leaves the list.
    $('attnFull').addEventListener('click', (ev) => ev.target.closest('button') && closeLayer($('modal')), { capture: true });
  }
});
// groupPct is the share of the work of a group that is done, by the weights
// of its parts when it has them.
const groupPct = (j) => Math.floor(100 * Math.min(1, j.Share ?? (j.Completed + (j.Live?.Progress || 0)) / j.Plan.Parts) + 1e-9);
function eta(j) {
  if (!j.Plan || j.Completed < 3 || j.Completed >= j.Plan.Parts) return '';
  const spent = now() / 1000 - j.Created;
  const left = ((j.Plan.Parts - j.Completed) * spent) / j.Completed;
  return left < 60 ? 'меньше минуты' : 'около ' + span(Math.round(left / 60) * 60);
}
function feedRow(j, live) {
  const pct = j.Plan ? groupPct(j) : null;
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
  <div class="what"><b>${esc(stageName(j))}${j.Priority ? ` <span class="prio ${j.Priority > 0 ? 'up' : 'low'}" title="Приоритет">${j.Priority > 0 ? '+' : '−'}${Math.abs(j.Priority)}</span>` : ''}</b><small>${live ? '' : `<span class="state ${j.State}">${states[j.State]}</span> `}${where(j)}</small></div>
  <div class="how">${progress}</div>
  <div class="when">${right}</div>
</div>`;
}
function startGuide() {
  const steps = [
    [data.Nodes.length > 0, 'Подключите устройство', 'Создайте ключ и запустите агент на компьютере.', '<button class="primary" data-pair>Подключить устройство</button>'],
    [data.Jobs.length > 0, 'Запустите тестовую задачу', 'Расчёт числа π подтверждает работоспособность кластера.', '<a class="button" href="#new/check">Проверить кластер</a>'],
    [data.Jobs.some((j) => j.State === 'done'), 'Просмотрите результат', 'Результат доступен в карточке завершённой задачи.', ''],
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
  renderNet();
  const items = attentionItems();
  $('attnBlock').hidden = !items.length;
  $('attnAll').hidden = items.length <= attentionShown;
  $('attnAll').textContent = `Все (${items.length})`;
  put($('attention'), items.slice(0, attentionShown).map(alertRow).join(''));
  const active = data.Jobs.filter((j) => j.State === 'running').sort((a, b) => (b.Priority || 0) - (a.Priority || 0) || a.Created - b.Created);
  const done = data.Jobs.filter((j) => j.Finished && ['done', 'failed', 'cancelled'].includes(j.State))
    .sort((a, b) => b.Finished - a.Finished)
    .slice(0, Math.max(3, 6 - active.length));
  put(
    $('active'),
    active.map((j) => feedRow(j, true)).join('') +
      (c.pending ? `<button class="ghost queued" data-status="pending">В очереди: ${count(c.pending, 'задача', 'задачи', 'задач')}</button>` : '') +
      done.map((j) => feedRow(j, false)).join('') || '<p class="quiet">Задачи отсутствуют. <button class="link" data-create>Создать задачу</button></p>',
  );
}

function where(j) {
  if (j.Workers?.length > 1) return count(j.Workers.length, 'устройство', 'устройства', 'устройств');
  return esc(j.Worker || j.Target) || '<span class="muted">Любое</span>';
}
function stateCell(j) {
  let html = `<span class="state ${j.State}">${states[j.State]}</span>`;
  if (j.Plan) {
    const pct = groupPct(j);
    html += `<span class="progress" aria-hidden="true"><i style="width:${pct}%"></i></span><span class="sub">${j.Completed} из ${j.Plan.Parts}${j.Running ? `, в работе ${j.Running}` : ''}</span>`;
  } else if (j.Attempts && (j.State === 'pending' || j.State === 'running'))
    html += `<span class="sub">Попытка ${j.Attempts + 1} из ${j.Retries + 1}</span>`;
  if (j.Live && !j.Plan) html += `${j.Live.Progress != null ? `<span class="progress" aria-hidden="true"><i style="width:${100 * j.Live.Progress}%"></i></span>` : ''}<span class="sub">${j.Live.Progress != null ? Math.floor(100 * j.Live.Progress) + '% ' : ''}${esc(j.Live.Step || j.Live.Message || '')}</span>`;
  if (j.Held) html += '<span class="sub warnText">Выдача приостановлена</span>';
  else if (j.State === 'pending' && !j.Running) {
    const w = why(groupNeed(j));
    html += `<span class="sub${w.blocked ? ' warnText' : ''}">${esc(w.short)}</span>`;
  }
  return html;
}
// jobSize: what one run takes, and how many runs there are.
// videoOf is the video memory a device offers to tasks.
const videoOf = (n) => (n.GPULimitMiB ? Math.min(n.GPULimitMiB, n.GPUMiB || 0) : n.GPUMiB || 0);
const wholeCard = (n) => videoOf(n) === (n.GPUMiB || 0);
const jobSize = (j) => `${j.Plan ? `${j.Plan.Parts} × ` : ''}${j.Plan ? j.Plan.PartCPU || 1 : j.CPU} CPU, ${mib(j.Plan ? j.Plan.PartMiB : j.MiB)}${j.GPU ? `, видео ${j.GPUMiB ? mib(j.GPUMiB) : 'карта'}` : ''}`;
const prio = (p) => (p > 0 ? `<span class="prio up">+${p}</span>` : p < 0 ? `<span class="prio low">−${-p}</span>` : '<span class="muted">—</span>');
function rows(list, full) {
  if (!list.length)
    return `<tr><td colspan="8" class="empty">${
      data.Jobs.length
        ? 'Совпадений не найдено. <button class="link" data-reset>Сбросить фильтр</button>'
        : 'Задачи отсутствуют. <button class="link" data-create>Создать задачу</button>'
    }</td></tr>`;
  return list
    .map((j) => {
      const running = j.State === 'running';
      const fresh = seen && !seen.has(j.ID) ? ' fresh' : '';
      return `<tr data-job="${j.ID}" class="${fresh}" tabindex="0" data-focus="job-${j.ID}">
<td><div class="task"><span class="kind${running ? ' tint' : ''}" ${running ? `style="--h:${hue(j.ID)};color:#fff"` : ''}>${icon(kindIcon(j), 16)}</span><div><b title="${esc(jobName(j))}">${esc(stageName(j))}</b><small>${j.Trial ? '<span class="ownerTag">пробная</span> ' : ''}${j.Chain ? `<a class="ownerTag" href="#jobs/chains/${j.Chain}">${esc(chainOf(j) || 'цепочка')}</a> ` : ''}${j.Owner && j.Owner !== me().ID && may('tasks.view') ? `<span class="ownerTag">${esc(ownerName(j.Owner))}</span> ` : ''}${esc(j.Profile || kinds[j.Kind] || '')}${j.Plan ? ', ' + count(j.Plan.Parts, 'часть', 'части', 'частей') : ''}</small></div></div></td>
<td>${stateCell(j)}</td>
<td data-label="Устройство:">${where(j)}</td>
<td data-label="Ресурсы:">${jobSize(j)}${j.DiskMiB ? ', диск ' + gib(j.DiskMiB) : ''}</td>
${full ? `<td class="prioCol" data-label="Приоритет:">${prio(j.Priority || 0)}</td><td data-label="Создана:" title="${stamp(j.Created)}">${ago(j.Created)}</td>` : ''}
<td data-label="Время:">${elapsed(j)}</td>${full ? `<td class="rowOps">${canRepeat(j) ? `<button type="button" class="ghost icon" data-jobx="repeat" data-id="${j.ID}" data-row aria-label="Повторить: ${esc(jobName(j))}" title="Повторить с теми же параметрами">${icon('repeat', 16)}</button>` : ''}</td>` : ''}</tr>`;
    })
    .join('');
}
// canRepeat: the task is over and the person may start it again.
const canRepeat = (j) => ['done', 'failed', 'cancelled'].includes(j.State) && !j.Trial && !['build', 'fetch'].includes(j.Kind) && (role !== 'tenant' || j.Owner === me().ID || may('tasks.manage'));
function renderJobs(c) {
  if (renderWorkTabs()) return;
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
  $('jobsMain').querySelector('.toolbar').hidden = !data.Jobs.length;
  $('jobList').closest('table').classList.toggle('noPrio', !data.Jobs.some((j) => j.Priority));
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
        ? usageRow('Видеопамять', n.GPUUsedMiB, n.GPUMiB, mib, `${esc(n.GPUFound || n.GPU)}${n.GPU ? (wholeCard(n) ? '' : `, для задач не более ${mib(videoOf(n))}`) + (n.GPUHeldMiB ? `, задачам отдано ${mib(n.GPUHeldMiB)}` : '') : ', не разрешена для задач'}`)
        : `<div class="res"><span>Видеокарта</span><b class="wide">${esc(n.GPU || n.GPUFound)}</b></div>`
      : ''
  }</div>`;
}
// Managing all agents of one computer together
// storeState tells what the storage of a device does when it is not simply on.
const untilText = (t) => {
  const d = new Date(t * 1000);
  const today = d.toDateString() === new Date().toDateString();
  return 'до ' + d.toLocaleString(LOCALE, today ? { hour: '2-digit', minute: '2-digit' } : { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' });
};
const storeOf = (name) => (data.Storage?.Devices || []).find((d) => d.Name === name);
function storeState(d) {
  if (!d) return null;
  if (d.Maintenance)
    return { kind: 'rest', tone: 'warn', text: 'Хранение приостановлено' + (d.MaintenanceUntil ? ' ' + untilText(d.MaintenanceUntil) : ''), title: 'Размещённые данные сохраняются, новые не записываются' };
  if (!d.Draining) return d.Full ? { kind: 'full', tone: 'warn', text: 'Нет места для хранения', title: 'Новые копии не записываются. Увеличьте объём диска для хранилища или освободите место' } : null;
  if (d.Blocked) return { kind: 'blocked', tone: 'bad', text: 'Перенос данных невозможен', title: 'Требуется другой компьютер или хранилище S3. Единственные копии не удаляются' };
  const left = d.StoredMiB + d.UnknownMiB;
  if (left || d.Files || d.Unknown) return { kind: 'drain', tone: 'busy', text: 'Данные переносятся' + (left ? ', осталось ' + gib(left) : ''), title: 'До завершения переноса устройство должно оставаться включённым' };
  return { kind: 'empty', tone: 'ok', text: 'Выведено из хранения', title: 'Данные перенесены. При отсутствии задач и проектов устройство можно отключить' };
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
  if (paused) list.push({ tone: 'warn', text: paused === total ? 'Приостановлено' : `Приостановлено ${paused} из ${total}`, title: 'Новые задачи не назначаются: ' + g.nodes.filter((n) => n.Paused).map((n) => n.Name).join(', ') });
  if (!list.length) list.push({ tone: 'ok', text: 'Свободно', title: 'Доступно для задач' });
  const stores = groupStores(g);
  const by = Map.groupBy(stores.map((d) => ({ d, s: storeState(d) })).filter((x) => x.s), (x) => x.s.kind);
  for (const [kind, xs] of by) {
    const left = xs.reduce((s, x) => s + x.d.StoredMiB + x.d.UnknownMiB, 0);
    const same = xs.every((x) => x.s.text === xs[0].s.text);
    const text = kind === 'drain' ? 'Данные переносятся' + (left ? ', осталось ' + gib(left) : '') : same || kind === 'full' ? xs[0].s.text : 'Хранение приостановлено';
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
  return `<div class="groupOps"><label class="check" title="Задачи и проекты приглашённых пользователей на всех агентах группы"><input type="checkbox" data-gshare="${esc(g.key)}" data-focus="gs-${esc(g.key)}" data-mixed="${shared && shared < g.nodes.length ? 1 : 0}" ${shared === g.nodes.length ? 'checked' : ''}>Доступ пользователей</label>
${paused ? btn('resume', 'play', 'Возобновить', 'Возобновить назначение задач всем агентам группы') : ''}${paused === g.nodes.length ? '' : btn('pause', 'pause', 'Приостановить', 'Приостановить назначение задач; текущие будут завершены')}
${resting ? btn('return', 'repeat', 'Вернуть хранение', 'Возобновить хранение данных на компьютере') : ''}${resting === stores.length ? '' : btn('store', 'storage', 'Хранение…', 'Приостановить хранение или перенести данные с компьютера')}
${btn('settings', 'settings', 'Настроить', 'Общие параметры группы')}</div>`;
}
const groupByKey = (key) => {
  const g = machineGroups().find((x) => x.key === key);
  if (!g) throw Error('Состав группы изменился. Повторите операцию.');
  return g;
};
const groupAct = (g, Op, props = {}) => act('group', { Group: { Names: g.nodes.map((n) => n.Name), Op, ...props } });
async function groupClick(op, key) {
  const g = groupByKey(key);
  if (op === 'settings') return groupSettings(g);
  if (op === 'store') return outDialog(g.name, '', g);
  await groupAct(g, op);
  toast({ pause: 'Назначение задач группе приостановлено', resume: 'Назначение задач группе возобновлено', return: 'Хранение данных на компьютере возобновлено' }[op]);
}
document.addEventListener('change', async (e) => {
  const c = e.target.closest('[data-gshare]');
  if (!c) return;
  const on = c.checked;
  try {
    await groupAct(groupByKey(c.dataset.gshare), on ? 'share' : 'unshare');
    toast(on ? 'Доступ пользователей к группе предоставлен' : 'Доступ пользователей к группе закрыт, проекты будут перенесены');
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
      : hint + (able.length < g.nodes.length ? ` Доступно: ${esc(able.map((n) => n.Name).join(', '))}.` : '') + (cur === null ? ' <span class="warnText">Значения агентов различаются и сохраняются без изменений, если параметр не задан.</span>' : '');
    return setRow(title, note, triSwitch(id, cur, able.length > 0));
  };
  formModal(
    label ? `Группа «${label}»` : g.name,
    `<form class="devSet">
<div class="devHead"><span>${icon('devices', 16)}${esc(names.join(', '))}</span></div>
<section class="setSection"><header><h2>Группа</h2></header><div class="setRows">
${setRow('Название', 'При пустом поле группа определяется по оборудованию. Название назначается только агентам в сети.', `<input id="gName" maxlength="64" value="${esc(label)}" placeholder="${label ? 'Автоматически' : esc(g.name)}" autocomplete="off">`, 'gName')}
${setRow('Метки', 'Общие для всех агентов группы. Индивидуальные метки не изменяются.', `<input id="gLabels" value="${esc(common.join(', '))}" placeholder="ssd, fast-net" autocomplete="off">`, 'gLabels')}
</div></section>
<section class="setSection"><header><h2>Возможности</h2><p>Процессор, память и диск задаются отдельно для каждого агента.</p></header><div class="setRows">
${row('gCode', 'Code', 'Собственный код', 'Программы, скрипты и сборки проектов.', (n) => n.CanCode)}
${row('gHosting', 'Hosting', 'Хостинг', 'Копии сайтов и приложений.', (n) => n.CanHosting)}
${row('gGPU', 'GPU', 'Видеокарта', 'Задачи с видеокартой.', (n) => !!n.GPUName)}
</div></section>
<div class="devActions"><span class="grow"></span><button class="primary">Сохранить для ${count(names.length, 'агента', 'агентов', 'агентов')}</button></div></form>`,
    async () => {
      const name = $('gName').value.trim();
      if (name && name !== label && data.Nodes.some((n) => n.Machine === 'label:' + name && !names.includes(n.Name))) throw Error('Название уже используется другим компьютером.');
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
  const many = id.split(',');
  if (many.length > 1 && many.every((x) => /^[A-Z0-9]{26}$/.test(x))) return `<span class="muted">${count(many.length, 'объект', 'объекта', 'объектов')}</span>`;
  const name = e.Name || ownerName0(id) || data.Jobs.find((j) => j.ID === id)?.Name || hs().Projects?.find((p) => p.ID === id)?.Name || storedItem(id)?.Name;
  return name ? `<span title="${esc(id)}">${esc(name)}</span>` : /^[A-Z0-9]{26}$/.test(id) ? `<span class="muted" title="${esc(id)}">${id.slice(0, 8)}…</span>` : esc(id);
};
let auditAll = [];
async function loadAudit() {
  try {
    auditAll = await act('audit');
    paintAudit();
  } catch (e) {
    fail(e);
  }
}
$('auditQuery').oninput = () => paintAudit();
function paintAudit() {
    const q = $('auditQuery').value.trim().toLowerCase();
    const words = (e) => [stamp(e.Time), e.By || 'владелец', audits[e.Action] || e.Action, e.Name, e.Target, auditTarget(e).replace(/<[^>]+>/g, ''), auditDetail(e.Detail || ''), e.From].join(' ').toLowerCase();
    const list = q ? auditAll.filter((e) => words(e).includes(q)) : auditAll;
    put(
      $('auditList'),
      list
        .map(
          (e) =>
            `<tr><td class="nowrap">${stamp(e.Time)}</td><td>${e.By ? esc(e.By) : ['denied', 'join', 'join-denied'].includes(e.Action) ? '<span class="muted">—</span>' : 'владелец'}</td><td>${esc(audits[e.Action] || e.Action)}</td><td>${auditTarget(e)}${e.Detail ? `<span class="muted"> ${esc(auditDetail(e.Detail))}</span>` : ''}</td><td class="muted">${esc(e.From || '')}</td></tr>`,
        )
        .join('') || `<tr><td colspan="5" class="empty">${q ? 'Совпадений не найдено.' : 'Записи отсутствуют.'}</td></tr>`,
    );
}

/* Task details in the side sheet, refreshed live */
// why explains a queued task. blocked means it cannot start without a change.
function why(j) {
  const r = (text, short, blocked = false) => ({ text, short, blocked });
  let c = data.Nodes.filter((n) => !j.Target || j.Target === n.Name);
  if (!c.length)
    return j.Target ? r(`Устройство ${j.Target} не в сети.`, `${j.Target} не в сети`, true) : r('Нет подключённых устройств.', 'Нет устройств', true);
  if (c.every((n) => n.Paused)) return r('Назначение задач приостановлено на всех подходящих устройствах.', 'Устройства приостановлены', true);
  c = c.filter((n) => !n.Paused);
  if (j.Kind === 'local' && !c.some((n) => n.Profiles?.includes(j.Profile)))
    return r(`Профиль ${j.Profile} отсутствует на всех устройствах.`, `Нет профиля ${j.Profile}`, true);
  if (j.Kind === 'local') c = c.filter((n) => n.Profiles?.includes(j.Profile));
  const code = (j.Kind === 'program' && !j.Variants?.length) || j.Kind === 'build';
  if (code && !c.some((n) => n.Code))
    return r('Ни одно подходящее устройство не допускает выполнение кода. Включите параметр «Собственный код» в настройках устройства или запустите агент с флагом -allow-code.', 'Нет устройств с разрешённым кодом', true);
  if (code) c = c.filter((n) => n.Code);
  if (data.RequireDiskCrypt && j.Kind !== 'fetch' && j.Kind !== 'grep') {
    if (!c.some((n) => n.DiskCrypt === 'on'))
      return r('Код выполняется только на устройствах с зашифрованным диском, а у подходящих устройств диск не зашифрован. Включите BitLocker, FileVault или LUKS на устройстве либо отключите требование в разделе «Настройки → Безопасность».', 'Нет устройств с шифрованием диска', true);
    c = c.filter((n) => n.DiskCrypt === 'on');
  }
  if (j.Shared) {
    if (!c.some((n) => n.Shared))
      return r('Задача пользователя выполняется только на устройствах с разрешённым доступом пользователей ; такие устройства не подключены.', 'Нет устройств для пользователей', true);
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
      return r('Пул ресурсов пользователя занят другими задачами и проектами. Задача будет запущена после освобождения ресурсов в пределах лимита.', 'Ожидает лимит пользователя');
  }
  if (j.GPU && !c.some((n) => n.GPU)) return r('Нет устройства с видеокартой.', 'Нет видеокарты', true);
  if (j.GPU && !c.some((n) => gpuFits(j, n))) return r(`Нет устройства с видеокартой ${gpuWants(j) || 'NVIDIA'}. Другого производителя можно выбрать в настройках задачи.`, `Нет карты ${gpuWants(j) || 'NVIDIA'}`, true);
  if (j.GPU) c = c.filter((n) => gpuFits(j, n));
  if (j.GPU && !j.GPUMiB && !c.some((n) => n.GPU && wholeCard(n))) return r('Задача занимает видеокарту целиком, а объём видеопамяти на устройствах ограничен. Укажите требуемый объём видеопамяти.', 'Видеокарта ограничена', true);
  if (j.GPUMiB && !c.some((n) => n.GPU && videoOf(n) >= j.GPUMiB)) return r(`Ни у одной видеокарты нет ${mib(j.GPUMiB)} памяти.`, `Требуется ${mib(j.GPUMiB)} видеопамяти`, true);
  if (j.GPU && !c.some((n) => n.GPUFree)) return r('Видеокарта занята другой задачей.', 'Видеокарта занята');
  if (j.GPUMiB && !c.some((n) => n.GPU && Math.min(videoOf(n) - n.GPUHeldMiB, n.GPUMiB - n.GPUUsedMiB) >= j.GPUMiB)) return r('Недостаточно свободной видеопамяти.', 'Ожидает видеопамять');
  if (j.DiskMiB && !c.some((n) => (n.DiskMiB || 0) >= j.DiskMiB))
    return r(`Ни одно устройство не предоставляет ${gib(j.DiskMiB)} диска. Увеличьте диск в настройках устройства или уменьшите запрос.`, `Требуется ${gib(j.DiskMiB)} на диске`, true);
  if (j.DiskMiB && !c.some((n) => diskFree(n) >= j.DiskMiB)) return r('На подходящих устройствах недостаточно свободного места на диске.', 'Ожидает место на диске');
  if (!c.some((n) => n.Total.CPU >= j.CPU && n.Total.MiB >= j.MiB))
    return r('Требования задачи превышают ресурсы любого из устройств. Уменьшите лимиты или выберите распределённый режим.', 'Превышает ресурсы устройств', true);
  if (c.every((n) => n.MaxTasks && n.Running >= n.MaxTasks)) return r('На подходящих устройствах достигнуто наибольшее число одновременных задач.', 'Ожидает очереди устройства');
  if (!c.some((n) => n.Free.CPU >= j.CPU && n.Free.MiB >= j.MiB))
    return r('Подходящие устройства заняты. Задача будет запущена после освобождения ресурсов.', 'Ожидает ресурсы');
  return r('Задача ожидает обращения устройства к Main.', 'Ожидает запуска');
}
const groupNeed = (j) => (j.Plan ? { ...j, CPU: j.Plan.PartCPU || 1, MiB: j.Plan.PartMiB } : j);
const reason = (j) => why(j).text;
const jobStamp = (j) => j && [j.Held, j.Live && Math.round(100 * (j.Live.Progress || 0)) + (j.Live.Step || ''), j.State, j.Completed, j.Failed, j.Running, j.Worker, j.Attempts, j.Priority, j.Finished, j.MeshGone].join(':') + ':' + JSON.stringify((data.Schedules || []).filter((x) => x.Job === j.ID));
// Makers of video cards; a task that names none runs on NVIDIA.
const gpuMakers = { nvidia: 'NVIDIA', amd: 'AMD', intel: 'Intel', apple: 'Apple', qualcomm: 'Qualcomm', moore: 'Moore Threads' };
const gpuFits = (j, n) => {
  const v = j.GPUVendors || [];
  const any = v.length ? v.includes('any') : !!j.GPUModel || /\D/.test(j.GPUIndex || '');
  return !!n.GPU && (n.Cards?.length ? n.Cards : [{}]).some((c) => any || (v.length ? v : ['nvidia']).includes(c.Vendor || 'nvidia'));
};
const gpuWants = (j) => (j.GPUVendors || []).filter((v) => v !== 'any').map((v) => gpuMakers[v] || v).join(' или ');
const gpuText = (j) => `, видеокарта ${gpuWants(j) ? gpuWants(j) + ' ' : ''}${j.GPUMiB ? mib(j.GPUMiB) : 'целиком'}`;
let detailBusy = false;
// The group of parts unfolded in the card of a large task.
let piece = null;
async function openJob(id, keep = false) {
  const summary = data.Jobs.find((j) => j.ID === id);
  if (detailBusy && keep) return;
  detailBusy = true;
  if (!keep || piece?.job !== id) piece = null;
  const range = piece;
  try {
    const j = await act('detail', { ID: id, Brief: true, ...(range && { From: range.from, To: range.to }) });
    const wait = j.State === 'pending' && summary?.State !== 'running' ? await act('why', { ID: id }).catch(() => null) : null;
    if (keep && (sheetState?.id !== id || piece !== range)) return;
    // Someone else's task with a role that only lets look.
    $('sheet').classList.toggle('foreign', role === 'tenant' && j.Owner !== me().ID && !may('tasks.manage'));
    const s = summary || j;
    const state = s.State;
    const active = state === 'pending' || state === 'running';
    const scroll = $('sheet').scrollTop;
    let html = `<div class="sheetHead"><span class="state ${state}">${states[state]}</span><span>${where(s)}</span><span>${elapsed(s)}</span></div>`;
    if (j.Plan) {
      const items = j.Items || [];
      const pct = groupPct({ ...j, Live: s.Live });
      const cells = range ? items.filter((p) => p.Index >= range.from && p.Index <= range.to) : partBuckets(j) || items;
      const per = new Map();
      for (const [w, v] of Object.entries(j.ByWorker || {})) per.set(w, { done: v.Done, running: v.Running });
      for (const p of j.Pieces ? [] : items) {
        if (!p.Worker) continue;
        const v = per.get(p.Worker) || { done: 0, running: 0 };
        if (p.State === 'done') v.done++;
        if (p.State === 'running') v.running++;
        per.set(p.Worker, v);
      }
      html += `<div class="bigProgress ${state}"><div class="line"><strong>${pct}%</strong><span class="muted">${j.Completed} из ${j.Plan.Parts} готово${j.Failed ? `, <b class="badText">не удалось ${j.Failed}</b>` : ''}${j.Running ? `, в работе ${j.Running}` : ''}${active && eta(s) ? `, осталось ${eta(s)}` : ''}</span></div>
<span class="progress"><i style="width:${pct}%"></i></span>
<div class="parts" id="jobParts" role="toolbar" focusgroup="toolbar wrap" aria-label="${range ? `Части ${range.from}–${range.to}` : 'Состояние частей'}">${cells
        .map((p) => {
          if (p.Count) return `<button type="button" data-piece="${p.From}-${p.To}" data-focus="piece-${p.From}" class="${p.State}" title="${bucketText(p)}" aria-label="${bucketText(p)}. Показать части"></button>`;
          const name = `Часть ${p.Index}: ${states[p.State]}${p.Worker ? ', ' + p.Worker : ''}${p.Attempts ? ', попыток ' + (p.Attempts + 1) : ''}`;
          return `<button type="button" data-part="${p.Index}" data-focus="part-${p.Index}" class="${p.State}${p.Attempts ? ' retry' : ''}" title="${esc(name + (p.Error ? '\n' + p.Error : ''))}" aria-label="${esc(name)}"></button>`;
        })
        .join('')}</div>
${range ? `<button type="button" class="link" data-piece="">${icon('undo', 16)}Все части, показаны ${range.from}–${range.to}</button>` : ''}
<div class="byWorker">${[...per].map(([w, v]) => `<div><b>${esc(w)}</b><span>готово ${v.done}${v.running ? `, в работе ${v.running}` : ''}</span></div>`).join('')}</div></div>`;
    }
    html += runLive(s, j);
    if (state === 'pending' || j.Held) html += waitHTML(j, wait);
    if (j.Trial) html += '<p class="fit slim">Пробный запуск: результат хранится отдельно и не инициирует последующие запуски.</p>';
    html += meshNote({ ...j, MeshGone: s.MeshGone });
    if (j.FailedParts) html += `<p class="fit wait">Не удалось ${count(j.FailedParts, 'запуск', 'запуска', 'запусков')} из ${j.Plan.Parts}; результат собран из остальных. Первая ошибка: ${esc(j.LastError || '')}</p>`;
    if (j.LastError && active) html += `<h3>Последняя ошибка, задача повторяется</h3><pre class="bad">${esc(j.LastError)}</pre>`;
    if (j.Error) html += `<h3>${failTitle(j)}</h3><pre class="bad">${esc(j.Error)}</pre>${j.Plan?.Mesh && state === 'failed' ? `<div class="row"><button class="primary" data-net="repeat" data-job="${j.ID}">${icon('repeat', 16)}Повторить группу</button></div>` : ''}`;
    if (j.Outputs?.length)
      html += `<h3>Файлы результата</h3><div class="tableWrap"><table class="files chunks"><tbody>${j.Outputs.slice(0, 200)
        .map((o) => `<tr data-fopen="${o.File}" tabindex="0"><td><b>${esc(o.Name)}</b>${o.Part ? `<small class="muted">часть ${o.Part}</small>` : ''}</td><td>${size(o.Size)}</td><td><div class="ops"><button class="ghost" data-fget="${o.File}" title="Скачать">${icon('download', 16)}</button></div></td></tr>`)
        .join('')}</tbody></table></div>${(j.OutputCount || j.Outputs.length) > 200 ? `<p class="hint">Показаны первые 200 из ${j.OutputCount || j.Outputs.length}; все файлы доступны на вкладке «Хранилище».</p>` : ''}`;
    const out = j.Output || (j.Pi ? String(j.Pi) : '');
    const streaming = active && ['local', 'wasm', 'program', 'image'].includes(j.Kind) && !j.Plan;
    const pre = $('output');
    const follow = !pre || pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 20;
    if (streaming && (out || state === 'running'))
      html += `<h3>Вывод программы</h3><pre id="output" class="log live">${esc(out.slice(-200000)) || 'Вывод отсутствует'}</pre>`;
    else if (!streaming && (out || state === 'done'))
      html += `<h3>Результат</h3><pre id="output">${esc(out.replace(/\n\[output truncated\]$/, '').slice(0, 200000)) || 'Пустой вывод'}</pre>${j.Full ? `<p class="hint">Показано начало. Полный вывод, ${size(j.FullSize)}, сохранён <button class="link" data-fopen="${j.Full}">файлом в хранилище</button> и доступен для скачивания.</p>` : out.length > 200000 ? '<p class="hint">Показана начальная часть результата. Полный результат доступен для скачивания.</p>' : ''}
<div class="row"><button data-download="${j.ID}">${icon('download', 16)}Скачать</button><button data-copy="output">${icon('copy', 16)}Скопировать</button></div>`;
    html += runDetails(j);
    if (j.Input) html += `<h3>Входные данные</h3><pre>${esc(j.Input.slice(0, 20000))}</pre>`;
    const facts = [
      ['Тип', esc(j.Profile ? `Профиль ${j.Profile}` : kinds[j.Kind])],
      j.Kind === 'program' ? ['Код', `<code>${esc(j.File)}</code>${j.Command ? `, команда <code>${esc(j.Command)}</code>` : ''}`] : null,
      j.Kind === 'image' ? ['Образ', `<code>${esc(j.Image)}</code>${j.Args?.length ? `, команда <code>${esc(j.Args.join(' '))}</code>` : ''}`] : null,
      j.Kind === 'grep' ? ['Поиск', `«${esc(j.Pattern)}», ${j.Count === 'matches' ? 'все вхождения' : 'строки с текстом'}`] : null,
      j.Dataset ? ['Файл', esc(storedItem(j.Dataset)?.Name || j.Dataset)] : null,
      j.After?.length ? ['После', j.After.map((id) => `<button class="link" data-open="${id}">${esc(jobName(data.Jobs.find((x) => x.ID === id) || { ID: id }))}</button>`).join(', ') + (j.InputFrom ? ', получает её результат' : '')] : null,
      j.Labels?.length ? ['Метки устройств', esc(j.Labels.join(', '))] : null,
      j.Env && Object.keys(j.Env).length ? ['Переменные', nameFacts(Object.keys(j.Env))] : null,
      j.Git ? ['Репозиторий', `<code>${esc(j.Git.repo)}</code>${j.Git.ref ? ` ${esc(j.Git.ref)}` : ''}, коммит <code title="${esc(j.Git.sha || '')}">${esc((j.Git.sha || '').slice(0, 10))}</code>`] : null,
      j.Template ? ['Шаблон', `<a href="#new/templates/${esc(j.Template)}">версия ${j.TemplateVersion}</a>`] : null,
      j.Chain ? ['Цепочка', `<a href="#jobs/chains/${esc(j.Chain)}">этап ${esc(j.Stage)}</a>`] : null,
      j.Params && Object.keys(j.Params).length ? ['Параметры', paramFacts(j.Params)] : null,
      j.Secrets ? ['Секреты', `<code>${esc(Object.keys(j.Secrets).join(', '))}</code>`] : null,
      j.Tools?.length ? ['Требования', esc(j.Tools.join(', '))] : null,
      j.Setup ? ['Подготовка', `<code>${esc(j.Setup)}</code>`] : null,
      j.Mounts?.length ? ['Папки хранилища', j.Mounts.map((m) => esc(m.folder) + (m.write ? ' (запись)' : '')).join(', ')] : null,
      ['Проект', `${j.Project ? `<a href="#jobs/projects/${encodeURIComponent(j.Project)}">${esc(j.Project)}</a> ` : ''}<button class="link" data-jobx="project" data-id="${j.ID}">${j.Project ? 'изменить' : 'добавить в проект'}</button>`],
      j.Notify ? ['Уведомление', `<code>${esc(j.Notify)}</code>${j.Notified ? ', отправлено' : ''}`] : null,
      ['Ресурсы', j.Plan ? `на запуск ${j.Plan.PartCPU || 1} CPU и ${mib(j.Plan.PartMiB)}, одновременно до ${Math.min(j.Plan.Parts || 1e6, Math.floor(j.CPU / (j.Plan.PartCPU || 1)), Math.floor(j.MiB / j.Plan.PartMiB))}${j.GPU ? gpuText(j) : ''}` : `${j.CPU} CPU, ${mib(j.MiB)}${j.GPU ? gpuText(j) : ''}`],
      meshFact({ ...j, MeshGone: s.MeshGone }),
      j.Plan && j.Plan.Merge ? ['Объединение', merges[j.Plan.Merge]] : null,
      j.Attach?.length ? ['Приложенные файлы', j.Attach.map((a) => esc(a.Name)).slice(0, 10).join(', ') + (j.Attach.length > 10 ? ` и ещё ${j.Attach.length - 10}` : '')] : null,
      j.Packages?.length ? ['Библиотеки', esc(j.Packages.join(', '))] : null,
      ['Предел времени', span(j.Timeout || 300) + (j.Plan ? ' на запуск' : '')],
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
    const scheds = (data.Schedules || []).filter((x) => x.Job === j.ID || x.Jobs?.includes(j.ID));
    html += `<h3>Расписание</h3>${
      scheds.length
        ? scheds
            .map(
              (x) =>
                `<div class="sched"><code>${esc(x.Cron)}</code><span class="muted">${x.Paused ? 'приостановлено' : `следующий запуск ${stamp(x.Next)}`}${x.Runs ? `, запусков ${x.Runs}` : ''}</span>${x.Error ? `<span class="badText">${esc(x.Error)}</span>` : ''}<span class="row" style="margin:0"><button class="ghost" data-sched="${x.Paused ? 'schedule-resume' : 'schedule-pause'}" data-sid="${x.ID}">${x.Paused ? 'Возобновить' : 'Приостановить'}</button><button class="ghost danger" data-sched="schedule-delete" data-sid="${x.ID}">Удалить</button></span></div>`,
            )
            .join('')
        : `<button data-jobx="schedule" data-id="${j.ID}">${icon('clock', 16)}Повторять по расписанию</button>`
    }`;
    html += `<div class="actions">${active ? `<button class="danger" data-do="cancel" data-job="${j.ID}">${icon('stop', 16)}Отменить</button>` : `<button class="danger icon" data-do="delete" data-job="${j.ID}" aria-label="Удалить задачу" title="Удалить задачу">${icon('trash', 16)}</button>`}${!active && j.Plan && j.Kind !== 'pi' && (j.Failed || (j.Items || []).some((p) => p.State === 'cancelled')) ? `<button data-do="repeat-failed" data-job="${j.ID}">${icon('repeat', 16)}Повторить завершённые с ошибкой</button>` : ''}${jobActions(j, active)}</div>`;
    sheet(jobName(j), html, { type: 'job', id, stamp: jobStamp(s), priority: j.Priority || 0, live: streaming && state === 'running' });
    roving($('jobParts'));
    if ($('jobCharts')) loadCharts(j.ID, active);
    if (keep) $('sheet').scrollTop = scroll;
    if (streaming && follow && $('output')) $('output').scrollTop = $('output').scrollHeight;
  } finally {
    detailBusy = false;
  }
}
// nameFacts lists names; a long list is folded.
function nameFacts(names) {
  const line = (list) => `<code>${esc(list.join(', '))}</code>`;
  return names.length <= 8 ? line(names) : `${line(names.slice(0, 5))}<details class="more"><summary>Остальные (${names.length - 5})</summary>${line(names.slice(5))}</details>`;
}
// paramFacts lists the answers; empty ones are only counted.
function paramFacts(params) {
  const all = Object.entries(params).map(([k, v]) => [k, v && typeof v === 'object' ? JSON.stringify(v) : v == null ? '' : storeTitle(v) || String(v)]);
  const set = all.filter(([, v]) => v !== '');
  const line = ([k, v]) => `<span class="muted">${esc(k)}:</span> ${esc(v)}`;
  const rest = all.length - set.length;
  const tail = rest ? `<br><span class="muted">не заданы: ${rest}</span>` : '';
  if (set.length <= 8) return set.map(line).join('<br>') + tail;
  return `${set.slice(0, 6).map(line).join('<br>')}<details class="more"><summary>Остальные параметры (${set.length - 6})</summary>${set.slice(6).map(line).join('<br>')}${tail}</details>`;
}
/* What a run tells about itself */
function runLive(s, j) {
  const l = s.Live;
  if (!l || s.State === 'done') return '';
  const pct = l.Progress != null && !j.Plan ? Math.floor(100 * l.Progress) : null;
  return `${pct != null ? `<div class="bigProgress running"><div class="line"><strong>${pct}%</strong><span class="muted">${esc(l.Step || '')}</span></div><span class="progress"><i style="width:${pct}%"></i></span></div>` : l.Step && !j.Plan ? `<p>${esc(l.Step)}</p>` : ''}${l.Message ? `<p class="muted">${esc(l.Message)}</p>` : ''}`;
}
function waitHTML(j, p) {
  if (!p) return j.Held ? '<p class="fit wait">Выдача новых запусков приостановлена. Начатые запуски продолжаются.</p>' : `<p class="fit wait">${esc(reason(j.Plan ? { ...j, CPU: 1, MiB: j.Plan.PartMiB } : j))}</p>`;
  const devs = (p.Devices || []).filter((d) => !d.Now);
  return `<p class="fit wait">${esc(p.Text)}</p>${devs.length ? `<details class="more"><summary>Почему не подходят устройства</summary><ul class="planDevs">${devs.map((d) => `<li class="${d.Max ? '' : 'off'}"><i class="dot ${d.Max ? 'busy' : 'paused'}"></i><span>${esc(d.Name)}</span><small>${esc(d.Reason || '')}</small></li>`).join('')}</ul></details>` : ''}`;
}
const failTitle = (j) => {
  const what = failNames[j.Fail] || '';
  return what.startsWith('ошибка ') ? 'О' + what.slice(1) : 'Ошибка' + (what && ': ' + what);
};
const failAdvice = { environment: 'Проверьте библиотеки, подготовку проекта и требуемые программы.', resources: 'Увеличьте память или диск задачи.', timeout: 'Увеличьте ограничение времени.', network: 'Проверьте связь устройства с Main и повторите.', agent: 'Устройство отключилось; повтор будет выполнен на другом.' };
const useText = (u) => (u ? [u.CPUSeconds ? `CPU ${nf(u.CPUSeconds)} с` : '', u.PeakMiB ? `память до ${mib(Math.round(u.PeakMiB))}` : '', u.GPUPeakMiB ? `видеопамять до ${mib(u.GPUPeakMiB)}` : '', u.DiskMiB >= 1 ? `диск ${mib(Math.round(u.DiskMiB))}` : '', u.NetInMiB + (u.NetOutMiB || 0) >= 1 || u.NetOutMiB >= 1 ? `сеть ${mib(Math.round((u.NetInMiB || 0) + (u.NetOutMiB || 0)))}` : '', u.PrepareMS > 1000 ? `подготовка ${ms(u.PrepareMS)}` : ''].filter(Boolean).join(', ') : '') || 'нет данных';
const triesHTML = (list) => `<ul class="tries">${list.map((t, i) => `<li class="${t.Kind ? 'bad' : ''}"><b>${i + 1}</b><span>${esc(t.Worker || '—')}, ${stamp(t.Started)}${t.MS ? ', ' + ms(t.MS) : ''}${t.From ? `, с контрольной точки ${esc(t.From)}` : ''}${t.Kind ? `<small class="badText">${esc(failNames[t.Kind] || t.Kind)}: ${esc(t.Error || '')}</small>` : `<small>успешно; ${useText(t.Use)}</small>`}${t.Why ? `<small class="muted">Выбор устройства: ${esc(t.Why)}</small>` : ''}</span></li>`).join('')}</ul>`;
function runDetails(j) {
  let html = '';
  if (j.Error && failAdvice[j.Fail]) html += `<p class="hint">${failAdvice[j.Fail]}</p>`;
  if (j.Metrics && Object.keys(j.Metrics).length) html += `<h3>Метрики</h3><div class="metricRow">${Object.entries(j.Metrics).map(([k, v]) => `<span><small>${esc(k)}</small><b>${esc(short(v))}</b></span>`).join('')}</div>`;
  if (['program', 'image', 'local'].includes(j.Kind)) html += `<div id="jobCharts" data-id="${j.ID}" data-own>${chartCache.id === j.ID ? chartCache.html : ''}</div>`;
  if (j.Tries?.length) html += `<h3>Попытки</h3>${triesHTML(j.Tries)}`;
  if (j.Checkpoint) html += `<p class="hint">Последняя контрольная точка: ${esc(j.Checkpoint.Name)}, ${stamp(j.Checkpoint.At)}.</p>`;
  const wait = j.Tries?.[0]?.Started ? j.Tries[0].Started - j.Created : null;
  if (j.Finished && !j.Plan && (j.Tries?.length || j.DurationMS)) html += `<p class="hint">Ожидание ${wait != null ? span(wait) : 'неизвестно'}, выполнение ${ms(j.DurationMS)}. Расход: ${useText(j.Use)}.${j.Place ? ` Среда: ${esc(Object.entries(j.Place).map(([k, v]) => ({ agent: 'агент', os: 'система', image: 'образ' }[k] || k) + ' ' + v).join(', '))}.` : ''}</p>`;
  const items = (j.Items || []).filter((p) => p.Vars || p.State === 'failed' || p.State === 'running' || p.Tries?.length > 1);
  if (items.length)
    html += `<h3>Запуски</h3><ul class="plainList partsT">${items
      .slice(0, 300)
      .map((p) => `<li data-partrow="${p.Index}"><span class="muted">${p.Index}</span><span>${p.Vars ? esc(Object.entries(p.Vars).map(([k, v]) => `${k} = ${v}`).join(', ')) : ''}${p.Error ? `<small class="badText">${esc(failNames[p.Fail] ? failNames[p.Fail] + ': ' : '')}${esc(p.Error)}</small>` : ''}${p.Metrics ? `<small>${esc(Object.entries(p.Metrics).map(([k, v]) => `${k} ${short(v)}`).join(', '))}</small>` : ''}</span><span><span class="state ${p.State}">${states[p.State]}</span>${p.Progress != null ? ` ${Math.floor(100 * p.Progress)}%` : ''}<small>${esc(p.Worker || '')}</small></span><button class="ghost" data-jobx="part" data-id="${j.ID}" data-part="${p.Index}">Подробнее</button></li>`)
      .join('')}</ul>${items.length > 300 ? `<p class="hint">и ещё ${items.length - 300}; полный список — в «Сравнить запуски»</p>` : ''}`;
  return html;
}
let chartCache = { id: '', html: '', at: 0 };
async function loadCharts(id, live) {
  if (chartCache.id === id && (!live || Date.now() - chartCache.at < 4000)) return;
  chartCache = { id, html: chartCache.id === id ? chartCache.html : '', at: Date.now() };
  const d = await work('series', { ID: id }).catch(() => null);
  if (!d) return;
  // Parts of a group are compared on the page of the project instead.
  chartCache.html = Object.entries(d).filter(([, p]) => !p.some((x) => x.Part)).slice(0, 6).map(([k, p]) => lineHTML(k, p)).join('');
  const box = $('jobCharts');
  if (box?.dataset.id === id) put(box, chartCache.html);
}
function jobActions(j, active) {
  const sys = ['build', 'fetch'].includes(j.Kind),
    code = ['program', 'image', 'local', 'wasm'].includes(j.Kind);
  const old = j.Git || j.Template || j.Dataset?.includes('folder:');
  return `${code ? `<button data-jobx="logs" data-id="${j.ID}">${icon('logs', 16)}Журнал</button>` : ''}${active && j.Plan && !j.Plan.Mesh ? `<button data-jobx="${j.Held ? 'release' : 'hold'}" data-id="${j.ID}">${icon(j.Held ? 'play' : 'pause', 16)}${j.Held ? 'Продолжить выдачу' : 'Приостановить выдачу частей'}</button>` : ''}${!active && j.Checkpoint && j.State !== 'done' ? `<button data-jobx="continue" data-id="${j.ID}">${icon('play', 16)}Продолжить с контрольной точки</button>` : ''}${j.Plan || j.Series ? `<button data-jobx="compare" data-id="${j.ID}">${icon('chart', 16)}Сравнить запуски</button>` : ''}${sys ? '' : `<button data-jobx="export" data-id="${j.ID}">${icon('download', 16)}YAML</button><button data-ntedit="${j.ID}">${icon('settings', 16)}Изменить</button>`}${j.Trial ? `<button class="primary" data-ntedit="${j.ID}">${icon('play', 16)}Запустить полностью</button>` : `${old && !sys ? `<button data-jobx="latest" data-id="${j.ID}" title="Повторить с последними версиями кода, шаблона и файлов">${icon('repeat', 16)}С новыми версиями</button>` : ''}${j.Series ? `<button data-jobx="series" data-id="${j.ID}">${icon('repeat', 16)}Повторить всю серию</button>` : ''}<button class="primary" data-jobx="repeat" data-id="${j.ID}">${icon('repeat', 16)}Повторить</button>`}`;
}
document.addEventListener('click', async (e) => {
  const group = e.target.closest('[data-piece]');
  if (group && sheetState?.type === 'job') {
    const [from, to] = group.dataset.piece.split('-').map(Number);
    piece = to ? { job: sheetState.id, from, to } : null;
    const now = piece;
    while (detailBusy) await new Promise((r) => setTimeout(r, 50)); // an update is being drawn
    if (piece !== now || sheetState?.type !== 'job') return;
    await openJob(sheetState.id, true).catch(fail);
    return $('jobParts')?.querySelector('button')?.focus();
  }
  const dot = e.target.closest('.parts [data-part]');
  if (dot && sheetState?.type === 'job') return openPart(sheetState.id, +dot.dataset.part);
  const b = e.target.closest('[data-jobx]');
  if (!b) return;
  const { jobx: what, id } = b.dataset;
  const j = data.Jobs.find((x) => x.ID === id) || {};
  b.disabled = true;
  try {
    if (what === 'logs') return await openLogs(id, jobName(j));
    if (what === 'part') return await openPart(id, +b.dataset.part);
    if (what === 'part-logs') return closeLayer($('modal')), await openLogs(id, jobName(j), +b.dataset.part);
    if (what === 'rerun') return await work('rerun-one', { ID: id, Part: +b.dataset.part }), closeLayer($('modal')), toast('Запуск поставлен в очередь');
    if (what === 'compare') {
      closeLayer($('sheet'));
      cmpQ = { IDs: [j.Series || id], title: jobName(j).replace(/ #\d+$/, ''), back: '#jobs' };
      workKey = '';
      return go('jobs/compare');
    }
    if (what === 'export') {
      const { Text } = await work('export', { ID: id });
      return saveText(fileSafe(jobName(j)) + '.yaml', Text);
    }
    if (what === 'project')
      return formModal('Проект', `<form class="grid"><label>Название<input id="prName" value="${esc(j.Project || '')}" maxlength="100" list="prList" placeholder="Без проекта"></label><datalist id="prList">${[...new Set(data.Jobs.map((x) => x.Project).filter(Boolean))].map((x) => `<option value="${esc(x)}">`).join('')}</datalist><div class="actions"><button class="primary">Сохранить</button></div></form>`, async () => {
        await work('project-set', { IDs: [id], Project: $('prName').value });
        closeLayer($('modal'));
        openJob(id, true);
      });
    if (what === 'schedule')
      return (
        formModal('Повторять по расписанию', `<form class="grid">${j.Series ? '<label class="check"><input type="checkbox" id="sdAll" checked>Повторять всю серию вместо одного варианта</label>' : ''}${schedFields()}<div class="actions"><button class="primary">Создать</button></div></form>`, async () => {
          await act('schedule', { ID: id, WholeSeries: !!$('sdAll')?.checked, ...readSched() });
          closeLayer($('modal'));
          toast('Расписание создано');
          openJob(id, true);
        }),
        bindSched()
      );
    if (what === 'latest') return started(await work('relaunch', { ID: id, Latest: true, RequestID: requestID() }, 600000));
    if (what === 'repeat') await work('relaunch', { ID: id });
    if (what === 'series') await act('repeat', { ID: id, WholeSeries: true });
    if (what === 'hold' || what === 'release') await act(what, { ID: id });
    if (what === 'continue') await act('continue', { ID: id });
    toast({ repeat: 'Задача повторно поставлена в очередь', series: 'Серия поставлена в очередь', hold: 'Новые части не выдаются, начатые продолжаются', release: 'Выдача частей продолжена', continue: 'Задача продолжится с контрольной точки' }[what]);
    // A repeat from the list leaves the person in the list.
    if (b.dataset.row === undefined) openJob(id, true).catch(() => {});
  } catch (err) {
    fail(err);
  } finally {
    b.disabled = false;
  }
});
async function openPart(id, n) {
  const j = await act('detail', { ID: id, Brief: true, From: n, To: n }),
    p = (j.Items || []).find((x) => x.Index === n);
  if (!p) return;
  modal(
    `Запуск № ${n}`,
    `<p><span class="state ${p.State}">${states[p.State]}</span> ${esc(p.Worker || '')}${p.Progress != null ? `, ${Math.floor(100 * p.Progress)}%` : ''}${p.Step ? ', ' + esc(p.Step) : ''}</p>${p.Error ? `<pre class="bad">${esc(p.Error)}</pre>` : ''}${p.Vars ? `<dl class="facts">${Object.entries(p.Vars).map(([k, v]) => `<dt>${esc(k)}</dt><dd>${esc(v)}</dd>`).join('')}</dl>` : ''}${p.Metrics ? `<div class="metricRow">${Object.entries(p.Metrics).map(([k, v]) => `<span><small>${esc(k)}</small><b>${esc(short(v))}</b></span>`).join('')}</div>` : ''}${p.Why ? `<p class="hint">Выбор устройства: ${esc(p.Why)}</p>` : ''}${p.Tries?.length ? `<h3>Попытки</h3>${triesHTML(p.Tries)}` : ''}<div class="actions"><button data-jobx="part-logs" data-id="${id}" data-part="${n}">${icon('logs', 16)}Журнал</button><button data-jobx="rerun" data-id="${id}" data-part="${n}">${icon('repeat', 16)}Повторить этот запуск</button></div>`,
  );
}
$('compare').onclick = () => {
  const q = $('query').value.trim().toLowerCase();
  const list = data.Jobs.filter((j) => (!filter || j.State === filter) && (!q || [j.Name, j.ID, j.Worker, j.Profile].join(' ').toLowerCase().includes(q)) && !['pi', 'build', 'fetch'].includes(j.Kind)).slice(-50);
  if (list.length < 1) return toast('Задачи для сравнения отсутствуют');
  cmpQ = { IDs: list.map((j) => j.ID), title: q ? `Поиск «${q}»` : 'Последние задачи', back: '#jobs' };
  workKey = '';
  go('jobs/compare');
};
function refreshSheet() {
  if (!sheetState || !$('sheet').open) return;
  if (sheetState.type === 'job') {
    const j = data.Jobs.find((x) => x.ID === sheetState.id);
    if (j && (jobStamp(j) !== sheetState.stamp || sheetState.live)) openJob(j.ID, true).catch(() => {});
  }
  if (sheetState.type === 'node') {
    const n = data.Nodes.find((x) => x.Name === sheetState.id);
    // Settings being edited are not redrawn.
    if (n && sheetState.tab !== 'settings') openNode(n.Name, true);
  }
  sheetState.refresh?.();
}

/* Device settings changed live from the panel */
// triSwitch is a three-way choice: as launched, on or off; null picks none.
const triSwitch = (id, cur, can, usual = 'Как при запуске') =>
  `<span class="tri" role="radiogroup">${[
    ['', usual],
    ['on', 'Вкл.'],
    ['off', 'Выкл.'],
  ]
    .map(([v, t]) => `<label><input type="radio" name="${id}" value="${v}" ${cur === v ? 'checked' : ''} ${can ? '' : 'disabled'}>${t}</label>`)
    .join('')}</span>`;

/* New task */
// sendProgram puts a program or an archive of any size on Main in parts; the
// answer names the module descriptions and projects refer to.
const programLimit = () => data.ProgramMiB || 1024;
const programTooLarge = (file) => (file.size > programLimit() * 1048576 ? `Размер файла — ${size(file.size)}, предел — ${mib(programLimit())}. ${may('settings') ? 'Предел изменяется в «Настройки → Пределы»' : 'Предел изменяет администратор'}` : '');
async function sendProgram(file, tell = () => {}) {
  const large = programTooLarge(file);
  if (large) throw Error(large);
  const part = 16 << 20;
  let at = 0,
    upload = '',
    fails = 0;
  for (;;) {
    const piece = file.slice(at, at + part),
      last = at + piece.size >= file.size;
    try {
      const v = new URLSearchParams({ offset: at, file: file.name, ...(upload && { upload }), ...(last && { done: 1 }) });
      const res = await fetch('/work/program?' + v, { method: 'POST', headers: { Authorization: 'Bearer ' + key }, body: piece, signal: AbortSignal.timeout(900000) });
      if (!res.ok) throw Object.assign(Error((await res.text()).trim().slice(0, 300) || 'Ошибка загрузки'), { final: res.status < 500 });
      const kept = await res.json();
      if (last) return kept;
      upload = kept.Upload;
      at = kept.Committed;
      fails = 0;
      tell(at / file.size);
    } catch (e) {
      if (e.final || ++fails > 5) throw e.final ? e : Error('Соединение прервано, программа не загружена');
      await new Promise((r) => setTimeout(r, 1000 * fails));
    }
  }
}
/* Pairing a device: issue a key and hand out ready-to-run commands */
// pairSteps marks the step of the pairing dialog.
const pairSteps = (n) =>
  `<ol class="steps">${['Ресурсы', 'Запуск'].map((t, i) => `<li class="${i + 1 < n ? 'done' : i + 1 === n ? 'now' : ''}"><span>${i + 1 < n ? icon('check', 14) : i + 1}</span><b>${t}</b></li>`).join('')}</ol>`;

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
function pair(o = remembered('pair') || {}) {
  modal(
    'Подключить устройство',
    `${pairSteps(1)}<form id="pairForm" class="grid">
<div class="sizeCards" role="radiogroup" aria-label="Число устройств">${[
      ['', 'Одно устройство', 'Собственный ключ'],
      ['1', 'Несколько устройств', 'Общий токен'],
    ]
      .map(([v, t, d]) => `<label><input type="radio" name="pShared" value="${v}" ${!!v === !!o.shared ? 'checked' : ''} ${o.key ? 'disabled' : ''}><span><b>${t}</b><small>${d}</small></span></label>`)
      .join('')}</div>
<label><span id="pNameLabel"></span><input id="pName" maxlength="64" required pattern="[\\p{L}0-9._\\-]{1,64}" value="${esc(o.name || '')}" ${o.key ? 'readonly' : ''} autocomplete="off"></label>
<p class="hint" id="pSharedHint" hidden>Установщик применим к любому числу устройств. Имена формируются по названиям компьютеров.</p>
<section class="pairGroup"><h4>Предоставляемые ресурсы</h4>
<label class="check"><input type="checkbox" id="pMax" ${o.max === false ? '' : 'checked'}>Все, за исключением системного резерва</label>
<div class="cols" id="pLimits" hidden><label>CPU<input id="pCPU" type="number" value="${o.cpu || 2}" min="1" max="4096"></label><label>Память, МиБ<input id="pMem" type="number" value="${o.mem || 2048}" min="128"></label></div></section>
<section class="pairGroup"><h4>Разрешения</h4>
<label class="check"><input type="checkbox" id="pCode" ${o.code ? 'checked' : ''}>Выполнение кода: программы, скрипты, сборка проектов</label>
<p class="hint" id="pCodeHint" hidden>Код выполняется с правами пользователя, запустившего агент.</p>
<label class="check"><input type="checkbox" id="pHost" ${o.host ? 'checked' : ''}>Размещение сайтов и приложений</label>
<div class="pairSub" id="pHostRow" hidden><label>Порт для прямого доступа<input id="pPort" type="number" min="1" max="65535" value="${o.port || ''}" placeholder="Необязательно. По умолчанию используется туннель"></label></div>
<label class="check"><input type="checkbox" id="pDocker" ${o.docker ? 'checked' : ''}>Запуск контейнеров Docker</label>
<label class="check"><input type="checkbox" id="pGPU" ${o.gpu ? 'checked' : ''}>Использование видеокарты</label></section>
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
      const { max, cpu, mem, gpu, code, host, docker } = next;
      remember('pair', { max, cpu, mem, gpu, code, host, docker, shared: next.shared });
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
  if (o.gpu && os === 'android') (out.gpu = false), notes.push('Видеокарта телефона не используется.');
  if (o.gpu && os === 'docker') notes.push('Контейнер получает только видеокарты NVIDIA. Для AMD и Intel установите агент без контейнера.');
  if (o.docker && (os === 'android' || os === 'docker')) (out.docker = false), notes.push(os === 'docker' ? 'Агент в контейнере не запускает другие контейнеры.' : 'Контейнеры на Android не запускаются.');
  if (os === 'android' && o.max) Object.assign(out, { max: false, cpu: 'max', mem: 1024 }), notes.push('Android останавливает программы, которые занимают много памяти, поэтому выделяется 1 ГиБ. Объём изменяется на предыдущем шаге.');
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

// The commands fetch a script Main makes for this device (installer.go): the
// choices travel in "o", the key in the header.
// removeCommand undoes what the connecting command did.
const removeCommand = (os, name) =>
  os === 'windows' ? `powershell -ExecutionPolicy Bypass -Command "& (Join-Path ([Environment]::GetFolderPath('LocalApplicationData')) OrbitaAgent\\uninstall.ps1)"` : os === 'docker' ? `docker rm -f ${containerName(name)}` : 'sh ~/.orbita-agent/uninstall.sh';
const removeNote = (os) => (os === 'docker' ? 'Данные остаются в томе Docker.' : os === 'windows' ? 'Для cmd и PowerShell. Останавливает агент, удаляет автозапуск, программу и ключ.' : 'Останавливает агент, удаляет автозапуск, программу и ключ.');
// containerName: Docker takes Latin letters only, other names get a number.
function containerName(name) {
  const low = name.toLowerCase(),
    plain = low.replace(/[^a-z0-9_.-]/g, '').replace(/^[-_.]+/, '');
  if (plain === low) return 'orbita-agent-' + low;
  let h = 5381;
  for (const c of low) h = ((h * 33) ^ c.codePointAt(0)) >>> 0;
  return `orbita-agent-${plain ? plain + '-' : ''}${h.toString(36)}`;
}
const shq = (s) => "'" + String(s).replace(/'/g, "'\\''") + "'";
function pairingCommands(o, key) {
  const local = location.protocol === 'http:';
  const base = local ? 'http://127.0.0.1:' + location.port : location.origin;
  const encode = (x) => btoa(String.fromCharCode(...new TextEncoder().encode(JSON.stringify(x)))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  const choice = { Server: base, Name: o.name, Shared: !!o.shared, CPU: o.max || o.cpu === 'max' ? 0 : o.cpu, MiB: o.max ? 0 : o.mem, GPU: !!o.gpu, Code: !!o.code, Hosting: !!o.host, Docker: !!o.docker, Port: o.port || 0, Work: o.work || '', Lang: LANG };
  // A Main in Docker on this computer shares its network with the agent; one
  // that runs on the computer itself is reached through host.docker.internal.
  const near = local ? ({ Local: data.InDocker ? 'main' : 'host', Peer: +location.port || 80 }) : {};
  const box = { ...near, Container: containerName(o.name) };
  const url = (kind, extra = {}) => `${base}/agent/${kind}?o=${encode(Object.fromEntries(Object.entries({ ...choice, ...extra }).filter(([, v]) => v)))}`;
  const sh = (u, plain) =>
    plain ? `curl -fsSL -H 'Authorization: Bearer ${key}' '${u}' | sh` : `H='Authorization: Bearer ${key}'; U='${u}'; if command -v curl >/dev/null; then curl -fsSL -H "$H" "$U"; else wget -qO- --header="$H" "$U"; fi | sh`;
  // One line for cmd, PowerShell and the "Run" window alike.
  const win = (u) => `powershell -NoProfile -ExecutionPolicy Bypass -Command "irm '${u}' -Headers @{Authorization='Bearer ${key}'} | iex"`;
  const platform = { macos: 'darwin', android: 'android' }[o.os] || 'linux';
  const args = `worker -server ${base} -name ${o.shared ? 'auto' : o.name} -cpu ${choice.CPU || 'max'} -memory-mib ${choice.MiB || 'max'}${o.gpu ? ' -gpu' : ''}${o.code ? ' -allow-code' : ''}${o.host ? ' -allow-hosting' : ''}${o.docker ? ' -allow-docker' : ''}${o.port ? ` -host-listen :${o.port}` : ''}`;
  return {
    local,
    base,
    unix: sh(url('install.sh'), o.os !== 'linux'),
    windows: win(url('install.ps1')),
    dockerUnix: sh(url('install-docker.sh', box)),
    dockerWindows: win(url('install-docker.ps1', box)),
    script: { sh: url('install.sh') },
    onceUnix: [`export CLUSTER_WORKER_TOKEN=${shq(key)}`, `curl -fsSL -H "Authorization: Bearer $CLUSTER_WORKER_TOKEN" ${base}/agent/${platform}-$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/') -o orbita-agent && chmod +x orbita-agent`, './orbita-agent ' + args].join('\n'),
    onceWindows: `$env:CLUSTER_WORKER_TOKEN='${key}'; Invoke-WebRequest -UseBasicParsing -Headers @{Authorization="Bearer $env:CLUSTER_WORKER_TOKEN"} -Uri '${base}/agent/windows-amd64' -OutFile cluster.exe; .\\cluster.exe ${args}`,
  };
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
  const line = (id, text) => `<div class="cmdbox"><pre id="${id}" class="cmd">${esc(text)}</pre><button type="button" class="ghost icon" data-copy="${id}" aria-label="Скопировать" title="Скопировать">${icon('copy', 16)}</button></div>`;
  const removal = (os) => `<p class="hint">Повторный запуск команды обновляет агент.</p>${block('removeCmd', 'Удаление агента', removeCommand(os, o.name), removeNote(os))}`;
  const others = (kind, once) =>
    `<details class="more"><summary>Другие способы</summary><div class="row"><button type="button" data-file="${kind}">${icon('download', 16)}Скачать установщик файлом</button></div>${once}</details>`;
  const unix = (note) => `${block('unixCmd', 'Выполните в терминале (bash, zsh, sh)', c.unix, note)}
${removal('linux')}
${others('sh', block('unixOnce', 'Однократный запуск, без автозапуска', c.onceUnix))}`;
  const termux = () => `<ol class="todo"><li><b>Установите Termux</b> из <a href="https://f-droid.org/packages/com.termux/" target="_blank" rel="noopener">F-Droid</a>. Версия из Google Play не поддерживается.</li>
<li><b>Откройте Termux и вставьте команду</b>${line('andCmd', `pkg install -y curl${o.code ? ' python' : ''} && ${c.unix}`)}</li>
<li><b>Отключите для Termux экономию заряда</b> в настройках Android, иначе система остановит агент в фоне.</li></ol>
<p class="hint">Для запуска вместе с телефоном установите Termux:Boot.</p>${removal('android')}`;
  const app = () =>
    !data.AgentBuilds?.['android-apk']
      ? '<p class="fit wait">На Main нет файла orbita.apk. Обновите комплект Орбиты или выберите Termux.</p>'
      : onPhone
        ? `<ol class="todo"><li><b>Откройте страницу подключения</b>. На ней доступны загрузка приложения и передача ключа.<div class="row"><a class="button primary" href="${esc(link)}" target="_blank" rel="noopener">Открыть</a></div></li></ol>
<p class="hint">Android 8 и новее, 64-битный процессор ARM.</p>`
        : `<div class="tfaPair"><div class="qr" id="appQR" role="img" aria-label="QR-код страницы подключения"></div>
<ol class="tfaSteps"><li><b>Отсканируйте код камерой телефона</b><span>Откроется страница Main. Код содержит ключ: не передавайте его третьим лицам.</span></li>
<li><b>Скачайте и установите приложение</b><span>Android запрашивает разрешение на установку из браузера; возможно предупреждение Play Защиты о неизвестном приложении.</span></li>
<li><b>Нажмите «Подключить» на той же странице</b><span>и разрешите приложению работать в фоне.</span></li></ol></div>
<p class="hint">Android 8 и новее, 64-битный процессор ARM. Агент работает в фоне, запускается вместе с телефоном и обновляется автоматически.</p>
<details class="more"><summary>Без камеры: ссылка и файл</summary>${block('appLink', 'Ссылка подключения', link, 'Откройте её на телефоне или вставьте в приложение.')}<div class="row"><button type="button" data-file="apk">${icon('download', 16)}Скачать APK</button></div></details>`;
  const panel = {
    windows: () => `${block('winCmd', 'Выполните в командной строке (cmd) или PowerShell', c.windows, 'Агент работает в фоне и запускается при входе в систему. Права администратора не требуются; при запуске от имени администратора дополнительно открывается порт прямого обмена.')}
${removal('windows')}
${others('win', block('winOnce', 'Однократный запуск в окне PowerShell, без автозапуска', c.onceWindows))}`,
    macos: () => unix('Агент работает в фоне и запускается при входе в систему.'),
    linux: () => unix('Агент работает как служба systemd: от root — системная, иначе пользовательская. Без systemd используется cron.'),
    android: () => `<div class="sizeCards" role="radiogroup" aria-label="Способ установки">${[
      ['', 'Приложение', 'Файл APK, ввод данных не требуется'],
      ['1', 'Termux', 'Одной командой; доступны Python и Node.js'],
    ]
      .map(([v, t, d]) => `<label><input type="radio" name="pTermux" value="${v}" ${!!v === !!o.termux ? 'checked' : ''}><span><b>${t}</b><small>${d}</small></span></label>`)
      .join('')}</div>${o.termux ? termux() : app()}`,
    docker: () => {
      const bash = block('dockerBash', 'Linux и macOS: bash', c.dockerUnix),
        cmd = block('dockerCmd', 'Windows: cmd или PowerShell', c.dockerWindows);
      return `${thisPlatform() === 'windows' ? cmd + bash : bash + cmd}
<p class="hint">Команда загружает агент с Main, собирает образ на устройстве и запускает контейнер. Данные хранятся в томе и сохраняются при обновлении.</p>
${removal('docker')}`;
    },
    browser: () => `<ol class="todo"><li><b>Скачайте расширение</b> и распакуйте архив в постоянную папку<div class="row"><button type="button" class="primary" data-file="ext">${icon('download', 16)}Скачать расширение</button></div></li>
<li><b>Откройте страницу расширений</b><div class="cmdbox"><pre id="extPage" class="cmd">chrome://extensions</pre><button type="button" class="ghost icon" data-copy="extPage" aria-label="Скопировать" title="Скопировать">${icon('copy', 16)}</button></div></li>
<li><b>Включите «Режим разработчика»</b>, нажмите «Загрузить распакованное расширение» и выберите папку.</li></ol>
<p class="hint">Поддерживаются Chrome, Edge, Яндекс Браузер, Opera и Brave. Агент работает при открытом браузере и выполняет модули WebAssembly, поиск текста и расчёт π.</p>`,
  }[o.os]();
  const other = c.local && o.os === 'android';
  modal(
    'Подключить ' + o.name,
    `${pairSteps(2)}
<div class="platforms" role="radiogroup" aria-label="Запуск">${Object.entries(pairPlatforms)
      .map(([k, [t, ic, d]]) => `<label><input type="radio" name="pOS" value="${k}" ${k === os ? 'checked' : ''}><span>${icon(ic, 22)}<b>${t}</b><small>${d}</small></span></label>`)
      .join('')}</div>
${notes.length ? `<p class="fit wait">${notes.join(' ')}</p>` : ''}
${c.local ? `<p class="fit wait">Панель открыта по локальному адресу, поэтому подключится только этот компьютер.${o.shared ? ' Общий токен применим только к нескольким агентам на нём.' : ''}${other ? ' Телефону он недоступен.' : ''} Для других устройств откройте панель по публичному адресу Main.</p>` : ''}
<div id="pairPanel" class="pairPanel">${panel}</div>
<div class="pairWait" id="pairWait"><span class="spinner" aria-hidden="true"></span>${o.shared ? 'Ожидание подключения устройств' : `Ожидание подключения: ${esc(o.name)}`}…</div>
<details class="more"><summary>${o.shared ? 'Общий токен' : 'Ключ устройства'}</summary><p class="hint">Включён в установщик и команды. Отображается однократно.</p><div class="keyline"><pre id="secret" class="secret">${esc(key)}</pre><button type="button" class="ghost icon" data-copy="secret" title="Скопировать ключ" aria-label="Скопировать ключ">${icon('copy', 16)}</button></div></details>
<div class="actions"><button type="button" id="pBack">Назад</button><button type="button" class="primary" data-close-modal>Готово</button></div>`,
  );
  $('pBack').onclick = () => pair({ ...all, os });
  if ($('appQR'))
    act('connect-qr', { Input: link })
      .then((r) => $('appQR') && ($('appQR').innerHTML = r.QR))
      // A long name or address does not fit into the code; the link remains.
      .catch(() => $('appQR') && ($('appQR').textContent = 'Ссылка превышает допустимую длину QR-кода и приведена ниже.'));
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
    if (b?.dataset.file === 'win') save(`orbita-${o.name}.cmd`, ['@echo off', 'chcp 65001 >nul', 'rem Orbita agent. Keep this file private: it contains the key.', c.windows.replaceAll('%', '%%'), 'pause', ''].join('\r\n'), 'application/octet-stream');
    if (b?.dataset.file === 'sh') {
      b.disabled = true;
      try {
        const r = await fetch(c.script.sh, { headers: { Authorization: 'Bearer ' + key } });
        if (!r.ok) throw new Error(await r.text());
        save(`orbita-${o.name}.sh`, await r.text(), 'text/x-sh');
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
    `<h3 style="margin-top:0">Клавиши</h3><dl class="facts keyList"><dt><kbd>N</kbd></dt><dd>Новая задача</dd><dt><kbd>/</kbd></dt><dd>Поиск по задачам</dd><dt><kbd>Ctrl</kbd> <kbd>Enter</kbd></dt><dd>Запустить задачу или сохранить форму</dd><dt><kbd>1</kbd>–<kbd>9</kbd></dt><dd>Разделы</dd><dt><kbd>Esc</kbd></dt><dd>Закрыть окно</dd></dl>
<h3>Обновление данных</h3><p>Состояние обновляется при каждом изменении. Через 30 секунд без связи устройство считается отключённым, его задачи возвращаются в очередь.</p>
<h3>Дорожки устройств</h3><p>Ячейка соответствует одному CPU, цвет — занимающей его задаче. Линии под ячейками показывают фактическую нагрузку и использование памяти.</p>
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
$('sort').value = localStorage.getItem('jobs-sort') || 'new';
$('sort').onchange = () => {
  localStorage.setItem('jobs-sort', $('sort').value);
  page = 0;
  render();
};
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
  // The main action of a form without leaving the keyboard.
  if (e.key === 'Enter' && (e.ctrlKey || e.metaKey) && !e.repeat) {
    const layer = ['confirm', 'modal', 'sheet'].map($).find((d) => d.open);
    const main = layer ? layer.id !== 'confirm' && layer.querySelector('form button.primary:not([type="button"])') : view === 'new' && document.querySelector('#newBody .planActs .primary');
    if (main && main.checkVisibility()) {
      e.preventDefault();
      if (!main.disabled) main.click();
    }
    return;
  }
  const open = [...document.querySelectorAll('dialog')].some((d) => d.open);
  if (e.key === 'Enter' && e.target.matches('tr[data-job], .lane, .hostrow.open, .item[data-open]')) {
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
  else if (/^[1-9]$/.test(e.key) && views()[+e.key - 1]) go(views()[+e.key - 1]);
});

document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-open], button, tr[data-job], .lane, .hostrow.open, a[data-status]');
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
      if (d.sched === 'schedule-delete' && !(await ask('Удалить расписание?', 'Повторные запуски прекратятся. Результаты выполненных запусков сохранятся.', 'Удалить'))) return;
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
      if (['revoke', 'join-revoke'].includes(d.do)) {
        const s = await act('revoke-check', d.do === 'revoke' ? { Name: d.name } : { Input: d.name });
        if (s.Files) confirmText[1] = `Только здесь хранятся данные ${count(s.Files, 'файла', 'файлов', 'файлов')} (${size(s.Size)}): они станут недоступны. Чтобы сохранить их, сначала выведите устройство в разделе «Хранилище → Размещение» и дождитесь переноса. ${confirmText[1]}`;
      }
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
          pause: 'Назначение задач приостановлено',
          resume: 'Назначение задач возобновлено',
          repeat: 'Задача повторно поставлена в очередь',
          'repeat-failed': 'Запуски, завершённые с ошибкой, поставлены в очередь',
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
