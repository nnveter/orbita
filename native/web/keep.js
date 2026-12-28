/* Hosting: databases, disks that outlive versions, Docker Compose files and
   the gradual publication of a project. */

const keepApi = (Action, props = {}) => hostApi('keep', { Action, ...props });
const kept = () => ({ Disks: [], DBs: [], Versions: {}, ...hs().Kept });
const engines = { postgres: 'PostgreSQL', mysql: 'MySQL', redis: 'Redis' };
const keepOps = { backup: 'создаётся копия', restore: 'восстанавливается из копии', wipe: 'удаляется', password: 'меняется пароль' };
const serviceNameHint = 'pattern="[a-z0-9]([a-z0-9\\-]*[a-z0-9])?" title="Латинские буквы в нижнем регистре, цифры и дефисы"';

/* The list */
function keepStateHTML(x) {
  const s = x.State || {};
  if (x.Op) return `<span class="state running">${x.Op.MoveTo ? `переносится на ${esc(x.Op.MoveTo)}` : keepOps[x.Op.Kind]}</span>`;
  if (!x.Online) return '<span class="state paused">устройство не в сети</span>';
  if (x.Stopped) return '<span class="state cancelled">Остановлена</span>';
  if (s.State === 'error' || x.Error) return '<span class="state failed">Ошибка</span>';
  if (s.State === 'starting') return `<span class="state running">${esc(s.Working || 'Запускается')}</span>`;
  if (!s.State) return '<span class="state pending">Готовится</span>';
  return `<span class="state done">${x.Engine ? 'Работает' : 'Готов'}</span>`;
}
const bindText = (d) => (d.Bind === 'device' ? 'доступна на самом устройстве' : d.Bind === 'bridge' ? 'доступна контейнерам устройства' : `доступна по адресу ${esc(d.Bind)}`);
const planText = (b) => (b?.Cron ? `Резервные копии: ${(taskPresets.find(([v]) => v === b.Cron)?.[1] || b.Cron).toLowerCase()}` : 'Резервные копии: вручную');
function keepCard(x) {
  const db = !!x.Engine,
    s = x.State || {},
    total = db ? x.DiskMiB : x.MiB,
    last = x.Copies?.at(-1);
  const users = db ? x.Projects || [] : x.Project ? [x.Project] : [];
  const over = s.UsedMiB > total;
  return `<div class="autoCard" data-keepid="${x.ID}"><div><b>${esc(x.Name)}</b>${keepStateHTML(x)}<small>${db ? `${engines[x.Engine]} ${esc(x.Version)}, устройство ` : 'Устройство '}${esc(x.Device)}</small>
<small class="${over ? 'badText' : ''}">Занято ${mib(s.UsedMiB || 0)} из ${mib(total)}${over ? ': лимит превышен' : ''}</small>
${db ? `<small>${bindText(x)}, порт ${x.Port}. Адрес в секрете <code>${esc(x.SecretName)}</code></small>` : ''}
<small>${users.length ? `Используют: ${users.map(esc).join(', ')}` : db ? 'Проекты не подключены' : 'Не подключён к проекту'}</small>
<small>${planText(x.Backup)}${last ? `, последняя ${ago(last.At)}` : ''}</small>
${s.Error || x.Error ? `<small class="badText">${esc(s.Error || x.Error)}</small>` : ''}</div>
<div class="ops"><button class="ghost" data-keep="backup" ${x.Op || !x.Online ? 'disabled' : ''}>Копировать</button><button class="ghost" data-keep="copies">Копии${x.Copies?.length ? ` (${x.Copies.length})` : ''}</button><button class="ghost" data-keep="edit">Настроить</button>${db ? `<button class="ghost" data-keep="${x.Stopped ? 'start' : 'stop'}">${x.Stopped ? 'Запустить' : 'Остановить'}</button>${s.Log ? '<button class="ghost" data-keep="log">Журнал</button>' : ''}` : '<button class="ghost" data-keep="move">Перенести</button>'}${x.Op && !x.Online ? '<button class="ghost" data-keep="cancel">Отменить операцию</button>' : ''}<button class="ghost danger icon" data-keep="delete" aria-label="Удалить" title="Удалить">${icon('trash', 16)}</button></div></div>`;
}
function keepTab() {
  const { Disks, DBs } = kept();
  return `<div class="block"><div class="head"><h2>Базы данных</h2><button data-keepnew="db">${icon('plus', 16)}Создать базу</button></div>
${DBs.length ? `<div class="cards2">${DBs.map(keepCard).join('')}</div>` : '<p class="quiet">Базы данных отсутствуют. Доступны PostgreSQL, MySQL и Redis.</p>'}</div>
<div class="block"><div class="head"><h2>Постоянные диски</h2><button data-keepnew="disk">${icon('plus', 16)}Создать диск</button></div>
${Disks.length ? `<div class="cards2">${Disks.map(keepCard).join('')}</div>` : '<p class="quiet">Диски отсутствуют. Диск сохраняет файлы проекта между версиями и перезапусками.</p>'}</div>`;
}

/* Dialogs */
const keepDevices = (docker) => (hs().Hosts || []).filter((h) => h.Name && (!docker || h.Builders?.length));
const deviceSelect = (id, cur, docker) => `<select id="${id}" required><option value="">Выберите</option>${keepDevices(docker).map((h) => opt(h.Name, h.Name + (distrusted(h.Name) ? ' (недоверенное)' : ''), cur)).join('')}</select>`;
// deviceNote warns only while a device without the mark is chosen.
const distrusted = (name) => !!name && !!data.Agents && !data.Agents[name]?.Trusted;
const deviceNote = (id, cur, db) => `<p class="hint" data-device-note="${id}" ${distrusted(cur) ? '' : 'hidden'}>Устройство не отмечено доверенным. Его владелец имеет доступ к размещённым данным${db ? ' и паролю базы' : ''}.</p>`;
const firstDevice = (docker) => (keepDevices(docker).find((h) => !distrusted(h.Name)) || keepDevices(docker)[0])?.Name;
document.addEventListener('change', (e) => {
  const note = e.target.id && document.querySelector(`[data-device-note="${CSS.escape(e.target.id)}"]`);
  if (note) note.hidden = !distrusted(e.target.value);
});
const backupFields = (b = {}, live) => `<div class="cols"><label>Резервные копии<select id="kpCron"><option value="">Только вручную</option>${taskPresets.map(([v, t]) => opt(v, t, b.Cron || '')).join('')}${b.Cron && !taskPresets.some(([v]) => v === b.Cron) ? opt(b.Cron, b.Cron, b.Cron) : ''}</select></label><label>Хранить копий<input id="kpKeep" type="number" min="1" max="100" value="${b.Keep || 7}"></label></div>
${live ? `<label class="check"><input type="checkbox" id="kpLive" ${b.Live ? 'checked' : ''}>Копировать без остановки проекта</label><p class="hint">Файлы, изменяемые во время копирования, могут быть сохранены не полностью.</p>` : ''}`;
const readBackup = () => ({ Cron: $('kpCron').value, Zone: $('kpCron').value ? Intl.DateTimeFormat().resolvedOptions().timeZone : '', Keep: +$('kpKeep').value || 7, Live: !!$('kpLive')?.checked });
const sum = (box, text) => `<details class="more"><summary>${text}</summary><div class="grid">${box}</div></details>`;

function diskDialog() {
  if (!keepDevices().length) return modal('Новый диск', '<p>Устройства с разрешённым хостингом отсутствуют. Запустите агент с параметром <code>-allow-hosting</code>.</p>');
  formModal(
    'Новый диск',
    `<form class="grid"><label>Имя<input id="kpName" required maxlength="40" ${serviceNameHint} placeholder="Например: uploads"></label><label>Устройство${deviceSelect('kpDevice', firstDevice())}</label>${deviceNote('kpDevice', firstDevice())}
<label>Размер, ГиБ<input id="kpSize" type="number" min="0.1" step="0.1" value="1" required></label>${backupFields({}, true)}
<div class="actions"><button class="primary">Создать</button></div></form>`,
    async () => {
      await keepApi('disk-create', { Name: $('kpName').value.trim(), Device: $('kpDevice').value, MiB: Math.round(+$('kpSize').value * 1024), Backup: readBackup() });
      closeLayer($('modal'));
      toast('Диск создан');
    },
  );
}
const accessField = (cur) =>
  `<label>Доступ<select id="kpBind">${opt('device', 'Только с этого устройства', cur)}${opt('bridge', 'Контейнерам этого устройства', cur)}${role === 'admin' ? opt('ip', 'По адресу устройства в вашей сети', ['device', 'bridge'].includes(cur) ? cur : 'ip') : ''}</select></label><label id="kpIPRow">Адрес устройства<input id="kpIP" value="${['device', 'bridge'].includes(cur) ? '' : esc(cur)}" placeholder="Например: 192.168.1.20"></label><p class="hint">Порт не публикуется в интернет. Приложения обращаются к базе по адресу из секрета.</p>`;
const readBind = () => ($('kpBind').value === 'ip' ? $('kpIP').value.trim() : $('kpBind').value);
function bindAccess() {
  const f = () => (($('kpIPRow').hidden = $('kpBind').value !== 'ip'), ($('kpIP').required = $('kpBind').value === 'ip'));
  $('kpBind').onchange = f;
  f();
}
function dbDialog(from) {
  if (!keepDevices(true).length) return modal('Новая база', '<p>Устройства с хостингом и Docker отсутствуют. Запустите агент с параметрами <code>-allow-hosting -allow-docker</code>.</p>');
  const vers = kept().Versions,
    engine = from?.Engine || 'postgres';
  const usual = { postgres: 256, mysql: 768, redis: 128 };
  formModal(
    from ? 'Новая база из копии' : 'Новая база',
    `<form class="grid">${from ? `<p class="hint">Используются данные копии «${esc(from.Name)}» от ${stamp(from.At)}. Исходная база не изменяется.</p>` : ''}
<div class="cols"><label>Тип<select id="kpEngine" ${from ? 'disabled' : ''}>${Object.entries(engines).map(([k, t]) => opt(k, t, engine)).join('')}</select></label><label>Версия<select id="kpVersion"></select></label></div>
<label>Имя<input id="kpName" required maxlength="40" ${serviceNameHint} placeholder="Например: shop-db"></label><label>Устройство${deviceSelect('kpDevice', firstDevice(true), true)}</label>${deviceNote('kpDevice', firstDevice(true), true)}
<div class="cols"><label>Память, МиБ<input id="kpMiB" type="number" min="64" required></label><label>Диск, ГиБ<input id="kpSize" type="number" min="0.25" step="0.25" value="1" required></label><label>CPU<input id="kpCPU" type="number" min="0" max="64" value="0" title="0 — без ограничения"></label></div>
${accessField('bridge')}
${sum(`<div class="cols" id="kpNames"><label>Пользователь<input id="kpUser" value="app"></label><label>База<input id="kpDB" value="app"></label></div><label>Порт<input id="kpPort" type="number" min="1024" max="65535" placeholder="Свободный"></label>${backupFields({ Cron: '0 3 * * *', Keep: 7 })}`, 'Имена, порт и резервные копии')}
<div class="actions"><button class="primary">Создать</button></div></form>`,
    async () => {
      const out = await keepApi('db-create', {
        Name: $('kpName').value.trim(), Device: $('kpDevice').value, Engine: $('kpEngine').value, Version: $('kpVersion').value, CPU: +$('kpCPU').value || 0, MiB: +$('kpMiB').value,
        DiskMiB: Math.round(+$('kpSize').value * 1024), Bind: readBind(), Port: +$('kpPort').value || 0, User: $('kpUser').value.trim(), DB: $('kpDB').value.trim(), Backup: readBackup(), From: from?.File || '',
      });
      closeLayer($('modal'));
      toast('База создаётся; первый запуск загружает образ');
      await loadSecrets().catch(() => {});
      return out;
    },
  );
  const engineChanged = () => {
    const e = $('kpEngine').value;
    put($('kpVersion'), (vers[e] || []).map((v) => opt(v, v, vers[e][0])).join(''), true);
    $('kpMiB').value = usual[e];
    $('kpNames').hidden = e === 'redis';
  };
  $('kpEngine').onchange = engineChanged;
  engineChanged();
  bindAccess();
}
function keepEdit(x) {
  const db = !!x.Engine;
  formModal(
    (db ? 'База ' : 'Диск ') + x.Name,
    `<form class="grid"><div class="cols">${db ? `<label>Память, МиБ<input id="kpMiB" type="number" min="64" value="${x.MiB}" required></label>` : ''}<label>${db ? 'Диск' : 'Размер'}, ГиБ<input id="kpSize" type="number" min="0.1" step="any" value="${+((db ? x.DiskMiB : x.MiB) / 1024).toFixed(3)}" required></label>${db ? `<label>CPU<input id="kpCPU" type="number" min="0" max="64" value="${x.CPU}"></label>` : ''}</div>
${db ? accessField(x.Bind) : ''}${backupFields(x.Backup, !db)}
<div class="actions">${db ? '<button type="button" class="ghost" id="kpPass">Сменить пароль</button><span class="grow"></span>' : ''}<button class="primary">Сохранить</button></div></form>`,
    async () => {
      const size = Math.round(+$('kpSize').value * 1024);
      await keepApi('keep-plan', { ID: x.ID, Backup: readBackup() });
      if (db) {
        const next = { CPU: +$('kpCPU').value || 0, MiB: +$('kpMiB').value, DiskMiB: size, Bind: readBind() };
        if (['CPU', 'MiB', 'DiskMiB', 'Bind'].some((k) => next[k] !== x[k])) await keepApi('db-update', { ID: x.ID, ...next });
      } else if (size !== x.MiB) await keepApi('disk-resize', { ID: x.ID, MiB: size });
      closeLayer($('modal'));
      toast('Сохранено');
    },
  );
  if (!db) return;
  bindAccess();
  $('kpPass').onclick = async () => {
    if (!(await ask('Сменить пароль?', 'Секрет с адресом обновится, подключённые проекты перезапустятся с новым паролем.', 'Сменить'))) return;
    try {
      await keepApi('db-password', { ID: x.ID });
      toast('Пароль меняется');
    } catch (err) {
      fail(err);
    }
  };
}
function copiesDialog(x) {
  modal(
    'Копии: ' + x.Name,
    x.Copies?.length
      ? `<ul class="plainList copyList">${x.Copies.toReversed()
          .map((c) => `<li><span><b>${stamp(c.At)}</b><small>${size(c.Size)}${c.Auto ? ', по расписанию' : ''}${c.Note ? ', ' + esc(c.Note) : ''}</small></span><button class="ghost" data-copyop="restore" data-file="${c.File}">Восстановить</button>${x.Engine ? `<button class="ghost" data-copyop="new" data-file="${c.File}">Новая база</button>` : ''}<button class="ghost icon" data-copyop="get" data-file="${c.File}" aria-label="Скачать" title="Скачать">${icon('download', 16)}</button><button class="ghost danger icon" data-copyop="del" data-file="${c.File}" aria-label="Удалить копию" title="Удалить копию">${icon('trash', 16)}</button></li>`)
          .join('')}</ul><p class="hint">Целостность копии проверяется до восстановления.</p>`
      : '<p>Копии отсутствуют.</p>',
  );
  $('modalBody').onclick = async (e) => {
    const b = e.target.closest('[data-copyop]');
    if (!b) return;
    const c = x.Copies.find((y) => y.File === b.dataset.file);
    try {
      if (b.dataset.copyop === 'get') return await download({ IDs: [c.File] });
      if (b.dataset.copyop === 'new') return dbDialog({ ...c, Engine: x.Engine });
      if (b.dataset.copyop === 'restore') {
        if (!(await ask('Восстановить из копии?', `Текущие данные «${x.Name}» заменятся данными от ${stamp(c.At)}. Рекомендуется предварительно создать копию текущих данных.`, 'Восстановить', true))) return;
        await keepApi('keep-restore', { ID: x.ID, File: c.File });
        toast('Восстановление началось');
      } else {
        if (!(await ask('Удалить копию?', `Копия от ${stamp(c.At)} будет удалена из хранилища.`, 'Удалить'))) return;
        await keepApi('keep-copy-delete', { ID: x.ID, File: c.File });
        toast('Копия удалена');
      }
      if ($('modal').open) closeLayer($('modal'));
    } catch (err) {
      fail(err);
    }
  };
}
// withForce repeats an action the server asks to confirm.
async function withForce(action, props, title, button) {
  try {
    return await keepApi(action, props);
  } catch (err) {
    if (!/Подтвердите/.test(err.message) || !(await ask(title, err.message, button))) throw err;
    return keepApi(action, { ...props, Force: true });
  }
}
async function keepAct(what, id) {
  const { Disks, DBs } = kept();
  const x = DBs.find((d) => d.ID === id) || Disks.find((d) => d.ID === id);
  if (!x) return;
  const ID = id;
  if (what === 'copies') return copiesDialog(x);
  if (what === 'edit') return keepEdit(x);
  if (what === 'log') return modal('Журнал: ' + x.Name, `<pre class="secret">${esc(x.State.Log)}</pre>`);
  if (what === 'backup') return await keepApi('keep-backup', { ID, Note: '' }), toast('Копия создаётся');
  if (what === 'cancel') return await keepApi('keep-cancel', { ID }), toast('Операция отменена');
  if (what === 'start' || what === 'stop') {
    if (what === 'stop' && x.Projects?.length && !(await ask('Остановить базу?', `База используется проектами: ${x.Projects.join(', ')}.`, 'Остановить'))) return;
    await keepApi('db-' + what, { ID });
    return toast(what === 'stop' ? 'База останавливается' : 'База запускается');
  }
  if (what === 'move')
    return formModal(
      'Перенос диска ' + x.Name,
      `<form class="grid"><label>Новое устройство${deviceSelect('kpDevice', '')}</label>${deviceNote('kpDevice', '')}<p class="hint">Проект остановится на время переноса. Исходный диск удаляется после успешного восстановления на новом устройстве.</p><div class="actions"><button class="primary">Перенести</button></div></form>`,
      async () => {
        await withForce('disk-move', { ID, Device: $('kpDevice').value }, 'Перенести из копии?', 'Перенести');
        if ($('modal').open) closeLayer($('modal'));
        toast('Диск переносится');
      },
    );
  if (!(await ask(`Удалить ${x.Engine ? 'базу' : 'диск'} ${x.Name}?`, 'Данные на устройстве будут удалены. Резервные копии останутся в хранилище.', 'Удалить'))) return;
  await withForce('keep-delete', { ID }, 'Подтвердить удаление?', 'Удалить');
  toast('Удаляется');
}

/* Docker Compose */
const composeStart = `services:
  web:
    image: nginx:1.27-alpine
    ports: ["8080:80"]
    volumes: ["files:/usr/share/nginx/html"]
volumes:
  files:
`;
let cps = null;
const composeBody = (Action) => ({ Action, Text: $('cpText').value, Name: $('cpName').value.trim(), Device: $('cpDevice').value, DiskMiB: Math.round((+$('cpDisk').value || 1) * 1024), Values: cps.values, Env: cps.env, Secrets: cps.secrets, Databases: cps.dbs, Module: cps.module, Repo: $('cpRepo').value.trim(), Branch: $('cpBranch').value.trim(), Token: $('cpToken').value });
function composeDialog() {
  cps = { values: {}, env: {}, secrets: {}, dbs: [], plan: null };
  sheet(
    'Набор из Docker Compose',
    `<form id="cpForm" class="grid" novalidate><p class="hint">Каждый сервис создаётся отдельным проектом без общей сети. Адреса сервисов задаются переменными или секретами.</p>
<div class="row"><label class="button ghost">${icon('upload', 16)}Открыть файл<input type="file" hidden id="cpFile" accept=".yml,.yaml"></label></div>
<label>Файл Compose<textarea id="cpText" class="code" rows="14" spellcheck="false" wrap="off">${esc(composeStart)}</textarea></label>
<div class="cols"><label>Имя набора<input id="cpName" maxlength="32" ${serviceNameHint} placeholder="Из файла"></label><label>Устройство${deviceSelect('cpDevice', firstDevice(true), true)}</label><label>Каждый диск, ГиБ<input id="cpDisk" type="number" min="0.1" step="0.1" value="1"></label></div>${deviceNote('cpDevice', firstDevice(true))}
<details class="more" id="cpSrc"><summary>Исходный код для build</summary><div class="grid"><label>Архив проекта, zip<input type="file" id="cpZip" accept=".zip"></label><div class="cols"><label>или репозиторий GitHub<input id="cpRepo" placeholder="owner/name"></label><label>Ветка<input id="cpBranch" placeholder="Основная"></label></div><label>Токен<input id="cpToken" type="password" autocomplete="off"></label></div></details>
<div id="cpPlan"><p class="quiet">Проверка…</p></div>
<div class="actions"><button class="primary" id="cpGo" disabled>${icon('rocket', 16)}Опубликовать</button></div></form>`,
    { type: 'hostnew' },
  );
  const later = () => (clearTimeout(cps.timer), (cps.timer = setTimeout(composeCheck, 500)));
  for (const id of ['cpText', 'cpName', 'cpRepo', 'cpBranch', 'cpToken', 'cpDisk']) $(id).oninput = later;
  $('cpDevice').onchange = later;
  $('cpFile').onchange = async (e) => (($('cpText').value = await e.target.files[0].text()), composeCheck());
  $('cpZip').onchange = async (e) => {
    try {
      cps.module = e.target.files[0] ? (await sendProgram(e.target.files[0])).Module : undefined;
      composeCheck();
    } catch (err) {
      fail(err);
    }
  };
  $('cpPlan').onchange = (e) => {
    const d = e.target.dataset,
      v = e.target.value.trim();
    if (d.cpvalue) v ? (cps.values[d.cpvalue] = v) : delete cps.values[d.cpvalue];
    else if (d.cpdb) cps.dbs = e.target.checked ? [...cps.dbs, d.cpdb] : cps.dbs.filter((x) => x !== d.cpdb);
    else if (d.cpsecret) {
      const [s, k] = d.cpsecret.split('\n');
      (cps.secrets[s] ??= {})[k] = v;
      if (!v) delete cps.secrets[s][k];
    } else return;
    composeCheck();
  };
  $('cpForm').onsubmit = async (e) => {
    e.preventDefault();
    $('cpGo').disabled = true;
    try {
      const out = await hostApi('compose', composeBody('deploy'));
      closeLayer($('sheet'));
      toast(`Создано: ${out.Made.map((m) => m.Name).join(', ')}`);
      go('hosting');
    } catch (err) {
      fail(err);
      $('cpGo').disabled = false;
    }
  };
  loadSecrets().catch(() => {}).then(composeCheck);
}
async function composeCheck() {
  const own = cps;
  let p;
  try {
    p = await hostApi('compose', composeBody('plan'));
  } catch (err) {
    p = { Services: [], Errors: [{ Text: err.message, Service: '' }], Notes: [], Values: [] };
  }
  if (own !== cps || !$('cpPlan')) return;
  const line = (x) => `<li>${x.Line ? `строка ${x.Line}, ` : ''}${x.Service ? `<b>${esc(x.Service)}</b>${x.Field ? ` (${esc(x.Field)})` : ''}: ` : ''}${esc(x.Text)}</li>`;
  put($('cpPlan'), `${p.Values?.length ? `<h3>Значения из файла</h3><div class="grid">${p.Values.map((v) => `<label>${esc(v)}<input data-cpvalue="${esc(v)}" value="${esc(cps.values[v] || '')}"></label>`).join('')}</div>` : ''}
${p.Services?.length ? `<h3>Создаваемые объекты</h3><ul class="plainList">${p.Services.map(
    (s) => `<li class="peRow"><b>${esc(s.Project)}</b><small class="muted">${s.Kind === 'database' ? `База ${engines[s.Engine]} ${esc(s.Version)}` : s.Worker ? 'Фоновый процесс' : 'Приложение'}${s.Image ? `, ${esc(s.Image)}` : s.Build ? `, сборка из ${esc(s.Build)}` : ''}${s.Port ? `, порт ${s.Port}` : ''}, ${mib(s.MiB)}${s.Replicas > 1 ? `, копий ${s.Replicas}` : ''}${s.Disks?.length ? `, диски: ${s.Disks.map((d) => `${esc(d.Disk)} → ${esc(d.Path)}`).join(', ')}` : ''}</small>
${s.CanDatabase || s.Kind === 'database' ? `<label class="check"><input type="checkbox" data-cpdb="${esc(s.Name)}" ${cps.dbs.includes(s.Name) ? 'checked' : ''}>Создать как управляемую базу с резервными копиями</label>` : ''}
${(s.Secrets || []).map((k) => `<label>${esc(k)}<select data-cpsecret="${esc(s.Name + '\n' + k)}">${secretOptions(cps.secrets[s.Name]?.[k])}</select></label>`).join('')}
${(s.Notes || []).map((n) => `<small class="muted">${esc(n)}</small>`).join('')}</li>`,
  ).join('')}</ul>` : ''}
${p.Errors?.length ? `<h3>Требуется исправить</h3><ul class="errList">${p.Errors.map(line).join('')}</ul>` : ''}
${p.Notes?.length ? `<h3>Примечания</h3><ul class="plainList muted">${p.Notes.map(line).join('')}</ul>` : ''}`, true);
  $('cpSrc').hidden = !p.Services?.some((s) => s.Build);
  if (!$('cpSrc').hidden && !cps.module && !$('cpRepo').value) $('cpSrc').open = true;
  $('cpGo').disabled = !p.Services?.length || !!p.Errors?.length;
}

/* A project: disks and secrets */
const mountRow = (m = {}) => {
  const free = kept().Disks.filter((d) => d.ID === m.Disk || !d.Project);
  return `<div class="rule disk"><select class="dk" aria-label="Диск"><option value="">Выберите диск</option>${free.map((d) => opt(d.ID, `${d.Name}, ${d.Device}`, m.Disk)).join('')}</select><input class="dp" value="${esc(m.Path || '')}" placeholder="/data" aria-label="Путь в контейнере" spellcheck="false"><button type="button" class="ghost icon" data-rowdel aria-label="Удалить">${icon('close', 14)}</button></div>`;
};
const secretRow = (name = '', ref = '') => {
  const cur = secretList.find((s) => s.ID === ref)?.Name || ref;
  return `<div class="rule disk"><input class="sn" value="${esc(name)}" placeholder="DATABASE_URL" aria-label="Переменная" spellcheck="false"><select class="sv" aria-label="Секрет">${secretOptions(cur)}</select><button type="button" class="ghost icon" data-rowdel aria-label="Удалить">${icon('close', 14)}</button></div>`;
};
function dataTab(p) {
  return `<form id="dataForm" class="grid"><section class="setSection"><header><h2>Постоянные диски</h2><p>Файлы сохраняются при смене версии и перезапуске. Проект с диском работает в одной копии на устройстве этого диска.</p></header>
<div id="pdDisks" class="rules">${(p.Disks || []).map(mountRow).join('')}</div>
<div class="row"><button type="button" class="ghost" data-rowadd="disk">${icon('plus', 16)}Подключить диск</button><a class="button ghost" href="#hosting/data">Все диски</a></div></section>
<section class="setSection"><header><h2>Секреты</h2><p>Значение попадает в переменную окружения запущенного проекта и не показывается в настройках. Адрес управляемой базы уже сохранён в секрете.</p></header>
<div id="pdSecrets" class="rules">${Object.entries(p.Secrets || {}).map(([k, v]) => secretRow(k, v)).join('')}</div>
<div class="row"><button type="button" class="ghost" data-rowadd="secret">${icon('plus', 16)}Добавить секрет</button><a class="button ghost" href="#jobs/secrets">Все секреты</a></div></section>
<div class="actions"><button class="primary">Сохранить</button></div></form>`;
}
const readData = () => ({
  Disks: [...$('pdDisks').querySelectorAll('.rule')].map((r) => ({ Disk: r.querySelector('.dk').value, Path: r.querySelector('.dp').value.trim() })).filter((m) => m.Disk),
  Secrets: Object.fromEntries([...$('pdSecrets').querySelectorAll('.rule')].map((r) => [r.querySelector('.sn').value.trim(), r.querySelector('.sv').value]).filter(([k, v]) => k && v)),
});

/* A project: gradual publication */
const rolloutWords = { start: 'Начата публикация', step: 'Доля изменена', finish: 'Версия получает все запросы', abort: 'Публикация отменена', rollback: 'Автоматический возврат' };
const depName = (p, id) => {
  const d = p.Deployments?.find((x) => x.ID === id);
  return d ? `${esc(d.Message || 'Без описания')}${d.SHA ? ` <code>${d.SHA.slice(0, 7)}</code>` : ''}` : `<code>${esc((id || '').slice(0, 7))}</code>`;
};
function rolloutLive(p) {
  const v = p.Versions || [],
    c = p.Canary;
  const ready = (p.Deployments || []).filter((d) => d.State === 'ready' && !d.Production && d.ID !== c?.Deployment);
  const single = p.Volume || p.Disks?.length;
  return `<section class="block"><div class="head"><h2>${c ? `Новая версия получает ${c.Percent}% запросов` : 'Работающая версия'}</h2></div>
${c ? `<div class="canaryBar" role="img" aria-label="Новая версия ${c.Percent}%"><i style="width:${c.Percent}%"></i></div>` : ''}
${v.length ? `<div class="tableWrap"><table class="files shares"><thead><tr><th>Версия</th><th>Доля</th><th>Запросы</th><th>Ошибки</th><th>Медиана</th><th>95%</th><th>Сбои</th><th>Копии</th></tr></thead><tbody>${v.map((x) => `<tr><td>${depName(p, x.Deployment)}</td><td data-label="Доля">${x.Percent}%</td><td data-label="Запросы">${nf(x.Requests, 0)}</td><td data-label="Ошибки" class="${x.ErrorPct ? 'badText' : ''}">${nf(x.ErrorPct)}%</td><td data-label="Медиана">${x.Requests ? ms(x.P50) : '—'}</td><td data-label="95%">${x.Requests ? ms(x.P95) : '—'}</td><td data-label="Сбои">${x.Fails || 0}</td><td data-label="Копии">${x.Running} из ${x.Copies}</td></tr>`).join('')}</tbody></table></div>` : '<p class="quiet">Показатели версий появятся после включения постепенной публикации или автоматического возврата.</p>'}
${
  c
    ? `<p class="hint">${c.Auto ? `Следующий шаг выполнится через ${p.Rollout.StepMinutes} мин после предыдущего, если показатели в норме.` : 'Доля меняется вручную.'}</p><div class="row"><label class="inl">Доля, %<input id="roShare" type="number" min="1" max="100" value="${c.Percent}" style="width:90px"></label><button data-canary="set">Изменить</button><button class="primary" data-canary="finish">Опубликовать полностью</button><button class="danger" data-canary="abort">Вернуть прежнюю</button></div>`
    : single
      ? '<p class="hint">Проект использует постоянный диск, поэтому новая версия публикуется целиком.</p>'
      : ready.length && p.Production
        ? `<div class="row"><select id="roDep" aria-label="Версия">${ready.map((d) => `<option value="${d.ID}">${esc((d.Message || 'Без описания').slice(0, 60))}, ${ago(d.Created)}</option>`).join('')}</select><label class="inl">Доля, %<input id="roShare" type="number" min="1" max="100" value="5" style="width:90px"></label><button data-canary="start">Направить часть запросов</button></div>`
        : ''
}</section>
${p.RolloutLog?.length ? `<section class="block"><div class="head"><h2>История публикаций</h2></div><ul class="plainList">${p.RolloutLog.slice(-15).toReversed().map((e) => `<li><b class="${e.What === 'rollback' ? 'badText' : ''}">${rolloutWords[e.What] || e.What}${e.Percent && e.What !== 'finish' ? ` ${e.Percent}%` : ''}</b> <span class="muted">${stamp(e.At)}${e.By ? ', ' + esc(e.By) : ''}: ${depName(p, e.Deployment)}${e.Back ? `, возвращена ${depName(p, e.Back)}` : ''}${e.Reason ? `. ${esc(e.Reason)}` : ''}${e.What === 'rollback' ? `. Запросов ${e.Requests || 0}, ошибок ${nf(e.ErrorPct)}%, 95-й процентиль ${ms(e.P95MS || 0)}` : ''}</span></li>`).join('')}</ul></section>` : ''}`;
}
function rolloutForm(p) {
  const r = p.Rollout || {},
    g = r.Guard || {};
  return `<form id="rolloutForm" class="grid"><section class="setSection"><header><h2>Публикация новых версий</h2><p>Доля запросов к новой версии увеличивается по шагам.</p></header><div class="setRows">
${setRow('Публиковать постепенно', 'При выключении новая версия сразу получает все запросы.', toggle('roOn', r.On, 'Публиковать постепенно'), 'roOn')}
${setRow('Шаги, %', 'По возрастанию, последний — 100.', `<input id="roSteps" value="${(r.Steps?.length ? r.Steps : [5, 25, 50, 100]).join(', ')}">`, 'roSteps')}
${setRow('Минут на шаг', 'При значении 0 каждый шаг подтверждается вручную.', `<input id="roMin" type="number" min="0" max="10080" value="${r.StepMinutes ?? 0}">`, 'roMin')}
</div></section>
<section class="setSection"><header><h2>Автоматический возврат</h2><p>Если новая версия нарушает порог, запросы возвращаются прежней.</p></header><div class="setRows">
${setRow('Возвращать прежнюю версию', '', toggle('roGuard', g.On, 'Возвращать прежнюю версию'), 'roGuard')}
${setRow('Ошибок сервера больше, %', 'При пустом поле не учитывается.', `<input id="roErr" type="number" min="0" max="100" step="0.1" value="${g.ErrorPct || ''}">`, 'roErr')}
${setRow('95% ответов медленнее порога, мс', 'При пустом поле не учитывается.', `<input id="roP95" type="number" min="0" value="${g.P95MS || ''}">`, 'roP95')}
${setRow('Сбоев запуска и проверки', 'При пустом поле не учитывается.', `<input id="roFails" type="number" min="0" max="100" value="${g.HealthFails || ''}">`, 'roFails')}
${setRow('Минимальное число запросов', 'При меньшем числе запросов оценка недостаточно надёжна.', `<input id="roReq" type="number" min="1" value="${g.MinRequests || 20}">`, 'roReq')}
${setRow('Период оценки, мин', '', `<input id="roWin" type="number" min="1" max="59" value="${g.WindowMin || 5}">`, 'roWin')}
</div></section><div class="actions"><button class="primary">Сохранить</button></div></form>`;
}
const readRollout = () => ({ On: $('roOn').checked, Steps: listOf($('roSteps').value).map(Number), StepMinutes: +$('roMin').value || 0, Guard: { On: $('roGuard').checked, ErrorPct: +$('roErr').value || 0, P95MS: +$('roP95').value || 0, HealthFails: +$('roFails').value || 0, MinRequests: +$('roReq').value || 20, WindowMin: +$('roWin').value || 5 } });
function drawRollout(p, body) {
  if (!$('roLive')) {
    put(body, `<div id="roLive"></div>${rolloutForm(p)}`, true);
    $('rolloutForm').onsubmit = async (e) => {
      e.preventDefault();
      try {
        await projectApi({ Action: 'rollout', ID: p.ID, Rollout: readRollout() });
        toast('Правила публикации сохранены');
      } catch (err) {
        fail(err);
      }
    };
  }
  // The share being typed stays.
  if (!$('roLive').contains(document.activeElement)) put($('roLive'), rolloutLive(p));
}

document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-keep],[data-keepnew],[data-canary],[data-compose]');
  if (!b) return;
  try {
    if (b.dataset.compose !== undefined) composeDialog();
    else if (b.dataset.keepnew) b.dataset.keepnew === 'db' ? dbDialog() : diskDialog();
    else if (b.dataset.keep) await keepAct(b.dataset.keep, b.closest('[data-keepid]').dataset.keepid);
    else {
      const p = currentProject(),
        what = b.dataset.canary;
      if (what === 'abort' && !(await ask('Вернуть прежнюю версию?', 'Все запросы будут направлены прежней версии.', 'Вернуть'))) return;
      await projectApi({ Action: 'canary-' + what, ID: p.ID, Percent: +($('roShare')?.value || 0), Deployment: $('roDep')?.value || '' });
      b.blur();
      document.activeElement?.blur();
      toast({ start: 'Часть запросов направлена новой версии', set: 'Доля изменена', finish: 'Версия опубликована', abort: 'Возвращена прежняя версия' }[what]);
    }
  } catch (err) {
    fail(err);
  }
});
