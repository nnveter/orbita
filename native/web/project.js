/* A project of the hosting on a page of its own: #hosting/ID/section. */

const projectSections = [
  ['overview', 'overview', 'Обзор'],
  ['deployments', 'rocket', 'Версии'],
  ['analytics', 'chart', 'Посещаемость'],
  ['logs', 'logs', 'Журналы'],
  ['domains', 'globe', 'Домены'],
  ['env', 'key', 'Переменные'],
  ['data', 'storage', 'Диски и секреты'],
  ['rollout', 'chart', 'Постепенная публикация'],
  ['rules', 'shield', 'Доступ и правила'],
  ['cron', 'clock', 'По расписанию'],
  ['git', 'git', 'Публикация'],
  ['settings', 'settings', 'Настройки'],
];
const hostPath = () => location.hash.slice(1).split('/');
const currentProject = () => (view === 'hosting' && hostPath()[1] ? (hs().Projects || []).find((x) => x.ID === hostPath()[1]) : null);
const patchProject = (id, Patch) => projectApi({ Action: 'patch', ID: id, Patch });
let projectTab = 'overview';
let pageTimer = null;
let siteStats = null;
const logView = { kind: 'app', replica: '', query: '', follow: true };

function openProject(id, tab = 'overview') {
  if (sheetState) closeLayer($('sheet'));
  go(`hosting/${id}${tab === 'overview' ? '' : '/' + tab}`);
}

// Sections with forms are drawn once and again after saving, so live
// updates never wipe what the person is typing.
const formTabs = new Set(['env', 'data', 'rules', 'cron', 'git', 'settings']);
function renderProjectPage() {
  const [, id, tabName] = hostPath();
  const p = (hs().Projects || []).find((x) => x.ID === id);
  const box = $('hostBody');
  if (!p) {
    put(box, `<p class="quiet">Проект не найден. <a href="#hosting">Все проекты</a></p>`);
    return;
  }
  projectTab = projectSections.some(([k]) => k === tabName) ? tabName : 'overview';
  document.title = p.Name + ' · Орбита';
  const frame = `${id}/${projectTab}`;
  if (box.dataset.frame !== frame || !$('pBody')) {
    clearInterval(pageTimer);
    pageTimer = null;
    siteStats = null;
    box.dataset.frame = frame;
    box._html = null;
    box.innerHTML = `<header id="pHead" class="pHead"></header><div class="fs"><nav class="fsnav" aria-label="Разделы проекта">${projectSections
      .map(([k, ic, t]) => `<a href="#hosting/${id}${k === 'overview' ? '' : '/' + k}" ${k === projectTab ? 'aria-current="page"' : ''}>${icon(ic, 16)}<span>${t}</span></a>`)
      .join('')}</nav><div class="fsmain" id="pBody"></div></div>`;
    startSection(p);
    // On a phone the sections scroll sideways: bring the current one in view.
    const cur = box.querySelector('.fsnav [aria-current]');
    if (cur) cur.parentElement.scrollLeft = cur.offsetLeft - 16;
  }
  put($('pHead'), projectHead(p));
  // Someone else's project with a role that only lets look.
  box.classList.toggle('readonly', role === 'tenant' && p.Owner !== me().ID && !may('hosting.manage'));
  drawSection(p);
}
function drawSection(p, force = false) {
  const body = $('pBody');
  if (formTabs.has(projectTab)) {
    if (body.dataset.done && !force) return;
    body.dataset.done = 1;
    body.innerHTML = { env: envTab, data: dataTab, rules: rulesTab, cron: cronTab, git: gitTab, settings: projectSettings }[projectTab](p);
    bindSection(p);
    return;
  }
  if (projectTab === 'rollout') return drawRollout(p, body);
  if (projectTab === 'domains') {
    // The list is live, the form below keeps its input.
    if (!$('domLive')) {
      body.innerHTML = `<div id="domLive"></div>${domainForm()}`;
      bindDomainForm(p);
    }
    return put($('domLive'), domainList(p));
  }
  if (projectTab === 'logs') return $('logBox') ? undefined : drawLogs(p);
  put(body, { overview: projectOverview, deployments: projectDeployments, analytics: analyticsTab }[projectTab](p));
}
// startSection loads what the event stream does not carry.
function startSection(p) {
  if (projectTab === 'analytics' || projectTab === 'overview') {
    const load = async () => {
      if (currentProject()?.ID !== p.ID || document.hidden) return;
      siteStats = await projectApi({ Action: 'stats', ID: p.ID }).catch(() => siteStats);
      if (currentProject()?.ID === p.ID && !formTabs.has(projectTab)) drawSection(currentProject());
    };
    load();
    pageTimer = setInterval(load, 10000);
  }
  if (projectTab === 'logs') pageTimer = setInterval(() => !document.hidden && loadLogs(p.ID), 3000);
}

function projectHead(p) {
  const [cls, text] = projectStatus(p);
  const s = p.Service;
  const main = p.Domains?.find((d) => d.Verified && !d.Redirect)?.URL || p.URL;
  return `<a class="back" href="#hosting">${icon('undo', 16)}Проекты</a>
<div class="pTitle"><h1>${esc(p.Name)}</h1><span class="state ${cls}">${text}</span>${p.Edge?.Maintenance ? '<span class="warnTag">технические работы</span>' : ''}<a href="${esc(absolute(main))}" target="_blank" rel="noopener">${esc(shortURL(main))} ${icon('external', 14)}</a></div>
<div class="actions">${s ? `<button data-paction="restart" title="Перезапустить копии без простоя">${icon('repeat', 16)}Перезапустить</button><button data-paction="${s.Stopped ? 'start' : 'stop'}">${icon(s.Stopped ? 'play' : 'pause', 16)}${s.Stopped ? 'Запустить' : 'Остановить'}</button>` : ''}${
    p.Repo || p.Builder === 'image' ? `<button class="primary" data-paction="deploy">${icon('rocket', 16)}${p.Repo ? 'Опубликовать' : 'Обновить образ'}</button>` : `<label class="button primary">${icon('upload', 16)}Загрузить версию<input type="file" data-upload hidden accept=".zip,.html"></label>`
  }</div>`;
}

/* Overview */
function projectOverview(p) {
  const prod = p.Deployments?.find((d) => d.Production);
  const s = p.Service,
    st = siteStats;
  const last = p.Deployments?.[0];
  let html = '';
  if (!prod)
    html += `<p class="fit wait">${last?.State === 'error' ? `Не удалось развернуть: ${esc((last.Error || 'ошибка сборки').split('\n')[0])}. <a href="#hosting/${p.ID}/deployments">Открыть журнал сборки</a>` : last?.Waiting ? `Сборка ожидает очереди. ${esc(last.Waiting)}.` : 'Выполняется первое развёртывание.'}</p>`;
  if (last && prod && last.ID !== prod.ID && last.Target === 'production' && last.State === 'error')
    html += `<p class="fit wait">Последнее обновление завершилось ошибкой, действует предыдущая версия. ${esc((last.Error || '').split('\n')[0])} <a href="#hosting/${p.ID}/deployments">Подробности</a></p>`;
  if (s?.Waiting) html += `<p class="fit wait">${esc(s.Waiting)}</p>`;
  if (st && prod)
    html += `<div class="figures">${figure('Запросы за сутки', nf(st.Requests, 0))}${figure('Посетители', nf(st.Visitors, 0))}${figure('Обычное время ответа', st.Requests ? ms(st.P50) : '—')}${figure('Ошибки сервера', nf(st.ServerErrors, 0), st.ServerErrors ? 'badText' : '')}${figure('Доступность', st.Uptime < 0 ? '—' : nf(st.Uptime, 2) + '%', st.Uptime >= 0 && st.Uptime < 99 ? 'warnText' : '')}</div>${requestChart(st)}`;
  if (prod) {
    const before = (p.Deployments || []).find((d) => d.Target === 'production' && d.State === 'ready' && d.Created < prod.Created);
    html += `<section class="block"><div class="head"><h2>Опубликованная версия</h2>${before ? `<button class="ghost" data-promote="${before.ID}" data-rollback>${icon('undo', 16)}Вернуть предыдущую</button>` : ''}</div><dl class="facts">
<dt>Изменение</dt><dd>${esc(prod.Message || 'Без описания')}<br><span class="muted">${[prod.SHA ? `<code>${prod.SHA.slice(0, 7)}</code>` : '', esc(prod.Branch || ''), esc(prod.Author || ''), ago(prod.Created)].filter(Boolean).join(', ')}</span></dd>
<dt>Источник</dt><dd>${p.Repo ? `<a href="https://github.com/${esc(p.Repo)}" target="_blank" rel="noopener">${esc(p.Repo)}</a>, ветка ${esc(p.Branch)}` : p.Builder === 'image' ? `образ <code>${esc(p.Image)}</code>` : 'загруженный архив'}</dd>
<dt>Адреса</dt><dd>${[`<a href="${esc(absolute(p.URL))}" target="_blank" rel="noopener">${esc(shortURL(p.URL))}</a>`, ...(p.Domains || []).map((d) => `<a href="${esc(d.URL)}" target="_blank" rel="noopener">${esc(d.Domain + (d.Prefix === '/' ? '' : d.Prefix))}</a>${d.Verified ? '' : ' <span class="warnTag">ожидает DNS</span>'}`)].join('<br>')}</dd></dl></section>`;
  }
  if (s) {
    html += `<section class="block"><div class="head"><h2>Где работает</h2></div>${
      s.Items?.length
        ? `<div class="hostlist">${s.Items.map((r) => `<div class="hostrow"><div class="who"><b><i class="dot ${r.State === 'running' ? 'busy' : r.State === 'failed' ? 'failed' : 'paused'}"></i><span>${esc(r.Device || 'Устройство')}</span></b><small>${replicaStates[r.State] || r.State}, ${r.Route === 'direct' ? 'напрямую' : 'через туннель'} ${r.RTTMS} мс${r.Restarts ? `, перезапусков ${r.Restarts}` : ''}</small></div><div>${r.Error ? `<small class="badText">${esc(r.Error.split('\n')[0])}</small>` : ''}</div><div class="ops"><button class="ghost" data-rlog="${r.ID}">${icon('logs', 16)}Вывод</button></div></div>`).join('')}</div>`
        : `<p class="quiet">${p.Sleep ? 'Проект находится в режиме ожидания и запустится при первом запросе.' : 'Копии не запущены.'}</p>`
    }<p class="hint">${scaleText(p, s)}</p>${sitePath(s)}</section>`;
  }
  return html;
}
const figure = (label, value, cls = '') => `<div><span>${label}</span><b class="${cls}">${value}</b></div>`;

/* Analytics */
// requestChart: requests in quarter-hour steps, errors on top in red.
function requestChart(st) {
  const pts = st.Points || [];
  const top = Math.max(4, ...pts.map((p) => p.N));
  const W = 960,
    H = 150,
    w = W / pts.length;
  const bar = (p, i) => {
    const h = (p.N / top) * H,
      e = (Math.min(p.N, p.C5) / top) * H;
    const t = `${new Date(p.T * 1000).toLocaleTimeString('ru-RU', { hour: '2-digit', minute: '2-digit' })}: ${count(p.N, 'запрос', 'запроса', 'запросов')}${p.C5 ? `, ошибок сервера ${p.C5}` : ''}${p.N ? `, 95% быстрее ${ms(p.P95)}` : ''}`;
    return `<g><title>${t}</title><rect class="hit" x="${i * w}" y="0" width="${w}" height="${H}"/>${p.N ? `<rect class="req" x="${i * w + 1}" y="${H - h}" width="${w - 2}" height="${h - e}"/>${e ? `<rect class="err" x="${i * w + 1}" y="${H - e}" width="${w - 2}" height="${e}"/>` : ''}` : ''}</g>`;
  };
  return `<figure class="chart"><figcaption>Запросы за 24 часа <span class="muted">до ${nf(top, 0)} за 15 минут${st.ServerErrors ? ', <span class="badText">красным отмечены ошибки сервера</span>' : ''}</span></figcaption><svg viewBox="0 0 ${W} ${H}" preserveAspectRatio="none" role="img" aria-label="Запросы за 24 часа: всего ${st.Requests}">${pts.map(bar).join('')}</svg><div class="chartAxis"><span>сутки назад</span><span>12 часов</span><span>сейчас</span></div></figure>`;
}
function barList(title, list, empty) {
  const top = Math.max(1, ...list.map((x) => x.Count));
  return `<section class="block"><div class="head"><h2>${title}</h2></div>${list.length ? `<ul class="barList">${list.map((x) => `<li><span style="--w:${(100 * x.Count) / top}%">${esc(x.Name)}</span><b>${nf(x.Count, 0)}</b></li>`).join('')}</ul>` : `<p class="quiet">${empty}</p>`}</section>`;
}
function analyticsTab() {
  const st = siteStats;
  if (!st) return '<p class="quiet">Загрузка…</p>';
  return `<div class="figures">${figure('Запросы', nf(st.Requests, 0))}${figure('Посетители', nf(st.Visitors, 0))}${figure('Передано', size(st.Bytes))}${figure('Половина ответов быстрее', st.Requests ? ms(st.P50) : '—')}${figure('95% ответов быстрее', st.Requests ? ms(st.P95) : '—')}${figure('Доступность', st.Uptime < 0 ? '—' : nf(st.Uptime, 2) + '%')}</div>
${requestChart(st)}
<div class="figures small">${figure('Не найдено и отказы (4xx)', nf(st.ClientErrors, 0))}${figure('Ошибки сервера (5xx)', nf(st.ServerErrors, 0), st.ServerErrors ? 'badText' : '')}${figure('Перенаправления', nf(st.Redirects, 0))}</div>
<div class="split even">${barList('Популярные страницы сегодня', st.Paths || [], 'Посещения отсутствуют.')}${barList('Откуда приходят', st.Referrers || [], 'Переходы отсутствуют.')}</div>
<p class="legend">Посетители считаются по адресу и браузеру без файлов cookie. Адреса хранятся только в виде отпечатков, журнал последних запросов доступен в разделе «Журналы».</p>`;
}

/* Logs */
let logData = null;
function drawLogs(p) {
  $('pBody').innerHTML = `<div class="toolbar">${tabsRow('logKind', [['app', 'Вывод программы'], ['req', 'Запросы']], logView.kind, 'Журнал')}<span class="grow"></span><label class="field search"><span data-icon="search">${icon('search', 16)}</span><input type="search" id="logQ" placeholder="Фильтр" value="${esc(logView.query)}" aria-label="Фильтр журнала"></label></div><div id="logTop"></div><div id="logBox"></div>`;
  $('pBody').oninput = (e) => {
    if (e.target.name === 'logKind') (logView.kind = e.target.value), (logData = null), loadLogs(p.ID);
    if (e.target.id === 'logQ') logView.query = e.target.value;
    if (e.target.id === 'logRep') logView.replica = e.target.value;
    paintLogs();
  };
  logData = null;
  loadLogs(p.ID);
}
async function loadLogs(id) {
  const kind = logView.kind;
  try {
    const r = await projectApi({ Action: kind === 'app' ? 'runtime-logs' : 'requests', ID: id });
    if (logView.kind === kind) logData = r || [];
  } catch (e) {
    if ($('logTop')) $('logTop').innerHTML = `<p class="badText">${esc(e.message)}</p>`;
    return;
  }
  paintLogs();
}
function paintLogs() {
  if (!$('logBox')) return;
  const q = logView.query.trim().toLowerCase();
  if (!logData) return put($('logBox'), '<p class="quiet">Загрузка…</p>');
  if (logView.kind === 'req') {
    put($('logTop'), '');
    const list = logData.filter((x) => !q || `${x.Method} ${x.Path} ${x.Code} ${x.IP} ${x.Agent}`.toLowerCase().includes(q)).slice(-300).reverse();
    return put(
      $('logBox'),
      list.length
        ? `<div class="tableWrap" tabindex="0" role="region" aria-label="Запросы"><table class="reqs"><thead><tr><th>Время</th><th>Код</th><th>Запрос</th><th>Ответ</th><th>Размер</th><th>Адрес</th></tr></thead><tbody>${list
            .map((x) => `<tr title="${esc(x.Agent || '')}"><td class="nowrap">${new Date(x.Time).toLocaleTimeString('ru-RU')}</td><td><b class="${x.Code >= 500 ? 'badText' : x.Code >= 400 ? 'warnText' : 'okText'}">${x.Code}</b></td><td><code>${esc(x.Method)} ${esc(x.Path)}</code></td><td class="nowrap">${ms(x.MS)}</td><td class="nowrap">${size(x.Bytes)}</td><td class="muted">${esc(x.IP)}</td></tr>`)
            .join('')}</tbody></table></div>`
        : `<p class="quiet">${logData.length ? 'Совпадения отсутствуют.' : 'Запросы отсутствуют.'}</p>`,
    );
  }
  if (!logData.length) return put($('logTop'), ''), put($('logBox'), '<p class="quiet">Копии не запущены, вывода нет.</p>');
  const cur = logData.find((r) => r.Replica === logView.replica) || logData[0];
  put(
    $('logTop'),
    `<div class="logstate">${logData.length > 1 ? `<select id="logRep" aria-label="Копия">${logData.map((r, i) => opt(r.Replica, `Копия ${i + 1}${r.Device ? ', ' + r.Device : ''}`, cur.Replica)).join('')}</select>` : `<b>${esc(cur.Device || 'Копия')}</b>`}<span class="state ${cur.State === 'running' ? 'done' : cur.State === 'failed' ? 'failed' : 'running'}">${replicaStates[cur.State] || cur.State}</span></div>`,
  );
  let pre = $('logPre');
  if (!pre) {
    $('logBox')._html = null;
    $('logBox').innerHTML = '<pre id="logPre" class="log tall" tabindex="0"></pre>';
    pre = $('logPre');
    pre.dataset.end = 1;
    pre.onscroll = () => (pre.dataset.end = pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 24 ? 1 : '');
  }
  const text = q ? cur.Log.split('\n').filter((l) => l.toLowerCase().includes(q)).join('\n') : cur.Log;
  if (pre.textContent !== text) pre.textContent = text || (q ? 'Совпадения отсутствуют.' : 'Вывод отсутствует.');
  if (pre.dataset.end) pre.scrollTop = pre.scrollHeight;
}

/* Environment */
const envRow = (k = '', v = '') =>
  `<div class="kv"><input class="k" value="${esc(k)}" placeholder="ИМЯ" aria-label="Имя переменной" autocomplete="off" spellcheck="false"><input class="v" type="password" value="${esc(v)}" placeholder="Значение" aria-label="Значение" autocomplete="off" spellcheck="false"><button type="button" class="ghost icon" data-kvshow aria-label="Показать значение" title="Показать">${icon('eye', 16)}</button><button type="button" class="ghost icon danger" data-kvdel aria-label="Удалить" title="Удалить">${icon('trash', 16)}</button></div>`;
const envBlock = (id, title, hint, env) =>
  `<section class="block"><div class="head"><h2>${title}</h2></div><p class="hint">${hint}</p><div id="${id}" class="kvs">${Object.entries(env || {}).map(([k, v]) => envRow(k, v)).join('')}</div><button type="button" class="ghost" data-kvadd="${id}">${icon('plus', 16)}Добавить</button></section>`;
function envTab(p) {
  return `<form id="envForm" class="grid">${envBlock('envAll', 'Для всех версий', 'Доступны при сборке и во время работы. Можно вставить сразу весь файл .env в поле имени.', p.Env)}${envBlock('envPre', 'Только для предпросмотра', 'Заменяют одноимённые значения в версиях для предпросмотра: например, другой адрес базы данных.', p.PreviewEnv)}
<div class="actions"><button class="primary">Сохранить и перезапустить</button></div><p class="hint">Приложение перезапускается с новыми значениями. Для статического сайта требуется повторная сборка.</p></form>`;
}
const readKV = (id) => {
  const out = {};
  for (const row of $(id).querySelectorAll('.kv')) {
    const k = row.querySelector('.k').value.trim();
    if (k) out[k] = row.querySelector('.v').value;
  }
  return out;
};

/* Access and rules */
const ruleRow = (r = {}) =>
  `<div class="rule"><input class="from" value="${esc(r.From || '')}" placeholder="/старый-путь/*" aria-label="Откуда" spellcheck="false"><select class="code" aria-label="Действие">${[[308, 'навсегда ведёт на'], [307, 'временно ведёт на'], [200, 'показывает'], ...(r.Code === 301 || r.Code === 302 ? [[r.Code, `код ${r.Code}, ведёт на`]] : [])].map(([v, t]) => opt(v, t, r.Code || 308)).join('')}</select><input class="to" value="${esc(r.To || '')}" placeholder="/новый-путь/*" aria-label="Куда" spellcheck="false"><button type="button" class="ghost icon danger" data-rowdel aria-label="Удалить правило">${icon('trash', 16)}</button></div>`;
const headRow = (h = {}) =>
  `<div class="rule"><input class="path" value="${esc(h.Path || '/*')}" aria-label="Путь" spellcheck="false"><input class="name" value="${esc(h.Name || '')}" placeholder="X-Frame-Options" aria-label="Заголовок" list="headNames" spellcheck="false"><input class="value" value="${esc(h.Value || '')}" placeholder="Пусто: убрать заголовок" aria-label="Значение" spellcheck="false"><button type="button" class="ghost icon danger" data-rowdel aria-label="Удалить заголовок">${icon('trash', 16)}</button></div>`;
function rulesTab(p) {
  const e = p.Edge || {};
  return `<form id="rulesForm" class="grid">
<section class="setSection"><header><h2>Доступ</h2></header><div class="setRows">
${setRow('Пароль', 'Посетители увидят страницу входа. Скрипты передают пароль в заголовке X-Orbita-Password.', `<span class="pair"><select id="eProtect">${opt('', 'Без пароля', e.Protect)}${opt('preview', 'Только предпросмотр', e.Protect)}${opt('all', 'Весь проект', e.Protect)}</select><input id="ePass" type="password" placeholder="${e.Password ? 'Сохранён; новое значение заменит текущее' : 'Пароль'}" autocomplete="new-password" aria-label="Пароль"></span>`, 'eProtect')}
${setRow('Разрешённые адреса', 'IP-адреса или сети через запятую. Пусто: доступ для всех.', `<input id="eAllow" value="${esc((e.Allow || []).join(', '))}" placeholder="203.0.113.7, 10.0.0.0/8" autocomplete="off">`, 'eAllow')}
${setRow('Ограничение частоты', 'Ограничивает число запросов с одного адреса.', unitInput('eRPM', e.RPM || '', 'запросов в минуту с адреса', 'min="0" placeholder="∞"'), 'eRPM')}
${setRow('Размер запроса', 'Максимальный размер тела запроса.', unitInput('eBody', e.MaxBody || '', 'МиБ', 'min="0" placeholder="∞"'), 'eBody')}
</div></section>
<section class="setSection"><header><h2>Технические работы</h2></header><div class="setRows">
${setRow('Закрыть сайт', 'Вместо сайта показывается сообщение. Предпросмотр и запросы по расписанию продолжают работать.', toggle('eMaint', e.Maintenance, 'Закрыть сайт'), 'eMaint')}
${setRow('Сообщение', '', `<input id="eNotice" maxlength="1000" value="${esc(e.Notice || '')}" placeholder="Мы скоро вернёмся.">`, 'eNotice')}
</div></section>
<section class="block"><div class="head"><h2>Перенаправления</h2></div><p class="hint">Звёздочка в конце пути означает «всё, что дальше», и подставляется справа. «Показывает» оставляет адрес прежним и отдаёт другую страницу. Срабатывает первое подходящее правило.</p><div id="eRules" class="rules">${(e.Rules || []).map(ruleRow).join('')}</div><button type="button" class="ghost" data-rowadd="rule">${icon('plus', 16)}Добавить правило</button></section>
<section class="block"><div class="head"><h2>Заголовки ответов</h2></div><div id="eHeads" class="rules heads">${(e.Headers || []).map(headRow).join('')}</div><div class="row"><button type="button" class="ghost" data-rowadd="head">${icon('plus', 16)}Добавить заголовок</button><button type="button" class="ghost" data-rowadd="secure">${icon('shield', 16)}Добавить защитные</button></div><datalist id="headNames">${['Cache-Control', 'X-Frame-Options', 'Content-Security-Policy', 'Strict-Transport-Security', 'Referrer-Policy', 'Permissions-Policy', 'Access-Control-Allow-Origin'].map((x) => `<option value="${x}">`).join('')}</datalist></section>
<div class="actions"><button class="primary">Сохранить</button></div><p class="hint">Правила применяются без повторной публикации.</p></form>`;
}
function readRules() {
  const rows = (id) => [...$(id).querySelectorAll('.rule')];
  const val = (r, c) => r.querySelector('.' + c).value.trim();
  return {
    Protect: $('eProtect').value,
    Allow: $('eAllow').value.split(/[,\s]+/).filter(Boolean),
    RPM: +$('eRPM').value || 0,
    MaxBody: +$('eBody').value || 0,
    Maintenance: $('eMaint').checked,
    Notice: $('eNotice').value.trim(),
    Rules: rows('eRules').filter((r) => val(r, 'from') || val(r, 'to')).map((r) => ({ From: val(r, 'from'), To: val(r, 'to'), Code: +val(r, 'code') })),
    Headers: rows('eHeads').filter((r) => val(r, 'name')).map((r) => ({ Path: val(r, 'path') || '/*', Name: val(r, 'name'), Value: val(r, 'value') })),
  };
}

/* Scheduled requests */
const cronPresets = [['*/5 * * * *', 'каждые 5 минут'], ['*/15 * * * *', 'каждые 15 минут'], ['0 * * * *', 'каждый час'], ['0 3 * * *', 'каждый день в 3:00'], ['0 9 * * 1-5', 'по будням в 9:00'], ['0 0 1 * *', 'первого числа месяца']];
const cronRow = (c = {}, run) =>
  `<div class="rule cron"><input class="path" value="${esc(c.Path || '')}" placeholder="/api/cron" aria-label="Путь" spellcheck="false"><input class="when" value="${esc(c.Cron || '0 3 * * *')}" list="cronList" aria-label="Расписание" spellcheck="false"><label class="check"><input type="checkbox" class="on" ${c.Paused ? '' : 'checked'}>Включено</label><small class="muted">${run?.Last ? `${run.Error ? `<span class="badText">${esc(run.Error)}</span>` : `ответ <b class="${run.Code >= 400 || !run.Code ? 'badText' : 'okText'}">${run.Code || 'не получен'}</b> за ${ms(run.MS)}`}, ${ago(run.Last)}` : run?.Next ? 'следующий запрос ' + stamp(run.Next) : ''}</small><button type="button" class="ghost icon danger" data-rowdel aria-label="Удалить">${icon('trash', 16)}</button></div>`;
function cronTab(p) {
  return `<form id="cronForm" class="grid"><p class="prose">Запросы к страницам проекта выполняются по расписанию с заголовком <code>X-Orbita-Cron</code>; посетители подделать его не могут.</p>
<div id="cronRows" class="rules">${(p.Crons || []).map((c, i) => cronRow(c, p.CronRuns?.[i])).join('') || cronRow()}</div>
<datalist id="cronList">${cronPresets.map(([v, t]) => `<option value="${v}">${t}</option>`).join('')}</datalist>
<button type="button" class="ghost" data-rowadd="cron">${icon('plus', 16)}Добавить</button>
<p class="hint">Расписание: минута, час, день месяца, месяц, день недели. Время серверное.</p>
<div class="actions"><button class="primary">Сохранить</button></div></form>`;
}

/* Publishing: branches, hook, notifications */
function gitTab(p) {
  const hook = p.DeployHook ? `${location.origin}/hosting/deploy/${p.DeployHook}` : '';
  return `<form id="gitForm" class="grid">${
    p.Repo
      ? `<section class="setSection"><header><h2>Репозиторий</h2><p><a href="https://github.com/${esc(p.Repo)}" target="_blank" rel="noopener">${esc(p.Repo)}</a>. ${p.HookError ? `<span class="warnText">${esc(p.HookError)}.</span>` : 'GitHub сообщает об изменениях сразу.'}</p></header><div class="setRows">
${setRow('Основная ветка', 'Изменения ветки публикуются на сайте.', `<input id="gBranch" value="${esc(p.Branch)}" list="gBranches" autocomplete="off"><datalist id="gBranches"></datalist>`, 'gBranch')}
${setRow('Публиковать автоматически', 'При отключении публикация выполняется вручную.', toggle('gAuto', !p.NoAutoDeploy, 'Публиковать автоматически'), 'gAuto')}
${setRow('Предпросмотр веток', 'Каждая ветка и запрос на слияние получают свой адрес.', toggle('gPreviews', !p.NoPreviews, 'Предпросмотр веток'), 'gPreviews')}
${setRow('Следить за папками', 'Для репозитория с несколькими проектами: публикация только при изменениях здесь. Через запятую, пусто: любые изменения.', `<input id="gWatch" value="${esc((p.WatchPaths || []).join(', '))}" placeholder="apps/web, packages/ui" autocomplete="off">`, 'gWatch')}
${setRow('Токен GitHub', '', `<input id="gToken" type="password" placeholder="${p.HasToken ? 'Сохранён; новое значение заменит текущее' : 'Не задан'}" autocomplete="off">`, 'gToken')}
</div></section>
<section class="block"><div class="head"><h2>Предпросмотр любой ветки</h2></div><div class="addline"><input id="gPreview" list="gBranches" placeholder="Название ветки" autocomplete="off" aria-label="Ветка"><button type="button" data-gpreview>${icon('rocket', 16)}Собрать</button></div></section>`
      : ''
  }
<section class="setSection"><header><h2>Уведомления</h2><p>О публикациях, неудачных сборках и недоступности сайта.</p></header><div class="setRows">
${setRow('Куда сообщать', 'Входящий адрес Slack, Discord или Mattermost. Для Telegram: <code>https://api.telegram.org/bot…/sendMessage?chat_id=…</code>', `<input id="gNotify" type="url" value="${esc(p.Notify || '')}" placeholder="https://…" autocomplete="off">`, 'gNotify')}
</div>${p.Notify ? '<div class="row"><button type="button" class="ghost" data-paction="notify-test">Отправить проверочное</button></div>' : ''}</section>
<div class="actions"><button class="primary">Сохранить</button></div></form>
<section class="block"><div class="head"><h2>Адрес для публикации</h2>${hook ? '<button class="ghost danger" data-paction="hook-delete">Отключить</button>' : ''}</div><p class="hint">Запрос на этот адрес запускает публикацию проекта. ${p.Repo ? 'Другая ветка: <code>?branch=имя</code>. ' : ''}Адрес является конфиденциальным.</p>${
    hook ? `<div class="cmdbox"><pre id="hookURL" class="cmd">${esc(hook)}</pre><button type="button" class="ghost icon" data-copy="hookURL" aria-label="Скопировать" title="Скопировать">${icon('copy', 16)}</button></div>` : '<button data-paction="hook-create">Создать адрес</button>'
  }</section>`;
}

/* Behaviour of the sections */
function bindSection(p) {
  const done = async (work, text) => {
    try {
      await work();
      toast(text);
      setTimeout(() => currentProject()?.ID === p.ID && drawSection(currentProject(), true), 700);
    } catch (err) {
      fail(err);
    }
  };
  const on = (id, work, text) => {
    const f = $(id);
    if (f)
      f.onsubmit = (e) => {
        e.preventDefault();
        done(work, text);
      };
  };
  on('envForm', () => patchProject(p.ID, { Env: readKV('envAll'), PreviewEnv: readKV('envPre') }), 'Переменные сохранены');
  on('dataForm', () => projectApi({ Action: 'attach', ID: p.ID, ...readData() }), 'Сохранено; проект перезапускается');
  if (projectTab === 'data' && !secretList.length)
    loadSecrets()
      .then(() => projectTab === 'data' && secretList.length && drawSection(p, true))
      .catch(() => {});
  on('rulesForm', () => patchProject(p.ID, { Edge: readRules(), EdgePassword: $('ePass').value }), 'Правила действуют');
  on('cronForm', () => patchProject(p.ID, { Crons: [...$('cronRows').querySelectorAll('.rule')].map((r) => ({ Path: r.querySelector('.path').value.trim(), Cron: r.querySelector('.when').value.trim(), Paused: !r.querySelector('.on').checked })).filter((c) => c.Path) }), 'Расписание сохранено');
  on(
    'gitForm',
    () => patchProject(p.ID, { Notify: $('gNotify').value.trim(), ...(p.Repo ? { Branch: $('gBranch').value.trim(), Token: $('gToken').value, NoAutoDeploy: !$('gAuto').checked, NoPreviews: !$('gPreviews').checked, WatchPaths: $('gWatch').value.split(',') } : {}) }),
    'Сохранено',
  );
  on('projectForm', () => projectApi({ Action: 'update', ID: p.ID, ...readSettings(), Env: currentProject()?.Env || p.Env || {} }), 'Настройки сохранены');
  if ($('projectForm')) {
    syncKind();
    $('projectForm').oninput = (e) => (e.target.name === 'pkind' || e.target.id === 'sBuilder' || e.target.id === 'sScale') && syncKind();
  }
  if ($('gBranches'))
    projectApi({ Action: 'branches', ID: p.ID })
      .then((list) => $('gBranches') && ($('gBranches').innerHTML = list.map((b) => `<option value="${esc(b)}">`).join('')))
      .catch(() => {});
  $('envForm')?.addEventListener('paste', (e) => {
    const text = e.clipboardData.getData('text');
    if (!e.target.matches('.k') || !/^\s*(export\s+)?[\w.]+\s*=/m.test(text)) return;
    e.preventDefault();
    const box = e.target.closest('.kvs');
    const env = envObject(text.replace(/^\s*export\s+/gm, ''));
    if (!e.target.value) e.target.closest('.kv').remove();
    box.insertAdjacentHTML('beforeend', Object.entries(env).map(([k, v]) => envRow(k, v)).join(''));
    toast(`Вставлено переменных: ${Object.keys(env).length}`);
  });
}
document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-kvadd],[data-kvdel],[data-kvshow],[data-rowadd],[data-rowdel],[data-gpreview]');
  if (!b) return;
  const d = b.dataset;
  if (d.kvadd) {
    $(d.kvadd).insertAdjacentHTML('beforeend', envRow());
    $(d.kvadd).lastElementChild.querySelector('.k').focus();
  }
  if (d.kvdel !== undefined) b.closest('.kv').remove();
  if (d.kvshow !== undefined) {
    const i = b.closest('.kv').querySelector('.v');
    i.type = i.type === 'password' ? 'text' : 'password';
    b.innerHTML = icon(i.type === 'password' ? 'eye' : 'hide', 16);
  }
  if (d.rowdel !== undefined) b.closest('.rule').remove();
  if (d.rowadd) {
    const [box, html] = {
      rule: ['eRules', ruleRow()],
      head: ['eHeads', headRow()],
      cron: ['cronRows', cronRow()],
      disk: ['pdDisks', mountRow()],
      secret: ['pdSecrets', secretRow()],
      secure: ['eHeads', [['X-Frame-Options', 'SAMEORIGIN'], ['X-Content-Type-Options', 'nosniff'], ['Referrer-Policy', 'strict-origin-when-cross-origin'], ['Strict-Transport-Security', 'max-age=31536000']].map(([Name, Value]) => headRow({ Name, Value })).join('')],
    }[d.rowadd];
    $(box).insertAdjacentHTML('beforeend', html);
    $(box).lastElementChild.querySelector('input,select').focus();
  }
  if (d.gpreview !== undefined) {
    const branch = $('gPreview').value.trim();
    if (!branch) return $('gPreview').focus();
    try {
      await projectApi({ Action: 'deploy', ID: currentProject().ID, Branch: branch });
      toast('Сборка запущена');
      go(`hosting/${currentProject().ID}/deployments`);
    } catch (err) {
      fail(err);
    }
  }
});

/* Ready-made applications */
const hostTemplates = [
  ['Nginx', 'nginx', 'nginx:1.27-alpine', 80, 64, '', 'Веб-сервер для проверки хостинга', {}],
  ['Uptime Kuma', 'uptime-kuma', 'louislam/uptime-kuma:1', 3001, 256, '/app/data', 'Следит за доступностью сайтов и присылает уведомления', {}],
  ['Vaultwarden', 'vaultwarden', 'vaultwarden/server:latest', 80, 128, '/data', 'Менеджер паролей, совместимый с Bitwarden', {}],
  ['n8n', 'n8n', 'n8nio/n8n:latest', 5678, 512, '/home/node/.n8n', 'Автоматизация без программирования', { N8N_SECURE_COOKIE: 'false' }],
  ['Gitea', 'gitea', 'gitea/gitea:1', 3000, 256, '/data', 'Свой Git-сервер с задачами и вики', {}],
  ['Ghost', 'ghost', 'ghost:5-alpine', 2368, 512, '/var/lib/ghost/content', 'Блог и рассылки', { NODE_ENV: 'development' }],
  ['Grafana', 'grafana', 'grafana/grafana-oss:latest', 3000, 256, '/var/lib/grafana', 'Графики и панели мониторинга', {}],
  ['Metabase', 'metabase', 'metabase/metabase:latest', 3000, 1536, '/metabase-data', 'Отчёты по базам данных', { MB_DB_FILE: '/metabase-data/metabase.db' }],
  ['Memos', 'memos', 'neosmemo/memos:stable', 5230, 128, '/var/opt/memos', 'Заметки и короткие записи', {}],
  ['Excalidraw', 'excalidraw', 'excalidraw/excalidraw:latest', 80, 64, '', 'Доска для схем и набросков', {}],
  ['Stirling PDF', 'stirling-pdf', 'stirlingtools/stirling-pdf:latest', 8080, 1024, '', 'Работа с PDF: объединение, разделение, сжатие', {}],
  ['IT Tools', 'it-tools', 'corentinth/it-tools:latest', 80, 64, '', 'Набор утилит для разработчиков', {}],
];
const templateGrid = () =>
  `<div class="templates">${hostTemplates.map(([t, , image, , mem, vol, text], i) => `<button type="button" data-template="${i}"><b>${t}</b><small>${text}</small><small class="muted">${mib(mem)}${vol ? ', хранит данные' : ''}</small></button>`).join('')}</div>`;
document.addEventListener('click', (e) => {
  const b = e.target.closest('[data-template]');
  if (!b) return;
  const [Framework, name, Image, Port, MiB, Volume, , Env] = hostTemplates[+b.dataset.template];
  const host = (hs().Hosts || []).find((h) => h.Name && h.Builders?.length);
  step2({ source: 'image', name }, { Framework, Kind: 'docker', Builder: 'image', Image, Port, MiB, Volume, Env, MaxReplicas: 1, Device: Volume ? host?.Name || '' : '' });
});
