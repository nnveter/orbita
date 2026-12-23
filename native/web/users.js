/* Users and their limits.
   The administrator manages invited users on the «Пользователи» tab; a user
   sees own limits and usage on the «Мой доступ» tab. Limits cover hosting,
   computation and storage; CPU, memory and disk form one pool shared by project copies
   and running tasks. */

const unlimited = -1;
const lim = (v, f = (x) => x) => (v === unlimited ? '∞' : f(v));
const accessNames = { hosting: 'Хостинг', compute: 'Вычисления', storage: 'Хранилище' };
// 'none' stands for a person who has roles but no resources of their own.
const accessOf = () => (role === 'tenant' ? (data.Account?.Quota?.Access || JSON.parse(sessionStorage.getItem('access') || '[]')).filter((x) => x !== 'none') : ['hosting', 'compute', 'storage']);
const can = (section) => accessOf().includes(section);

/* Limit form */
const presets = {
  site: { Access: ['hosting'], CPU: 1, MiB: 512, DiskMiB: 2048, Services: 2, Replicas: 4, Domains: 2, BuildMinutes: 60, Tasks: 0, CPUHours: 0, StorageMiB: 0, Programs: false, GPU: false },
  storage: { Access: ['storage'], CPU: 0, MiB: 0, DiskMiB: 0, Services: 0, Replicas: 0, Domains: 0, BuildMinutes: 0, Tasks: 0, CPUHours: 0, StorageMiB: 102400, Programs: false, GPU: false },
  compute: { Access: ['compute', 'storage'], CPU: 8, MiB: 16384, DiskMiB: 20480, Services: 0, Replicas: 0, Domains: 0, BuildMinutes: 0, Tasks: 20, CPUHours: 48, StorageMiB: 102400, Programs: true, GPU: false },
  both: { Access: ['hosting', 'compute', 'storage'], CPU: 8, MiB: 16384, DiskMiB: 20480, Services: 3, Replicas: 6, Domains: 3, BuildMinutes: 120, Tasks: 20, CPUHours: 48, StorageMiB: 102400, Programs: true, GPU: false },
  free: { Access: ['hosting', 'compute', 'storage'], CPU: -1, MiB: -1, DiskMiB: -1, Services: -1, Replicas: -1, Domains: -1, BuildMinutes: -1, Tasks: -1, CPUHours: -1, StorageMiB: -1, Programs: true, GPU: true },
};
// quotaField is a number with its unit and a toggle that lifts the limit;
// used, when known, shows the current consumption under the field.
function quotaField(id, label, value, opts = {}) {
  const { step = 1, scale = 1, unit = '', used } = opts;
  const free = value === unlimited;
  const shown = free ? '' : Math.round((value / scale) * 100) / 100;
  return `<div class="qf"><label for="${id}">${label}</label><span class="qfield">
<input id="${id}" type="number" min="0" step="${step}" data-scale="${scale}" value="${shown}" data-prev="${shown}" ${free ? 'disabled placeholder="∞"' : ''}>${unit ? `<span class="unit">${unit}</span>` : ''}
<label class="unl" title="Без ограничения"><input type="checkbox" data-unlimited="${id}" ${free ? 'checked' : ''} aria-label="${label}: без ограничения">∞</label></span>${used !== undefined ? `<small class="muted">сейчас ${used}</small>` : ''}</div>`;
}
function quotaForm(q, u) {
  q = { ...presets.site, ...q };
  const now = (v, f = (x) => nf(x, 0)) => (u ? f(v || 0) : undefined);
  const acc = (v, ic, t, d) =>
    `<label class="accessCard"><input type="checkbox" name="access" value="${v}" ${q.Access?.includes(v) ? 'checked' : ''}><span class="ic">${icon(ic, 18)}</span><span><b>${t}</b><small>${d}</small></span></label>`;
  return `<div class="quotaForm">
<div class="presetBar" role="group" aria-label="Шаблон лимитов"><span>Шаблон</span><button type="button" data-preset="site">Сайты</button><button type="button" data-preset="compute">Вычисления</button><button type="button" data-preset="storage">Только файлы</button><button type="button" data-preset="both">Все разделы</button><button type="button" data-preset="free">Без ограничений</button></div>
<div class="cols">${acc('hosting', 'globe', 'Хостинг', 'Сайты, API и приложения')}${acc('compute', 'tasks', 'Вычисления', 'Запуск задач')}${acc('storage', 'storage', 'Хранилище', 'Файлы, диск и S3')}</div>
<section class="qgroup" data-for="hosting compute"><h4>Процессор, память и диск</h4><div class="qgrid">${quotaField('qCPU', 'Процессор', q.CPU, { unit: 'CPU', used: now(u?.PoolCPU) })}${quotaField('qMiB', 'Память', q.MiB, { step: 0.25, scale: 1024, unit: 'ГиБ', used: now(u?.PoolMiB, mib) })}${quotaField('qDisk', 'Диск', q.DiskMiB, { step: 0.5, scale: 1024, unit: 'ГиБ', used: now(u?.PoolDiskMiB, gib) })}</div>
<p class="hint">Общий для копий проектов и выполняющихся задач.</p></section>
<section class="qgroup" data-for="hosting"><h4>Хостинг</h4><div class="qgrid">${quotaField('qServices', 'Проекты', q.Services, { used: now(u?.Services) })}${quotaField('qReplicas', 'Копии', q.Replicas, { used: now(u?.Replicas) })}${quotaField('qDomains', 'Домены', q.Domains, { used: now(u?.Domains) })}${quotaField('qBuild', 'Сборка в сутки', q.BuildMinutes, { unit: 'мин', used: now(u?.BuildMinutes) })}</div></section>
<section class="qgroup" data-for="compute"><h4>Вычисления</h4><div class="qgrid">${quotaField('qTasks', 'Задачи', q.Tasks, { used: now(u?.Tasks) })}${quotaField('qHours', 'Процессорное время', q.CPUHours, { unit: 'ч/сут', used: now(u?.ComputeHours, (x) => nf(x)) })}</div>
<div class="qswitches"><label class="check"><input type="checkbox" id="qPrograms" ${q.Programs ? 'checked' : ''}>Собственные программы и WebAssembly</label><label class="check"><input type="checkbox" id="qGPU" ${q.GPU ? 'checked' : ''}>Видеокарта</label></div></section>
<section class="qgroup" data-for="storage"><h4>Хранилище</h4><div class="qgrid">${quotaField('qStore', 'Место для файлов', q.StorageMiB || 102400, { scale: 1024, unit: 'ГиБ', used: now(u?.StorageMiB, gib) })}</div><p class="hint">Считается размер файлов без резервных копий. Прежние версии и корзина тоже занимают место.</p></section>
<p class="hint">∞ — без ограничения, 0 — запрещено. Задачи пользователей выполняются только на устройствах, открытых для них.</p>
</div>`;
}
function syncQuotaForm() {
  const on = [...document.querySelectorAll('input[name=access]:checked')].map((x) => x.value);
  document.querySelectorAll('.qgroup[data-for]').forEach((g) => (g.hidden = !g.dataset.for.split(' ').some((x) => on.includes(x))));
  // The preset matching the form is marked.
  const cur = JSON.stringify(readQuotaLoose());
  document.querySelectorAll('[data-preset]').forEach((b) => b.setAttribute('aria-pressed', JSON.stringify(presetLoose(presets[b.dataset.preset])) === cur));
}
function fillQuota(q) {
  document.querySelectorAll('input[name=access]').forEach((x) => (x.checked = q.Access.includes(x.value)));
  const set = (id, v) => {
    const f = $(id),
      u = document.querySelector(`[data-unlimited="${id}"]`);
    u.checked = v === unlimited;
    f.disabled = u.checked;
    f.placeholder = u.checked ? '∞' : '';
    f.value = u.checked ? '' : Math.round((v / +f.dataset.scale) * 100) / 100;
  };
  set('qCPU', q.CPU), set('qMiB', q.MiB), set('qDisk', q.DiskMiB), set('qServices', q.Services), set('qReplicas', q.Replicas);
  set('qDomains', q.Domains), set('qBuild', q.BuildMinutes), set('qTasks', q.Tasks), set('qHours', q.CPUHours), set('qStore', q.StorageMiB);
  $('qPrograms').checked = q.Programs;
  $('qGPU').checked = q.GPU;
  syncQuotaForm();
}
const quotaValue = (id) => {
  if (document.querySelector(`[data-unlimited="${id}"]`).checked) return unlimited;
  const f = $(id);
  return Math.round((+f.value || 0) * +f.dataset.scale);
};
// readQuotaLoose and presetLoose compare the form with a preset.
const quotaKeys = ['CPU', 'MiB', 'DiskMiB', 'Services', 'Replicas', 'Domains', 'BuildMinutes', 'Tasks', 'CPUHours', 'StorageMiB'];
const presetLoose = (p) => ({ a: [...p.Access].sort(), ...Object.fromEntries(quotaKeys.map((k) => [k, p[k]])), Programs: p.Programs, GPU: p.GPU });
function readQuotaLoose() {
  try {
    return presetLoose(readQuota());
  } catch {
    return {};
  }
}
// quotaStaff: the person being edited has roles, so own sections are optional.
let quotaStaff = false;
function readQuota() {
  const access = [...document.querySelectorAll('input[name=access]:checked')].map((x) => x.value);
  const staff = pickedRoles().length || quotaStaff;
  if (!access.length && !staff) throw Error('Отметьте хотя бы один раздел или выберите роль');
  return {
    Access: access.length ? access : ['none'],
    CPU: quotaValue('qCPU'),
    MiB: quotaValue('qMiB'),
    DiskMiB: quotaValue('qDisk'),
    Services: quotaValue('qServices'),
    Replicas: quotaValue('qReplicas'),
    Domains: quotaValue('qDomains'),
    BuildMinutes: quotaValue('qBuild'),
    Tasks: quotaValue('qTasks'),
    CPUHours: quotaValue('qHours'),
    StorageMiB: access.includes('storage') ? quotaValue('qStore') : 0,
    Programs: $('qPrograms').checked,
    GPU: $('qGPU').checked,
  };
}
document.addEventListener('change', (e) => {
  if (e.target.name === 'access') return syncQuotaForm();
  const id = e.target.dataset?.unlimited;
  if (!id) return;
  const f = $(id);
  f.disabled = e.target.checked;
  if (f.disabled) [f.dataset.prev, f.value, f.placeholder] = [f.value, '', '∞'];
  else [f.value, f.placeholder] = [f.dataset.prev || '0', ''];
  syncQuotaForm();
});
document.addEventListener('input', (e) => {
  if (e.target.closest?.('.quotaForm')) syncQuotaForm();
});

/* Usage meters */
function meter(label, used, limit, fmt = (x) => nf(x, 0)) {
  const free = limit === unlimited;
  const pct = free || !limit ? 0 : Math.min(100, (100 * used) / limit);
  const cls = !free && limit && used >= limit ? 'full' : pct > 80 ? 'high' : '';
  return `<div class="qmeter ${cls}"><div class="line"><span>${label}</span><b>${fmt(used)} <span class="muted">из ${free ? '∞' : limit === 0 ? 'запрещено' : fmt(limit)}</span></b></div><span class="bar"><i style="width:${free ? 0 : pct}%"></i></span></div>`;
}
function usageMeters(q, u) {
  u = u || {};
  const groups = [];
  if (q.Access?.includes('hosting') || q.Access?.includes('compute'))
    groups.push([
      'Процессор, память и диск',
      [
        meter('CPU', u.PoolCPU || 0, q.CPU),
        meter('Память', u.PoolMiB || 0, q.MiB, mib),
        meter('Диск', u.PoolDiskMiB || 0, q.DiskMiB, gib),
      ],
      u.TaskCPU || u.TaskMiB ? `Задачами занято ${u.TaskCPU} CPU и ${mib(u.TaskMiB)}, проекты резервируют ${u.CPU || 0} CPU и ${mib(u.MiB || 0)}.` : '',
    ]);
  if (q.Access?.includes('hosting'))
    groups.push([
      'Хостинг',
      [meter('Проекты', u.Services || 0, q.Services), meter('Копии', u.Replicas || 0, q.Replicas), meter('Домены', u.Domains || 0, q.Domains), meter('Сборка, мин за 24 ч', u.BuildMinutes || 0, q.BuildMinutes)],
    ]);
  if (q.Access?.includes('compute'))
    groups.push([
      'Вычисления',
      [meter('Задачи', u.Tasks || 0, q.Tasks), meter('CPU-часы за 24 ч', u.ComputeHours || 0, q.CPUHours, (x) => nf(x))],
      `Собственные программы ${q.Programs ? 'разрешены' : 'не разрешены'}, видеокарта ${q.GPU ? 'разрешена' : 'не разрешена'}.${u.Running ? ` Выполняется частей задач: ${u.Running}.` : ''}`,
    ]);
  if (q.Access?.includes('storage')) groups.push(['Хранилище', [meter('Файлы', u.StorageMiB || 0, q.StorageMiB ?? 0, gib)]]);
  return groups.map(([t, ms, note]) => `<div class="qblock"><h4>${t}</h4><div class="qmeters">${ms.join('')}</div>${note ? `<p class="hint">${note}</p>` : ''}</div>`).join('');
}
const accessChips = (q) => ['hosting', 'compute', 'storage'].filter((a) => (q.Access || []).includes(a)).map((a) => `<span class="chipTag">${accessNames[a]}</span>`).join('');

/* Administrator: users tab */
function usersLede() {
  const ts = data.Hosting?.Tenants || [],
    inv = (data.Hosting?.Invites || []).filter((i) => i.Expires * 1000 > Date.now() && i.Uses < i.MaxUses);
  if (!ts.length) return 'Приглашённым пользователям предоставляются хостинг, вычисления и хранилище в пределах лимитов.';
  const paused = ts.filter((t) => t.Suspended).length;
  const shared = data.Nodes.filter((n) => n.Shared).length;
  return `${count(ts.length, 'пользователь', 'пользователя', 'пользователей')}${paused ? `, приостановлено ${paused}` : ''}; действующих приглашений ${inv.length}. Для пользователей открыто ${count(shared, 'устройство', 'устройства', 'устройств')}.`;
}
function renderUsers() {
  const tab = location.hash === '#users/roles' ? 'roles' : 'people';
  const tabs = `<nav class="userTabs" aria-label="Пользователи и роли">${[['people', 'Учётные записи', '#users'], ['roles', 'Роли', '#users/roles']].map(([k, t, href]) => `<a class="tabLink" href="${href}" ${k === tab ? 'aria-current="page"' : ''}>${t}</a>`).join('')}</nav>`;
  $('navUsers').textContent = (data.Hosting?.Tenants || []).length || '';
  if (tab === 'roles') return put($('usersBody'), tabs + rolesTab());
  const ts = data.Hosting?.Tenants || [],
    inv = data.Hosting?.Invites || [];
  const shared = data.Nodes.filter((n) => n.Shared);
  const users = ts.length
    ? `<div class="users">${ts
        .map(
          (t) => `<article class="user${t.Suspended ? ' off' : ''}">
<header><div class="who"><b><i class="dot ${t.Suspended ? 'paused' : 'idle'}"></i>${esc(t.Name)}</b><small>${t.Suspended ? 'Приостановлен' : 'Активен'}, зарегистрирован ${new Date(t.Created * 1000).toLocaleDateString('ru-RU')}${t.TwoFactor ? ', <span class="okText">вход с кодом</span>' : (t.Roles || []).length ? ', <span class="warnText">вход без кода</span>' : ''}</small></div><div class="chipsRow">${roleChips(t.Roles)}${accessChips(t.Quota)}</div>
<div class="ops">${userOps(t)}</div></header>
${usageMeters(t.Quota, t.Usage)}
</article>`,
        )
        .join('')}</div>`
    : `<div class="start"><h2>Как пригласить пользователя</h2><ol>
<li><span class="n">1</span><div><b>Предоставьте доступ к устройствам</b><span>Задачи и проекты пользователей выполняются только на устройствах, в настройках которых включён доступ пользователей.</span></div><button data-go="nodes">Устройства</button></li>
<li><span class="n">2</span><div><b>Создайте приглашение</b><span>Выберите разделы и лимиты; пользователь зарегистрируется по ссылке и получит собственный ключ.</span></div><button class="primary" data-invite>Пригласить</button></li></ol></div>`;
  const invites = inv.length
    ? `<div class="hostlist">${inv
        .map(
          (i) => `<div class="hostrow">
  <div class="who"><b><span>${esc(i.Note || 'Без описания')}</span></b><small>использовано ${i.Uses} из ${i.MaxUses}, ${i.Expires * 1000 < Date.now() ? 'истекло' : 'действует до ' + new Date(i.Expires * 1000).toLocaleDateString('ru-RU')}</small></div>
  <div class="chipsRow">${roleChips(i.Roles)}${accessChips(i.Quota)}<span class="muted">${[i.Quota.Access.some((x) => x === 'hosting' || x === 'compute') ? `${lim(i.Quota.CPU)} CPU, ${lim(i.Quota.MiB, mib)}` : '', i.Quota.Access.includes('storage') ? `файлы ${lim(i.Quota.StorageMiB, gib)}` : ''].filter(Boolean).join(', ')}</span></div>
  <div class="ops"><button class="ghost danger" data-invite-revoke="${i.ID}">Отозвать</button></div>
</div>`,
        )
        .join('')}</div>`
    : '<p class="quiet">Действующих приглашений нет.</p>';
  put(
    $('usersBody'),
    `${tabs}${may('devices.view') && ts.some((t) => t.Quota.Access?.some((x) => x === 'hosting' || x === 'compute')) && !shared.length ? '<p class="fit wait">Ни одно устройство не открыто для пользователей: их задачи и проекты не будут запущены. Доступ включается в настройках устройства.</p>' : ''}
<div class="block">${ts.length ? `<div class="head"><h2>Пользователи</h2><button class="primary" data-invite>${icon('plus', 16)}Пригласить</button></div>` : ''}${users}</div>
<div class="block"><div class="head"><h2>Приглашения</h2></div>${invites}</div>`,
  );
}
// userOps offers only what the viewer may do with a person of that rank.
function userOps(t) {
  if (!belowMe(rankOf(t))) return `<span class="muted">${t.ID === me().ID ? 'это вы' : 'роль не ниже собственной'}</span>`;
  return `${may('roles.manage') ? `<button data-user-roles="${t.ID}">${icon('key', 16)}Роли</button>` : ''}${
    may('users.manage')
      ? `<button data-tenant-edit="${t.ID}">${icon('settings', 16)}Лимиты</button><button class="ghost" data-tenant-toggle="${t.ID}">${t.Suspended ? 'Возобновить' : 'Приостановить'}</button><button class="ghost danger" data-tenant-delete="${t.ID}" aria-label="Удалить ${esc(t.Name)}">${icon('trash', 16)}</button>`
      : ''
  }`;
}

/* User: own limits */
function accountLede() {
  const a = data.Account;
  if (!a) return 'Загрузка…';
  if (a.Suspended) return '<b class="badText">Учётная запись приостановлена администратором.</b> Проекты остановлены, новые задачи не запускаются.';
  const own = accessOf().map((x) => accessNames[x].toLowerCase());
  return `${esc(a.Name)}${own.length ? `: доступ — ${own.join(', ')}` : ': своих ресурсов нет, доступ определяют роли'}.`;
}
function renderAccount() {
  const a = data.Account;
  if (!a) return;
  const nodes = data.Nodes.filter((n) => n.Shared);
  put(
    $('accountBody'),
    `${myRoles()}${accessOf().length ? `<article class="user solo">${usageMeters(a.Quota, a.Usage)}</article>` : ''}
${
  a.Quota.Access?.includes('compute')
    ? `<div class="block"><div class="head"><h2>Доступные устройства</h2></div>${
        nodes.length
          ? `<div class="hostlist">${nodes
              .map(
                (n) =>
                  `<div class="hostrow"><div class="who"><b><i class="dot ${nodeState(n)}"></i><span>${esc(n.Name)}</span></b><small>${esc(osName(n.OS))}${n.Code ? ', собственный код разрешён' : ''}${n.GPU ? ', ' + esc(n.GPU) : ''}</small></div><div class="muted">свободно ${n.Paused ? 0 : n.Free.CPU} из ${n.Total.CPU} CPU, ${mib(n.Paused ? 0 : n.Free.MiB)} из ${mib(n.Total.MiB)}</div></div>`,
              )
              .join('')}</div>`
          : '<p class="quiet">В настоящее время для пользователей не открыто ни одно устройство. Задачи будут ожидать в очереди.</p>'
      }</div>`
    : ''
}
<p class="legend" ${accessOf().length ? '' : 'hidden'}>Лимиты устанавливает администратор кластера. При исчерпании лимита новые задачи ожидают в очереди, а создание проектов отклоняется с указанием причины.</p>`,
  );
}

/* Dialogs */
function invite() {
  modal(
    'Пригласить пользователя',
    `<form id="invForm" class="grid"><label>Описание<input id="invNote" maxlength="200" placeholder="Например: лаборатория анализа данных"></label>${may('roles.manage') ? `<section class="qgroup"><h4>Роли</h4>${allRoles().length ? `<div class="rolePicks">${rolePicker()}</div><p class="hint">Права в кластере. Если пользователь выполняет только функции управления, разделы ниже не требуются: собственные ресурсы не выделяются.</p>` : '<p class="hint">Для приглашения администратора предварительно создайте роль на вкладке «Роли».</p>'}</section>` : ''}${quotaForm({})}
<div class="cols"><label>Действует, дней<input id="invDays" type="number" min="1" max="365" value="7"></label><label>Регистраций по ссылке<input id="invUses" type="number" min="1" max="1000" value="1"></label></div>
<div class="actions"><button class="primary">Создать ссылку</button></div></form>`,
  );
  quotaStaff = false;
  syncQuotaForm();
  $('invForm').onsubmit = async (e) => {
    e.preventDefault();
    try {
      const Roles = pickedRoles();
      if (allRoles().some((x) => Roles.includes(x.ID) && x.Perms?.includes('administrator')) && +$('invUses').value > 1) throw Error('Ссылка с полным доступом должна быть на одну регистрацию');
      const r = await hostApi('admin', { Action: 'invite', Roles, Note: $('invNote').value.trim(), ...readQuota(), Days: +$('invDays').value, MaxUses: +$('invUses').value });
      const link = location.origin + '/#join=' + r.Code;
      modal(
        'Ссылка-приглашение',
        `<p class="hint" style="margin:0 0 10px">Ссылка отображается однократно. Передайте её пользователю: по ссылке он зарегистрируется и получит ключ для входа.</p><pre id="invLink" class="secret">${esc(link)}</pre><div class="row"><button data-copy="invLink">${icon('copy', 16)}Скопировать</button></div>`,
      );
    } catch (err) {
      fail(err);
    }
  };
}
function editTenant(id) {
  const t = data.Hosting?.Tenants?.find((x) => x.ID === id);
  if (!t) return;
  modal(
    'Пользователь ' + t.Name,
    `<form id="tenForm" class="grid"><label>Имя<input id="tenName" value="${esc(t.Name)}" minlength="2" maxlength="64"></label>${quotaForm(t.Quota, t.Usage)}<div class="actions">${t.TwoFactor ? `<button type="button" class="ghost danger" data-tenant-2fa="${id}" title="Если потеряны телефон и резервные коды">Отключить вход с кодом</button><span class="grow"></span>` : ''}<button class="primary">Сохранить</button></div></form>`,
  );
  quotaStaff = !!(t.Roles || []).length;
  syncQuotaForm();
  $('tenForm').onsubmit = async (e) => {
    e.preventDefault();
    try {
      await hostApi('admin', { Action: 'tenant', ID: id, Name: $('tenName').value.trim(), ...readQuota(), Suspended: t.Suspended });
      closeLayer($('modal'));
      toast('Лимиты сохранены');
    } catch (err) {
      fail(err);
    }
  };
}

document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-preset],[data-invite],[data-invite-revoke],[data-tenant-edit],[data-tenant-toggle],[data-tenant-delete],[data-tenant-2fa],[data-go]');
  if (!b) return;
  const d = b.dataset;
  try {
    if (d.preset) return fillQuota(presets[d.preset]);
    if (d.go) return go(d.go);
    if (d.invite !== undefined) return invite();
    if (d.tenantEdit) return editTenant(d.tenantEdit);
    if (b.matches('[data-tenant-2fa]')) {
      const id = b.getAttribute('data-tenant-2fa');
      const x = data.Hosting?.Tenants?.find((y) => y.ID === id);
      if (!(await ask(`Отключить вход с кодом у «${x?.Name}»?`, 'Убедитесь в подлинности запроса. Для входа будет достаточно ключа, открытые сеансы завершатся.', 'Отключить'))) return;
      await hostApi('admin', { Action: 'tenant-2fa-off', ID: id });
      closeLayer($('modal'));
      return toast('Вход с кодом отключён. Допускается повторная настройка');
    }
    if (d.inviteRevoke) {
      if (!(await ask('Отозвать приглашение?', 'Регистрация по этой ссылке станет недоступна. Созданные учётные записи сохраняются.', 'Отозвать'))) return;
      await hostApi('admin', { Action: 'revoke-invite', ID: d.inviteRevoke });
      return toast('Приглашение отозвано');
    }
    const t = data.Hosting?.Tenants?.find((x) => x.ID === (d.tenantToggle || d.tenantDelete));
    if (!t) return;
    if (d.tenantToggle) {
      await hostApi('admin', { Action: 'tenant', ID: t.ID, ...t.Quota, Suspended: !t.Suspended });
      return toast(t.Suspended ? 'Пользователь возобновлён' : 'Пользователь приостановлен: проекты остановлены, новые задачи не запускаются');
    }
    if (d.tenantDelete) {
      if (!(await ask('Удалить пользователя ' + t.Name + '?', 'Проекты, развёртывания, домены и задачи пользователя будут удалены вместе с результатами.', 'Удалить'))) return;
      await hostApi('admin', { Action: 'delete-tenant', ID: t.ID });
      return toast('Пользователь удалён');
    }
  } catch (err) {
    fail(err);
  }
});
