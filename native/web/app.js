'use strict';
const $ = (id) => document.getElementById(id);
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => '&#' + c.charCodeAt(0) + ';');
const states = {
  done: 'Готово',
  running: 'В работе',
  pending: 'В очереди',
  failed: 'Ошибка',
  cancelled: 'Отменена',
};
const kinds = { pi: 'Расчёт π', wasm: 'WebAssembly', local: 'Программа' };
const gb = (m) => (m >= 1024 ? fmt(m / 1024) + ' ГиБ' : fmt(m) + ' МиБ');
const fmt = (n) => n.toLocaleString('ru-RU', { maximumFractionDigits: 2 });
const cpuLabel = (v) => (v > 0 && v < 0.005 ? '&lt;0,01' : fmt(v));
const when = (t) =>
  t
    ? new Date(t * 1000).toLocaleString('ru-RU', {
        day: '2-digit',
        month: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
      })
    : '—';
const jobname = (j) => j.Name || kinds[j.Kind] || j.ID;
const duration = (j) =>
  j.State === 'running'
    ? Math.max(0, Math.floor(Date.now() / 1000 - j.Started)) + ' с'
    : !['done', 'failed'].includes(j.State)
      ? '—'
      : j.DurationMS < 1000
        ? j.DurationMS + ' мс'
        : fmt(j.DurationMS / 1000) + ' с';
let key = sessionStorage.getItem('admin') || '',
  data = { Nodes: [], Jobs: [], Keys: [] },
  page = 0,
  tab = 'home',
  last,
  detailID,
  noticeTimer;
const box = $('modal');
function notice(text) {
  $('toast').hidden = false;
  $('toast').textContent = text;
  clearTimeout(noticeTimer);
  noticeTimer = setTimeout(() => ($('toast').hidden = true), 3300);
}
function error(err) {
  if (box.open) $('error').textContent = err.message;
  else notice(err.message);
}
function modal(title, html, wide = false) {
  detailID = null;
  box.classList.toggle('large', wide);
  $('title').textContent = title;
  $('content').innerHTML = html;
  $('error').textContent = '';
  if (!box.open) box.showModal();
  box.scrollTop = 0;
}
$('close').onclick = () => box.close();
box.onclose = () => {
  detailID = null;
  $('content').replaceChildren();
};
function ask(title, body, action) {
  const el = $('confirmBox');
  $('question').textContent = title;
  $('consequence').textContent = body;
  $('yes').textContent = action;
  el.returnValue = '';
  el.showModal();
  return new Promise((ok) => (el.onclose = () => ok(el.returnValue === 'yes')));
}
function theme(dark) {
  document.documentElement.dataset.theme = dark ? 'dark' : 'light';
  $('theme').title = dark ? 'Светлая тема' : 'Тёмная тема';
  $('theme').ariaLabel = $('theme').title;
  $('theme').innerHTML = icon(dark ? 'sun' : 'moon');
}
theme(localStorage.getItem('orbita-theme') === 'dark');
$('theme').onclick = () => {
  theme(document.documentElement.dataset.theme !== 'dark');
  localStorage.setItem('orbita-theme', document.documentElement.dataset.theme);
};
$('reveal').onclick = () => {
  const hidden = $('token').type === 'password';
  $('token').type = hidden ? 'text' : 'password';
  $('reveal').innerHTML = icon(hidden ? 'hide' : 'eye');
  $('reveal').ariaLabel = hidden ? 'Скрыть ключ' : 'Показать ключ';
};
function logout() {
  key = '';
  sessionStorage.removeItem('admin');
  $('shell').hidden = true;
  $('login').hidden = false;
  box.close();
  $('confirmBox').close();
  $('token').value = '';
  if ($('token').type === 'text') $('reveal').click();
  data = { Nodes: [], Jobs: [], Keys: [] };
  $('problem').textContent = '';
  $('query').value = $('nodeQuery').value = $('filter').value = '';
  render();
}
$('logout').onclick = logout;
async function api(path, body = {}) {
  const current = key;
  let res;
  try {
    res = await fetch('/' + path, {
      method: 'POST',
      headers: { Authorization: 'Bearer ' + current, 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(20000),
    });
  } catch {
    throw Error('Не удалось связаться с Main. Проверьте подключение.');
  }
  if (current !== key) throw Error('Сеанс завершён');
  if (res.status === 401) {
    logout();
    throw Error('Неверный ключ. Вставьте только значение после знака «=».');
  }
  if (!res.ok) throw Error((await res.text()).slice(0, 260) || 'Ошибка Main');
  return res.json();
}
const act = (Action, props) => api('action', { Action, ...props });
let busy = false,
  again = false;
async function refresh() {
  if (!key) return;
  if (busy) {
    again = true;
    return;
  }
  busy = true;
  try {
    const k = key;
    const response = await api('status');
    if (key !== k) return;
    data = response;
    $('shell').hidden = false;
    $('login').hidden = true;
    $('health').lastElementChild.textContent = 'В сети';
    $('health').className = '';
    $('offline').hidden = true;
    $('clock').textContent = 'Обновлено в ' + new Date().toLocaleTimeString('ru-RU');
    render();
    if (box.open && $('submitJob')) $('submitJob').updateFit?.();
    if (box.open && detailID) {
      const current = data.Jobs.find((j) => j.ID === detailID);
      if (current && stamp(current) !== last) await detail(current.ID);
    }
  } catch (e) {
    $('health').lastElementChild.textContent = 'Нет связи';
    $('health').className = 'off';
    $('offline').hidden = false;
    $('problem').textContent = e.message;
  } finally {
    busy = false;
    if (again) {
      again = false;
      refresh();
    }
  }
}
$('retry').onclick = refresh;
$('auth').onsubmit = async (e) => {
  e.preventDefault();
  key = $('token')
    .value.trim()
    .replace(/^CLUSTER_ADMIN_TOKEN=/, '');
  if (!key) {
    $('problem').textContent = 'Введите ключ администратора';
    return;
  }
  $('enter').disabled = true;
  $('problem').textContent = '';
  await refresh();
  $('enter').disabled = false;
  if (key && !$('shell').hidden) {
    sessionStorage.setItem('admin', key);
    $('token').value = '';
  } else if ($('shell').hidden) key = '';
};
function route() {
  tab = { nodes: 'nodes', jobs: 'jobs' }[location.hash.slice(1)] || 'home';
  if (!['home', 'nodes', 'jobs'].includes(tab)) tab = 'home';
  page = 0;
  document
    .querySelectorAll('nav a')
    .forEach((b) =>
      b.hash === '#' + tab ? b.setAttribute('aria-current', 'page') : b.removeAttribute('aria-current'),
    );
  $('page').textContent = { home: 'Обзор кластера', nodes: 'Устройства', jobs: 'Задачи' }[tab];
  $('overview').hidden = tab !== 'home';
  $('devices').hidden = tab === 'jobs';
  $('keys').hidden = tab !== 'nodes';
  $('tasks').hidden = tab === 'nodes';
  $('allNodes').hidden = $('allJobs').hidden = tab !== 'home';
  $('filters').hidden = tab !== 'jobs';
  $('nodeFilter').hidden = tab !== 'nodes';
  if (tab !== 'jobs') {
    $('query').value = $('filter').value = '';
    $('sort').value = 'new';
  }
  if (tab !== 'nodes') $('nodeQuery').value = '';
  if (box.open) box.close();
  render();
  window.scrollTo(0, 0);
}
window.onhashchange = route;
function showJobs(status = '', query = '') {
  $('filter').value = status;
  $('query').value = query;
  page = 0;
  box.close();
  if (tab === 'jobs') jobs();
  else location.hash = 'jobs';
}
function put(el, html) {
  if (el._html === html) return;
  const active = el.contains(document.activeElement)
    ? [...el.querySelectorAll('button')].indexOf(document.activeElement)
    : -1;
  el.innerHTML = html;
  el._html = html;
  if (active >= 0) el.querySelectorAll('button')[active]?.focus({ preventScroll: true });
}
const clamp = (v) => Math.min(100, Math.max(0, v || 0));
function bar(v, max, cls = '') {
  return `<div class="track ${cls}"><span style="width:${max ? clamp((v / max) * 100) : 0}%"></span></div>`;
}
function badge(state, text) {
  return `<span class="status ${esc(state)}">${text ? '<i></i>' : icon(state)}${esc(text || states[state])}</span>`;
}
function activity(n) {
  return n.Paused ? 'pending' : n.Free.CPU < n.Total.CPU ? 'running' : 'done';
}
function nodeBadge(n) {
  return badge(activity(n), n.Paused ? 'Пауза' : activity(n) === 'running' ? 'Работает' : 'Свободен');
}
const machine = (n) =>
  `<button class="unit ${n ? 'pc' : 'server'}" ${n ? `data-node="${esc(n.Name)}"` : 'data-main="true"'}>${art(n ? 'pc' : 'main')}<span><i class="${n ? activity(n) : 'done'}"></i><b>${esc(n?.Name || 'Main')}</b></span></button>`;
function diagram(ns, large = false) {
  if (!ns.length)
    return `<div class="island emptyMap">${machine()}<button class="link" data-add="yes">${icon('plus')} Подключить устройство</button></div>`;
  if (ns.length === 1) return `<div class="island">${machine()}${cable}${machine(ns[0])}</div>`;
  if (ns.length === 2)
    return `<div class="island pair">${machine(ns[0])}${cable}${machine()}${cable}${machine(ns[1])}</div>`;
  const limit = large ? ns.length : 4;
  return `<div class="island multi">${machine()}${cable}<div class="branches">${ns
    .slice(0, limit)
    .map(
      (n) =>
        `<button data-node="${esc(n.Name)}" class="branch">${icon('monitor')}<b>${esc(n.Name)}</b><i class="${activity(n)}"></i></button>`,
    )
    .join(
      '',
    )}${ns.length > limit ? `<button class="link" data-expand="yes">Ещё ${ns.length - limit}</button>` : ''}</div></div>`;
}
function expand() {
  modal('Сеть кластера', `<div class="bigmap">${diagram(data.Nodes, true)}</div>`, true);
}
$('expand').onclick = expand;
$('counts').onclick = () => (location.hash = 'nodes');
function metric(ns, attr, name, format, cls) {
  const sum = (f) => ns.reduce((s, n) => s + f(n), 0);
  const total = sum((n) => n.Total[attr]),
    used = sum((n) => n['Used' + attr]),
    available = sum((n) => (n.Paused ? 0 : n.Free[attr]));
  const pct = total ? clamp((used / total) * 100) : 0;
  return `<div class="meter ${cls}"><div class="gauge"><svg viewBox="0 0 80 80" aria-hidden="true"><circle cx="40" cy="40" r="34"/><circle cx="40" cy="40" r="34" pathLength="100" stroke-dasharray="${pct} 100" transform="rotate(-90 40 40)"/></svg><strong>${total ? (pct > 0 && pct < 1 ? '&lt;1' : Math.round(pct)) + '%' : '—'}</strong></div><div><h3>${name}</h3><span>${format(used)} из ${format(total)}</span><small>Доступно ${format(available)}</small></div></div>`;
}
const symbol = (name) => `<span class="symbol ${name}">${icon(name)}</span>`;
function render() {
  const ns = data.Nodes,
    js = data.Jobs;
  if (tab === 'home') {
    put($('network'), diagram(ns));
    $('counts').textContent = 'В сети: ' + ns.length;
    put(
      $('meters'),
      metric(ns, 'CPU', 'Процессор', (v) => cpuLabel(v) + ' CPU', 'cpu') +
        metric(ns, 'MiB', 'Память', gb, 'ram'),
    );
    const keys = ['running', 'pending', 'done'];
    if (js.some((j) => j.State === 'failed')) keys.push('failed');
    put(
      $('states'),
      keys
        .map(
          (s) =>
            `<button data-status="${s}" class="${s}"><span>${icon(s)}${js.filter((j) => j.State === s).length}</span>${states[s]}</button>`,
        )
        .join(''),
    );
  }
  if (tab !== 'jobs') devices();
  if (tab !== 'nodes') jobs();
}
function devices() {
  const q = $('nodeQuery').value.toLowerCase(),
    ns = data.Nodes.filter((n) =>
      [n.Name, n.OS, n.GPU, ...(n.Profiles || [])].join(' ').toLowerCase().includes(q),
    );
  $('nc').textContent = ns.length;
  const items = tab === 'home' ? ns.slice(0, 4) : ns;
  put(
    $('nodes'),
    items
      .map(
        (n) =>
          `<tr data-node="${esc(n.Name)}"><td><button class="identity" data-node="${esc(n.Name)}">${symbol('monitor')}<span><b>${esc(n.Name)}</b><small>${esc(n.OS === 'windows' ? 'Windows' : n.OS === 'linux' ? 'Linux' : n.OS)}</small></span></button></td><td>${nodeBadge(n)}</td><td data-label="CPU">${cpuLabel(n.UsedCPU)} / ${n.Total.CPU}${bar(n.UsedCPU, n.Total.CPU)}</td><td data-label="Память">${gb(n.UsedMiB)} / ${gb(n.Total.MiB)}${bar(n.UsedMiB, n.Total.MiB, 'ram')}</td><td data-label="GPU">${esc(n.GPU) || '—'}${n.GPU && !n.GPUFree ? ' · занята' : ''}</td><td><button class="icon" data-do="${n.Paused ? 'resume' : 'pause'}" data-name="${esc(n.Name)}" title="${n.Paused ? 'Возобновить' : 'Приостановить'} выдачу задач" aria-label="${n.Paused ? 'Продолжить' : 'Пауза'} · ${esc(n.Name)}">${icon(n.Paused ? 'play' : 'pause')}</button></td></tr>`,
      )
      .join('') ||
      `<tr><td colspan="6" class="empty">${q ? 'Устройства не найдены' : 'Нет подключённых устройств. <button class="link" data-add="yes">Подключить</button>'}</td></tr>`,
  );
  put(
    $('keylist'),
    data.Keys.map(
      (k) =>
        `<div class="key">${icon('key')}<b>${esc(k)}</b><span>${data.Nodes.some((n) => n.Name === k) ? 'В сети' : 'Не в сети'}</span><button class="danger" data-do="revoke" data-name="${esc(k)}">Отозвать ключ</button></div>`,
    ).join('') || '<p class="empty">Ключей пока нет</p>',
  );
}
function jobs() {
  const home = tab === 'home',
    q = $('query').value.toLowerCase(),
    f = $('filter').value;
  const all = data.Jobs.filter(
    (j) =>
      (!f || j.State === f) &&
      [j.Name, j.ID, j.Worker, j.Target, j.Profile, kinds[j.Kind]].join(' ').toLowerCase().includes(q),
  );
  if ($('sort').value !== 'old') all.reverse();
  if ($('sort').value === 'active') {
    const rank = (s) => (s === 'running' ? 0 : s === 'pending' ? 1 : 2);
    all.sort((a, b) => rank(a.State) - rank(b.State));
  }
  const pages = Math.ceil(all.length / 12);
  page = Math.max(0, Math.min(pages - 1, page));
  $('jobTitle').textContent = home ? 'Последние задачи' : 'Найдено: ' + all.length;
  const items = home ? all.slice(0, 5) : all.slice(12 * page, 12 * page + 12);
  put(
    $('jobs'),
    items
      .map(
        (j) =>
          `<tr data-id="${esc(j.ID)}"><td><button class="identity" data-id="${esc(j.ID)}">${symbol(j.GPU ? 'gpu' : j.Kind)}<span><b>${esc(jobname(j))}</b><small>${j.Plan ? 'Части: ' + j.Completed + ' / ' + j.Plan.Parts : esc(j.Profile || kinds[j.Kind])}</small></span></button></td><td>${badge(j.State)}</td><td data-label="Устройство">${j.Workers?.length > 1 ? 'Устройств: ' + j.Workers.length : esc(j.Worker || j.Target) || 'Автовыбор'}</td><td data-label="Ресурсы">${j.CPU} CPU · ${gb(j.MiB)}${j.GPU ? ' · GPU' : ''}</td><td data-label="Создана">${when(j.Created)}</td><td data-label="Время">${duration(j)}</td><td>${icon('chevron')}</td></tr>`,
      )
      .join('') ||
      `<tr><td colspan="7" class="empty">${data.Jobs.length ? 'Совпадений нет. <button class="link" data-reset="yes">Сбросить фильтры</button>' : 'Задач пока нет. <button class="link" data-create="*">Запустить первую</button>'}</td></tr>`,
  );
  put(
    $('pager'),
    !home && pages > 1
      ? `<button data-shift="-1" ${!page ? 'disabled' : ''}>Назад</button>${page + 1} / ${pages}<button data-shift="1" ${page + 1 >= pages ? 'disabled' : ''}>Далее</button>`
      : '',
  );
}
$('filter').onchange =
  $('sort').onchange =
  $('query').oninput =
    () => {
      page = 0;
      jobs();
    };
$('nodeQuery').oninput = devices;
function bind(form, fn) {
  $(form).onsubmit = async (e) => {
    e.preventDefault();
    const button = e.submitter || e.target.querySelector('button.primary');
    button.disabled = true;
    $('error').textContent = '';
    try {
      await fn();
    } catch (err) {
      error(err);
    } finally {
      button.disabled = false;
    }
  };
}
$('new').onclick = () => createJob();
function createJob(target = '') {
  const profiles = [...new Set(data.Nodes.flatMap((n) => n.Profiles || []))];
  modal(
    'Новая задача',
    `<form id="submitJob">
 <label>Название<input id="name" maxlength="64" placeholder="Например, обработка выборки"></label>
 <div class="typePicker"><button type="button" data-kind="pi">${icon('pi')}Тест CPU</button><button type="button" data-kind="wasm">${icon('wasm')}WASM</button><button type="button" data-kind="local">${icon('local')}Программа</button></div><label hidden>Тип вычисления<select id="kind"><option value="pi">Тест · расчёт π</option><option value="wasm">Свой файл WebAssembly (WASI)</option><option value="local">Программа на устройстве</option></select></label>
 <div id="piFields"><label>Число шагов<input type="number" id="steps" value="10000000" min="1" max="10000000000"></label></div>
 <div id="wasmFields" hidden><label>Файл .wasm до 8 МиБ<input type="file" id="wasm" accept=".wasm"></label></div>
 <div id="localFields" hidden><label>Профиль программы<input list="profiles" id="profile" placeholder="Имя из файла profiles.json" autocomplete="off"></label><datalist id="profiles">${profiles.map((p) => `<option value="${esc(p)}"></option>`).join('')}</datalist><label><input id="gpu" type="checkbox"> Выделить GPU NVIDIA</label></div>
 <div id="inputFields" hidden><label>Входные данные · stdin<textarea id="input" rows="3" placeholder="Текст или JSON до 64 КиБ"></textarea></label><label id="batchRow"><input type="checkbox" id="batch"> Распределить независимые строки</label></div>
 <label>Выполнение<select id="mode">
 <option value="auto">Автоматически</option>
 <option value="single">На одном устройстве</option>
 <option value="distributed">Распределённо · общий результат</option>
 <option id="parallelMode" value="parallel">Параллельно · отдельные задачи</option>
 </select></label>
 <div id="groupFields" hidden><div class="row"><label>МиБ на часть<input id="partMiB" type="number" min="128" value="256" required></label>
 <label id="partsRow">Число частей<input id="parts" min="2" max="512" type="number" placeholder="Авто"></label>
 <label id="mergeRow">Объединить<select id="merge"><option value="json">Массив JSON</option><option value="lines">По строкам</option><option value="sum">Сумма чисел</option></select></label></div></div><label>Устройство<select id="target"><option value="">Любое подходящее</option>${data.Nodes.map((n) => `<option value="${esc(n.Name)}">${esc(n.Name)} · ${n.Free.CPU} CPU · ${gb(n.Free.MiB)}${n.Paused ? ' · пауза' : ''}</option>`).join('')}</select></label>
 <div class="row"><label><span id="cpuLabel">CPU</span><input id="cpu" value="1" type="number" min="1" max="4096" required></label><label><span id="memLabel">Память, МиБ</span><input id="memory" value="512" type="number" min="128" required></label><label><span id="timeoutLabel">Тайм-аут, с</span><input id="timeout" value="300" min="1" max="86400" type="number" required></label></div>
 <p class="muted" id="hint"></p><p id="fit" role="status"></p><div class="actions"><button class="primary">Поставить в очередь</button></div>
 </form>`,
  );
  const sync = () => {
    const kind = $('kind').value,
      mode = $('mode').value;
    const pi = kind === 'pi',
      parallel = mode === 'parallel',
      distributed = mode === 'distributed';
    for (const name of ['pi', 'wasm', 'local']) $(name + 'Fields').hidden = kind !== name;
    $('parallelMode').disabled = pi;
    if (pi && parallel) {
      $('mode').value = 'auto';
      return sync();
    }
    $('steps').disabled = !pi;
    $('inputFields').hidden = pi;
    $('batchRow').hidden = mode !== 'auto';
    const group = distributed || (!pi && mode === 'auto' && $('batch').checked);
    $('groupFields').hidden = !group;
    $('partMiB').disabled = !group;
    $('partsRow').hidden = !pi;
    $('parts').disabled = !pi || !group;
    $('mergeRow').hidden = pi;
    $('cpu').disabled = kind === 'wasm' && !group;
    if ($('cpu').disabled) $('cpu').value = 1;
    $('cpuLabel').textContent = group ? 'Всего CPU' : 'CPU';
    $('memLabel').textContent = group ? 'Всего МиБ' : 'Память, МиБ';
    $('timeoutLabel').textContent = group ? 'Секунд на часть' : 'Тайм-аут, с';
    $('hint').textContent = parallel
      ? 'Каждая непустая строка станет отдельной задачей со своими лимитами и результатом.'
      : group
        ? (pi
            ? 'Main разделит интервал на части и сложит их вклады в π.'
            : 'Каждая непустая строка — независимый запуск. Ответы собираются по порядку строк.') +
          ' По 1 CPU на часть.'
        : pi && mode === 'auto'
          ? 'Если свободных ресурсов одного агента мало, Main разделит расчёт π. Минимум для деления — 2 CPU и 256 МиБ.'
          : pi
            ? 'Один агент выполняет весь расчёт.'
            : kind === 'wasm'
              ? 'WASI Preview 1. Для распределения подготовьте независимые строки.'
              : 'Один запуск профиля должен помещаться на одном устройстве.';
    match();
  };
  function match() {
    const t = {
      Kind: $('kind').value,
      CPU: +$('cpu').value,
      MiB: +$('memory').value,
      Profile: $('profile').value.trim(),
      GPU: $('kind').value === 'local' && $('gpu').checked,
      Target: $('target').value,
    };
    const nodes = data.Nodes.filter(
      (n) =>
        !n.Paused &&
        (!t.Target || n.Name === t.Target) &&
        (!t.GPU || n.GPUFree) &&
        (t.Kind !== 'local' || n.Profiles?.includes(t.Profile)),
    );
    const full = nodes.filter((n) => t.CPU <= n.Free.CPU && t.MiB <= n.Free.MiB);
    const auto =
      $('mode').value === 'auto' && t.Kind === 'pi' && t.CPU >= 2 && t.MiB >= 256 && !full.length;
    const group = !$('groupFields').hidden || auto;
    const per = auto ? 256 : +$('partMiB').value;
    const size =
      t.Kind === 'pi'
        ? +$('parts').value ||
          Math.min(+$('steps').value, 512, Math.max(2, 2 * Math.min(t.CPU, Math.floor(t.MiB / per))))
        : $('input')
            .value.split(/\r?\n/)
            .filter((s) => s.trim()).length;
    const eligible = nodes.filter((n) => n.Free.CPU && n.Free.MiB >= per);
    const slots = Math.min(
      size,
      t.CPU,
      Math.floor(t.MiB / per),
      eligible.reduce(
        (count, n) =>
          count + Math.min(32, n.Free.CPU, Math.floor(n.Free.MiB / per), t.GPU ? 1 : Infinity),
        0,
      ),
    );
    let valid = true,
      text;
    if (t.Kind === 'local' && !t.Profile) {
      valid = false;
      text = 'Введите имя профиля.';
    } else if (group) {
      if (size < 2 || size > 512 || !Number.isFinite(size)) {
        valid = false;
        text = 'Нужно от 2 до 512 частей.';
      } else if (per < 128 || per > t.MiB) {
        valid = false;
        text = 'Проверьте память одной части.';
      } else if (!slots) {
        valid = false;
        text = 'Ни один свободный агент пока не подходит даже для одной части.';
      } else
        text =
          (auto ? 'Автоделение. ' : '') +
          'Частей: ' +
          size +
          '. Одновременно до ' +
          slots +
          '. Подходящих устройств: ' +
          eligible.length +
          '.';
    } else if (!full.length) {
      valid = false;
      text = reason(t) + ' Задача останется в очереди.';
    } else text = 'Доступно устройств: ' + full.length;
    $('fit').className = valid ? 'match' : 'wait';
    $('fit').textContent = text;
  }
  $('mode').onchange = sync;
  $('batch').onchange = sync;
  $('submitJob').updateFit = match;
  $('target').value = target;
  const pick = (k) => {
    $('kind').value = k;
    for (const b of document.querySelectorAll('[data-kind]'))
      b.setAttribute('aria-pressed', String(b.dataset.kind === k));
    sync();
  };
  for (const b of document.querySelectorAll('[data-kind]')) b.onclick = () => pick(b.dataset.kind);
  $('submitJob').oninput = match;
  $('kind').onchange = () => pick($('kind').value);
  pick('pi');
  $('name').focus();
  bind('submitJob', async () => {
    const kind = $('kind').value;
    const multi = !$('groupFields').hidden;
    const t = {
      Mode: $('mode').value,
      PartMiB: multi ? +$('partMiB').value : 0,
      Parts: multi && kind === 'pi' ? +$('parts').value : 0,
      Merge: multi && kind !== 'pi' ? $('merge').value : '',
      Kind: kind,
      CPU: +$('cpu').value,
      MiB: +$('memory').value,
      Target: $('target').value,
      Timeout: +$('timeout').value,
      Name: $('name').value.trim(),
      Steps: +$('steps').value || 0,
    };
    if (kind === 'wasm') {
      const file = $('wasm').files[0];
      if (!file || file.size > 8388608) throw Error('Выберите модуль до 8 МиБ');
      t.Binary = await new Promise((ok, no) => {
        const reader = new FileReader();
        reader.onload = () => ok(reader.result.split(',')[1]);
        reader.onerror = no;
        reader.readAsDataURL(file);
      });
      t.Name ||= file.name;
    }
    if (kind === 'local') {
      t.Profile = $('profile').value.trim();
      if (!t.Profile) throw Error('Введите имя профиля');
      t.GPU = $('gpu').checked;
      t.Name ||= t.Profile;
    }
    if (kind !== 'pi') {
      t.Input = $('input').value;
      if (multi || t.Mode === 'parallel') {
        t.Batch = t.Input.split(/\r?\n/).filter((s) => s.trim());
        if (t.Batch.length < 2) throw Error('Введите не менее двух независимых строк');
        if (t.Batch.length > (multi ? 512 : 100))
          throw Error(multi ? 'Максимум 512 частей' : 'Максимум 100 заданий');
        t.Input = '';
      }
    }
    const submitted = await api('submit', t);
    box.close();
    $('filter').value = $('query').value = '';
    page = 0;
    $('sort').value = 'new';
    if (tab === 'nodes') location.hash = 'jobs';
    notice(
      submitted.Plan
        ? 'Задача разделена на ' + submitted.Plan.Parts + ' ч.'
        : 'Добавлено задач: ' + (t.Batch?.length || 1),
    );
    await refresh();
  });
}
$('add').onclick = () => {
  modal(
    'Подключить устройство',
    `<form id="pair"><label>Имя устройства<input id="device" maxlength="64" placeholder="Home-PC" required></label>
 <div class="row"><label>CPU<input id="dcpu" type="number" required value="2" min="1" max="4096"></label><label>Память, МиБ<input id="dmem" type="number" required value="2048" min="128"></label></div>
 <p class="muted">Укажите уникальное имя без пробелов. Ключ будет показан один раз. Для 32 ГиБ укажите 32768 МиБ.</p><div class="actions"><button class="primary">Выпустить ключ</button></div></form>`,
  );
  bind('pair', async () => {
    const name = $('device').value.trim(),
      cpu = +$('dcpu').value,
      mem = +$('dmem').value;
    const res = await act('issue', { Name: name });
    const local = location.protocol === 'http:';
    const base = local ? 'http://127.0.0.1:' + location.port : location.origin;
    const cmd = `worker -server ${base} -name ${name} -cpu ${cpu} -memory-mib ${mem}`;
    modal(
      'Ключ для ' + name,
      `<p>Сохраните ключ. После закрытия окна он больше не отображается.</p><pre id="secret">${esc(res.Token)}</pre><button id="copy">Скопировать ключ</button>
  <h3>Windows · PowerShell</h3><pre id="winCmd">$env:CLUSTER_WORKER_TOKEN = Read-Host 'Worker token'
.\\cluster.exe ${esc(cmd)}</pre>
  <button type="button" data-copy="winCmd">Скопировать команду</button><h3>Docker</h3><p class="muted">Запишите в worker.env строку CLUSTER_WORKER_TOKEN=ключ. Сначала загрузите образ из архива.</p>
  <pre id="dockerCmd">docker run -d ${local ? '--network container:orbita-main ' : ''}--env-file worker.env --cpus=${cpu} --memory=${mem}m --memory-swap=${mem}m local/cluster-node:1.3 ${esc(local ? cmd.replace(base, 'http://127.0.0.1:8080') : cmd)} -profiles /opt/orbita/docker.json</pre><button type="button" data-copy="dockerCmd">Скопировать команду</button>${local ? '<p class="muted">Локальный режим. Команда Docker рассчитана на Main из комплекта Compose. Для других ПК нужен HTTPS-адрес VPS.</p>' : ''}`,
    );
    $('copy').onclick = async () => {
      try {
        await navigator.clipboard.writeText(res.Token);
        $('copy').textContent = 'Скопировано';
      } catch {
        $('copy').textContent = 'Выделите ключ вручную';
      }
    };
    await refresh();
  });
};
function reason(j) {
  let candidates = data.Nodes.filter((n) => !j.Target || j.Target === n.Name);
  if (!candidates.length) return 'Нет подключённого устройства для этой задачи.';
  if (candidates.every((n) => n.Paused)) return 'Выдача заданий приостановлена.';
  candidates = candidates.filter((n) => !n.Paused);
  if (j.Kind === 'local' && !candidates.some((n) => n.Profiles?.includes(j.Profile)))
    return 'Нужен профиль ' + j.Profile + '.';
  if (j.Kind === 'local') candidates = candidates.filter((n) => n.Profiles?.includes(j.Profile));
  if (j.GPU && !candidates.some((n) => n.GPUFree)) return 'Нет свободной видеокарты.';
  if (j.GPU) candidates = candidates.filter((n) => n.GPUFree);
  if (!candidates.some((n) => n.Free.CPU >= j.CPU && n.Free.MiB >= j.MiB))
    return 'Недостаточно свободных CPU или памяти на одном устройстве.';
  return 'Подходящее устройство пока не опросило сервер.';
}
function groupPanel(j) {
  if (!j.Plan) return '';
  const { Parts, PartMiB, Merge, Mode } = j.Plan;
  const percent = Math.floor((100 * j.Completed) / Parts);
  const labels = { pi: 'Интеграл π', json: 'Массив JSON', sum: 'Сумма чисел', lines: 'По строкам' };
  const parts = j.Items || [];
  const totals = new Map();
  for (const part of parts) {
    if (!part.Worker) continue;
    const stats = totals.get(part.Worker) || { done: 0, running: 0 };
    if (part.State === 'done') stats.done++;
    if (part.State === 'running') stats.running++;
    totals.set(part.Worker, stats);
  }
  return `<section class="progressGroup"><div><b>${Mode === 'auto' ? 'Автоделение' : 'Распределённая задача'}</b><strong>${percent}%</strong></div>
 <progress max="${Parts}" value="${j.Completed}"></progress>
 <p>Готово ${j.Completed} из ${Parts} · В работе ${j.Running}</p>
 <small>1 CPU и ${gb(PartMiB)} на часть · ${labels[Merge]}</small>
 ${[...totals].map(([name, s]) => `<div class="workerLine"><b>${esc(name)}</b><span>Готово ${s.done} · В работе ${s.running}</span></div>`).join('')}
 <details id="partsList"><summary>Все части</summary><div class="partList">${parts.map((p) => `<div><span>№ ${p.Index}</span><b>${esc(p.Worker) || '—'}</b>${badge(p.State)}</div>`).join('')}</div></details></section>`;
}
const stamp = (j) => [j.State, j.Completed, j.Running, j.Worker].join(':');
async function detail(id) {
  const j = await act('detail', { ID: id }),
    item = data.Jobs.find((t) => t.ID === id) || j;
  if (detailID !== id) return;
  const scroll = box.scrollTop,
    expanded = $('partsList')?.open,
    inside = document.querySelector('.partList')?.scrollTop;
  if (j.Plan) {
    item.State = j.State;
    item.Completed = j.Completed;
    item.Running = j.Running;
    item.Worker = j.Worker;
  }
  const active = ['pending', 'running'].includes(item.State);
  modal(
    jobname(j),
    `${badge(item.State)} <span class="muted">${esc(item.Worker || j.Target || 'Автовыбор')} · ${duration(item)}</span>
 <p style="margin-top:14px">${esc(j.Profile || kinds[j.Kind])} · ${j.CPU} CPU · ${gb(j.MiB)}${j.GPU ? ' · GPU' : ''} · ${j.Timeout || 300} с</p>
 <small>${j.ID}</small>${groupPanel(j)}
 ${item.State === 'pending' ? `<p>${esc(reason(j.Plan ? { ...j, CPU: 1, MiB: j.Plan.PartMiB } : j))}</p>` : ''}
 ${j.Kind === 'pi' ? `<p>Шагов: ${j.Steps}</p>` : ''}
 ${j.Input ? `<h3>Входные данные</h3><pre>${esc(j.Input)}</pre>` : ''}
 ${j.Error ? `<pre class="danger">${esc(j.Error)}</pre>` : ''}
 ${j.Output || j.State === 'done' ? `<h3>Результат</h3><pre id="output">${esc(j.Output || j.Pi || 'Пустой вывод')}</pre><div class="tools"><button id="download">${icon('download')} Скачать</button><button data-copy="output">${icon('copy')} Скопировать</button></div>` : ''}
 <div class="actions"><button class="danger" data-do="${active ? 'cancel' : 'delete'}" data-job="${id}">${active ? 'Отменить задачу' : 'Удалить'}</button><button class="primary" data-do="repeat" data-job="${id}">${icon('repeat')} Повторить</button></div>`,
  );
  detailID = id;
  last = stamp(item);
  if (expanded && $('partsList')) {
    $('partsList').open = true;
    document.querySelector('.partList').scrollTop = inside;
  }
  if (scroll) box.scrollTop = scroll;
  if ($('download'))
    $('download').onclick = () => {
      const a = document.createElement('a');
      a.href = URL.createObjectURL(new Blob([j.Output || String(j.Pi || '')], { type: 'text/plain' }));
      a.download = j.ID + '.txt';
      a.click();
      setTimeout(() => URL.revokeObjectURL(a.href), 2000);
    };
}
function device(name) {
  const n = data.Nodes.find((n) => n.Name === name);
  if (!n) {
    notice('Устройство отключилось');
    return;
  }
  modal(
    name,
    `<div class="summary">${nodeBadge(n)} <span>${esc(n.OS)}</span></div>
 <div class="detailMeters">${metric([n], 'CPU', 'Процессор', (v) => cpuLabel(v) + ' CPU', 'cpu')}${metric([n], 'MiB', 'Память', gb, 'ram')}</div>
 <h3>Видеокарта</h3><p>${esc(n.GPU) || 'Не подключена'}${n.GPU && !n.GPUFree ? ' · занята' : ''}</p>
 <h3>Профили программ</h3><p>${esc(n.Profiles?.join(', ')) || 'Нет профилей'}</p>
 <div class="actions"><button data-history="${esc(name)}">Задачи</button><button data-do="${n.Paused ? 'resume' : 'pause'}" data-name="${esc(name)}">${icon(n.Paused ? 'play' : 'pause')}${n.Paused ? 'Продолжить' : 'Пауза'}</button><button class="primary" data-create="${esc(name)}">${icon('plus')}Новая задача</button></div>`,
  );
}
$('help').onclick = () =>
  modal(
    'Быстрый старт',
    `<h3>Подключение</h3><p>Выпустите ключ через «Подключить устройство». Сохраните его и выполните команду на компьютере с агентом. Для доступа через интернет понадобится HTTPS.</p>
<h3>Тестовая задача</h3><p>Нажмите «Новая задача», выберите «Тест CPU» и поставьте задачу в очередь. Откройте её в списке, чтобы увидеть результат.</p>
<h3>Собственная программа</h3><p>Загрузите файл WASI или выберите профиль на устройстве. В профиле stats попробуйте передать числа 10 20 30.</p>
<h3>Клавиши</h3><p><kbd>N</kbd> Новая задача　<kbd>/</kbd> Поиск　<kbd>Esc</kbd> Закрыть</p>`,
  );
$('info').onclick = () =>
  modal(
    'Ресурсы агентов',
    `<p>Индикатор показывает фактическую нагрузку на подключённых устройствах. В строке «Доступно» учтены резервы выполняемых задач и паузы.</p><h3>Как выбирается устройство</h3><p>Для одиночной задачи все ресурсы должны быть на одном агенте. В распределённом режиме важен размер одной части. Общие CPU и память ограничивают параллелизм всей группы.</p>`,
  );
$('health').onclick = () =>
  modal(
    'Сервер Main',
    `<p>${esc(location.host)}</p><p>${esc($('clock').textContent)}</p><h3>Подключено устройств: ${data.Nodes.length}</h3><p>Панель запрашивает данные каждые две секунды. Агент считается отключённым через 30 секунд без ответа.</p>`,
  );
document.addEventListener('keydown', (e) => {
  if (
    e.ctrlKey ||
    e.altKey ||
    e.metaKey ||
    e.repeat ||
    box.open ||
    $('confirmBox').open ||
    $('shell').hidden ||
    e.target.matches('input,textarea,select')
  )
    return;
  if (e.code === 'KeyN') {
    e.preventDefault();
    createJob();
  }
  if (e.code === 'Slash') {
    e.preventDefault();
    if (tab === 'nodes') $('nodeQuery').focus();
    else {
      location.hash = 'jobs';
      route();
      $('query').focus();
    }
  }
});
document.addEventListener('click', async (e) => {
  const b = e.target.closest('button,tr[data-node],tr[data-id]');
  if (!b) return;
  const d = b.dataset;
  try {
    if (d.shift) {
      page += Number(d.shift);
      jobs();
      $('tasks').scrollIntoView({ block: 'start' });
    }
    if (d.id) {
      detailID = d.id;
      await detail(d.id);
    }
    if (d.status) showJobs(d.status);
    if (d.history) showJobs('', d.history);
    if (d.node) device(d.node);
    if (d.add) $('add').click();
    if (d.main) $('health').click();
    if (d.create) createJob(d.create === '*' ? '' : d.create);
    if (d.reset) showJobs();
    if (d.expand) expand();
    if (d.copy) {
      try {
        await navigator.clipboard.writeText($(d.copy).textContent);
        b.textContent = 'Скопировано';
      } catch {
        throw Error('Выделите текст и скопируйте вручную.');
      }
    }
    if (d.do) {
      const confirmText = {
        delete: ['Удалить задачу?', 'Задание и его результат будут удалены из истории.', 'Удалить'],
        cancel: [
          'Отменить задачу?',
          'Агент остановит вычисление при следующем подключении.',
          'Отменить задачу',
        ],
        revoke: [
          'Отозвать ключ ' + d.name + '?',
          'Устройство потеряет доступ. Для повторного подключения понадобится новый ключ.',
          'Отозвать',
        ],
      }[d.do];
      if (confirmText && !(await ask(...confirmText))) return;
      b.disabled = true;
      try {
        await act(d.do, { ID: d.job, Name: d.name });
      } finally {
        b.disabled = false;
      }
      box.close();
      notice(
        {
          pause: 'Выдача новых задач приостановлена',
          resume: 'Выдача задач возобновлена',
          repeat: 'Задача поставлена в очередь',
          cancel: 'Задача отменена',
          delete: 'Задача удалена',
          revoke: 'Ключ отозван',
        }[d.do],
      );
      await refresh();
    }
  } catch (err) {
    error(err);
  }
});
route();
refresh();
setInterval(() => {
  if (!document.hidden) refresh();
}, 2000);
document.addEventListener('visibilitychange', () => {
  if (!document.hidden) refresh();
});
