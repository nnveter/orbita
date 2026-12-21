/* Settings of the cluster, and a wizard for a freshly started Main. */

// settingsDirty is declared in app.js: the settings form keeps unsaved input.

function settingsLede() {
  const s = data.Settings || {};
  return `${esc(s.Name || 'Орбита')}${s.PublicURL ? `, <code>${esc(s.PublicURL)}</code>` : ''}. Изменения применяются без перезапуска Main.`;
}

const setSections = [
  ['general', 'settings', 'Общие'],
  ['storage', 'storage', 'Хранилище'],
  ['tasks', 'tasks', 'Задачи'],
  ['devices', 'devices', 'Устройства'],
  ['hosting', 'globe', 'Хостинг'],
  ['security', 'key', 'Безопасность'],
  ['system', 'devices', 'О системе'],
];
// setRow is one setting: its name and explanation, then the control.
const setRow = (label, hint, control, id = '') =>
  `<div class="setRow"><div class="setText"><label ${id ? `for="${id}"` : ''}>${label}</label>${hint ? `<small>${hint}</small>` : ''}</div><div class="setControl">${control}</div></div>`;
const unitInput = (id, value, unit, attrs = '') => `<span class="unitInput"><input id="${id}" type="number" value="${value}" ${attrs}><span>${unit}</span></span>`;
const options = (id, list, value) => `<select id="${id}">${list.map(([v, t]) => `<option value="${v}" ${String(v) === String(value) ? 'selected' : ''}>${t}</option>`).join('')}</select>`;
const toggle = (id, on, label) => `<label class="switch"><input type="checkbox" id="${id}" ${on ? 'checked' : ''}><span aria-hidden="true"></span><b class="sr">${label}</b></label>`;

function renderSettings() {
  // The form is not rebuilt under the administrator's hands.
  if (settingsDirty && $('clusterForm')) return;
  const s = data.Settings || {};
  const md = data.MainDisk;
  const scrub = s.ScrubMinutes || 0;
  const section = (id, title, intro, rows) =>
    `<section class="setSection" id="set-${id}"><header><h2>${title}</h2>${intro ? `<p>${intro}</p>` : ''}</header><div class="setRows">${rows}</div></section>`;
  put(
    $('settingsBody'),
    `<div class="setLayout">
<nav class="setNav" aria-label="Разделы настроек">${setSections.map(([id, ic, t]) => `<a href="#set-${id}" data-set-nav="${id}">${icon(ic, 16)}${t}</a>`).join('')}
<button type="button" class="ghost" data-cs-wizard>${icon('rocket', 16)}Мастер настройки</button></nav>
<form id="clusterForm" class="setMain">
${section(
  'general',
  'Общие',
  '',
  setRow('Название кластера', 'Отображается в панели.', `<input id="csName" maxlength="64" value="${esc(s.Name || '')}" placeholder="Орбита">`, 'csName') +
    setRow(
      'Публичный адрес Main',
      `По нему подключаются устройства с других компьютеров, приходят webhook GitHub и проверяются DNS-записи доменов.${!s.PublicURL && location.protocol === 'https:' ? ` <button type="button" class="link" data-cs-origin>Подставить ${esc(location.origin)}</button>` : ''}`,
      `<input id="csURL" value="${esc(s.PublicURL || '')}" placeholder="https://cluster.example.com" autocomplete="off" spellcheck="false">`,
      'csURL',
    ),
)}
${section(
  'storage',
  'Хранилище',
  'Файлы делятся на части и хранятся в нескольких копиях на разных компьютерах.',
  setRow('Копий по умолчанию', 'Для папок без собственной настройки.', unitInput('csCopies', s.Copies || 2, 'шт.', `min="1" max="${s.MaxCopies || 10}"`), 'csCopies') +
    setRow(
      'Размер части',
      'Распределённая задача обрабатывает каждую часть отдельным запуском. Автоматически: от 64 МиБ, крупнее для больших файлов.',
      options('csChunk', [[0, 'Автоматически'], [16, '16 МиБ'], [32, '32 МиБ'], [64, '64 МиБ'], [128, '128 МиБ'], [256, '256 МиБ'], [512, '512 МиБ'], [1024, '1 ГиБ']], s.ChunkMiB || 0),
      'csChunk',
    ) +
    setRow('Версии файла', 'Сколько прежних версий хранить при перезаписи; 0 — не хранить.', unitInput('csVersions', s.Versions ?? 10, 'шт.', 'min="0" max="100"'), 'csVersions') +
    setRow('Корзина', 'Через сколько дней удалённые файлы стираются окончательно.', unitInput('csTrash', s.TrashDays || 7, 'дней', 'min="1" max="365"'), 'csTrash') +
    setRow(
      'Проверка целостности',
      'Main периодически читает копии и восстанавливает повреждённые с исправных.',
      `<span class="pair">${options('csScrub', [[10, 'каждые 10 минут'], [30, 'каждые 30 минут'], [60, 'каждый час'], [360, 'каждые 6 часов'], [1440, 'раз в сутки'], [10080, 'раз в неделю'], [-1, 'выключена']], scrub > 0 ? scrub : -1)}${unitInput('csScrubCopies', s.ScrubCopies || 200, 'копий', 'min="1" max="1000000" aria-label="Копий за проверку"')}</span>`,
      'csScrub',
    ),
)}
${section(
  'tasks',
  'Задачи',
  '',
  setRow(
    'История задач',
    'Завершённые задачи вместе с результатами удаляются по истечении срока. Задачи с расписанием сохраняются.',
    options('csHistory', [[0, 'Хранить всегда'], [7, '7 дней'], [30, '30 дней'], [90, '90 дней'], [365, 'Год']], s.HistoryDays || 0),
    'csHistory',
  ),
)}
${section(
  'devices',
  'Устройства',
  '',
  setRow(
    'Автообновление агентов',
    'Агент сам загружает новую версию с Main, когда на нём нет выполняющихся задач, и перезапускается. Агенты в Docker обновляются вместе с образом.',
    toggle('csUpdates', s.AgentUpdates !== false, 'Автообновление агентов'),
    'csUpdates',
  ),
)}
${section(
  'hosting',
  'Хостинг',
  '',
  setRow(
    'Домен проектов',
    `Проекты получают адреса вида <code>имя.домен</code>; нужна DNS-запись <code>*.домен</code> на сервер.${s.EnvDomain ? ` При запуске задан <code>${esc(s.EnvDomain)}</code>.` : ''}`,
    `<input id="csDomain" value="${esc(s.DomainSetting || '')}" placeholder="${esc(s.EnvDomain || 'apps.example.com')}" autocomplete="off" spellcheck="false">`,
    'csDomain',
  ) +
    setRow(
      'Засыпание проектов',
      'Проекты с включённым засыпанием останавливаются без посетителей и запускаются первым запросом.',
      options('csSleep', [[5, 'через 5 минут'], [15, 'через 15 минут'], [30, 'через 30 минут'], [60, 'через час'], [180, 'через 3 часа'], [1440, 'через сутки']], s.SleepMinutes || 15),
      'csSleep',
    ) +
    `<details class="setDetails"><summary>Адреса проектов и настройка Caddy</summary>${projectAddresses(data.Hosting || {})}</details>`,
)}
${section(
  'security',
  'Безопасность',
  'Файлы и код в хранилище зашифрованы всегда, у каждого куска свой ключ.',
  setRow(
    'Только зашифрованные диски',
    'Код задач, сборки и проекты выполняются только на устройствах с BitLocker, FileVault или LUKS: пока код работает, он лежит на диске устройства в открытом виде.',
    toggle('csCrypt', data.RequireDiskCrypt, 'Только зашифрованные диски'),
    'csCrypt',
  ) +
    setRow(
      'Резервная копия',
      'Состояние Main и ключ шифрования хранилища: без неё зашифрованные данные не восстановить после потери сервера. Храните её отдельно.',
      `<button type="button" data-cs-backup>${icon('download', 16)}Скачать</button>`,
    ) +
    setRow(
      'Ключи доступа',
      'Ключ администратора и общий ключ агентов задаются при запуске Main (файл main.env). Ключи отдельных устройств выпускаются и отзываются на вкладке «Устройства».',
      `<span class="badgeState ${s.SharedKey ? 'warn' : 'ok'}">${s.SharedKey ? 'общий ключ агентов включён' : 'только ключи устройств'}</span>`,
    ),
)}
<section class="setSection" id="set-system"><header><h2>О системе</h2></header><dl class="facts setFacts">
<dt>Версия</dt><dd>${esc(data.Version || '')}</dd>
<dt>Файл состояния</dt><dd><code>${esc(s.State || '')}</code></dd>
${md?.Total ? `<dt>Диск Main</dt><dd>свободно ${gib(md.Free)} из ${gib(md.Total)}</dd>` : ''}
<dt>Запуск</dt><dd>${data.InDocker ? 'в контейнере Docker' : 'программа на сервере'}</dd>
<dt>Домен проектов</dt><dd>${s.Domain ? `<code>${esc(s.Domain)}</code>` : 'не задан, проекты доступны по пути /s/имя/'}</dd>
</dl></section>
<div class="saveBar" id="saveBar" hidden><span>Есть несохранённые изменения</span><button type="button" class="ghost" data-cs-reset>Отменить</button><button class="primary">Сохранить</button></div>
</form></div>`,
  );
  markSetNav();
}

// saveSettings starts from the saved settings, so a wizard step that knows
// a few of them keeps the rest.
async function saveSettings(extra = {}) {
  const raw = data.Settings?.Raw || {};
  const v = (id) => $(id)?.value;
  const form = $('clusterForm')
    ? {
        Name: v('csName').trim(),
        PublicURL: v('csURL').trim(),
        Copies: +v('csCopies') || 2,
        TrashDays: +v('csTrash') || 7,
        ChunkMiB: +v('csChunk') || 0,
        Versions: +v('csVersions') === 0 ? -1 : +v('csVersions') || 0,
        ScrubMinutes: +v('csScrub'),
        ScrubCopies: +v('csScrubCopies') || 0,
        HistoryDays: +v('csHistory') || 0,
        Domain: v('csDomain').trim(),
        SleepMinutes: +v('csSleep') || 0,
        NoAgentUpdates: !$('csUpdates').checked,
      }
    : {};
  const next = { Copies: data.Settings?.Copies || 2, TrashDays: data.Settings?.TrashDays || 7, ...raw, ...form, SetupDone: true, ...extra };
  await act('cluster-settings', { Settings: next });
}

async function downloadBackup() {
  const r = await fetch('/backup', { headers: { Authorization: 'Bearer ' + key } });
  if (!r.ok) throw Error((await r.text()).slice(0, 200) || 'Резервная копия недоступна');
  const a = document.createElement('a');
  a.href = URL.createObjectURL(await r.blob());
  a.download = `orbita-backup-${new Date().toISOString().slice(0, 10)}.json`;
  a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 2000);
}

const markDirty = () => {
  settingsDirty = true;
  const bar = $('saveBar');
  if (bar) bar.hidden = false;
};
document.addEventListener('input', (e) => {
  if (e.target.closest?.('#clusterForm')) markDirty();
});
document.addEventListener('change', (e) => {
  if (e.target.closest?.('#clusterForm')) markDirty();
});
document.addEventListener('submit', async (e) => {
  if (e.target.id !== 'clusterForm') return;
  e.preventDefault();
  try {
    await saveSettings();
    if ($('csCrypt').checked !== !!data.RequireDiskCrypt) await api('hosting/admin', { Action: 'require-disk-crypt', Shared: $('csCrypt').checked });
    settingsDirty = false;
    $('saveBar').hidden = true;
    toast('Настройки сохранены');
  } catch (err) {
    fail(err);
  }
});
document.addEventListener('click', async (e) => {
  const nav = e.target.closest('[data-set-nav]');
  if (nav) {
    e.preventDefault();
    $('set-' + nav.dataset.setNav)?.scrollIntoView({ behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth', block: 'start' });
    return;
  }
  const b = e.target.closest('[data-cs-origin],[data-cs-backup],[data-cs-wizard],[data-cs-reset]');
  if (!b) return;
  try {
    if (b.matches('[data-cs-origin]')) {
      $('csURL').value = location.origin;
      markDirty();
    }
    if (b.matches('[data-cs-backup]')) await downloadBackup();
    if (b.matches('[data-cs-wizard]')) setupWizard(1);
    if (b.matches('[data-cs-reset]')) {
      settingsDirty = false;
      renderSettings();
    }
  } catch (err) {
    fail(err);
  }
});
// markSetNav marks the section in view in the list on the left.
function markSetNav() {
  if (view !== 'settings') return;
  let current = setSections[0][0];
  for (const [id] of setSections) {
    const el = $('set-' + id);
    if (el && el.getBoundingClientRect().top < 160) current = id;
  }
  document.querySelectorAll('[data-set-nav]').forEach((a) => a.toggleAttribute('aria-current', a.dataset.setNav === current));
}
addEventListener('scroll', markSetNav, { passive: true });

/* First-run wizard */

const wizardSteps = ['Кластер', 'Хранилище', 'Устройства', 'Готово'];
const wizardHead = (n) =>
  `<ol class="steps">${wizardSteps.map((t, i) => `<li class="${i + 1 < n ? 'done' : i + 1 === n ? 'now' : ''}"><span>${i + 1 < n ? icon('check', 14) : i + 1}</span>${t}</li>`).join('')}</ol>`;
// wizardState keeps answers between steps.
const wizardState = {};

function setupWizard(step) {
  const s = { ...(data.Settings || {}), ...wizardState };
  const https = location.protocol === 'https:';
  const steps = {
    1: `<p class="lead">Несколько шагов, чтобы подготовить кластер к работе. Всё можно изменить позже в разделе «Настройки».</p>
<label>Название кластера<input id="wzName" maxlength="64" value="${esc(s.Name || '')}" placeholder="Орбита"></label>
<label>Публичный адрес Main<input id="wzURL" value="${esc(s.PublicURL || (https ? location.origin : ''))}" placeholder="https://cluster.example.com" autocomplete="off" spellcheck="false"></label>
<p class="hint">По этому адресу подключаются устройства с других компьютеров и приходят webhook GitHub. Если Main пока доступен только локально, поле можно оставить пустым.</p>`,
    2: `<div class="cols"><label>Копий каждого файла<input id="wzCopies" type="number" min="1" max="${s.MaxCopies || 10}" value="${s.Copies || 2}"></label><label>Корзина, дней<input id="wzTrash" type="number" min="1" max="365" value="${s.TrashDays || 7}"></label></div>
<p class="hint">Копии размещаются на разных компьютерах: при отключении одного данные остаются доступны. Две копии подходят для большинства случаев.</p>
<div class="wzNote">${icon('key', 18)}<div><b>Данные шифруются автоматически</b><span>Ключ шифрования хранится в состоянии Main. Скачайте резервную копию и храните её отдельно от сервера: без неё зашифрованные данные не восстановить.</span><button type="button" data-cs-backup>${icon('download', 16)}Скачать резервную копию</button></div></div>`,
    3: `<p>Устройства выполняют задачи, хранят файлы и размещают проекты. Подключите хотя бы одно.</p>
<div class="wzDevices">${
      data.Nodes.length
        ? data.Nodes.map((n) => `<div><i class="dot idle"></i><b>${esc(n.Name)}</b><span class="muted">${n.Total.CPU} CPU, ${mib(n.Total.MiB)}</span></div>`).join('')
        : '<p class="muted">Устройства ещё не подключены.</p>'
    }</div>
<div class="row"><button type="button" class="primary" data-wz-pair>${icon('link', 16)}Подключить устройство</button></div>`,
    4: `<div class="wzDone">${icon('check', 28)}<b>Кластер готов к работе</b><span>${data.Nodes.length ? `Подключено устройств: ${data.Nodes.length}.` : 'Устройство можно подключить позже кнопкой «Подключить устройство».'} Запустите первую задачу или загрузите файлы в хранилище.</span></div>`,
  };
  modal(
    'Первоначальная настройка',
    `${wizardHead(step)}<form id="wizardForm" class="grid">${steps[step]}
<div class="actions">${step > 1 && step < 4 ? '<button type="button" class="ghost" data-wz-back>Назад</button>' : ''}${step < 4 ? '<button type="button" class="ghost" data-wz-skip>Настроить позже</button>' : ''}<button class="primary">${step === 3 ? 'Далее' : step === 4 ? 'Начать работу' : 'Далее'}</button></div></form>`,
  );
  const f = $('wizardForm');
  const collect = () => {
    if (step === 1) Object.assign(wizardState, { Name: $('wzName').value.trim(), PublicURL: $('wzURL').value.trim() });
    if (step === 2) Object.assign(wizardState, { Copies: +$('wzCopies').value || 2, TrashDays: +$('wzTrash').value || 7 });
  };
  f.onsubmit = async (e) => {
    e.preventDefault();
    try {
      collect();
      if (step === 2 || step === 1) await saveSettings({ ...wizardState, SetupDone: false });
      if (step === 4) {
        await saveSettings({ ...wizardState, SetupDone: true });
        closeLayer($('modal'));
        return;
      }
      setupWizard(step + 1);
    } catch (err) {
      fail(err);
    }
  };
  f.onclick = async (e) => {
    const b = e.target.closest('button');
    if (!b) return;
    try {
      if (b.matches('[data-wz-back]')) {
        collect();
        setupWizard(step - 1);
      }
      if (b.matches('[data-wz-skip]')) {
        collect();
        await saveSettings({ ...wizardState, SetupDone: true });
        closeLayer($('modal'));
        toast('Мастер можно запустить снова в разделе «Настройки»');
      }
      if (b.matches('[data-wz-pair]')) {
        collect();
        // The wizard resumes after the device dialog closes.
        pair();
        const resume = () => {
          if ($('modal').open) return setTimeout(resume, 400);
          setupWizard(3);
        };
        setTimeout(resume, 400);
      }
    } catch (err) {
      fail(err);
    }
  };
}

// maybeWizard opens the wizard once on a Main that was not set up yet.
function maybeWizard() {
  if (role !== 'admin' || !data.Settings || data.Settings.SetupDone || sessionStorage.getItem('wizard')) return;
  sessionStorage.setItem('wizard', '1');
  setupWizard(1);
}
