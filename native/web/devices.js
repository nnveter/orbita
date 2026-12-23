/* Devices: one list and one side panel. Everything about a device is in the
   panel: its state, its part in hosting, storage and the exchange, settings. */

const hostOf = (n) => (hs().Hosts || []).find((h) => h.Name === n.Name);
const abilities = (n) =>
  [
    [n.Code, 'код'],
    [n.Builders?.length, 'Docker'],
    [n.GPU, 'видеокарта'],
    [n.Hosting, 'хостинг'],
    [n.DiskMiB && !storeState(storeOf(n.Name)), 'хранение'],
    [n.Peer && !peerState(n).closed, 'обмен'],
    [n.Profiles?.length, 'профили'],
  ]
    .filter(([on]) => on)
    .map(([, t]) => t)
    .join(', ');
// flags are deviations only: a device in order has none.
function flags(n) {
  const out = [];
  const store = storeState(storeOf(n.Name));
  if (store) out.push(statusTag(store));
  if (peerState(n)?.closed) out.push(peerTag(peerState(n)));
  if (outdated(n)) out.push(statusTag(autoUpdates(n) ? { tone: 'plain', text: 'Ожидает обновления', title: 'Агент обновится после завершения задач' } : { tone: 'warn', text: 'Агент устарел', title: n.NoUpdate || 'Требуется повторный запуск установщика' }));
  return out.join('');
}

// videoText: the card in one line, whether tasks may use it or not.
function videoText(n) {
  if (!n.GPU && !n.GPUFound) return 'без видеокарты';
  if (!n.GPU) return 'видеокарта отключена';
  return n.GPUMiB ? `${mib(n.GPUUsedMiB)} / ${mib(videoOf(n))} видео` : 'видеокарта';
}
// configureDevice changes a few settings of a device and keeps the rest.
const configureDevice = (name, change) => act('configure', { Name: name, Agent: { ...(data.Agents?.[name] || {}), ...change } });
// diskFields are shared by the device card and the placement of the storage.
const wholeGiB = (m) => (m ? Math.max(1, Math.round(m / 1024)) : '');
function diskRows(n, s) {
  const cap = n.CapacityDiskMiB ? Math.floor(n.CapacityDiskMiB / 1024) : 0;
  const all = Math.round((n.DiskMiB || 0) / 1024);
  return (
    setRow('Диск', cap ? `Общий для задач, проектов и хранилища, не более ${cap} ГиБ.` : 'Сведения отсутствуют, требуется обновление агента.', unitInput('aDisk', wholeGiB(s.DiskMiB), 'ГиБ', `min="1" step="1" ${cap ? `max="${cap}"` : 'disabled'} placeholder="${all}"`), 'aDisk') +
    (storeOf(n.Name) ? setRow('Из них для хранилища', 'При уменьшении размещённые данные сохраняются, новые не записываются.', unitInput('aStore', wholeGiB(s.StorageMiB), 'ГиБ', `min="1" step="1" ${cap ? `max="${cap}"` : ''} placeholder="Без ограничения"`), 'aStore') : '')
  );
}
const readDisk = () => ({ DiskMiB: (+$('aDisk')?.value || 0) * 1024, ...($('aStore') ? { StorageMiB: (+$('aStore').value || 0) * 1024 } : {}) });

function lane(n, groups, full) {
  const who = `<div class="who" title="${esc(n.Name)}"><b><i class="dot ${nodeState(n)}"></i><span>${esc(n.Name)}</span></b><div class="sub"><small>${esc(osName(n.OS))}, ${stateText(n)}${full && n.Shared ? ', для пользователей' : ''}</small>${full ? '' : groupTag(n, groups)}</div></div>`;
  const nums = `<div class="nums"><b>${nf(n.UsedCPU)} / ${n.Total.CPU} CPU</b><span>${mib(n.UsedMiB)} / ${mib(n.Total.MiB)} ОЗУ</span></div>
<div class="nums disk"><b>${n.DiskMiB ? `${gib(n.DiskHeld || 0)} / ${gib(n.DiskMiB)} диск` : '<span>диск не используется</span>'}</b><span>${videoText(n)}</span></div>`;
  const extra = full
    ? `<div class="able"><span>${abilities(n) || 'только WebAssembly'}</span>${flags(n)}</div>
<button class="ghost icon" data-do="${n.Paused ? 'resume' : 'pause'}" data-name="${esc(n.Name)}" data-focus="p-${esc(n.Name)}" title="${n.Paused ? 'Возобновить назначение задач' : 'Приостановить назначение задач'}" aria-label="${n.Paused ? 'Возобновить' : 'Приостановить'}">${icon(n.Paused ? 'play' : 'pause', 16)}</button>`
    : '';
  return `<div class="lane" data-node="${esc(n.Name)}" role="button" tabindex="0" data-focus="lane-${esc(n.Name)}" aria-label="${esc(n.Name)}">${who}${meters(n)}${nums}${extra}</div>`;
}
const noDevices = `<div class="empty"><p>Устройства не подключены.</p><p><button class="link" data-pair>Подключить устройство</button></p></div>`;
function lanes(ns) {
  if (!ns.length) return noDevices;
  const groups = machineGroups();
  const place = (n) => groups.findIndex((g) => g.key === n.Machine) + 1 || groups.length + 1;
  return ns
    .toSorted((a, b) => place(a) - place(b))
    .map((n) => lane(n, groups, false))
    .join('');
}

function renderNodes() {
  const groups = machineGroups();
  const single = data.Nodes.filter((n) => !groups.some((g) => g.key === n.Machine));
  put(
    $('nodeList'),
    data.Nodes.length
      ? groups
          .map(
            (g) => `<div class="laneGroup" style="--h:${g.hue}"><div><b>${esc(g.name)}</b><small>${groupSummary(g)}</small>${groupStatuses(g).filter((s) => s.kind).map(statusTag).join('')}</div>${groupOps(g)}</div>${g.nodes.map((n) => lane(n, groups, true)).join('')}`,
          )
          .join('') +
          (groups.length && single.length ? '<div class="laneGroup plain"><div><b>Отдельные компьютеры</b></div></div>' : '') +
          single.map((n) => lane(n, groups, true)).join('')
      : noDevices,
  );
  for (const c of document.querySelectorAll('[data-gshare]')) c.indeterminate = c.dataset.mixed === '1';
  const keys = data.Keys.map((k) => ({ ic: 'key', name: k, text: data.Nodes.some((n) => n.Name === k) ? 'в сети' : 'не в сети', op: 'revoke' })).concat(
    (data.JoinTokens || []).map((t) => {
      const devices = t.Devices || [];
      return { ic: 'users', name: t.Name, text: `общий токен, ${devices.length ? `в сети ${devices.filter((d) => data.Nodes.some((n) => n.Name === d)).length} из ${devices.length}` : 'не использован'}`, op: 'join-revoke', title: devices.join(', ') };
    }),
  );
  $('keyBlock').hidden = !keys.length;
  put(
    $('keyList'),
    keys.map((k) => `<div class="key" title="${esc(k.title || '')}">${icon(k.ic)}<b>${esc(k.name)}</b><span>${k.text}</span><button class="ghost danger" data-do="${k.op}" data-name="${esc(k.name)}">Отозвать</button></div>`).join(''),
  );
}

/* The panel */
const deviceTabs = (n, tab) =>
  !may('devices.configure') ? '' : `<div class="sheetTabs" role="tablist"><button role="tab" aria-selected="${tab === 'state'}" data-node="${esc(n.Name)}">Состояние</button><button role="tab" aria-selected="${tab === 'settings'}" data-agent-settings="${esc(n.Name)}">Настройки</button></div>`;

function hostFact(n) {
  const h = hostOf(n);
  if (!n.Hosting) return n.CanHosting ? 'отключён' : null;
  if (!h) return may('hosting.view') ? 'устанавливается соединение' : 'включён';
  const way = h.Route === 'direct' ? `прямое соединение ${esc(h.Direct)}, ${h.DirectMS} мс` : h.Route === 'tunnel' ? `через туннель, ${h.TunnelMS} мс${h.Listen ? `; порт ${h.Listen} недоступен` : ''}` : 'устанавливается соединение';
  return `${count(h.Replicas, 'копия', 'копии', 'копий')} проектов, ${way}${h.Builders?.length ? `. Сборка: ${h.Builders.map((b) => builderNames[b] || b).join(', ')}` : ''}`;
}
function storeFact(n) {
  const d = storeOf(n.Name);
  if (!d) return null;
  const s = storeState(d);
  return `${gib(d.StoredMiB)}, ${count(d.Files, 'файл', 'файла', 'файлов')}${s ? ` ${statusTag(s)}` : ''}`;
}
// removalOf: how to take the agent off the device, for one installed by command.
function removalOf(n) {
  if (!may('devices.connect') || n.OS === 'browser') return '';
  const os = /контейнере/.test(n.NoUpdate || '') ? 'docker' : n.OS;
  return `<details class="more"><summary>Удаление агента с устройства</summary><p class="hint">Для агента, установленного командой из панели; выполняется на устройстве. ${removeNote(os)}</p>${cmdBox('nodeRemove', removeCommand(os, n.Name))}</details>`;
}
function nodeState_(n) {
  const tasks = (n.Tasks || [])
    .map((t) => `<div><b><span class="dot tint" style="display:inline-block;margin-right:8px;--h:${hue(t.ID)}"></span>${esc(t.Name || 'Задача')}</b><span>${t.CPU} CPU, ${mib(t.MiB)}${t.Parts > 1 ? ', частей ' + t.Parts : ''}</span></div>`)
    .join('');
  const facts = [
    ['Возможности', abilities(n) || 'только WebAssembly'],
    ['Хостинг', hostFact(n)],
    edgeOf(n.Name) ? ['Шлюз', `${esc(edgeOf(n.Name).Host)} ${edgeWord(n.Name)} <button class="link" data-net="gateway-steps" data-name="${esc(n.Name)}">Подробности</button>`] : null,
    ['Хранение', storeFact(n)],
    ['Компьютер', `${groupTag(n)} ${esc(machineText(n))}`],
    ['Шифрование диска', { on: 'включено', off: '<span class="warnText">отключено</span>' }[n.DiskCrypt] || 'не определено'],
    n.Profiles?.length ? ['Профили', esc(n.Profiles.join(', '))] : null,
    n.Labels?.length ? ['Метки', esc(n.Labels.join(', '))] : null,
    ['Агент', `${esc(n.Version || 'до 1.3')}${outdated(n) ? (autoUpdates(n) ? ', обновится после завершения задач' : `, <span class="warnText">требуется обновление</span>`) : ''}`],
  ].filter((f) => f && f[1]);
  return `${deviceResources(n)}
<dl class="facts">${facts.map(([k, v]) => `<dt>${k}</dt><dd>${v}</dd>`).join('')}${peerFacts(n)}</dl>
${tasks ? `<h3>Выполняется</h3><div class="byWorker">${tasks}</div>` : ''}
${removalOf(n)}
<div class="actions">${may('settings.manage') && gatewayable(n) ? `<button data-net="gateway" data-name="${esc(n.Name)}">${icon('globe', 16)}Сделать шлюзом</button>` : ''}<button data-history="${esc(n.Name)}">${icon('tasks', 16)}Задачи</button><button class="primary" data-create="${esc(n.Name)}">${icon('plus', 16)}Новая задача</button></div>`;
}
function openNode(name, keep = false, tab = 'state') {
  const n = data.Nodes.find((x) => x.Name === name);
  if (!n) return toast('Устройство не в сети');
  const head = `<div class="sheetHead"><span class="state ${n.Paused ? 'pending' : n.Running ? 'running' : 'done'}">${n.Paused ? 'Приостановлено' : n.Running ? 'Выполняет задачи' : 'Свободно'}</span><span>${esc(osName(n.OS))}</span></div>${deviceTabs(n, tab)}`;
  const html = head + (tab === 'settings' ? deviceForm(n) : nodeState_(n));
  if (keep) {
    // What was unfolded stays so when the figures change.
    const open = $('sheetBody').querySelector('details.more')?.open;
    put($('sheetBody'), html);
    const more = $('sheetBody').querySelector('details.more');
    if (more && open) more.open = true;
    return;
  }
  $('sheetBody')._html = html;
  sheet(n.Name, html, { type: 'node', id: name, tab });
  if (tab === 'settings') bindDeviceForm(n);
}
const agentSettings = (name) => (data.Nodes.some((x) => x.Name === name) ? openNode(name, false, 'settings') : toast('Устройство не в сети. Изменение настроек станет доступно после подключения'));

function settingsState(n) {
  const s = data.Agents?.[n.Name];
  return !s?.Rev ? '' : n.ConfigRev === s.Rev ? 'Параметры изменены в панели и применены.' : 'Параметры применяются.';
}
function deviceForm(n) {
  const s = data.Agents?.[n.Name] || {};
  const cap = n.Capacity || n.Total;
  const gb = (m) => Math.round((m / 1024) * 100) / 100;
  const d = storeOf(n.Name);
  // What the device cannot do is named with the way to change it.
  const ability = (id, title, can, cur, hint, why, usual) => {
    if (can) return setRow(title, hint, triSwitch(id, cur || '', true, usual));
    return setRow(title, why, '<span class="muted">Недоступно</span>');
  };
  const browser = n.OS === 'browser';
  // The owner of the device decides when connecting it; the panel cannot go past that.
  const allowBy = (flag) => (browser ? 'Агент в браузере выполняет только WebAssembly, поиск текста и расчёт π.' : `Разрешается при подключении устройства (параметр <code>${flag}</code>).`);
  const rows = [
    ability('aCode', 'Собственный код', n.CanCode, s.Code, 'Программы, скрипты, сборка проектов.', allowBy('-allow-code')),
    ability('aHosting', 'Хостинг', n.CanHosting, s.Hosting, 'При отключении копии проектов переносятся на другие устройства.', allowBy('-allow-hosting')),
    ability('aGPU', 'Видеокарта', !!n.GPUName, s.GPU, esc(n.GPUName || '') + (n.GPUMiB ? ', ' + mib(n.GPUMiB) : ''), n.GPUFound ? `${esc(n.GPUFound)}. ${allowBy('-gpu')}` : browser ? allowBy() : ['darwin', 'android'].includes(n.OS) ? 'Поддерживаются только видеокарты NVIDIA в Windows и Linux.' : 'Видеокарта NVIDIA не обнаружена.'),
    ability('aPeer', 'Прямой обмен', canExchange(n), s.Peer, `Приём данных других устройств через TCP-порт ${n.PeerPort || 8791}.`, browser ? allowBy() : 'Требуется агент 1.8 с доступом к диску.', 'Как в кластере'),
    browser ? '' : setRow('Контейнеры Docker', n.Builders?.length ? 'Образы задач и сборка проектов. Управляется параметром «Собственный код».' : n.OS === 'android' ? 'На Android контейнеры не запускаются.' : /контейнере/.test(n.NoUpdate || '') ? 'Агент в контейнере не запускает другие контейнеры.' : allowBy('-allow-docker'), `<span class="${n.Builders?.length ? 'okText' : 'muted'}">${n.Builders?.length ? 'Доступны' : 'Недоступно'}</span>`),
  ].join('');
  const vram = Math.ceil((n.GPUMiB || 0) / 1024);
  return `<form id="agentForm" class="devSet">
${settingsState(n) ? `<p class="hint">${settingsState(n)}</p>` : ''}
<section class="setSection"><header><h2>Участие в работе</h2></header><div class="setRows">
${may('devices.pause') ? setRow('Приём задач', 'При отключении текущие задачи завершаются, новые не назначаются.', toggle('aActive', !n.Paused, 'Приём задач'), 'aActive') : ''}
${setRow('Одновременных задач', 'Наибольшее число запусков на устройстве, от 1 до 32.', unitInput('aTasks', s.MaxTasks || '', 'шт.', 'min="1" max="32" step="1" placeholder="Без ограничения"'), 'aTasks')}
${setRow('Доступ пользователей', 'Задачи, проекты и файлы приглашённых пользователей.', toggle('aShared', n.Shared, 'Доступ пользователей'), 'aShared')}
${d && may('storage.manage') ? setRow('Хранение данных', d.Draining || d.Maintenance ? storeState(d).title + '.' : `Размещено ${gib(d.StoredMiB)}.`, `<span class="btnRow">${holderButton(n.Name, d.Draining, d.Maintenance)}</span>`) : ''}
</div></section>
<section class="setSection"><header><h2>Ресурсы</h2><p>При пустом поле действует значение, указанное в нём серым цветом.</p></header><div class="setRows">
${setRow('Процессор', `Не более ${cap.CPU}.`, unitInput('aCPU', s.CPU || '', 'CPU', `min="1" max="${cap.CPU}" placeholder="${n.Total.CPU}"`), 'aCPU')}
${setRow('Память', `Не более ${mib(cap.MiB)}.`, unitInput('aMiB', s.MiB ? gb(s.MiB) : '', 'ГиБ', `min="0.125" step="0.125" max="${gb(cap.MiB)}" placeholder="${gb(n.Total.MiB)}"`), 'aMiB')}
${browser ? '' : diskRows(n, s)}
${n.GPUName && n.GPUMiB ? setRow('Видеопамять', `${esc(n.GPUName)}, не более ${mib(n.GPUMiB)}. При заданном лимите задачи, занимающие видеокарту целиком, не назначаются.`, unitInput('aVideo', s.GPUMiB ? gb(s.GPUMiB) : '', 'ГиБ', `min="0.5" step="0.5" max="${vram}" placeholder="${vram}"`), 'aVideo') : ''}
</div></section>
<section class="setSection"><header><h2>Возможности</h2></header><div class="setRows">${rows}</div></section>
<section class="setSection"><header><h2>Размещение</h2></header><div class="setRows">
${setRow('Компьютер', 'Общее название для агентов одного компьютера, если оно не определено автоматически.', `<input id="aMachine" maxlength="64" value="${esc(s.Machine || '')}" placeholder="Автоматически" autocomplete="off">`, 'aMachine')}
${setRow('Метки', 'Ограничивают выбор устройства для задач с такими же метками.', `<input id="aLabels" value="${esc((s.Labels || []).join(', '))}" placeholder="ssd, fast-net" autocomplete="off">`, 'aLabels')}
</div></section>
<div class="devActions">${n.Profiles?.length ? `<button type="button" class="ghost" data-agent-action="reload-profiles">Обновить профили</button>` : ''}<button type="button" class="ghost" data-agent-action="configure-reset">Параметры запуска</button><span class="grow"></span><button class="primary">Сохранить</button></div></form>`;
}
function bindDeviceForm(n) {
  const f = $('agentForm'),
    name = n.Name;
  const done = (text) => {
    toast(text);
    // The next state carries the new values; show them in the same place.
    setTimeout(() => sheetState?.id === name && sheetState.tab === 'settings' && !sheetState.dirty && openNode(name, false, 'settings'), 1200);
  };
  const pick = (id) => f.querySelector(`input[name=${id}]:checked`)?.value || '';
  f.oninput = () => sheetState && (sheetState.dirty = true);
  f.onsubmit = async (e) => {
    e.preventDefault();
    try {
      if ($('aActive') && $('aActive').checked === !!n.Paused) await act(n.Paused ? 'resume' : 'pause', { Name: name });
      if ($('aShared').checked !== !!n.Shared) await api('hosting/admin', { Action: 'share', Name: name, Shared: $('aShared').checked });
      const old = data.Agents?.[name] || {};
      await act('configure', {
        Name: name,
        Agent: {
          ...old,
          CPU: +$('aCPU').value || 0,
          MiB: $('aMiB').value ? Math.round(+$('aMiB').value * 1024) : 0,
          ...readDisk(),
          GPUMiB: $('aVideo') ? Math.round((+$('aVideo').value || 0) * 1024) : old.GPUMiB || 0,
          MaxTasks: +$('aTasks').value || 0,
          Code: n.CanCode ? pick('aCode') : old.Code || '',
          Hosting: n.CanHosting ? pick('aHosting') : old.Hosting || '',
          GPU: n.GPUName ? pick('aGPU') : old.GPU || '',
          Peer: canExchange(n) ? pick('aPeer') : old.Peer || '',
          Machine: $('aMachine').value.trim(),
          Labels: $('aLabels').value.split(',').map((x) => x.trim()).filter(Boolean),
        },
      });
      if (sheetState) sheetState.dirty = false;
      done('Настройки сохранены');
    } catch (err) {
      fail(err);
    }
  };
  f.onclick = async (e) => {
    const b = e.target.closest('[data-agent-action]');
    if (!b) return;
    try {
      await act(b.dataset.agentAction, { Name: name });
      if (sheetState) sheetState.dirty = false;
      done(b.dataset.agentAction === 'reload-profiles' ? 'Профили будут загружены повторно' : 'Параметры запуска восстановлены');
    } catch (err) {
      fail(err);
    }
  };
}
