'use strict';
/* Hosting: projects, deployments, domains, devices, users and invites.
   The administrator gets live updates through the event stream; invited
   users poll their own state. */

let hostTab = 'projects';
let tenantState = null;
let tenantTimer = null;
const emptyHosting = { Projects: [], Hosts: [], Services: [], Tenants: [], Invites: [] };
const hs = () => (role === 'tenant' ? tenantState : data.Hosting) || emptyHosting;
const hostApi = (path, body) => api('hosting/' + path, body);
const projectApi = (body) => hostApi('project', body);

const absolute = (u) => (u.startsWith('/') ? location.origin + u : u);
const shortURL = (u) => absolute(u).replace(/^https?:\/\//, '').replace(/\/$/, '');
const kindName = { static: 'Сайт', app: 'Приложение' };
const targetName = (d) => (d.Target === 'production' ? 'Продакшен' : d.PR ? `PR #${d.PR}` : 'Превью');
const depStates = { queued: 'В очереди', building: 'Сборка', ready: 'Готов', error: 'Ошибка', canceled: 'Отменён' };
const depClass = { queued: 'pending', building: 'running', ready: 'done', error: 'failed', canceled: 'cancelled' };

/* Startup: invite links, invited users and the administrator. */
function startTenant() {
  role = 'tenant';
  sessionStorage.setItem('admin', key);
  sessionStorage.setItem('role', 'tenant');
  document.body.classList.add('tenant');
  $('login').hidden = true;
  $('app').hidden = false;
  if (location.hash !== '#hosting') history.replaceState(null, '', '#hosting');
  route();
  const tick = async () => {
    try {
      tenantState = await hostApi('state');
      setLive(true, 'Обновляется');
      render();
      refreshSheet();
    } catch (e) {
      if (key) setLive(false, 'Нет связи');
    }
  };
  stopTenant();
  tick();
  tenantTimer = setInterval(tick, 3000);
}
function stopTenant() {
  clearInterval(tenantTimer);
  tenantTimer = null;
  tenantState = null;
}

function joinScreen(code) {
  $('auth').hidden = true;
  const box = document.createElement('form');
  box.id = 'joinForm';
  box.className = 'auth';
  box.innerHTML = `<div class="mark" aria-hidden="true"><i></i></div><h1>Хостинг Орбиты</h1>
<p>Вас пригласили размещать проекты: сайты, API и приложения. Придумайте имя, под ним вас увидит администратор.</p>
<label class="field"><span class="sr">Ваше имя</span><input id="joinName" required minlength="2" maxlength="64" placeholder="Ваше имя или название команды" autocomplete="name"></label>
<small id="joinProblem" role="alert"></small>
<button class="primary wide">Зарегистрироваться</button>`;
  $('login').append(box);
  $('joinName').focus();
  box.onsubmit = async (e) => {
    e.preventDefault();
    try {
      const res = await fetch('/hosting/join', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ Code: code, Name: $('joinName').value.trim() }),
      });
      if (!res.ok) throw Error((await res.text()).trim());
      const out = await res.json();
      box.innerHTML = `<div class="mark" aria-hidden="true"><i></i></div><h1>Готово, ${esc(out.Name)}</h1>
<p>Это ваш ключ для входа. Он показывается один раз, сохраните его в менеджере паролей.</p>
<div class="keyline"><pre id="joinKey" class="secret">${esc(out.Token)}</pre><button type="button" data-copy="joinKey" title="Скопировать">${icon('copy', 16)}</button></div>
<button type="button" class="primary wide" id="joinEnter">Перейти к проектам</button>`;
      $('joinEnter').onclick = () => {
        key = out.Token;
        history.replaceState(null, '', '#hosting');
        box.remove();
        $('auth').hidden = false;
        startTenant();
      };
    } catch (err) {
      $('joinProblem').textContent = err.message;
    }
  };
}

/* Lede and tabs */
function hostingLede() {
  const h = hs();
  if (role === 'tenant') {
    if (!tenantState) return 'Загрузка…';
    const q = h.Quota || {},
      u = h.Usage || {};
    return `${esc(h.Name)}: проектов <b>${u.Services} из ${q.Services}</b>, памяти <b>${mib(u.MiB)} из ${mib(q.MiB)}</b>, доменов ${u.Domains} из ${q.Domains}${q.BuildMinutes ? `, сборка ${u.BuildMinutes} из ${q.BuildMinutes} мин в сутки` : ''}.`;
  }
  const ps = h.Projects || [];
  const live = ps.filter((p) => p.Service?.Running > 0).length;
  const hosts = h.Hosts || [];
  if (!hosts.length) return 'Чтобы размещать проекты, подключите устройство с хостингом.';
  return `${count(ps.length, 'проект', 'проекта', 'проектов')}, работают ${live}. ${count(hosts.length, 'устройство принимает', 'устройства принимают', 'устройств принимают')} сервисы, напрямую доступно ${hosts.filter((x) => x.Route === 'direct').length}.`;
}

function renderHosting() {
  const h = hs();
  const tabs =
    role === 'tenant'
      ? [['projects', 'Проекты']]
      : [
          ['projects', 'Проекты'],
          ['devices', 'Устройства'],
          ['users', 'Пользователи'],
          ['settings', 'Настройки'],
        ];
  put(
    $('hostTabs'),
    tabs.length > 1
      ? tabs.map(([k, t]) => `<button role="tab" data-htab="${k}" aria-pressed="${hostTab === k}" aria-selected="${hostTab === k}">${t}</button>`).join('')
      : '',
  );
  $('navHosting').textContent = (h.Projects || []).filter((p) => p.State === 'building' || p.State === 'queued').length || '';
  const body = { projects: projectsTab, devices: devicesTab, users: usersTab, settings: settingsTab }[hostTab] || projectsTab;
  put($('hostBody'), body(h));
}

function projectStatus(p) {
  const s = p.Service;
  if (p.State === 'building' || p.State === 'queued') return ['running', 'Сборка'];
  if (!p.Production) return p.State === 'error' ? ['failed', 'Ошибка сборки'] : ['pending', 'Нет деплоя'];
  if (s?.Stopped) return ['cancelled', 'Остановлен'];
  if (s?.Running > 0) return ['done', 'Работает'];
  if (p.Sleep && !s?.Items?.length) return ['pending', 'Спит'];
  if (s?.Waiting) return ['pending', 'Ждёт устройство'];
  return ['pending', 'Запускается'];
}
function replicaSummary(s) {
  if (!s?.Items?.length) return '';
  const r = s.Items.filter((i) => i.State === 'running');
  const best = r.sort((a, b) => a.RTTMS - b.RTTMS)[0];
  return `${count(s.Running, 'копия', 'копии', 'копий')}${best ? `, ${best.Route === 'direct' ? 'напрямую' : 'туннель'} ${best.RTTMS} мс` : ''}`;
}

function projectsTab(h) {
  const ps = h.Projects || [];
  if (!ps.length)
    return `<div class="start"><h2>Первый проект</h2><ol>
<li><span class="n">1</span><div><b>Импортируйте репозиторий</b><span>Укажите GitHub-репозиторий. Орбита определит фреймворк, соберёт проект на устройстве и выдаст адрес.</span></div><button class="primary" data-newproject>Новый проект</button></li>
<li><span class="n">2</span><div><b>Каждый push — новый деплой</b><span>Коммиты в основную ветку попадают в продакшен, другие ветки и pull request'ы получают свои ссылки для проверки.</span></div></li>
<li><span class="n">3</span><div><b>Подключите домен</b><span>example.com на один проект, example.com/api на другой. Сертификаты выпускаются автоматически.</span></div></li>
</ol></div>`;
  return `<div class="projects">${ps
    .map((p) => {
      const [cls, text] = projectStatus(p);
      const last = p.Deployments?.[0];
      const prod = p.Deployments?.find((d) => d.Production);
      const url = p.Domains?.find((d) => d.Verified)?.URL || p.URL;
      return `<div class="proj" data-project="${p.ID}" role="button" tabindex="0" data-focus="p-${p.ID}">
  <span class="kind tint" style="--h:${hue(p.ID)}">${icon(p.Kind === 'static' ? 'globe' : 'rocket', 16)}</span>
  <div class="what"><b>${esc(p.Name)}${p.OwnerName && role === 'admin' ? ` <span class="ownerTag">${esc(p.OwnerName)}</span>` : ''}</b><a href="${esc(absolute(url))}" target="_blank" rel="noopener" data-stop>${esc(shortURL(url))}</a></div>
  <div class="git">${p.Repo ? `<small>${icon('git', 14)}${esc(p.Repo)}<span class="muted"> · ${esc(p.Branch)}</span></small>` : `<small>${icon('upload', 14)}Загрузка архивом</small>`}<small class="muted">${esc((prod || last)?.Message || '—')}${last ? ', ' + ago(last.Created) : ''}</small></div>
  <div class="st"><span class="state ${cls}">${text}</span><small>${esc(p.Framework || kindName[p.Kind])}${replicaSummary(p.Service) ? ', ' + replicaSummary(p.Service) : ''}</small></div>
</div>`;
    })
    .join('')}</div>`;
}

function devicesTab(h) {
  const hosts = h.Hosts || [];
  if (!hosts.length)
    return `<div class="start"><h2>Нет устройств с хостингом</h2><ol>
<li><span class="n">1</span><div><b>Разрешите хостинг на устройстве</b><span>При подключении отметьте «Разрешить хостинг сервисов» или запустите агент с флагом <code>-allow-hosting</code>.</span></div><button data-pair>Подключить устройство</button></li>
<li><span class="n">2</span><div><b>По желанию откройте порт</b><span>С флагом <code>-host-listen :8790</code> Main проверит, может ли он подключаться к устройству напрямую. Без этого трафик идёт через исходящий туннель, белый IP не нужен.</span></div></li>
</ol></div>`;
  return `<div class="hostlist">${hosts
    .map((x) => {
      const route =
        x.Route === 'direct'
          ? `<span class="okText">Напрямую</span>, ${x.DirectMS} мс <span class="muted">(${esc(x.Direct)})</span>`
          : x.Route === 'tunnel'
            ? `Через туннель, ${x.TunnelMS} мс${x.Listen ? ` <span class="muted">порт ${x.Listen} недоступен с Main${x.Probing ? ', проверяется' : ''}</span>` : ''}`
            : 'Подключается';
      const used = x.Total.MiB - x.Free.MiB;
      return `<div class="hostrow">
  <div class="who"><b><i class="dot ${x.Replicas ? 'busy' : 'idle'}"></i><span>${esc(x.Name)}</span></b><small>${route}</small></div>
  <div class="meters"><div class="track thin"><span class="seg" style="left:0;width:${Math.min(100, (100 * used) / Math.max(1, x.Total.MiB))}%;--h:268"></span></div><small class="muted">${count(x.Replicas, 'копия', 'копии', 'копий')} сервисов, свободно ${mib(x.Free.MiB)} из ${mib(x.Total.MiB)}</small></div>
  <label class="check" title="Разрешить размещать здесь проекты приглашённых пользователей"><input type="checkbox" data-share="${esc(x.Name)}" ${x.Shared ? 'checked' : ''}>Для пользователей</label>
</div>`;
    })
    .join('')}</div>
<p class="legend">Проекты пользователей размещаются только на устройствах с отметкой «Для пользователей». Копии одного проекта всегда на разных устройствах. Если устройство пропадает, его копии переезжают на другие.</p>`;
}

const quotaText = (q, u) =>
  [
    ['проекты', u?.Services, q.Services],
    ['копии', u?.Replicas, q.Replicas],
    ['память', u ? mib(u.MiB) : null, mib(q.MiB)],
    ['CPU', u?.CPU, q.CPU],
    ['домены', u?.Domains, q.Domains],
    ['сборка, мин/сут', u?.BuildMinutes, q.BuildMinutes || '∞'],
  ]
    .map(([n, a, b]) => `<span>${n} <b>${a != null ? a + ' / ' : ''}${b}</b></span>`)
    .join('');

function usersTab(h) {
  const ts = h.Tenants || [],
    inv = h.Invites || [];
  return `<div class="block"><div class="head"><h2>Пользователи</h2><button class="primary" data-invite>${icon('plus', 16)}Пригласить</button></div>
${
  ts.length
    ? `<div class="hostlist">${ts
        .map(
          (t) => `<div class="hostrow">
  <div class="who"><b><i class="dot ${t.Suspended ? 'paused' : 'idle'}"></i><span>${esc(t.Name)}</span></b><small>${t.Suspended ? 'Приостановлен' : 'Активен'}, с ${new Date(t.Created * 1000).toLocaleDateString('ru-RU')}</small></div>
  <div class="facts quota">${quotaText(t.Quota, t.Usage)}</div>
  <div class="ops"><button data-tenant-edit="${t.ID}">Лимиты</button><button data-tenant-toggle="${t.ID}">${t.Suspended ? 'Возобновить' : 'Приостановить'}</button><button class="ghost danger" data-tenant-delete="${t.ID}" aria-label="Удалить ${esc(t.Name)}">${icon('trash', 16)}</button></div>
</div>`,
        )
        .join('')}</div>`
    : '<p class="quiet">Пока никого. Создайте приглашение и отправьте ссылку человеку, которому хотите дать место для проектов.</p>'
}</div>
<div class="block"><div class="head"><h2>Приглашения</h2></div>
${
  inv.length
    ? `<div class="hostlist">${inv
        .map(
          (i) => `<div class="hostrow">
  <div class="who"><b><span>${esc(i.Note || 'Без описания')}</span></b><small>использовано ${i.Uses} из ${i.MaxUses}, ${i.Expires * 1000 < Date.now() ? 'истекло' : 'действует до ' + new Date(i.Expires * 1000).toLocaleDateString('ru-RU')}</small></div>
  <div class="facts quota">${quotaText(i.Quota)}</div>
  <div class="ops"><button class="ghost danger" data-invite-revoke="${i.ID}">Отозвать</button></div>
</div>`,
        )
        .join('')}</div>`
    : '<p class="quiet">Активных приглашений нет.</p>'
}</div>`;
}

function settingsTab(h) {
  const s = h.Settings || {};
  const caddy = h.Domain
    ? `{
  on_demand_tls {
    ask http://127.0.0.1:18080/hosting/ask
  }
}

https:// {
  tls {
    on_demand
  }
  reverse_proxy 127.0.0.1:18080
}`
    : '';
  return `<form id="hostSettings" class="grid narrow">
<label>Публичный адрес Main<input id="publicURL" placeholder="https://cluster.example.com" value="${esc(s.PublicURL || '')}"></label>
<p class="hint">Нужен для webhook GitHub, ссылок в статусах коммитов и проверки DNS своих доменов. Без HTTPS-адреса Main проверяет новые коммиты раз в минуту.${!s.PublicURL && location.protocol === 'https:' ? ` <button type="button" class="link" data-fill-url>Подставить ${esc(location.origin)}</button>` : ''}</p>
<div class="actions"><button class="primary">Сохранить</button></div>
</form>
<div class="block"><div class="head"><h2>Адреса проектов</h2></div>
${
  h.Domain
    ? `<p>Проекты доступны по адресам <code>имя.${esc(h.Domain)}</code>, превью — <code>имя-xxxxxx.${esc(h.Domain)}</code>. Свои домены подключаются в настройках проекта.</p>
<h3>Caddy</h3><p class="hint">Создайте DNS-записи <code>*.${esc(h.Domain)}</code> и своих доменов на VPS. Этот блок Caddyfile выпустит сертификаты для каждого проекта и домена, о котором знает Main.</p><pre id="caddyCfg">${esc(caddy)}</pre><div class="row"><button data-copy="caddyCfg">${icon('copy', 16)}Скопировать</button></div>`
    : `<p>Сейчас проекты доступны по адресам вида <code>${esc(location.origin)}/s/имя/</code>. Чтобы у каждого проекта был свой поддомен и работали свои домены с HTTPS, задайте на Main переменную <code>ORBITA_HOSTING_DOMAIN=apps.example.com</code> и перезапустите его.</p>`
}</div>`;
}

/* Project sheet */
function openServiceById(id) {
  const p = (hs().Projects || []).find((x) => 'p-' + x.ID === id || x.Deployments?.some((d) => 'd-' + d.ID === id));
  if (p) return openProject(p.ID);
  toast('Это отдельный сервис без проекта');
}

let projectTab = 'overview';
function openProject(id, keep = false) {
  const p = (hs().Projects || []).find((x) => x.ID === id);
  if (!p) {
    if (!keep) toast('Проект не найден');
    return;
  }
  const [cls, text] = projectStatus(p);
  const tabs = [
    ['overview', 'Обзор'],
    ['deployments', 'Деплои'],
    ['domains', 'Домены'],
    ['settings', 'Настройки'],
  ];
  const html = `<div class="sheetHead"><span class="state ${cls}">${text}</span><a href="${esc(absolute(p.URL))}" target="_blank" rel="noopener">${esc(shortURL(p.URL))} ${icon('external', 14)}</a></div>
<div class="chips subtabs" role="tablist">${tabs.map(([k, t]) => `<button role="tab" data-ptab="${k}" aria-pressed="${projectTab === k}">${t}</button>`).join('')}</div>
<div id="ptab">${{ overview: projectOverview, deployments: projectDeployments, domains: projectDomains, settings: projectSettings }[projectTab](p)}</div>`;
  if (keep) {
    // Keep form edits: settings refresh only on explicit open.
    if (projectTab === 'settings') return;
    put($('sheetBody'), html);
    return;
  }
  $('sheetBody')._html = html;
  sheet(p.Name, html, { type: 'project', id, refresh: () => openProject(id, true) });
  bindProject(p);
}

function projectOverview(p) {
  const prod = p.Deployments?.find((d) => d.Production);
  const s = p.Service;
  let html = '';
  if (prod)
    html += `<dl class="facts">
<dt>Продакшен</dt><dd><a href="${esc(absolute(p.URL))}" target="_blank" rel="noopener">${esc(shortURL(p.URL))}</a>${p.Domains?.length ? '<br>' + p.Domains.map((d) => `<a href="${esc(d.URL)}" target="_blank" rel="noopener">${esc(d.Domain + (d.Prefix === '/' ? '' : d.Prefix))}</a>${d.Verified ? '' : ' <span class="warnTag">ждёт DNS</span>'}`).join('<br>') : ''}</dd>
<dt>Версия</dt><dd>${esc(prod.Message || 'Без описания')}<br><span class="muted">${prod.SHA ? `<code>${prod.SHA.slice(0, 7)}</code> ` : ''}${esc(prod.Branch || '')}${prod.Author ? ', ' + esc(prod.Author) : ''}, ${ago(prod.Created)}</span></dd>
<dt>Источник</dt><dd>${p.Repo ? `<a href="https://github.com/${esc(p.Repo)}" target="_blank" rel="noopener">${esc(p.Repo)}</a>, ветка ${esc(p.Branch)}` : 'Загрузка архивом'}</dd>
<dt>Обновления</dt><dd>${p.Repo ? (p.HookError ? `<span class="warnTag">${esc(p.HookError)}</span>` : 'Webhook GitHub подключён, каждый push разворачивается сам') : 'Новая версия загружается вручную'}</dd>
<dt>Фреймворк</dt><dd>${esc(p.Framework || '—')}, ${kindName[p.Kind]}</dd>
</dl>`;
  else html += `<p class="fit wait">${p.State === 'error' ? 'Сборка не удалась. Откройте журнал в разделе «Деплои».' : 'Идёт первый деплой. Здесь появится адрес, как только сборка закончится.'}</p>`;
  if (s) {
    html += `<h3>Копии</h3>${s.Waiting ? `<p class="fit wait">${esc(s.Waiting)}</p>` : ''}${
      s.Items?.length
        ? `<div class="replicas">${s.Items.map(
            (r) => `<details><summary><span class="state ${r.State === 'running' ? 'done' : r.State === 'failed' ? 'failed' : 'running'}">${{ running: 'Работает', starting: 'Запускается', assigned: 'Назначена', restarting: 'Перезапуск', failed: 'Сбой' }[r.State] || r.State}</span><b>${esc(r.Device)}</b><span class="muted">${r.Route === 'direct' ? 'напрямую' : 'туннель'} ${r.RTTMS} мс${r.Restarts ? `, перезапусков ${r.Restarts}` : ''}</span></summary>${r.Error ? `<pre class="bad">${esc(r.Error)}</pre>` : ''}<pre>${esc(r.Log || 'Журнал пуст')}</pre></details>`,
          ).join('')}</div>`
        : `<p class="muted">${p.Sleep ? 'Проект спит, первый запрос его разбудит.' : 'Копии ещё не запущены.'}</p>`
    }<p class="hint">Запросов ${s.Requests}${s.Failures ? `, ошибок соединения ${s.Failures}` : ''}.</p>`;
  }
  html += `<div class="actions">${s ? `<button data-paction="${s.Stopped ? 'start' : 'stop'}">${icon(s.Stopped ? 'play' : 'pause', 16)}${s.Stopped ? 'Запустить' : 'Остановить'}</button>` : ''}${
    p.Repo ? `<button class="primary" data-paction="deploy">${icon('rocket', 16)}Развернуть последний коммит</button>` : `<label class="button primary">${icon('upload', 16)}Загрузить новую версию<input type="file" data-upload hidden></label>`
  }</div>`;
  return html;
}

function projectDeployments(p) {
  const ds = p.Deployments || [];
  if (!ds.length) return '<p class="quiet">Деплоев пока нет.</p>';
  return `<div class="deploys">${ds
    .map(
      (d) => `<div class="dep">
  <span class="state ${depClass[d.State]}">${depStates[d.State]}</span>
  <div class="what"><b>${esc(d.Message || 'Без описания')}</b><small>${d.Production ? '<span class="prodTag">Продакшен</span> ' : `<span class="ownerTag">${targetName(d)}</span> `}${d.SHA ? `<code>${d.SHA.slice(0, 7)}</code> ` : ''}${esc(d.Branch || '')}${d.Author ? ', ' + esc(d.Author) : ''}, ${ago(d.Created)}</small>${d.Error ? `<small class="badText">${esc(d.Error.split('\n')[0])}</small>` : ''}</div>
  <div class="ops">${d.State === 'ready' ? `<a class="button ghost" href="${esc(absolute(d.URL))}" target="_blank" rel="noopener" title="${esc(shortURL(d.URL))}">${icon('external', 16)}</a>` : ''}${d.Job ? `<button class="ghost" data-log="${d.ID}" title="Журнал сборки">${icon('logs', 16)}</button>` : ''}${d.State === 'ready' && !d.Production ? `<button data-promote="${d.ID}">Сделать продакшеном</button>` : ''}${d.State === 'building' || d.State === 'queued' ? `<button class="ghost danger" data-cancel-dep="${d.ID}">Отменить</button>` : `<button class="ghost" data-redeploy="${d.ID}" title="Пересобрать">${icon('repeat', 16)}</button>`}</div>
</div>`,
    )
    .join('')}</div><p class="legend">Продакшен меняется мгновенно: старая копия работает, пока новая не запустится. Превью засыпают через 15 минут без посетителей.</p>`;
}

function projectDomains(p) {
  const ds = p.Domains || [];
  return `${
    ds.length
      ? `<div class="deploys">${ds
          .map(
            (d) => `<div class="dep">
  <span class="state ${d.Verified ? 'done' : 'pending'}">${d.Verified ? 'Работает' : 'Ждёт DNS'}</span>
  <div class="what"><b><a href="${esc(d.URL)}" target="_blank" rel="noopener">${esc(d.Domain)}${d.Prefix === '/' ? '' : esc(d.Prefix)}</a></b><small>${d.Verified ? (d.Strip ? `Путь ${esc(d.Prefix)} убирается перед передачей проекту` : 'Путь передаётся проекту как есть') : esc(d.Error || 'Проверяем DNS…')}</small></div>
  <div class="ops">${d.Verified ? '' : `<button data-dverify="${esc(d.Domain)}">Проверить</button>${role === 'admin' ? `<button class="ghost" data-dforce="${esc(d.Domain)}" title="Отметить как настроенный без проверки DNS">Принять</button>` : ''}`}<button class="ghost danger" data-dremove="${esc(d.Domain)}" data-prefix="${esc(d.Prefix)}" aria-label="Убрать домен">${icon('trash', 16)}</button></div>
</div>`,
          )
          .join('')}</div>`
      : '<p class="quiet">Свои домены ещё не подключены.</p>'
  }
<form id="domainForm" class="grid" style="margin-top:20px">
<div class="cols"><label>Домен<input id="dName" required placeholder="example.com" autocomplete="off" spellcheck="false"></label><label>Путь<input id="dPrefix" value="/" placeholder="/ или /api"></label></div>
<label class="check"><input type="checkbox" id="dStrip">Убирать путь перед передачей проекту (запрос /api/users придёт как /users)</label>
<p class="hint">Один домен может вести на разные проекты: например example.com на сайт, а example.com/api на сервер. Main сам выберет проект по самому длинному подходящему пути. Создайте A-запись домена на IP Main или CNAME поддомена на адрес Main.</p>
<div class="actions"><button class="primary">Подключить домен</button></div></form>`;
}

/* Settings form shared by new projects and project settings */
function settingsFields(v) {
  const env = Object.entries(v.Env || {})
    .map(([k, x]) => `${k}=${x}`)
    .join('\n');
  return `<div class="segmented" role="radiogroup" aria-label="Тип"><label><input type="radio" name="pkind" value="static" ${v.Kind === 'static' ? 'checked' : ''}>${icon('globe', 16)}Сайт</label><label><input type="radio" name="pkind" value="app" ${v.Kind !== 'static' ? 'checked' : ''}>${icon('rocket', 16)}Приложение</label></div>
<p class="hint" id="kindHint2"></p>
<div class="cols"><label>Фреймворк<input id="sFramework" value="${esc(v.Framework || '')}" placeholder="Определяется сам"></label><label>Папка проекта<input id="sRoot" value="${esc(v.Root || '')}" placeholder="Корень репозитория"></label></div>
<label>Установка зависимостей<input id="sInstall" value="${esc(v.Install || '')}" placeholder="Например: npm ci" spellcheck="false"></label>
<label>Сборка<input id="sBuild" value="${esc(v.Build || '')}" placeholder="Например: npm run build. Пусто — без сборки" spellcheck="false"></label>
<label id="outRow">Папка с результатом<input id="sOutput" value="${esc(v.Output || '')}" placeholder="dist, build или пусто" spellcheck="false"></label>
<label id="startRow">Команда запуска<input id="sStart" value="${esc(v.Start || '')}" placeholder="Например: npm start или python app.py --port $PORT" spellcheck="false"></label>
<label class="check" id="spaRow"><input type="checkbox" id="sSPA" ${v.SPA ? 'checked' : ''}>Одностраничное приложение: неизвестные пути отдают index.html</label>
<div class="cols"><label>Памяти на копию, МиБ<input id="sMiB" type="number" min="16" value="${v.MiB || 128}"></label><label>Копий, от<input id="sReplicas" type="number" min="1" max="16" value="${v.Replicas || 1}"></label><label>до<input id="sMax" type="number" min="1" max="16" value="${Math.max(v.MaxReplicas || 0, v.Replicas || 1)}"></label></div>
<p class="hint">Если места хватает, Main добавит копии до верхней границы и разместит их на разных устройствах. Небольшие проекты удобно ставить с 64–128 МиБ.</p>
<label class="check"><input type="checkbox" id="sSleep" ${v.Sleep ? 'checked' : ''}>Засыпать без посетителей через 15 минут, первый запрос разбудит</label>
<label>Переменные окружения<textarea id="sEnv" rows="3" placeholder="DATABASE_URL=postgres://...&#10;API_KEY=...">${esc(env)}</textarea></label>
<details class="more"><summary>Дополнительно</summary><div class="grid">
<div class="cols"><label>Гарантированных CPU<input id="sCPU" type="number" min="0" max="64" value="${v.CPU || 0}"></label><label>Диск на копию, ГиБ<input id="sDisk" type="number" min="0" step="0.5" value="${(v.DiskMiB || 0) / 1024}"></label><label>Памяти для сборки, МиБ<input id="sBuildMiB" type="number" min="256" value="${v.BuildMiB || 1536}"></label></div>
<div class="cols"><label>Путь проверки здоровья<input id="sHealth" value="${esc(v.Health || '/')}"></label><label>ОС устройств<select id="sOS" style="width:100%"><option value="">Любая</option><option value="linux" ${v.OS === 'linux' ? 'selected' : ''}>Linux</option><option value="windows" ${v.OS === 'windows' ? 'selected' : ''}>Windows</option></select></label></div>
<p class="hint">Приложение получает порт в переменной PORT и путь в BASE_PATH. Собранное приложение работает на устройствах той же ОС, где шла сборка.</p>
</div></details>`;
}
function syncKind() {
  const app = document.querySelector('input[name=pkind]:checked')?.value === 'app';
  $('startRow').hidden = !app;
  $('spaRow').hidden = app;
  $('kindHint2').textContent = app
    ? 'Приложение запускается командой и слушает порт из переменной PORT: Node.js, Python, Go и другие серверы.'
    : 'Статический сайт раздаётся напрямую из папки результата: HTML, Vite, React, Astro.';
}
function readSettings() {
  const env = {};
  for (const line of $('sEnv').value.split(/\r?\n/)) {
    const i = line.indexOf('=');
    if (i > 0) env[line.slice(0, i).trim()] = line.slice(i + 1);
  }
  const replicas = +$('sReplicas').value || 1;
  return {
    Kind: document.querySelector('input[name=pkind]:checked').value,
    Framework: $('sFramework').value.trim(),
    Root: $('sRoot').value.trim(),
    Install: $('sInstall').value.trim(),
    Build: $('sBuild').value.trim(),
    Output: $('sOutput').value.trim(),
    Start: $('sStart').value.trim(),
    SPA: $('sSPA').checked,
    MiB: +$('sMiB').value || 128,
    CPU: +$('sCPU').value || 0,
    Replicas: replicas,
    MaxReplicas: Math.max(replicas, +$('sMax').value || replicas),
    Sleep: $('sSleep').checked,
    Env: env,
    Health: $('sHealth').value.trim() || '/',
    OS: $('sOS').value,
    BuildMiB: +$('sBuildMiB').value || 1536,
    DiskMiB: Math.round((+$('sDisk').value || 0) * 1024),
  };
}

function projectSettings(p) {
  return `<form id="projectForm" class="grid">${settingsFields(p)}
${p.Repo ? `<div class="cols"><label>Ветка продакшена<input id="sBranch" value="${esc(p.Branch)}"></label><label>Новый токен GitHub<input id="sToken" type="password" placeholder="${p.HasToken ? 'Сохранён, оставьте пустым' : 'Не задан'}" autocomplete="off"></label></div>` : ''}
<div class="actions"><button type="button" class="danger" data-paction="delete">${icon('trash', 16)}Удалить проект</button><button class="primary">Сохранить</button></div>
<p class="hint">Команды сборки применяются к следующему деплою. Память, копии, переменные и команда запуска применяются сразу.</p></form>`;
}

function bindProject(p) {
  const f = $('projectForm');
  if (f) {
    syncKind();
    f.oninput = (e) => e.target.name === 'pkind' && syncKind();
    f.onsubmit = async (e) => {
      e.preventDefault();
      try {
        const body = { Action: 'update', ID: p.ID, ...readSettings() };
        if ($('sBranch')) body.Branch = $('sBranch').value.trim();
        if ($('sToken')?.value) body.Token = $('sToken').value;
        await projectApi(body);
        toast('Настройки сохранены');
      } catch (err) {
        fail(err);
      }
    };
  }
  const df = $('domainForm');
  if (df)
    df.onsubmit = async (e) => {
      e.preventDefault();
      try {
        await projectApi({ Action: 'domain-add', ID: p.ID, Domain: $('dName').value.trim(), Prefix: $('dPrefix').value.trim() || '/', Strip: $('dStrip').checked });
        toast('Домен добавлен, проверяем DNS');
        $('dName').value = '';
      } catch (err) {
        fail(err);
      }
    };
  const up = document.querySelector('[data-upload]');
  if (up)
    up.onchange = async () => {
      const file = up.files[0];
      if (!file) return;
      try {
        await projectApi({ Action: 'deploy', ID: p.ID, Binary: await base64(file), File: file.name });
        toast('Новая версия загружена, идёт деплой');
      } catch (err) {
        fail(err);
      }
    };
}

/* Build log */
async function openLog(projectID, depID) {
  let timer;
  const load = async () => {
    try {
      const r = await projectApi({ Action: 'logs', ID: projectID, Deployment: depID });
      const pre = $('buildLog');
      if (!pre) return clearInterval(timer);
      const atEnd = pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 20;
      pre.textContent = r.Log || 'Журнал пока пуст. Сборка ещё не началась или ждёт устройство с -allow-code.';
      if (atEnd) pre.scrollTop = pre.scrollHeight;
      const p = hs().Projects?.find((x) => x.ID === projectID);
      const d = p?.Deployments?.find((x) => x.ID === depID);
      $('logState').innerHTML = d ? `<span class="state ${depClass[d.State]}">${depStates[d.State]}</span>` : '';
      if (d && d.State !== 'building' && d.State !== 'queued') clearInterval(timer);
    } catch (e) {
      clearInterval(timer);
    }
  };
  modal('Журнал сборки', `<p id="logState"></p><pre id="buildLog" class="log">Загрузка…</pre>`);
  $('modal').addEventListener('close', () => clearInterval(timer), { once: true });
  await load();
  timer = setInterval(load, 2000);
}

/* New project wizard */
function newProject() {
  let step1 = { source: 'github' };
  sheet(
    'Новый проект',
    `<form id="np1" class="grid">
<div class="segmented" role="radiogroup" aria-label="Источник"><label><input type="radio" name="src" value="github" checked>${icon('git', 16)}GitHub</label><label><input type="radio" name="src" value="upload">${icon('upload', 16)}Архив</label></div>
<div id="srcGitHub" class="grid">
<label>Репозиторий<input id="npRepo" placeholder="https://github.com/owner/repo или owner/repo" autocomplete="off" spellcheck="false"></label>
<label>Токен GitHub<input id="npToken" type="password" autocomplete="off" placeholder="Нужен для приватных репозиториев и автодеплоя"></label>
<p class="hint">Создайте fine-grained токен для этого репозитория с правами Contents: read, Webhooks: read and write, Commit statuses: read and write. Токен хранится на Main в зашифрованном виде. Для публичного репозитория без автодеплоя токен не нужен.</p>
<div class="cols"><label>Ветка<input id="npBranch" placeholder="Основная ветка репозитория"></label><label>Папка проекта<input id="npRoot" placeholder="Корень, или например apps/web"></label></div>
</div>
<div id="srcUpload" class="grid" hidden><label>Zip-архив проекта, до 32 МиБ<input id="npFile" type="file" accept=".zip,.html"></label><label>Папка проекта<input id="npRootU" placeholder="Корень архива"></label></div>
<div class="actions"><button class="primary">Продолжить</button></div></form>`,
    { type: 'hostnew' },
  );
  const f = $('np1');
  f.oninput = () => {
    const gh = f.src.value === 'github';
    $('srcGitHub').hidden = !gh;
    $('srcUpload').hidden = gh;
  };
  $('npRepo').focus();
  f.onsubmit = async (e) => {
    e.preventDefault();
    const btn = f.querySelector('button.primary');
    btn.disabled = true;
    btn.textContent = 'Анализирую проект…';
    try {
      let det;
      if (f.src.value === 'github') {
        step1 = { source: 'github', Repo: $('npRepo').value.trim(), Token: $('npToken').value, Branch: $('npBranch').value.trim(), Root: $('npRoot').value.trim() };
        if (!step1.Repo) throw Error('Укажите репозиторий');
        const r = await projectApi({ Action: 'detect', ...step1 });
        det = r.Preset;
        step1.Branch = r.Branch;
        step1.Repo = r.Repo;
        step1.name = r.Repo.split('/')[1];
      } else {
        const file = $('npFile').files[0];
        if (!file) throw Error('Выберите архив проекта');
        step1 = { source: 'upload', Root: $('npRootU').value.trim(), File: file.name, Binary: await base64(file), name: file.name.replace(/\.[^.]+$/, '') };
        det = await projectApi({ Action: 'detect', Binary: step1.Binary, File: step1.File, Root: step1.Root });
      }
      step2(step1, det);
    } catch (err) {
      fail(err);
      btn.disabled = false;
      btn.textContent = 'Продолжить';
    }
  };
}

function slug(s) {
  return (
    String(s || 'project')
      .toLowerCase()
      .replace(/[^a-z0-9-]+/g, '-')
      .replace(/^-+|-+$/g, '')
      .slice(0, 32) || 'project'
  );
}

function step2(src, det) {
  const v = { ...det, Root: src.Root, Replicas: 1, MaxReplicas: 2, MiB: det.MiB || 128 };
  sheet(
    'Новый проект',
    `<p class="fit">${det.Framework && det.Framework !== 'Other' ? `Определён фреймворк <b>${esc(det.Framework)}</b>. Проверьте настройки и разверните проект.` : 'Фреймворк не определён. Укажите команды сборки и запуска.'}</p>
<form id="np2" class="grid">
<label>Имя проекта<input id="npName" required maxlength="32" pattern="[a-z0-9]([a-z0-9\\-]*[a-z0-9])?" value="${esc(slug(src.name))}"></label>
<p class="hint">Латиница в нижнем регистре, цифры и дефисы. Имя станет частью адреса.</p>
${settingsFields(v)}
<div class="actions"><button type="button" data-back>Назад</button><button class="primary">${icon('rocket', 16)}Развернуть</button></div></form>`,
    { type: 'hostnew' },
  );
  syncKind();
  const f = $('np2');
  f.oninput = (e) => e.target.name === 'pkind' && syncKind();
  f.querySelector('[data-back]').onclick = newProject;
  f.onsubmit = async (e) => {
    e.preventDefault();
    const btn = f.querySelector('button.primary');
    btn.disabled = true;
    try {
      const body = { Action: 'create', Name: $('npName').value.trim(), ...readSettings() };
      if (src.source === 'github') Object.assign(body, { Repo: src.Repo, Token: src.Token, Branch: src.Branch });
      else Object.assign(body, { Binary: src.Binary, File: src.File });
      const out = await projectApi(body);
      toast('Проект создан, идёт первый деплой');
      projectTab = 'deployments';
      hostTab = 'projects';
      if (role === 'tenant') tenantState = await hostApi('state');
      setTimeout(() => openProject(out.ID), role === 'tenant' ? 0 : 600);
    } catch (err) {
      fail(err);
      btn.disabled = false;
    }
  };
}

/* Invites and users */
function quotaForm(q) {
  return `<div class="cols"><label>Проектов<input id="qServices" type="number" min="0" value="${q.Services ?? 2}"></label><label>Копий всего<input id="qReplicas" type="number" min="0" value="${q.Replicas ?? 4}"></label><label>Доменов<input id="qDomains" type="number" min="0" value="${q.Domains ?? 1}"></label></div>
<div class="cols"><label>Памяти всего, МиБ<input id="qMiB" type="number" min="0" value="${q.MiB ?? 512}"></label><label>Гарантированных CPU<input id="qCPU" type="number" min="0" value="${q.CPU ?? 0}"></label><label>Минут сборки в сутки<input id="qBuild" type="number" min="0" value="${q.BuildMinutes ?? 60}"></label></div>
<p class="hint">0 минут сборки — без ограничения. Пользователь видит свои лимиты и использование.</p>`;
}
const readQuota = () => ({
  Services: +$('qServices').value,
  Replicas: +$('qReplicas').value,
  Domains: +$('qDomains').value,
  MiB: +$('qMiB').value,
  CPU: +$('qCPU').value,
  BuildMinutes: +$('qBuild').value,
});
function invite() {
  modal(
    'Пригласить пользователя',
    `<form id="invForm" class="grid"><label>Для кого<input id="invNote" maxlength="200" placeholder="Например: Аня, сайт портфолио"></label>${quotaForm({})}
<div class="cols"><label>Действует, дней<input id="invDays" type="number" min="1" max="365" value="7"></label><label>Регистраций по ссылке<input id="invUses" type="number" min="1" max="1000" value="1"></label></div>
<div class="actions"><button class="primary">Создать ссылку</button></div></form>`,
  );
  $('invForm').onsubmit = async (e) => {
    e.preventDefault();
    try {
      const r = await hostApi('admin', { Action: 'invite', Note: $('invNote').value.trim(), ...readQuota(), Days: +$('invDays').value, MaxUses: +$('invUses').value });
      const link = location.origin + '/#join=' + r.Code;
      modal(
        'Ссылка-приглашение',
        `<p class="hint" style="margin:0 0 10px">Отправьте ссылку человеку. Она показывается один раз. По ней он зарегистрируется и получит свой ключ для входа.</p><pre id="invLink" class="secret">${esc(link)}</pre><div class="row"><button data-copy="invLink">${icon('copy', 16)}Скопировать</button></div>`,
      );
    } catch (err) {
      fail(err);
    }
  };
}
function editTenant(id) {
  const t = hs().Tenants?.find((x) => x.ID === id);
  if (!t) return;
  modal(
    'Лимиты: ' + t.Name,
    `<form id="tenForm" class="grid">${quotaForm(t.Quota)}<div class="actions"><button class="primary">Сохранить</button></div></form>`,
  );
  $('tenForm').onsubmit = async (e) => {
    e.preventDefault();
    try {
      await hostApi('admin', { Action: 'tenant', ID: id, ...readQuota(), Suspended: t.Suspended });
      closeLayer($('modal'));
      toast('Лимиты сохранены');
    } catch (err) {
      fail(err);
    }
  };
}

/* Clicks inside the hosting tab and sheets */
document.addEventListener('click', async (e) => {
  if (e.target.closest('[data-stop]')) return; // links inside rows
  const b = e.target.closest('[data-htab],[data-project],[data-newproject],[data-ptab],[data-paction],[data-log],[data-promote],[data-redeploy],[data-cancel-dep],[data-dverify],[data-dforce],[data-dremove],[data-invite],[data-invite-revoke],[data-tenant-edit],[data-tenant-toggle],[data-tenant-delete],[data-fill-url]');
  if (!b) return;
  const d = b.dataset;
  const p = sheetState?.type === 'project' ? hs().Projects?.find((x) => x.ID === sheetState.id) : null;
  try {
    if (d.htab) {
      hostTab = d.htab;
      return render();
    }
    if (d.project) {
      projectTab = 'overview';
      return openProject(d.project);
    }
    if (d.newproject !== undefined) return newProject();
    if (d.ptab) {
      projectTab = d.ptab;
      return p && openProject(p.ID);
    }
    if (d.fillUrl !== undefined) return ($('publicURL').value = location.origin);
    if (d.invite !== undefined) return invite();
    if (d.tenantEdit) return editTenant(d.tenantEdit);
    if (d.inviteRevoke) {
      if (!(await ask('Отозвать приглашение?', 'По этой ссылке больше нельзя будет зарегистрироваться. Уже созданные учётные записи останутся.', 'Отозвать'))) return;
      await hostApi('admin', { Action: 'revoke-invite', ID: d.inviteRevoke });
      return toast('Приглашение отозвано');
    }
    if (d.tenantToggle) {
      const t = hs().Tenants.find((x) => x.ID === d.tenantToggle);
      await hostApi('admin', { Action: 'tenant', ID: t.ID, ...t.Quota, Suspended: !t.Suspended });
      return toast(t.Suspended ? 'Пользователь возобновлён' : 'Пользователь приостановлен, его проекты остановлены');
    }
    if (d.tenantDelete) {
      const t = hs().Tenants.find((x) => x.ID === d.tenantDelete);
      if (!(await ask('Удалить пользователя ' + t.Name + '?', 'Его проекты, деплои и домены будут удалены.', 'Удалить'))) return;
      await hostApi('admin', { Action: 'delete-tenant', ID: t.ID });
      return toast('Пользователь удалён');
    }
    if (!p) return;
    if (d.paction === 'delete') {
      if (!(await ask('Удалить проект ' + p.Name + '?', 'Деплои, домены и копии будут удалены, webhook в GitHub отключён.', 'Удалить проект'))) return;
      await projectApi({ Action: 'delete', ID: p.ID });
      closeLayer($('sheet'));
      return toast('Проект удалён');
    }
    if (d.paction) {
      b.disabled = true;
      await projectApi({ Action: d.paction, ID: p.ID });
      b.disabled = false;
      return toast({ deploy: 'Деплой запущен', stop: 'Проект остановлен', start: 'Проект запущен' }[d.paction]);
    }
    if (d.log) return openLog(p.ID, d.log);
    if (d.promote) {
      await projectApi({ Action: 'promote', ID: p.ID, Deployment: d.promote });
      return toast('Деплой стал продакшеном');
    }
    if (d.redeploy) {
      await projectApi({ Action: 'redeploy', ID: p.ID, Deployment: d.redeploy });
      return toast('Пересборка запущена');
    }
    if (d.cancelDep) {
      await projectApi({ Action: 'cancel', ID: p.ID, Deployment: d.cancelDep });
      return toast('Сборка отменена');
    }
    if (d.dverify) {
      await projectApi({ Action: 'domain-verify', ID: p.ID, Domain: d.dverify });
      return toast('Проверяем DNS');
    }
    if (d.dforce) {
      await projectApi({ Action: 'domain-verify', ID: p.ID, Domain: d.dforce, Force: true });
      return toast('Домен принят');
    }
    if (d.dremove) {
      await projectApi({ Action: 'domain-remove', ID: p.ID, Domain: d.dremove, Prefix: d.prefix });
      return toast('Домен отключён');
    }
  } catch (err) {
    b.disabled = false;
    fail(err);
  }
});
document.addEventListener('change', async (e) => {
  const c = e.target.closest('[data-share]');
  if (!c) return;
  try {
    await hostApi('admin', { Action: 'share', Name: c.dataset.share, Shared: c.checked });
    toast(c.checked ? 'Устройство открыто для проектов пользователей' : 'Проекты пользователей переедут с этого устройства');
  } catch (err) {
    c.checked = !c.checked;
    fail(err);
  }
});
document.addEventListener('submit', async (e) => {
  if (e.target.id !== 'hostSettings') return;
  e.preventDefault();
  try {
    await projectApi({ Action: 'settings', PublicURL: $('publicURL').value.trim() });
    toast('Сохранено');
  } catch (err) {
    fail(err);
  }
});
document.addEventListener('keydown', (e) => {
  if (e.key === 'Enter' && e.target.matches('.proj[data-project]')) e.target.click();
});
$('newProject').onclick = newProject;

/* Startup */
route();
const joinCode = location.hash.startsWith('#join=') ? decodeURIComponent(location.hash.slice(6)) : '';
if (joinCode && !key) joinScreen(joinCode);
else if (key && role === 'tenant') startTenant();
else if (key) connect();
else $('token').focus();
