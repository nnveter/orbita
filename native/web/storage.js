/* Storage: a file manager over the distributed storage. Files are split
   into chunks kept on devices; Main keeps only where the chunks lie. */

const fsState = { section: 'mine', cwd: '', query: '', type: '', view: localStorage.getItem('fs-view') || 'list', sort: localStorage.getItem('fs-sort') || 'name', back: false, selected: new Set() };
const fileTypes = {
  text: ['Текст', 'txt log csv tsv json jsonl md xml yaml yml ini conf sql py js ts go c h java sh'],
  image: ['Изображения', 'png jpg jpeg gif webp svg bmp avif'],
  video: ['Видео', 'mp4 webm mov mkv'],
  audio: ['Аудио', 'mp3 wav ogg flac m4a'],
  archive: ['Архивы', 'zip tar gz tgz 7z rar zst'],
};
const extsOf = (k) => fileTypes[k][1].split(' ');
const typeOf = (name) => Object.keys(fileTypes).find((k) => extsOf(k).includes(name.slice(name.lastIndexOf('.') + 1).toLowerCase())) || 'other';
const fileIcon = (name) => (typeOf(name) === 'image' || typeOf(name) === 'video' ? 'image' : 'file');
const baseName = (p) => p.slice(p.lastIndexOf('/') + 1);
const parentPath = (p) => (p.includes('/') ? p.slice(0, p.lastIndexOf('/')) : '');
const isUnder = (p, dir) => !dir || p === dir || p.startsWith(dir + '/');
const joinPath = (...parts) => parts.filter(Boolean).join('/');
const fsApi = (body) => api('storage/fs', body);
// size shows bytes in readable units; small files are not rounded to zero.
const size = (b) => (b < 1024 ? `${b} Б` : b < 1048576 ? `${nf(b / 1024, b < 10240 ? 1 : 0)} КиБ` : gib(b / 1048576));
const download = async (body) => {
  // The browser would show an error page in place of the panel.
  const f = body.IDs?.length === 1 && !body.Folders?.length && storedItems.get(body.IDs[0])?.file;
  if (f && f.Available < 1) throw new Error(`Файл недоступен: устройства с его данными не в сети${f.Away?.length ? ' (' + f.Away.join(', ') + ')' : ''}`);
  location.href = (await api('storage/link', body)).URL;
};

/* Lede: usage against the user's limit */
function storageLede() {
  const st = data.Storage || {};
  const t = st.Totals || {};
  const n = count(t.Files || 0, 'файл', 'файла', 'файлов');
  if (role === 'tenant' && !may('storage.files') && data.Account) {
    if (!can('storage')) return 'Устройства и бакеты, на которых хранятся данные кластера.';
    const q = data.Account.Quota,
      used = data.Account.Usage?.StorageMiB || 0;
    if (q.StorageMiB === -1) return `Занято <b>${gib(used)}</b>; лимит хранилища не ограничен. ${n}.`;
    if (!q.StorageMiB) return '<b class="badText">Хранилище не входит в лимиты учётной записи.</b> Обратитесь к администратору.';
    const free = Math.max(0, q.StorageMiB - used);
    return `Занято <b>${gib(used)}</b> из ${gib(q.StorageMiB)}, свободно <b class="${free < q.StorageMiB / 10 ? 'warnText' : ''}">${gib(free)}</b>${t.Files ? `. ${n}` : ''}.`;
  }
  return `${n}, ${size(t.Bytes || 0)}. ${t.S3Files ? `В папках S3: ${count(t.S3Files, 'файл', 'файла', 'файлов')}, ${size(t.S3Bytes)}. ` : ''}${(st.S3Targets || []).some((x) => x.Store) && !(st.Devices || []).length ? 'Данные хранятся в S3.' : (st.Devices || []).length ? `Свободно <b>${size(st.Free || 0)}</b>.` : '<b class="warnText">Устройства хранения не подключены.</b>'}${st.OnMainMiB ? ` <span title="Временно размещённые на Main данные переносятся на устройства хранения">Ожидает переноса: <b class="warnText">${gib(st.OnMainMiB)}</b>.</span>` : ''}`;
}

// usageBar shows the user's limit as a meter above the files.
function usageBar() {
  if (role !== 'tenant' || may('storage.files') || !data.Account) return '';
  const q = data.Account.Quota,
    used = data.Account.Usage?.StorageMiB || 0;
  if (!(q.StorageMiB > 0)) return '';
  const pct = Math.min(100, (100 * used) / q.StorageMiB);
  return `<div class="usage"><div class="track thin"><span class="seg${pct > 90 ? ' full' : ''}" style="left:0;width:${pct}%"></span></div></div>`;
}

function copiesText(f) {
  if (f.Source) return ['<span class="chipTag">S3</span>', 'Файл хранится в подключённом бакете, копий в кластере нет.'];
  if (f.Available < 1) return [`<span class="badText">${f.Available ? `доступно ${Math.floor(f.Available * 100)}%` : 'недоступен'}</span>`, `${f.Available ? 'Часть данных недоступна' : 'Данные недоступны'}: устройства с их копиями не в сети${f.Away?.length ? ' (' + esc(f.Away.join(', ')) + ')' : ''}.`];
  if (f.OnMain) return ['<span class="warnText">ожидает переноса</span>', 'Часть данных временно хранит Main.'];
  const computers = new Set((data.Storage?.Devices || []).map((d) => d.Machine)).size;
  if (f.Copies < f.Replicas && computers && computers <= f.Copies)
    return [`<span class="warnText">${f.Copies} из ${f.Replicas}</span>`, `Компьютеров для хранения: ${computers}; недостающие копии появятся при подключении других компьютеров.`];
  if (f.Copies < f.Replicas) return [`<span class="warnText">${f.Copies} из ${f.Replicas}</span>`, 'Недостающие копии создаются автоматически.'];
  return [`<span class="okText">${f.Copies}</span>`, 'Все части доступны в заданном числе копий.'];
}

/* The page of the current folder. Rows shown before stay until new ones come. */
const fsPage = { key: '', rev: '', data: null, turn: 0, timer: 0, error: '' };
function pageQuery() {
  const type = fsState.type;
  return {
    Section: fsState.section,
    Folder: fsState.cwd,
    Query: fsState.query.trim(),
    Exts: !type ? [] : type === 'other' ? Object.keys(fileTypes).flatMap(extsOf) : extsOf(type),
    Other: type === 'other',
    Sort: fsState.sort,
    Back: fsState.back,
    Limit: fsState.rows || 300,
  };
}
function loadPage() {
  const q = pageQuery(),
    key = JSON.stringify(q),
    rev = filesRev();
  if (fsPage.key === key && fsPage.rev === rev) return;
  // Typing waits a little; the same list drawn anew waits for the rest of a burst.
  const typing = fsPage.data && fsPage.key && JSON.parse(fsPage.key).Query !== q.Query;
  const wait = !fsPage.data ? 0 : typing ? 200 : fsPage.key === key ? 500 : 0;
  Object.assign(fsPage, { key, rev });
  const turn = ++fsPage.turn;
  clearTimeout(fsPage.timer);
  fsPage.timer = setTimeout(async () => {
    try {
      const r = await listFiles(q);
      if (turn !== fsPage.turn) return;
      Object.assign(fsPage, { data: r, error: '' });
      const here = new Set([...r.Files.map((f) => f.ID), ...r.Folders.map((d) => 'D:' + d.Path)]);
      for (const id of [...fsState.selected]) if (!here.has(id)) fsState.selected.delete(id);
    } catch (e) {
      if (turn !== fsPage.turn) return;
      fsPage.error = e.message;
      setTimeout(() => turn === fsPage.turn && ((fsPage.key = ''), view === 'storage' && renderStorage()), 5000);
    }
    if (view === 'storage') renderStorage();
  }, wait);
}

/* Rendering */
function renderStorage() {
  const st = data.Storage || {};
  const files = can('storage') || may('storage.files');
  if (!files) fsState.section = 'place';
  const sec = fsState.section;
  const trashCount = st.Totals?.Trash || 0;
  const sections = [
    ['mine', 'Файлы'],
    ...(role === 'tenant' || st.Totals?.Shared ? [['shared', 'Доступные мне']] : []),
    ...(files ? [['auto', 'Автоматизация']] : []),
    ['trash', `Корзина${trashCount ? ` <em>${trashCount}</em>` : ''}`],
    ['access', 'Доступ и подключение'],
    ['place', may('storage.manage') ? 'Размещение' : 'Занятое место'],
  ].filter(([k]) => files || k === 'place');
  const nav = `<nav class="tabsBar" aria-label="Разделы хранилища">${sections.map(([k, t]) => `<button data-fsec="${k}" aria-pressed="${sec === k}">${t}</button>`).join('')}</nav>`;
  const body = sec === 'auto' ? storeAutoSection() : sec === 'access' ? `${connectBlock()}${linksSection()}` : sec === 'place' ? `${may('storage.manage') ? devicesSection() + sitesSection() : ''}${files ? usageSection() : ''}` : filesSection();
  const focused = document.activeElement?.id;
  put($('storageBody'), `${usageBar()}<div class="fsPage" data-drop>${nav}<div class="fsmain${['access', 'place', 'auto'].includes(sec) ? ' sections' : ''}">${body}</div></div>`);
  const qi = $('fsQuery');
  if (qi) {
    if (focused === 'fsQuery') {
      qi.focus();
      qi.setSelectionRange(qi.value.length, qi.value.length);
    }
    qi.oninput = () => ((fsState.query = qi.value), renderStorage());
    $('fsType').onchange = () => ((fsState.type = $('fsType').value), renderStorage());
  }
  renderUploads();
  const cur = document.querySelector('.tabsBar [aria-pressed=true]');
  if (cur && fsState.shown !== sec) (fsState.shown = sec), (cur.parentElement.scrollLeft = cur.offsetLeft - 16);
}

function crumbs() {
  if (fsState.section === 'trash') return `<div class="crumbs"><span class="muted">Файлы стираются через ${data.Storage?.TrashDays || 7} дней после перемещения в корзину</span></div>`;
  const parts = fsState.cwd ? fsState.cwd.split('/') : [];
  const root = fsState.section === 'shared' ? 'Доступные мне' : 'Мои файлы';
  return `<div class="crumbs"><button class="link" data-fcd="" data-fdrop="">${root}</button>${parts
    .map((p, i) => {
      const path = parts.slice(0, i + 1).join('/');
      return `<span aria-hidden="true">/</span><button class="link" data-fcd="${esc(path)}" data-fdrop="${esc(path)}">${esc(p)}</button>`;
    })
    .join('')}</div>`;
}

function filesSection() {
  loadPage();
  const { Folders: folders = [], Files: files = [], TotalFolders = 0, Total = 0 } = fsPage.data || {};
  const trash = fsState.section === 'trash';
  const sel = fsState.selected;
  const bucket = !trash && bucketAt(fsState.cwd);
  const searching = fsState.query || fsState.type;
  const tools = `<div class="fsbar">${crumbs()}<label class="field search"><span data-icon="search">${icon('search', 16)}</span><input type="search" id="fsQuery" placeholder="Найти во всех папках" value="${esc(fsState.query)}" aria-label="Поиск файлов"></label>
<select id="fsType" aria-label="Тип файлов"><option value="">Все типы</option>${Object.entries(fileTypes).map(([k, [t]]) => `<option value="${k}" ${fsState.type === k ? 'selected' : ''}>${t}</option>`).join('')}<option value="other" ${fsState.type === 'other' ? 'selected' : ''}>Прочее</option></select>
<button class="ghost icon" data-fview="${fsState.view === 'grid' ? 'list' : 'grid'}" title="${fsState.view === 'grid' ? 'Показать списком' : 'Показать плиткой'}" aria-label="${fsState.view === 'grid' ? 'Показать списком' : 'Показать плиткой'}">${icon(fsState.view === 'grid' ? 'tasks' : 'overview', 16)}</button>
${trash ? `<button class="ghost danger" data-fempty ${data.Storage?.Totals?.Trash ? '' : 'disabled'}>${icon('trash', 16)}Очистить корзину</button>` : `${bucket ? `<span class="chipTag" title="${esc(bucketHint(bucket))}">${bucketMode(bucket)}</span>${bucket.ID && may('storage.manage') ? `<button data-fs3refresh="${bucket.ID}" ${bucket.Busy ? 'disabled' : ''}>${icon('repeat', 16)}<span class="txt">Обновить</span></button>` : ''}` : ''}${bucket?.ReadOnly ? '' : `<button data-fmkdir>${icon('folder', 16)}<span class="txt">Новая папка</span></button><button class="primary" data-fadd aria-haspopup="menu">${icon('upload', 16)}Загрузить</button>`}`}</div>`;
  const selBar = sel.size
    ? `<div class="selbar"><b>Выбрано: ${sel.size}</b>${
        trash
          ? `<button class="ghost" data-fbulk="restore">${icon('undo', 16)}Восстановить</button><button class="ghost danger" data-fbulk="purge">${icon('trash', 16)}Удалить безвозвратно</button>`
          : `${selectionFixed(sel) ? '' : `<button class="ghost" data-fbulk="move">${icon('folder', 16)}Переместить</button>`}<button class="ghost" data-fbulk="copy">${icon('copy', 16)}Копировать</button><button class="ghost" data-fbulk="zip">${icon('download', 16)}Скачать</button>${selectionInS3(sel) ? '' : '<button class="ghost" data-fbulk="copies">Число копий</button>'}${selectionFixed(sel) ? '' : `<button class="ghost danger" data-fbulk="delete">${icon('trash', 16)}Удалить</button>`}`
      }<span class="grow"></span><button class="ghost" data-fbulk="clear">Снять выбор</button></div>`
    : '';
  if (!fsPage.data) return `${tools}<p class="quiet">${fsPage.error ? esc(fsPage.error) : 'Загрузка списка…'}</p>`;
  if (!folders.length && !files.length)
    return `${tools}${selBar}<div class="dropzone">${
      trash
        ? 'Корзина пуста.'
        : searching
          ? 'Совпадений не найдено.'
          : bucket?.ReadOnly
            ? bucket.Busy ? 'Список объектов загружается.' : 'Папка пуста.'
            : `<b>Перетащите сюда файлы или папки</b><span>или используйте кнопку «Загрузить».</span>`
    }</div>`;
  const check = (id) => `<input type="checkbox" data-fsel="${esc(id)}" ${sel.has(id) ? 'checked' : ''} aria-label="Выбрать">`;
  const grid = fsState.view === 'grid';
  const folderRow = (d) => {
    const meta = `${count(d.Count, 'файл', 'файла', 'файлов')}, ${size(d.Size)}`;
    return grid
      ? `<div class="tile folder" data-fcd="${esc(d.Path)}" data-fdrop="${esc(d.Path)}" draggable="${!fixedAt(d.Path, true)}" data-fdrag="D:${esc(d.Path)}">${check('D:' + d.Path)}${icon('folder', 28)}<b>${esc(baseName(d.Path))}</b><small>${meta}</small><button class="ghost icon tileMenu" data-fmenu="D:${esc(d.Path)}" title="Действия" aria-label="Действия: ${esc(baseName(d.Path))}" aria-haspopup="menu" aria-expanded="false">${icon('more', 18)}</button></div>`
      : `<tr class="folder" data-fcd="${esc(d.Path)}" data-fdrop="${esc(d.Path)}" draggable="${!fixedAt(d.Path, true)}" data-fdrag="D:${esc(d.Path)}"><td>${check('D:' + d.Path)}</td><td><span class="fname">${icon('folder', 18)}<b>${esc(baseName(d.Path))}</b>${bucketAt(d.Path)?.Folder === d.Path ? `<small class="chipTag" title="${esc(bucketHint(bucketAt(d.Path)))}">${bucketMode(bucketAt(d.Path))}</small>` : ''}<small class="muted">${count(d.Count, 'файл', 'файла', 'файлов')}${d.Replicas ? `, копий ${d.Replicas}` : ''}</small></span></td><td>${size(d.Size)}</td><td></td><td></td><td><div class="ops"><button class="ghost icon hov" data-fzip="${esc(d.Path)}" title="Скачать архивом" aria-label="Скачать архивом">${icon('download', 16)}</button><button class="ghost icon" data-fmenu="D:${esc(d.Path)}" title="Действия" aria-label="Действия: ${esc(baseName(d.Path))}" aria-haspopup="menu" aria-expanded="false">${icon('more', 18)}</button></div></td></tr>`;
  };
  const fileRow = (f) => {
    const [state, title] = copiesText(f);
    const name = searching || trash ? f.Name : baseName(f.Name);
    const tags = `${f.Encrypted || f.Source ? '' : '<small class="chipTag" title="Файл загружен до включения постоянного шифрования; Main перешифрует его в фоне">шифруется</small>'}${f.Version ? `<small class="muted">версий ${f.Version + 1}</small>` : ''}${role === 'admin' && f.OwnerName ? `<span class="ownerTag">${esc(f.OwnerName)}</span>` : ''}`;
    return grid
      ? `<div class="tile" data-fopen="${f.ID}" draggable="${!trash && !fixedAt(f.Name)}" data-fdrag="${f.ID}">${check(f.ID)}${icon(fileIcon(f.Name), 28)}<b title="${esc(f.Name)}">${esc(name)}</b><small>${size(f.Size)}</small>${trash ? '' : `<button class="ghost icon tileMenu" data-fmenu="${f.ID}" title="Действия" aria-label="Действия: ${esc(baseName(f.Name))}" aria-haspopup="menu" aria-expanded="false">${icon('more', 18)}</button>`}</div>`
      : `<tr data-fopen="${f.ID}" draggable="${!trash && !fixedAt(f.Name)}" data-fdrag="${f.ID}"><td>${check(f.ID)}</td><td><span class="fname">${icon(fileIcon(f.Name), 18)}<b title="${esc(f.Name)}">${esc(name)}</b>${tags}</span></td><td>${size(f.Size)}</td><td class="muted">${trash ? ago(f.Deleted) : ago(f.Created)}</td><td title="${title}">${trash ? '' : state}</td><td><div class="ops">${
          trash ? `<button class="ghost" data-fone="restore" data-id="${f.ID}" title="Восстановить" aria-label="Восстановить">${icon('undo', 16)}</button>` : `<button class="ghost icon hov" data-fget="${f.ID}" title="Скачать" aria-label="Скачать">${icon('download', 16)}</button><button class="ghost icon hov" data-fsharefile="${f.ID}" title="Публичная ссылка" aria-label="Публичная ссылка">${icon('link', 16)}</button><button class="ghost icon" data-fmenu="${f.ID}" title="Действия" aria-label="Действия: ${esc(baseName(f.Name))}" aria-haspopup="menu" aria-expanded="false">${icon('more', 18)}</button>`
        }</div></td></tr>`;
  };
  const all = folders.length + files.length;
  const left = TotalFolders + Total - all;
  const rest = left > 0 ? `<div class="actions"><button data-fmorerows>${icon('down', 16)}Показать ещё, осталось ${nf(left, 0)}</button></div>` : '';
  const body = grid
    ? `<div class="tiles">${folders.map(folderRow).join('')}${files.map(fileRow).join('')}</div>`
    : `<div class="tableWrap"><table class="files fstable"><thead><tr><th><input type="checkbox" data-fselall aria-label="Выбрать всё" ${sel.size && sel.size === all ? 'checked' : ''}></th>${[['name', 'Имя'], ['size', 'Размер'], ['new', trash ? 'Удалён' : 'Изменён']].map(([k, t]) => `<th aria-sort="${fsState.sort !== k ? 'none' : (k === 'name') !== fsState.back ? 'ascending' : 'descending'}"><button class="thSort" data-fsort="${k}">${t}${fsState.sort === k ? icon((k === 'name') !== fsState.back ? 'up' : 'down', 12) : ''}</button></th>`).join('')}<th>${trash ? '' : 'Копии'}</th><th></th></tr></thead><tbody>${folders.map(folderRow).join('')}${files.map(fileRow).join('')}</tbody></table></div>`;
  return `${tools}${selBar}${fsPage.error ? `<p class="badText">${esc(fsPage.error)}</p>` : ''}${body}${rest}`;
}

function linksSection() {
  const st = data.Storage || {};
  const shares = st.Shares || [];
  const grants = st.Grants || [];
  return `<div class="block"><div class="head"><h2>Публичные ссылки</h2></div>${
    shares.length
      ? `<div class="hostlist">${shares
          .map(
            (s) =>
              `<div class="hostrow"><div class="who"><b><span>${icon(s.Folder ? 'folder' : 'file', 16)} ${esc(s.Label || s.Folder)}</span></b><small>${s.Expires ? 'действует до ' + stamp(s.Expires) : 'бессрочно'}${s.Password ? ', с паролем' : ''}, открытий ${s.Downloads}</small></div><div></div><div class="ops"><button class="ghost danger" data-fsharedel="${s.ID}">Отключить</button></div></div>`,
          )
          .join('')}</div>`
      : '<p class="quiet">Публичные ссылки отсутствуют. Ссылка создаётся в меню файла или папки (⋯).</p>'
  }</div>
<div class="block"><div class="head"><h2>Общий доступ к папкам</h2></div>${
    grants.length
      ? `<div class="hostlist">${grants
          .map(
            (g) =>
              `<div class="hostrow"><div class="who"><b><span>${icon('folder', 16)} ${esc(g.Path)}</span></b><small>${esc(g.OwnerName || 'администратор')} → ${esc(g.ToName)}, ${g.Write ? 'чтение и запись' : 'только чтение'}</small></div><div></div><div class="ops"><button class="ghost danger" data-fgrantdel="${g.ID}">Отозвать</button></div></div>`,
          )
          .join('')}</div>`
      : '<p class="quiet">Общие папки отсутствуют. Доступ предоставляется в меню папки (⋯).</p>'
  }</div>`;
}

// connectBlock explains how to open the storage as a drive and over S3.
const driveOS = { value: '' };
function connectBlock() {
  const keys = data.Storage?.S3Keys || [];
  const url = location.origin + '/dav/',
    https = location.protocol === 'https:';
  const os = driveOS.value || { windows: 'windows', macos: 'macos' }[thisPlatform()] || 'linux';
  const cmd = (id, text) => `<div class="cmdbox"><pre id="${id}" class="cmd">${esc(text)}</pre><button type="button" class="ghost icon" data-copy="${id}" title="Скопировать" aria-label="Скопировать">${icon('copy', 16)}</button></div>`;
  const how = {
    windows: `<ol class="todo"><li>Откройте Проводник, «Этот компьютер», «Подключить сетевой диск».</li><li>В поле «Папка» вставьте адрес:${cmd('davURL', url)}</li><li>Введите имя и пароль, полученные кнопкой выше.</li></ol>${
      https ? '' : `<p class="fit wait">Панель открыта без HTTPS. По умолчанию Windows не передаёт пароль на такие адреса. Откройте панель по HTTPS или разрешите передачу в PowerShell от имени администратора:</p>${cmd('davReg', "Set-ItemProperty HKLM:\\SYSTEM\\CurrentControlSet\\Services\\WebClient\\Parameters BasicAuthLevel 2; Restart-Service WebClient")}`
    }<details class="more"><summary>Ограничение размера файла 50 МБ</summary><p class="hint">Это ограничение Windows. Предел увеличивается до 4 ГБ в PowerShell от имени администратора:</p>${cmd('davBig', "Set-ItemProperty HKLM:\\SYSTEM\\CurrentControlSet\\Services\\WebClient\\Parameters FileSizeLimitInBytes 0xffffffff -Type DWord; Restart-Service WebClient")}</details>`,
    macos: `<ol class="todo"><li>В Finder нажмите ⌘K («Переход», «Подключение к серверу»).</li><li>Вставьте адрес:${cmd('davURL', url)}</li><li>Введите имя и пароль, полученные кнопкой выше.</li></ol>`,
    linux: `<ol class="todo"><li>В «Файлах» GNOME: «Другие места», адрес ${cmd('davURL', url.replace(/^http/, 'dav'))}</li><li>Или через rclone:${cmd('davRclone', `rclone config create orbita webdav url=${url} vendor=other user=ИМЯ pass=$(rclone obscure ПАРОЛЬ)\nrclone mount orbita: ~/orbita --vfs-cache-mode writes`)}</li></ol>`,
  }[os];
  return `<div class="block drive"><div class="head"><h2>Хранилище как диск</h2><button class="primary" data-fdrivekey>${icon('key', 16)}Получить имя и пароль</button></div>
<p class="prose">Доступ к файлам через проводник. Удалённые файлы перемещаются в корзину.</p>
<div class="segmented" role="radiogroup" aria-label="Система">${[['windows', 'Windows'], ['macos', 'macOS'], ['linux', 'Linux']].map(([k, t]) => `<label><input type="radio" name="driveOS" value="${k}" ${k === os ? 'checked' : ''}>${icon(k === 'macos' ? 'apple' : k, 16)}${t}</label>`).join('')}</div>${how}</div>
<div class="block drive"><div class="head"><h2>S3</h2><button class="ghost" data-fs3new>${icon('plus', 16)}Создать ключ</button></div>
<p class="prose">Для программ резервного копирования и скриптов. Адрес <code>${esc(location.origin)}</code>, адресация по пути (path-style), регион любой. Бакет соответствует папке верхнего уровня.</p>
<h3>Выданные ключи</h3>${
    keys.length
      ? `<div class="hostlist">${keys.map((k) => `<div class="hostrow"><div class="who"><b><code>${esc(k.ID)}</code></b><small>${esc(k.Name || 'без названия')}, создан ${ago(k.Created)}</small></div><div></div><div class="ops"><button class="ghost danger" data-fs3del="${esc(k.ID)}">Удалить</button></div></div>`).join('')}</div>`
      : '<p class="quiet">Ключи отсутствуют. Один ключ применим к диску и S3.</p>'
  }</div>`;
}
document.addEventListener('change', (e) => {
  if (e.target.name === 'driveOS') (driveOS.value = e.target.value), renderStorage();
});

/* What fills the storage */
const usageState = { data: null, at: 0, busy: false };
async function loadUsage(force) {
  if (usageState.busy || (!force && Date.now() - usageState.at < 10000)) return;
  usageState.busy = true;
  try {
    usageState.data = await api('storage/usage', {});
  } catch (e) {
    toast(e.message);
  }
  usageState.at = Date.now();
  usageState.busy = false;
  if (view === 'storage' && fsState.section === 'place') renderStorage();
}
// Every program names what it is kept for, with the way there.
const codeKinds = { source: 'исходники проекта', build: 'сборка проекта', task: 'программа задачи', template: 'шаблон', chain: 'цепочка', rule: 'правило', schedule: 'расписание', site: 'сайт', held: 'загружена, но не запущена' };
function codeUse(x) {
  const name = esc(x.Name || codeKinds[x.Kind]);
  const to = { source: `#hosting/${x.ID}/deployments`, build: `#hosting/${x.ID}/deployments`, template: `#new/templates/${x.ID}`, chain: `#jobs/chains/${x.ID}` }[x.Kind];
  return x.Kind === 'task' ? `<button class="link" data-open="${esc(x.ID)}">${name}</button>` : to ? `<a class="link" href="${esc(to)}">${name}</a>` : name;
}
function codeRow(x) {
  const uses = x.Uses || [];
  const kinds = [...new Set(uses.map((u) => codeKinds[u.Kind]))].join(', ');
  const links = uses.slice(0, 5).map(codeUse).join(', ') + (uses.length > 5 ? ` и ещё ${uses.length - 5}` : '');
  const who = x.Owner && may('storage.files') ? `<span class="ownerTag">${esc(x.Owner)}</span> ` : '';
  return `<tr><td><b>${esc(x.Name || 'Без названия')}</b><small>${who}${kinds}: ${links}</small></td><td>${size(x.Size)}</td><td class="muted">${x.Time ? ago(x.Time) : ''}</td><td><div class="ops">${x.Keep ? `<small>${esc(x.Keep)}</small>` : `<button class="ghost danger" data-fcodedel="${x.Digest}">Удалить</button>`}</div></td></tr>`;
}
function usageSection() {
  loadUsage();
  const u = usageState.data;
  if (!u) return '<p class="quiet">Подсчёт…</p>';
  const lost = (u.Unknown || []).reduce((s, x) => s + x.Size, 0);
  const groups = [
    ['Files', 'Файлы', 222, 'Файлы раздела «Мои файлы».'],
    ['Versions', 'Прежние версии', 268, 'Сохраняются при перезаписи файла.'],
    ['Trash', 'Корзина', 325, `Стирается через ${data.Storage?.TrashDays || 7} дней.`],
    ['Uploads', 'Незавершённые загрузки', 45, 'Удаляются через сутки.'],
    ['Code', 'Код и сборки', 182, 'Программы задач и шаблонов, исходный код и сборки проектов.'],
    ['Loose', 'Ожидает удаления', 20, 'Удаляется автоматически, как правило в течение 10–15 минут.'],
  ].filter(([k]) => u[k].Count);
  const total = groups.reduce((s, [k]) => s + u[k].Stored, 0) + lost;
  const all = [...groups.map(([k, t, h, d]) => ({ t, h, d, k, n: u[k].Count, size: u[k].Size, stored: u[k].Stored })), ...(lost ? [{ t: 'Неучтённые данные', h: 0, d: 'Части, отсутствующие в каталоге Main.', k: 'Unknown', n: u.Unknown.reduce((s, x) => s + x.Count, 0), size: lost, stored: lost }] : [])];
  const items = (k, title, head, row, action = '') => (u[k].Items?.length ? `<details class="more fgroup usageGroup" ${usageState.open?.[k] ? 'open' : ''} data-ugroup="${k}"><summary>${title}<small>${count(u[k].Count, 'запись', 'записи', 'записей')}, ${size(u[k].Size)}</small></summary>${head}${action ? `<div class="usageAct">${action}</div>` : ''}<div class="tableWrap"><table class="files usageTable"><tbody>${u[k].Items.map(row).join('')}</tbody></table></div>${u[k].Count > u[k].Items.length ? `<p class="hint">Показаны наибольшие: ${u[k].Items.length} из ${u[k].Count}.</p>` : ''}</details>` : '');
  const who = (x) => (x.Owner && may('storage.files') ? ` <span class="ownerTag">${esc(x.Owner)}</span>` : '');
  return `<div class="block"><div class="head"><h2>${may('storage.files') ? 'Использование' : 'Занято'}: ${size(total)}</h2><button class="ghost" data-fusage>${icon('repeat', 16)}Пересчитать</button></div>
<div class="usageBar" role="img" aria-label="Состав хранилища">${all.map((x) => `<i style="flex:${Math.max(x.stored, total / 200)};--h:${x.h}" title="${x.t}: ${size(x.stored)}"></i>`).join('')}</div>
<ul class="usageList">${all.map((x) => `<li><i style="--h:${x.h}"></i><span><b>${x.t}</b><small>${x.d}</small></span><span class="num"><b>${size(x.size)}</b><small>${x.stored !== x.size ? `с копиями ${size(x.stored)}` : count(x.n, 'запись', 'записи', 'записей')}</small></span></li>`).join('') || '<li><span style="grid-column: 1 / -1">Хранилище пусто.</span></li>'}</ul></div>
${items('Versions', 'Прежние версии', '<p class="hint">Отметка «без файла» указывает на удалённый файл с сохранённой версией.</p>', (x) => `<tr><td><b>${esc(x.Name)}</b>${x.Lost ? ' <span class="warnTag">без файла</span>' : ''}${who(x)}</td><td>${size(x.Size)}</td><td class="muted">заменена ${ago(x.Time)}</td><td><div class="ops"><button class="ghost" data-fver="${x.ID}">Вернуть</button><button class="ghost danger" data-fverdel="${x.ID}">Удалить</button></div></td></tr>`, '<button class="danger" data-fverdel="">Удалить все версии</button>')}
${items('Uploads', 'Незавершённые загрузки', '', (x) => `<tr><td><b>${esc(x.Name)}</b>${who(x)}</td><td>${size(x.Size)}</td><td class="muted">начата ${ago(x.Time)}</td><td><div class="ops"><button class="ghost danger" data-fupdel="${x.ID}">Удалить</button></div></td></tr>`)}
${items('Code', 'Код и сборки', '<p class="hint">Программа хранится, пока на неё ссылается хотя бы одна запись. При удалении удаляются также связанные завершённые задачи, цепочки и прежние версии проектов.</p>', codeRow, u.Code.Free ? `<button class="danger" data-fcodedel="" data-n="${u.Code.Free}">Удалить неиспользуемое, ${size(u.Code.FreeSize)}</button>` : '')}
${u.Away?.length ? `<div class="block"><div class="head"><h2>Удалённые данные на отключённых устройствах</h2></div><p class="hint">Копии удаляются при подключении устройства. При окончательном отключении записи допускается удалить.</p><div class="hostlist">${u.Away.map((x) => `<div class="hostrow"><div class="who"><b><span>${esc(x.Device)}</span></b><small>${count(x.Count, 'часть', 'части', 'частей')}, ${size(x.Size)}</small></div><div></div><div class="ops">${may('storage.manage') ? `<button class="ghost danger" data-faway="${esc(x.Device)}">Прекратить ожидание</button>` : ''}</div></div>`).join('')}</div></div>` : ''}
${lost ? `<div class="block"><div class="head"><h2>Неучтённые данные</h2></div><p class="hint">Данные не удаляются автоматически. После восстановления Main из резервной копии перед удалением проверьте наличие всех файлов.</p><div class="hostlist">${u.Unknown.map((x) => `<div class="hostrow"><div class="who"><b><span>${esc(x.Device)}</span></b><small>${count(x.Count, 'часть', 'части', 'частей')}, ${size(x.Size)}</small></div><div></div><div class="ops"><button class="ghost danger" data-funknown="${esc(x.Device)}" ${x.Online ? '' : 'disabled title="Устройство не в сети"'}>Удалить с устройства</button></div></div>`).join('')}</div></div>` : ''}`;
}

function devicesSection() {
  const st = data.Storage || {};
  const devices = st.Devices || [];
  const targets = st.S3Targets || [];
  const sc = st.Scrub || {};
  const repair = st.Repair || {};
  const groups = machineGroups();
  const place = (d) => (groups.findIndex((g) => g.nodes.some((n) => n.Name === d.Name)) + 1 || groups.length + 1);
  const rows = devices
    .toSorted((a, b) => place(a) - place(b))
    .map((d) => {
      const node = data.Nodes.find((n) => n.Name === d.Name);
      const tag = node ? groupTag(node, groups) : '';
      const pct = Math.min(100, (100 * d.StoredMiB) / Math.max(1, d.DiskMiB));
      return `<div class="hostrow"><div class="who"><b><i class="dot ${d.Draining || d.Maintenance ? 'paused' : 'idle'}"></i><span title="${esc(d.Name)}">${esc(d.Name)}</span></b><div class="sub">${tag}<small>${[d.Shared ? 'для пользователей' : ''].filter(Boolean).join(', ')}</small></div></div>
<div class="meters"><div class="track thin"><span class="seg" style="left:0;width:${pct}%;--h:200"></span></div><small class="muted">${gib(d.StoredMiB)} из ${gib(d.DiskMiB)}, файлов ${d.Files}</small>${storeState(d) ? statusTag(storeState(d)) : ''}${d.Blocked ? '<small class="badText">Место для переноса отсутствует: подключите другой компьютер или бакет S3. Единственные копии с устройства не удаляются.</small>' : ''}${!d.Draining && d.Unknown ? `<small class="warnText">лишних данных ${gib(d.UnknownMiB)}, список ниже</small>` : ''}</div>
<div class="ops">${node ? `<button class="ghost" data-fdevset="${esc(d.Name)}">${icon('settings', 16)}Настроить</button>` : ''}${holderButton(d.Name, d.Draining, d.Maintenance)}</div></div>`;
    })
    .join('');
  const buckets = targets.map(bucketRow).join('');
  return `<div class="block"><div class="head"><h2>Устройства хранения</h2><button class="ghost" data-fscrub ${sc.Running ? 'disabled' : ''}>${icon('check', 16)}${sc.Running ? 'Идёт проверка' : 'Проверить целостность'}</button></div>
${scrubState(sc)}
${lostFiles()}
${repair.Unavailable && !st.Totals?.Lost ? `<p class="fit wait">${count(repair.Unavailable, 'часть', 'части', 'частей')} данных недоступны. Требуется включить устройства, на которых они размещены.</p>` : ''}
${repair.WaitingForDevice ? `<p class="fit wait">${count(repair.WaitingForDevice, 'часть', 'части', 'частей')} данных ${plural(repair.WaitingForDevice, 'хранится', 'хранятся', 'хранятся')} в меньшем числе копий, чем задано. Подключите дополнительный компьютер или бакет S3.</p>` : ''}
${repair.Grace ? `<p class="quiet">Недавно отключилось устройств: ${repair.Grace}. Восстановление копий начнётся через 5 минут.</p>` : ''}
${repair.Checking || repair.Queued ? `<p class="quiet">Сверяется устройств: ${repair.Checking}, в очереди на перенос и очистку: ${count(repair.Queued, 'часть', 'части', 'частей')}.</p>` : ''}
${devices.length ? `<div class="hostlist stores">${rows}</div>` : targets.some((t) => t.Store) ? '<p class="quiet">Устройства хранения не подключены. Данные размещаются в хранилище S3.</p>' : '<p class="fit wait">Устройства хранения не подключены. Данные временно размещаются на Main.</p>'}
</div>
<div class="block" id="s3Block"><div class="head"><h2>Хранилища S3 ${tip('Одно подключение может давать доступ к файлам бакета, принимать результаты задач и хранить зашифрованные части данных кластера. Ключи доступа хранит только Main; устройства получают временные ссылки на отдельные объекты.')}</h2><button class="ghost" data-fs3edit="">${icon('plus', 16)}Подключить</button></div>
${buckets ? `<div class="hostlist stores">${buckets}</div>` : '<p class="quiet">Хранилища не подключены.</p>'}
</div>`;
}

// lostFiles names the files nobody can read now, and what would help.
function lostFiles() {
  const t = data.Storage?.Totals || {};
  if (!t.Lost) return '';
  const away = t.Away || [];
  return `<div class="lostBox"><b>${count(t.Lost, 'файл недоступен', 'файла недоступны', 'файлов недоступны')}, ${size(t.LostBytes)}</b>
<p>${away.length ? `Все копии находятся на отключённых устройствах: ${esc(away.join(', '))}. Включите или повторно подключите любое из них: данные доступны, если сохранена его рабочая папка.` : 'Копий не осталось ни на одном устройстве.'} Восстановление файлов без этих устройств невозможно.</p>
<ul>${t.LostFiles.map((f) => `<li><button class="link" data-fopen="${f.ID}">${esc(f.Name)}</button> <small>${size(f.Size)}</small></li>`).join('')}${t.Lost > t.LostFiles.length ? `<li><small>и ещё ${t.Lost - t.LostFiles.length}</small></li>` : ''}</ul>
${may('storage.files') ? '<button class="danger" data-flost>Удалить недоступные файлы</button>' : ''}</div>`;
}
// holderState describes a device or bucket taken out of service.
function holderState(drain, maint, until, stored, bucket = false, extra = 0) {
  if (maint) return `; <b class="warnText">обслуживание${until ? ' до ' + new Date(until * 1000).toLocaleString(LOCALE, { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' }) : ', без срока, данные остаются на месте'}</b>`;
  if (drain) return `; <b class="warnText">${stored ? `очищается, осталось ${gib(stored)}` : extra ? `удаляются остатки, ${gib(extra)}` : bucket ? 'очищено, допускается удаление' : 'очищено, допускается отключение устройства'}</b>`;
  return '';
}
// holderButton returns a device or bucket to service, or takes it out.
function holderButton(holder, drain, maint, bucket = '') {
  if (maint) return `<button class="ghost" data-fmaintoff="${esc(holder)}" title="Возобновить хранение">Вернуть</button>${bucket ? '' : `<button class="ghost danger" data-fdrain="${esc(holder)}" data-on="1">Очистить безвозвратно</button>`}`;
  if (drain) return bucket ? `<button class="ghost" data-fs3drain="${bucket}" data-on="0">Вернуть</button>` : `<button class="ghost" data-fdrain="${esc(holder)}" data-on="0">Вернуть</button>`;
  return `<button class="ghost" data-fout="${esc(holder)}" data-bucket="${bucket}">Вывести</button>`;
}
// storeDialog is the part of a device's settings that concerns the storage.
function storeDialog(name) {
  const n = data.Nodes.find((x) => x.Name === name);
  if (!n) return toast('Устройство не в сети');
  const s = data.Agents?.[name] || {};
  formModal(
    'Хранение: ' + name,
    `<form class="devSet"><section class="setSection"><div class="setRows">
${diskRows(n, s)}
${setRow('Доступ пользователей', 'Файлы, задачи и проекты приглашённых пользователей.', toggle('aShared', n.Shared, 'Доступ пользователей'), 'aShared')}
${setRow('Компьютер', 'Общее название для агентов одного компьютера.', `<input id="aMachine" maxlength="64" value="${esc(s.Machine || '')}" placeholder="Автоматически" autocomplete="off">`, 'aMachine')}
</div></section>
<div class="devActions"><button type="button" class="ghost" data-agent-settings="${esc(name)}">Все настройки устройства</button><span class="grow"></span><button class="primary">Сохранить</button></div></form>`,
    async () => {
      await configureDevice(name, { ...readDisk(), Machine: $('aMachine').value.trim() });
      if ($('aShared').checked !== !!n.Shared) await api('hosting/admin', { Action: 'share', Name: name, Shared: $('aShared').checked });
      toast('Параметры хранения сохранены');
      closeLayer($('modal'));
    },
  );
}
// outDialog takes a device or bucket out: for a while, keeping its data,
// or for good, moving the data away.
// group is a computer with several agents: all of them are taken out.
function outDialog(holder, bucket, group = null) {
  const name = holder.replace(/^s3:/, '');
  formModal(
    'Вывод из хранения: ' + name,
    `<form class="grid">
<label class="choice"><input type="radio" name="outMode" value="maint" checked><span><b>На время</b><small>Данные сохраняются, новые не записываются.</small>
<select id="outHours" aria-label="Срок"><option value="1">на 1 час</option><option value="4" selected>на 4 часа</option><option value="12">на 12 часов</option><option value="24">на сутки</option><option value="72">на 3 суток</option><option value="168">на неделю</option><option value="720">на месяц</option></select></span></label>
<label class="choice"><input type="radio" name="outMode" value="drain"><span><b>Бессрочно, с переносом данных</b><small>Данные переносятся на другие ${bucket ? 'хранилища и устройства' : 'устройства'}, затем удаляются с исходного. После завершения ${bucket ? 'хранилище можно удалить' : 'устройство можно отключить'}.</small></span></label>
<div class="actions"><button class="primary">Вывести</button></div></form>`,
    async () => {
      const mode = $('modal').querySelector('input[name=outMode]:checked').value;
      if (group) {
        await groupAct(group, mode === 'maint' ? 'maintenance' : 'drain', { Hours: mode === 'maint' ? +$('outHours').value : 0 });
        toast(mode === 'maint' ? 'Хранение на компьютере приостановлено' : 'Данные переносятся, компьютер очищается');
      } else if (mode === 'maint') {
        await api('storage/maintenance', { Name: holder, Replicas: +$('outHours').value });
        toast('Устройство приостановлено');
      } else if (bucket) {
        await api('storage/s3-target-drain', { Name: bucket });
        toast('Хранилище освобождается');
      } else {
        await api('storage/drain', { Name: holder, Replicas: 1 });
        toast('Данные переносятся, устройство очищается');
      }
      closeLayer($('modal'));
    },
  );
  $('modal').querySelector('select').onclick = (e) => (e.target.closest('.choice').querySelector('input').checked = true);
}

// scrubState shows the integrity check in progress or its last result.
function scrubState(sc) {
  if (sc.Running) {
    const pct = sc.Total ? Math.floor((100 * sc.Done) / sc.Total) : 0;
    return `<div class="scrub"><div class="line"><b>Проверка целостности: ${pct}%</b><span class="muted">${sc.Done} из ${count(sc.Total, 'копии', 'копий', 'копий')}${sc.Found ? `, <b class="badText">повреждённых ${sc.Found}</b>` : ''}</span></div><span class="progress wide"><i style="width:${pct}%"></i></span></div>`;
  }
  if (sc.Finished)
    return `<p class="hint">Последняя проверка ${ago(sc.Finished)}: ${count(sc.Total, 'копия', 'копии', 'копий')}${sc.Full ? ' (все размещённые)' : ''}; ${sc.Found ? `<b class="badText">повреждённых ${sc.Found}, восстанавливаются с исправных копий</b>` : 'повреждений не найдено'}.</p>`;
  return '<p class="hint">Проверка целостности не выполнялась.</p>';
}

/* S3: a connected bucket. Its files are a folder of the storage */
const bucketAt = (p) => (data.Storage?.Buckets || []).find((b) => isUnder(p, b.Folder));
const bucketMode = (b) => (b.ReadOnly ? 'S3, только чтение' : b.AddOnly ? 'S3, без замены' : 'S3');
const bucketHint = (b) => (b.ReadOnly ? 'Файлы бакета доступны только для чтения.' : b.AddOnly ? 'Новые файлы сохраняются в бакет; если имя занято, файл получает свободное. Замена и удаление существующих отключены.' : 'Файлы сохраняются, заменяются и удаляются непосредственно в бакете.');
// fixedAt: what lies there cannot be renamed, moved or deleted. A folder with
// a bucket in it stays where it is.
const fixedAt = (p, folder = false) => {
  const b = bucketAt(p);
  if (b) return b.ReadOnly || b.AddOnly || (folder && b.Folder === p);
  return folder && (data.Storage?.Buckets || []).some((x) => isUnder(x.Folder, p));
};
const chosenPath = (x) => (x.startsWith('D:') ? x.slice(2) : storedItems.get(x)?.file?.Name || '');
const selectionFixed = (sel) => [...sel].some((x) => fixedAt(chosenPath(x), x.startsWith('D:')));
const selectionInS3 = (sel) => [...sel].some((x) => bucketAt(chosenPath(x)));
const deleteAsked = async (ids, folders) => !selectionInS3([...ids, ...folders.map((p) => 'D:' + p)]) || ask('Удалить из бакета S3?', 'Объекты удаляются у поставщика безвозвратно: корзина для файлов S3 не применяется.', 'Удалить');

function bucketRow(t) {
  const files = t.Read || t.Write;
  const err = t.LastError && t.LastErrorAt > (t.LastOK || 0);
  const pct = t.DiskMiB ? Math.min(100, (100 * t.StoredMiB) / t.DiskMiB) : 0;
  const roles = [t.Read && 'чтение', t.Write && (t.Replace ? 'запись и удаление' : 'запись без замены'), t.Store && 'хранилище кластера'].filter(Boolean);
  const lines = [];
  if (files) {
    const state = t.Busy ? 'Список обновляется' : !t.Read ? 'Список объектов не запрашивается' : t.Listed ? `Обновлён ${ago(t.Listed)}` : 'Список не получен';
    lines.push(`<small class="muted">Папка <button class="link" data-fgo="${esc(t.Folder)}">${esc(t.Folder)}</button>: ${count(t.Files, 'файл', 'файла', 'файлов')}, ${size(t.Bytes)}. ${state}${t.Direct ? '' : '. Обмен через Main'}</small>`);
  }
  if (t.Store) lines.push(`${t.DiskMiB ? `<div class="track thin"><span class="seg" style="left:0;width:${pct}%;--h:200"></span></div>` : ''}<small class="muted">Данные кластера: ${gib(t.StoredMiB)}${t.DiskMiB ? ' из ' + gib(t.DiskMiB) : ', без ограничения'}, частей ${t.Chunks}${t.Shared ? ', включая данные пользователей' : ''}${holderState(t.Drain, t.Maintenance, t.MaintenanceUntil, t.StoredMiB, true)}</small>`);
  if (t.Pending > (t.Failed || 0)) lines.push(`<small class="muted">Выполняется операций с объектами: ${t.Pending - (t.Failed || 0)}</small>`);
  if (t.Failed) lines.push(`<small class="badText" title="${esc(t.FailedText)}">Не выполнено операций: ${t.Failed}. ${esc((t.FailedText || '').slice(0, 140))}</small><small><button class="link" data-fs3ops="${t.ID}" data-act="retry">Повторить</button> <button class="link" data-fs3ops="${t.ID}" data-act="">Отменить</button></small>`);
  if (t.Skipped) lines.push(`<small class="warnText">Архивных объектов, недоступных для чтения: ${t.Skipped}</small>`);
  if (t.ListError) lines.push(`<small class="badText" title="${esc(t.ListError)}">Список не обновлён ${ago(t.ListErrorAt)}: ${esc(t.ListError.slice(0, 140))}</small>`);
  if (err) lines.push(`<small class="badText" title="${esc(t.LastError)}">Ошибка ${ago(t.LastErrorAt)}: ${esc(t.LastError.slice(0, 140))}</small>`);
  const free = !t.Store || (t.Drain && !t.StoredMiB);
  return `<div class="hostrow"><div class="who"><b><i class="dot ${err || t.ListError || t.Failed ? 'failed' : t.Drain || t.Maintenance ? 'paused' : 'idle'}"></i><span>${esc(t.Name)}</span></b><small>${esc(t.Bucket)}, ${esc(t.Endpoint.replace(/^https?:\/\//, ''))}</small><small>${roles.join(', ')}</small></div>
<div class="meters">${lines.join('')}</div>
<div class="ops">${t.Read ? `<button class="ghost" data-fs3refresh="${t.ID}" ${t.Busy ? 'disabled' : ''}>${icon('repeat', 16)}Обновить</button>` : ''}<button class="ghost" data-fs3edit="${t.ID}">${icon('settings', 16)}Изменить</button>${t.Store ? holderButton('s3:' + t.Name, t.Drain, t.Maintenance, t.ID) : ''}${free ? `<button class="ghost danger" data-fs3remove="${t.ID}">Отключить</button>` : ''}</div></div>`;
}

const s3Services = '<option value="https://s3.amazonaws.com">AWS</option><option value="https://storage.yandexcloud.net">Yandex Object Storage</option><option value="https://s3.ru-1.storage.selcloud.ru">Selectel</option><option value="https://ACCOUNT.r2.cloudflarestorage.com">Cloudflare R2</option>';
// s3TargetDialog connects a bucket or edits one: what it is used for is chosen
// by checkboxes, and only the fields of the chosen uses are shown.
function s3TargetDialog(id) {
  const t = (data.Storage?.S3Targets || []).find((x) => x.ID === id) || { Read: true, Every: 60, NoStore: true };
  const on = (v) => (v ? 'checked' : '');
  const use = (key, title, text, checked) => `<label class="choice"><input type="checkbox" id="${key}" ${on(checked)}><span><b>${title}</b><small>${text}</small></span></label>`;
  formModal(
    id ? 'Хранилище ' + t.Name : 'Подключение S3',
    `<form class="grid">
<label>Название<input id="s3tName" required maxlength="64" pattern="[A-Za-z0-9._\\-]+" title="Латинские буквы, цифры, точка, дефис и подчёркивание" value="${esc(t.Name || '')}" placeholder="Например: yandex-archive" autocomplete="off"></label>
<label>Адрес сервиса<input id="s3tEndpoint" type="url" required list="s3tEndpoints" value="${esc(t.Endpoint || '')}" placeholder="https://storage.yandexcloud.net" autocomplete="off"></label>
<datalist id="s3tEndpoints">${s3Services}</datalist>
<div class="cols"><label>Бакет<input id="s3tBucket" required value="${esc(t.Bucket || '')}" autocomplete="off"></label><label>Регион<input id="s3tRegion" value="${esc(t.Region || '')}" placeholder="us-east-1" autocomplete="off"></label></div>
<div class="cols"><label>Access Key ID<input id="s3tKey" value="${esc(t.AccessKey || '')}" placeholder="Необязательно" ${t.AccessKey ? 'title="Сохранённый идентификатор показан частично. Для замены введите новый"' : ''} autocomplete="off" spellcheck="false"></label><label>Secret Access Key<input id="s3tSecret" type="password" placeholder="${t.AccessKey ? 'Без изменений' : ''}" autocomplete="new-password"></label></div>
<fieldset class="uses"><legend>Назначение</legend>
${use('s3tRead', 'Чтение', 'Файлы бакета отображаются папкой хранилища и доступны задачам без копирования в кластер.', t.Read)}
${use('s3tWrite', 'Запись', 'В папку сохраняются результаты задач и загруженные файлы. Они размещаются только в бакете.', t.Write)}
<label class="check sub" id="s3tReplaceRow"><input type="checkbox" id="s3tReplace" ${on(t.Replace)}>Разрешить замену и удаление объектов</label>
${use('s3tStore', 'Хранилище кластера', 'Бакет принимает зашифрованные части данных наравне с устройствами.', !t.NoStore)}
</fieldset>
<div class="grid" id="s3tFiles"><div class="cols"><label>Папка в хранилище<input id="s3tFolder" maxlength="200" value="${esc(t.Folder || '')}" placeholder="Архив съёмок" autocomplete="off"></label><label>Папка в бакете<input id="s3tFilePrefix" value="${esc(t.FilePrefix || '')}" placeholder="Весь бакет" autocomplete="off"></label></div>
<label id="s3tEveryRow">Обновление списка объектов<select id="s3tEvery">${[[15, 'каждые 15 минут'], [60, 'каждый час'], [360, 'каждые 6 часов'], [1440, 'раз в сутки'], [0, 'вручную']].map(([v, x]) => opt(v, x, t.Every ?? 60)).join('')}</select></label></div>
<div class="grid" id="s3tChunks"><div class="cols"><label>Папка для данных кластера<input id="s3tPrefix" value="${esc(t.Prefix || '')}" placeholder="Необязательно, например orbita" autocomplete="off"></label><label>Лимит, ГиБ<input id="s3tLimit" type="number" min="0" step="1" value="${t.DiskMiB ? Math.round(t.DiskMiB / 1024) : ''}" placeholder="Без ограничения"></label></div>
<label class="check"><input type="checkbox" id="s3tShared" ${on(t.Shared)}>Хранить данные пользователей</label></div>
<details class="more" ${t.PathStyle || t.ViaMain ? 'open' : ''}><summary>Дополнительные параметры</summary><div class="grid">
<label class="check"><input type="checkbox" id="s3tPath" ${on(t.PathStyle)}>Адресация по пути (MinIO и большинство локальных серверов)</label>
<label class="check"><input type="checkbox" id="s3tMain" ${on(t.ViaMain)}>Обмен файлами только через Main (если бакет недоступен устройствам)</label></div></details>
<p class="hint" id="s3tHint"></p>
<div class="actions"><button class="primary">${id ? 'Сохранить' : 'Подключить'}</button></div></form>`,
    async () => {
      const btn = $('modal').querySelector('button.primary');
      btn.disabled = true;
      btn.textContent = 'Проверка…';
      try {
        await api('storage/s3-target-save', {
          Target: {
            ID: id || '',
            Name: $('s3tName').value.trim(),
            Endpoint: $('s3tEndpoint').value.trim(),
            Region: $('s3tRegion').value.trim(),
            Bucket: $('s3tBucket').value.trim(),
            AccessKey: $('s3tKey').value.trim(),
            Secret: $('s3tSecret').value,
            PathStyle: $('s3tPath').checked,
            Read: $('s3tRead').checked,
            Write: $('s3tWrite').checked,
            Replace: $('s3tWrite').checked && $('s3tReplace').checked,
            NoStore: !$('s3tStore').checked,
            Folder: $('s3tFolder').value.trim(),
            FilePrefix: $('s3tFilePrefix').value.trim(),
            Every: $('s3tRead').checked ? +$('s3tEvery').value : 0,
            ViaMain: $('s3tMain').checked,
            Prefix: $('s3tPrefix').value.trim(),
            Shared: $('s3tShared').checked,
            DiskMiB: Math.round((+$('s3tLimit').value || 0) * 1024),
          },
        });
        closeLayer($('modal'));
        toast(id ? 'Хранилище S3 сохранено' : 'Хранилище S3 подключено');
      } finally {
        btn.disabled = false;
        btn.textContent = id ? 'Сохранить' : 'Подключить';
      }
    },
  );
  const show = () => {
    const read = $('s3tRead').checked,
      write = $('s3tWrite').checked,
      store = $('s3tStore').checked;
    $('s3tReplaceRow').hidden = !write;
    $('s3tFiles').hidden = !read && !write;
    $('s3tFolder').required = read || write;
    $('s3tEveryRow').hidden = !read;
    $('s3tChunks').hidden = !store;
    $('s3tRead').setCustomValidity(read || write || store ? '' : 'Выберите хотя бы одно назначение');
    $('s3tHint').textContent = `Для открытого бакета ключ не требуется. Права ключа: ${[read && 'просмотр списка и чтение объектов', (write || store) && /* a right, not an entry: another key */ '\u0437апись', (write && $('s3tReplace').checked) || store ? 'удаление' : ''].filter(Boolean).join(', ') || 'назначение не выбрано'}. ${write || store ? 'Перед сохранением Main проверяет эти права.' : 'Перед сохранением Main проверяет чтение; запись в бакет не выполняется.'}`;
  };
  $('modal').querySelector('form').addEventListener('change', show);
  show();
}

/* Upload queue: resumable sessions, two files at a time */
const uploads = [];
let uploadsActive = 0;
const uploadOpts = () => JSON.parse(localStorage.getItem('fs-upload') || '{}');

function queueUploads(items) {
  if (!items.length) return;
  for (const it of items) uploads.push({ ...it, asked: it.path, id: Math.random().toString(36).slice(2), state: 'wait', sent: 0, speed: 0 });
  pumpUploads();
  renderUploads();
}
// uploadFor stores files of the computer and tells which got there. One that
// failed is waited for while the person may still try it again.
const uploadFor = (files, dir) => Promise.all(files.map((file) => new Promise((settle) => queueUploads([{ file, path: joinPath(dir, file.name), settle }])))).then((list) => list.filter((f) => f?.ID));
function pumpUploads() {
  while (uploadsActive < 2) {
    const u = uploads.find((x) => x.state === 'wait');
    if (!u) break;
    uploadsActive++;
    runUpload(u).finally(() => {
      uploadsActive--;
      pumpUploads();
      renderUploads();
    });
  }
}
async function runUpload(u) {
  u.state = 'run';
  renderUploads();
  try {
    for (let attempt = 0; ; attempt++) {
      try {
        let offset = 0;
        // A session left from an earlier try may be gone by now.
        if (u.session)
          offset = await api('storage/session-state', { Name: u.session }).then(
            (r) => r.Committed,
            (e) => {
              if (e.offline) throw e;
              u.session = '';
              return 0;
            },
          );
        if (!u.session) u.session = (await api('storage/session', { Path: u.path, Size: u.file.size, Replicas: u.copies || 0 })).ID;
        if (u.state === 'cancel') return dropUpload(u); // while Main was answering
        await sendFrom(u, offset);
        u.state = 'done';
        u.settle?.(u.stored);
        return;
      } catch (e) {
        // A refusal stays a refusal; only a broken connection is worth another try.
        if (u.state === 'cancel' || !(e.offline || e.again) || attempt >= 6) throw e;
        u.note = e.again ? 'Имя занято, файл отправляется под свободным' : 'Соединение прервано, выполняется возобновление';
        u.speed = 0;
        renderUploads();
        await new Promise((r) => setTimeout(r, Math.min(30000, 1000 * 2 ** attempt)));
        if (u.state === 'cancel') return dropUpload(u);
      }
    }
  } catch (e) {
    if (u.state !== 'cancel') {
      u.state = 'error';
      u.note = e.message;
    }
  }
}
function dropUpload(u) {
  if (u.session) api('storage/session-cancel', { Name: u.session }).catch(() => {});
  u.session = '';
}
function cancelUpload(u) {
  u.state = 'cancel';
  u.settle?.(null);
  u.xhr?.abort();
  dropUpload(u);
}
// stopUploads: the person leaves, and the uploads go with them.
function stopUploads() {
  for (const u of uploads) {
    if (u.state === 'run' || u.state === 'wait') u.state = 'cancel';
    u.settle?.(null);
    u.xhr?.abort();
  }
  uploads.length = 0;
  renderUploads();
}
function sendFrom(u, offset) {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    u.xhr = xhr;
    const params = new URLSearchParams({ session: u.session, offset });
    if (u.chunk) params.set('chunk', u.chunk);
    xhr.open('POST', '/storage/upload?' + params);
    xhr.setRequestHeader('Authorization', 'Bearer ' + key);
    const started = Date.now();
    xhr.upload.onprogress = (ev) => {
      u.sent = offset + ev.loaded;
      u.speed = ev.loaded / Math.max(0.5, (Date.now() - started) / 1000);
      u.note = '';
      renderUploadsSoon();
    };
    xhr.onload = () => {
      if (xhr.status === 200) {
        try {
          u.stored = JSON.parse(xhr.responseText);
          u.path = u.stored.Name || u.path; // the name asked for may have been taken
        } catch {}
        return resolve();
      }
      const text = xhr.responseText.trim().slice(0, 300);
      // "Continue from byte N" only means that the last part was still being stored.
      reject(Object.assign(Error(text || 'Ошибка загрузки'), { offline: xhr.status >= 500 || text.startsWith('Продолжите загрузку'), again: xhr.status === 409 }));
    };
    xhr.onerror = () => reject(Object.assign(Error('Соединение прервано'), { offline: true }));
    xhr.onabort = () => reject(Error('Загрузка отменена'));
    xhr.send(u.file.slice(offset));
  });
}
let uploadTimer = null;
const renderUploadsSoon = () => (uploadTimer ??= setTimeout(() => ((uploadTimer = null), renderUploads()), 300));
let uploadsFolded = false,
  uploadsLeave = null;
function renderUploads() {
  let box = $('uploadBox');
  const visible = uploads.filter((u) => u.state !== 'hidden');
  if (!visible.length) {
    clearTimeout(uploadsLeave);
    uploadsLeave = null;
    return box?.remove();
  }
  if (!box) {
    uploadsFolded = innerWidth < 600; // there the list would cover the page
    box = document.createElement('aside');
    box.id = 'uploadBox';
    box.className = 'uploadbox';
    box.setAttribute('aria-label', 'Загрузки');
    document.body.append(box);
  }
  const of = (state) => visible.filter((u) => u.state === state).length;
  // A cancelled file is no longer a part of the whole.
  const counted = visible.filter((u) => u.state !== 'cancel');
  const total = counted.reduce((s, u) => s + u.file.size, 0),
    sent = counted.reduce((s, u) => s + (u.state === 'done' ? u.file.size : Math.min(u.sent, u.file.size)), 0);
  const left = of('run') + of('wait'),
    done = of('done'),
    failed = of('error');
  const title = left ? `Загрузка файлов: ${done} из ${counted.length}` : failed ? `Не загружено файлов: ${failed}` : done ? `Загружено файлов: ${done}` : 'Загрузка отменена';
  const speed = visible.reduce((s, u) => s + (u.state === 'run' ? u.speed : 0), 0);
  const sum = left ? `${size(sent)} из ${size(total)}${speed && sent < total ? `, ${size(speed)}/с, осталось ${span((total - sent) / speed)}` : ''}` : done ? size(visible.reduce((s, u) => s + (u.state === 'done' ? u.file.size : 0), 0)) : '';
  // What still needs attention is shown first when the list is long.
  const list = visible.length > 50 ? [...visible.filter((u) => u.state !== 'done' && u.state !== 'cancel'), ...visible.filter((u) => u.state === 'done' || u.state === 'cancel')].slice(0, 50) : visible;
  box.classList.toggle('folded', uploadsFolded);
  put(
    box,
    `<header><div><b role="status">${title}</b>${sum ? `<small>${sum}</small>` : ''}</div>
<button class="ghost icon" data-ufold aria-expanded="${!uploadsFolded}" aria-label="Список файлов" title="${uploadsFolded ? 'Развернуть' : 'Свернуть'}">${icon('chevron', 16)}</button>
${left ? '' : `<button class="ghost icon" data-uclear aria-label="Закрыть" title="Закрыть">${icon('close', 16)}</button>`}</header>
${left ? `<progress class="partsBar" max="100" value="${total ? (100 * sent) / total : 100}" aria-label="Общий ход загрузки"></progress>` : ''}
${
  uploadsFolded
    ? ''
    : `<div class="ulist">${list
        .map((u) => {
          const pct = Math.min(100, Math.floor((100 * u.sent) / Math.max(1, u.file.size)));
          const name = u.path.split('/').pop();
          const status = { done: size(u.file.size) + (u.asked.split('/').pop() !== name ? `, сохранён как ${esc(name)}` : ''), cancel: 'Отменено', wait: 'В очереди', error: esc(u.note || 'Ошибка загрузки') }[u.state] ?? (u.note ? esc(u.note) : u.sent >= u.file.size ? 'Сохранение' : `${pct}% из ${size(u.file.size)}`);
          const op =
            u.state === 'run' || u.state === 'wait'
              ? `<button class="ghost icon" data-ucancel="${u.id}" aria-label="Отменить загрузку: ${esc(name)}" title="Отменить">${icon('close', 14)}</button>`
              : u.state === 'error'
                ? `<button class="ghost icon" data-uretry="${u.id}" aria-label="Повторить загрузку: ${esc(name)}" title="Повторить">${icon('repeat', 14)}</button>`
                : u.state === 'done'
                  ? `<span class="okText">${icon('check', 16)}</span>`
                  : '';
          return `<div class="uitem ${u.state}" data-key="${u.id}"><div><b title="${esc(u.path)}">${esc(name)}</b><small>${status}</small>${u.state === 'run' ? `<i class="ubar" style="--p:${pct}%"></i>` : ''}</div>${op}</div>`;
        })
        .join('')}${visible.length > 50 ? `<p class="hint">и ещё ${visible.length - 50}</p>` : ''}</div>${left > 1 ? '<footer><button class="ghost" data-ucancelall>Отменить все</button></footer>' : !left && failed > 1 ? '<footer><button class="ghost" data-uretryall>Повторить все</button></footer>' : ''}`
}`,
  );
  // Nothing to decide any more: the box leaves by itself, unless it is being
  // read. Live data draws it again and again, so the time runs only once.
  if (left || failed) {
    clearTimeout(uploadsLeave);
    uploadsLeave = null;
  } else
    uploadsLeave ??= setTimeout(() => {
      uploadsLeave = null;
      box.matches(':hover, :focus-within') ? renderUploads() : fsClick.uclear();
    }, 8000);
}

function uploadBase() {
  return fsState.section === 'mine' || fsState.section === 'shared' ? fsState.cwd : '';
}
function pickFiles(dir) {
  const input = document.createElement('input');
  input.type = 'file';
  input.multiple = true;
  if (dir) input.webkitdirectory = true;
  input.onchange = () => uploadDialog([...input.files].map((f) => ({ file: f, rel: f.webkitRelativePath || f.name })), uploadBase());
  input.click();
}

// uploadDialog asks where to put the files and for optional parameters,
// then queues them.
function uploadDialog(items, folder) {
  if (!items.length) return;
  const total = items.reduce((s, it) => s + it.file.size, 0);
  const o = uploadOpts();
  const names = items
    .slice(0, 5)
    .map((it) => `<li>${esc(it.rel)}<span>${size(it.file.size)}</span></li>`)
    .join('');
  formModal(
    items.length === 1 ? 'Загрузка файла' : 'Загрузка файлов',
    `<form class="grid">
<div class="upsum"><b>${count(items.length, 'файл', 'файла', 'файлов')}, ${size(total)}</b><ul>${names}${items.length > 5 ? `<li class="muted">и ещё ${items.length - 5}</li>` : ''}</ul></div>
<label>Папка<input id="upFolder" list="upFolders" value="${esc(folder)}" placeholder="Корень хранилища" autocomplete="off"></label><datalist id="upFolders" data-folders>${folderOptions()}</datalist>
<details class="more"${o.copies || o.chunk ? ' open' : ''}><summary>Дополнительные параметры</summary><div class="grid">
<div class="cols"><label>Число копий<input id="upCopies" type="number" min="1" max="${data.Storage?.MaxCopies || 10}" value="${o.copies || ''}" placeholder="Как у папки"></label>
<label>Размер части, МиБ<input id="upChunk" type="number" min="1" max="4096" value="${o.chunk || ''}" placeholder="Автоматически"></label></div>
<p class="hint">Копии размещаются на разных компьютерах.</p>
</div></details>
<div class="actions"><button class="primary">${icon('upload', 16)}Загрузить</button></div></form>`,
    async () => {
      const dir = $('upFolder').value.trim().replace(/^\/+|\/+$/g, '');
      const copies = +$('upCopies').value || 0,
        chunk = +$('upChunk').value || 0;
      localStorage.setItem('fs-upload', JSON.stringify({ copies, chunk }));
      closeLayer($('modal'));
      queueUploads(items.map((it) => ({ file: it.file, path: joinPath(dir, it.rel), copies, chunk })));
    },
  );
}

// collectEntries reads dropped files and folders with their paths.
async function collectEntries(items) {
  const out = [];
  const walk = async (entry, prefix) => {
    if (entry.isFile) {
      const file = await new Promise((res, rej) => entry.file(res, rej));
      out.push({ file, path: prefix + file.name });
    } else if (entry.isDirectory) {
      const reader = entry.createReader();
      for (;;) {
        const batch = await new Promise((res, rej) => reader.readEntries(res, rej));
        if (!batch.length) break;
        for (const e of batch) await walk(e, prefix + entry.name + '/');
      }
    }
  };
  const entries = items.map((it) => it.webkitGetAsEntry?.()).filter(Boolean);
  for (const entry of entries) await walk(entry, '');
  return out;
}

/* Dialogs */
function folderPicker(action, ids, folders) {
  const copy = action === 'copy';
  const fromS3 = copy && ids.some((x) => storedItems.get(x)?.file?.Source) || (copy && folders.some((p) => bucketAt(p)));
  modal(
    copy ? 'Копировать' : 'Переместить',
    `<form id="pickForm" class="grid"><label>Папка назначения<input id="pickTo" list="pickList" value="${esc(fsState.cwd)}" placeholder="Корень хранилища" autocomplete="off"></label><datalist id="pickList" data-folders>${folderOptions()}</datalist><p class="hint">Отсутствующая папка создаётся автоматически. ${fromS3 ? 'Файлы загружаются из S3 на устройства хранения и занимают место в кластере.' : `Данные на устройствах не переносятся: меняется только путь${copy ? '; копия использует те же данные и не занимает места на дисках' : ''}.`}</p><div class="actions"><button class="primary">${copy ? 'Копировать' : 'Переместить'}</button></div></form>`,
  );
  $('pickForm').onsubmit = async (e) => {
    e.preventDefault();
    try {
      await fsApi({ Action: action, IDs: ids, Folders: folders, To: $('pickTo').value.trim() });
      closeLayer($('modal'));
      fsState.selected.clear();
      toast(fromS3 ? 'Загрузка поставлена в очередь задач' : copy ? 'Скопировано' : 'Перемещено');
    } catch (err) {
      fail(err);
    }
  };
}

// menuFor lists what can be done with a file or folder: getting it, putting it
// in order, using it, and apart from them deleting it. A row of a selection
// opens the menu of the whole selection.
function menuFor(target, at) {
  const folder = target.startsWith('D:');
  const id = folder ? target.slice(2) : target;
  const f = folder ? null : storedItems.get(id)?.file;
  const n = fsState.selected.size;
  if (n > 1 && fsState.selected.has(target))
    return popMenu(
      [
        ['zip', 'Скачать архивом', 'download'],
        null,
        !selectionFixed(fsState.selected) && ['move', 'Переместить', 'move'],
        ['copy', 'Копировать', 'copy'],
        !selectionInS3(fsState.selected) && ['copies', 'Число копий', 'storage'],
        ...(selectionFixed(fsState.selected) ? [] : [null, ['delete', 'Удалить', 'trash', selectionInS3(fsState.selected) ? 'из бакета' : 'в корзину']]),
      ].filter((x) => x !== false),
      at,
      (k) => fsClick.fbulk({ fbulk: k }),
      { icon: 'check', title: `Выбрано: ${n}`, note: 'Действие применяется ко всем' },
    );
  if (!folder && !f) return;
  const mine = fsState.section === 'mine';
  const fixed = fixedAt(folder ? id : f.Name, folder);
  const s3 = !!bucketAt(folder ? id : f.Name);
  const compute = can('compute') || role !== 'tenant';
  const copies = folder ? data.Storage.Folders?.find((x) => x.Path === id && !x.Shared)?.Replicas : 0;
  const groups = [
    [
      folder ? ['open', 'Открыть', 'folder'] : ['open', 'Подробнее', 'eye'],
      folder ? ['zip', 'Скачать архивом', 'download'] : ['download', 'Скачать', 'download'],
      ['share', 'Публичная ссылка', 'link'],
      folder && mine && ['grant', 'Дать доступ', 'users'],
    ],
    [
      !fixed && ['rename', 'Переименовать', 'edit'],
      !fixed && ['move', 'Переместить', 'move'],
      ['copy', 'Копировать', 'copy'],
    ],
    [
      compute && ['process', folder ? 'Обработать все файлы' : 'Обработать', 'tasks'],
      compute && ['template', 'Запустить шаблон', 'play'],
      compute && ['rule', 'Обрабатывать новые', 'repeat', 'правило'],
    ],
    compute && pluginActs(folder, folder ? id : f.Name),
    !s3 && [folder && ['settings', 'Число копий', 'storage', copies ? String(copies) : ''], folder && mine && ['life', 'Срок хранения', 'clock', 'правило']],
    !fixed && [['delete', 'Удалить', 'trash', s3 ? 'из бакета' : 'в корзину']],
  ];
  const items = groups
    .filter(Boolean)
    .map((g) => g.filter(Boolean))
    .filter((g) => g.length)
    .flatMap((g, i) => (i ? [null, ...g] : g));
  const inside = folder && fsPage.data?.Folders.find((d) => d.Path === id);
  popMenu(items, at, (k) => fileAction(k, folder, id, f), {
    icon: folder ? 'folder' : fileIcon(f.Name),
    title: baseName(folder ? id : f.Name),
    note: folder ? (inside ? `${count(inside.Count, 'файл', 'файла', 'файлов')}, ${size(inside.Size)}` : 'папка') : `${size(f.Size)}, ${ago(f.Created)}`,
  });
}
// popMenu shows actions next to a button or under the pointer; on a phone
// they come up from the bottom edge. An item is [key, text, icon, note], null
// a line between groups; head names what they apply to.
let shutMenu = null;
function popMenu(items, at, run, head) {
  const button = at.getBoundingClientRect ? at : null;
  const own = button && (button.dataset.fmenu || button);
  const again = own && shutMenu?.own === own;
  shutMenu?.();
  if (again) return; // the same button closes its menu
  const m = document.createElement('div');
  m.className = 'fsmenu';
  m.popover = 'manual'; // above everything; closing is handled below
  m.innerHTML = `${head ? `<header>${icon(head.icon, 20)}<div><b title="${esc(head.title)}">${esc(head.title)}</b><small>${esc(head.note)}</small></div></header>` : ''}<div role="menu" aria-label="${esc(head ? 'Действия: ' + head.title : 'Действия')}">${items
    .map((x) => (x ? `<button type="button" role="menuitem" tabindex="-1" data-fact="${x[0]}" class="${x[0] === 'delete' ? 'danger' : ''}">${x[2] ? icon(x[2], 17) : ''}<span>${x[1]}</span>${x[3] ? `<small>${esc(x[3])}</small>` : ''}</button>` : '<hr>'))
    .join('')}</div>`;
  const before = document.activeElement;
  document.body.append(m);
  m.showPopover();
  if (!matchMedia('(width < 620px)').matches) {
    const r = button ? button.getBoundingClientRect() : { top: at.y, bottom: at.y, left: at.x, right: at.x };
    const w = m.offsetWidth,
      h = m.offsetHeight,
      gap = button ? 6 : 2;
    const below = r.bottom + gap + h <= innerHeight - 8,
      above = r.top - gap - h >= 8;
    const x = button ? r.right - w : r.left + w > innerWidth - 8 ? r.left - w : r.left;
    m.style.left = Math.max(8, Math.min(innerWidth - w - 8, x)) + 'px';
    m.style.top = Math.max(8, below ? r.bottom + gap : above ? r.top - gap - h : innerHeight - h - 8) + 'px';
    m.classList.toggle('above', !below && above);
  }
  button?.setAttribute('aria-expanded', 'true');
  const outside = (e) => {
    const r = m.getBoundingClientRect();
    if (m.contains(e.target) && (e.target !== m || (e.clientX >= r.left && e.clientX <= r.right && e.clientY >= r.top && e.clientY <= r.bottom))) return;
    if (button && e.target.closest?.('[data-fmenu],[data-fadd]') && own === (e.target.closest('[data-fmenu]')?.dataset.fmenu || e.target.closest('[data-fadd]'))) return;
    close();
    // The press that closes the menu does not open the row under it.
    if (e.button === 0 && !e.target.closest?.('button,a,input,select,textarea,label')) {
      const eat = (c) => (c.stopPropagation(), c.preventDefault());
      addEventListener('click', eat, { capture: true, once: true });
      addEventListener('pointerup', () => setTimeout(() => removeEventListener('click', eat, true), 0), { once: true });
    }
  };
  const moved = (e) => (e.type === 'scroll' && m.contains(e.target)) || close();
  const close = (back) => {
    if (shutMenu !== close) return;
    shutMenu = null;
    removeEventListener('pointerdown', outside, true);
    removeEventListener('scroll', moved, true);
    removeEventListener('resize', moved);
    m.remove();
    // The list may have been drawn anew: its button is another one now.
    const b = button?.isConnected ? button : button?.dataset.fmenu ? [...document.querySelectorAll('[data-fmenu]')].find((x) => x.dataset.fmenu === button.dataset.fmenu) : null;
    b?.setAttribute('aria-expanded', 'false');
    if (back) (button ? b : before?.isConnected && before)?.focus?.({ preventScroll: true });
  };
  close.own = own;
  shutMenu = close;
  addEventListener('pointerdown', outside, true);
  addEventListener('scroll', moved, true);
  addEventListener('resize', moved);
  const all = [...m.querySelectorAll('[role=menuitem]')];
  all[0].focus({ preventScroll: true });
  m.onclick = async (e) => {
    const b = e.target.closest('[data-fact]');
    if (!b) return;
    close(true);
    try {
      await run(b.dataset.fact);
    } catch (err) {
      fail(err);
    }
  };
  m.onpointermove = (e) => e.pointerType === 'mouse' && e.target.closest('[role=menuitem]')?.focus({ preventScroll: true });
  m.onkeydown = (e) => {
    const i = all.indexOf(document.activeElement);
    const to = { ArrowDown: i + 1, ArrowUp: i < 0 ? all.length - 1 : i - 1, Home: 0, End: all.length - 1 }[e.key];
    if (to !== undefined) all[(to + all.length) % all.length].focus();
    else if (e.key === 'Escape' || e.key === 'Tab') close(true);
    else if (e.key.length === 1 && e.key !== ' ' && !e.ctrlKey && !e.metaKey && !e.altKey) {
      // A letter goes to the next action that begins with it.
      const next = [...all.slice(i + 1), ...all.slice(0, i + 1)].find((b) => b.querySelector('span').textContent.toLowerCase().startsWith(e.key.toLowerCase()));
      next?.focus();
    } else return;
    e.preventDefault();
    e.stopPropagation();
  };
}

function formModal(title, html, submit) {
  modal(title, html);
  const form = $('modal').querySelector('form');
  form.querySelector('input')?.focus();
  // A field refused by the server is marked until it is edited.
  const mark = (el, on) => {
    const ids = (el.getAttribute('aria-describedby') || '').split(' ').filter((x) => x && x !== 'modalError');
    if (on) ids.push('modalError');
    ids.length ? el.setAttribute('aria-describedby', ids.join(' ')) : el.removeAttribute('aria-describedby');
    on ? el.setAttribute('aria-invalid', 'true') : el.removeAttribute('aria-invalid');
  };
  form.oninput = (e) => {
    if (!e.target.matches('[aria-invalid]')) return;
    mark(e.target, false);
    $('modalError').textContent = '';
  };
  let busy = false;
  form.onsubmit = async (e) => {
    e.preventDefault();
    if (busy) return; // sent already
    busy = true;
    const button = e.submitter;
    button?.setAttribute('aria-busy', 'true');
    $('modalError').textContent = '';
    for (const el of form.querySelectorAll('[aria-invalid]')) mark(el, false);
    try {
      await submit();
    } catch (err) {
      fail(err);
      const el = err.field && form.isConnected && form.querySelector(`[data-field="${CSS.escape(err.field)}"]`);
      if (el) mark(el, true), el.focus();
    }
    busy = false;
    button?.removeAttribute('aria-busy');
  };
}

async function fileAction(act, folder, id, f) {
  const ids = folder ? [] : [id],
    folders = folder ? [id] : [];
  if (act.startsWith('plugin/')) return pluginAct(act, folder, id);
  if (act === 'open') return folder ? cd(id) : openFile(id);
  if (act === 'download') return download({ IDs: [id] });
  if (act === 'zip') return download({ Folder: id });
  if (act === 'move' || act === 'copy') return folderPicker(act, ids, folders);
  if (act === 'template') return templateFor(id, folder);
  if (act === 'rule') return openRule({ Name: '', Exts: folder ? [] : [f.Name.split('.').pop().toLowerCase()].filter((x) => x !== f.Name.toLowerCase()) }, folder ? id : parentPath(f.Name));
  if (act === 'life') return lifeDialog({ Folder: id });
  if (act === 'process') return createJob('', folder ? 'folder:' + id : id);
  if (act === 'delete') {
    if (!(await deleteAsked(ids, folders))) return;
    await fsApi({ Action: 'delete', IDs: ids, Folders: folders });
    return toast(selectionInS3([...ids, ...folders.map((p) => 'D:' + p)]) ? 'Удаляется из бакета' : `Перемещено в корзину; хранится ${data.Storage?.TrashDays || 7} дней`);
  }
  if (act === 'rename')
    return formModal(
      'Переименовать',
      `<form class="grid"><label>Новое имя<input id="renName" value="${esc(folder ? baseName(id) : baseName(f.Name))}" required maxlength="200"></label><div class="actions"><button class="primary">Сохранить</button></div></form>`,
      async () => {
        await fsApi({ Action: 'rename', IDs: ids, Folders: folders, Name: $('renName').value.trim() });
        closeLayer($('modal'));
        toast('Переименовано');
      },
    );
  if (act === 'settings') {
    const cur = data.Storage.Folders?.find((x) => x.Path === id)?.Replicas || '';
    return formModal(
      'Число копий: ' + baseName(id),
      `<form class="grid"><label>${titled('Копий на разных компьютерах', 'Применяется к файлам папки и вложенных папок, в том числе загруженным ранее. Main создаёт недостающие копии и удаляет избыточные.')}<input id="fsetCopies" type="number" min="0" max="${data.Storage?.MaxCopies || 10}" value="${cur}" placeholder="Как у родительской папки"></label><div class="actions"><button class="primary">Сохранить</button></div></form>`,
      async () => {
        await fsApi({ Action: 'folder-settings', Path: id, Replicas: +$('fsetCopies').value || 0 });
        closeLayer($('modal'));
        toast('Число копий для папки сохранено');
      },
    );
  }
  if (act === 'share')
    return formModal(
      'Публичная ссылка',
      `<form class="grid"><div class="cols"><label>${titled('Срок действия, дней', 'Значение 0 означает бессрочную ссылку.')}<input id="shDays" type="number" min="0" max="365" value="7"></label><label>Пароль<input id="shPass" type="text" placeholder="Без пароля" autocomplete="off"></label></div><p class="hint">По ссылке ${folder ? 'папка доступна для просмотра и загрузки целиком или по файлам' : 'файл можно скачать'} без входа в панель.</p><div class="actions"><button class="primary">Создать ссылку</button></div></form>`,
      async () => {
        const r = await api('storage/share-create', { IDs: ids, Folder: folder ? id : '', Replicas: +$('shDays').value || 0, Name: $('shPass').value });
        modal('Ссылка создана', `<p class="hint">Ссылка отображается однократно.</p><pre id="shLink" class="secret">${esc(location.origin + r.URL)}</pre><div class="actions"><button class="primary" data-copy="shLink">${icon('copy', 16)}Скопировать</button></div>`);
      },
    );
  if (act === 'grant') {
    const users = (data.Hosting?.Tenants || []).map((t) => t.Name);
    return formModal(
      'Доступ к папке ' + baseName(id),
      `<form class="grid"><label>${titled('Пользователь', 'Папка появляется у пользователя в разделе «Доступные мне», её файлы можно обрабатывать в задачах. Место учитывается у владельца папки.')}<input id="grTo" list="grList" required placeholder="Имя пользователя" autocomplete="off"></label><datalist id="grList">${users.map((u) => `<option value="${esc(u)}">`).join('')}</datalist><label class="check"><input type="checkbox" id="grWrite">Разрешить запись: загрузку, перемещение и удаление</label><div class="actions"><button class="primary">Дать доступ</button></div></form>`,
      async () => {
        await api('storage/grant', { Folder: id, To: $('grTo').value.trim(), Replicas: $('grWrite').checked ? 1 : 0 });
        closeLayer($('modal'));
        toast('Доступ выдан');
      },
    );
  }
}

function cd(path) {
  fsState.cwd = path;
  fsState.rows = 0;
  fsState.query = '';
  fsState.type = '';
  fsState.selected.clear();
  renderStorage();
}

// openFile shows a file: preview by type, versions, settings and chunks.
async function openFile(id, keep = false) {
  const d = await api('storage/file', { IDs: [id] });
  if (keep && sheetState?.id !== id) return;
  const f = d.File;
  keepItem(f);
  const t = typeOf(f.Name);
  const prev = sheetState?.type === 'file' && sheetState.id === id ? sheetState : null;
  const [state, hint] = copiesText(f);
  let preview = prev?.previewHTML;
  if (!keep || !preview) {
    if (t === 'image' || t === 'video' || t === 'audio' || /\.pdf$/i.test(f.Name)) {
      const url = esc((await api('storage/link', { IDs: [id] })).URL + '&inline=1');
      preview =
        t === 'image'
          ? `<img class="fpreview" src="${url}" alt="${esc(baseName(f.Name))}">`
          : t === 'video'
            ? `<video class="fpreview" controls preload="metadata" src="${url}"></video>`
            : t === 'audio'
              ? `<audio controls preload="metadata" src="${url}"></audio>`
              : `<iframe class="fpreview doc" src="${url}" title="${esc(baseName(f.Name))}"></iframe>`;
    } else preview = renderPreview(f, await api('storage/preview', { IDs: [id] }).catch((e) => ({ Error: e.message })));
  }
  const chunks = d.Chunks || [];
  const copy = (c) => `<span class="copy${c.Online ? '' : ' off'}" title="${esc(c.Machine)}${c.Online ? '' : ', не в сети'}">${esc(c.Device)}</span>`;
  const shown = prev?.allChunks ? chunks : chunks.slice(0, 20);
  const html = `<div class="sheetHead"><span>${esc(f.Name)}</span><span>${size(f.Size)}</span>${f.Source ? '<span>S3</span>' : `<span>${count(f.Chunks, 'часть', 'части', 'частей')}</span>`}<span title="${hint}">${f.Source ? 'только чтение' : `копий ${state}`}</span>${f.Encrypted || f.Source ? '' : '<span class="chipTag" title="Файл загружен до включения постоянного шифрования; Main перешифрует его в фоне">шифруется</span>'}</div>
<div id="fpView" class="fpview">${preview}</div>
${d.Writable ? `<form id="fileForm" class="cols addline"><label>Число копий<input id="ffCopies" type="number" min="1" max="${d.MaxCopies}" value="${f.Replicas}"></label><button class="primary">Сохранить</button></form>` : ''}
${
  d.Versions?.length
    ? `<h3>Предыдущие версии</h3><div class="byWorker">${d.Versions.map((v) => `<div><b>${stamp(v.Created)}</b><span>${size(v.Size)} ${d.Writable ? `<button class="link" data-fver="${v.ID}">Восстановить</button>` : ''} <button class="link" data-fget="${v.ID}">Скачать</button></span></div>`).join('')}</div>`
    : ''
}
${runsHTML(f)}
${f.Source ? '' : `<h3>Распределение по устройствам</h3><div class="byWorker">${(d.Devices || []).map((x) => `<div><b>${esc(x.Device)}</b><span>${count(x.Chunks, 'часть', 'части', 'частей')}${x.Online ? '' : ', не в сети'}</span></div>`).join('') || '<p class="muted">Данные временно хранит Main.</p>'}</div>
<details class="more"${prev?.chunksOpen ? ' open' : ''}><summary>Части (${chunks.length})</summary><div class="tableWrap"><table class="files chunks"><tbody>${shown.map((c) => `<tr><td>${c.Index}</td><td>${size(c.Size)}</td><td>${(c.Devices || []).map(copy).join('') || '<span class="badText">копии на устройствах отсутствуют</span>'}</td></tr>`).join('')}</tbody></table></div>${chunks.length > shown.length ? `<button class="link" data-fallchunks>Показать все ${chunks.length}</button>` : ''}</details>`}
<div class="actions">${d.Writable ? `<button class="ghost danger" data-fone="delete" data-id="${f.ID}">${icon('trash', 16)}Удалить</button><button class="ghost" data-fsharefile="${f.ID}">${icon('share', 16)}Ссылка</button>` : ''}<button class="ghost" data-fget="${f.ID}">${icon('download', 16)}Скачать</button>${can('compute') || role !== 'tenant' ? `<button class="ghost" data-ftemplate="${f.ID}">${icon('copy', 16)}Шаблон</button>` : ''}<button class="primary" data-fjob="${f.ID}">${icon('tasks', 16)}Обработать</button></div>`;
  const scroll = $('sheet').scrollTop;
  if (keep) put($('sheetBody'), html);
  else sheet(baseName(f.Name), html, { type: 'file', id });
  Object.assign(sheetState, { previewHTML: $('fpView').innerHTML, allChunks: prev?.allChunks, refreshed: Date.now() });
  sheetState.refresh = () => {
    if (Date.now() - sheetState.refreshed > 8000 && !$('fileForm')?.contains(document.activeElement) && !$('fpView').querySelector('video,audio')) {
      sheetState.chunksOpen = $('sheet').querySelector('details.more')?.open;
      openFile(id, true).catch(() => {});
    }
  };
  if (keep) $('sheet').scrollTop = scroll;
  const ff = $('fileForm');
  if (ff)
    ff.onsubmit = async (e) => {
      e.preventDefault();
      try {
        await api('storage/update', { IDs: [id], Replicas: +$('ffCopies').value });
        toast('Число копий сохранено; Main создаст или удалит копии в течение минуты');
      } catch (err) {
        fail(err);
      }
    };
}

// csvRows splits a table by its own separator, commas or the semicolons of
// Russian Excel, and keeps quoted fields whole.
function csvRows(text, sep, most) {
  text = text.replace(/^\uFEFF/, '');
  if (!sep) {
    const first = text.split(/\r?\n/, 1)[0].replace(/"[^"]*"/g, '');
    sep = [';', ',', '\t', '|'].map((s) => [first.split(s).length, s]).sort((a, b) => b[0] - a[0])[0][1];
  }
  const rows = [];
  let row = [],
    cell = '',
    quoted = false;
  const endRow = () => {
    row.push(cell);
    if (row.length > 1 || cell) rows.push(row);
    row = [];
    cell = '';
  };
  for (let i = 0; i < text.length && rows.length < most; i++) {
    const c = text[i];
    if (quoted) {
      if (c !== '"') cell += c;
      else if (text[i + 1] === '"') (cell += c), i++;
      else quoted = false;
    } else if (c === '"' && !cell) quoted = true;
    else if (c === sep) row.push(cell), (cell = '');
    else if (c === '\n') endRow();
    else if (c !== '\r') cell += c;
  }
  if (rows.length < most) endRow();
  return rows;
}
// renderPreview shows text, CSV as a table and JSON formatted, with a
// button for the next part.
function renderPreview(f, p) {
  if (!p || p.Error) return `<p class="badText">${esc(p?.Error || 'Предпросмотр недоступен')}</p>`;
  if (p.Binary) return '<p class="muted">Двоичные данные: предпросмотр недоступен, файл можно скачать.</p>';
  const next = p.Offset + new TextEncoder().encode(p.Text).length;
  const more = next < f.Size ? `<button class="link more-text" data-fmore="${next}">Показать дальше, осталось ${size(f.Size - next)}</button>` : '';
  if (/\.(csv|tsv)$/i.test(f.Name)) {
    const rows = csvRows(p.Text, /\.tsv$/i.test(f.Name) ? '\t' : '', 300);
    const head = p.Offset === 0;
    return `<div class="tableWrap preview"><table class="csvtable">${rows.map((r, i) => `<tr>${r.map((c) => (head && !i ? `<th>${esc(c)}</th>` : `<td>${esc(c)}</td>`)).join('')}</tr>`).join('')}</table></div>${more}`;
  }
  if (/\.json$/i.test(f.Name) && p.Offset === 0 && !more) {
    try {
      return `<pre class="log preview">${esc(JSON.stringify(JSON.parse(p.Text), null, 2))}</pre>`;
    } catch {}
  }
  return `<pre class="log preview">${esc(p.Text)}</pre>${more}`;
}

/* Events */
document.addEventListener('contextmenu', (e) => {
  const r = e.target.closest('tr[data-fopen], tr.folder, .tile');
  if (!r || view !== 'storage' || fsState.section === 'trash' || !r.dataset.fdrag) return;
  e.preventDefault();
  menuFor(r.dataset.fdrag, { x: e.clientX, y: e.clientY });
});
document.addEventListener('toggle', (e) => {
  const g = e.target.dataset?.ugroup;
  if (g) (usageState.open ??= {})[g] = e.target.open;
}, true);
const selectionParts = () => {
  const sel = [...fsState.selected];
  return [sel.filter((x) => !x.startsWith('D:')), sel.filter((x) => x.startsWith('D:')).map((x) => x.slice(2))];
};
const fsClick = {
  fsec(d) {
    fsState.section = d.fsec;
    fsState.cwd = '';
    fsState.selected.clear();
    renderStorage();
  },
  fsel(d, e) {
    const s = fsState.selected;
    if (e.shiftKey && fsState.last) {
      const all = [...document.querySelectorAll('[data-fsel]')].map((x) => x.dataset.fsel);
      const [a, z] = [all.indexOf(fsState.last), all.indexOf(d.fsel)].sort((x, y) => x - y);
      if (a >= 0) for (const id of all.slice(a, z + 1)) s.add(id);
    } else if (s.has(d.fsel)) s.delete(d.fsel);
    else s.add(d.fsel);
    fsState.last = d.fsel;
    renderStorage();
  },
  fselall() {
    const all = [...document.querySelectorAll('[data-fsel]')].map((x) => x.dataset.fsel);
    if (fsState.selected.size === all.length) fsState.selected.clear();
    else all.forEach((id) => fsState.selected.add(id));
    renderStorage();
  },
  fsort(d) {
    fsState.back = fsState.sort === d.fsort && !fsState.back;
    fsState.sort = d.fsort;
    localStorage.setItem('fs-sort', d.fsort);
    renderStorage();
  },
  fzip: (d) => download({ Folder: d.fzip }),
  fadd: (d, e, b) => (e.stopPropagation(), popMenu([['files', 'Файлы', 'file'], ['dir', 'Папку целиком', 'folder'], ['url', 'По ссылке из интернета', 'link'], ...(may('storage.manage') ? [null, ['s3', 'Подключить S3', 'storage']] : [])], b, (k) => ({ files: () => pickFiles(false), dir: () => pickFiles(true), url: fsClick.fimport, s3: () => s3TargetDialog('') })[k]())),
  fcd: (d) => cd(d.fcd),
  fopen: (d) => openFile(d.fopen),
  fview(d) {
    fsState.view = d.fview;
    localStorage.setItem('fs-view', d.fview);
    renderStorage();
  },
  fmenu: (d, e, b) => (e.stopPropagation(), menuFor(d.fmenu, b)),
  async fbulk(d) {
    const [ids, folders] = selectionParts();
    const act = d.fbulk;
    if (act === 'clear') return fsState.selected.clear(), renderStorage();
    if (act === 'move' || act === 'copy') return folderPicker(act, ids, folders);
    if (act === 'zip') {
      if (ids.length === 1 && !folders.length) return download({ IDs: ids });
      if (folders.length === 1 && !ids.length) return download({ Folder: folders[0] });
      return download({ IDs: ids, Folders: folders });
    }
    if (act === 'copies')
      return formModal(
        'Число копий',
        `<form class="grid"><label>Копий на разных компьютерах<input id="bulkCopies" type="number" min="1" max="${data.Storage?.MaxCopies || 10}" value="2" required></label><p class="hint">Для выбранных папок значение сохраняется как настройка папки и применится к вложенным файлам.</p><div class="actions"><button class="primary">Применить</button></div></form>`,
        async () => {
          const n = +$('bulkCopies').value;
          for (const id of ids) await api('storage/update', { IDs: [id], Replicas: n });
          for (const p of folders) await fsApi({ Action: 'folder-settings', Path: p, Replicas: n });
          closeLayer($('modal'));
          toast('Число копий изменено');
        },
      );
    const s3 = act === 'delete' && selectionInS3(fsState.selected);
    if (act === 'delete' && !(await deleteAsked(ids, folders))) return;
    if (act === 'purge' && !(await ask('Удалить безвозвратно?', 'Файлы будут удалены со всех устройств без возможности восстановления.', 'Удалить безвозвратно'))) return;
    await fsApi({ Action: act, IDs: ids, Folders: folders });
    fsState.selected.clear();
    toast({ delete: s3 ? 'Удаляется из бакета' : 'Перемещено в корзину', restore: 'Восстановлено', purge: 'Удалено безвозвратно' }[act]);
  },
  async fone(d) {
    const s3 = d.fone === 'delete' && selectionInS3([d.id]);
    if (d.fone === 'delete' && !(await deleteAsked([d.id], []))) return;
    await fsApi({ Action: d.fone, IDs: [d.id] });
    if (d.fone === 'delete' && sheetState?.id === d.id) closeLayer($('sheet'));
    toast(d.fone === 'restore' ? 'Восстановлено' : s3 ? 'Удаляется из бакета' : 'Перемещено в корзину');
  },
  async fempty() {
    if (!(await ask('Очистить корзину?', 'Файлы будут безвозвратно удалены со всех устройств.', 'Очистить'))) return;
    await fsApi({ Action: 'empty-trash' });
    toast('Корзина очищена');
  },
  fmkdir: () =>
    formModal('Новая папка', `<form class="grid"><label>Имя папки<input id="mkName" required maxlength="200" placeholder="Например: logs/2026"></label><p class="hint">Вложенные папки разделяются знаком «/».</p><div class="actions"><button class="primary">Создать</button></div></form>`, async () => {
      await fsApi({ Action: 'mkdir', Path: joinPath(fsState.cwd, $('mkName').value.trim()) });
      closeLayer($('modal'));
    }),
  fupload: () => pickFiles(false),
  fuploaddir: () => pickFiles(true),
  fimport: () =>
    formModal(
      'Загрузка по ссылке',
      `<form class="grid"><label>Адрес файла<input id="impURL" type="url" required placeholder="https://example.com/data/access.log"></label><label>Имя в хранилище<input id="impName" placeholder="Как в адресе, в текущей папке"></label><p class="hint">Файл загружается устройством хранения. Состояние отображается в разделе «Задачи».</p><div class="actions"><button class="primary">Загрузить</button></div></form>`,
      async () => {
        const name = $('impName').value.trim();
        await api('storage/import', { Name: $('impURL').value.trim(), Path: name ? joinPath(fsState.cwd, name) : '', To: fsState.cwd, Replicas: +uploadOpts().copies || 0 });
        closeLayer($('modal'));
        toast('Загрузка поставлена в очередь задач');
      },
    ),
  fusage: () => loadUsage(true),
  async fverdel(d) {
    const all = !d.fverdel;
    if (!(await ask(all ? 'Удалить все прежние версии?' : 'Удалить версию?', all ? 'Файлы сохраняются. Операция необратима.' : 'Операция необратима.', 'Удалить'))) return;
    await fsApi(all ? { Action: 'version-delete', Name: 'all' } : { Action: 'version-delete', IDs: [d.fverdel] });
    toast('Удалено');
    loadUsage(true);
  },
  async fupdel(d) {
    await api('storage/uploads-delete', { IDs: [d.fupdel] });
    toast('Загрузка удалена');
    loadUsage(true);
  },
  async fcodedel(d) {
    const all = !d.fcodedel;
    if (!(await ask(all ? 'Удалить неиспользуемый код и сборки?' : 'Удалить программу?', `${all ? `Записей: ${d.n}. ` : ''}Удаляются также связанные завершённые задачи с журналами, цепочки и прежние версии проектов. Файлы результатов и работающие версии останутся. Операция необратима.`, 'Удалить'))) return;
    const r = await api('storage/code-delete', all ? { Action: 'all' } : { IDs: [d.fcodedel] });
    toast(r.Deleted ? `Удалено записей: ${r.Deleted}, ${size(r.Size)}` : 'Нет данных для удаления');
    loadUsage(true);
  },
  async flost() {
    const n = data.Storage?.Totals?.Lost || 0;
    if (!(await ask(`Удалить недоступные файлы: ${n}?`, `Файлы попадут в корзину и будут удалены окончательно через ${data.Storage?.TrashDays || 7} дней. При возвращении устройств до этого срока файлы можно восстановить.`, 'Убрать'))) return;
    const lost = await listFiles({ Section: 'lost', Limit: 50000 });
    await fsApi({ Action: 'delete', IDs: lost.Files.map((f) => f.ID) });
    toast('Перемещено в корзину');
  },
  async faway(d) {
    if (!(await ask('Прекратить ожидание ' + d.faway + '?', 'Main прекратит учёт удалённых данных устройства. При его возвращении они будут отнесены к неучтённым.', 'Прекратить'))) return;
    await api('storage/away-forget', { Name: d.faway });
    toast('Записи удалены');
    loadUsage(true);
  },
  async funknown(d) {
    if (!(await ask('Удалить лишние данные с ' + d.funknown + '?', 'Удаляются только неучтённые части. Операция необратима.', 'Удалить'))) return;
    const r = await api('storage/unknown-delete', { Name: d.funknown });
    toast(r.Deleted ? `Освобождено ${size(r.Size)}` : 'Данные появились недавно. Повторите операцию через 10 минут');
    loadUsage(true);
  },
  fdrivekey: async () => {
    const k = await api('storage/s3-key-create', { Name: 'Сетевой диск' });
    modal(
      'Имя и пароль для диска',
      `<p class="hint">Пароль отображается однократно. Для отзыва доступа удалите ключ в этом разделе.</p>${[['Имя пользователя', 'dkUser', k.ID], ['Пароль', 'dkPass', k.Secret]].map(([t, id, v]) => `<h4>${t}</h4><div class="keyline"><pre id="${id}" class="secret">${esc(v)}</pre><button type="button" class="ghost icon" data-copy="${id}" aria-label="Скопировать" title="Скопировать">${icon('copy', 16)}</button></div>`).join('')}<div class="actions"><button type="button" class="primary" data-close-modal>Готово</button></div>`,
    );
  },
  fsharedel: async (d) => (await api('storage/share-delete', { Name: d.fsharedel }), toast('Ссылка отключена')),
  fgrantdel: async (d) => (await api('storage/grant-delete', { Name: d.fgrantdel }), toast('Доступ отозван')),
  fs3new: () =>
    formModal('Ключ S3', `<form class="grid"><label>Название<input id="s3Name" maxlength="64" placeholder="Например: резервные копии"></label><div class="actions"><button class="primary">Создать</button></div></form>`, async () => {
      const k = await api('storage/s3-key-create', { Name: $('s3Name').value.trim() });
      const cfg = `[orbita]\ntype = s3\nprovider = Other\naccess_key_id = ${k.ID}\nsecret_access_key = ${k.Secret}\nendpoint = ${location.origin}\nforce_path_style = true`;
      modal(
        'Ключ создан',
        `<p class="hint">Секрет отображается однократно.</p><div class="byWorker"><div><b>Access Key ID</b><span><code>${esc(k.ID)}</code></span></div><div><b>Secret Access Key</b><span><code>${esc(k.Secret)}</code></span></div></div>
<h3>rclone</h3><pre id="s3Rclone" class="secret">${esc(cfg)}</pre><div class="actions"><button data-copy="s3Rclone">${icon('copy', 16)}Скопировать</button></div>
<h3>aws</h3><pre id="s3Aws" class="secret">${esc(`AWS_ACCESS_KEY_ID=${k.ID} AWS_SECRET_ACCESS_KEY=${k.Secret} aws --endpoint-url ${location.origin} s3 ls`)}</pre><div class="actions"><button data-copy="s3Aws">${icon('copy', 16)}Скопировать</button></div>`,
      );
    }),
  async fs3del(d) {
    if (!(await ask('Удалить ключ S3?', 'Программы, использующие этот ключ, потеряют доступ к хранилищу.', 'Удалить'))) return;
    await api('storage/s3-key-delete', { Name: d.fs3del });
    toast('Ключ удалён');
  },
  fscrub: async () => (await api('storage/scrub', {}), toast('Проверка целостности запущена, ход отображается в этом разделе')),
  fdevset: (d) => storeDialog(d.fdevset),
  fout: (d) => outDialog(d.fout, d.bucket),
  async fmaintoff(d) {
    await api('storage/maintenance', { Name: d.fmaintoff, Action: 'off' });
    toast('Обслуживание завершено');
  },
  fs3edit: (d) => s3TargetDialog(d.fs3edit),
  async fs3drain(d) {
    if (d.on === '1' && !(await ask('Освободить хранилище?', 'Копии будут перенесены на устройства или другие хранилища, новые данные в бакет не поступят.', 'Освободить'))) return;
    await api(d.on === '1' ? 'storage/s3-target-drain' : 'storage/s3-target-undrain', { Name: d.fs3drain });
    toast(d.on === '1' ? 'Хранилище освобождается' : 'Хранилище снова принимает данные');
  },
  async fs3remove(d) {
    if (!(await ask('Отключить хранилище S3?', 'Содержимое бакета сохраняется у поставщика. Папка бакета будет убрана из хранилища кластера.', 'Отключить'))) return;
    await api('storage/s3-target-delete', { Name: d.fs3remove });
    toast('Хранилище отключено');
  },
  async fdrain(d) {
    if (d.on === '1' && !(await ask('Очистить ' + d.fdrain + ' безвозвратно?', 'Данные переносятся на другие компьютеры и удаляются с этого устройства. Единственные копии сохраняются до появления места для переноса.', 'Очистить'))) return;
    await api('storage/drain', { Name: d.fdrain, Replicas: +d.on });
    toast(d.on === '1' ? 'Данные переносятся, устройство очищается' : 'Устройство снова хранит данные');
  },
  async fs3refresh(d) {
    toast((await api('storage/s3-refresh', { Name: d.fs3refresh })) ? 'Список объектов обновлён' : 'Список объектов обновляется');
  },
  async fs3ops(d) {
    await api('storage/s3-ops', { Name: d.fs3ops, Action: d.act });
    toast(d.act === 'retry' ? 'Операции поставлены в очередь' : 'Записи удалены');
  },
  fgo(d) {
    fsState.section = 'mine';
    cd(d.fgo);
  },
  fmorerows() {
    fsState.rows = (fsState.rows || 300) + 500;
    renderStorage();
  },
  fjob: (d) => createJob('', d.fjob),
  fget: (d) => download({ IDs: [d.fget] }),
  fsharefile: (d) => fileAction('share', false, d.fsharefile),
  async fver(d) {
    await fsApi({ Action: 'version-restore', IDs: [d.fver] });
    if (sheetState) closeLayer($('sheet'));
    usageState.at = 0;
    toast('Версия восстановлена');
  },
  fallchunks() {
    sheetState.allChunks = true;
    sheetState.chunksOpen = true;
    openFile(sheetState.id, true);
  },
  async fmore(d, e, b) {
    const f = storedItems.get(sheetState.id)?.file;
    const p = await api('storage/preview', { IDs: [sheetState.id], Offset: +d.fmore });
    b.remove();
    $('fpView').insertAdjacentHTML('beforeend', renderPreview(f, p));
    sheetState.previewHTML = $('fpView').innerHTML;
  },
  ucancel(d) {
    cancelUpload(uploads.find((x) => x.id === d.ucancel));
    renderUploads();
  },
  uretryall() {
    for (const u of uploads) if (u.state === 'error') u.state = 'wait';
    pumpUploads();
    renderUploads();
  },
  ucancelall() {
    for (const u of uploads) if (u.state === 'run' || u.state === 'wait') cancelUpload(u);
    renderUploads();
  },
  ufold() {
    uploadsFolded = !uploadsFolded;
    renderUploads();
  },
  uretry(d) {
    uploads.find((x) => x.id === d.uretry).state = 'wait';
    pumpUploads();
    renderUploads();
  },
  uclear() {
    for (const u of uploads)
      if (u.state === 'done' || u.state === 'cancel' || u.state === 'error') {
        u.settle?.(null); // a failed one is not tried again
        u.state = 'hidden';
      }
    renderUploads();
  },
};
const fsKeys = Object.keys(fsClick);
const fsSelector = fsKeys.map((k) => `[data-${k}]`).join(',');
document.addEventListener('click', async (e) => {
  let b = e.target.closest(fsSelector);
  if (!b) return;
  // A click on a checkbox or a button inside a row acts on that control.
  if ((b.dataset.fopen || b.dataset.fcd !== undefined) && b.matches('tr,.tile') && e.target.closest('input,button,a') && !e.target.closest('input,button,a').matches(fsSelector)) return;
  const k = fsKeys.find((x) => b.dataset[x] !== undefined);
  try {
    await fsClick[k](b.dataset, e, b);
  } catch (err) {
    fail(err);
  }
});

// Drag and drop: files from the computer upload into the folder under the
// pointer; rows dragged onto a folder or a crumb move there.
const clearDrop = () => document.querySelectorAll('.droptarget').forEach((x) => x.classList.remove('droptarget'));
document.addEventListener('dragstart', (e) => {
  const r = e.target.closest?.('[data-fdrag]');
  if (!r) return;
  const sel = fsState.selected.has(r.dataset.fdrag) ? [...fsState.selected] : [r.dataset.fdrag];
  e.dataTransfer.setData('application/x-orbita', JSON.stringify(sel));
  e.dataTransfer.effectAllowed = 'move';
});
// Files from the computer may be dropped anywhere in the window while the
// storage is open; an overlay names the folder they go to.
const fromComputer = (e) => [...(e.dataTransfer?.types || [])].includes('Files');
const canUpload = () => ['mine', 'shared'].includes(fsState.section) && !bucketAt(fsState.cwd)?.ReadOnly;
function dropOverlay(folder) {
  let o = $('dropOverlay');
  if (folder === null) return o?.remove();
  if (!o) {
    o = document.createElement('div');
    o.id = 'dropOverlay';
    o.setAttribute('aria-hidden', 'true');
    document.body.append(o);
  }
  const text = canUpload()
    ? `<b>Отпустите для загрузки</b><span>в папку «${esc(folder || (fsState.section === 'shared' ? 'Доступные мне' : 'Мои файлы'))}»</span>`
    : bucketAt(fsState.cwd) ? '<b>Папка S3 доступна только для чтения</b>' : '<b>Загрузка доступна в разделе «Мои файлы»</b>';
  if (o.dataset.text !== text) {
    o.innerHTML = `<div>${icon('upload', 32)}${text}</div>`;
    o.dataset.text = text;
  }
}
document.addEventListener('dragover', (e) => {
  if (view !== 'storage') return;
  const files = fromComputer(e);
  const zone = e.target.closest?.('[data-drop]');
  if (!files && !zone) return;
  e.preventDefault();
  clearDrop();
  const folder = e.target.closest?.('[data-fdrop]');
  if (folder) folder.classList.add('droptarget');
  if (files) dropOverlay(folder ? folder.dataset.fdrop : fsState.cwd);
  else zone.classList.add('droptarget');
});
document.addEventListener('dragleave', (e) => {
  if (!e.relatedTarget) dropOverlay(null); // the pointer left the window
  if (!e.relatedTarget?.closest?.('[data-drop]')) clearDrop();
});
document.addEventListener('dragend', () => (clearDrop(), dropOverlay(null)));
document.addEventListener('drop', async (e) => {
  dropOverlay(null);
  if (view !== 'storage' || (!fromComputer(e) && !e.target.closest?.('[data-drop]'))) return;
  e.preventDefault();
  clearDrop();
  const target = e.target.closest('[data-fdrop]')?.dataset.fdrop ?? fsState.cwd;
  try {
    const moved = e.dataTransfer.getData('application/x-orbita');
    if (moved) {
      const sel = JSON.parse(moved).filter((x) => x !== 'D:' + target);
      const ids = sel.filter((x) => !x.startsWith('D:')),
        folders = sel.filter((x) => x.startsWith('D:')).map((x) => x.slice(2));
      if (fsState.section === 'trash' || (!ids.length && !folders.length) || ids.every((id) => parentPath(storedItems.get(id)?.file?.Name || '') === target) && !folders.length) return;
      await fsApi({ Action: 'move', IDs: ids, Folders: folders, To: target });
      fsState.selected.clear();
      return toast('Перемещено в «' + (target || 'Мои файлы') + '»');
    }
    if (!canUpload()) return toast(bucketAt(fsState.cwd) ? 'Папка S3 доступна только для чтения' : 'Чтобы загрузить файлы, откройте «Мои файлы»');
    const items = await collectEntries([...e.dataTransfer.items]);
    uploadDialog(items.map((it) => ({ file: it.file, rel: it.path })), target);
  } catch (err) {
    fail(err);
  }
});
document.addEventListener('keydown', (e) => {
  if (view !== 'storage' || e.target.closest('input:not([type=checkbox]),textarea,select,[role=menu]') || $('sheet').open || $('modal').open) return;
  if (e.key === 'Escape' && fsState.selected.size) {
    fsState.selected.clear();
    return renderStorage();
  }
  if (e.key === 'Delete' && fsState.selected.size) document.querySelector('[data-fbulk=delete],[data-fbulk=purge]')?.click();
  if (e.key === 'Backspace' && fsState.cwd) cd(parentPath(fsState.cwd));
  if ((e.ctrlKey || e.metaKey) && e.key === 'a' && !['access', 'place', 'auto'].includes(fsState.section)) {
    e.preventDefault();
    document.querySelectorAll('[data-fsel]').forEach((x) => fsState.selected.add(x.dataset.fsel));
    renderStorage();
  }
});
addEventListener('beforeunload', (e) => {
  if (uploads.some((u) => u.state === 'run' || u.state === 'wait')) e.preventDefault();
});
