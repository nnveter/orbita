/* Storage: folders kept in step, the life of files, places of devices and
   what to do with a file. The rest of the section is in storage.js. */

const autoState = { syncs: null, dirs: {}, life: null, at: 0, busy: false, open: {} };
async function loadStoreAuto(force) {
  if (autoState.busy || (!force && Date.now() - autoState.at < 4000)) return;
  autoState.busy = true;
  try {
    const [s, l] = await Promise.all([work('syncs'), work('life')]);
    Object.assign(autoState, { syncs: s.Rules, dirs: s.Dirs, life: l, error: '' });
  } catch (e) {
    autoState.error = e.message;
  }
  autoState.at = Date.now();
  autoState.busy = false;
  if (view === 'storage' && fsState.section === 'auto') renderStorage();
}
const syncWays = { both: 'в обе стороны', up: 'с устройства в хранилище', down: 'из хранилища на устройство' };
const syncDo = { upload: 'загрузить в хранилище', download: 'скачать на устройство', 'delete-remote': 'удалить в хранилище', 'delete-local': 'удалить на устройстве', conflict: 'сохранить обе версии', same: 'без изменений' };
const lifeDo = { move: 'перенести', archive: 'упаковать в архив', delete: 'удалить в корзину' };
const daysText = (n) => count(n, 'дня', 'дней', 'дней');

function syncState(r) {
  const p = r.Report;
  if (r.Paused) return ['paused', 'приостановлена'];
  if (!r.Online) return ['paused', 'устройство не в сети'];
  if (!p) return ['pending', 'ожидает устройство'];
  if (p.State === 'error') return ['failed', 'ошибка'];
  if (p.State === 'hold') return ['failed', 'ожидает подтверждения'];
  if (!r.Confirmed) return ['pending', p.State === 'preview' ? 'проверьте изменения' : 'готовится предпросмотр'];
  if (p.State === 'working') return ['running', p.Progress || 'обмен'];
  return ['done', `сверено ${ago(p.At)}`];
}
const syncCounts = (c = {}) =>
  Object.entries(c)
    .filter(([k, n]) => n && k !== 'same')
    .map(([k, n]) => `${syncDo[k] || k}: ${n}`)
    .join(', ');
function syncCard(r) {
  const [tone, text] = syncState(r),
    p = r.Report;
  const wait = p?.State === 'preview' && !r.Confirmed;
  return `<div class="autoCard ${r.Paused ? 'off' : ''}"><div><span class="state ${tone}">${esc(text)}</span><b>${esc(r.Device)}: ${esc(r.Dir)}</b><small>${icon('folder', 14)} ${esc(r.Folder)}, ${syncWays[r.Way]}${r.Deletes ? ', удаления переносятся' : ', без удалений'}${r.Exclude?.length ? `, кроме ${esc(r.Exclude.join(', '))}` : ''}</small>
${p?.Error ? `<small class="badText">${esc(p.Error)}</small>` : ''}
${p && syncCounts(p.Counts) ? `<small>${syncCounts(p.Counts)}${p.Bytes ? `, ${size(p.Bytes)}` : ''}</small>` : wait ? '<small>Папки совпадают, изменений нет.</small>' : ''}</div>
<div class="ops">${wait ? `<button class="primary" data-sync="look" data-id="${r.ID}">Проверить и начать</button>` : p?.State === 'hold' ? `<button data-sync="allow" data-id="${r.ID}">Разрешить удаление</button>` : p?.Items?.length ? `<button class="ghost" data-sync="look" data-id="${r.ID}">Последние изменения</button>` : ''}<button class="ghost" data-sync="${r.Paused ? 'resume' : 'pause'}" data-id="${r.ID}">${r.Paused ? 'Продолжить' : 'Приостановить'}</button><button class="ghost" data-sync="edit" data-id="${r.ID}">Изменить</button><button class="ghost danger" data-sync="delete" data-id="${r.ID}">Удалить</button></div></div>`;
}
function lifeCard(r) {
  const last = r.Log?.at(-1);
  const what = `${r.Exts?.length ? r.Exts.join(', ') : 'Все файлы'} старше ${daysText(r.Days)}: ${lifeDo[r.Do]}${r.To ? ` в «${esc(r.To)}»` : ''}`;
  return `<div class="autoCard ${r.Disabled ? 'off' : ''}"><div><span class="state ${r.Disabled || !r.Confirmed ? 'paused' : 'done'}">${r.Disabled ? 'выключено' : r.Confirmed ? 'включено' : 'не подтверждено'}</span><b>${esc(r.Name)}</b><small>${icon('folder', 14)} ${esc(r.Folder || 'Всё хранилище')}</small><small>${what}</small>
${last ? `<small${last.Error ? ' class="badText"' : ''}>${stamp(last.At)}: ${last.Error ? esc(last.Error) : `${count(last.Files, 'файл', 'файла', 'файлов')}, ${size(last.Bytes)}${last.Skipped ? `, сохранено необходимых ${last.Skipped}` : ''}`}</small>` : '<small>Не применялось.</small>'}</div>
<div class="ops"><button class="ghost" data-life="preview" data-id="${r.ID}">Затрагиваемые файлы</button>${r.Confirmed && !r.Disabled ? `<button class="ghost" data-life="run" data-id="${r.ID}">Выполнить сейчас</button>` : ''}${r.Log?.length ? `<button class="ghost" data-life="log" data-id="${r.ID}">Журнал</button>` : ''}<button class="ghost" data-life="edit" data-id="${r.ID}">Изменить</button><button class="ghost" data-life="${r.Disabled ? 'on' : 'off'}" data-id="${r.ID}">${r.Disabled ? 'Включить' : 'Выключить'}</button><button class="ghost danger" data-life="delete" data-id="${r.ID}">Удалить</button></div></div>`;
}
function storeAutoSection() {
  loadStoreAuto();
  if (autoState.error) return `<p class="fit wait">${esc(autoState.error)}</p>`;
  if (!autoState.syncs) return '<p class="quiet">Загрузка…</p>';
  const open = Object.keys(autoState.dirs).length;
  return `<div class="block"><div class="head"><h2>Синхронизация папок</h2>${open || autoState.syncs.length ? `<button class="ghost" data-sync="new">${icon('plus', 16)}Добавить</button>` : ''}</div>
${autoState.syncs.length ? `<div class="cards2">${autoState.syncs.map(syncCard).join('')}</div>` : open ? '<p class="quiet">Содержимое папки устройства и папки хранилища поддерживается идентичным. Перед первым обменом показывается список изменений.</p>' : `<p class="quiet">Устройства с открытой папкой отсутствуют. Владелец устройства запускает агент с параметром <code>-sync-dir имя=путь</code>, после чего папку можно выбрать здесь.</p>`}</div>
<div class="block"><div class="head"><h2>Жизненный цикл файлов</h2><button class="ghost" data-life="new">${icon('plus', 16)}Новое правило</button></div>
${autoState.life.length ? `<div class="cards2">${autoState.life.map(lifeCard).join('')}</div>` : '<p class="quiet">Правило переносит, архивирует или удаляет старые файлы. Входные данные ожидающих задач, контрольные точки и файлы расписаний не затрагиваются.</p>'}</div>
<div class="block"><div class="head"><h2>Обработка новых файлов</h2><a class="button ghost" href="#jobs/auto">${icon('repeat', 16)}Правила событий</a></div><p class="quiet">Правило запускает шаблон для каждого файла, появившегося в папке. Создаётся также из меню папки (⋯).</p></div>`;
}

/* Synchronisation */
const folderField = (id, value, title, req = true) => `<label>${title}<input id="${id}" list="${id}L" value="${esc(value || '')}" ${req ? 'required' : 'placeholder="Всё хранилище"'} autocomplete="off"><datalist id="${id}L">${knownFolders().map((p) => `<option value="${esc(p)}">`).join('')}</datalist></label>`;
const cleanFolder = (id) => $(id).value.trim().replace(/^\/+|\/+$/g, '');
function syncDialog(r = {}) {
  const dirs = Object.entries(autoState.dirs).flatMap(([d, list]) => list.map((x) => [d + '\n' + x, `${d}: ${x}`]));
  const cur = r.Device ? r.Device + '\n' + r.Dir : '';
  if (cur && !dirs.some(([k]) => k === cur)) dirs.unshift([cur, `${r.Device}: ${r.Dir}`]);
  formModal(
    r.ID ? 'Синхронизация' : 'Новая синхронизация',
    `<form class="grid"><label>Папка устройства<select id="syDir" required>${dirs.map(([k, t]) => opt(k, t, cur)).join('')}</select></label>
${folderField('syFolder', r.Folder, 'Папка хранилища')}
<label>Направление<select id="syWay">${Object.entries(syncWays).map(([k, t]) => opt(k, t[0].toUpperCase() + t.slice(1), r.Way || 'both')).join('')}</select></label>
<label>Исключения<input id="syEx" value="${esc((r.Exclude || []).join(', '))}" placeholder="Например: *.tmp, node_modules/, .git/"></label>
<label class="check"><input type="checkbox" id="syDel" ${r.Deletes ? 'checked' : ''}>Переносить удаления</label>
<p class="hint">Удалённые файлы попадают в корзину с обеих сторон. Если файл изменён с двух сторон, сохраняются обе версии. При первом подключении ничего не удаляется.</p>
<div class="actions"><button class="primary">${r.ID ? 'Сохранить' : 'Показать изменения'}</button></div></form>`,
    async () => {
      const [Device, Dir] = $('syDir').value.split('\n');
      await work('sync-save', { ID: r.ID || '', Sync: { Device, Dir, Folder: cleanFolder('syFolder'), Way: $('syWay').value, Exclude: listOf($('syEx').value), Deletes: $('syDel').checked } });
      closeLayer($('modal'));
      toast(r.ID ? 'Синхронизация сохранена' : 'Устройство сравнивает папки; обмен начнётся после подтверждения');
      loadStoreAuto(true);
    },
  );
}
function syncLook(r) {
  const p = r.Report || {};
  const first = p.State === 'preview' && !r.Confirmed;
  const items = (p.Items || []).filter((x) => x.Do !== 'same');
  formModal(
    first ? 'Изменения первого обмена' : 'Последние изменения',
    `<form class="grid"><p class="hint">${esc(r.Device)}: ${esc(r.Dir)} и «${esc(r.Folder)}». ${syncCounts(p.Counts) || 'Различий нет'}${p.Bytes ? `, ${size(p.Bytes)}` : ''}.${p.Counts?.same ? ` Совпадает файлов: ${p.Counts.same}.` : ''}</p>
${items.length ? `<div class="tableWrap logTable"><table class="files access"><thead><tr><th>Файл</th><th>Действие</th><th>Размер</th></tr></thead><tbody>${items.map((x) => `<tr><td>${esc(x.Path)}${x.Note ? `<small class="muted">${esc(x.Note)}</small>` : ''}</td><td>${syncDo[x.Do] || esc(x.Do)}</td><td>${size(x.Size || 0)}</td></tr>`).join('')}</tbody></table></div>` : ''}
${first ? '<div class="actions"><button class="primary">Начать синхронизацию</button></div>' : ''}</form>`,
    async () => {
      if (!first) return;
      await work('sync-confirm', { ID: r.ID });
      closeLayer($('modal'));
      toast('Синхронизация включена');
      loadStoreAuto(true);
    },
  );
}
async function syncAct(what, id) {
  if (what === 'new') return syncDialog({ Folder: fsState.cwd });
  const r = autoState.syncs.find((x) => x.ID === id);
  if (what === 'edit') return syncDialog(r);
  if (what === 'look') return syncLook(r);
  if (what === 'allow' && !(await ask('Разрешить удаление?', (r.Report?.Error || 'Изменения удаляют много файлов сразу.') + ' Файлы попадут в корзину.', 'Разрешить'))) return;
  if (what === 'delete' && !(await ask('Удалить синхронизацию?', 'Файлы останутся и на устройстве, и в хранилище.', 'Удалить'))) return;
  await work('sync-' + what, { ID: id });
  toast({ pause: 'Синхронизация приостановлена', resume: 'Синхронизация продолжена', delete: 'Синхронизация удалена', allow: 'Удаление разрешено один раз' }[what]);
  return loadStoreAuto(true);
}

/* The life of files */
function lifeDialog(r = {}) {
  const read = () => ({ Name: $('lfName').value.trim(), Folder: cleanFolder('lfFolder'), Exts: listOf($('lfExts').value), Match: $('lfMatch').value.trim(), Days: +$('lfDays').value, Do: $('lfDo').value, To: $('lfDo').value === 'delete' ? '' : cleanFolder('lfTo'), KeepResults: $('lfKeep').checked, Disabled: !!r.Disabled });
  formModal(
    r.ID ? 'Правило хранения' : 'Новое правило хранения',
    `<form class="grid"><label>Название<input id="lfName" required maxlength="100" value="${esc(r.Name || '')}" placeholder="Например: старые журналы"></label>
${folderField('lfFolder', r.Folder, 'Папка', false)}
<div class="cols"><label>Расширения<input id="lfExts" value="${esc((r.Exts || []).join(', '))}" placeholder="Любые, например: log, tmp"></label><label>В имени есть<input id="lfMatch" value="${esc(r.Match || '')}" placeholder="Любое имя"></label></div>
<div class="cols"><label>Старше, дней<input id="lfDays" type="number" min="1" max="3650" required value="${r.Days || 30}"></label><label>Действие<select id="lfDo">${Object.entries(lifeDo).map(([k, t]) => opt(k, t[0].toUpperCase() + t.slice(1), r.Do || 'move')).join('')}</select></label></div>
<div id="lfToBox">${folderField('lfTo', r.To, 'Папка назначения', false)}</div>
<label class="check"><input type="checkbox" id="lfKeep" ${r.KeepResults ?? true ? 'checked' : ''}>Не обрабатывать результаты задач</label>
<div class="actions"><button class="primary">Показать затрагиваемые файлы</button></div></form>`,
    async () => {
      const Life = read();
      const plan = await work('life-preview', { ID: r.ID || '', Life });
      lifePlan({ ...r, ...Life }, plan, true);
    },
  );
  const to = () => ($('lfToBox').hidden = $('lfDo').value === 'delete');
  $('lfDo').onchange = to;
  to();
}
function lifePlan(r, plan, save) {
  formModal(
    'Файлы, затрагиваемые правилом',
    `<form class="grid"><p>${plan.Files ? `<b>${count(plan.Files, 'файл', 'файла', 'файлов')}</b>, ${size(plan.Bytes)}: ${lifeDo[r.Do]}${r.To ? ` в «${esc(r.To)}»` : ''}.` : 'Подходящие файлы отсутствуют.'}${plan.Kept ? ` Будет сохранено необходимых: ${plan.Kept}.` : ''}</p>
${plan.Items.length ? `<div class="tableWrap logTable"><table class="files access"><thead><tr><th>Файл</th><th>Возраст</th><th>Размер</th></tr></thead><tbody>${plan.Items.map((x) => `<tr><td>${esc(x.Name)}${x.Keep ? `<small class="warnText">останется: ${esc(x.Keep)}</small>` : ''}</td><td>${count(x.Age, 'день', 'дня', 'дней')}</td><td>${size(x.Size)}</td></tr>`).join('')}</tbody></table></div>` : ''}
${save || !r.Confirmed ? `<p class="hint">Правило проверяет файлы раз в час.${r.Do === 'delete' ? ` Удалённое хранится в корзине ${data.Storage?.TrashDays || 7} дней.` : ''}</p><div class="actions">${save ? '<button type="button" class="ghost" data-lifeback>Назад</button>' : ''}<button class="primary">${save ? 'Сохранить и включить' : 'Подтвердить'}</button></div>` : ''}</form>`,
    async () => {
      const { Name, Folder, Exts, Match, Days, Do, To, KeepResults, Disabled } = r;
      await work('life-save', { ID: r.ID || '', Life: { Name, Folder, Exts, Match, Days, Do, To, KeepResults, Disabled, Confirmed: true } });
      closeLayer($('modal'));
      toast('Правило сохранено');
      loadStoreAuto(true);
    },
  );
  const back = $('modal').querySelector('[data-lifeback]');
  if (back) back.onclick = () => lifeDialog(r);
}
async function lifeAct(what, id) {
  if (what === 'new') return lifeDialog({ Folder: fsState.cwd });
  const r = autoState.life.find((x) => x.ID === id);
  if (what === 'edit') return lifeDialog(r);
  if (what === 'preview') return lifePlan(r, await work('life-preview', { ID: id, Life: r }));
  if (what === 'log')
    return modal(
      'Журнал правила',
      `<ul class="plainList">${r.Log.toReversed()
        .map((x) => `<li><b>${stamp(x.At)}</b> <span class="muted">${x.Error ? `<span class="badText">${esc(x.Error)}</span>` : `${lifeDo[x.Do]}: ${count(x.Files, 'файл', 'файла', 'файлов')}, ${size(x.Bytes)}${x.Skipped ? `, оставлено ${x.Skipped}` : ''}${x.Archive ? `, архив «${esc(x.Archive)}»` : ''}`}</span>${x.Names?.length ? `<details><summary>Файлы</summary><small class="muted">${x.Names.map(esc).join('<br>')}</small></details>` : ''}</li>`)
        .join('')}</ul>`,
    );
  if (what === 'delete' && !(await ask('Удалить правило?', 'Файлы не изменятся.', 'Удалить'))) return;
  if (what === 'run' && !(await ask('Выполнить сейчас?', `Правило «${r.Name}»: ${lifeDo[r.Do]} файлы старше ${daysText(r.Days)}.`, 'Выполнить'))) return;
  const out = await work('life-' + what, { ID: id });
  toast(what === 'run' ? `Обработано: ${count(out?.Files || 0, 'файл', 'файла', 'файлов')}` : { on: 'Правило включено', off: 'Правило выключено', delete: 'Правило удалено' }[what]);
  return loadStoreAuto(true);
}

/* Places of devices */
function sitesSection() {
  const s = data.Storage?.Spread;
  if (!s?.Sites?.length) return '';
  const named = s.Sites.filter((x) => x.Name).length;
  return `<div class="block"><div class="head"><h2>Площадки</h2></div>
${s.Impossible ? `<p class="fit wait">${esc(s.Impossible)}</p>` : ''}
${s.NoCopy || s.SingleMachine ? `<p class="fit wait">${[s.NoCopy ? `${count(s.NoCopy, 'часть', 'части', 'частей')} без копий на устройствах` : '', s.SingleMachine ? `${count(s.SingleMachine, 'часть', 'части', 'частей')} только на одном компьютере` : ''].filter(Boolean).join(', ')}.</p>` : ''}
${s.Weak && s.Wanted > 1 ? `<p class="fit wait">${count(s.Weak, 'часть', 'части', 'частей')} данных размещены менее чем на ${s.Wanted} площадках; копии создаются в фоне.${s.WeakFiles?.length ? ` Например: ${esc(s.WeakFiles.slice(0, 3).join(', '))}.` : ''}</p>` : ''}
<div class="hostlist">${s.Sites.map(
    (x) => `<div class="hostrow"><div class="who"><b><span>${esc(x.Name || 'Площадка не указана')}</span></b><small>${count(x.Devices.length, 'устройство', 'устройства', 'устройств')}, в сети ${x.Online}: ${esc(x.Devices.join(', '))}</small></div><div><small class="muted">${gib(x.StoredMiB)}${x.OnlyHere && named ? `, <span class="warnText">только здесь ${x.OnlyHereFiles ? count(x.OnlyHereFiles, 'файл', 'файла', 'файлов') : count(x.OnlyHere, 'часть', 'части', 'частей')}</span>` : ''}</small></div><div class="ops"></div></div>`,
  ).join('')}</div>
<p class="hint">${s.Wanted > 1 ? `Копии размещаются не менее чем на ${s.Wanted} площадках.` : 'Распределение по площадкам выключено.'} Площадка указывается в настройках устройства, число площадок — в <a href="#settings">настройках кластера</a>.</p></div>`;
}

/* A file or a folder as the input of a template */
async function templateFor(id, folder) {
  await loadTemplates();
  const want = folder ? 'folder' : 'file';
  const fits = templates.filter((t) => has(t, 'run') && (t.Params || []).some((p) => p.type === want));
  modal('Запустить шаблон', fits.length ? `<div class="pickList">${fits.map((t) => `<button type="button" class="pickRow" data-tplfor="${esc(t.ID)}">${icon(t.About?.icon && paths[t.About.icon] ? t.About.icon : 'tasks', 16)}<span>${esc(t.Name)}</span><small>${t.Builtin ? 'встроенный' : ''}</small></button>`).join('')}</div>` : `<p>Нет шаблонов, принимающих ${folder ? 'папку' : 'файл'}.</p><div class="actions"><a class="button" href="#new/templates">Все шаблоны</a></div>`);
  $('modalBody').onclick = (e) => {
    const b = e.target.closest('[data-tplfor]');
    if (!b) return;
    const t = fits.find((x) => x.ID === b.dataset.tplfor);
    const p = t.Params.find((x) => x.type === want && x.required) || t.Params.find((x) => x.type === want);
    $('modalBody').onclick = null;
    closeLayer($('modal'));
    if (sheetState) closeLayer($('sheet'));
    tplOpen = { t: { ID: t.ID }, values: { [p.name]: folder ? 'folder:' + id : id } };
    go('new/templates/' + t.ID);
  };
}
// runsOf are the tasks that read a file or made it.
function runsOf(f) {
  const inside = (ds) => typeof ds === 'string' && ds.startsWith('folder:') && isUnder(f.Name, ds.slice(7));
  return data.Jobs.map((j) => {
    if ((j.Outputs || []).some((o) => o.File === f.ID)) return [j, 'создала файл'];
    if (j.Dataset === f.ID || inside(j.Dataset) || (j.Attach || []).some((a) => a.File === f.ID)) return [j, 'обработала файл'];
    if (j.Checkpoint?.File === f.ID) return [j, 'контрольная точка'];
  })
    .filter(Boolean)
    .toReversed();
}
function runsHTML(f) {
  const list = runsOf(f);
  if (!list.length) return '';
  return `<h3>Связанные запуски</h3><div class="byWorker">${list
    .slice(0, 20)
    .map(([j, t]) => `<div><b><button class="link" data-open="${j.ID}">${esc(jobName(j))}</button></b><span>${t}, <span class="state ${j.State}">${states[j.State]}</span></span></div>`)
    .join('')}</div>${list.length > 20 ? `<p class="hint">Показаны последние 20 из ${list.length}.</p>` : ''}`;
}

document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-sync],[data-life],[data-ftemplate]');
  if (!b) return;
  try {
    if (b.dataset.sync) await syncAct(b.dataset.sync, b.dataset.id);
    else if (b.dataset.life) await lifeAct(b.dataset.life, b.dataset.id);
    else await templateFor(b.dataset.ftemplate, false);
  } catch (err) {
    fail(err);
  }
});
