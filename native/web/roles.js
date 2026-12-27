'use strict';
/* Roles and permissions of invited users.
   Main checks every action; the panel only hides what a role does not open.
   The order of roles is their rank: a person manages roles and users below
   their own highest role. */

// permGroups lists the permissions: key, name, what it allows, and whether
// it deserves a warning.
const permGroups = [
  ['Устройства', [
    ['devices.view', 'Просмотр устройств', 'Список, нагрузка, метрики Prometheus.'],
    ['devices.connect', 'Подключение устройств', 'Выпуск ключей (токенов) для новых устройств и загрузка агента.', true],
    ['devices.revoke', 'Отзыв ключей', 'Отключение устройств от кластера.'],
    ['devices.pause', 'Пауза устройств', 'Приостановка и возобновление выдачи задач.'],
    ['devices.configure', 'Настройка устройств', 'Ресурсы, возможности, группы, метки и доступ для пользователей.'],
  ]],
  ['Задачи и проекты', [
    ['tasks.view', 'Просмотр всех задач', 'Задачи других пользователей с параметрами и результатами.'],
    ['tasks.manage', 'Управление всеми задачами', 'Отмена, приоритет, повтор, удаление и расписания.'],
    ['templates.approve', 'Утверждение шаблонов', 'Разрешение запуска версии шаблона пользователями без права на собственный код.', true],
    ['hosting.view', 'Просмотр всех проектов', 'Состояние, статистика и журналы; значения переменных скрыты.'],
    ['hosting.manage', 'Управление всеми проектами', 'Публикация, настройки, домены, остановка и удаление.'],
  ]],
  ['Плагины', [
    ['plugins.view', 'Просмотр плагинов', 'Список, состояние, инструменты и разрешения.'],
    ['plugins.manage', 'Управление плагинами', 'Установка, обновление и удаление плагинов, предоставление доступа. Установленный код становится доступен другим пользователям.', true],
  ]],
  ['Хранилище', [
    ['storage.manage', 'Управление хранением', 'Вывод устройств, бакеты S3, проверка целостности.'],
    ['storage.files', 'Все файлы кластера', 'Чтение, изменение и удаление файлов всех пользователей.', true],
  ]],
  ['Пользователи', [
    ['users.view', 'Просмотр пользователей', 'Список, роли, лимиты и приглашения.'],
    ['users.invite', 'Приглашения', 'Создание и отзыв приглашений с любыми лимитами.'],
    ['users.manage', 'Управление пользователями', 'Лимиты, приостановка и удаление пользователей с ролью ниже собственной.'],
    ['roles.manage', 'Управление ролями', 'Создание и назначение ролей ниже собственной в пределах собственных прав.', true],
  ]],
  ['Кластер', [
    ['audit.view', 'Журнал', 'Сведения о действиях пользователей.'],
    ['settings.manage', 'Настройки кластера', 'Адреса, уведомления, хранение, обновления.'],
    ['cluster.backup', 'Резервная копия', 'Содержит ключ шифрования и предоставляет доступ ко всем данным.', true],
  ]],
  ['Полный доступ', [
    ['administrator', 'Администратор', 'Все права, кроме безопасности входа владельца и ролей не ниже собственной.', true],
  ]],
];
const permNames = Object.fromEntries(permGroups.flatMap(([, ps]) => ps.map(([k, t]) => [k, t])));
// includes: managing something also shows it.
const permIncludes = {
  'devices.connect': 'devices.view', 'devices.revoke': 'devices.view', 'devices.pause': 'devices.view', 'devices.configure': 'devices.view', 'storage.manage': 'devices.view',
  'tasks.manage': 'tasks.view', 'hosting.manage': 'hosting.view', 'users.invite': 'users.view', 'users.manage': 'users.view', 'roles.manage': 'users.view', 'plugins.manage': 'plugins.view',
};
const roleTemplates = [
  ['Администратор', 0, ['administrator'], 'Полный доступ к кластеру'],
  ['Оператор устройств', 222, ['devices.connect', 'devices.revoke', 'devices.pause', 'devices.configure', 'storage.manage'], 'Подключение и обслуживание устройств'],
  ['Менеджер пользователей', 300, ['users.invite', 'users.manage', 'audit.view'], 'Приглашение пользователей и управление лимитами'],
  ['Инженер проектов', 182, ['hosting.manage', 'tasks.manage'], 'Управление проектами и задачами'],
  ['Наблюдатель', 140, ['devices.view', 'tasks.view', 'hosting.view', 'users.view', 'audit.view'], 'Просмотр без права изменения'],
];
const roleHues = [0, 28, 48, 140, 182, 222, 268, 300, 330];

const me = () => data.Me || { Role: role, Owner: role === 'admin', Rank: role === 'admin' ? -1 : 1e9, Perms: [] };
const mySecurity = () => (me().Owner ? data.Settings?.Security : me().Security) || {};
const may = (perm) => role === 'admin' || (me().Perms || []).includes(perm);
const allRoles = () => data.Roles || [];
const roleRank = (id) => allRoles().findIndex((r) => r.ID === id);
const rankOf = (t) => Math.min(allRoles().length, ...(t.Roles || []).map(roleRank).filter((i) => i >= 0));
const belowMe = (rank) => rank > (me().Rank ?? -1);
const holdsAll = (perms) => role === 'admin' || (perms || []).every(may);
const roleChip = (r) => `<span class="roleChip" style="--h:${r.Hue || 0}"><i></i>${esc(r.Name)}</span>`;
const roleChips = (ids) => allRoles().filter((r) => (ids || []).includes(r.ID)).map(roleChip).join('');

/* Hiding what a role does not open */
const guarded = {
  'devices.pause': '[data-do=pause],[data-do=resume],[data-gop=pause],[data-gop=resume]',
  'devices.configure': '[data-agent-settings],[data-gop=settings],[data-fdevset],[data-exchange],.check:has([data-gshare]),.check:has([data-share]),.check:has([data-hostset])',
  'devices.connect': '[data-pair],#add',
  'devices.revoke': '[data-do=revoke],[data-do=join-revoke]',
  'storage.manage': '[data-gop=store],[data-gop=return]',
  'users.invite': '[data-invite],[data-invite-revoke]',
  'roles.manage': '[data-role-new]',
  'settings.manage': '[data-net=check],[data-net=gateway],[data-net=gateway-steps],[data-net=gw-revoke],[data-net=standby],[data-net=settings]',
  'cluster.backup': '.setRow:has([data-cs-backup])',
};
let guardKey = '';
function syncGuards() {
  const hide = Object.entries(guarded).filter(([p]) => !may(p)).map(([, sel]) => sel);
  if (role === 'tenant' && !can('compute')) hide.push('[data-create]', '[data-ntedit]');
  if (role === 'tenant' && !can('hosting')) hide.push('#newProject', '[data-newproject]');
  const css = hide.length ? `:is(${hide.join(',')}){display:none!important}` : '';
  if (css === guardKey) return;
  guardKey = css;
  let el = $('guards');
  if (!el) {
    el = document.createElement('style');
    el.id = 'guards';
    document.head.append(el);
  }
  el.textContent = css;
}
// syncNav shows only the sections open to the viewer.
function syncNav() {
  titles.account = 'Мой доступ';
  document.querySelector('.rail a[href="#account"] b').textContent = titles.account;
  const open = views();
  // Without the overview the phone bar has a place for the account.
  document.querySelector('.rail a[href="#account"]').classList.toggle('main', !open.includes('home'));
  const links = [...document.querySelectorAll('.rail nav > :not(button)')];
  let group = null;
  for (const el of links) {
    if (el.matches('.navGroup')) {
      group = el;
      group.hidden = true;
      continue;
    }
    if (!el.hash) continue; // pages of plugins, drawn by plugins.js
    el.hidden = !open.includes(el.hash.slice(1));
    if (!el.hidden && group && role === 'admin') group.hidden = false;
    if (!el.hidden && group && role !== 'admin' && (me().Perms || []).length) group.hidden = false;
  }
}

/* The tab with roles */
function rolesTab() {
  const roles = allRoles();
  const people = (id) => (hs().Tenants || []).filter((t) => (t.Roles || []).includes(id));
  const rows = roles
    .map((r, i) => {
      const mine = may('roles.manage') && belowMe(i);
      const users = people(r.ID);
      const what = r.Perms?.includes('administrator') ? 'Полный доступ' : (r.Perms || []).map((p, k) => (k ? (permNames[p] || p).replace(/^./, (c) => c.toLowerCase()) : permNames[p] || p)).join(', ') || 'Без прав: только метка';
      return `<div class="roleRow">
<span class="rank" title="Старшинство: 1 — высшая роль">${i + 1}</span>
<div class="who"><div>${roleChip(r)}</div><small>${esc(what)}</small></div>
<span class="muted people" title="${esc(users.map((t) => t.Name).join(', '))}">${count(users.length, 'человек', 'человека', 'человек')}</span>
<div class="ops">${
        mine
          ? `<button class="ghost icon" data-role-move="${r.ID}" data-to="${i - 1}" ${i > 0 && belowMe(i - 1) ? '' : 'disabled'} title="Выше" aria-label="${esc(r.Name)}: выше">${icon('up', 16)}</button><button class="ghost icon" data-role-move="${r.ID}" data-to="${i + 1}" ${i + 1 < roles.length ? '' : 'disabled'} title="Ниже" aria-label="${esc(r.Name)}: ниже">${icon('down', 16)}</button><button class="ghost" data-role-edit="${r.ID}">${icon('settings', 16)}Настроить</button><button class="ghost danger icon" data-role-delete="${r.ID}" title="Удалить роль" aria-label="Удалить роль ${esc(r.Name)}">${icon('trash', 16)}</button>`
          : `<button class="ghost" data-role-show="${r.ID}">Права</button>`
      }</div></div>`;
    })
    .join('');
  const staff = (hs().Tenants || []).filter((t) => (t.Roles || []).length);
  const bare = staff.filter((t) => !t.TwoFactor);
  const rule = me().Owner
    ? `<div class="block codeRule">${setRow('Вход с кодом для ролей', `Права ролей действуют только при включённом входе с кодом из приложения.${bare.length ? ` Сейчас без кода: ${esc(bare.map((t) => t.Name).join(', '))}${me().StaffTwoFactor ? '; их роли не действуют' : ''}.` : staff.length ? ' Вход с кодом включён у всех пользователей с ролями.' : ''}`, toggle('staffCode', me().StaffTwoFactor, 'Вход с кодом для ролей'), 'staffCode')}</div>`
    : '';
  return `${rule}<div class="block"><div class="head"><h2>Роли ${tip('Права нескольких ролей суммируются. Порядок в списке определяет старшинство: управлять можно только нижестоящими ролями и пользователями.')}</h2><button class="primary" data-role-new>${icon('plus', 16)}Создать роль</button></div>
${roles.length ? `<div class="roleList">${rows}</div>` : `<div class="roleEmpty"><b>Роли не созданы</b><span>Без роли пользователю доступны только собственные проекты, задачи и файлы.</span></div>`}
${
  may('roles.manage')
    ? `<h3>Готовые наборы</h3><div class="roleTemplates">${roleTemplates
        .map(([n, h, perms, d], i) => (holdsAll(perms) && !roles.some((r) => r.Name === n) ? `<button data-role-new="${i}" style="--h:${h}"><b><i></i>${n}</b><small>${d}</small></button>` : ''))
        .join('')}</div>`
    : ''
}</div>`;
}

// roleDialog creates or changes a role; readonly only shows it.
function roleDialog(r, readonly = false) {
  const has = new Set(r.Perms || []);
  const row = ([k, t, d, danger]) => {
    const allowed = !readonly && may(k);
    return `<label class="permRow${danger ? ' danger' : ''}" ${allowed || readonly ? '' : 'title="Право отсутствует у текущей учётной записи и недоступно для изменения"'}><span><b>${t}${danger ? '<em>осторожно</em>' : ''}</b><small>${d}</small></span><span class="switch"><input type="checkbox" name="perm" value="${k}" ${has.has(k) ? 'checked' : ''} ${allowed ? '' : 'disabled'}><span aria-hidden="true"></span></span></label>`;
  };
  const html = `<form class="roleForm">
${
  readonly
    ? ''
    : `<div class="roleTop"><label>Название<input id="rName" maxlength="40" required value="${esc(r.Name || '')}" placeholder="Например: Оператор"></label>
<fieldset><legend>Цвет</legend><div class="swatches">${roleHues.map((h) => `<label style="--h:${h}"><input type="radio" name="hue" value="${h}" ${h === (r.Hue || 0) ? 'checked' : ''} aria-label="Оттенок ${h}"><i></i></label>`).join('')}</div></fieldset></div>`
}
${permGroups.map(([t, ps]) => `<section class="permGroup"><h4>${t}</h4>${ps.map(row).join('')}</section>`).join('')}
${readonly ? '' : `<div class="devActions"><span class="muted" id="permCount"></span><span class="grow"></span><button class="primary">${r.ID ? 'Сохранить' : 'Создать роль'}</button></div>`}</form>`;
  if (readonly) return modal('Роль «' + r.Name + '»', html);
  formModal(r.ID ? 'Роль «' + r.Name + '»' : 'Новая роль', html, async () => {
    const Perms = [...f.querySelectorAll('input[name=perm]:checked')].map((x) => x.value);
    await hostApi('admin', { Action: 'role-save', Role: { ID: r.ID || '', Name: $('rName').value.trim(), Hue: +(f.querySelector('input[name=hue]:checked')?.value || 0), Perms } });
    closeLayer($('modal'));
    toast(r.ID ? 'Роль сохранена, права вступили в силу' : 'Роль создана. Назначьте её на вкладке «Учётные записи»');
  });
  const f = $('modal').querySelector('form');
  const sync = () => {
    const boxes = [...f.querySelectorAll('input[name=perm]')];
    const on = (k) => boxes.find((x) => x.value === k);
    // A permission that includes another keeps it on.
    for (const x of boxes) x.closest('.permRow').classList.remove('implied');
    for (const [k, inner] of Object.entries(permIncludes)) if (on(k).checked) on(inner).closest('.permRow').classList.add('implied');
    const all = on('administrator').checked;
    f.classList.toggle('all', all);
    const n = boxes.filter((x) => x.checked).length;
    $('permCount').textContent = all ? 'Полный доступ' : n ? `Выбрано: ${count(n, 'право', 'права', 'прав')}` : 'Права не выбраны';
  };
  f.addEventListener('change', sync);
  sync();
}

// rolePicker is a list of roles to give; those the viewer may not are locked.
const rolePicker = (selected = []) =>
  allRoles()
    .map((r, i) => {
      const on = selected.includes(r.ID);
      const free = belowMe(i) && (on || holdsAll(r.Perms));
      return `<label class="rolePick" ${free ? '' : 'title="Роль не ниже собственной или предоставляет права, отсутствующие у текущей учётной записи"'}><input type="checkbox" name="giveRole" value="${r.ID}" ${on ? 'checked' : ''} ${free ? '' : 'disabled'}>${roleChip(r)}<small>${r.Perms?.includes('administrator') ? 'полный доступ' : count((r.Perms || []).length, 'право', 'права', 'прав')}</small></label>`;
    })
    .join('');
const pickedRoles = () => [...document.querySelectorAll('input[name=giveRole]:checked')].map((x) => x.value);

function userRoles(id) {
  const t = hs().Tenants?.find((x) => x.ID === id);
  if (!t) return;
  if (!allRoles().length) {
    go('users/roles');
    return toast('Сначала создайте роль');
  }
  formModal('Роли: ' + t.Name, `<form class="grid"><div class="rolePicks">${rolePicker(t.Roles)}</div><p class="hint">Права вступают в силу немедленно, повторный вход не требуется.</p><div class="actions"><button class="primary">Сохранить</button></div></form>`, async () => {
    const Roles = pickedRoles();
    const strong = allRoles().some((r) => Roles.includes(r.ID) && !(t.Roles || []).includes(r.ID) && r.Perms?.includes('administrator'));
    if (strong && !(await ask(`Предоставить «${t.Name}» полный доступ?`, 'Администратор управляет всем кластером, видит все файлы и задачи и может удалить данные.', 'Предоставить'))) return;
    await hostApi('admin', { Action: 'tenant-roles', ID: id, Roles });
    closeLayer($('modal'));
    toast('Роли сохранены');
  });
}

// myRoles shows a person their own roles on the account page.
function myRoles() {
  const m = me();
  const security = `<section class="setSection mySecurity"><header><h2>Безопасность входа</h2></header><div class="setRows">${securityRows(mySecurity())}</div></section>`;
  if (!(m.Roles || []).length) return security;
  const wait = m.NeedsCode ? `<div class="fit wait codeWait"><span><b>Права ролей не действуют.</b> Владелец кластера требует вход с кодом подтверждения.</span><button class="primary" data-tfa-on>${icon('key', 16)}Включить</button></div>` : '';
  const perms = (m.Perms || []).map((p) => `<span class="chipTag">${permNames[p] || p}</span>`).join('');
  return `${wait}<div class="block"><div class="head"><h2>Мои роли</h2>${may('cluster.backup') && !may('settings.manage') ? `<button data-cs-backup>${icon('download', 16)}Резервная копия</button>` : ''}</div><div class="chipsRow">${roleChips(m.Roles)}</div>${perms ? `<h3>Права</h3><div class="chipsRow">${perms}</div>` : ''}</div>${security}`;
}

document.addEventListener('change', async (e) => {
  if (e.target.id !== 'staffCode') return;
  const c = e.target,
    on = c.checked;
  const bare = (hs().Tenants || []).filter((t) => (t.Roles || []).length && !t.TwoFactor);
  try {
    if (on && bare.length && !(await ask('Требовать вход с кодом?', `Роли не будут действовать до включения входа с кодом: ${bare.map((t) => t.Name).join(', ')}. Доступ к собственным проектам, задачам и файлам сохраняется.`, 'Требовать'))) return void (c.checked = false);
    await hostApi('admin', { Action: 'require-staff-2fa', Shared: on });
    toast(on ? 'Роли действуют только со входом с кодом' : 'Вход с кодом для ролей необязателен');
  } catch (err) {
    c.checked = !on;
    fail(err);
  }
});

document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-role-new],[data-role-edit],[data-role-show],[data-role-delete],[data-role-move],[data-user-roles]');
  if (!b) return;
  const d = b.dataset;
  const find = (id) => allRoles().find((r) => r.ID === id);
  try {
    if (d.roleNew !== undefined) {
      const t = roleTemplates[d.roleNew];
      return roleDialog(d.roleNew !== '' && t ? { Name: t[0], Hue: t[1], Perms: t[2].flatMap((p) => [p, permIncludes[p]]).filter(Boolean) } : { Hue: 222 });
    }
    if (d.roleEdit) return roleDialog(find(d.roleEdit));
    if (d.roleShow) return roleDialog(find(d.roleShow), true);
    if (d.userRoles) return userRoles(d.userRoles);
    if (d.roleMove) return await hostApi('admin', { Action: 'role-move', ID: d.roleMove, Index: +d.to });
    if (d.roleDelete) {
      const r = find(d.roleDelete);
      if (!(await ask(`Удалить роль «${r.Name}»?`, 'Пользователи с этой ролью утратят её права; учётные записи и данные сохранятся.', 'Удалить'))) return;
      await hostApi('admin', { Action: 'role-delete', ID: r.ID });
      toast('Роль удалена');
    }
  } catch (err) {
    fail(err);
  }
});
