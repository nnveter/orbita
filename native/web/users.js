/* Users and their limits.
   The administrator manages invited users on the «Пользователи» tab; a user
   sees own limits and usage on the «Лимиты» tab. Limits cover hosting and
   computation; CPU, memory and disk form one pool shared by project copies
   and running tasks. */

const unlimited = -1;
const lim = (v, f = (x) => x) => (v === unlimited ? '∞' : f(v));
const accessNames = { hosting: 'Хостинг', compute: 'Вычисления' };
const accessOf = () => (role === 'tenant' ? data.Account?.Quota?.Access || JSON.parse(sessionStorage.getItem('access') || '[]') : ['hosting', 'compute']);
const can = (section) => accessOf().includes(section);

/* Limit form */
const presets = {
  site: { Access: ['hosting'], CPU: 1, MiB: 512, DiskMiB: 2048, Services: 2, Replicas: 4, Domains: 2, BuildMinutes: 60, Tasks: 0, CPUHours: 0, StorageMiB: 0, Programs: false, GPU: false },
  compute: { Access: ['compute'], CPU: 8, MiB: 16384, DiskMiB: 20480, Services: 0, Replicas: 0, Domains: 0, BuildMinutes: 0, Tasks: 20, CPUHours: 48, StorageMiB: 102400, Programs: true, GPU: false },
  both: { Access: ['hosting', 'compute'], CPU: 8, MiB: 16384, DiskMiB: 20480, Services: 3, Replicas: 6, Domains: 3, BuildMinutes: 120, Tasks: 20, CPUHours: 48, StorageMiB: 102400, Programs: true, GPU: false },
  free: { Access: ['hosting', 'compute'], CPU: -1, MiB: -1, DiskMiB: -1, Services: -1, Replicas: -1, Domains: -1, BuildMinutes: -1, Tasks: -1, CPUHours: -1, StorageMiB: -1, Programs: true, GPU: true },
};
function quotaField(id, label, value, step = 1, scale = 1) {
  const free = value === unlimited;
  const shown = free ? '' : Math.round((value / scale) * 100) / 100;
  return `<label>${label}<span class="qfield"><input id="${id}" type="number" min="0" step="${step}" data-scale="${scale}" value="${shown}" data-prev="${shown}" ${free ? 'disabled placeholder="без лимита"' : ''}><span class="check"><input type="checkbox" data-unlimited="${id}" ${free ? 'checked' : ''} title="Без ограничений">∞</span></span></label>`;
}
function quotaForm(q) {
  q = { ...presets.site, ...q };
  const acc = (v, t, d) =>
    `<label class="accessCard"><input type="checkbox" name="access" value="${v}" ${q.Access?.includes(v) ? 'checked' : ''}><span><b>${t}</b><small>${d}</small></span></label>`;
  return `<div class="presets"><span class="muted">Шаблон:</span><button type="button" class="ghost" data-preset="site">Сайты</button><button type="button" class="ghost" data-preset="compute">Вычисления</button><button type="button" class="ghost" data-preset="both">Сайты и вычисления</button><button type="button" class="ghost" data-preset="free">Без ограничений</button></div>
<fieldset class="qgroup"><legend>Доступ</legend><div class="cols">${acc('hosting', 'Хостинг', 'Сайты, API и приложения из GitHub, архивов и образов')}${acc('compute', 'Распределённые вычисления', 'Задачи на устройствах кластера, в том числе распределённые')}</div></fieldset>
<fieldset class="qgroup"><legend>Общий пул ресурсов</legend><div class="cols">${quotaField('qCPU', 'CPU', q.CPU)}${quotaField('qMiB', 'Память, ГиБ', q.MiB, 0.25, 1024)}${quotaField('qDisk', 'Диск, ГиБ', q.DiskMiB, 0.5, 1024)}</div>
<p class="hint">Пул делят гарантированные ресурсы копий проектов и выполняющиеся задачи. Задачи, не помещающиеся в остаток пула, ожидают в очереди.</p></fieldset>
<fieldset class="qgroup" data-for="hosting"><legend>Хостинг</legend><div class="cols">${quotaField('qServices', 'Проектов', q.Services)}${quotaField('qReplicas', 'Копий всего', q.Replicas)}</div><div class="cols">${quotaField('qDomains', 'Доменов', q.Domains)}${quotaField('qBuild', 'Минут сборки в сутки', q.BuildMinutes)}</div></fieldset>
<fieldset class="qgroup" data-for="compute"><legend>Вычисления</legend><div class="cols">${quotaField('qTasks', 'Задач в очереди', q.Tasks)}${quotaField('qHours', 'CPU-часов за 24 часа', q.CPUHours)}${quotaField('qStore', 'Хранилище, ГиБ', q.StorageMiB ?? 0, 1, 1024)}</div>
<label class="check"><input type="checkbox" id="qPrograms" ${q.Programs ? 'checked' : ''}>Собственные программы: загружаемый код и модули WebAssembly</label>
<label class="check"><input type="checkbox" id="qGPU" ${q.GPU ? 'checked' : ''}>Видеокарта</label>
<p class="hint">Без собственных программ доступны проверочный расчёт и программы, установленные владельцами устройств. Задачи пользователей выполняются только на устройствах с отметкой «Для пользователей».</p></fieldset>
<p class="hint">Отметка ∞ снимает ограничение, значение 0 запрещает ресурс. Пользователю доступны сведения о собственных лимитах и их использовании.</p>`;
}
function syncQuotaForm() {
  const on = [...document.querySelectorAll('input[name=access]:checked')].map((x) => x.value);
  document.querySelectorAll('.qgroup[data-for]').forEach((g) => (g.hidden = !on.includes(g.dataset.for)));
}
function fillQuota(q) {
  document.querySelectorAll('input[name=access]').forEach((x) => (x.checked = q.Access.includes(x.value)));
  const set = (id, v) => {
    const f = $(id),
      u = document.querySelector(`[data-unlimited="${id}"]`);
    u.checked = v === unlimited;
    f.disabled = u.checked;
    f.placeholder = u.checked ? 'без лимита' : '';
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
function readQuota() {
  const access = [...document.querySelectorAll('input[name=access]:checked')].map((x) => x.value);
  if (!access.length) throw Error('Отметьте хотя бы один раздел: хостинг или вычисления');
  return {
    Access: access,
    CPU: quotaValue('qCPU'),
    MiB: quotaValue('qMiB'),
    DiskMiB: quotaValue('qDisk'),
    Services: quotaValue('qServices'),
    Replicas: quotaValue('qReplicas'),
    Domains: quotaValue('qDomains'),
    BuildMinutes: quotaValue('qBuild'),
    Tasks: quotaValue('qTasks'),
    CPUHours: quotaValue('qHours'),
    StorageMiB: quotaValue('qStore'),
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
  if (f.disabled) [f.dataset.prev, f.value, f.placeholder] = [f.value, '', 'без лимита'];
  else [f.value, f.placeholder] = [f.dataset.prev || '0', ''];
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
  const groups = [
    [
      'Общий пул',
      [
        meter('CPU', u.PoolCPU || 0, q.CPU),
        meter('Память', u.PoolMiB || 0, q.MiB, mib),
        meter('Диск', u.PoolDiskMiB || 0, q.DiskMiB, gib),
      ],
      u.TaskCPU || u.TaskMiB ? `Задачи сейчас занимают ${u.TaskCPU} CPU и ${mib(u.TaskMiB)}, проекты резервируют ${u.CPU || 0} CPU и ${mib(u.MiB || 0)}.` : '',
    ],
  ];
  if (q.Access?.includes('hosting'))
    groups.push([
      'Хостинг',
      [meter('Проекты', u.Services || 0, q.Services), meter('Копии', u.Replicas || 0, q.Replicas), meter('Домены', u.Domains || 0, q.Domains), meter('Сборка, мин за 24 ч', u.BuildMinutes || 0, q.BuildMinutes)],
    ]);
  if (q.Access?.includes('compute'))
    groups.push([
      'Вычисления',
      [meter('Задачи', u.Tasks || 0, q.Tasks), meter('CPU-часы за 24 ч', u.ComputeHours || 0, q.CPUHours, (x) => nf(x)), meter('Хранилище', u.StorageMiB || 0, q.StorageMiB ?? 0, gib)],
      `Собственные программы ${q.Programs ? 'разрешены' : 'не разрешены'}, видеокарта ${q.GPU ? 'разрешена' : 'не разрешена'}.${u.Running ? ` Выполняется частей задач: ${u.Running}.` : ''}`,
    ]);
  return groups.map(([t, ms, note]) => `<div class="qblock"><h4>${t}</h4><div class="qmeters">${ms.join('')}</div>${note ? `<p class="hint">${note}</p>` : ''}</div>`).join('');
}
const accessChips = (q) => ['hosting', 'compute'].filter((a) => (q.Access || []).includes(a)).map((a) => `<span class="chipTag">${accessNames[a]}</span>`).join('');

/* Administrator: users tab */
function usersLede() {
  const ts = data.Hosting?.Tenants || [],
    inv = (data.Hosting?.Invites || []).filter((i) => i.Expires * 1000 > Date.now() && i.Uses < i.MaxUses);
  if (!ts.length) return 'Приглашённые пользователи получают доступ к хостингу и (или) вычислениям в пределах лимитов. Создайте приглашение и передайте ссылку пользователю.';
  const paused = ts.filter((t) => t.Suspended).length;
  const shared = data.Nodes.filter((n) => n.Shared).length;
  return `${count(ts.length, 'пользователь', 'пользователя', 'пользователей')}${paused ? `, приостановлено ${paused}` : ''}; действующих приглашений ${inv.length}. Для пользователей открыто ${count(shared, 'устройство', 'устройства', 'устройств')}.`;
}
function renderUsers() {
  const ts = data.Hosting?.Tenants || [],
    inv = data.Hosting?.Invites || [];
  const shared = data.Nodes.filter((n) => n.Shared);
  const users = ts.length
    ? `<div class="users">${ts
        .map(
          (t) => `<article class="user${t.Suspended ? ' off' : ''}">
<header><div class="who"><b><i class="dot ${t.Suspended ? 'paused' : 'idle'}"></i>${esc(t.Name)}</b><small>${t.Suspended ? 'Приостановлен' : 'Активен'}, зарегистрирован ${new Date(t.Created * 1000).toLocaleDateString('ru-RU')}</small></div><div class="chipsRow">${accessChips(t.Quota)}</div>
<div class="ops"><button data-tenant-edit="${t.ID}">${icon('settings', 16)}Лимиты</button><button class="ghost" data-tenant-toggle="${t.ID}">${t.Suspended ? 'Возобновить' : 'Приостановить'}</button><button class="ghost danger" data-tenant-delete="${t.ID}" aria-label="Удалить ${esc(t.Name)}">${icon('trash', 16)}</button></div></header>
${usageMeters(t.Quota, t.Usage)}
</article>`,
        )
        .join('')}</div>`
    : `<div class="start"><h2>Пользователи отсутствуют</h2><ol>
<li><span class="n">1</span><div><b>Откройте устройства для пользователей</b><span>Задачи и проекты пользователей выполняются только на устройствах с отметкой «Для пользователей» на вкладке «Устройства».</span></div><button data-go="nodes">Устройства</button></li>
<li><span class="n">2</span><div><b>Создайте приглашение</b><span>Выберите разделы и лимиты; пользователь зарегистрируется по ссылке и получит собственный ключ.</span></div><button class="primary" data-invite>Пригласить</button></li></ol></div>`;
  const invites = inv.length
    ? `<div class="hostlist">${inv
        .map(
          (i) => `<div class="hostrow">
  <div class="who"><b><span>${esc(i.Note || 'Без описания')}</span></b><small>использовано ${i.Uses} из ${i.MaxUses}, ${i.Expires * 1000 < Date.now() ? 'истекло' : 'действует до ' + new Date(i.Expires * 1000).toLocaleDateString('ru-RU')}</small></div>
  <div class="chipsRow">${accessChips(i.Quota)}<span class="muted">${lim(i.Quota.CPU)} CPU, ${lim(i.Quota.MiB, mib)}</span></div>
  <div class="ops"><button class="ghost danger" data-invite-revoke="${i.ID}">Отозвать</button></div>
</div>`,
        )
        .join('')}</div>`
    : '<p class="quiet">Действующие приглашения отсутствуют.</p>';
  put(
    $('usersBody'),
    `${ts.length && !shared.length ? '<p class="fit wait">Ни одно устройство не открыто для пользователей: их задачи и проекты не будут запущены. Отметьте устройства на вкладке «Устройства».</p>' : ''}
<div class="block"><div class="head"><h2>Пользователи</h2><button class="primary" data-invite>${icon('plus', 16)}Пригласить</button></div>${users}</div>
<div class="block"><div class="head"><h2>Приглашения</h2></div>${invites}</div>`,
  );
  $('navUsers').textContent = ts.length || '';
}

/* User: own limits */
function accountLede() {
  const a = data.Account;
  if (!a) return 'Загрузка…';
  if (a.Suspended) return '<b class="badText">Учётная запись приостановлена администратором.</b> Проекты остановлены, новые задачи не запускаются.';
  return `${esc(a.Name)}: доступ — ${(a.Quota.Access || []).map((x) => accessNames[x].toLowerCase()).join(' и ')}.`;
}
function renderAccount() {
  const a = data.Account;
  if (!a) return;
  const nodes = data.Nodes;
  put(
    $('accountBody'),
    `<article class="user solo">${usageMeters(a.Quota, a.Usage)}</article>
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
<p class="legend">Лимиты устанавливает администратор кластера. При исчерпании лимита новые задачи ожидают в очереди, а создание проектов отклоняется с указанием причины.</p>`,
  );
}

/* Dialogs */
function invite() {
  modal(
    'Пригласить пользователя',
    `<form id="invForm" class="grid"><label>Для кого<input id="invNote" maxlength="200" placeholder="Например: лаборатория анализа данных"></label>${quotaForm({})}
<div class="cols"><label>Действует, дней<input id="invDays" type="number" min="1" max="365" value="7"></label><label>Регистраций по ссылке<input id="invUses" type="number" min="1" max="1000" value="1"></label></div>
<div class="actions"><button class="primary">Создать ссылку</button></div></form>`,
  );
  syncQuotaForm();
  $('invForm').onsubmit = async (e) => {
    e.preventDefault();
    try {
      const r = await hostApi('admin', { Action: 'invite', Note: $('invNote').value.trim(), ...readQuota(), Days: +$('invDays').value, MaxUses: +$('invUses').value });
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
    `<form id="tenForm" class="grid"><label>Имя<input id="tenName" value="${esc(t.Name)}" minlength="2" maxlength="64"></label>${quotaForm(t.Quota)}<div class="actions"><button class="primary">Сохранить</button></div></form>`,
  );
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
  const b = e.target.closest('[data-preset],[data-invite],[data-invite-revoke],[data-tenant-edit],[data-tenant-toggle],[data-tenant-delete],[data-go]');
  if (!b) return;
  const d = b.dataset;
  try {
    if (d.preset) return fillQuota(presets[d.preset]);
    if (d.go) return go(d.go);
    if (d.invite !== undefined) return invite();
    if (d.tenantEdit) return editTenant(d.tenantEdit);
    if (d.inviteRevoke) {
      if (!(await ask('Отозвать приглашение?', 'По этой ссылке больше нельзя будет зарегистрироваться. Уже созданные учётные записи сохранятся.', 'Отозвать'))) return;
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
