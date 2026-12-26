/* Plugins: what is installed, installing and updating, access to GitHub, and
   the pages of plugins. A page runs in a frame without an origin; it reaches
   Main only through frameHost below, which knows every call it may make. */

const plugAccess = {
  'tasks.submit': ['Запуск своих инструментов', 'Страница запускает инструменты этого плагина от вашего имени.'],
  'tasks.read': ['Состояние своих запусков', 'Ход, журнал и результаты запусков этого плагина.'],
  'tasks.cancel': ['Отмена своих запусков', ''],
  'files.read.selected': ['Чтение выбранных файлов', 'Только файлы и папки, которые вы укажете сами.'],
  'files.write.outputs': ['Сохранение результатов', 'Новые файлы в хранилище.'],
  'files.manage': ['Изменение выбранных файлов', 'Копирование, перемещение и удаление выбранных файлов.', true],
  'files.mount': ['Подключение выбранных папок', 'Папки хранилища открываются внутри запуска.'],
  'settings.store': ['Хранение своих настроек', 'До 256 КиБ для каждого пользователя.'],
  'code.native': ['Программы без изоляции', 'Код выполняется с правами агента: ему доступны сеть и файлы устройства. Только на доверенных устройствах.', true],
  'environment.install': ['Подготовка окружения', 'Загрузка пакетов и команды подготовки на устройстве.', true],
  gpu: ['Видеокарта', ''],
  network: ['Доступ к сети', 'Контейнеры плагина получают сеть, уведомления уходят на внешние адреса.', true],
  'secrets.selected': ['Выбранные секреты', 'Значения секретов, которые вы укажете, получает программа плагина.', true],
};
const plugKinds = { native: 'без изоляции', container: 'контейнер', wasm: 'WebAssembly', profile: 'программа устройства', builtin: 'средства Орбиты' };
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
function renderPlugins(force = false) {
  const [, id = '', sub = '', a = '', b = ''] = location.hash.slice(1).split('/');
  const link = (data.Plugins || []).find((p) => p.ID === id);
  const next = [location.hash, sub === 'ui' ? link?.Rev : JSON.stringify((data.Plugins || []).map((p) => [p.ID, p.Rev]))].join('|');
  if (!force && next === plugKey) return;
  plugKey = next;
  plugPage?.close();
  plugPage = null;
  const box = $('pluginsBody');
  $('titleRow').hidden = !!id;
  if (id === 'github') return void gitPage(box, sub, a, b);
  if (sub === 'ui') return void pagePage(box, id, a);
  if (id) return void pluginCard(box, id);
  pluginList(box);
}
// A page does not work on unseen; its frame goes when the section does.
function leavePlugins() {
  plugPage?.close();
  plugPage = null;
  plugKey = '';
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
    }).join('') || `<div class="quiet plugEmpty"><p>${list.length ? 'Ничего не найдено.' : 'Плагины добавляют инструменты и страницы: обработку медиа, модели, отчёты.'}</p>${!list.length && manage ? '<button class="primary" data-plug-add>Установить плагин</button>' : ''}</div>`, true);
  };
  paint();
  $('plugQ').oninput = (e) => ((plugQuery = e.target.value), paint());
  if (manage) $('plugAdd').onclick = () => installDialog();
}
const pluginMark = (p) => `<span class="ic">${p.Icon ? `<img src="${esc(p.Icon)}" alt="">` : icon('share', 20)}</span>`;

/* Installing */
async function installDialog(repo = '', source = null) {
  let conns = [];
  modal('Установить плагин', loading);
  conns = await work('github-connections').catch(() => []);
  if (!$('modal').open) return;
  show($('modal'), 'Установить плагин', `<form class="grid" id="plugForm">
<div class="chips" role="tablist"><button type="button" role="tab" aria-selected="true" data-psrc="github">GitHub</button><button type="button" role="tab" aria-selected="false" data-psrc="zip">ZIP-архив</button></div>
<div class="grid" id="psGit"><label>Подключение<select id="psConn"><option value="">Публичный репозиторий</option>${conns.map((c) => opt(c.ID, `${c.Name}${c.Account ? ' (' + c.Account + ')' : ''}`, source?.Connection || '')).join('')}</select></label>
<label>Репозиторий<input id="psRepo" value="${esc(repo)}" placeholder="owner/repo или https://github.com/…" autocomplete="off" spellcheck="false" list="psRepos"></label><datalist id="psRepos"></datalist><small class="hint" id="psNote"></small>
<details class="more"><summary>Версия и папка</summary><div class="grid"><label>Релиз, тег, ветка или commit<input id="psRef" value="${esc(source?.Ref || '')}" placeholder="Последний релиз" autocomplete="off" spellcheck="false" list="psRefs"></label><datalist id="psRefs"></datalist><button type="button" class="ghost fit" id="psLoad">Показать версии</button><label>Папка плагина в репозитории<input id="psPath" value="${esc(source?.Path || '')}" autocomplete="off" spellcheck="false"></label></div></details>
<p class="hint">Для приватного репозитория <a href="#plugins/github">подключите GitHub</a>.</p></div>
<div class="grid" id="psZip" hidden><label class="button filePick">${icon('upload', 16)}<span id="psName">Выбрать архив</span><input type="file" id="psFile" accept=".zip" hidden></label><p class="hint">Архив с файлом plugin.yaml, до 64 МиБ.</p></div>
<div class="actions"><button class="primary" id="psGo">Проверить</button></div></form>`);
  const form = $('plugForm');
  let kind = 'github';
  form.querySelector('.chips').onclick = (e) => {
    const b = e.target.closest('[data-psrc]');
    if (!b) return;
    kind = b.dataset.psrc;
    for (const x of form.querySelectorAll('[data-psrc]')) x.setAttribute('aria-selected', x === b);
    $('psGit').hidden = kind !== 'github';
    $('psZip').hidden = kind !== 'zip';
  };
  const repos = async () => {
    $('psNote').textContent = '';
    put($('psRepos'), '', true);
    if (!$('psConn').value) return;
    try {
      const list = await work('github-repos', { ID: $('psConn').value });
      put($('psRepos'), list.map((r) => `<option value="${esc(r.full_name)}">${esc(r.description || '')}</option>`).join(''), true);
      $('psNote').textContent = list.length ? `Доступно репозиториев: ${list.length}. Начните вводить название.` : 'Репозитории не выбраны. Откройте подключение и выберите их в GitHub.';
    } catch (e) {
      $('psNote').textContent = e.message;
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
    $('psGo').textContent = 'Загрузка и проверка…';
    let gone = false;
    const left = () => (gone = true);
    $('modal').addEventListener('close', left, { once: true });
    try {
      let ask = { Source: from() };
      if (kind === 'zip') {
        if (!$('psFile').files[0]) throw Error('Выберите архив');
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
      if ($('psGo')) ($('psGo').disabled = false), ($('psGo').textContent = 'Проверить');
    }
  };
}
const permRow = (p, isNew) => `<li class="${plugAccess[p]?.[2] ? 'risky' : ''}"><b>${esc(plugAccess[p]?.[0] || p)}${isNew ? ' <i class="new">новое</i>' : ''}</b>${plugAccess[p]?.[1] ? `<small>${esc(plugAccess[p][1])}</small>` : ''}</li>`;
const needRows = (needs) => needs.map((n) => `<li><b>${esc(n.Title || n.Tool)}</b><small>${esc(n.Want)}${n.License ? ', ' + esc(n.License) : ''}${n.Homepage ? `, <a href="${esc(n.Homepage)}" target="_blank" rel="noreferrer">сайт</a>` : ''}</small></li>`).join('');
const dropPreview = (Token) => work('plugin-cancel', { Plugin: { Token } }).catch(() => {});
// consentDialog shows exactly what is about to be installed.
function consentDialog(p) {
  const m = p.Manifest,
    ch = p.Change,
    fresh = new Set(ch?.Permissions || []);
  const title = { new: 'Установка', update: 'Обновление', older: 'Возврат к более ранней версии', same: 'Переустановка' }[p.State];
  const files = ch ? [['Добавлены', ch.Added], ['Изменены', ch.Changed], ['Удалены', ch.Removed]].filter(([, l]) => l?.length) : [];
  modal(`${title}: ${m.name}`, `<div class="plugConsent"><header>${pluginMark({ Icon: p.Icon })}<div><b>${esc(m.name)} ${esc(m.version)}</b><small>${esc(m.author)}, ${esc(m.license)}<br>${plugSource(p.Source)} ${plugRef(p.Source)}</small></div></header>
<p>${esc(m.description || '')}</p>
${p.Problem ? `<p class="fit bad">Установка невозможна: ${esc(p.Problem)}</p>` : ''}
${p.OtherSource ? `<label class="fit wait check"><input type="checkbox" id="pcOther">Установленный плагин получен из другого источника: ${esc(p.OtherSource)}. Доверяю новому источнику</label>` : ''}
${(p.Warnings || []).map((w) => `<p class="fit wait slim">${esc(w)}</p>`).join('')}
<h3>Разрешения</h3>${m.permissions?.length ? `<ul class="permList">${[...m.permissions].sort((a, b) => fresh.has(b) - fresh.has(a)).map((x) => permRow(x, fresh.has(x))).join('')}</ul>` : '<p class="hint">Плагин не запрашивает разрешений.</p>'}
<h3>Инструменты</h3><ul class="permList">${(p.Tools || []).map((t) => `<li><b>${esc(t.Name)}</b><small>${[plugKinds[t.Isolation], t.Kind === 'chain' ? 'цепочка' : '', ...(t.Resources || [])].filter(Boolean).map(esc).join(', ')}</small></li>`).join('')}${(m.ui || []).map((u) => `<li><b>${esc(u.name)}</b><small>страница</small></li>`).join('')}</ul>
${p.Needs?.length ? `<h3>Требуется на устройствах</h3><ul class="permList">${needRows(p.Needs)}</ul>` : ''}
${p.Images?.length || p.Packages?.length || p.Setup?.length ? `<details class="more"><summary>Что загружается на устройства</summary><ul class="codeList">${[...(p.Images || []).map((x) => 'Образ ' + x), ...(p.Packages || []).map((x) => 'Пакет Python ' + x), ...(p.Setup || []).map((x) => 'Команда: ' + x)].map((x) => `<li><code>${esc(x)}</code></li>`).join('')}</ul></details>` : ''}
${ch ? `<details class="more" ${p.State === 'same' ? '' : 'open'}><summary>Изменения с версии ${esc(ch.From)}</summary>${files.map(([t, l]) => `<p><b>${t}: ${l.length}</b></p><p class="hint">${l.map(esc).join(', ')}</p>`).join('') || '<p class="hint">Содержимое не изменилось.</p>'}${ch.Tools?.length ? `<p class="fit wait slim">Больше нет инструментов: ${ch.Tools.map(esc).join(', ')}</p>` : ''}${ch.Manifest?.length ? `<pre class="diff">${ch.Manifest.map((l) => `<span class="${l[0] === '+' ? 'add' : 'del'}">${esc(l)}</span>`).join('\n')}</pre>` : ''}</details>` : ''}
${p.Readme ? `<details class="more"><summary>README</summary><pre class="readme">${esc(p.Readme)}</pre></details>` : ''}
<p class="hint">Файлов: ${p.Files}, ${size(p.Size)}. SHA-256 <code>${p.Hash.slice(0, 16)}…</code></p>
<div class="actions"><button type="button" class="ghost" id="pcNo">Отмена</button><button type="button" class="primary" id="pcYes" ${p.Problem ? 'disabled' : ''}>${{ new: 'Установить и разрешить', update: 'Обновить и разрешить', older: 'Установить эту версию', same: 'Переустановить' }[p.State]}</button></div></div>`);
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
${a ? `<div class="fit ${a.Problem ? 'wait' : 'ok'} plugNew"><span>Доступна ${esc(a.Version ? 'версия ' + a.Version : 'новая версия ветки ' + a.Ref)}${a.Problem ? ': ' + esc(a.Problem) : ''}${a.Manual ? '. Проверьте перед установкой: ' + esc(a.Manual) : ''}${a.Permissions?.length ? `. Запрашивает дополнительно: ${a.Permissions.map((x) => esc(plugAccess[x]?.[0] || x)).join(', ')}` : ''}${a.URL ? ` <a href="${esc(a.URL)}" target="_blank" rel="noreferrer">Описание</a>` : ''}</span>${manage && !a.Problem ? `<button type="button" class="primary" data-plug="update">Обновить</button>` : ''}</div>` : ''}
<div class="row">${on ? (p.Pages || []).filter((x) => x.placement !== 'dialog').map((x) => `<a class="button primary" href="#plugins/${esc(p.ID)}/ui/${esc(x.id)}">${plugIcon(x.icon, 'chart')}${esc(x.name)}</a>`).join('') : ''}
${manage ? btn(p.Disabled ? 'enable' : 'disable', p.Disabled ? 'Включить' : 'Выключить', p.Disabled ? 'play' : 'pause') : ''}${p.Settings?.length && !p.Removed ? btn('settings', 'Настроить', 'settings') : ''}
${btn('readme', 'Документация', 'journal')}${p.Docs || p.Homepage ? `<a class="button" href="${esc(p.Docs || p.Homepage)}" target="_blank" rel="noreferrer">${icon('external', 16)}Сайт</a>` : ''}
${manage ? `<button type="button" id="plugMore">${icon('more', 16)}Ещё</button>` : ''}${p.Removed && plugHas(p, 'manage') ? btn('purge', 'Удалить данные', 'trash') : ''}</div></div>
${block('Инструменты', p.Tools.length ? `<ul class="plugTools">${p.Tools.map((t) => `<li>${plugIcon(t.Icon, t.Kind === 'chain' ? 'share' : 'tasks')}<div><b>${esc(t.Name)}</b><small>${esc(t.Description || '')}</small><small class="muted">${[t.Category, plugKinds[t.Isolation], t.Kind === 'chain' ? 'цепочка' : '', ...(t.Resources || []), t.Hidden ? 'внутренний' : ''].filter(Boolean).map(esc).join(' · ')}</small></div>${on && t.May && !t.Hidden ? `<a class="button" href="#new/templates/${esc(t.ID)}">Открыть</a>` : ''}</li>`).join('')}</ul>` : '<p class="hint">Доступных инструментов нет.</p>')}
${p.Permissions?.length ? block('Разрешения', `<ul class="permList">${p.Permissions.map((x) => permRow(x)).join('')}</ul>${(p.Warnings || []).map((w) => `<p class="hint">${esc(w)}</p>`).join('')}`) : ''}
${p.Needs?.length ? block('Программы на устройствах', plugNeeds(p, manage)) : ''}
${manage && p.Uses?.length ? block('Где используется', `<ul class="permList">${p.Uses.map((u) => `<li><b>${esc(u.Name || u.ID.slice(0, 8))}</b><small>${{ rule: 'правило событий', schedule: 'расписание', template: 'шаблон', chain: 'активная цепочка', task: 'активная задача' }[u.Kind]}</small></li>`).join('')}</ul>`) : ''}
${manage && p.Source.Kind === 'github' ? block('Обновления', `<div class="setRows">${setRow('Проверять наличие новых версий', p.CheckError ? 'Последняя проверка не удалась: ' + esc(p.CheckError) : p.Checked ? 'Проверено ' + ago(p.Checked) : 'Каждые 6 часов', toggle('puCheck', p.AutoCheck, 'Проверять наличие новых версий'))}${setRow('Устанавливать автоматически', 'Новый код начнёт работать без просмотра. Версии с дополнительными разрешениями всегда ждут подтверждения.', toggle('puAuto', p.AutoUpdate, 'Устанавливать автоматически'))}${setRow('Предварительные версии', 'Предлагать версии вида 2.0.0-rc.1.', toggle('puPre', p.Previews, 'Предварительные версии'))}</div>`) : ''}
${p.Versions?.length ? block('Версии', `<div class="tableWrap"><table class="files"><thead><tr><th>Версия</th><th>Источник</th><th>Установлена</th><th></th></tr></thead><tbody>${p.Versions.map((v) => `<tr><td><b>${esc(v.Version)}</b>${v.Current ? ' <span class="okText">текущая</span>' : ''}<small class="muted" title="${v.Hash}">SHA-256 ${v.Hash.slice(0, 12)}, ${size(v.Size)}</small></td><td>${plugSource(v.Source)} ${plugRef(v.Source)}</td><td>${stamp(v.Installed)}<small class="muted">${esc(v.InstalledBy)}</small></td><td>${!v.Current && manage ? `<button class="ghost" data-plugback="${v.N}" data-v="${esc(v.Version)}">Вернуться</button>` : ''}</td></tr>`).join('')}</tbody></table></div>`) : ''}
${p.Log?.length ? `<details class="block more"><summary>Журнал операций</summary><ul class="permList">${p.Log.slice(0, 50).map((e) => `<li><b>${plugEvents[e.What] || esc(e.What)}</b><small>${stamp(e.At)}, ${esc(e.By)}${e.Detail ? '. ' + esc(e.Detail) : ''}${e.Error ? `. <span class="badText">${esc(e.Error)}</span>` : ''}</small></li>`).join('')}</ul></details>` : ''}`, true);
  box.onclick = (e) => {
    const b = e.target.closest('[data-plug],[data-plugback],[data-plugtool]');
    if (e.target.closest('#plugMore'))
      return popMenu([['check', 'Проверить обновления', 'repeat'], ['other', 'Установить другую версию', 'download'], ['access', 'Доступ пользователей', 'users'], null, ['verify', 'Проверить пакет', 'shield'], ['reinstall', 'Переустановить', 'undo'], null, ['delete', 'Удалить', 'trash']].filter((x) => p.Source.Kind === 'github' || x?.[0] !== 'check'), $('plugMore'), (k) => plugAct(p, k));
    if (!b) return;
    b.disabled = true;
    (b.dataset.plugback ? plugBack(p, +b.dataset.plugback, b.dataset.v) : b.dataset.plugtool ? plugTool(p, b.dataset) : plugAct(p, b.dataset.plug)).catch(fail).finally(() => (b.disabled = false));
  };
  for (const [el, k] of [['puCheck', 'AutoCheck'], ['puAuto', 'AutoUpdate'], ['puPre', 'Previews']])
    if ($(el))
      $(el).onchange = async (e) => {
        try {
          if (k === 'AutoUpdate' && e.target.checked && !(await ask('Устанавливать новые версии автоматически?', 'Код новых версий начнёт выполняться без вашего просмотра. Включайте это только для источников, которым полностью доверяете.', 'Включить'))) return void (e.target.checked = false);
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
  return `<ul class="plugTools">${p.Needs.map((n) => {
    const have = Object.entries(n.Have || {}),
      lack = Object.entries(n.Lack || {});
    return `<li>${icon(manage && !have.length ? 'help' : 'check', 18)}<div><b>${esc(n.Title || n.Tool)}</b><small>${esc(n.Want)}${n.Platforms?.length ? ', ' + n.Platforms.map(esc).join(', ') : ''}${n.License ? ', ' + esc(n.License) : ''}${n.Homepage ? `, <a href="${esc(n.Homepage)}" target="_blank" rel="noreferrer">сайт</a>` : ''}</small>${manage ? `<ul class="planDevs">${have.map(([d, v]) => `<li><i class="dot idle"></i><span>${esc(d)}</span><small>${esc(v)}${n.Orders?.[d] !== undefined ? ` <button class="link" data-plugtool="remove" data-tool="${esc(n.Tool)}" data-device="${esc(d)}">Убрать</button>` : ''}</small></li>`).join('')}${lack.map(([d, why]) => `<li class="off"><i class="dot paused"></i><span>${esc(d)}</span><small>${esc(n.Orders?.[d] || why)}${n.Install && n.Orders?.[d] === undefined ? ` <button class="link" data-plugtool="install" data-tool="${esc(n.Tool)}" data-device="${esc(d)}">Подготовить</button>` : ''}</small></li>`).join('')}</ul>` : ''}</div></li>`;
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
  if (!x) throw Error(`Для этого устройства плагин не предлагает установку. Установите ${n.Title || n.Tool} самостоятельно`);
  if (!(await ask(`Подготовить ${n.Title || n.Tool} на устройстве ${d.device}?`, `Агент загрузит ${x.url}, проверит SHA-256 ${x.sha256} и будет запускать программу без изоляции. Лицензия: ${n.License || 'не указана'}.`, 'Загрузить'))) return;
  await work('plugin-tool-install', { ID: p.ID, Plugin: { Tool: d.tool, Device: d.device, Hash: x.sha256 } });
  toast('Устройство начнёт загрузку в течение нескольких секунд');
  plugAgain();
}
async function plugBack(p, n, v) {
  if (!(await ask(`Вернуться к версии ${v}?`, 'Новые запуски будут использовать эту версию. Уже принятые задачи продолжатся со своей. Автоматическая установка обновлений выключится.', 'Вернуться'))) return;
  await work('plugin-rollback', { ID: p.ID, Version: n });
  toast(`Текущая версия: ${v}`);
  plugAgain();
}
const usesText = (u) => {
  const n = (k) => u.Uses.filter((x) => x.Kind === k).length;
  const list = [[n('rule'), 'правило', 'правила', 'правил'], [n('schedule'), 'расписание', 'расписания', 'расписаний'], [n('template'), 'шаблон', 'шаблона', 'шаблонов']].filter(([c]) => c).map((x) => count(...x));
  return (list.length ? `Инструменты используют: ${list.join(', ')}; их запуски начнут завершаться ошибкой. ` : '') + (u.Active ? `Активных запусков: ${u.Active}, они продолжатся. ` : '');
};
async function plugAct(p, what) {
  const ID = p.ID;
  if (what === 'enable') {
    await work('plugin-enable', { ID });
    toast('Плагин включён');
  } else if (what === 'disable') {
    const u = await work('plugin-uses', { ID });
    if (!(await ask('Выключить плагин?', usesText(u) + 'Инструменты и страницы станут недоступны. Настройки, история и результаты сохранятся.', 'Выключить'))) return;
    await work('plugin-disable', { ID });
    toast('Плагин выключен');
  } else if (what === 'check') {
    const r = await work('plugin-check', { ID });
    toast(r.Available ? 'Найдена новая версия' : 'Установлена последняя версия');
  } else if (what === 'update') {
    toast('Загрузка новой версии');
    return consentDialog(await work('plugin-preview', { Plugin: { Source: { ...p.Source, RefKind: p.Available.RefKind, Ref: p.Available.Ref } } }, 600000));
  } else if (what === 'other') return installDialog(p.Source.Repo || '', { ...p.Source, Ref: '' });
  else if (what === 'verify') {
    const r = await work('plugin-verify', { ID }, 600000);
    return r.OK ? toast('Пакет исправен') : ask('Пакет повреждён или недоступен', r.Error + '. Переустановка вернёт то же содержимое.', 'Переустановить').then((y) => y && plugAct(p, 'reinstall'));
  } else if (what === 'reinstall') {
    await work('plugin-reinstall', { ID }, 600000);
    toast('Пакет восстановлен');
  } else if (what === 'readme') {
    const { Text } = await work('plugin-file', { ID, Plugin: { File: 'README.md' } }).catch(() => ({ Text: '' }));
    return modal('Документация: ' + p.Name, Text ? `<pre class="readme">${esc(Text)}</pre>` : '<p class="quiet">В пакете нет README.</p>');
  } else if (what === 'settings') {
    return formModal('Настройки: ' + p.Name, `<form class="grid" id="plugSet"><div class="grid paramGrid">${paramForm(p.Settings, p.Values || {})}</div><div class="actions"><button class="primary">Сохранить</button></div></form>`, async () => {
      try {
        await work('plugin-settings', { ID, Plugin: { Settings: readParams($('plugSet')) } });
      } catch (e) {
        if (!e.list || showParamErrors($('plugSet'), e.list).length) throw e;
        return;
      }
      closeLayer($('modal'));
      toast('Настройки сохранены. Они действуют для новых запусков');
      plugAgain();
    });
  } else if (what === 'access') return plugAccessDialog(p);
  else if (what === 'delete') {
    const u = await work('plugin-uses', { ID });
    const d = over('Удалить плагин?', `<form class="grid"><p>${esc(usesText(u))}Задачи, результаты и файлы сохранятся.</p><label class="check"><input type="checkbox" name="all">Удалить также настройки и данные плагина</label><div class="actions"><button type="button" class="ghost" data-no>Отмена</button><button class="danger">Удалить</button></div></form>`);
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
    if (!(await ask('Удалить данные плагина?', 'Настройки и сохранённые значения страниц будут удалены. Результаты задач и файлы останутся.', 'Удалить'))) return;
    const r = await work('plugin-purge', { ID });
    toast(r?.Waits ? 'Данные удалены. Запись исчезнет после завершения активных запусков' : 'Данные удалены');
    plugKey = '';
    return go('plugins');
  }
  plugAgain();
}
function plugAccessDialog(p) {
  const users = [{ ID: '*', Name: 'Все пользователи' }, ...(data.Hosting?.Tenants || [])];
  const cols = [['view', 'Просмотр'], ['run', 'Все инструменты'], ...p.Tools.filter((t) => !t.Hidden).map((t) => ['run:' + t.Tool, t.Name]), ['configure', 'Настройка']];
  const hidden = Object.keys(p.Access || {}).filter((id) => !users.some((u) => u.ID === id)).length;
  formModal('Доступ: ' + p.Name, `<form class="grid"><div class="tableWrap"><table class="files access"><thead><tr><th>Пользователь</th>${cols.map(([, n]) => `<th>${esc(n)}</th>`).join('')}</tr></thead><tbody>${users.map((u) => `<tr><td>${esc(u.Name)}</td>${cols.map(([k, n]) => `<td><input type="checkbox" data-who="${esc(u.ID)}" value="${esc(k)}" aria-label="${esc(u.Name)}: ${esc(n)}" ${p.Access?.[u.ID]?.includes(k) ? 'checked' : ''}></td>`).join('')}</tr>`).join('')}</tbody></table></div>${hidden ? `<p class="fit wait slim">Есть назначения, которых нет в таблице: ${count(hidden, 'пользователь', 'пользователя', 'пользователей')}. Они сохранятся без изменений.</p>` : ''}<p class="hint">Право запуска не требует права на собственный код: версия подтверждена при установке. Задачи пользователей выполняются только на открытых для них устройствах.</p><div class="actions"><button class="primary">Сохранить</button></div></form>`, async () => {
    // Only what was changed here: the table may show less than there is, and
    // somebody else may be changing the rest.
    const Changed = {};
    for (const x of $('modalBody').querySelectorAll('[data-who]')) if (x.checked !== x.defaultChecked) (Changed[x.dataset.who] ||= {})[x.value] = x.checked;
    await work('plugin-access', { ID: p.ID, Plugin: { Changed } });
    closeLayer($('modal'));
    toast('Доступ сохранён');
    plugAgain();
  });
}
document.addEventListener('click', (e) => e.target.closest('[data-plug-add]') && installDialog());

/* Access to GitHub */
async function gitPage(box, sub, state, code) {
  box._card = '';
  const at = (h) => history.replaceState(null, '', h);
  let note = '';
  if (sub === 'finish') {
    at('#plugins/github'); // the code works once and need not stay in the address
    plugKey = '';
    put(box, loading, true);
    try {
      const r = await work('github-finish', { GitHub: { State: state, Code: code } });
      if (r.Install) note = `<div class="fit ok plugNew"><span>Приложение создано. Выберите репозитории, которые будет видеть Орбита.</span><a class="button primary" href="${esc(r.Install)}">Выбрать репозитории</a></div>`;
      else toast(r.Login ? 'Вход выполнен: ' + r.Login : 'GitHub подключён');
    } catch (e) {
      note = `<p class="fit bad">${esc(e.message)}</p>`;
    }
  } else if (sub === 'refused') {
    at('#plugins/github');
    note = '<p class="fit wait">GitHub не подтвердил подключение. Повторите его.</p>';
  }
  let list = await work('github-connections').catch((e) => ((note += `<p class="fit bad">${esc(e.message)}</p>`), []));
  if (sub === 'installed') {
    at('#plugins/github');
    await Promise.allSettled(list.filter((c) => c.Manage && c.Kind === 'app').map((c) => work('github-refresh', { ID: c.ID })));
    list = await work('github-connections').catch(() => list);
    toast('Список репозиториев обновлён');
  }
  if (!location.hash.startsWith('#plugins/github')) return;
  const users = data.Hosting?.Tenants || [],
    owner = role !== 'tenant';
  put(box, `<p class="ntBack"><a href="#plugins">${icon('undo', 16)}Плагины</a><b>Подключения GitHub</b></p>${note}
<p class="lead">Нужны только для приватных репозиториев. Ключи хранятся на Main в зашифрованном виде и не передаются устройствам и страницам плагинов.</p>
${owner ? `<div class="row"><button class="primary" data-git="app">${icon('git', 16)}Подключить GitHub</button><button data-git="own">Указать своё приложение</button><button class="ghost" data-git="token">Использовать токен</button></div>` : ''}
<div class="plugConns">${list.map((c) => `<article class="autoCard"><div><b>${esc(c.Name)}</b><small>${c.Kind === 'app' ? 'GitHub App' : 'Токен'}${c.Account ? ', ' + esc(c.Account) : ''}${c.Checked ? '. Проверено ' + ago(c.Checked) : ''}</small>${c.Error ? `<small class="badText">${esc(c.Error)}</small>` : ''}
${c.Manage && c.Kind === 'app' ? (c.Installs?.length ? c.Installs.map((i) => `<small>${esc(i.Account)}: ${i.Selection === 'all' ? 'все репозитории' : 'выбранные репозитории'}${i.Suspended ? ', <span class="badText">приостановлено</span>' : ''} ${i.URL ? `<a href="${esc(i.URL)}" target="_blank" rel="noreferrer">Изменить в GitHub</a>` : ''}</small>`).join('') : '<small class="warnText">Репозитории ещё не выбраны.</small>') : ''}
${c.Manage && c.Users?.length ? `<small>Доступ: ${c.Users.map((u) => esc(ownerName(u))).join(', ')}</small>` : ''}${c.Login ? `<small>Вы вошли как ${esc(c.Login)}</small>` : ''}</div>
<div class="ops">${c.Install ? `<a class="button" href="${esc(c.Install)}">Выбрать репозитории</a>` : ''}<button class="ghost" data-git="repos" data-id="${c.ID}">Репозитории</button>${c.Manage ? `<button class="ghost" data-git="refresh" data-id="${c.ID}">Обновить</button>${users.length ? `<button class="ghost" data-git="users" data-id="${c.ID}">Доступ</button>` : ''}<button class="ghost danger" data-git="remove" data-id="${c.ID}">Удалить</button>` : c.CanLogin ? `<button data-git="${c.Login ? 'logout' : 'login'}" data-id="${c.ID}">${c.Login ? 'Выйти' : 'Войти в GitHub'}</button>` : ''}</div></article>`).join('') || '<p class="quiet">Подключений нет.</p>'}</div>`, true);
  box.onclick = async (e) => {
    const b = e.target.closest('[data-git]');
    if (!b) return;
    b.disabled = true;
    const c = list.find((x) => x.ID === b.dataset.id);
    try {
      await gitAct(b.dataset.git, c, users);
    } catch (err) {
      fail(err);
    }
    b.disabled = false;
  };
}
async function gitAct(what, c, users) {
  const again = () => renderPlugins(true),
    Origin = data.Settings?.PublicURL || location.origin;
  if (what === 'app')
    return formModal('Подключить GitHub', `<form class="grid"><p>GitHub создаст приложение для этого кластера с правом только читать содержимое. Затем вы выберете репозитории.</p><label>Организация<input id="gaOrg" placeholder="Личный аккаунт" autocomplete="off" spellcheck="false"></label><label>Название приложения<input id="gaName" maxlength="34" placeholder="Подберётся автоматически" autocomplete="off"></label><p class="hint">Вы вернётесь по адресу ${esc(Origin)}. Он должен открываться в этом браузере${Origin !== location.origin ? '; сейчас панель открыта по другому адресу, поэтому после возврата потребуется войти и начать заново. Откройте панель по этому адресу' : ''}.</p><div class="actions"><button class="primary">Продолжить</button></div></form>`, async () => {
      const r = await work('github-app-start', { GitHub: { Origin, Org: $('gaOrg').value.trim(), Name: $('gaName').value.trim() } });
      location.assign(r.URL);
    });
  if (what === 'own')
    return formModal('Своё приложение GitHub', `<form class="grid"><p class="hint">Создайте GitHub App с правом Contents: read, установите его на репозитории и создайте закрытый ключ. Адрес возврата для входа пользователей: <code>${esc(Origin)}/github/callback</code></p><label>App ID<input id="goID" type="number" min="1" required></label><label>Закрытый ключ (.pem)<textarea id="goKey" rows="5" required autocomplete="off" spellcheck="false"></textarea></label><label>Client secret<input id="goSecret" type="password" autocomplete="off" placeholder="Только для входа других пользователей"></label><div class="actions"><button class="primary">Подключить</button></div></form>`, async () => {
      await work('github-app-add', { GitHub: { AppID: +$('goID').value, Key: $('goKey').value, Secret: $('goSecret').value } });
      closeLayer($('modal'));
      again();
    });
  if (what === 'token')
    return formModal('Доступ по токену', `<form class="grid"><p class="hint">Запасной способ. Создайте fine-grained токен: только нужные репозитории, право Contents: read.</p><label>Название<input id="gtName" maxlength="60"></label><label>Токен<input id="gtToken" type="password" required autocomplete="off" placeholder="github_pat_…"></label><div class="actions"><button class="primary">Подключить</button></div></form>`, async () => {
      await work('github-token-add', { GitHub: { Name: $('gtName').value, Token: $('gtToken').value } });
      closeLayer($('modal'));
      again();
    });
  if (what === 'repos') {
    modal('Репозитории: ' + c.Name, loading);
    const list = await work('github-repos', { ID: c.ID });
    show($('modal'), 'Репозитории: ' + c.Name, `<div class="picker"><input type="search" id="grQ" placeholder="Найти" aria-label="Найти"><div class="pickList" id="grList"></div></div>`);
    const paint = () => put($('grList'), list.filter((r) => r.full_name.toLowerCase().includes($('grQ').value.toLowerCase())).slice(0, 200).map((r) => `<button type="button" class="pickRow" data-repo="${esc(r.full_name)}">${icon('git', 16)}<span>${esc(r.full_name)}</span><small>${r.private ? 'приватный' : ''}</small></button>`).join('') || '<p class="quiet">Репозиториев нет.</p>', true);
    paint();
    $('grQ').oninput = paint;
    $('grList').onclick = (e) => {
      const b = e.target.closest('[data-repo]');
      if (b) installDialog(b.dataset.repo, { Connection: c.ID });
    };
    return;
  }
  if (what === 'refresh') await work('github-refresh', { ID: c.ID });
  if (what === 'users')
    return formModal('Доступ: ' + c.Name, `<form class="grid"><p class="hint">Пользователь с правом управления плагинами увидит через подключение только те репозитории, которые GitHub открывает ему самому.</p>${users.map((u) => `<label class="check"><input type="checkbox" name="gu" value="${esc(u.ID)}" ${c.Users?.includes(u.ID) ? 'checked' : ''}>${esc(u.Name)}</label>`).join('')}<div class="actions"><button class="primary">Сохранить</button></div></form>`, async () => {
      await work('github-users', { ID: c.ID, GitHub: { Users: [...document.querySelectorAll('[name=gu]:checked')].map((x) => x.value) } });
      closeLayer($('modal'));
      again();
    });
  if (what === 'remove') {
    if (!(await ask('Удалить подключение?', 'Орбита забудет ключи. Установленные плагины продолжат работать, но не будут обновляться из приватных репозиториев. Приложение на GitHub останется: удалите его там, если оно больше не нужно.', 'Удалить'))) return;
    await work('github-remove', { ID: c.ID });
  }
  if (what === 'login') return location.assign((await work('github-user-start', { ID: c.ID, GitHub: { Origin } })).URL);
  if (what === 'logout') await work('github-user-remove', { ID: c.ID });
  again();
}

/* Pages of plugins */
async function pagePage(box, id, page) {
  box._card = '';
  const p = (data.Plugins || []).find((x) => x.ID === id),
    x = p?.Pages?.find((y) => y.ID === page);
  if (!x) return put(box, '<p class="quiet">Страница недоступна: плагин выключен, удалён или у вас нет права на него. <a href="#plugins">Все плагины</a></p>', true);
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
    put(box, `<div class="quiet"><p>${esc(text)}</p><button class="primary">Открыть заново</button></div>`, true);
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
    const d = over(title || (folder ? 'Папка хранилища' : 'Файл хранилища'), `<div class="picker"><p class="hint">Доступ к выбранному получит плагин «${esc(who)}».</p><input type="search" placeholder="Найти" aria-label="Найти"><div class="pickList"></div></div>`);
    const box = d.querySelector('.pickList');
    let chosen = '';
    const fits = (x) => !types?.length || folder || types.includes(x.Name.split('.').pop().toLowerCase());
    itemSearch(d.querySelector('input'), box, folder, (x) => (fits(x) ? pickItemRow(x) : ''), 'Подходящих файлов нет.');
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
