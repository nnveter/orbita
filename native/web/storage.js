/* Storage: a file manager over the distributed storage. Files are split
   into chunks kept on devices; Main keeps only where the chunks lie. */

const fsState = { section: 'mine', cwd: '', query: '', type: '', view: localStorage.getItem('fs-view') || 'list', sort: 'name', selected: new Set() };
const fileTypes = {
  text: ['Текст', /\.(txt|log|csv|tsv|json|jsonl|md|xml|ya?ml|ini|conf|sql|py|js|ts|go|c|h|java|sh)$/i],
  image: ['Изображения', /\.(png|jpe?g|gif|webp|svg|bmp|avif)$/i],
  video: ['Видео', /\.(mp4|webm|mov|mkv)$/i],
  audio: ['Аудио', /\.(mp3|wav|ogg|flac|m4a)$/i],
  archive: ['Архивы', /\.(zip|tar|gz|tgz|7z|rar|zst)$/i],
};
const typeOf = (name) => Object.keys(fileTypes).find((k) => fileTypes[k][1].test(name)) || 'other';
const fileIcon = (name) => (typeOf(name) === 'image' || typeOf(name) === 'video' ? 'image' : 'file');
const baseName = (p) => p.slice(p.lastIndexOf('/') + 1);
const parentPath = (p) => (p.includes('/') ? p.slice(0, p.lastIndexOf('/')) : '');
const isUnder = (p, dir) => !dir || p === dir || p.startsWith(dir + '/');
const joinPath = (...parts) => parts.filter(Boolean).join('/');
const fsApi = (body) => api('storage/fs', body);
// size shows bytes in readable units; small files are not rounded to zero.
const size = (b) => (b < 1024 ? `${b} Б` : b < 1048576 ? `${(b / 1024).toFixed(b < 10240 ? 1 : 0)} КиБ` : gib(b / 1048576));
const download = async (body) => (location.href = (await api('storage/link', body)).URL);

/* Lede: usage against the user's limit */
function storageLede() {
  const st = data.Storage || {};
  const files = (st.Files || []).filter((f) => !f.Deleted && !f.Shared);
  const total = files.reduce((s, f) => s + f.Size, 0);
  const n = count(files.length, 'файл', 'файла', 'файлов');
  if (role === 'tenant' && data.Account) {
    const q = data.Account.Quota,
      used = data.Account.Usage?.StorageMiB || 0;
    if (q.StorageMiB === -1) return `Занято <b>${gib(used)}</b>; лимит хранилища не ограничен. ${n}.`;
    if (!q.StorageMiB) return '<b class="badText">Хранилище не входит в лимиты учётной записи.</b> Обратитесь к администратору.';
    const free = Math.max(0, q.StorageMiB - used);
    return `Занято <b>${gib(used)}</b> из ${gib(q.StorageMiB)}, свободно <b class="${free < q.StorageMiB / 10 ? 'warnText' : ''}">${gib(free)}</b>. ${n}.`;
  }
  return `${n}, ${size(total)}; устройств хранения ${(st.Devices || []).length}.${st.OnMainMiB ? ` <b class="warnText">На Main временно находится ${gib(st.OnMainMiB)}: данные будут перенесены на устройства.</b>` : ''}`;
}

// usageBar shows the user's limit as a meter above the files.
function usageBar() {
  if (role !== 'tenant' || !data.Account) return '';
  const q = data.Account.Quota,
    used = data.Account.Usage?.StorageMiB || 0;
  if (!(q.StorageMiB > 0)) return '';
  const pct = Math.min(100, (100 * used) / q.StorageMiB);
  return `<div class="usage"><div class="track thin"><span class="seg" style="left:0;width:${pct}%;--h:${pct > 90 ? 20 : 200}"></span></div><small>Учитывается размер файлов без резервных копий.</small></div>`;
}

function copiesText(f) {
  if (f.Available < 1) return [`<span class="badText">доступно ${Math.floor(f.Available * 100)}%</span>`, 'Часть кусков недоступна: устройства с их копиями не в сети.'];
  if (f.OnMain) return ['<span class="warnText">ожидает переноса</span>', 'Часть кусков временно хранит Main.'];
  const computers = new Set((data.Storage?.Devices || []).map((d) => d.Machine)).size;
  if (f.Copies < f.Replicas && computers && computers <= f.Copies)
    return [`<span class="warnText">${f.Copies} из ${f.Replicas}</span>`, `Компьютеров для хранения: ${computers}; недостающие копии появятся при подключении других компьютеров.`];
  if (f.Copies < f.Replicas) return [`<span class="warnText">${f.Copies} из ${f.Replicas}</span>`, 'Недостающие копии создаются автоматически.'];
  return [`<span class="okText">${f.Copies}</span>`, 'Все куски доступны в заданном числе копий.'];
}

/* The tree of the current section */
function sectionFiles() {
  const all = data.Storage?.Files || [];
  if (fsState.section === 'trash') return all.filter((f) => f.Deleted);
  const shared = fsState.section === 'shared';
  return all.filter((f) => !f.Deleted && !!f.Shared === shared);
}
function listing() {
  const files = sectionFiles();
  const shared = fsState.section === 'shared';
  if (fsState.section === 'trash') return { folders: [], files: files.sort((a, b) => b.Deleted - a.Deleted) };
  const q = fsState.query.trim().toLowerCase();
  if (q || fsState.type)
    return { folders: [], files: files.filter((f) => (!q || f.Name.toLowerCase().includes(q)) && (!fsState.type || typeOf(f.Name) === fsState.type)) };
  const cwd = fsState.cwd;
  const folders = new Map();
  const add = (p, explicit) => {
    if (!isUnder(p, cwd) || p === cwd) return;
    const rest = cwd ? p.slice(cwd.length + 1) : p;
    const full = joinPath(cwd, rest.split('/')[0]);
    const f = folders.get(full) || { path: full, size: 0, count: 0 };
    if (explicit && explicit.Path === full) f.explicit = explicit;
    folders.set(full, f);
  };
  for (const f of files) add(parentPath(f.Name), null);
  for (const d of data.Storage?.Folders || []) if (!!d.Shared === shared) add(d.Path, d);
  for (const f of files)
    for (const [p, v] of folders)
      if (isUnder(f.Name, p)) {
        v.size += f.Size;
        v.count++;
      }
  const here = files.filter((f) => parentPath(f.Name) === cwd);
  const sorter = { name: (a, b) => a.Name.localeCompare(b.Name, 'ru'), size: (a, b) => b.Size - a.Size, new: (a, b) => b.Created - a.Created }[fsState.sort];
  return { folders: [...folders.values()].sort((a, b) => a.path.localeCompare(b.path, 'ru')), files: here.sort(sorter) };
}

/* Rendering */
function renderStorage() {
  const st = data.Storage || {};
  const sec = fsState.section;
  const trashCount = (st.Files || []).filter((f) => f.Deleted).length;
  const sections = [
    ['mine', 'folder', 'Мои файлы'],
    ...(role === 'tenant' || (st.Files || []).some((f) => f.Shared) ? [['shared', 'users', 'Доступные мне']] : []),
    ['trash', 'trash', `Корзина${trashCount ? ` <em>${trashCount}</em>` : ''}`],
    ['links', 'link', 'Ссылки и доступ'],
    ...(role === 'admin' ? [['devices', 'devices', 'Устройства хранения']] : []),
  ];
  const nav = `<nav class="fsnav" aria-label="Разделы хранилища">${sections.map(([k, ic, t]) => `<button data-fsec="${k}" aria-pressed="${sec === k}">${icon(ic, 16)}<span>${t}</span></button>`).join('')}</nav>`;
  const body = sec === 'links' ? linksSection() : sec === 'devices' ? devicesSection() : filesSection();
  const focused = document.activeElement?.id;
  put($('storageBody'), `${usageBar()}<div class="fs" data-drop>${nav}<div class="fsmain">${body}</div></div>`);
  const qi = $('fsQuery');
  if (qi) {
    if (focused === 'fsQuery') {
      qi.focus();
      qi.setSelectionRange(qi.value.length, qi.value.length);
    }
    qi.oninput = () => ((fsState.query = qi.value), renderStorage());
    $('fsType').onchange = () => ((fsState.type = $('fsType').value), renderStorage());
    $('fsSort').onchange = () => ((fsState.sort = $('fsSort').value), renderStorage());
  }
  renderUploads();
}

function crumbs() {
  if (fsState.section === 'trash') return `<div class="crumbs"><b>Корзина</b><span class="muted">удалённые файлы хранятся ${data.Storage?.TrashDays || 7} дней</span></div>`;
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
  const { folders, files } = listing();
  const trash = fsState.section === 'trash';
  const sel = fsState.selected;
  for (const id of [...sel]) if (!files.some((f) => f.ID === id) && !folders.some((d) => 'D:' + d.path === id)) sel.delete(id);
  const searching = fsState.query || fsState.type;
  const tools = trash
    ? `<div class="toolbar">${crumbs()}<span class="grow"></span><button class="ghost danger" data-fempty ${sectionFiles().length ? '' : 'disabled'}>${icon('trash', 16)}Очистить корзину</button></div>`
    : `<div class="toolbar">${crumbs()}<span class="grow"></span>
<button class="ghost" data-fmkdir>${icon('folder', 16)}Новая папка</button>
<button class="ghost" data-fimport>${icon('link', 16)}По ссылке</button>
<button class="ghost" data-fuploaddir>${icon('folder', 16)}Загрузить папку</button>
<button class="primary" data-fupload>${icon('upload', 16)}Загрузить файлы</button></div>
<div class="toolbar"><label class="field search"><span data-icon="search">${icon('search', 16)}</span><input type="search" id="fsQuery" placeholder="Поиск во всех папках" value="${esc(fsState.query)}" aria-label="Поиск файлов"></label>
<select id="fsType" aria-label="Тип файлов"><option value="">Все типы</option>${Object.entries(fileTypes).map(([k, [t]]) => `<option value="${k}" ${fsState.type === k ? 'selected' : ''}>${t}</option>`).join('')}<option value="other" ${fsState.type === 'other' ? 'selected' : ''}>Прочее</option></select>
<select id="fsSort" aria-label="Сортировка"><option value="name" ${fsState.sort === 'name' ? 'selected' : ''}>По имени</option><option value="new" ${fsState.sort === 'new' ? 'selected' : ''}>Сначала новые</option><option value="size" ${fsState.sort === 'size' ? 'selected' : ''}>Сначала большие</option></select>
<span class="viewswitch" role="group" aria-label="Вид"><button data-fview="list" aria-pressed="${fsState.view === 'list'}">Список</button><button data-fview="grid" aria-pressed="${fsState.view === 'grid'}">Плитка</button></span></div>`;
  const selBar = sel.size
    ? `<div class="selbar"><b>Выбрано: ${sel.size}</b>${
        trash
          ? `<button class="ghost" data-fbulk="restore">${icon('undo', 16)}Восстановить</button><button class="ghost danger" data-fbulk="purge">${icon('trash', 16)}Удалить навсегда</button>`
          : `<button class="ghost" data-fbulk="move">${icon('folder', 16)}Переместить</button><button class="ghost" data-fbulk="copy">${icon('copy', 16)}Копировать</button><button class="ghost" data-fbulk="zip">${icon('download', 16)}Скачать</button><button class="ghost" data-fbulk="copies">Число копий</button><button class="ghost danger" data-fbulk="delete">${icon('trash', 16)}Удалить</button>`
      }<span class="grow"></span><button class="ghost" data-fbulk="clear">Снять выбор</button></div>`
    : '';
  if (!folders.length && !files.length)
    return `${tools}${selBar}<div class="dropzone">${
      trash
        ? 'Корзина пуста.'
        : searching
          ? 'Совпадений не найдено.'
          : `<b>Перетащите сюда файлы или папки</b><span>или нажмите «Загрузить файлы». Файлы делятся на куски по границам строк и хранятся на разных компьютерах; задача «Обработать» обрабатывает каждый кусок там, где он лежит.</span>`
    }</div>`;
  const check = (id) => `<input type="checkbox" data-fsel="${esc(id)}" ${sel.has(id) ? 'checked' : ''} aria-label="Выбрать">`;
  const grid = fsState.view === 'grid';
  const folderRow = (d) => {
    const meta = `${count(d.count, 'файл', 'файла', 'файлов')}, ${size(d.size)}`;
    return grid
      ? `<div class="tile folder" data-fcd="${esc(d.path)}" data-fdrop="${esc(d.path)}" draggable="true" data-fdrag="D:${esc(d.path)}">${check('D:' + d.path)}${icon('folder', 28)}<b>${esc(baseName(d.path))}</b><small>${meta}</small></div>`
      : `<tr class="folder" data-fcd="${esc(d.path)}" data-fdrop="${esc(d.path)}" draggable="true" data-fdrag="D:${esc(d.path)}"><td>${check('D:' + d.path)}</td><td><span class="fname">${icon('folder', 18)}<b>${esc(baseName(d.path))}</b>${d.explicit?.Replicas ? `<small class="muted">копий ${d.explicit.Replicas}</small>` : ''}</span></td><td>${size(d.size)}</td><td class="muted">${count(d.count, 'файл', 'файла', 'файлов')}</td><td></td><td><div class="ops"><button class="ghost" data-fmenu="D:${esc(d.path)}" aria-label="Действия с папкой">⋯</button></div></td></tr>`;
  };
  const fileRow = (f) => {
    const [state, title] = copiesText(f);
    const name = searching || trash ? f.Name : baseName(f.Name);
    const tags = `${f.Encrypted ? '' : '<small class="chipTag" title="Файл загружен до включения постоянного шифрования; Main перешифрует его в фоне">шифруется</small>'}${f.Version ? `<small class="muted">версий ${f.Version + 1}</small>` : ''}${role === 'admin' && f.OwnerName ? `<span class="ownerTag">${esc(f.OwnerName)}</span>` : ''}`;
    return grid
      ? `<div class="tile" data-fopen="${f.ID}" draggable="${!trash}" data-fdrag="${f.ID}">${check(f.ID)}${icon(fileIcon(f.Name), 28)}<b title="${esc(f.Name)}">${esc(name)}</b><small>${size(f.Size)}</small></div>`
      : `<tr data-fopen="${f.ID}" draggable="${!trash}" data-fdrag="${f.ID}"><td>${check(f.ID)}</td><td><span class="fname">${icon(fileIcon(f.Name), 18)}<b title="${esc(f.Name)}">${esc(name)}</b>${tags}</span></td><td>${size(f.Size)}</td><td class="muted">${trash ? 'удалён ' + ago(f.Deleted) : ago(f.Created)}</td><td title="${title}">${trash ? '' : state}</td><td><div class="ops">${
          trash ? `<button class="ghost" data-fone="restore" data-id="${f.ID}" title="Восстановить" aria-label="Восстановить">${icon('undo', 16)}</button>` : `<button class="ghost" data-fmenu="${f.ID}" aria-label="Действия с файлом">⋯</button>`
        }</div></td></tr>`;
  };
  const all = folders.length + files.length;
  const items = grid
    ? `<div class="tiles">${folders.map(folderRow).join('')}${files.map(fileRow).join('')}</div>`
    : `<div class="tableWrap"><table class="files fstable"><thead><tr><th><input type="checkbox" data-fselall aria-label="Выбрать всё" ${sel.size && sel.size === all ? 'checked' : ''}></th><th>Имя</th><th>Размер</th><th>${trash ? 'Удалён' : 'Изменён'}</th><th>${trash ? '' : 'Копии'}</th><th></th></tr></thead><tbody>${folders.map(folderRow).join('')}${files.map(fileRow).join('')}</tbody></table></div>`;
  return `${tools}${selBar}${items}`;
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
      : '<p class="quiet">Публичных ссылок нет. Ссылка создаётся в меню файла или папки (⋯ → «Публичная ссылка»); по ней файл можно скачать без входа в панель.</p>'
  }</div>
<div class="block"><div class="head"><h2>Общий доступ к папкам</h2></div>${
    grants.length
      ? `<div class="hostlist">${grants
          .map(
            (g) =>
              `<div class="hostrow"><div class="who"><b><span>${icon('folder', 16)} ${esc(g.Path)}</span></b><small>${esc(g.OwnerName || 'администратор')} → ${esc(g.ToName)}, ${g.Write ? 'чтение и запись' : 'только чтение'}</small></div><div></div><div class="ops"><button class="ghost danger" data-fgrantdel="${g.ID}">Отозвать</button></div></div>`,
          )
          .join('')}</div>`
      : '<p class="quiet">Папки ни с кем не разделены. Доступ выдаётся в меню папки (⋯ → «Дать доступ пользователю»).</p>'
  }</div>${connectBlock()}`;
}

// connectBlock explains S3 and WebDAV access and manages S3 keys.
function connectBlock() {
  const keys = data.Storage?.S3Keys || [];
  return `<div class="block"><div class="head"><h2>S3 и сетевой диск</h2><button class="ghost" data-fs3new>${icon('key', 16)}Создать ключ S3</button></div>
<dl class="facts connect"><dt>S3</dt><dd><code>${esc(location.origin)}</code>, адресация по пути (path-style), регион любой. Бакет — папка верхнего уровня.</dd><dt>WebDAV</dt><dd><code>${esc(location.origin)}/dav/</code>, имя пользователя любое, пароль — ключ панели или ключ S3.</dd></dl>
${
  keys.length
    ? `<div class="hostlist">${keys.map((k) => `<div class="hostrow"><div class="who"><b><code>${esc(k.ID)}</code></b><small>${esc(k.Name || 'без названия')}, создан ${ago(k.Created)}</small></div><div></div><div class="ops"><button class="ghost danger" data-fs3del="${esc(k.ID)}">Удалить</button></div></div>`).join('')}</div>`
    : '<p class="quiet">Ключей S3 нет. Секрет нового ключа показывается один раз.</p>'
}</div>`;
}

function devicesSection() {
  const st = data.Storage || {};
  const devices = st.Devices || [];
  const targets = st.S3Targets || [];
  const sc = st.Scrub || {};
  const rows = devices
    .map((d) => {
      const node = data.Nodes.find((n) => n.Name === d.Name);
      const pct = Math.min(100, (100 * d.StoredMiB) / Math.max(1, d.DiskMiB));
      return `<div class="hostrow"><div class="who"><b><i class="dot ${d.Draining || d.Maintenance ? 'paused' : 'idle'}"></i><span>${esc(d.Name)}</span></b><small>${node ? esc(machineText(node)) : ''}${d.Shared ? ', для пользователей' : ''}</small></div>
<div class="meters"><div class="track thin"><span class="seg" style="left:0;width:${pct}%;--h:200"></span></div><small class="muted">${gib(d.StoredMiB)} из ${gib(d.DiskMiB)}, файлов ${d.Files}${holderState(d.Draining, d.Maintenance, d.MaintenanceUntil, d.StoredMiB)}</small></div>
<div class="ops"><button class="ghost" data-fdevset="${esc(d.Name)}">${icon('settings', 16)}Настроить</button>${holderButton(d.Name, d.Draining, d.Maintenance)}</div></div>`;
    })
    .join('');
  const buckets = targets
    .map((t) => {
      const pct = t.DiskMiB ? Math.min(100, (100 * t.StoredMiB) / t.DiskMiB) : 0;
      const err = t.LastError && t.LastErrorAt > (t.LastOK || 0);
      return `<div class="hostrow"><div class="who"><b><i class="dot ${err ? 'failed' : t.Drain || t.Maintenance ? 'paused' : 'idle'}"></i><span>${esc(t.Name)}</span></b><small>${esc(t.Bucket)}${t.Prefix ? '/' + esc(t.Prefix) : ''}, ${esc(t.Endpoint.replace(/^https?:\/\//, ''))}${t.Shared ? ', для пользователей' : ''}</small></div>
<div class="meters">${t.DiskMiB ? `<div class="track thin"><span class="seg" style="left:0;width:${pct}%;--h:200"></span></div>` : ''}<small class="muted">${gib(t.StoredMiB)}${t.DiskMiB ? ' из ' + gib(t.DiskMiB) : ', без ограничения'}, кусков ${t.Chunks}${holderState(t.Drain, t.Maintenance, t.MaintenanceUntil, t.StoredMiB, true)}</small>${err ? `<small class="badText" title="${esc(t.LastError)}">Ошибка ${ago(t.LastErrorAt)}: ${esc(t.LastError.slice(0, 140))}</small>` : ''}</div>
<div class="ops"><button class="ghost" data-fs3edit="${t.ID}">${icon('settings', 16)}Изменить</button>${holderButton('s3:' + t.Name, t.Drain, t.Maintenance, t.ID)}${t.Drain && !t.StoredMiB ? `<button class="ghost danger" data-fs3remove="${t.ID}">Удалить</button>` : ''}</div></div>`;
    })
    .join('');
  return `<div class="block"><div class="head"><h2>Устройства</h2><button class="ghost" data-fscrub ${sc.Running ? 'disabled' : ''}>${icon('check', 16)}${sc.Running ? 'Идёт проверка' : 'Проверить целостность'}</button></div>
${scrubState(sc)}
${devices.length ? `<div class="hostlist">${rows}</div>` : '<p class="fit wait">Устройства хранения не подключены. Пока их нет, загружаемые данные временно хранит Main.</p>'}
</div>
<div class="block"><div class="head"><h2>Внешние хранилища S3</h2><button class="ghost" data-fs3edit="">${icon('plus', 16)}Подключить</button></div>
${buckets ? `<div class="hostlist">${buckets}</div>` : '<p class="quiet">Бакет S3 (AWS, Yandex Object Storage, MinIO, Cloudflare R2 и др.) хранит копии кусков наравне с устройствами. Куски зашифрованы, провайдер получает только шифр.</p>'}
<p class="legend">Копии одного куска размещаются на разных компьютерах; бакет считается отдельным компьютером и заполняется после устройств.</p></div>`;
}

// holderState describes a device or bucket taken out of service.
function holderState(drain, maint, until, stored, bucket = false) {
  if (maint) return `; <b class="warnText">обслуживание${until ? ' до ' + new Date(until * 1000).toLocaleString('ru-RU', { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' }) : ', без срока'}</b>`;
  if (drain) return `; <b class="warnText">${stored ? `освобождается, осталось ${gib(stored)}` : bucket ? 'освобождено, можно удалить' : 'освобождено, можно отключать'}</b>`;
  return '';
}
// holderButton returns a device or bucket to service, or takes it out.
function holderButton(holder, drain, maint, bucket = '') {
  if (maint) return `<button class="ghost" data-fmaintoff="${esc(holder)}" title="Завершить обслуживание">Вернуть</button>`;
  if (drain) return bucket ? `<button class="ghost" data-fs3drain="${bucket}" data-on="0">Вернуть</button>` : `<button class="ghost" data-fdrain="${esc(holder)}" data-on="0">Вернуть</button>`;
  return `<button class="ghost" data-fout="${esc(holder)}" data-bucket="${bucket}">Вывести…</button>`;
}
// outDialog takes a device or bucket out: for a while, keeping its data,
// or for good, moving the data away.
function outDialog(holder, bucket) {
  const name = holder.replace(/^s3:/, '');
  formModal(
    'Вывести ' + name,
    `<form class="grid">
<label class="choice"><input type="radio" name="outMode" value="maint" checked><span><b>Временно не хранить</b><small>Для технических работ. Данные остаются на месте, новые копии не поступают; пока устройство отключено, его копии не заменяются.</small>
<select id="outHours" aria-label="Срок"><option value="1">на 1 час</option><option value="4" selected>на 4 часа</option><option value="12">на 12 часов</option><option value="24">на сутки</option><option value="72">на 3 суток</option><option value="168">на неделю</option><option value="0">без срока</option></select></span></label>
<label class="choice"><input type="radio" name="outMode" value="drain"><span><b>Освободить полностью</b><small>Перед выводом из работы. Все копии переносятся на другие ${bucket ? 'хранилища и устройства' : 'устройства'}; затем ${bucket ? 'хранилище можно удалить' : 'устройство можно отключить'}.</small></span></label>
<div class="actions"><button class="primary">Вывести</button></div></form>`,
    async () => {
      const mode = $('modal').querySelector('input[name=outMode]:checked').value;
      if (mode === 'maint') {
        await api('storage/maintenance', { Name: holder, Replicas: +$('outHours').value });
        toast('Обслуживание начато');
      } else if (bucket) {
        await api('storage/s3-target-drain', { Name: bucket });
        toast('Хранилище освобождается');
      } else {
        await api('storage/drain', { Name: holder, Replicas: 1 });
        toast('Устройство освобождается');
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
    return `<p class="hint">Последняя проверка ${ago(sc.Finished)}: ${count(sc.Total, 'копия', 'копии', 'копий')}${sc.Full ? ', все' : ''}; ${sc.Found ? `<b class="badText">повреждённых ${sc.Found}, восстанавливаются с исправных копий</b>` : 'повреждений не найдено'}.</p>`;
  return '<p class="hint">Проверка целостности ещё не выполнялась. Часть копий проверяется автоматически каждые 10 минут.</p>';
}

// deviceSettings edits what matters for storage on an agent.
function deviceSettings(name) {
  const n = data.Nodes.find((x) => x.Name === name);
  if (!n) return toast('Устройство не в сети');
  const s = data.Agents?.[name] || {};
  const cap = n.CapacityDiskMiB ? Math.floor(n.CapacityDiskMiB / 1024) : 0;
  formModal(
    'Устройство ' + name,
    `<form class="grid">
<label>Диск для кластера, ГиБ${cap ? `, до ${cap}` : ''}<input id="dsDisk" type="number" min="0" step="1" ${cap ? `max="${cap}"` : 'disabled'} value="${s.DiskMiB ? Math.round(s.DiskMiB / 1024) : ''}" placeholder="${Math.round((n.DiskMiB || 0) / 1024)} — как при запуске"></label>
<label>Физический компьютер<input id="dsMachine" maxlength="64" value="${esc(s.Machine || '')}" placeholder="${esc(machineText(n))}"></label>
<label class="check"><input type="checkbox" id="dsShared" ${n.Shared ? 'checked' : ''}>Хранить данные и выполнять задачи пользователей</label>
<p class="hint">Диск делится между хранилищем и задачами. Агенты одного компьютера с одинаковым названием компьютера не получают копии одного куска.</p>
<div class="actions"><button class="primary">Сохранить</button></div></form>`,
    async () => {
      await act('configure', {
        Name: name,
        Agent: { CPU: s.CPU || 0, MiB: s.MiB || 0, DiskMiB: Math.round((+$('dsDisk').value || 0) * 1024), Code: s.Code || '', Hosting: s.Hosting || '', GPU: s.GPU || '', Labels: s.Labels || [], Machine: $('dsMachine').value.trim() },
      });
      if ($('dsShared').checked !== !!n.Shared) await api('hosting/admin', { Action: 'share', Name: name, Shared: $('dsShared').checked });
      closeLayer($('modal'));
      toast('Настройки отправлены устройству');
    },
  );
}

// s3TargetDialog connects a bucket or edits one.
function s3TargetDialog(id) {
  const t = (data.Storage?.S3Targets || []).find((x) => x.ID === id) || { PathStyle: false };
  formModal(
    id ? 'Хранилище ' + t.Name : 'Подключение хранилища S3',
    `<form class="grid">
<div class="cols"><label>Название<input id="s3tName" required maxlength="64" pattern="[A-Za-z0-9._\\-]+" value="${esc(t.Name || '')}" placeholder="Например: yandex-backup"></label>
<label>Лимит, ГиБ<input id="s3tLimit" type="number" min="0" step="1" value="${t.DiskMiB ? Math.round(t.DiskMiB / 1024) : ''}" placeholder="Без ограничения"></label></div>
<label>Адрес сервиса<input id="s3tEndpoint" type="url" required list="s3tEndpoints" value="${esc(t.Endpoint || '')}" placeholder="https://storage.yandexcloud.net" autocomplete="off"></label>
<datalist id="s3tEndpoints"><option value="https://s3.amazonaws.com">AWS</option><option value="https://storage.yandexcloud.net">Yandex Object Storage</option><option value="https://s3.ru-1.storage.selcloud.ru">Selectel</option><option value="https://ACCOUNT.r2.cloudflarestorage.com">Cloudflare R2</option></datalist>
<div class="cols"><label>Бакет<input id="s3tBucket" required value="${esc(t.Bucket || '')}" autocomplete="off"></label><label>Регион<input id="s3tRegion" value="${esc(t.Region || '')}" placeholder="us-east-1" autocomplete="off"></label></div>
<label>Папка в бакете<input id="s3tPrefix" value="${esc(t.Prefix || '')}" placeholder="Необязательно, например orbita" autocomplete="off"></label>
<div class="cols"><label>Access Key ID<input id="s3tKey" required value="${esc(t.AccessKey || '')}" autocomplete="off" spellcheck="false"></label><label>Secret Access Key<input id="s3tSecret" type="password" ${id ? '' : 'required'} placeholder="${id ? 'Без изменений' : ''}" autocomplete="new-password"></label></div>
<label class="check"><input type="checkbox" id="s3tPath" ${t.PathStyle ? 'checked' : ''}>Адресация по пути (MinIO и большинство локальных серверов)</label>
<label class="check"><input type="checkbox" id="s3tShared" ${t.Shared ? 'checked' : ''}>Хранить данные пользователей</label>
<p class="hint">Перед сохранением Main записывает, читает и удаляет проверочный объект.</p>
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
            Prefix: $('s3tPrefix').value.trim(),
            AccessKey: $('s3tKey').value.trim(),
            Secret: $('s3tSecret').value,
            PathStyle: $('s3tPath').checked,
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
}

/* Upload queue: resumable sessions, two files at a time */
const uploads = [];
let uploadsActive = 0;
const uploadOpts = () => JSON.parse(localStorage.getItem('fs-upload') || '{}');

function queueUploads(items) {
  if (!items.length) return;
  for (const it of items) uploads.push({ ...it, id: Math.random().toString(36).slice(2), state: 'wait', sent: 0, speed: 0 });
  pumpUploads();
  renderUploads();
}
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
    if (!u.session) u.session = (await api('storage/session', { Path: u.path, Size: u.file.size, Replicas: u.copies || 0 })).ID;
    for (let attempt = 0; ; attempt++) {
      const offset = (await api('storage/session-state', { Name: u.session })).Committed;
      try {
        await sendFrom(u, offset);
        u.state = 'done';
        return;
      } catch (e) {
        if (u.state === 'cancel' || attempt >= 6) throw e;
        u.note = 'связь прервалась, продолжаю с места остановки';
        renderUploads();
        await new Promise((r) => setTimeout(r, Math.min(30000, 1000 * 2 ** attempt)));
      }
    }
  } catch (e) {
    if (u.state !== 'cancel') {
      u.state = 'error';
      u.note = e.message;
    }
  }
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
    xhr.onload = () => (xhr.status === 200 ? resolve() : reject(Error(xhr.responseText.trim().slice(0, 300) || 'Ошибка загрузки')));
    xhr.onerror = () => reject(Error('Соединение прервано'));
    xhr.onabort = () => reject(Error('Загрузка отменена'));
    xhr.send(u.file.slice(offset));
  });
}
let uploadTimer = null;
const renderUploadsSoon = () => (uploadTimer ??= setTimeout(() => ((uploadTimer = null), renderUploads()), 300));
function renderUploads() {
  let box = $('uploadBox');
  const visible = uploads.filter((u) => u.state !== 'hidden');
  if (!visible.length) return box?.remove();
  if (!box) {
    box = document.createElement('aside');
    box.id = 'uploadBox';
    box.className = 'uploadbox';
    box.setAttribute('aria-label', 'Загрузки');
    document.body.append(box);
  }
  const done = visible.filter((u) => u.state === 'done').length;
  const total = visible.reduce((s, u) => s + u.file.size, 0),
    sent = visible.reduce((s, u) => s + (u.state === 'done' ? u.file.size : u.sent), 0);
  const busy = visible.some((u) => u.state === 'run' || u.state === 'wait');
  box.innerHTML = `<header><b>${busy ? 'Загрузка' : 'Загружено'}: ${done} из ${visible.length}</b><span class="muted">${size(sent)} из ${size(total)}</span><button class="ghost icon" data-uclear aria-label="Скрыть завершённые">${icon('close', 14)}</button></header>
<span class="progress"><i style="width:${total ? (100 * sent) / total : 100}%"></i></span>
<div class="ulist">${visible
    .slice(-50)
    .map((u) => {
      const pct = u.state === 'done' ? 100 : Math.floor((100 * u.sent) / Math.max(1, u.file.size));
      const left = u.speed && u.state === 'run' ? `, ${size(u.speed)}/с, осталось ${span((u.file.size - u.sent) / u.speed)}` : '';
      const status = { done: 'готово', cancel: 'отменено', wait: 'в очереди', error: `<span class="badText">${esc(u.note || '')}</span>` }[u.state] ?? `${pct}%${left}${u.note ? '; ' + esc(u.note) : ''}`;
      const op =
        u.state === 'run' || u.state === 'wait'
          ? `<button class="ghost icon" data-ucancel="${u.id}" aria-label="Отменить">${icon('close', 12)}</button>`
          : u.state === 'error'
            ? `<button class="ghost" data-uretry="${u.id}">Повторить</button>`
            : '';
      return `<div class="uitem ${u.state}"><span title="${esc(u.path)}">${esc(u.path)}</span><small>${status}</small>${op}</div>`;
    })
    .join('')}</div>
`;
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
<label>Папка<input id="upFolder" list="upFolders" value="${esc(folder)}" placeholder="Корень хранилища" autocomplete="off"></label><datalist id="upFolders">${knownFolders()
      .map((p) => `<option value="${esc(p)}">`)
      .join('')}</datalist>
<details class="more"${o.copies || o.chunk ? ' open' : ''}><summary>Дополнительные параметры</summary><div class="grid">
<div class="cols"><label>Число копий<input id="upCopies" type="number" min="1" max="${data.Storage?.MaxCopies || 10}" value="${o.copies || ''}" placeholder="Как у папки"></label>
<label>Размер части, МиБ<input id="upChunk" type="number" min="1" max="4096" value="${o.chunk || ''}" placeholder="Автоматически"></label></div>
<p class="hint">Копии размещаются на разных компьютерах. Распределённая задача обрабатывает каждую часть отдельным запуском.</p>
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
function knownFolders() {
  const all = new Set();
  for (const f of sectionFiles())
    for (let p = parentPath(f.Name); p; p = parentPath(p)) all.add(p);
  for (const d of data.Storage?.Folders || []) if (!d.Shared) all.add(d.Path);
  return [...all].sort();
}
function folderPicker(action, ids, folders) {
  const copy = action === 'copy';
  modal(
    copy ? 'Копировать' : 'Переместить',
    `<form id="pickForm" class="grid"><label>Папка назначения<input id="pickTo" list="pickList" value="${esc(fsState.cwd)}" placeholder="Корень хранилища" autocomplete="off"></label><datalist id="pickList">${knownFolders()
      .map((p) => `<option value="${esc(p)}">`)
      .join('')}</datalist><p class="hint">Можно указать новую папку, она будет создана. Данные на устройствах не переносятся: меняется только путь${copy ? '; копия использует те же куски и не занимает места на дисках' : ''}.</p><div class="actions"><button class="primary">${copy ? 'Копировать' : 'Переместить'}</button></div></form>`,
  );
  $('pickForm').onsubmit = async (e) => {
    e.preventDefault();
    try {
      await fsApi({ Action: action, IDs: ids, Folders: folders, To: $('pickTo').value.trim() });
      closeLayer($('modal'));
      fsState.selected.clear();
      toast(copy ? 'Скопировано' : 'Перемещено');
    } catch (err) {
      fail(err);
    }
  };
}

function menuFor(target, at) {
  const folder = target.startsWith('D:');
  const id = folder ? target.slice(2) : target;
  const f = folder ? null : data.Storage.Files.find((x) => x.ID === id);
  const items = folder
    ? [
        ['open', 'Открыть'],
        ['rename', 'Переименовать'],
        ['move', 'Переместить'],
        ['copy', 'Копировать'],
        ['zip', 'Скачать архивом'],
        ['settings', 'Число копий для папки'],
        ['share', 'Публичная ссылка'],
        ...(fsState.section === 'mine' ? [['grant', 'Дать доступ пользователю']] : []),
        ['process', 'Обработать все файлы'],
        ['delete', 'Удалить'],
      ]
    : [
        ['open', 'Подробнее'],
        ['download', 'Скачать'],
        ['rename', 'Переименовать'],
        ['move', 'Переместить'],
        ['copy', 'Копировать'],
        ['share', 'Публичная ссылка'],
        ['process', 'Обработать'],
        ['delete', 'Удалить'],
      ];
  document.querySelector('.fsmenu')?.remove();
  const m = document.createElement('div');
  m.className = 'fsmenu';
  m.setAttribute('role', 'menu');
  m.innerHTML = items.map(([k, t]) => `<button role="menuitem" data-fact="${k}" class="${k === 'delete' ? 'danger' : ''}">${t}</button>`).join('');
  document.body.append(m);
  const r = at.getBoundingClientRect();
  m.style.top = Math.max(8, Math.min(innerHeight - m.offsetHeight - 8, r.bottom + 4)) + 'px';
  m.style.left = Math.max(8, r.right - m.offsetWidth) + 'px';
  m.querySelector('button').focus();
  m.onclick = async (e) => {
    const b = e.target.closest('[data-fact]');
    if (!b) return;
    m.remove();
    try {
      await fileAction(b.dataset.fact, folder, id, f);
    } catch (err) {
      fail(err);
    }
  };
  m.onkeydown = (e) => {
    if (e.key === 'Escape') m.remove(), at.focus();
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      const bs = [...m.querySelectorAll('button')];
      bs[(bs.indexOf(document.activeElement) + (e.key === 'ArrowDown' ? 1 : bs.length - 1)) % bs.length].focus();
    }
  };
  setTimeout(() => document.addEventListener('click', () => m.remove(), { once: true }), 0);
}

function formModal(title, html, submit) {
  modal(title, html);
  const form = $('modal').querySelector('form');
  form.querySelector('input')?.focus();
  form.onsubmit = async (e) => {
    e.preventDefault();
    try {
      await submit();
    } catch (err) {
      fail(err);
    }
  };
}

async function fileAction(act, folder, id, f) {
  const ids = folder ? [] : [id],
    folders = folder ? [id] : [];
  if (act === 'open') return folder ? cd(id) : openFile(id);
  if (act === 'download') return download({ IDs: [id] });
  if (act === 'zip') return download({ Folder: id });
  if (act === 'move' || act === 'copy') return folderPicker(act, ids, folders);
  if (act === 'process') return createJob('', folder ? 'folder:' + id : id);
  if (act === 'delete') {
    await fsApi({ Action: 'delete', IDs: ids, Folders: folders });
    return toast(`Перемещено в корзину; хранится ${data.Storage?.TrashDays || 7} дней`);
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
      `<form class="grid"><label>Копий на разных компьютерах<input id="fsetCopies" type="number" min="0" max="${data.Storage?.MaxCopies || 10}" value="${cur}" placeholder="Как у родительской папки"></label><p class="hint">Применяется к файлам папки и вложенных папок, в том числе к уже загруженным: Main создаст недостающие копии или удалит лишние.</p><div class="actions"><button class="primary">Сохранить</button></div></form>`,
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
      `<form class="grid"><div class="cols"><label>Срок действия, дней<input id="shDays" type="number" min="0" max="365" value="7"></label><label>Пароль<input id="shPass" type="text" placeholder="Без пароля" autocomplete="off"></label></div><p class="hint">По ссылке ${folder ? 'папку можно просмотреть и скачать целиком или по файлам' : 'файл можно скачать'} без входа в панель. Срок 0 означает бессрочную ссылку.</p><div class="actions"><button class="primary">Создать ссылку</button></div></form>`,
      async () => {
        const r = await api('storage/share-create', { IDs: ids, Folder: folder ? id : '', Replicas: +$('shDays').value || 0, Name: $('shPass').value });
        modal('Ссылка создана', `<p class="hint">Сохраните ссылку: она показывается один раз.</p><pre id="shLink" class="secret">${esc(location.origin + r.URL)}</pre><div class="actions"><button class="primary" data-copy="shLink">${icon('copy', 16)}Скопировать</button></div>`);
      },
    );
  if (act === 'grant') {
    const users = (data.Hosting?.Tenants || []).map((t) => t.Name);
    return formModal(
      'Доступ к папке ' + baseName(id),
      `<form class="grid"><label>Пользователь<input id="grTo" list="grList" required placeholder="Имя пользователя" autocomplete="off"></label><datalist id="grList">${users.map((u) => `<option value="${esc(u)}">`).join('')}</datalist><label class="check"><input type="checkbox" id="grWrite">Разрешить запись: загрузку, перемещение и удаление</label><p class="hint">Пользователь увидит папку в разделе «Доступные мне» и сможет обрабатывать её файлы в задачах. Место учитывается у владельца папки.</p><div class="actions"><button class="primary">Дать доступ</button></div></form>`,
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
  const html = `<div class="sheetHead"><span>${esc(f.Name)}</span><span>${size(f.Size)}</span><span>${count(f.Chunks, 'кусок', 'куска', 'кусков')}</span><span title="${hint}">копий ${state}</span>${f.Encrypted ? '' : '<span class="chipTag" title="Файл загружен до включения постоянного шифрования; Main перешифрует его в фоне">шифруется</span>'}</div>
<div id="fpView" class="fpview">${preview}</div>
${d.Writable ? `<form id="fileForm" class="cols addline"><label>Число копий<input id="ffCopies" type="number" min="1" max="${d.MaxCopies}" value="${f.Replicas}"></label><button class="primary">Сохранить</button></form>` : ''}
${
  d.Versions?.length
    ? `<h3>Предыдущие версии</h3><div class="byWorker">${d.Versions.map((v) => `<div><b>${stamp(v.Created)}</b><span>${size(v.Size)} ${d.Writable ? `<button class="link" data-fver="${v.ID}">Восстановить</button>` : ''} <button class="link" data-fget="${v.ID}">Скачать</button></span></div>`).join('')}</div>`
    : ''
}
<h3>Распределение по устройствам</h3><div class="byWorker">${(d.Devices || []).map((x) => `<div><b>${esc(x.Device)}</b><span>${count(x.Chunks, 'кусок', 'куска', 'кусков')}${x.Online ? '' : ', не в сети'}</span></div>`).join('') || '<p class="muted">Куски временно хранит Main.</p>'}</div>
<details class="more"${prev?.chunksOpen ? ' open' : ''}><summary>Куски (${chunks.length})</summary><div class="tableWrap"><table class="files chunks"><tbody>${shown.map((c) => `<tr><td>${c.Index + 1}</td><td>${size(c.Size)}</td><td>${(c.Devices || []).map(copy).join('') || '<span class="badText">нет копий на устройствах</span>'}</td></tr>`).join('')}</tbody></table></div>${chunks.length > shown.length ? `<button class="link" data-fallchunks>Показать все ${chunks.length}</button>` : ''}</details>
<div class="actions">${d.Writable ? `<button class="ghost danger" data-fone="delete" data-id="${f.ID}">${icon('trash', 16)}Удалить</button><button class="ghost" data-fsharefile="${f.ID}">${icon('share', 16)}Ссылка</button>` : ''}<button class="ghost" data-fget="${f.ID}">${icon('download', 16)}Скачать</button><button class="primary" data-fjob="${f.ID}">${icon('tasks', 16)}Обработать</button></div>`;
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

// renderPreview shows text, CSV as a table and JSON formatted, with a
// button for the next part.
function renderPreview(f, p) {
  if (!p || p.Error) return `<p class="badText">${esc(p?.Error || 'Предпросмотр недоступен')}</p>`;
  if (p.Binary) return '<p class="muted">Двоичные данные: предпросмотр недоступен, файл можно скачать.</p>';
  const next = p.Offset + new TextEncoder().encode(p.Text).length;
  const more = next < f.Size ? `<button class="link more-text" data-fmore="${next}">Показать дальше, осталось ${size(f.Size - next)}</button>` : '';
  if (/\.(csv|tsv)$/i.test(f.Name)) {
    const sep = /\.tsv$/i.test(f.Name) ? '\t' : ',';
    const rows = p.Text.split(/\r?\n/).filter(Boolean).slice(0, 300).map((l) => l.split(sep));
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
        `<form class="grid"><label>Копий на разных компьютерах<input id="bulkCopies" type="number" min="1" max="${data.Storage?.MaxCopies || 10}" value="2" required></label><p class="hint">Для выбранных папок значение станет настройкой папки и применится к вложенным файлам.</p><div class="actions"><button class="primary">Применить</button></div></form>`,
        async () => {
          const n = +$('bulkCopies').value;
          for (const id of ids) await api('storage/update', { IDs: [id], Replicas: n });
          for (const p of folders) await fsApi({ Action: 'folder-settings', Path: p, Replicas: n });
          closeLayer($('modal'));
          toast('Число копий изменено');
        },
      );
    if (act === 'purge' && !(await ask('Удалить навсегда?', 'Файлы и их куски будут удалены со всех устройств без возможности восстановления.', 'Удалить навсегда'))) return;
    await fsApi({ Action: act, IDs: ids, Folders: folders });
    fsState.selected.clear();
    toast({ delete: 'Перемещено в корзину', restore: 'Восстановлено', purge: 'Удалено навсегда' }[act]);
  },
  async fone(d) {
    await fsApi({ Action: d.fone, IDs: [d.id] });
    if (d.fone === 'delete' && sheetState?.id === d.id) closeLayer($('sheet'));
    toast(d.fone === 'restore' ? 'Восстановлено' : 'Перемещено в корзину');
  },
  async fempty() {
    if (!(await ask('Очистить корзину?', 'Файлы будут удалены навсегда со всех устройств.', 'Очистить'))) return;
    await fsApi({ Action: 'empty-trash' });
    toast('Корзина очищена');
  },
  fmkdir: () =>
    formModal('Новая папка', `<form class="grid"><label>Имя папки<input id="mkName" required maxlength="200" placeholder="Например: logs/2026"></label><p class="hint">Вложенные папки можно указать через «/».</p><div class="actions"><button class="primary">Создать</button></div></form>`, async () => {
      await fsApi({ Action: 'mkdir', Path: joinPath(fsState.cwd, $('mkName').value.trim()) });
      closeLayer($('modal'));
    }),
  fupload: () => pickFiles(false),
  fuploaddir: () => pickFiles(true),
  fimport: () =>
    formModal(
      'Загрузка по ссылке',
      `<form class="grid"><label>Адрес файла<input id="impURL" type="url" required placeholder="https://example.com/data/access.log"></label><label>Имя в хранилище<input id="impName" placeholder="Как в адресе, в текущей папке"></label><p class="hint">Файл скачивает устройство хранения, а не браузер и не Main: данные сразу ложатся на устройство кусками по границам строк, затем копируются на другие компьютеры. Ход загрузки виден на вкладке «Задачи».</p><div class="actions"><button class="primary">Загрузить</button></div></form>`,
      async () => {
        const name = $('impName').value.trim();
        await api('storage/import', { Name: $('impURL').value.trim(), Path: name ? joinPath(fsState.cwd, name) : '', To: fsState.cwd, Replicas: +uploadOpts().copies || 0 });
        closeLayer($('modal'));
        toast('Загрузка поставлена в очередь задач');
      },
    ),
  fsharedel: async (d) => (await api('storage/share-delete', { Name: d.fsharedel }), toast('Ссылка отключена')),
  fgrantdel: async (d) => (await api('storage/grant-delete', { Name: d.fgrantdel }), toast('Доступ отозван')),
  fs3new: () =>
    formModal('Ключ S3', `<form class="grid"><label>Название<input id="s3Name" maxlength="64" placeholder="Например: резервные копии"></label><div class="actions"><button class="primary">Создать</button></div></form>`, async () => {
      const k = await api('storage/s3-key-create', { Name: $('s3Name').value.trim() });
      const cfg = `[orbita]\ntype = s3\nprovider = Other\naccess_key_id = ${k.ID}\nsecret_access_key = ${k.Secret}\nendpoint = ${location.origin}\nforce_path_style = true`;
      modal(
        'Ключ создан',
        `<p class="hint">Сохраните секрет: он показывается один раз.</p><div class="byWorker"><div><b>Access Key ID</b><span><code>${esc(k.ID)}</code></span></div><div><b>Secret Access Key</b><span><code>${esc(k.Secret)}</code></span></div></div>
<h3>rclone</h3><pre id="s3Rclone" class="secret">${esc(cfg)}</pre><div class="actions"><button data-copy="s3Rclone">${icon('copy', 16)}Скопировать</button></div>
<h3>aws</h3><pre id="s3Aws" class="secret">${esc(`AWS_ACCESS_KEY_ID=${k.ID} AWS_SECRET_ACCESS_KEY=${k.Secret} aws --endpoint-url ${location.origin} s3 ls`)}</pre><div class="actions"><button data-copy="s3Aws">${icon('copy', 16)}Скопировать</button></div>`,
      );
    }),
  async fs3del(d) {
    if (!(await ask('Удалить ключ S3?', 'Программы, использующие этот ключ, потеряют доступ к хранилищу.', 'Удалить'))) return;
    await api('storage/s3-key-delete', { Name: d.fs3del });
    toast('Ключ удалён');
  },
  fscrub: async () => (await api('storage/scrub', {}), toast('Проверка целостности запущена, ход виден в этом разделе')),
  fdevset: (d) => deviceSettings(d.fdevset),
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
    if (!(await ask('Удалить хранилище?', 'Бакет и его содержимое у провайдера не изменятся; Orbita перестанет его использовать.', 'Удалить'))) return;
    await api('storage/s3-target-delete', { Name: d.fs3remove });
    toast('Хранилище удалено');
  },
  async fdrain(d) {
    if (d.on === '1' && !(await ask('Освободить ' + d.fdrain + '?', 'Все куски будут перенесены на другие компьютеры, новые данные на устройство не поступят. Когда перенос закончится, устройство можно отключить.', 'Освободить'))) return;
    await api('storage/drain', { Name: d.fdrain, Replicas: +d.on });
    toast(d.on === '1' ? 'Устройство освобождается' : 'Освобождение отменено');
  },
  fjob: (d) => createJob('', d.fjob),
  fget: (d) => download({ IDs: [d.fget] }),
  fsharefile: (d) => fileAction('share', false, d.fsharefile),
  async fver(d) {
    await fsApi({ Action: 'version-restore', IDs: [d.fver] });
    closeLayer($('sheet'));
    toast('Версия восстановлена');
  },
  fallchunks() {
    sheetState.allChunks = true;
    sheetState.chunksOpen = true;
    openFile(sheetState.id, true);
  },
  async fmore(d, e, b) {
    const f = data.Storage.Files.find((x) => x.ID === sheetState.id);
    const p = await api('storage/preview', { IDs: [sheetState.id], Offset: +d.fmore });
    b.remove();
    $('fpView').insertAdjacentHTML('beforeend', renderPreview(f, p));
    sheetState.previewHTML = $('fpView').innerHTML;
  },
  ucancel(d) {
    const u = uploads.find((x) => x.id === d.ucancel);
    u.state = 'cancel';
    u.xhr?.abort();
    if (u.session) api('storage/session-cancel', { Name: u.session }).catch(() => {});
    renderUploads();
  },
  uretry(d) {
    uploads.find((x) => x.id === d.uretry).state = 'wait';
    pumpUploads();
    renderUploads();
  },
  uclear() {
    for (const u of uploads) if (u.state === 'done' || u.state === 'cancel' || u.state === 'error') u.state = 'hidden';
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
const canUpload = () => fsState.section === 'mine' || fsState.section === 'shared';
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
    ? `<b>Отпустите, чтобы загрузить</b><span>в папку «${esc(folder || (fsState.section === 'shared' ? 'Доступные мне' : 'Мои файлы'))}»</span>`
    : '<b>Загрузка доступна в разделе «Мои файлы»</b>';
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
      if (fsState.section === 'trash' || (!ids.length && !folders.length) || ids.every((id) => parentPath(data.Storage.Files.find((f) => f.ID === id)?.Name || '') === target) && !folders.length) return;
      await fsApi({ Action: 'move', IDs: ids, Folders: folders, To: target });
      fsState.selected.clear();
      return toast('Перемещено в «' + (target || 'Мои файлы') + '»');
    }
    if (!canUpload()) return toast('Чтобы загрузить файлы, откройте «Мои файлы»');
    const items = await collectEntries([...e.dataTransfer.items]);
    uploadDialog(items.map((it) => ({ file: it.file, rel: it.path })), target);
  } catch (err) {
    fail(err);
  }
});
document.addEventListener('keydown', (e) => {
  if (view !== 'storage' || e.target.closest('input,textarea,select,[role=menu]') || $('sheet').open || $('modal').open) return;
  if (e.key === 'Delete' && fsState.selected.size) document.querySelector('[data-fbulk=delete],[data-fbulk=purge]')?.click();
  if (e.key === 'Backspace' && fsState.cwd) cd(parentPath(fsState.cwd));
  if ((e.ctrlKey || e.metaKey) && e.key === 'a' && fsState.section !== 'links' && fsState.section !== 'devices') {
    e.preventDefault();
    document.querySelectorAll('[data-fsel]').forEach((x) => fsState.selected.add(x.dataset.fsel));
    renderStorage();
  }
});
addEventListener('beforeunload', (e) => {
  if (uploads.some((u) => u.state === 'run' || u.state === 'wait')) e.preventDefault();
});
