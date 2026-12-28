/* Settings of the cluster, and a wizard for a freshly started Main. */

// settingsDirty is declared in app.js: the settings form keeps unsaved input.

function settingsLede() {
  const s = data.Settings || {};
  return s.PublicURL ? `<code>${esc(s.PublicURL)}</code>` : '';
}

const setSections = [
  ['general', 'settings', 'Общие'],
  ['storage', 'storage', 'Хранилище'],
  ['hosting', 'globe', 'Хостинг'],
  ['integrations', 'git', 'Интеграции'],
  ['security', 'key', 'Безопасность'],
  ['limits', 'overview', 'Пределы'],
  ['system', 'devices', 'Система'],
];
const setTab = () => {
  const t = location.hash.split('/')[1];
  return setSections.some(([id]) => id === t) ? t : 'general';
};
// setRow is one setting: its name and explanation, then the control.
// A short hint is read in place, a long plain one waits behind a button.
const setRow = (label, hint, control, id = '') =>
  `<div class="setRow"><div class="setText"><span class="setName"><label ${id ? `for="${id}"` : ''}>${label}</label>${folds(hint) ? tip(hint) : ''}</span>${note(hint, '')}</div><div class="setControl">${control}</div></div>`;
const unitInput = (id, value, unit, attrs = '') =>
  !unit ? `<input id="${id}" type="number" value="${value}" ${attrs}>` : `<span class="unitInput"><input id="${id}" type="number" value="${value}" ${attrs}><span>${unit}</span></span>`;
const options = (id, list, value) => `<select id="${id}">${list.map(([v, t]) => `<option value="${v}" ${String(v) === String(value) ? 'selected' : ''}>${t}</option>`).join('')}</select>`;
const toggle = (id, on, label) => `<label class="switch"><input type="checkbox" id="${id}" ${on ? 'checked' : ''}><span aria-hidden="true"></span><b class="sr">${label}</b></label>`;

// securityRows is the viewer's own login security: two-step login, access
// tokens and sessions. The owner sees it in the settings, others also on
// their account page.
const securityRows = (sec) =>
  setRow(
    'Двухфакторная аутентификация',
    sec.TwoFactor
      ? `Включён ${new Date(sec.Since * 1000).toLocaleDateString(LOCALE)}. Резервных кодов осталось: ${sec.RecoveryLeft}.`
      : 'Помимо ключа требуется код из приложения-аутентификатора. Для API, WebDAV и командной строки используются токены доступа.',
    sec.TwoFactor
      ? `<span class="btnRow"><span class="badgeState ok">включён</span><button type="button" data-tfa-codes>Новые резервные коды</button><button type="button" class="danger" data-tfa-off>Отключить</button></span>`
      : `<span class="btnRow"><span class="badgeState warn">выключена</span><button type="button" class="primary" data-tfa-on>${icon('key', 16)}Включить</button></span>`,
  ) +
    `<div class="setRow tokRow"><div class="setText"><label>Токены доступа</label><small>Заменяют ключ в командной строке, скриптах, Prometheus и WebDAV при включённом входе с кодом.</small></div><div class="setControl"><button type="button" data-tok-new>${icon('plus', 16)}Создать токен</button></div>${
      sec.Tokens?.length
        ? `<ul class="tokList">${sec.Tokens.map((t) => `<li>${icon('key', 16)}<b>${esc(t.Name)}</b><span class="muted">создан ${new Date(t.Created * 1000).toLocaleDateString(LOCALE)}</span><button type="button" class="ghost danger" data-tok-del="${esc(t.ID)}" data-name="${esc(t.Name)}">Отозвать</button></li>`).join('')}</ul>`
        : ''
    }</div>` +
    setRow(
      'Сеансы панели',
      'Продолжительность сеанса — 12 часов.',
      `<button type="button" data-logout-all>${icon('exit', 16)}Завершить другие сеансы</button>`,
    );

// Limits of the cluster: a name, what it is for, a unit.
const limitFields = [
  ['Queue', 'Задач и частей в очереди', 'Main хранит очередь в памяти: около 2 КБ на запись.', ''],
  ['FileParts', 'Частей у файла', 'Крупные файлы делятся на более крупные части. Большее число частей увеличивает число параллельных запусков и записей в базе данных.', ''],
  ['ProgramMiB', 'Размер программы', 'Архив проекта или модуль WASM одной задачи.', 'МиБ'],
  ['UnpackMiB', 'Размер программы после распаковки', 'Защищает диск устройства от архивов с чрезмерным сжатием.', 'МиБ'],
  ['RepoMiB', 'Архив репозитория', 'Исходный код, загружаемый из GitHub.', 'МиБ'],
  ['BuildMiB', 'Результат сборки проекта', '', 'МиБ'],
  ['ArchiveMiB', 'Архив правила хранения', 'Архив собирается на диске Main перед сохранением.', 'МиБ'],
  ['CheckpointMiB', 'Контрольная точка задачи', '', 'МиБ'],
];
const limitValue = (s, k) => s.Raw?.Limits?.[k] || '';

// How many ways to GitHub there are: asked once each time the settings open.
let gitState = null,
  gitAsked = false;
async function loadGitState() {
  const list = await work('github-connections').catch(() => null);
  const bad = list?.filter((c) => c.Error).length;
  gitState = list && { bad, text: !list.length ? 'Подключения отсутствуют.' : `Подключений:\u00a0${list.length}${bad ? `, с\u00a0ошибкой:\u00a0${bad}` : ''}.` };
  if (view === 'settings') renderSettings();
}
const backupText = (b = {}) =>
  `Зашифрованная копия сохраняется на сервере Main; хранятся 7 последних. ${b.Password ? 'Для восстановления требуется пароль из переменной ORBITA_BACKUP_PASSWORD.' : 'Для восстановления требуется действующий ключ администратора; его следует хранить отдельно от сервера.'}`;
// bucketControl offers the buckets Main may write to, and the one chosen.
const bucketControl = (chosen) => {
  const list = (data.Storage?.S3Targets || []).filter((t) => t.Write || t.Store || t.ID === chosen);
  return list.length ? options('csBackupBucket', [['', 'Не используется'], ...list.map((t) => [t.ID, esc(t.Name)])], chosen) : '<button type="button" data-cs-s3>Подключить S3</button>';
};
function renderSettings() {
  if (!gitAsked) {
    // Opened anew: the row of sections has lost its place while hidden.
    gitAsked = true;
    const nav = document.querySelector('.setNav');
    if (nav) nav._shown = '';
    loadGitState();
  }
  // The form is not rebuilt under the administrator's hands.
  if (settingsDirty && $('clusterForm')) return markSetNav();
  const s = data.Settings || {};
  const sec = mySecurity();
  const md = data.MainDisk;
  const scrub = s.ScrubMinutes || 0;
  const section = (id, title, rows) => `<section class="setSection" id="set-${id}"><header><h2>${title}</h2></header><div class="setRows">${rows}</div></section>`;
  put(
    $('settingsBody'),
    `<div class="setLayout">
<nav class="setNav" aria-label="Разделы настроек">${setSections.map(([id, ic, t]) => `<a href="#settings${id === 'general' ? '' : '/' + id}" data-set-nav="${id}">${icon(ic, 16)}${t}</a>`).join('')}</nav>
<form id="clusterForm" class="setMain">
${section(
  'general',
  'Общие',
  setRow('Название кластера', '', `<input id="csName" maxlength="64" value="${esc(s.Name || '')}" placeholder="Орбита">`, 'csName') +
    setRow(
      'Публичный адрес',
      `Используется при подключении устройств, для webhook GitHub и проверки доменов.${!s.PublicURL && location.protocol === 'https:' ? ` <button type="button" class="link" data-cs-origin>Указать ${esc(location.origin)}</button>` : ''}`,
      `<input id="csURL" value="${esc(s.PublicURL || '')}" placeholder="https://cluster.example.com" autocomplete="off" spellcheck="false">`,
      'csURL',
    ) +
    setRow(
      'Уведомления',
      'Адрес для сообщений об ошибках и отказах: Slack, Discord, Mattermost или <code>https://api.telegram.org/bot…/sendMessage?chat_id=…</code>',
      `<span class="${s.Notify ? 'pair' : 'wide'}"><input id="csNotify" type="url" value="${esc(s.Notify || '')}" placeholder="https://…" autocomplete="off">${s.Notify ? '<button type="button" class="ghost" data-cs-notify>Проверить</button>' : ''}</span>`,
      'csNotify',
    ) +
    setRow(
      'Хранение истории задач',
      'По истечении срока задачи удаляются вместе с результатами. Задачи с расписанием сохраняются.',
      options('csHistory', [[0, 'Без ограничения'], [7, '7 дней'], [30, '30 дней'], [90, '90 дней'], [365, '1 год']], s.HistoryDays || 0),
      'csHistory',
    ) +
    setRow('Хранение журналов запусков', 'Журналы могут удаляться раньше самих задач.', options('csLogDays', [[0, 'Вместе с задачей'], [3, '3 дня'], [7, '7 дней'], [30, '30 дней'], [90, '90 дней']], s.Raw?.LogDays || 0), 'csLogDays') +
    setRow('Журнал одного запуска', 'При превышении сохраняется только начало.', unitInput('csLogMiB', s.Raw?.LogMiB || '', 'МиБ', 'min="1" max="1024" placeholder="8"'), 'csLogMiB') +
    setRow('Автоматическое обновление агентов', 'Выполняется при отсутствии задач: сначала на одном устройстве, через 5 минут успешной работы на остальных поочерёдно. Агенты в Docker обновляются вместе с образом.', toggle('csUpdates', s.AgentUpdates !== false, 'Автоматическое обновление агентов'), 'csUpdates'),
)}
${section(
  'storage',
  'Хранилище',
  setRow('Число копий', 'Копии размещаются на разных компьютерах. Для папки можно задать отдельное значение.', unitInput('csCopies', s.Copies || 2, '', `min="1" max="${s.MaxCopies || 10}"`), 'csCopies') +
    setRow('Площадок для копий', 'Наименьшее число разных площадок. Площадка указывается в настройках устройства.', unitInput('csSites', s.Raw?.SiteSpread || '', '', `min="0" max="${s.MaxCopies || 10}" placeholder="Не учитывать"`), 'csSites') +
    setRow('Число версий файла', 'Прежние версии, сохраняемые при перезаписи. Значение 0 отключает хранение версий.', unitInput('csVersions', s.Versions ?? 10, '', 'min="0" max="100"'), 'csVersions') +
    setRow('Срок хранения в корзине', '', unitInput('csTrash', s.TrashDays || 7, 'дней', 'min="1" max="365"'), 'csTrash') +
    setRow(
      'Размер части файла',
      'Распределённая задача обрабатывает каждую часть отдельным запуском.',
      options('csChunk', [[0, 'Автоматически'], [16, '16 МиБ'], [32, '32 МиБ'], [64, '64 МиБ'], [128, '128 МиБ'], [256, '256 МиБ'], [512, '512 МиБ'], [1024, '1 ГиБ']], s.ChunkMiB || 0),
      'csChunk',
    ) +
    setRow(
      'Проверка целостности',
      'Повреждённые копии восстанавливаются автоматически.',
      `<span class="pair">${options('csScrub', [[10, 'каждые 10 минут'], [30, 'каждые 30 минут'], [60, 'каждый час'], [360, 'каждые 6 часов'], [1440, 'раз в сутки'], [10080, 'раз в неделю'], [-1, 'отключена']], scrub > 0 ? scrub : -1)}${unitInput('csScrubCopies', s.ScrubCopies || 200, 'копий', 'min="1" max="1000000" aria-label="Число копий за одну проверку"')}</span>`,
      'csScrub',
    ),
)}
${section(
  'hosting',
  'Хостинг',
  setRow(
    'Домен проектов',
    `Проекты получают адреса вида <code>имя.домен</code>. Требуется DNS-запись <code>*.домен</code>.${s.EnvDomain ? ` При запуске задан <code>${esc(s.EnvDomain)}</code>.` : ''}`,
    `<input id="csDomain" value="${esc(s.DomainSetting || '')}" placeholder="${esc(s.EnvDomain || 'apps.example.com')}" autocomplete="off" spellcheck="false">`,
    'csDomain',
  ) +
    setRow(
      'Остановка неактивных проектов',
      'Применяется к проектам с включённым режимом ожидания. Первый запрос запускает проект.',
      options('csSleep', [[5, 'через 5 минут'], [15, 'через 15 минут'], [30, 'через 30 минут'], [60, 'через 1 час'], [180, 'через 3 часа'], [1440, 'через сутки']], s.SleepMinutes || 15),
      'csSleep',
    ) +
    `<details class="setDetails"><summary>Настройка адресов и Caddy</summary>${projectAddresses(data.Hosting || {})}</details>`,
)}
${section(
  'integrations',
  'Интеграции',
  setRow('GitHub', `Установка плагинов из приватных репозиториев.${gitState ? ` <span class="${gitState.bad ? 'warnText' : ''}">${gitState.text}</span>` : ''}`, `<a class="button" href="#plugins/github/settings">${icon('git', 16)}Подключения</a>`),
)}
${section(
  'security',
  'Безопасность',
  (role === 'admin' ? securityRows(sec) : '') +
    setRow('Требовать шифрование диска', 'Код выполняется только на устройствах с BitLocker, FileVault или LUKS.', toggle('csCrypt', data.RequireDiskCrypt, 'Требовать шифрование диска'), 'csCrypt'),
)}
${section(
  'limits',
  'Пределы',
  `<p class="hint setNote">При пустом поле действует значение по умолчанию, указанное серым цветом.</p>` +
    limitFields.map(([k, title, text, unit]) => setRow(title, text, unitInput('csLimit' + k, limitValue(s, k), unit, `min="${{ Queue: 1000, FileParts: 16 }[k] || 1}" placeholder="${s.DefaultLimits?.[k] || ''}"`), 'csLimit' + k)).join(''),
)}
<section class="setSection" id="set-system"><header><h2>Система</h2></header><div class="setRows">
${setRow('Резервная копия', 'Содержит состояние кластера и ключ шифрования. Без ключа восстановление данных невозможно.', `<button type="button" data-cs-backup>${icon('download', 16)}Скачать</button>`)}
${setRow('Ежедневная копия', backupText(s.Backup), toggle('csBackups', !s.Raw?.NoBackups, 'Ежедневная копия'), 'csBackups')}
${setRow('Бакет для копий', 'Сохраняет резервные копии при потере сервера Main.', bucketControl(s.Raw?.BackupBucket || ''), 'csBackupBucket')}
${setRow('Мастер первоначальной настройки', '', `<button type="button" data-cs-wizard>Открыть</button>`)}
</div><dl class="facts setFacts">
<dt>Версия</dt><dd>${esc(data.Version || '')}, ${data.InDocker ? 'контейнер Docker' : 'системная служба'}</dd>
<dt>База данных</dt><dd>${esc(s.Database || 'PostgreSQL')}</dd>
${md?.Total ? `<dt>Диск</dt><dd>свободно ${gib(md.Free)} из ${gib(md.Total)}</dd>` : ''}
<dt>Последняя копия</dt><dd>${s.Backup?.At ? `${ago(s.Backup.At)}, ${size(s.Backup.Bytes)}` : 'ещё не создана'}${s.Backup?.Error ? `<div class="warnText">Ошибка последней попытки: ${esc(s.Backup.Error)}.</div>` : ''}</dd>
<dt>Подключение агентов</dt><dd>${s.SharedKey ? '<span class="warnText">допускается общий ключ</span> (переменная CLUSTER_WORKER_TOKEN)' : 'по отдельным ключам и общим токенам'}</dd>
</dl></section>
<div class="saveBar" id="saveBar" hidden><span>Изменения не сохранены</span><button type="button" class="ghost" data-cs-reset>Отменить</button><button class="primary">Сохранить</button></div>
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
        Notify: v('csNotify').trim(),
        Copies: +v('csCopies') || 2,
        TrashDays: +v('csTrash') || 7,
        ChunkMiB: +v('csChunk') || 0,
        Versions: +v('csVersions') === 0 ? -1 : +v('csVersions') || 0,
        ScrubMinutes: +v('csScrub'),
        ScrubCopies: +v('csScrubCopies') || 0,
        HistoryDays: +v('csHistory') || 0,
        LogDays: +v('csLogDays') || 0,
        LogMiB: +v('csLogMiB') || 0,
        SiteSpread: +v('csSites') || 0,
        Domain: v('csDomain').trim(),
        SleepMinutes: +v('csSleep') || 0,
        NoAgentUpdates: !$('csUpdates').checked,
        NoBackups: !$('csBackups').checked,
        BackupBucket: v('csBackupBucket'),
        Limits: Object.fromEntries(limitFields.map(([k]) => [k, +v('csLimit' + k) || 0])),
      }
    : {};
  const next = { Copies: data.Settings?.Copies || 2, TrashDays: data.Settings?.TrashDays || 7, ...raw, ...form, SetupDone: true, ...extra };
  await act('cluster-settings', { Settings: next });
}

function backupDialog() {
  const wizard = !!$('wizardForm');
  formModal(
    'Резервная копия',
    `<form class="grid"><p class="prose">Файл предоставляет доступ ко всем данным кластера. Восстановление зашифрованной копии без пароля невозможно.</p>
<label>Пароль, не менее 12 символов<input id="bkPassword" type="password" minlength="12" required autocomplete="new-password"></label>
<label>Повтор пароля<input id="bkAgain" type="password" required autocomplete="new-password"></label>
<label class="check"><input type="checkbox" id="bkPlain">Скачать без шифрования</label>
<div class="actions"><button class="primary">Скачать</button></div></form>`,
    async () => {
      await downloadBackup($('bkPlain').checked ? '' : $('bkPassword').value);
      closeLayer($('modal'));
    },
  );
  const first = $('bkPassword'),
    again = $('bkAgain');
  // A mistyped password would show only when the copy is needed.
  const same = () => again.setCustomValidity(first.value === again.value ? '' : 'Пароли не совпадают');
  first.oninput = again.oninput = same;
  $('bkPlain').onchange = (e) => {
    for (const el of [first, again]) {
      el.disabled = e.target.checked;
      if (el.disabled) el.value = '';
    }
    same();
  };
  if (wizard) resumeWizard(2);
}
async function downloadBackup(password) {
  const headers = { Authorization: 'Bearer ' + key };
  if (password) headers['X-Orbita-Backup-Password'] = btoa(String.fromCharCode(...new TextEncoder().encode(password)));
  const r = await fetch('/backup', { headers });
  if (!r.ok) throw Error((await r.text()).slice(0, 200) || 'Резервная копия недоступна');
  const a = document.createElement('a');
  a.href = URL.createObjectURL(await r.blob());
  a.download = `orbita-backup-${new Date().toISOString().slice(0, 10)}.${password ? 'backup' : 'json'}`;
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
// A wrong value may be in a section that is not shown.
let invalidShown = false;
document.addEventListener(
  'invalid',
  (e) => {
    const box = e.target.closest?.('#clusterForm .setSection[hidden]');
    if (!box || invalidShown) return;
    // The browser cannot point at a field of a closed tab: open it, then ask again.
    invalidShown = true;
    go('settings/' + box.id.slice(4));
    setTimeout(() => {
      e.target.reportValidity();
      invalidShown = false;
    }, 60);
  },
  true,
);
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
  const b = e.target.closest('[data-cs-s3],[data-cs-notify],[data-cs-origin],[data-cs-backup],[data-cs-wizard],[data-cs-reset]');
  if (!b) return;
  try {
    if (b.matches('[data-cs-notify]')) {
      await act('notify-test');
      toast('Сообщение отправлено');
    }
    if (b.matches('[data-cs-origin]')) {
      $('csURL').value = location.origin;
      markDirty();
    }
    if (b.matches('[data-cs-backup]')) backupDialog();
    if (b.matches('[data-cs-s3]')) {
      fsState.section = 'place';
      location.hash = '#storage';
    }
    if (b.matches('[data-cs-wizard]')) setupWizard(1);
    if (b.matches('[data-cs-reset]')) {
      settingsDirty = false;
      renderSettings();
    }
  } catch (err) {
    fail(err);
  }
});
// useSession switches the panel to a new session token.
function useSession(token) {
  if (!token) return;
  key = token;
  sessionStorage.setItem('admin', key);
}
const recoveryList = (codes) =>
  `<p class="hint">Коды предназначены для входа при недоступности телефона, каждый действует однократно. Сохраните их в надёжном месте: повторно они не отображаются.</p><pre id="tfaCodes" class="secret codes">${esc(codes.join('\n'))}</pre><div class="actions"><button type="button" data-copy="tfaCodes">${icon('copy', 16)}Скопировать</button><button type="button" class="primary" data-close-modal>Готово</button></div>`;
const codeInput = (id, label = 'Код из приложения') =>
  `<label>${label}<input id="${id}" class="otp" inputmode="numeric" autocomplete="one-time-code" maxlength="11" required placeholder="000000" spellcheck="false"></label>`;

async function tfaSetup() {
  const s = await api('auth/setup');
  formModal(
    'Двухфакторная аутентификация',
    `<form class="grid tfa"><div class="tfaPair"><div class="qr" role="img" aria-label="QR-код для приложения-аутентификатора">${s.QR}</div>
<ol class="tfaSteps"><li><b>Отсканируйте QR-код</b><span>в приложении-аутентификаторе: Google Authenticator, Яндекс Ключ, Microsoft Authenticator, Aegis и других.</span></li>
<li><b>Или введите ключ вручную</b><span class="keyline"><pre id="tfaSecret" class="secret">${esc(s.Secret)}</pre><button type="button" class="ghost icon" data-copy="tfaSecret" title="Скопировать ключ" aria-label="Скопировать ключ">${icon('copy', 16)}</button></span></li>
<li><b>Подтвердите кодом</b>${codeInput('tfaCode', '<span class="sr">Код из приложения</span>')}</li></ol></div>
<p class="hint">После включения ключ без кода не принимается. Для скриптов и командной строки создайте токены доступа.</p>
<div class="actions"><button type="button" class="ghost" data-close-modal>Отмена</button><button class="primary">Включить</button></div></form>`,
    async () => {
      const out = await api('auth/enable', { Code: $('tfaCode').value });
      useSession(out.Token);
      modal('Резервные коды', recoveryList(out.Recovery));
      toast('Вход с кодом включён');
    },
  );
  $('tfaCode').focus();
}

const securityActions = {
  tfaOn: tfaSetup,
  tfaOff: () =>
    formModal(
      'Отключить вход с кодом?',
      `<form class="grid"><p>Ключ вновь действует без кода. Токены доступа сохранятся.</p>${codeInput('tfaOffCode', 'Код из приложения или резервный код')}<div class="actions"><button type="button" class="ghost" data-close-modal>Отмена</button><button class="danger">Отключить</button></div></form>`,
      async () => {
        await api('auth/disable', { Code: $('tfaOffCode').value });
        closeLayer($('modal'));
        toast('Вход с кодом отключён');
      },
    ),
  tfaCodes: () =>
    formModal(
      'Новые резервные коды',
      `<form class="grid"><p>Прежние резервные коды прекратят действовать.</p>${codeInput('tfaNewCode')}<div class="actions"><button type="button" class="ghost" data-close-modal>Отмена</button><button class="primary">Выпустить</button></div></form>`,
      async () => {
        const out = await api('auth/recovery', { Code: $('tfaNewCode').value });
        modal('Резервные коды', recoveryList(out.Recovery));
      },
    ),
  tokNew: () =>
    formModal(
      'Токен доступа',
      `<form class="grid"><label>Название<input id="tokName" maxlength="64" required placeholder="Например: резервное копирование"></label><div class="actions"><button class="primary">Создать</button></div></form>`,
      async () => {
        const t = await api('auth/token-create', { Name: $('tokName').value.trim() });
        modal(
          'Токен создан',
          `<p class="hint">Токен отображается однократно и используется вместо ключа.</p><div class="keyline"><pre id="tokValue" class="secret">${esc(t.Token)}</pre><button type="button" class="ghost icon" data-copy="tokValue" title="Скопировать токен" aria-label="Скопировать токен">${icon('copy', 16)}</button></div>
<h3>Командная строка</h3><pre class="secret">${esc(`CLUSTER_ADMIN_TOKEN=${t.Token} cluster storage ls -server ${location.origin}`)}</pre>
<div class="actions"><button type="button" class="primary" data-close-modal>Готово</button></div>`,
        );
      },
    ),
  async tokDel(b) {
    if (!(await ask(`Отозвать токен «${b.dataset.name}»?`, 'Программы, использующие этот токен, потеряют доступ.', 'Отозвать'))) return;
    await api('auth/token-delete', { ID: b.dataset.tokDel });
    toast('Токен отозван');
  },
  async logoutAll() {
    if (!(await ask('Выйти на всех устройствах?', 'Сеансы панели в других браузерах завершатся. Токены доступа продолжат действовать.', 'Выйти'))) return;
    const out = await api('auth/logout-all');
    useSession(out.Token);
    toast('Остальные сеансы завершены');
  },
};
document.addEventListener('click', async (e) => {
  if (e.target.closest('#modal [data-close-modal]')) return closeLayer($('modal'));
  const b = e.target.closest('[data-tfa-on],[data-tfa-off],[data-tfa-codes],[data-tok-new],[data-tok-del],[data-logout-all]');
  if (!b) return;
  e.preventDefault();
  const name = Object.keys(b.dataset).find((k) => securityActions[k]);
  try {
    await securityActions[name](b);
  } catch (err) {
    fail(err);
  }
});

// markSetNav shows one section at a time. The others stay in the form, so
// changes made in several sections are saved together.
function markSetNav() {
  const current = setTab();
  for (const [id] of setSections) if ($('set-' + id)) $('set-' + id).hidden = id !== current;
  document.querySelectorAll('[data-set-nav]').forEach((a) => (a.dataset.setNav === current ? a.setAttribute('aria-current', 'page') : a.removeAttribute('aria-current')));
  // On a phone the sections are a row that scrolls: the chosen one is shown.
  const nav = document.querySelector('.setNav'),
    link = nav?.querySelector('[aria-current]');
  if (link && nav._shown !== current) {
    nav._shown = current;
    nav.scrollLeft = link.offsetLeft - nav.offsetLeft - 16;
  }
}

/* First-run wizard */

const wizardSteps = ['Кластер', 'Хранилище', 'Устройства', 'Готово'];
const wizardHead = (n) =>
  `<ol class="steps">${wizardSteps.map((t, i) => `<li class="${i + 1 < n ? 'done' : i + 1 === n ? 'now' : ''}"><span>${i + 1 < n ? icon('check', 14) : i + 1}</span><b>${t}</b></li>`).join('')}</ol>`;
// wizardState keeps answers between steps.
const wizardState = {};

// resumeWizard brings the wizard back after the dialog that took its place.
function resumeWizard(step) {
  const wait = () => ($('modal').open ? setTimeout(wait, 400) : setupWizard(step));
  setTimeout(wait, 400);
}
function setupWizard(step) {
  const s = { ...(data.Settings || {}), ...wizardState };
  const https = location.protocol === 'https:';
  const steps = {
    1: `<p class="hint">Параметры можно изменить позднее в разделе «Настройки».</p>
<label>Название кластера<input id="wzName" maxlength="64" value="${esc(s.Name || '')}" placeholder="Орбита"></label>
<label>${titled('Публичный адрес Main', 'Используется при подключении устройств и для webhook GitHub. При локальном использовании не заполняется.')}<input id="wzURL" value="${esc(s.PublicURL || (https ? location.origin : ''))}" placeholder="https://cluster.example.com" autocomplete="off" spellcheck="false"></label>`,
    2: `<div class="cols"><label>${titled('Копий каждого файла', 'Копии размещаются на разных компьютерах. Рекомендуемое значение — 2.')}<input id="wzCopies" type="number" min="1" max="${s.MaxCopies || 10}" value="${s.Copies || 2}"></label><label>Корзина, дней<input id="wzTrash" type="number" min="1" max="365" value="${s.TrashDays || 7}"></label></div>
<div class="wzNote">${icon('key', 18)}<div><b>Данные шифруются автоматически</b><span>Ключ шифрования хранится в состоянии Main. Скачайте резервную копию и храните её отдельно от сервера: без неё восстановление зашифрованных данных невозможно.</span><button type="button" data-cs-backup>${icon('download', 16)}Скачать резервную копию</button></div></div>`,
    3: `<p>Устройства выполняют задачи, хранят файлы и размещают проекты.</p>
<div class="wzDevices">${
      data.Nodes.length
        ? data.Nodes.map((n) => `<div><i class="dot idle"></i><b>${esc(n.Name)}</b><span class="muted">${n.Total.CPU} CPU, ${mib(n.Total.MiB)}</span></div>`).join('')
        : '<p class="muted">Устройства не подключены.</p>'
    }</div>
<div class="row"><button type="button" class="primary" data-wz-pair>${icon('link', 16)}Подключить устройство</button></div>`,
    4: `<div class="wzDone">${icon('check', 28)}<b>Кластер готов к работе</b><span>${data.Nodes.length ? `Подключено устройств: ${data.Nodes.length}.` : 'Устройство подключается позднее кнопкой «Подключить устройство».'} Запустите первую задачу или загрузите файлы в хранилище.</span></div>`,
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
        toast('Мастер доступен в разделе «Настройки», вкладка «Система»');
      }
      if (b.matches('[data-cs-backup]')) collect(); // its dialog brings the wizard back
      if (b.matches('[data-wz-pair]')) {
        collect();
        pair();
        resumeWizard(3);
      }
    } catch (err) {
      fail(err);
    }
  };
}

// maybeWizard opens the wizard once on a Main that was not set up yet.
function maybeWizard() {
  // Never over another window, e.g. recovery codes that are shown once.
  if (!me().Owner || $('modal').open || !data.Settings || data.Settings.SetupDone || sessionStorage.getItem('wizard')) return;
  sessionStorage.setItem('wizard', '1');
  setupWizard(1);
}
