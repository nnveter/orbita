/* Plugins: what is installed, installing and updating, access to GitHub, and
   the pages of plugins. A page runs in a frame without an origin; it reaches
   Main only through frameHost below, which knows every call it may make. */

const plugAccess = {
  'code.native': ['Выполнение программ без изоляции', 'Код выполняется с правами агента и имеет доступ к сети и файлам доверенного устройства.', true],
  'environment.install': ['Подготовка окружения', 'Загрузка пакетов и выполнение команд подготовки на устройстве.', true],
  network: ['Доступ к сети', 'Сетевые соединения контейнеров и отправка уведомлений на внешние адреса.', true],
  'secrets.selected': ['Использование секретов', 'Передача выбранных пользователем секретов программе плагина.', true],
  'files.manage': ['Изменение файлов', 'Копирование, перемещение и удаление выбранных файлов.', true],
  'files.mount': ['Подключение папок', 'Доступ к выбранным папкам хранилища во время выполнения.'],
  'files.read.selected': ['Чтение файлов', 'Доступ только к файлам и папкам, выбранным пользователем.'],
  'files.write.outputs': ['Сохранение результатов', 'Создание новых файлов в хранилище.'],
  'tasks.submit': ['Запуск инструментов', 'Запуск инструментов этого плагина от имени пользователя.'],
  'tasks.read': ['Просмотр запусков', 'Состояние, журнал и результаты запусков этого плагина.'],
  'tasks.cancel': ['Отмена запусков', 'Остановка запусков этого плагина.'],
  'settings.store': ['Хранение данных', 'Сохранение параметров страницы, до 256 КиБ на пользователя.'],
  gpu: ['Использование видеокарты', 'Выполнение вычислений на видеокарте устройства.'],
};
const plugKinds = { native: 'без изоляции', container: 'в контейнере', wasm: 'WebAssembly', profile: 'программа устройства', builtin: 'встроенные средства' };
const plugEvents = { install: 'Установка', update: 'Обновление', reinstall: 'Переустановка', enable: 'Включение', disable: 'Выключение', rollback: 'Возврат к версии', access: 'Доступ', settings: 'Настройки', remove: 'Удаление', purge: 'Удаление данных' };
Object.assign(audits, {
  'work-plugin-install': 'Установка плагина',
  'work-plugin-reinstall': 'Переустановка плагина',
  'work-plugin-enable': 'Включение плагина',
  'work-plugin-disable': 'Выключение плагина',
  'work-plugin-rollback': 'Возврат к версии плагина',
  'work-plugin-access': 'Доступ к плагину',
  'work-plugin-settings': 'Настройки плагина',
  'work-plugin-remove': 'Удаление плагина',
  'work-plugin-purge': 'Удаление данных плагина',
  'work-plugin-tool-install': 'Подготовка программы на устройстве',
  'work-plugin-tool-remove': 'Удаление программы с устройства',
  'work-plugin-tools-run': 'Запуск со страницы плагина',
  'work-plugin-runs-cancel': 'Отмена со страницы плагина',
  'work-plugin-files-save': 'Файл страницы плагина',
  'work-github-finish': 'Подключение GitHub',
  'work-github-app-add': 'Подключение GitHub App',
  'work-github-token-add': 'Подключение GitHub по токену',
  'work-github-users': 'Доступ к подключению GitHub',
  'work-github-remove': 'Удаление подключения GitHub',
  'work-github-user-remove': 'Выход из GitHub',
});
const mayPlugins = () => may('plugins.view') || may('plugins.manage') || (data.Plugins || []).length > 0;
const plugIcon = (name, usual) => icon(name && paths[name] ? name : usual, 18);
const plugSource = (s) => (s?.Kind === 'github' ? `<a href="https://github.com/${esc(s.Repo)}${s.SHA ? '/tree/' + esc(s.SHA) + (s.Path ? '/' + s.Path.split('/').map(encodeURIComponent).join('/') : '') : ''}" target="_blank" rel="noreferrer">${esc(s.Repo)}${s.Path ? '/' + esc(s.Path) : ''}</a>` : s?.Kind === 'zip' ? 'архив ' + esc(s.File || '') : '');
const plugRef = (s) => (s?.Ref ? `${{ release: 'релиз', tag: 'тег', branch: 'ветка', commit: 'commit' }[s.RefKind] || ''} ${esc(s.RefKind === 'commit' ? s.Ref.slice(0, 10) : s.Ref)}${s.SHA && s.RefKind !== 'commit' ? `, <code>${esc(s.SHA.slice(0, 10))}</code>` : ''}` : '');

/* The menu: pages with a place of their own */
let plugNavKey = '';
function pluginNav() {
  const items = (data.Plugins || []).flatMap((p) => (p.Pages || []).filter((x) => x.Placement === 'nav').map((x) => [p, x]));
  const next = JSON.stringify([items.map(([p, x]) => [p.ID, x.ID, x.Name, x.Icon]), location.hash]);
  if (next === plugNavKey) return;
  plugNavKey = next;
  put($('navPages'), items.map(([p, x]) => `<a href="#plugins/${esc(p.ID)}/ui/${esc(x.ID)}" class="sub" title="${esc(p.Name)}" ${location.hash === `#plugins/${p.ID}/ui/${x.ID}` ? 'aria-current="page"' : ''}><span>${plugIcon(x.Icon, 'chart')}</span><b>${esc(x.Name)}</b></a>`).join(''));
}

/* Drawing. The section is drawn when the address or the list of plugins
   changes, not with every figure of the cluster. */
let plugKey = '',
  plugPage = null;
function plugKeyNow() {
  const [, id, sub] = location.hash.slice(1).split('/');
  return [location.hash, sub === 'ui' ? (data.Plugins || []).find((p) => p.ID === id)?.Rev : JSON.stringify((data.Plugins || []).map((p) => [p.ID, p.Rev]))].join('|');
}
function renderPlugins(force = false) {
  const [, id = '', sub = '', a = '', b = ''] = location.hash.slice(1).split('/');
  const next = plugKeyNow();
  if (!force && next === plugKey) return;
  plugKey = next;
  plugPage?.close();
  plugPage = null;
  const box = $('pluginsBody');
  $('titleRow').hidden = !!id;
  if (id === 'github') return void gitPage(box, sub, a, b);
  gitBack = false;
  if (sub === 'ui') return void pagePage(box, id, a);
  if (id) return void pluginCard(box, id);
  pluginList(box);
}
// A page does not work on unseen; its frame goes when the section does.
function leavePlugins() {
  plugPage?.close();
  plugPage = null;
  plugKey = '';
  gitBack = false;
}
const plugState = (p) => (p.Removed ? ['paused', 'Удалён, данные сохранены'] : p.Problem ? ['failed', 'Несовместим'] : p.Disabled ? ['paused', 'Выключен'] : p.Setup ? ['pending', 'Требуется настройка'] : ['done', 'Включён']);
let plugQuery = '';
async function pluginList(box) {
  const mine = location.hash;
  if (!box._html) put(box, loading, true);
  let list;
  try {
    list = await work('plugins');
  } catch (e) {
    return put(box, `<p class="quiet">${esc(e.message)}</p>`, true);
  }
  if (location.hash !== mine) return;
  const manage = may('plugins.manage');
  put(box, `<div class="toolbar"><div class="tools"><label class="field search"><span data-icon="search">${icon('search', 16)}</span><input type="search" id="plugQ" value="${esc(plugQuery)}" placeholder="Поиск по плагинам" aria-label="Поиск по плагинам"></label></div>${manage ? `<div class="btnRow"><a class="button ghost" href="#plugins/github">${icon('git', 16)}Подключения GitHub</a><button class="primary" id="plugAdd">${icon('plus', 16)}Установить плагин</button></div>` : ''}</div><div class="tplGrid" id="plugGrid"></div>`, true);
  const paint = () => {
    const q = plugQuery.toLowerCase();
    const shown = list.filter((p) => !q || [p.Name, p.ID, p.Description, p.Author, ...p.Tools.map((t) => t.Name)].join(' ').toLowerCase().includes(q));
    put($('plugGrid'), shown.map((p) => {
      const [tone, text] = plugState(p);
      return `<a class="tplCard plugCard" href="#plugins/${esc(p.ID)}">${pluginMark(p)}<b>${esc(p.Name)}</b><small>${esc(p.Description || '')}</small><span class="tags"><i>${esc(p.Version || '')}</i><i class="${tone === 'done' ? 'ok' : ''}">${text}</i>${p.Available && !p.Available.Problem && !p.Available.Manual ? `<i class="new">Доступна ${esc(p.Available.Version || 'новая версия')}</i>` : ''}<i>${count(p.Tools.length, 'инструмент', 'инструмента', 'инструментов')}</i></span></a>`;
    }).join('') || `<div class="quiet plugEmpty"><p>${list.length ? 'Ничего не найдено.' : 'Установленные плагины отсутствуют.'}</p></div>`, true);
  };
  paint();
  $('plugQ').oninput = (e) => ((plugQuery = e.target.value), paint());
  if (manage) $('plugAdd').onclick = () => installDialog();
}
const pluginMark = (p) => `<span class="ic">${p.Icon ? `<img src="${esc(p.Icon)}" alt="">` : icon('plugin', 20)}</span>`;

/* Installing */
async function installDialog(repo = '', source = null) {
  let conns = [];
  modal('Установить плагин', loading);
  conns = await work('github-connections').catch(() => []);
  if (!$('modal').open) return;
  show($('modal'), 'Установить плагин', `<form class="grid" id="plugForm">
<div class="chips" role="group" aria-label="Источник"><button type="button" aria-pressed="true" data-psrc="github">Репозиторий GitHub</button><button type="button" aria-pressed="false" data-psrc="zip">ZIP-архив</button></div>
<div class="grid" id="psGit"><label ${conns.length ? '' : 'hidden'}>Подключение<select id="psConn"><option value="">Публичный репозиторий</option>${conns.map((c) => opt(c.ID, `${c.Name}${c.Account ? ' (' + c.Account + ')' : ''}`, source?.Connection || '')).join('')}</select></label>
<label>Репозиторий<input id="psRepo" value="${esc(repo)}" placeholder="owner/repo или https://github.com/…" autocomplete="off" spellcheck="false" list="psRepos"></label><datalist id="psRepos"></datalist><small class="hint" id="psNote" hidden></small>
<details class="more"><summary>Версия и расположение</summary><div class="grid"><label>Релиз, тег, ветка или коммит<input id="psRef" value="${esc(source?.Ref || '')}" placeholder="Последний релиз" autocomplete="off" spellcheck="false" list="psRefs"></label><datalist id="psRefs"></datalist><button type="button" class="ghost fit" id="psLoad">Загрузить список версий</button><label>Папка плагина в репозитории<input id="psPath" value="${esc(source?.Path || '')}" placeholder="Корень репозитория" autocomplete="off" spellcheck="false"></label></div></details>
${conns.length ? '' : '<p class="hint">Для приватных репозиториев требуется <a href="#plugins/github">подключение GitHub</a>.</p>'}</div>
<div class="grid" id="psZip" hidden><label class="button filePick">${icon('upload', 16)}<span id="psName">Выбрать архив</span><input type="file" id="psFile" accept=".zip" hidden></label><p class="hint">Архив должен содержать файл <code>plugin.yaml</code>. Размер — до 64 МиБ.</p></div>
<div class="actions"><button class="primary" id="psGo">Далее</button></div></form>`);
  const form = $('plugForm');
  let kind = 'github';
  form.querySelector('.chips').onclick = (e) => {
    const b = e.target.closest('[data-psrc]');
    if (!b) return;
    kind = b.dataset.psrc;
    for (const x of form.querySelectorAll('[data-psrc]')) x.setAttribute('aria-pressed', x === b);
    $('psGit').hidden = kind !== 'github';
    $('psZip').hidden = kind !== 'zip';
  };
  const note = (text) => (($('psNote').hidden = !text), ($('psNote').textContent = text));
  const repos = async () => {
    note('');
    put($('psRepos'), '', true);
    if (!$('psConn').value) return;
    try {
      const list = await work('github-repos', { ID: $('psConn').value });
      put($('psRepos'), list.map((r) => `<option value="${esc(r.full_name)}">${esc(r.description || '')}</option>`).join(''), true);
      note(list.length ? `Доступно репозиториев: ${list.length}.` : 'Доступные репозитории отсутствуют. Перечень задаётся в GitHub.');
    } catch (e) {
      note(e.message);
    }
  };
  $('psConn').onchange = repos;
  if ($('psConn').value) repos();
  const from = () => ({ Repo: $('psRepo').value.trim(), Ref: $('psRef').value.trim(), Path: $('psPath').value.trim(), Connection: $('psConn').value });
  $('psLoad').onclick = async () => {
    try {
      const r = await work('plugin-refs', { Plugin: { Source: from() } });
      const seen = new Set(r.Releases.map((x) => x.Ref));
      put($('psRefs'), [...r.Releases.map((x) => [x.Ref, 'релиз ' + (x.Name || '')]), ...r.Tags.filter((x) => !seen.has(x)).map((x) => [x, 'тег']), ...r.Branches.map((x) => [x, 'ветка'])].map(([v, t]) => `<option value="${esc(v)}">${esc(t)}</option>`).join(''), true);
      $('psRef').focus();
      toast(`Версий: ${r.Releases.length + r.Tags.filter((x) => !seen.has(x)).length}, веток: ${r.Branches.length}`);
    } catch (e) {
      fail(e);
    }
  };
  $('psFile').onchange = (e) => ($('psName').textContent = e.target.files[0]?.name || 'Выбрать архив');
  form.onsubmit = async (e) => {
    e.preventDefault();
    $('modal').querySelector('.error').textContent = '';
    $('psGo').disabled = true;
    $('psGo').textContent = 'Проверка пакета…';
    let gone = false;
    const left = () => (gone = true);
    $('modal').addEventListener('close', left, { once: true });
    try {
      let ask = { Source: from() };
      if (kind === 'zip') {
        if (!$('psFile').files[0]) throw Error('Архив не выбран');
        ask = { Module: (await sendProgram($('psFile').files[0])).Module };
      }
      const p = await work('plugin-preview', { Plugin: ask }, 600000);
      if (gone) return void dropPreview(p.Token); // nobody waits for it
      $('modal').removeEventListener('close', left);
      consentDialog(p);
    } catch (err) {
      if (gone) return;
      $('modal').removeEventListener('close', left);
      fail(err);
      if ($('psGo')) ($('psGo').disabled = false), ($('psGo').textContent = 'Далее');
    }
  };
}
// permGrid lists permissions: new ones first, then those that deserve care.
const permGrid = (list, fresh = new Set()) => {
  const order = Object.keys(plugAccess);
  return `<ul class="permGrid">${[...list].sort((a, b) => fresh.has(b) - fresh.has(a) || order.indexOf(a) - order.indexOf(b)).map((p) => permRow(p, fresh.has(p))).join('')}</ul>`;
};
const permRow = (p, isNew) => `<li class="${plugAccess[p]?.[2] ? 'risky' : ''}"><b>${esc(plugAccess[p]?.[0] || p)}${isNew ? ' <i class="new">новое</i>' : ''}</b>${plugAccess[p]?.[1] ? `<small>${esc(plugAccess[p][1])}</small>` : ''}</li>`;
// The name of a program, and its requirement when that says more.
const needName = (n) => n.Title || { python: 'Python', node: 'Node.js', docker: 'Docker', git: 'Git', cuda: 'CUDA', blender: 'Blender' }[n.Tool] || n.Tool;
const needWant = (n) => {
  const m = /^[^<>=,|]+(>=|==)([\d.]+)$/.exec(n.Want);
  if (m) return m[1] === '>=' ? `версия ${m[2]} и новее` : `версия ${m[2]}`;
  return n.Want === n.Tool ? '' : n.Want;
};
const dropPreview = (Token) => work('plugin-cancel', { Plugin: { Token } }).catch(() => {});
// consentDialog shows exactly what is about to be installed.
function consentDialog(p) {
  const m = p.Manifest,
    ch = p.Change,
    fresh = new Set(ch?.Permissions || []);
  const title = { new: 'Установка', update: 'Обновление', older: 'Установка более ранней версии', same: 'Переустановка' }[p.State];
  const files = ch ? [['Добавлены', ch.Added], ['Изменены', ch.Changed], ['Удалены', ch.Removed]].filter(([, l]) => l?.length) : [];
  modal(`${title}: ${m.name}`, `<div class="plugConsent"><header>${pluginMark({ Icon: p.Icon })}<div><b>${esc(m.name)} ${esc(m.version)}</b><small>${esc(m.author)}, ${esc(m.license)}<br>${plugSource(p.Source)} ${plugRef(p.Source)}</small></div></header>
<p class="muted">${esc(m.description || '')}</p>
${p.Problem ? `<p class="fit bad">Установка невозможна: ${esc(p.Problem)}.</p>` : ''}
${p.OtherSource ? `<label class="fit wait check"><input type="checkbox" id="pcOther">Подтверждаю смену источника. Установленный плагин получен из другого источника: ${esc(p.OtherSource)}</label>` : ''}
${(p.Warnings || []).map((w) => `<p class="fit wait">${esc(w)}</p>`).join('')}
${ch ? `<section><h3>Изменения относительно версии ${esc(ch.From)}</h3>${ch.Tools?.length ? `<p class="fit wait">Удалены инструменты: ${ch.Tools.map(esc).join(', ')}.</p>` : ''}${files.length ? `<dl class="facts plugFiles">${files.map(([t, l]) => `<dt>${t}: ${l.length}</dt><dd>${l.map(esc).join(', ')}</dd>`).join('')}</dl>` : '<p class="hint">Содержимое пакета не изменилось.</p>'}${ch.Manifest?.length ? `<details class="more"><summary>Изменения в plugin.yaml</summary><pre class="diff">${ch.Manifest.map((l) => `<span class="${l[0] === '+' ? 'add' : 'del'}">${esc(l)}</span>`).join('\n')}</pre></details>` : ''}</section>` : ''}
<section><h3>Разрешения</h3>${m.permissions?.length ? permGrid(m.permissions, fresh) : '<p class="hint">Дополнительные разрешения не требуются.</p>'}</section>
<section><h3>Состав</h3><ul class="plugParts">${(p.Tools || []).map((t) => `<li><span>${esc(t.Name)}</span><small>${[t.Kind === 'chain' ? 'цепочка' : 'инструмент', plugKinds[t.Isolation]].map(esc).join(', ')}</small></li>`).join('')}${(m.ui || []).map((u) => `<li><span>${esc(u.name)}</span><small>страница</small></li>`).join('')}</ul></section>
${p.Needs?.length ? `<section><h3>Требования к устройствам</h3><ul class="plugParts">${p.Needs.map((n) => `<li><span>${esc(needName(n))}</span><small>${[needWant(n), n.License].filter(Boolean).map(esc).join(', ')}</small></li>`).join('')}</ul></section>` : ''}
${p.Images?.length || p.Packages?.length || p.Setup?.length ? `<details class="more"><summary>Компоненты, загружаемые на устройства</summary><ul class="codeList">${[...(p.Images || []).map((x) => 'Образ ' + x), ...(p.Packages || []).map((x) => 'Пакет Python ' + x), ...(p.Setup || []).map((x) => 'Команда ' + x)].map((x) => `<li><code>${esc(x)}</code></li>`).join('')}</ul></details>` : ''}
${p.Readme ? `<details class="more"><summary>Описание</summary><pre class="readme">${esc(p.Readme)}</pre></details>` : ''}
<p class="hint">Файлов: ${p.Files}, ${size(p.Size)}. SHA-256 <code>${p.Hash.slice(0, 16)}…</code></p>
<div class="actions"><button type="button" class="ghost" id="pcNo">Отмена</button><button type="button" class="primary" id="pcYes" ${p.Problem ? 'disabled' : ''}>${{ new: 'Установить', update: 'Обновить', older: 'Установить', same: 'Переустановить' }[p.State]}</button></div></div>`);
  // However the window goes, Main lets go of the package, unless it is being
  // installed; if that fails after the window is gone, then too.
  let busy = false,
    gone = false;
  const drop = () => dropPreview(p.Token);
  $('modal').addEventListener('close', () => ((gone = true), !busy && drop()), { once: true });
  $('pcNo').onclick = () => closeLayer($('modal'));
  $('pcYes').onclick = async () => {
    if (busy) return;
    busy = true;
    $('pcYes').disabled = true;
    try {
      const out = await work('plugin-install', { Plugin: { Token: p.Token, Hash: p.Hash, Permissions: m.permissions || [], OtherSource: !!$('pcOther')?.checked } }, 600000);
      if (!gone) closeLayer($('modal'));
      templates = null;
      toast(`${m.name} ${m.version}: ${p.State === 'new' ? 'плагин установлен' : 'версия установлена'}`);
      plugKey = '';
      if (!gone) go('plugins/' + out.ID);
      else if (view === 'plugins') renderPlugins(true);
    } catch (err) {
      busy = false;
      fail(err);
      if (gone) drop();
      else $('pcYes').disabled = false;
    }
  };
}

/* The card */
const plugHas = (p, right) => p.Rights?.includes(right);
async function pluginCard(box, id) {
  const mine = location.hash;
  if (box._card !== id) put(box, loading, true);
  let p;
  try {
    p = await work('plugin', { ID: id });
  } catch (e) {
    return put(box, `<p class="quiet">${esc(e.message)} <a href="#plugins">Все плагины</a></p>`, true);
  }
  if (location.hash !== mine) return;
  box._card = id;
  document.title = p.Name + ' · Орбита';
  const manage = plugHas(p, 'manage') && !p.Removed,
    on = !p.Disabled && !p.Removed && !p.Problem && plugHas(p, 'run'),
    [tone, text] = plugState(p),
    a = p.Available;
  const block = (title, html) => `<div class="block"><div class="head"><h2>${title}</h2></div>${html}</div>`;
  const btn = (k, t, ic, extra = '') => `<button type="button" data-plug="${k}" ${extra}>${icon(ic, 16)}${t}</button>`;
  put(box, `<div class="plugTop"><p class="ntBack"><a href="#plugins">${icon('undo', 16)}Плагины</a></p><header>${pluginMark(p)}<div><h1>${esc(p.Name)}</h1><p class="muted">${esc(p.Version || '')} <span class="state ${tone}">${text}</span></p></div></header>
<p class="lead">${esc(p.Description || '')}</p>
${p.Problem ? `<p class="fit bad">${esc(p.Problem)}</p>` : ''}${p.Setup && !p.Removed ? `<p class="fit wait">${esc(p.Setup)}</p>` : ''}
${a ? `<div class="fit ${a.Problem ? 'wait' : 'ok'} plugNew"><span>${esc(a.Version ? 'Доступна версия ' + a.Version : 'Доступны изменения в ветке ' + a.Ref)}${a.Problem ? ': ' + esc(a.Problem) : ''}.${a.Manual ? ' Требуется проверка: ' + esc(a.Manual) + '.' : ''}${a.Permissions?.length ? ` Дополнительные разрешения: ${a.Permissions.map((x) => esc(plugAccess[x]?.[0] || x)).join(', ')}.` : ''}${a.URL ? ` <a href="${esc(a.URL)}" target="_blank" rel="noreferrer">Описание выпуска</a>` : ''}</span>${manage && !a.Problem ? `<button type="button" class="primary" data-plug="update">Обновить</button>` : ''}</div>` : ''}
<div class="row">${on ? (p.Pages || []).filter((x) => x.placement !== 'dialog').map((x) => `<a class="button primary" href="#plugins/${esc(p.ID)}/ui/${esc(x.id)}">${plugIcon(x.icon, 'chart')}${esc(x.name)}</a>`).join('') : ''}${manage && p.Disabled ? btn('enable', 'Включить', 'play', 'class="primary"') : ''}
${p.Settings?.length && !p.Removed ? btn('settings', 'Настройки', 'settings') : ''}${btn('readme', 'Описание', 'journal')}
${manage ? `<button type="button" id="plugMore">${icon('more', 16)}Действия</button>` : ''}${p.Removed && plugHas(p, 'manage') ? btn('purge', 'Удалить данные', 'trash') : ''}</div></div>
${block('Инструменты', p.Tools.length ? `<ul class="plugTools">${p.Tools.map((t) => `<li><span class="ic">${plugIcon(t.Icon, t.Kind === 'chain' ? 'share' : 'tasks')}</span><div><b>${esc(t.Name)}</b><small>${esc(t.Description || '')}</small><small class="muted">${[t.Kind === 'chain' ? 'цепочка' : '', plugKinds[t.Isolation], t.Hidden ? 'служебный' : ''].filter(Boolean).map(esc).join(', ')}</small></div>${on && t.May && !t.Hidden ? `<a class="button" href="#new/templates/${esc(t.ID)}">Открыть</a>` : ''}</li>`).join('')}</ul>` : '<p class="hint">Доступные инструменты отсутствуют.</p>')}
${p.Permissions?.length ? block('Разрешения', permGrid(p.Permissions)) : ''}
${p.Needs?.length ? block('Требования к устройствам', plugNeeds(p, manage)) : ''}
${manage && p.Uses?.length ? block('Использование', `<ul class="plugParts">${p.Uses.map((u) => `<li><span>${esc(u.Name || u.ID.slice(0, 8))}</span><small>${{ rule: 'правило событий', schedule: 'расписание', template: 'шаблон', chain: 'активная цепочка', task: 'активная задача' }[u.Kind]}</small></li>`).join('')}</ul>`) : ''}
${manage && p.Source.Kind === 'github' ? block('Обновления', `<div class="setRows">${setRow('Проверка новых версий', p.CheckError ? 'Последняя проверка завершилась ошибкой: ' + esc(p.CheckError) : p.Checked ? 'Выполнена ' + ago(p.Checked) + '.' : 'Выполняется каждые 6 часов.', toggle('puCheck', p.AutoCheck, 'Проверка новых версий'))}${setRow('Автоматическая установка', 'Кроме версий с дополнительными разрешениями.', toggle('puAuto', p.AutoUpdate, 'Автоматическая установка'))}${setRow('Предварительные версии', 'Версии вида 2.0.0-rc.1.', toggle('puPre', p.Previews, 'Предварительные версии'))}</div>`) : ''}
${p.Versions?.length ? block('Версии', `<div class="tableWrap"><table class="files plugVersions"><thead><tr><th>Версия</th><th>Источник</th><th>Дата установки</th><th></th></tr></thead><tbody>${p.Versions.map((v) => `<tr><td><span><b>${esc(v.Version)}</b>${v.Current ? '<i>текущая</i>' : ''}</span><small class="muted" title="${v.Hash}">SHA-256 ${v.Hash.slice(0, 12)}, ${size(v.Size)}</small></td><td>${plugSource(v.Source)}<small class="muted">${plugRef(v.Source)}</small></td><td>${stamp(v.Installed)}<small class="muted">${esc(v.InstalledBy)}</small></td><td>${!v.Current && manage ? `<button class="ghost" data-plugback="${v.N}" data-v="${esc(v.Version)}">Восстановить</button>` : ''}</td></tr>`).join('')}</tbody></table></div>`) : ''}
${p.Log?.length ? `<details class="block more"><summary>Журнал операций</summary><ul class="plugParts log">${p.Log.slice(0, 50).map((e) => `<li><span>${plugEvents[e.What] || esc(e.What)}</span><small>${stamp(e.At)}, ${esc(e.By)}${e.Detail ? '. ' + esc(e.Detail) : ''}${e.Error ? `. <span class="badText">${esc(e.Error)}</span>` : ''}</small></li>`).join('')}</ul></details>` : ''}`, true);
  box.onclick = (e) => {
    const b = e.target.closest('[data-plug],[data-plugback],[data-plugtool]');
    if (e.target.closest('#plugMore'))
      return popMenu(
        [
          ['access', 'Доступ пользователей', 'users'],
          (p.Docs || p.Homepage) && ['site', 'Сайт разработчика', 'external'],
          null,
          p.Source.Kind === 'github' && ['check', 'Проверить обновления', 'repeat'],
          ['other', 'Установить другую версию', 'download'],
          ['verify', 'Проверить целостность', 'shield'],
          ['reinstall', 'Переустановить', 'undo'],
          null,
          !p.Disabled && ['disable', 'Выключить', 'pause'],
          ['delete', 'Удалить', 'trash'],
        ].filter((x) => x === null || x),
        $('plugMore'),
        (k) => plugAct(p, k),
      );
    if (!b) return;
    b.disabled = true;
    (b.dataset.plugback ? plugBack(p, +b.dataset.plugback, b.dataset.v) : b.dataset.plugtool ? plugTool(p, b.dataset) : plugAct(p, b.dataset.plug)).catch(fail).finally(() => (b.disabled = false));
  };
  for (const [el, k] of [['puCheck', 'AutoCheck'], ['puAuto', 'AutoUpdate'], ['puPre', 'Previews']])
    if ($(el))
      $(el).onchange = async (e) => {
        try {
          if (k === 'AutoUpdate' && e.target.checked && !(await ask('Включить автоматическую установку?', 'Код новых версий будет выполняться без предварительной проверки. Рекомендуется только для источников с высоким уровнем доверия.', 'Включить'))) return void (e.target.checked = false);
          await work('plugin-settings', { ID: p.ID, Plugin: { [k]: e.target.checked } });
          plugAgain();
        } catch (err) {
          fail(err);
          e.target.checked = !e.target.checked;
        }
      };
}
const plugAgain = () => ((templates = null), renderPlugins(true));
function plugNeeds(p, manage) {
  return `<ul class="plugTools needs">${p.Needs.map((n) => {
    const have = Object.entries(n.Have || {}),
      lack = Object.entries(n.Lack || {}),
      all = have.length + lack.length;
    const about = [needWant(n), n.Platforms?.join(', '), n.License].filter(Boolean).map(esc);
    if (n.Homepage) about.push(`<a href="${esc(n.Homepage)}" target="_blank" rel="noreferrer">сайт</a>`);
    // Devices are listed when there is something to do about them.
    const act = (what, d, t) => ` <button class="link" data-plugtool="${what}" data-tool="${esc(n.Tool)}" data-device="${esc(d)}">${t}</button>`;
    const rows = manage && all ? `<details ${lack.length ? 'open' : ''}><summary>${have.length === all ? 'Доступно на всех устройствах' : have.length ? `Доступно на ${have.length} из ${all} устройств` : 'Недоступно ни на одном устройстве'}</summary><ul class="planDevs">${have.map(([d, v]) => `<li><i class="dot idle"></i><span>${esc(d)}</span><small>${esc(v)}${n.Orders?.[d] !== undefined ? act('remove', d, 'Удалить') : ''}</small></li>`).join('')}${lack.map(([d, why]) => `<li class="off"><i class="dot paused"></i><span>${esc(d)}</span><small>${esc(n.Orders?.[d] || why)}${n.Install && n.Orders?.[d] === undefined ? act('install', d, 'Установить') : ''}</small></li>`).join('')}</ul></details>` : '';
    return `<li><span class="ic ${manage && all && !have.length ? 'bad' : ''}">${icon(manage && all && !have.length ? 'close' : 'check', 18)}</span><div><b>${esc(needName(n))}</b>${about.length ? `<small class="muted">${about.join(', ')}</small>` : ''}${rows}</div></li>`;
  }).join('')}</ul>`;
}
async function plugTool(p, d) {
  const n = p.Needs.find((x) => x.Tool === d.tool);
  if (d.plugtool === 'remove') {
    await work('plugin-tool-remove', { ID: p.ID, Plugin: { Tool: d.tool, Device: d.device } });
    return plugAgain();
  }
  const dev = data.Nodes.find((x) => x.Name === d.device),
    x = n.Install[`${dev?.OS}-${dev?.Arch || 'amd64'}`];
  if (!x) throw Error(`Файл для платформы этого устройства отсутствует. Программа ${needName(n)} устанавливается вручную`);
  if (!(await ask(`Установить ${needName(n)} на устройство ${d.device}?`, `Источник: ${x.url}. SHA-256: ${x.sha256}. Лицензия: ${n.License || 'не указана'}. Программа выполняется без изоляции.`, 'Установить'))) return;
  await work('plugin-tool-install', { ID: p.ID, Plugin: { Tool: d.tool, Device: d.device, Hash: x.sha256 } });
  toast('Загрузка поставлена в очередь');
  plugAgain();
}
async function plugBack(p, n, v) {
  if (!(await ask(`Восстановить версию ${v}?`, 'Версия применяется к новым запускам; принятые задачи завершаются с прежней. Автоматическая установка обновлений отключается.', 'Восстановить'))) return;
  await work('plugin-rollback', { ID: p.ID, Version: n });
  toast(`Текущая версия: ${v}`);
  plugAgain();
}
const usesText = (u) => {
  const n = (k) => u.Uses.filter((x) => x.Kind === k).length;
  const list = [[n('rule'), 'правило', 'правила', 'правил'], [n('schedule'), 'расписание', 'расписания', 'расписаний'], [n('template'), 'шаблон', 'шаблона', 'шаблонов']].filter(([c]) => c).map((x) => count(...x));
  return (list.length ? `Связанные объекты: ${list.join(', ')}. Их запуски будут завершаться ошибкой. ` : '') + (u.Active ? `Активные запуски (${u.Active}) будут завершены. ` : '');
};
async function plugAct(p, what) {
  const ID = p.ID;
  if (what === 'site') return void window.open(p.Docs || p.Homepage, '_blank', 'noopener,noreferrer');
  if (what === 'enable') {
    await work('plugin-enable', { ID });
    toast('Плагин включён');
  } else if (what === 'disable') {
    const u = await work('plugin-uses', { ID });
    if (!(await ask('Выключить плагин?', usesText(u) + 'Инструменты и страницы станут недоступны. Настройки, история и результаты сохраняются.', 'Выключить'))) return;
    await work('plugin-disable', { ID });
    toast('Плагин выключен');
  } else if (what === 'check') {
    const r = await work('plugin-check', { ID });
    toast(r.Available ? 'Обнаружена новая версия' : 'Установлена актуальная версия');
  } else if (what === 'update') {
    toast('Проверка новой версии');
    return consentDialog(await work('plugin-preview', { Plugin: { Source: { ...p.Source, RefKind: p.Available.RefKind, Ref: p.Available.Ref } } }, 600000));
  } else if (what === 'other') return installDialog(p.Source.Repo || '', { ...p.Source, Ref: '' });
  else if (what === 'verify') {
    const r = await work('plugin-verify', { ID }, 600000);
    return r.OK ? toast('Целостность пакета подтверждена') : ask('Пакет повреждён или недоступен', r.Error + '. Переустановка восстанавливает то же содержимое.', 'Переустановить').then((y) => y && plugAct(p, 'reinstall'));
  } else if (what === 'reinstall') {
    await work('plugin-reinstall', { ID }, 600000);
    toast('Пакет восстановлен');
  } else if (what === 'readme') {
    const { Text } = await work('plugin-file', { ID, Plugin: { File: 'README.md' } }).catch(() => ({ Text: '' }));
    return modal('Описание: ' + p.Name, Text ? `<pre class="readme">${esc(Text)}</pre>` : '<p class="quiet">Описание отсутствует.</p>');
  } else if (what === 'settings') {
    return formModal('Настройки: ' + p.Name, `<form class="grid" id="plugSet"><div class="grid paramGrid">${paramForm(p.Settings, p.Values || {})}</div><div class="actions"><button class="primary">Сохранить</button></div></form>`, async () => {
      try {
        await work('plugin-settings', { ID, Plugin: { Settings: readParams($('plugSet')) } });
      } catch (e) {
        if (!e.list || showParamErrors($('plugSet'), e.list).length) throw e;
        return;
      }
      closeLayer($('modal'));
      toast('Настройки сохранены и применяются к новым запускам');
      plugAgain();
    });
  } else if (what === 'access') return plugAccessDialog(p);
  else if (what === 'delete') {
    const u = await work('plugin-uses', { ID });
    const d = over('Удалить плагин?', `<form class="grid"><p>${esc(usesText(u))}Задачи, результаты и файлы сохраняются.</p><label class="check"><input type="checkbox" name="all">Удалить настройки и данные плагина</label><div class="actions"><button type="button" class="ghost" data-no>Отмена</button><button class="danger">Удалить</button></div></form>`);
    d.querySelector('[data-no]').onclick = () => d.close();
    d.querySelector('form').onsubmit = async (e) => {
      e.preventDefault();
      try {
        await work('plugin-remove', { ID, Plugin: { Data: e.target.all.checked } });
        d.close();
        templates = null;
        toast('Плагин удалён');
        plugKey = '';
        go('plugins');
      } catch (err) {
        d.querySelector('.error').textContent = err.message;
      }
    };
    return;
  } else if (what === 'purge') {
    if (!(await ask('Удалить данные плагина?', 'Удаляются настройки и данные страниц. Результаты задач и файлы сохраняются.', 'Удалить'))) return;
    const r = await work('plugin-purge', { ID });
    toast(r?.Waits ? 'Данные удалены. Запись о плагине удаляется после завершения активных запусков' : 'Данные удалены');
    plugKey = '';
    return go('plugins');
  }
  plugAgain();
}
// One person at a time: a table of people by tools fits no window.
function plugAccessDialog(p) {
  const users = [{ ID: '*', Name: 'Все пользователи' }, ...(data.Hosting?.Tenants || [])];
  const tools = p.Tools.filter((t) => !t.Hidden).map((t) => ['run:' + t.Tool, t.Name]);
  const own = (id) => new Set(p.Access?.[id] || []);
  const now = Object.fromEntries(users.map((u) => [u.ID, own(u.ID)])); // as it will be
  const hidden = Object.keys(p.Access || {}).filter((id) => !now[id]).length;
  const box = (who, k, t, on, off) => `<label class="check"><input type="checkbox" data-who="${esc(who)}" value="${esc(k)}" ${on ? 'checked' : ''} ${off ? 'disabled' : ''}>${esc(t)}</label>`;
  formModal('Доступ: ' + p.Name, `<form class="grid"><label ${users.length > 1 ? '' : 'hidden'}>Пользователь<select id="paWho"></select></label><div id="paBox" class="grid"></div>${hidden ? `<p class="hint">Не отображаются назначения других пользователей: ${hidden}. Они сохраняются без изменений.</p>` : ''}<div class="actions"><button class="primary">Сохранить</button></div></form>`, async () => {
    // Only what was changed here: the form may show less than there is, and
    // somebody else may be changing the rest.
    const Changed = {};
    for (const [who, rights] of Object.entries(now)) {
      const was = own(who);
      for (const k of new Set([...was, ...rights])) if (was.has(k) !== rights.has(k)) (Changed[who] ||= {})[k] = rights.has(k);
    }
    await work('plugin-access', { ID: p.ID, Plugin: { Changed } });
    closeLayer($('modal'));
    toast('Права доступа сохранены');
    plugAgain();
  });
  const paint = (who) => {
    const r = now[who],
      all = r.has('run'),
      // What everybody has needs no mark of its own.
      common = who === '*' ? new Set() : now['*'];
    put($('paWho'), users.map((u) => opt(u.ID, u.Name + (now[u.ID].size ? ' — доступ предоставлен' : ''), who)).join(''), true);
    const row = (k, t) => box(who, k, t + (common.has(k) ? ' (предоставлено всем)' : ''), r.has(k) || common.has(k), common.has(k));
    put($('paBox'), `${users.length > 1 ? '' : '<p class="lbl2">Все пользователи</p>'}<fieldset class="plain"><legend>Запуск</legend>${row('run', 'Все инструменты')}${tools.map(([k, t]) => (all || common.has('run') ? box(who, k, t, true, true) : row(k, t))).join('')}</fieldset><fieldset class="plain"><legend>Управление</legend>${row('view', 'Просмотр карточки')}${row('configure', 'Изменение настроек')}</fieldset>`, true);
  };
  $('paWho').onchange = (e) => paint(e.target.value);
  $('paBox').onchange = (e) => {
    const x = e.target.closest('[data-who]');
    now[x.dataset.who][x.checked ? 'add' : 'delete'](x.value);
    paint(x.dataset.who);
  };
  const first = users.find((u) => now[u.ID].size) || users[0];
  paint(first.ID);
}

/* Access to GitHub */
let gitBack = false; // came from the settings, and goes back there
async function gitPage(box, sub, state, code) {
  box._card = '';
  document.title = 'Подключения GitHub · Орбита';
  // The address is made plain, and the page still counts as drawn: otherwise
  // the next figures of the cluster would draw it anew without its message.
  const plain = () => {
    history.replaceState(null, '', '#plugins/github');
    plugKey = plugKeyNow();
  };
  const bad = (e) => `<p class="fit bad" role="alert">${esc(e.message)}</p>`;
  let note = '';
  if (sub === 'settings') {
    gitBack = true;
    plain();
  } else if (sub === 'finish') {
    plain(); // the code works once and need not stay in the address
    put(box, loading, true);
    try {
      const r = await work('github-finish', { GitHub: { State: state, Code: code } });
      if (r.Install) note = `<div class="fit ok plugNew" role="status"><span>Приложение создано. Требуется выбор репозиториев.</span><a class="button primary" href="${esc(r.Install)}">Выбрать репозитории</a></div>`;
      else toast(r.Login ? 'Вход выполнен: ' + r.Login : 'GitHub подключён');
    } catch (e) {
      note = bad(e);
    }
  } else if (sub === 'refused') {
    plain();
    note = '<p class="fit wait" role="status">Подключение не подтверждено в GitHub.</p>';
  }
  let list = await work('github-connections').catch((e) => ((note += bad(e)), []));
  if (sub === 'installed') {
    plain();
    const done = await Promise.allSettled(list.filter((c) => c.Manage && c.Kind === 'app').map((c) => work('github-refresh', { ID: c.ID })));
    list = await work('github-connections').catch(() => list);
    if (done.every((x) => x.status === 'fulfilled')) toast('Список репозиториев обновлён'); // a card tells of its failure
  }
  if (!location.hash.startsWith('#plugins/github')) return;
  const users = data.Hosting?.Tenants || [],
    owner = role !== 'tenant';
  put(box, `<div class="plugTop"><p class="ntBack"><a href="${gitBack ? '#settings/integrations' : '#plugins'}">${icon('undo', 16)}${gitBack ? 'Настройки' : 'Плагины'}</a></p><h1>Подключения GitHub</h1>${note}
<p class="lead">Доступ к приватным репозиториям для установки плагинов.</p>
${owner ? `<div class="row"><button class="primary" data-git="app">${icon('git', 16)}Подключить GitHub</button><button id="gitMore" aria-haspopup="menu">${icon('more', 16)}Другие способы</button></div>` : ''}</div>
<div class="plugConns">${list.map((c) => gitCard(c, users)).join('') || '<p class="hint">Подключения отсутствуют.</p>'}</div>`, true);
  box.onclick = async (e) => {
    if (e.target.closest('#gitMore')) return popMenu([['own', 'Существующее приложение GitHub', 'git'], ['token', 'Токен доступа', 'key']], $('gitMore'), (k) => gitAct(k, null, users));
    const b = e.target.closest('[data-git]');
    // A disabled button would lose the focus.
    if (!b || b.getAttribute('aria-busy') === 'true') return;
    b.setAttribute('aria-busy', 'true');
    const c = list.find((x) => x.ID === b.dataset.id);
    try {
      await gitAct(b.dataset.git, c, users);
    } catch (err) {
      fail(err);
    }
    b.removeAttribute('aria-busy');
  };
}
function gitCard(c, users) {
  const app = c.Kind === 'app',
    bare = c.Manage && app && !c.Installs?.length, // reaches nothing yet
    signIn = !c.Manage && app && !c.Login;
  // Cards have the same buttons: the name tells whose they are.
  const act = (what, text, cls = 'ghost') => `<button class="${cls}" data-git="${what}" data-id="${c.ID}" aria-label="${text}: ${esc(c.Name)}">${text}</button>`;
  return `<article class="autoCard"><div><h2>${esc(c.Name)}</h2><small>${app ? 'GitHub App' : 'Токен'}${c.Account && !c.Name.includes(c.Account) ? ', ' + esc(c.Account) : ''}${c.Checked ? '. Проверено ' + ago(c.Checked) : ''}</small>${c.Error ? `<small class="badText">${esc(c.Error)}</small>` : ''}
${bare ? '<small class="warnText">Репозитории не выбраны.</small>' : c.Manage && app ? c.Installs.map((i) => `<small>${esc(i.Account)}: ${i.Selection === 'all' ? 'все репозитории' : 'выбранные репозитории'}${i.Suspended ? ', <span class="badText">приостановлено</span>' : ''} ${i.URL ? `<a href="${esc(i.URL)}" target="_blank" rel="noreferrer" aria-label="Изменить в GitHub: ${esc(i.Account)}">Изменить в GitHub</a>` : ''}</small>`).join('') : ''}
${c.Manage && c.Users?.length ? `<small>Доступ: ${c.Users.map((u) => esc(ownerName(u))).join(', ')}</small>` : ''}${c.Login ? `<small>Учётная запись: ${esc(c.Login)}</small>` : ''}${signIn && !c.CanLogin ? '<small>Вход в GitHub недоступен: Client secret не указан администратором.</small>' : ''}</div>
<div class="ops">${bare && c.Install ? `<a class="button" href="${esc(c.Install)}" aria-label="Выбрать репозитории: ${esc(c.Name)}">Выбрать репозитории</a>` : ''}${signIn ? (c.CanLogin ? act('login', 'Войти в GitHub', 'primary') : '') : bare ? '' : act('repos', 'Установить плагин')}${c.Manage ? act('refresh', 'Проверить') + (users.length ? act('users', 'Доступ') : '') + act('remove', 'Удалить', 'ghost danger') : c.Login ? act('logout', 'Выйти') : ''}</div></article>`;
}
async function gitAct(what, c, users) {
  const again = () => renderPlugins(true),
    Origin = data.Settings?.PublicURL || location.origin;
  if (what === 'app')
    return formModal('Подключить GitHub', `<form class="grid"><p class="hint">Создаётся приложение GitHub с правом чтения. Репозитории выбираются на следующем шаге.</p><label>Организация<input id="gaOrg" data-field="Org" aria-describedby="gaOrgHint" autocomplete="off" autocapitalize="none" spellcheck="false"></label><small class="hint" id="gaOrgHint">Для личного аккаунта не заполняется.</small><label>Название приложения (необязательно)<input id="gaName" maxlength="34" autocomplete="off"></label>${Origin !== location.origin ? `<p class="fit wait">Подключение завершается только в панели, открытой по адресу ${esc(Origin)}.</p>` : ''}<div class="actions"><button class="primary">Продолжить</button></div></form>`, async () => {
      const r = await work('github-app-start', { GitHub: { Origin, Org: $('gaOrg').value.trim(), Name: $('gaName').value.trim() } });
      location.assign(r.URL);
    });
  if (what === 'own')
    return formModal('Существующее приложение GitHub', `<form class="grid"><p class="hint">Требуется право Contents: read. Callback URL: <code>${esc(Origin)}/github/callback</code></p><label>App ID<input id="goID" data-field="AppID" inputmode="numeric" pattern="[0-9]+" title="Только цифры" required autocomplete="off"></label><label>Закрытый ключ (.pem)<textarea id="goKey" data-field="Key" rows="5" required autocomplete="off" autocapitalize="none" spellcheck="false"></textarea></label><label>Client secret<input id="goSecret" type="password" autocomplete="off" aria-describedby="goSecretHint"></label><small class="hint" id="goSecretHint">Требуется только для входа других пользователей.</small><div class="actions"><button class="primary">Подключить</button></div></form>`, async () => {
      await work('github-app-add', { GitHub: { AppID: +$('goID').value, Key: $('goKey').value, Secret: $('goSecret').value } });
      closeLayer($('modal'));
      toast('GitHub подключён');
      again();
    });
  if (what === 'token')
    return formModal('Токен доступа', `<form class="grid"><p class="hint">Требуется fine-grained токен с правом Contents: read. <a href="https://github.com/settings/personal-access-tokens/new" target="_blank" rel="noreferrer">Создать токен в GitHub</a></p><label>Название (необязательно)<input id="gtName" maxlength="60" autocomplete="off"></label><label>Токен<input id="gtToken" data-field="Token" type="password" required autocomplete="off"></label><div class="actions"><button class="primary">Подключить</button></div></form>`, async () => {
      await work('github-token-add', { GitHub: { Name: $('gtName').value, Token: $('gtToken').value } });
      closeLayer($('modal'));
      toast('GitHub подключён');
      again();
    });
  if (what === 'repos') {
    const title = 'Выбор репозитория: ' + c.Name;
    modal(title, loading);
    const mine = $('modalBody').firstElementChild; // closed or taken by another dialog meanwhile
    const here = () => $('modal').open && mine.isConnected;
    let list;
    try {
      list = await work('github-repos', { ID: c.ID });
    } catch (e) {
      if (!here()) return;
      show($('modal'), title, '');
      throw e;
    }
    if (!here()) return;
    if (!list.length) return show($('modal'), title, '<p class="quiet">Доступные репозитории отсутствуют. Перечень задаётся в GitHub.</p>');
    show($('modal'), title, `<div class="picker"><input type="search" id="grQ" placeholder="Найти" aria-label="Найти репозиторий" autocomplete="off" autocapitalize="none" spellcheck="false"><div class="pickList gitRepos" id="grList"></div></div><p class="hint" id="grNote" role="status"></p>`);
    const most = 200;
    const paint = () => {
      const q = $('grQ').value.trim().toLowerCase(),
        found = list.filter((r) => r.full_name.toLowerCase().includes(q));
      put($('grList'), found.slice(0, most).map((r) => `<button type="button" class="pickRow" data-repo="${esc(r.full_name)}">${icon('git', 16)}<span>${esc(r.full_name)}</span><small>${r.private ? 'приватный' : ''}</small></button>`).join(''), true);
      $('grList').hidden = !found.length;
      $('grNote').textContent = !found.length ? 'Ничего не найдено.' : found.length > most ? `Показаны первые ${most} из ${found.length}.` : '';
    };
    paint();
    $('grQ').oninput = paint;
    $('grQ').focus();
    $('grList').onclick = (e) => {
      const b = e.target.closest('[data-repo]');
      if (b) installDialog(b.dataset.repo, { Connection: c.ID });
    };
    return;
  }
  if (what === 'users') {
    const about = c.Kind === 'token' ? '<p class="fit wait">Предоставляется доступ ко всем репозиториям токена без входа в GitHub. Требуется право управления плагинами.</p>' : `<p class="hint">Предоставляется доступ к репозиториям, открытым учётной записи GitHub пользователя. Требуется право управления плагинами.</p>${c.CanLogin ? '' : '<p class="fit wait">Client secret не указан: вход пользователей в GitHub невозможен.</p>'}`;
    return formModal('Доступ: ' + c.Name, `<form class="grid">${about}<fieldset class="plain"><legend>Пользователи</legend>${users.map((u) => `<label class="check"><input type="checkbox" name="gu" value="${esc(u.ID)}" ${c.Users?.includes(u.ID) ? 'checked' : ''}>${esc(u.Name)}</label>`).join('')}</fieldset><div class="actions"><button class="primary">Сохранить</button></div></form>`, async () => {
      await work('github-users', { ID: c.ID, GitHub: { Users: [...document.querySelectorAll('[name=gu]:checked')].map((x) => x.value) } });
      closeLayer($('modal'));
      toast('Права доступа сохранены');
      again();
    });
  }
  if (what === 'login') return location.assign((await work('github-user-start', { ID: c.ID, GitHub: { Origin } })).URL);
  if (what === 'refresh') {
    try {
      await work('github-refresh', { ID: c.ID });
      toast('Подключение проверено');
    } finally {
      again(); // the card shows a failure too
    }
    return;
  }
  if (what === 'remove') {
    if (!(await ask('Удалить подключение?', `Установленные плагины сохраняются, их обновление через это подключение становится недоступным. ${c.Kind === 'app' ? 'Приложение' : 'Токен'} в GitHub удаляется отдельно.`, 'Удалить'))) return;
    await work('github-remove', { ID: c.ID });
    toast('Подключение удалено');
  }
  if (what === 'logout') {
    await work('github-user-remove', { ID: c.ID });
    toast('Выход выполнен');
  }
  again();
}

/* Pages of plugins */
async function pagePage(box, id, page) {
  box._card = '';
  const p = (data.Plugins || []).find((x) => x.ID === id),
    x = p?.Pages?.find((y) => y.ID === page);
  if (!x) return put(box, '<p class="quiet">Страница недоступна: плагин выключен, удалён или отсутствуют права доступа. <a href="#plugins">Все плагины</a></p>', true);
  document.title = x.Name + ' · Орбита';
  put(box, `<header class="plugHead"><h1>${esc(x.Name)}</h1><a class="muted" href="#plugins/${esc(id)}">${esc(p.Name)}</a></header><div class="plugFrame" id="plugFrame" data-own></div>`, true);
  const files = pageFiles?.page === id + '/' + page ? pageFiles.files : [];
  pageFiles = null;
  plugPage = frameHost($('plugFrame'), { plugin: id, page, files });
}
let pageFiles = null; // files a page is opened with from a menu
function openPluginPage(plugin, page, files) {
  const x = (data.Plugins || []).find((p) => p.ID === plugin)?.Pages?.find((y) => y.ID === page);
  if (x?.Placement === 'dialog') return void pageDialog(plugin, page, { files });
  pageFiles = { page: plugin + '/' + page, files };
  plugKey = '';
  go(`plugins/${plugin}/ui/${page}`);
}
function pageDialog(plugin, page, o = {}) {
  return new Promise((ok) => {
    const x = (data.Plugins || []).find((p) => p.ID === plugin)?.Pages?.find((y) => y.ID === page);
    if (!x) return ok(null);
    const d = over(x.Name, '<div class="plugFrame"></div>');
    d.classList.add('plugDialog');
    let result = null;
    const host = frameHost(d.querySelector('.plugFrame'), { plugin, page, ...o, finish: (r) => ((result = r), d.close()) });
    d.addEventListener('close', () => (host.close(), ok(result)));
  });
}

// pageLook tells a page the colours of the panel as they are now.
function pageLook() {
  const probe = document.createElement('i');
  probe.hidden = true;
  document.body.append(probe);
  const colors = {};
  for (const [name, own] of Object.entries({ text: 'ink', muted: 'muted', surface: 'surface', background: 'paper', line: 'line', well: 'well', accent: 'accent', 'accent-text': 'accent-ink', 'accent-soft': 'accent-soft', ok: 'ok', warn: 'warn', bad: 'bad' })) {
    probe.style.color = `var(--${own})`;
    colors[name] = getComputedStyle(probe).color;
  }
  probe.remove();
  return { theme: rendered(), locale: 'ru', colors };
}
const frames = new Set();
const relook = () => frames.forEach((f) => f.look());
new MutationObserver(relook).observe(meta, { attributes: true });
systemDark.addEventListener('change', relook);

// What a page may ask of Main as it is; the rest is done here. Anything else
// is refused before it leaves the browser, and Main checks it all again.
const serverCalls = new Set(['tools.run', 'runs.get', 'runs.list', 'runs.log', 'runs.cancel', 'files.info', 'files.list', 'files.read', 'files.url', 'files.save', 'store.get', 'store.set', 'store.remove', 'store.keys']);
const isText = (v, most) => typeof v === 'string' && v.length <= most;
const isMap = (v) => !!v && typeof v === 'object' && !Array.isArray(v);

// frameHost opens a page in a frame and answers it until it is closed. The
// channel belongs to one document: a frame that loads anew says hello again,
// and the old channel is shut.
function frameHost(box, { plugin, page, files = [], context = null, finish }) {
  let port = null,
    closed = false,
    open = null,
    busy = 0,
    tokens = 60,
    at = performance.now();
  const watches = new Map();
  const frame = document.createElement('iframe');
  frame.setAttribute('sandbox', 'allow-scripts');
  frame.referrerPolicy = 'no-referrer';
  frame.title = page;
  const say = (m) => port?.postMessage(m);
  const send = (Action, more = {}, slow) => work(Action, { ID: plugin, Plugin: { Session: open.Session, ...more } }, slow);
  const over1 = (text) => {
    host.close();
    box.replaceChildren();
    put(box, `<div class="quiet"><p>${esc(text)}</p><button class="primary">Открыть повторно</button></div>`, true);
    box.querySelector('button').onclick = () => {
      box.replaceChildren();
      box._html = undefined;
      const next = frameHost(box, { plugin, page, files, context, finish });
      if (plugPage === host) plugPage = next;
    };
  };
  const refuse = (message, code = 'invalid') => Object.assign(Error(message), { code });
  const name = () => open.Plugin;
  const own = {
    async 'files.pick'(p) {
      if (!open.Context.permissions?.includes('files.read.selected')) throw refuse('Плагину не разрешено читать файлы', 'forbidden');
      const types = Array.isArray(p.types) ? p.types.filter((x) => isText(x, 12)).map((x) => x.toLowerCase()) : null;
      const id = await pickForPage(isText(p.title, 100) ? p.title : '', name(), !!p.folder, types);
      return id ? send('plugin-ui-grant', { Files: [id] }) : [];
    },
    async 'files.download'(p) {
      const [f] = await server('files.info', { ids: [p.id] });
      await download({ IDs: [f.id] });
    },
    async 'runs.watch'(p) {
      if (!isText(p.id, 40) || !isText(p.watch, 40) || watches.size >= 10) throw refuse('Слишком много подписок');
      const w = { on: true };
      watches.set(p.watch, w);
      let was = '',
        wrong = 0;
      (async () => {
        while (w.on && !closed) {
          try {
            const run = await server('runs.get', { id: p.id });
            const now = JSON.stringify(run);
            if (now !== was && w.on) say({ type: 'run', watch: p.watch, run });
            was = now;
            wrong = 0;
            if (!['pending', 'running'].includes(run.state)) break;
          } catch (e) {
            if (e.field === 'Session' || ++wrong > 10) {
              say({ type: 'run', watch: p.watch, run: { id: p.id, state: 'failed', error: e.message } });
              break;
            }
          }
          await new Promise((r) => setTimeout(r, document.hidden ? 5000 : 1000));
        }
        watches.delete(p.watch);
      })();
      return true;
    },
    'runs.unwatch'(p) {
      const w = watches.get(p.watch);
      if (w) w.on = false;
      return true;
    },
    'ui.toast': (p) => (toast(`${name()}: ${clipText(p.text, 200)}`), true),
    'ui.confirm': (p) => ask(`${name()}: ${clipText(p.title, 100)}`, clipText(p.text, 600), clipText(p.action, 30) || 'Продолжить'),
    'ui.openTool'(p) {
      const t = open.Context.tools.find((x) => x.id === p.tool);
      if (!t || !isMap(p.params)) throw refuse('Инструмент не найден');
      const id = `${plugin}:${t.id}`;
      tplOpen = { t: { ID: id }, values: p.params };
      go('new/templates/' + id); // the person checks the answers and starts it
      return true;
    },
    'ui.openDialog': (p) => {
      if (!isText(p.page, 40)) throw refuse('Страница не найдена');
      return pageDialog(plugin, p.page, { context: p.data });
    },
    'ui.closeDialog': (p) => (finish ? setTimeout(() => finish(p.result ?? null)) : null, true),
    'ui.resize'(p) {
      if (Number.isFinite(p.height)) frame.style.height = Math.min(20000, Math.max(200, p.height)) + 'px';
      return true;
    },
  };
  async function server(Method, Args) {
    const go1 = (Confirmed) => send('plugin-ui-call', { Method, Args, Confirmed }, 120000);
    const seen = Method === 'tools.run' && consentKey(`${plugin}:${Args.tool}`);
    try {
      return await go1(!!seen && !!localStorage.getItem(seen));
    } catch (e) {
      if (e.field !== 'Consent') throw e;
      if (!(await ask('Требуется подтверждение', e.message, 'Разрешить'))) throw refuse('Запуск не подтверждён', 'cancelled');
      localStorage.setItem(seen, '1');
      return go1(true);
    }
  }
  async function answer({ data: m }) {
    if (!isMap(m) || m.type !== 'call' || !Number.isSafeInteger(m.id) || !isText(m.method, 40)) return;
    const reply = (x) => !closed && say({ type: 'reply', id: m.id, ...x });
    const now = performance.now();
    tokens = Math.min(60, tokens + ((now - at) / 1000) * 20);
    at = now;
    try {
      if (tokens < 1 || busy >= 16) throw refuse('Слишком много запросов', 'busy');
      tokens--;
      const params = m.params ?? {};
      if (!isMap(params)) throw refuse('Некорректные параметры');
      if (JSON.stringify(params).length > (m.method === 'files.save' ? 23 << 20 : 512 << 10)) throw refuse('Сообщение слишком велико');
      busy++;
      try {
        let result;
        if (serverCalls.has(m.method)) result = await server(m.method, params);
        else if (Object.hasOwn(own, m.method)) result = await own[m.method](params);
        else throw refuse('Неизвестный вызов ' + m.method);
        reply({ result });
      } finally {
        busy--;
      }
    } catch (e) {
      reply({ error: { code: e.code || { Session: 'closed' }[e.field] || 'error', message: String(e.message).slice(0, 2000), fields: (e.list || []).map((x) => ({ field: x.Field, message: x.Text })) } });
      if (e.field === 'Session') over1(e.message);
    }
  }
  const greet = (e) => {
    // The origin of such a frame is "null" like that of any other: only the
    // window itself tells ours apart.
    if (closed || !open || e.source !== frame.contentWindow || e.data?.orbita !== 'hello') return;
    port?.close();
    for (const w of watches.values()) w.on = false;
    const ch = new MessageChannel();
    port = ch.port1;
    port.onmessage = answer;
    frame.contentWindow.postMessage({ orbita: 'connect' }, '*', [ch.port2]);
    say({ type: 'start', context: { ...open.Context, data: context, look: pageLook() } });
  };
  const host = {
    look: () => say({ type: 'look', look: pageLook() }),
    close() {
      if (closed) return;
      say({ type: 'close' });
      closed = true;
      frames.delete(host);
      removeEventListener('message', greet);
      for (const w of watches.values()) w.on = false;
      port?.close();
      frame.remove();
      if (open) work('plugin-ui-close', { ID: plugin, Plugin: { Session: open.Session } }).catch(() => {});
    },
  };
  frames.add(host);
  addEventListener('message', greet);
  work('plugin-ui-open', { ID: plugin, Plugin: { Page: page, Files: files } }).then(
    (r) => {
      open = r;
      if (closed) return void work('plugin-ui-close', { ID: plugin, Plugin: { Session: r.Session } }).catch(() => {});
      frame.title = r.Name;
      frame.src = r.URL;
      box.append(frame);
    },
    (e) => !closed && over1(e.message),
  );
  return host;
}
const clipText = (v, n) => (typeof v === 'string' ? v : '').slice(0, n);
// pickForPage: the person chooses, and only then the page learns about a file.
function pickForPage(title, who, folder, types) {
  return new Promise((ok) => {
    const d = over(title || (folder ? 'Папка хранилища' : 'Файл хранилища'), `<div class="picker"><p class="hint">Доступ предоставляется плагину «${esc(who)}».</p><input type="search" placeholder="Найти" aria-label="Найти"><div class="pickList"></div></div>`);
    const box = d.querySelector('.pickList');
    let chosen = '';
    const fits = (x) => !types?.length || folder || types.includes(x.Name.split('.').pop().toLowerCase());
    itemSearch(d.querySelector('input'), box, folder, (x) => (fits(x) ? pickItemRow(x) : ''), 'Подходящие файлы отсутствуют.');
    box.onclick = (e) => {
      const b = e.target.closest('[data-ps]');
      if (b) (chosen = b.dataset.ps), d.close();
    };
    d.addEventListener('close', () => ok(chosen));
  });
}

/* The menu of a file or folder */
function pluginActs(folder, name) {
  const ext = folder ? '' : name.split('.').pop().toLowerCase();
  const fits = (m) => m && (folder ? m.folders : m.files?.includes('*') || m.files?.includes(ext));
  return (data.Plugins || []).flatMap((p) => [
    ...(p.Pages || []).filter((x) => fits(x.Menu)).map((x) => [`plugin/${p.ID}/ui/${x.ID}`, esc(x.Menu.title || x.Name), x.Icon && paths[x.Icon] ? x.Icon : 'chart', p.Name]),
    ...(p.Tools || []).filter((x) => fits(x.Menu)).map((x) => [`plugin/${p.ID}/tool/${x.ID}/${x.Param}`, esc(x.Menu.title || x.Name), x.Icon && paths[x.Icon] ? x.Icon : 'play', p.Name]),
  ]);
}
function pluginAct(act, folder, id) {
  const [, plugin, kind, what, param] = act.split('/'),
    ref = folder ? 'folder:' + id : id;
  if (sheetState) closeLayer($('sheet'));
  if (kind === 'ui') return openPluginPage(plugin, what, [ref]);
  tplOpen = { t: { ID: `${plugin}:${what}` }, values: { [param]: ref } };
  go(`new/templates/${plugin}:${what}`);
}
