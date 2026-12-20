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
const targetName = (d) => (d.Target === 'production' ? 'Основная' : d.PR ? `PR #${d.PR}` : 'Предпросмотр');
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
      setLive(true, 'Обновление каждые 3 с');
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
<p>Вам предоставлена возможность размещать проекты: сайты, API и приложения. Укажите имя, под которым учётная запись будет отображаться администратору.</p>
<label class="field"><span class="sr">Имя пользователя</span><input id="joinName" required minlength="2" maxlength="64" placeholder="Имя пользователя или название команды" autocomplete="name"></label>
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
      box.innerHTML = `<div class="mark" aria-hidden="true"><i></i></div><h1>Регистрация завершена</h1>
<p>Ключ для входа учётной записи «${esc(out.Name)}» отображается однократно. Сохраните его в менеджере паролей.</p>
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
    return `${esc(h.Name)}: проектов <b>${u.Services} из ${lim(q.Services)}</b>, памяти <b>${mib(u.MiB)} из ${lim(q.MiB, mib)}</b>, доменов ${u.Domains} из ${lim(q.Domains)}, сборка ${u.BuildMinutes} из ${lim(q.BuildMinutes)} мин в сутки.`;
  }
  const ps = h.Projects || [];
  const live = ps.filter((p) => p.Service?.Running > 0).length;
  const hosts = h.Hosts || [];
  if (!hosts.length) return 'Для размещения проектов необходимо подключить устройство с разрешённым хостингом.';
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

const num = (x) => (Math.round(x * 10) / 10).toLocaleString('ru-RU');
function scaleText(p, s) {
  const lo = p.Replicas || 1,
    hi = Math.max(lo, p.MaxReplicas || lo);
  const range = lo === hi ? `${lo}` : `от ${lo} до ${hi}`;
  let t = `Нагрузка: ${num(s.Rate || 0)} запросов в секунду, ${num(s.Load || 0)} одновременных. Копий работает ${s.Running} (допустимо ${range}`;
  if (p.Scale?.Mode === 'load') {
    const goals = [p.Scale.RPS ? `${num(p.Scale.RPS)} запросов в секунду` : '', p.Scale.Concurrency ? `${p.Scale.Concurrency} одновременных запросов` : ''].filter(Boolean).join(' или ');
    t += `; по нагрузке требуется ${s.Desired || lo}, цель на копию — ${goals}`;
  } else if (hi > lo) t += '; дополнительные копии занимают свободные ресурсы';
  return `${t}). Всего запросов ${s.Requests}${s.Failures ? `, ошибок соединения ${s.Failures}` : ''}.`;
}
function projectStatus(p) {
  const s = p.Service;
  if (p.State === 'queued') return ['pending', 'В очереди'];
  if (p.State === 'building') return ['running', 'Сборка'];
  if (!p.Production) return p.State === 'error' ? ['failed', 'Ошибка сборки'] : ['pending', 'Не развёрнут'];
  if (s?.Stopped) return ['cancelled', 'Остановлен'];
  if (s?.Running > 0) return ['done', 'Работает'];
  if (p.Sleep && !s?.Items?.length) return ['pending', 'Приостановлен'];
  if (s?.Waiting) return ['pending', 'Ожидает устройство'];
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
    return `<div class="start"><h2>Создание первого проекта</h2><ol>
<li><span class="n">1</span><div><b>Импортируйте репозиторий</b><span>Укажите репозиторий GitHub. Орбита определит конфигурацию проекта, выполнит сборку на устройстве и назначит адрес.</span></div><button class="primary" data-newproject>Новый проект</button></li>
<li><span class="n">2</span><div><b>Автоматическое развёртывание</b><span>Изменения в основной ветке публикуются как основная версия, остальные ветки и запросы на слияние получают отдельные адреса для предварительного просмотра.</span></div></li>
<li><span class="n">3</span><div><b>Подключите домен</b><span>example.com может обслуживаться одним проектом, а example.com/api — другим. Сертификаты выпускаются автоматически.</span></div></li>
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
    return `<div class="start"><h2>Устройства с хостингом отсутствуют</h2><ol>
<li><span class="n">1</span><div><b>Разрешите хостинг на устройстве</b><span>При подключении устройства отметьте параметр «Разрешить хостинг сайтов и приложений» или запустите агент с флагом <code>-allow-hosting</code>.</span></div><button data-pair>Подключить устройство</button></li>
<li><span class="n">2</span><div><b>Откройте порт (необязательно)</b><span>С флагом <code>-host-listen :8790</code> Main проверяет возможность прямого подключения к устройству. В противном случае трафик передаётся через исходящий туннель, публичный IP-адрес не требуется.</span></div></li>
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
  ${x.Builders?.length ? `<small class="muted builders">Docker: ${x.Builders.map((b) => builderNames[b] || b).join(', ')}</small>` : ''}
  <label class="check" title="Разрешить размещать здесь проекты приглашённых пользователей"><input type="checkbox" data-share="${esc(x.Name)}" ${x.Shared ? 'checked' : ''}>Для пользователей</label>
</div>`;
    })
    .join('')}</div>
<p class="legend">Проекты пользователей размещаются только на устройствах с отметкой «Для пользователей». Копии одного проекта всегда располагаются на разных устройствах; при отключении устройства его копии переносятся на другие.</p>`;
}

const lim = (v, f = (x) => x) => (v === unlimited ? '∞' : f(v));
const quotaText = (q, u) =>
  [
    ['проекты', u?.Services, lim(q.Services)],
    ['копии', u?.Replicas, lim(q.Replicas)],
    ['память', u ? mib(u.MiB) : null, lim(q.MiB, mib)],
    ['CPU', u?.CPU, lim(q.CPU)],
    ['домены', u?.Domains, lim(q.Domains)],
    ['сборка, мин/сут', u?.BuildMinutes, lim(q.BuildMinutes)],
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
    : '<p class="quiet">Пользователи отсутствуют. Для предоставления доступа создайте приглашение и передайте ссылку пользователю.</p>'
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
<p class="hint">Используется для webhook GitHub, ссылок в статусах коммитов и проверки DNS собственных доменов. При отсутствии HTTPS-адреса Main проверяет наличие новых коммитов один раз в минуту.${!s.PublicURL && location.protocol === 'https:' ? ` <button type="button" class="link" data-fill-url>Подставить ${esc(location.origin)}</button>` : ''}</p>
<div class="actions"><button class="primary">Сохранить</button></div>
</form>
<div class="block"><div class="head"><h2>Адреса проектов</h2></div>
${
  h.Domain
    ? `<p>Проекты доступны по адресам <code>имя.${esc(h.Domain)}</code>, предварительные версии — <code>имя-xxxxxx.${esc(h.Domain)}</code>. Собственные домены подключаются в параметрах проекта.</p>
<h3>Caddy</h3><p class="hint">Создайте DNS-записи <code>*.${esc(h.Domain)}</code> и собственных доменов, указывающие на сервер. Приведённый блок Caddyfile обеспечивает выпуск сертификатов для всех проектов и доменов, зарегистрированных в Main.</p><pre id="caddyCfg">${esc(caddy)}</pre><div class="row"><button data-copy="caddyCfg">${icon('copy', 16)}Скопировать</button></div>`
    : `<p>В настоящее время проекты доступны по адресам вида <code>${esc(location.origin)}/s/имя/</code>. Для назначения проектам отдельных поддоменов и подключения собственных доменов с HTTPS задайте на Main переменную <code>ORBITA_HOSTING_DOMAIN=apps.example.com</code> и перезапустите его.</p>`
}</div>`;
}

/* Project sheet */
function openServiceById(id) {
  const p = (hs().Projects || []).find((x) => 'p-' + x.ID === id || x.Deployments?.some((d) => 'd-' + d.ID === id));
  if (p) return openProject(p.ID);
  toast('Сервис не связан с проектом');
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
    ['deployments', 'Развёртывания'],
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
<dt>Основная версия</dt><dd><a href="${esc(absolute(p.URL))}" target="_blank" rel="noopener">${esc(shortURL(p.URL))}</a>${p.Domains?.length ? '<br>' + p.Domains.map((d) => `<a href="${esc(d.URL)}" target="_blank" rel="noopener">${esc(d.Domain + (d.Prefix === '/' ? '' : d.Prefix))}</a>${d.Verified ? '' : ' <span class="warnTag">ожидает настройки DNS</span>'}`).join('<br>') : ''}</dd>
<dt>Версия</dt><dd>${esc(prod.Message || 'Без описания')}<br><span class="muted">${prod.SHA ? `<code>${prod.SHA.slice(0, 7)}</code> ` : ''}${esc(prod.Branch || '')}${prod.Author ? ', ' + esc(prod.Author) : ''}, ${ago(prod.Created)}</span></dd>
<dt>Источник</dt><dd>${p.Repo ? `<a href="https://github.com/${esc(p.Repo)}" target="_blank" rel="noopener">${esc(p.Repo)}</a>, ветка ${esc(p.Branch)}` : 'Загрузка архивом'}</dd>
<dt>Обновления</dt><dd>${p.Repo ? (p.HookError ? `<span class="warnTag">${esc(p.HookError)}</span>` : 'Webhook GitHub подключён, изменения развёртываются автоматически') : 'Новые версии загружаются вручную'}</dd>
<dt>Фреймворк</dt><dd>${esc(p.Framework || '—')}, ${kindName[p.Kind]}</dd>
</dl>`;
  else html += `<p class="fit wait">${p.State === 'error' ? `Сборка завершилась ошибкой${p.Deployments?.[0]?.Error ? ': ' + esc(p.Deployments[0].Error.split('\n')[0]) : ''}. Полный журнал доступен в разделе «Развёртывания».` : p.Deployments?.[0]?.Waiting ? `Сборка ожидает в очереди. ${esc(p.Deployments[0].Waiting)}.` : 'Выполняется первое развёртывание. Адрес будет доступен после завершения сборки.'}</p>`;
  if (s) {
    html += `<h3>Копии</h3>${s.Waiting ? `<p class="fit wait">${esc(s.Waiting)}</p>` : ''}${
      s.Items?.length
        ? `<div class="replicas">${s.Items.map(
            (r) => `<details><summary><span class="state ${r.State === 'running' ? 'done' : r.State === 'failed' ? 'failed' : 'running'}">${{ running: 'Работает', starting: 'Запускается', assigned: 'Назначена', restarting: 'Перезапуск', failed: 'Сбой' }[r.State] || r.State}</span><b>${esc(r.Device)}</b><span class="muted">${r.Route === 'direct' ? 'напрямую' : 'туннель'} ${r.RTTMS} мс${r.Restarts ? `, перезапусков ${r.Restarts}` : ''}</span></summary>${r.Error ? `<pre class="bad">${esc(r.Error)}</pre>` : ''}<pre>${esc(r.Log || 'Журнал пуст')}</pre></details>`,
          ).join('')}</div>`
        : `<p class="muted">${p.Sleep ? 'Проект приостановлен из-за отсутствия посетителей; первый запрос возобновит его работу.' : 'Копии ещё не запущены.'}</p>`
    }<p class="hint">${scaleText(p, s)}</p>`;
  }
  html += `<div class="actions">${s ? `<button data-paction="${s.Stopped ? 'start' : 'stop'}">${icon(s.Stopped ? 'play' : 'pause', 16)}${s.Stopped ? 'Запустить' : 'Остановить'}</button>` : ''}${
    p.Repo ? `<button class="primary" data-paction="deploy">${icon('rocket', 16)}Развернуть последнюю версию</button>` : `<label class="button primary">${icon('upload', 16)}Загрузить новую версию<input type="file" data-upload hidden></label>`
  }</div>`;
  return html;
}

function projectDeployments(p) {
  const ds = p.Deployments || [];
  if (!ds.length) return '<p class="quiet">Развёртывания отсутствуют.</p>';
  return `<div class="deploys">${ds
    .map(
      (d) => `<div class="dep">
  <span class="state ${depClass[d.State]}">${depStates[d.State]}</span>
  <div class="what"><b>${esc(d.Message || 'Без описания')}</b><small>${d.Production ? '<span class="prodTag">Основная</span> ' : `<span class="ownerTag">${targetName(d)}</span> `}${d.SHA ? `<code>${d.SHA.slice(0, 7)}</code> ` : ''}${esc(d.Branch || '')}${d.Author ? ', ' + esc(d.Author) : ''}, ${ago(d.Created)}</small>${d.Error ? `<small class="badText">${esc(d.Error.split('\n')[0])}</small>` : ''}${d.Waiting ? `<small class="warnText">${esc(d.Waiting)}</small>` : ''}</div>
  <div class="ops">${d.State === 'ready' ? `<a class="button ghost" href="${esc(absolute(d.URL))}" target="_blank" rel="noopener" title="${esc(shortURL(d.URL))}">${icon('external', 16)}</a>` : ''}${d.Job || d.Kind === 'docker' || d.Origin === 'image' || d.State === 'ready' ? `<button class="ghost" data-log="${d.ID}" title="Журнал сборки">${icon('logs', 16)}</button>` : ''}${d.State === 'ready' && !d.Production ? `<button data-promote="${d.ID}">Сделать основной</button>` : ''}${d.State === 'building' || d.State === 'queued' ? `<button class="ghost danger" data-cancel-dep="${d.ID}">Отменить</button>` : `<button class="ghost" data-redeploy="${d.ID}" title="Пересобрать">${icon('repeat', 16)}</button>`}</div>
</div>`,
    )
    .join('')}</div><p class="legend">Основная версия переключается без простоя: предыдущая копия обслуживает запросы до запуска новой. Предварительные версии приостанавливаются через 15 минут без посетителей.</p>`;
}

function domainRecord(d) {
  if (!d.RecordType) return `<p class="hint">Для проверки DNS укажите публичный адрес Main на вкладке «Хостинг → Настройки».</p>`;
  const cell = (v) => `<td><code>${esc(v)}</code><button type="button" class="ghost tiny" data-copytext="${esc(v)}" title="Скопировать">${icon('copy', 14)}</button></td>`;
  return `<table class="dns"><thead><tr><th>Тип</th><th>Имя</th><th>Значение</th></tr></thead><tbody><tr><td><code>${d.RecordType}</code></td>${cell(d.RecordHost)}${cell(d.RecordValue)}</tr></tbody></table>`;
}
function domainRow(d) {
  const state = d.Verified
    ? d.TLS
      ? ['done', 'Работает']
      : d.TLSError
        ? ['pending', 'Ожидает TLS']
        : ['done', 'DNS настроен']
    : ['pending', 'Ожидает DNS'];
  const name = esc(d.Domain) + (d.Prefix === '/' ? '' : esc(d.Prefix));
  const what = d.Redirect
    ? `Перенаправление на ${esc(d.Redirect)} (308)`
    : d.Prefix === '/'
      ? 'Все пути домена'
      : d.Strip
        ? `Путь ${esc(d.Prefix)} удаляется перед передачей проекту`
        : `Путь ${esc(d.Prefix)} передаётся проекту как есть`;
  const checked = d.Checked ? `Проверено ${ago(d.Checked)}; повторная проверка выполняется автоматически.` : 'Выполняется проверка DNS…';
  return `<div class="domain">
<div class="dep">
  <span class="state ${state[0]}">${state[1]}</span>
  <div class="what"><b>${d.Verified ? `<a href="${esc(d.URL)}" target="_blank" rel="noopener">${name}</a>` : name}</b><small>${what}</small></div>
  <div class="ops">${d.Verified ? '' : `<button data-dverify="${esc(d.Domain)}">Проверить</button>${role === 'admin' ? `<button class="ghost" data-dforce="${esc(d.Domain)}" title="Подтвердить домен без проверки DNS">Подтвердить</button>` : ''}`}<button class="ghost danger" data-dremove="${esc(d.Domain)}" data-prefix="${esc(d.Prefix)}" aria-label="Отключить домен ${esc(d.Domain)}">${icon('trash', 16)}</button></div>
</div>
${
  d.Verified
    ? d.TLSError
      ? `<p class="hint">${esc(d.TLSError)}.</p>`
      : ''
    : `<div class="dnsbox"><p>Создайте у регистратора домена следующую запись. После её появления домен будет подключён автоматически, сертификат HTTPS выпускается без участия пользователя.</p>${domainRecord(d)}${d.Error ? `<p class="warnText">${esc(d.Error)}.</p>` : ''}<p class="hint">${checked}</p></div>`
}</div>`;
}
function projectDomains(p) {
  const ds = p.Domains || [];
  return `${ds.length ? `<div class="domains">${ds.map(domainRow).join('')}</div>` : '<p class="quiet">Собственные домены не подключены.</p>'}
<form id="domainForm" class="grid" style="margin-top:20px">
<div class="addline"><label class="grow"><span class="sr">Домен</span><input id="dName" required placeholder="example.com" autocomplete="off" spellcheck="false" autocapitalize="none"></label><button class="primary">Подключить</button></div>
<label class="check"><input type="checkbox" id="dWWW" checked><span id="dWWWText">Подключить также вариант с www и перенаправлять его на основной домен</span></label>
<details class="more"><summary>Маршрутизация по пути</summary><div class="grid">
<label>Путь<input id="dPrefix" value="/" placeholder="/ или /api"></label>
<label class="check"><input type="checkbox" id="dStrip">Удалять префикс пути перед передачей запроса (запрос /api/users поступит как /users)</label>
<p class="hint">Один домен может обслуживаться несколькими проектами, например example.com — сайтом, а example.com/api — сервером. Main выбирает проект по наиболее длинному совпадающему префиксу пути.</p>
</div></details></form>`;
}

/* Settings form shared by new projects and project settings */
const builderNames = {
  dockerfile: 'Dockerfile',
  nixpacks: 'Nixpacks',
  railpack: 'Railpack',
  buildpacks: 'Cloud Native Buildpacks',
  image: 'Готовый образ',
};
function settingsFields(v) {
  const env = Object.entries(v.Env || {})
    .map(([k, x]) => `${k}=${x}`)
    .join('\n');
  const kind = v.Kind || 'app';
  const devices = (hs().Hosts || []).filter((x) => x.Name);
  const radio = (value, ic, label) =>
    `<label><input type="radio" name="pkind" value="${value}" ${kind === value ? 'checked' : ''}>${icon(ic, 16)}${label}</label>`;
  return `<div class="segmented" role="radiogroup" aria-label="Тип проекта">${radio('static', 'globe', 'Сайт')}${radio('app', 'rocket', 'Приложение')}${radio('docker', 'docker', 'Контейнер')}</div>
<p class="hint" id="kindHint2"></p>
<div class="cols"><label>Фреймворк<input id="sFramework" value="${esc(v.Framework || '')}" placeholder="Определяется автоматически"></label><label>Папка проекта<input id="sRoot" value="${esc(v.Root || '')}" placeholder="Корень репозитория"></label></div>
<div id="buildRows" class="grid">
<label>Установка зависимостей<input id="sInstall" value="${esc(v.Install || '')}" placeholder="Например: npm ci" spellcheck="false"></label>
<label>Сборка<input id="sBuild" value="${esc(v.Build || '')}" placeholder="Например: npm run build. Пустое поле означает отсутствие сборки" spellcheck="false"></label>
<label id="outRow">Папка с результатом сборки<input id="sOutput" value="${esc(v.Output || '')}" placeholder="dist, build или пусто" spellcheck="false"></label>
<label id="startRow">Команда запуска<input id="sStart" value="${esc(v.Start || '')}" placeholder="Например: npm start или python app.py --port $PORT" spellcheck="false"></label>
<label class="check" id="spaRow"><input type="checkbox" id="sSPA" ${v.SPA ? 'checked' : ''}>Одностраничное приложение: для неизвестных путей возвращается index.html</label>
</div>
<div id="dockerRows" class="grid">
<div class="cols"><label>Способ сборки<select id="sBuilder" style="width:100%">${Object.entries(builderNames)
    .map(([k, t]) => `<option value="${k}" ${(v.Builder || 'dockerfile') === k ? 'selected' : ''}>${t}</option>`)
    .join('')}</select></label><label>Порт контейнера<input id="sPort" type="number" min="1" max="65535" value="${v.Port || 3000}"></label></div>
<label id="dockerfileRow">Путь к Dockerfile<input id="sDockerfile" value="${esc(v.Dockerfile || 'Dockerfile')}" spellcheck="false"></label>
<label id="imageRow">Образ<input id="sImage" value="${esc(v.Image || '')}" placeholder="Например: nginx:1.27 или ghcr.io/owner/app:latest" spellcheck="false"></label>
<p class="hint" id="builderHint"></p>
<label>Постоянный том<input id="sVolume" value="${esc(v.Volume || '')}" placeholder="Путь внутри контейнера, например /data. Пустое поле — без тома" spellcheck="false"></label>
</div>
<div class="cols"><label>Памяти на копию, МиБ<input id="sMiB" type="number" min="16" value="${v.MiB || 128}"></label><label>Копий, от<input id="sReplicas" type="number" min="1" max="16" value="${v.Replicas || 1}"></label><label>до<input id="sMax" type="number" min="1" max="16" value="${Math.max(v.MaxReplicas || 0, v.Replicas || 1)}"></label></div>
<div class="cols"><label>Масштабирование<select id="sScale" style="width:100%"><option value="">По свободным ресурсам</option><option value="load" ${v.Scale?.Mode === 'load' ? 'selected' : ''}>По нагрузке</option></select></label><label class="scaleRow">Запросов в секунду<input id="sRPS" type="number" min="0" step="1" value="${v.Scale?.RPS || ''}" placeholder="Не учитывается"></label><label class="scaleRow">Одновременных запросов<input id="sConc" type="number" min="0" step="1" value="${v.Scale?.Concurrency || (v.Scale?.Mode === 'load' ? '' : 10)}" placeholder="Не учитывается"></label></div>
<label class="scaleRow">Задержка перед уменьшением, минут<input id="sCool" type="number" min="1" max="1440" value="${v.Scale?.CooldownMin || 5}"></label>
<p class="hint" id="scaleHint"></p>
<label class="check"><input type="checkbox" id="sSleep" ${v.Sleep ? 'checked' : ''}>Останавливать при отсутствии посетителей в течение 15 минут; первый запрос запускает проект повторно</label>
<label>Переменные окружения<textarea id="sEnv" rows="3" placeholder="DATABASE_URL=postgres://...&#10;API_KEY=...">${esc(env)}</textarea></label>
<details class="more"><summary>Дополнительно</summary><div class="grid">
<div class="cols"><label>Гарантированных CPU<input id="sCPU" type="number" min="0" max="64" value="${v.CPU || 0}"></label><label>Диск на копию, ГиБ<input id="sDisk" type="number" min="0" step="0.5" value="${(v.DiskMiB || 0) / 1024}"></label><label id="buildMemRow">Памяти для сборки, МиБ<input id="sBuildMiB" type="number" min="256" value="${v.BuildMiB || 1536}"></label></div>
<div class="cols"><label>Путь проверки работоспособности<input id="sHealth" value="${esc(v.Health || '/')}"></label><label id="osRow">ОС устройств<select id="sOS" style="width:100%"><option value="">Любая</option><option value="linux" ${v.OS === 'linux' ? 'selected' : ''}>Linux</option><option value="windows" ${v.OS === 'windows' ? 'selected' : ''}>Windows</option></select></label>${
    role === 'admin'
      ? `<label>Устройство<select id="sDevice" style="width:100%"><option value="">Любое подходящее</option>${devices
          .map((x) => `<option value="${esc(x.Name)}" ${v.Device === x.Name ? 'selected' : ''}>${esc(x.Name)}</option>`)
          .join('')}${v.Device && !devices.some((x) => x.Name === v.Device) ? `<option value="${esc(v.Device)}" selected>${esc(v.Device)} (не в сети)</option>` : ''}</select></label>`
      : ''
  }</div>
<p class="hint">Приложение получает номер порта в переменной PORT и префикс адреса в BASE_PATH. Собранное приложение запускается на устройствах той же операционной системы, на которой выполнялась сборка. Привязка к устройству необходима проекту с постоянным томом.</p>
</div></details>`;
}
function syncScale() {
  const load = $('sScale').value === 'load';
  document.querySelectorAll('.scaleRow').forEach((x) => (x.hidden = !load));
  $('scaleHint').textContent = load
    ? 'Main измеряет поток запросов к проекту и добавляет копию, как только нагрузка на одну копию превышает любую из заданных целей (запросов в секунду или одновременных запросов на копию), не выходя за верхнюю границу. Копия удаляется после того, как нагрузка остаётся ниже цели в течение заданной задержки; нижняя граница сохраняется всегда. Копии, добавленные по нагрузке, вытесняют копии других проектов, занимающие свободные ресурсы.'
    : 'Main размещает нижнюю границу копий, а при наличии свободных ресурсов добавляет копии вплоть до верхней границы на разных устройствах. Для небольших проектов достаточно 64–128 МиБ на копию.';
}
function syncKind() {
  syncScale();
  const kind = document.querySelector('input[name=pkind]:checked')?.value;
  const docker = kind === 'docker',
    app = kind === 'app';
  $('buildRows').hidden = docker;
  $('dockerRows').hidden = !docker;
  $('startRow').hidden = !app;
  $('spaRow').hidden = kind !== 'static';
  $('buildMemRow').hidden = docker;
  $('osRow').hidden = docker;
  const b = $('sBuilder').value;
  $('dockerfileRow').hidden = b !== 'dockerfile';
  $('imageRow').hidden = b !== 'image';
  $('builderHint').textContent = {
    dockerfile: 'Образ собирается на устройстве хостинга по Dockerfile проекта.',
    nixpacks: 'Nixpacks определяет язык и собирает образ без Dockerfile. На устройстве требуется установленный nixpacks.',
    railpack: 'Railpack, преемник Nixpacks от Railway, собирает образ без Dockerfile. На устройстве требуются railpack и BuildKit.',
    buildpacks: 'Образ собирается утилитой pack с набором Paketo Buildpacks. На устройстве требуется установленный pack.',
    image: 'Готовый образ загружается из реестра. При повторном развёртывании загружается актуальная версия тега.',
  }[b];
  $('kindHint2').textContent = docker
    ? 'Контейнер собирается и запускается Docker на устройстве хостинга с ограничением CPU и памяти. Требуется агент с флагом -allow-docker.'
    : app
      ? 'Приложение запускается командой и принимает запросы на порту из переменной PORT: Node.js, Python, Go и другие серверы.'
      : 'Статический сайт раздаётся непосредственно из папки результата сборки: HTML, Vite, React, Astro.';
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
    Builder: $('sBuilder').value,
    Dockerfile: $('sDockerfile').value.trim(),
    Image: $('sImage').value.trim(),
    Port: +$('sPort').value || 3000,
    Volume: $('sVolume').value.trim(),
    Device: $('sDevice')?.value || '',
    Scale:
      $('sScale').value === 'load'
        ? { Mode: 'load', RPS: +$('sRPS').value || 0, Concurrency: +$('sConc').value || 0, CooldownMin: +$('sCool').value || 5 }
        : {},
  };
}

function projectSettings(p) {
  return `<form id="projectForm" class="grid">${settingsFields(p)}
${p.Repo ? `<div class="cols"><label>Ветка основной версии<input id="sBranch" value="${esc(p.Branch)}"></label><label>Новый токен GitHub<input id="sToken" type="password" placeholder="${p.HasToken ? 'Сохранён, оставьте пустым' : 'Не задан'}" autocomplete="off"></label></div>` : ''}
<div class="actions"><button type="button" class="danger" data-paction="delete">${icon('trash', 16)}Удалить проект</button><button class="primary">Сохранить</button></div>
<p class="hint">Команды сборки применяются при следующем развёртывании. Память, число копий, переменные окружения и команда запуска применяются немедленно.</p></form>`;
}

function bindProject(p) {
  const f = $('projectForm');
  if (f) {
    syncKind();
    f.oninput = (e) => (e.target.name === 'pkind' || e.target.id === 'sBuilder' || e.target.id === 'sScale') && syncKind();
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
    $('dName').oninput = () => {
      const n = $('dName').value.trim().toLowerCase().replace(/^https?:\/\//, '').replace(/\/.*$/, '');
      const twin = n.startsWith('www.') ? n.slice(4) : n ? 'www.' + n : '';
      $('dWWWText').textContent = twin
        ? `Подключить также ${twin} и перенаправлять его на ${n}`
        : 'Подключить также вариант с www и перенаправлять его на основной домен';
    };
  if (df)
    df.onsubmit = async (e) => {
      e.preventDefault();
      try {
        const name = $('dName')
          .value.trim()
          .toLowerCase()
          .replace(/^https?:\/\//, '')
          .replace(/\/.*$/, '');
        await projectApi({ Action: 'domain-add', ID: p.ID, Domain: name, Prefix: $('dPrefix').value.trim() || '/', Strip: $('dStrip').checked, WWW: $('dWWW').checked });
        toast('Домен добавлен. Создайте указанную DNS-запись; проверка выполняется автоматически');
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
        toast('Новая версия загружена, выполняется развёртывание');
      } catch (err) {
        fail(err);
      }
    };
}

/* Build log */
async function openLog(projectID, depID) {
  let timer,
    last = '';
  const load = async () => {
    try {
      const r = await projectApi({ Action: 'logs', ID: projectID, Deployment: depID });
      const pre = $('buildLog');
      if (!pre) return clearInterval(timer);
      const p = hs().Projects?.find((x) => x.ID === projectID);
      const d = p?.Deployments?.find((x) => x.ID === depID);
      const text = r.Log || (d?.Waiting ? `Сборка ожидает в очереди. ${d.Waiting}.` : 'Журнал пуст: сборка ещё не начата.');
      if (text !== last) {
        const atEnd = pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 20;
        pre.textContent = last = text;
        if (atEnd || !pre.dataset.seen) pre.scrollTop = pre.scrollHeight;
        pre.dataset.seen = 1;
      }
      const live = d && (d.State === 'building' || d.State === 'queued' || (d.ID === p.Production && p.Service && p.Service.Running < (p.Service.Items?.length || 0)));
      $('logState').innerHTML = `${d ? `<span class="state ${depClass[d.State]}">${depStates[d.State]}</span>` : ''}<span class="muted">${live ? 'Журнал обновляется в реальном времени' : 'Журнал завершён'}${r.Size ? `, ${(r.Size / 1024).toFixed(r.Size < 10240 ? 1 : 0)} КиБ` : ''}</span>`;
    } catch (e) {
      clearInterval(timer);
    }
  };
  modal(
    'Журнал сборки',
    `<p id="logState" class="logstate"></p><pre id="buildLog" class="log">Загрузка…</pre><div class="actions"><button class="ghost" id="logCopy">${icon('copy', 16)}Копировать</button><button class="ghost" id="logSave">${icon('download', 16)}Скачать полностью</button></div>`,
  );
  $('logCopy').onclick = () => navigator.clipboard.writeText($('buildLog').textContent).then(() => toast('Журнал скопирован'));
  $('logSave').onclick = async () => {
    try {
      const r = await projectApi({ Action: 'logs', ID: projectID, Deployment: depID, Full: true });
      const a = document.createElement('a');
      a.href = URL.createObjectURL(new Blob([r.Log || ''], { type: 'text/plain;charset=utf-8' }));
      a.download = `build-${depID.slice(0, 8).toLowerCase()}.log`;
      a.click();
      setTimeout(() => URL.revokeObjectURL(a.href), 1000);
    } catch (err) {
      fail(err);
    }
  };
  $('modal').addEventListener('close', () => clearInterval(timer), { once: true });
  await load();
  timer = setInterval(load, 1500);
}

/* New project wizard */
function newProject() {
  let step1 = { source: 'github' };
  sheet(
    'Новый проект',
    `<form id="np1" class="grid">
<div class="segmented" role="radiogroup" aria-label="Источник"><label><input type="radio" name="src" value="github" checked>${icon('git', 16)}GitHub</label><label><input type="radio" name="src" value="upload">${icon('upload', 16)}Архив</label><label><input type="radio" name="src" value="image">${icon('docker', 16)}Образ</label></div>
<div id="srcGitHub" class="grid">
<label>Репозиторий<input id="npRepo" placeholder="https://github.com/owner/repo или owner/repo" autocomplete="off" spellcheck="false"></label>
<label>Токен GitHub<input id="npToken" type="password" autocomplete="off" placeholder="Требуется для закрытых репозиториев и автоматического развёртывания"></label>
<p class="hint">Создайте fine-grained токен для данного репозитория с правами Contents: read, Webhooks: read and write, Commit statuses: read and write. Токен хранится на Main в зашифрованном виде. Для открытого репозитория без автоматического развёртывания токен не требуется.</p>
<div class="cols"><label>Ветка<input id="npBranch" placeholder="Основная ветка репозитория"></label><label>Папка проекта<input id="npRoot" placeholder="Корень, или например apps/web"></label></div>
</div>
<div id="srcImage" class="grid" hidden><label>Образ из реестра<input id="npImage" placeholder="Например: nginx:1.27 или ghcr.io/owner/app:latest" autocomplete="off" spellcheck="false"></label><p class="hint">Образ запускается без сборки на устройстве хостинга с Docker. Порт и переменные окружения задаются на следующем шаге.</p></div>
<div id="srcUpload" class="grid" hidden><label>Zip-архив проекта, до 32 МиБ<input id="npFile" type="file" accept=".zip,.html"></label><label>Папка проекта<input id="npRootU" placeholder="Корень архива"></label></div>
<div class="actions"><button class="primary">Продолжить</button></div></form>`,
    { type: 'hostnew' },
  );
  const f = $('np1');
  f.oninput = () => {
    const gh = f.src.value === 'github';
    $('srcGitHub').hidden = !gh;
    $('srcUpload').hidden = f.src.value !== 'upload';
    $('srcImage').hidden = f.src.value !== 'image';
  };
  $('npRepo').focus();
  f.onsubmit = async (e) => {
    e.preventDefault();
    const btn = f.querySelector('button.primary');
    btn.disabled = true;
    btn.textContent = 'Выполняется анализ проекта…';
    try {
      let det;
      if (f.src.value === 'image') {
        const image = $('npImage').value.trim();
        if (!image) throw Error('Укажите образ');
        step1 = { source: 'image', name: image.split('/').pop().split(':')[0] };
        det = { Framework: 'Образ', Kind: 'docker', Builder: 'image', Image: image, Port: 80, MiB: 128 };
      } else if (f.src.value === 'github') {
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
    `<p class="fit">${
      src.source === 'image'
        ? `Проект будет запущен из образа <b>${esc(det.Image)}</b>. Укажите порт, на котором образ принимает запросы.`
        : det.Framework && det.Framework !== 'Other'
          ? `Определена конфигурация <b>${esc(det.Framework)}</b>. Проверьте параметры и запустите развёртывание.`
          : 'Конфигурацию определить не удалось. Укажите команды сборки и запуска либо выберите сборку в контейнере.'
    }</p>
<form id="np2" class="grid">
<label>Имя проекта<input id="npName" required maxlength="32" pattern="[a-z0-9]([a-z0-9\\-]*[a-z0-9])?" value="${esc(slug(src.name))}"></label>
<p class="hint">Латиница в нижнем регистре, цифры и дефисы. Имя используется в адресе проекта.</p>
${settingsFields(v)}
<div class="actions"><button type="button" data-back>Назад</button><button class="primary">${icon('rocket', 16)}Развернуть</button></div></form>`,
    { type: 'hostnew' },
  );
  syncKind();
  const f = $('np2');
  f.oninput = (e) => (e.target.name === 'pkind' || e.target.id === 'sBuilder' || e.target.id === 'sScale') && syncKind();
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
      toast('Проект создан, выполняется первое развёртывание');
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
const unlimited = -1;
function quotaField(id, label, value, step = 1) {
  const free = value === unlimited;
  return `<label>${label}<span class="qfield"><input id="${id}" type="number" min="0" step="${step}" value="${free ? '' : value}" data-prev="${free ? '' : value}" ${free ? 'disabled placeholder="без лимита"' : ''}><span class="check"><input type="checkbox" data-unlimited="${id}" ${free ? 'checked' : ''} title="Без ограничений">∞</span></span></label>`;
}
function quotaForm(q) {
  return `<div class="cols">${quotaField('qServices', 'Проектов', q.Services ?? 2)}${quotaField('qReplicas', 'Копий всего', q.Replicas ?? 4)}${quotaField('qDomains', 'Доменов', q.Domains ?? 1)}</div>
<div class="cols">${quotaField('qMiB', 'Памяти всего, МиБ', q.MiB ?? 512)}${quotaField('qCPU', 'Гарантированных CPU', q.CPU ?? 0)}${quotaField('qBuild', 'Минут сборки в сутки', q.BuildMinutes ?? 60)}</div>
<p class="hint">Отметка ∞ снимает ограничение. Значение 0 запрещает соответствующий ресурс, например сборку проектов. Пользователю доступны сведения о собственных лимитах и их использовании.</p>`;
}
const quotaValue = (id) => (document.querySelector(`[data-unlimited="${id}"]`).checked ? unlimited : +$(id).value || 0);
const readQuota = () => ({
  Services: quotaValue('qServices'),
  Replicas: quotaValue('qReplicas'),
  Domains: quotaValue('qDomains'),
  MiB: quotaValue('qMiB'),
  CPU: quotaValue('qCPU'),
  BuildMinutes: quotaValue('qBuild'),
});
document.addEventListener('change', (e) => {
  const id = e.target.dataset?.unlimited;
  if (!id) return;
  const f = $(id);
  f.disabled = e.target.checked;
  if (f.disabled) [f.dataset.prev, f.value, f.placeholder] = [f.value, '', 'без лимита'];
  else [f.value, f.placeholder] = [f.dataset.prev || '0', ''];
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
        `<p class="hint" style="margin:0 0 10px">Ссылка отображается однократно. Передайте её пользователю: по ссылке он сможет зарегистрироваться и получить ключ для входа.</p><pre id="invLink" class="secret">${esc(link)}</pre><div class="row"><button data-copy="invLink">${icon('copy', 16)}Скопировать</button></div>`,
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
      if (!(await ask('Удалить пользователя ' + t.Name + '?', 'Проекты, развёртывания и домены пользователя будут удалены.', 'Удалить'))) return;
      await hostApi('admin', { Action: 'delete-tenant', ID: t.ID });
      return toast('Пользователь удалён');
    }
    if (!p) return;
    if (d.paction === 'delete') {
      if (!(await ask('Удалить проект ' + p.Name + '?', 'Развёртывания, домены и копии будут удалены, webhook в GitHub будет отключён.', 'Удалить проект'))) return;
      await projectApi({ Action: 'delete', ID: p.ID });
      closeLayer($('sheet'));
      return toast('Проект удалён');
    }
    if (d.paction) {
      b.disabled = true;
      await projectApi({ Action: d.paction, ID: p.ID });
      b.disabled = false;
      return toast({ deploy: 'Развёртывание запущено', stop: 'Проект остановлен', start: 'Проект запущен' }[d.paction]);
    }
    if (d.log) return openLog(p.ID, d.log);
    if (d.promote) {
      await projectApi({ Action: 'promote', ID: p.ID, Deployment: d.promote });
      return toast('Развёртывание назначено основной версией');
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
      return toast('Выполняется проверка DNS');
    }
    if (d.dforce) {
      await projectApi({ Action: 'domain-verify', ID: p.ID, Domain: d.dforce, Force: true });
      return toast('Домен подтверждён');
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
    toast(c.checked ? 'Устройство открыто для проектов пользователей' : 'Проекты пользователей будут перенесены на другие устройства');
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

document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-copytext]');
  if (!b) return;
  try {
    await navigator.clipboard.writeText(b.dataset.copytext);
    toast('Скопировано');
  } catch {
    toast('Не удалось скопировать текст. Выделите и скопируйте его вручную.');
  }
});
