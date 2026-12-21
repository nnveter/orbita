/* Settings of the cluster, and a wizard for a freshly started Main. */

// settingsDirty is declared in app.js: the settings form keeps unsaved input.

function settingsLede() {
  const s = data.Settings || {};
  return `${esc(s.Name || 'Орбита')}${s.PublicURL ? `, <code>${esc(s.PublicURL)}</code>` : ''}. Версия ${esc(data.Version || '')}.`;
}

function renderSettings() {
  // The form is not rebuilt under the administrator's hands.
  if (settingsDirty && $('clusterForm')) return;
  const s = data.Settings || {};
  const md = data.MainDisk;
  put(
    $('settingsBody'),
    `<form id="clusterForm" class="setGrid">
<section class="setCard"><h3>${icon('globe', 18)}Кластер</h3>
<label>Название<input id="csName" maxlength="64" value="${esc(s.Name || '')}" placeholder="Орбита"></label>
<label>Публичный адрес Main<input id="csURL" value="${esc(s.PublicURL || '')}" placeholder="https://cluster.example.com" autocomplete="off" spellcheck="false"></label>
<p class="hint">Для webhook GitHub, ссылок в статусах коммитов и проверки DNS доменов.${!s.PublicURL && location.protocol === 'https:' ? ` <button type="button" class="link" data-cs-origin>Подставить ${esc(location.origin)}</button>` : ''}</p>
</section>
<section class="setCard"><h3>${icon('storage', 18)}Хранилище</h3>
<div class="cols"><label>Копий по умолчанию<input id="csCopies" type="number" min="1" max="${s.MaxCopies || 10}" value="${s.Copies || 2}"></label><label>Корзина, дней<input id="csTrash" type="number" min="1" max="365" value="${s.TrashDays || 7}"></label></div>
<p class="hint">Копии одного куска размещаются на разных компьютерах; папка может задать своё число копий.</p>
</section>
<section class="setCard"><h3>${icon('key', 18)}Безопасность</h3>
<label class="check"><input type="checkbox" id="csCrypt" ${data.RequireDiskCrypt ? 'checked' : ''}>Запускать код только на устройствах с зашифрованным диском</label>
<p class="hint">Файлы и код в хранилище зашифрованы всегда, у каждого куска свой ключ. Шифрование диска устройства (BitLocker, FileVault, LUKS) защищает код, пока он выполняется.</p>
<div class="row"><button type="button" data-cs-backup>${icon('download', 16)}Скачать резервную копию</button></div>
<p class="hint">Копия содержит состояние Main и ключ шифрования хранилища: без неё зашифрованные данные не восстановить после потери Main. Храните её отдельно от сервера.</p>
</section>
<div class="setActions"><button type="button" class="ghost" data-cs-wizard>Мастер настройки</button><button class="primary">Сохранить</button></div>
</form>
<section class="setCard wide"><h3>${icon('rocket', 18)}Адреса проектов</h3>${projectAddresses(data.Hosting || {})}</section>
<section class="setCard wide"><h3>${icon('settings', 18)}О системе</h3><dl class="facts">
<dt>Версия</dt><dd>${esc(data.Version || '')}</dd>
<dt>Файл состояния</dt><dd><code>${esc(s.State || '')}</code></dd>
${md?.Total ? `<dt>Диск Main</dt><dd>свободно ${gib(md.Free)} из ${gib(md.Total)}</dd>` : ''}
<dt>Работает</dt><dd>${data.InDocker ? 'в контейнере Docker' : 'как программа на сервере'}</dd>
</dl></section>`,
  );
}

async function saveSettings(extra = {}) {
  const s = data.Settings || {};
  const next = {
    Name: $('csName')?.value.trim() ?? s.Name ?? '',
    PublicURL: $('csURL')?.value.trim() ?? s.PublicURL ?? '',
    Copies: +($('csCopies')?.value || s.Copies || 2),
    TrashDays: +($('csTrash')?.value || s.TrashDays || 7),
    SetupDone: true,
    ...extra,
  };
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

document.addEventListener('input', (e) => {
  if (e.target.closest?.('#clusterForm')) settingsDirty = true;
});
document.addEventListener('submit', async (e) => {
  if (e.target.id !== 'clusterForm') return;
  e.preventDefault();
  try {
    await saveSettings();
    if ($('csCrypt').checked !== !!data.RequireDiskCrypt) await api('hosting/admin', { Action: 'require-disk-crypt', Shared: $('csCrypt').checked });
    settingsDirty = false;
    toast('Настройки сохранены');
  } catch (err) {
    fail(err);
  }
});
document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-cs-origin],[data-cs-backup],[data-cs-wizard]');
  if (!b) return;
  try {
    if (b.matches('[data-cs-origin]')) {
      $('csURL').value = location.origin;
      settingsDirty = true;
    }
    if (b.matches('[data-cs-backup]')) await downloadBackup();
    if (b.matches('[data-cs-wizard]')) setupWizard(1);
  } catch (err) {
    fail(err);
  }
});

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
