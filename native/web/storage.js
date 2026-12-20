/* Distributed storage: files split into chunks kept on devices. Main keeps
   only the list of chunks and where they lie. */

function storageLede() {
  const st = data.Storage || {};
  const files = st.Files || [];
  const total = files.reduce((s, f) => s + f.Size, 0);
  const devices = st.Devices || [];
  if (!files.length)
    return 'Файлы делятся на куски по границам строк и хранятся на устройствах в нескольких копиях; Main хранит только сведения о расположении кусков. Распределённая задача по файлу обрабатывает каждый кусок там, где он хранится.';
  return `${count(files.length, 'файл', 'файла', 'файлов')}, ${gib(total / 1048576)}${role === 'admin' ? `, устройств хранения ${devices.length}` : ''}.${st.OnMainMiB ? ` <b class="warnText">На Main временно находится ${gib(st.OnMainMiB)}: данные будут перенесены на устройства, как только появится место.</b>` : ''}`;
}

function copiesText(f) {
  if (f.Available < 1) return [`<span class="badText">доступно ${Math.floor(f.Available * 100)}%</span>`, 'Часть кусков недоступна: устройства с их копиями не в сети.'];
  if (f.OnMain) return [`<span class="warnText">ожидает переноса</span>`, 'Часть кусков временно хранит Main.'];
  const computers = new Set((data.Storage?.Devices || []).map((d) => d.Machine)).size;
  if (f.Copies < f.Replicas && computers && computers <= f.Copies)
    return [`<span class="warnText">${f.Copies} из ${f.Replicas} копий</span>`, `Компьютеров для хранения: ${computers}. Копии одного куска размещаются только на разных компьютерах; недостающие копии появятся при подключении других компьютеров.`];
  if (f.Copies < f.Replicas) return [`<span class="warnText">${f.Copies} из ${f.Replicas} копий</span>`, 'Недостающие копии создаются автоматически на других компьютерах, если на них есть место.'];
  return [`<span class="okText">${count(f.Copies, 'копия', 'копии', 'копий')}</span>`, 'Все куски доступны в заданном числе копий.'];
}

let storageQuery = '',
  storageSort = 'new';
function renderStorage() {
  const st = data.Storage || {};
  const all = st.Files || [];
  const devices = st.Devices || [];
  const q = storageQuery.trim().toLowerCase();
  const files = all
    .filter((f) => !q || f.Name.toLowerCase().includes(q) || (f.OwnerName || '').toLowerCase().includes(q))
    .sort((a, b) => (storageSort === 'size' ? b.Size - a.Size : storageSort === 'name' ? a.Name.localeCompare(b.Name, 'ru') : b.Created - a.Created));
  const tools = all.length
    ? `<div class="toolbar"><label class="field search"><span>${icon('search', 16)}</span><input type="search" id="fQuery" data-focus="fquery" placeholder="Поиск по имени${role === 'admin' ? ' или владельцу' : ''}" value="${esc(storageQuery)}" aria-label="Поиск файлов"></label><select id="fSort" aria-label="Сортировка"><option value="new" ${storageSort === 'new' ? 'selected' : ''}>Сначала новые</option><option value="size" ${storageSort === 'size' ? 'selected' : ''}>Сначала большие</option><option value="name" ${storageSort === 'name' ? 'selected' : ''}>По имени</option></select></div>`
    : '';
  const list = all.length
    ? files.length
      ? `<div class="tableWrap"><table class="files"><thead><tr><th>Файл</th><th>Размер</th><th>Куски</th><th>Копии</th><th></th></tr></thead><tbody>${files
          .map((f) => {
            const [state, hint] = copiesText(f);
            return `<tr data-fopen="${f.ID}" tabindex="0" data-focus="file-${f.ID}"><td><b>${esc(f.Name)}</b><small class="muted">${f.OwnerName && role === 'admin' ? `<span class="ownerTag">${esc(f.OwnerName)}</span> ` : ''}${ago(f.Created)}</small></td><td>${gib(f.Size / 1048576)}</td><td>${f.Chunks}</td><td title="${hint}">${state}</td>
<td><div class="ops"><button data-fjob="${f.ID}">${icon('tasks', 16)}Обработать</button><button class="ghost" data-fget="${f.ID}" title="Скачать">${icon('download', 16)}</button><button class="ghost danger" data-fdel="${f.ID}" aria-label="Удалить ${esc(f.Name)}">${icon('trash', 16)}</button></div></td></tr>`;
          })
          .join('')}</tbody></table></div>`
      : '<p class="quiet">Совпадений не найдено.</p>'
    : `<div class="start"><h2>Хранилище пусто</h2><ol>
<li><span class="n">1</span><div><b>Загрузите файл</b><span>Например, журнал запросов объёмом в сотни гигабайт. Файл делится на куски по границам строк, куски сохраняются на разных компьютерах в двух копиях.</span></div><button class="primary" data-fupload>Загрузить файл</button></li>
<li><span class="n">2</span><div><b>Запустите задачу по файлу</b><span>Например, «Поиск» подсчитает строки, содержащие /me: каждый кусок обрабатывается на устройстве, где он хранится, а результаты суммируются.</span></div></li></ol></div>`;
  const devs =
    role === 'admin'
      ? `<div class="block"><div class="head"><h2>Устройства хранения</h2></div>${
          devices.length
            ? `<div class="hostlist">${devices
                .map((d) => {
                  const node = data.Nodes.find((n) => n.Name === d.Name);
                  return `<div class="hostrow"><div class="who"><b><i class="dot idle"></i><span>${esc(d.Name)}</span></b><small>${node ? esc(machineText(node)) : ''}${d.Shared ? ', открыто для пользователей' : ''}</small></div>
<div class="meters"><div class="track thin"><span class="seg" style="left:0;width:${Math.min(100, (100 * d.StoredMiB) / Math.max(1, d.DiskMiB))}%;--h:200"></span></div><small class="muted">хранится ${gib(d.StoredMiB)} из ${gib(d.DiskMiB)}, файлов ${d.Files}</small></div></div>`;
                })
                .join('')}</div>`
            : '<p class="fit wait">Устройства хранения не подключены. Пока их нет, загружаемые данные временно хранит Main. Хранение включено на агентах по умолчанию (флаг -storage).</p>'
        }<p class="legend">Копии одного куска всегда находятся на разных физических компьютерах; агенты одного компьютера определяются по идентификатору оборудования или по названию в настройках устройства. При отключении компьютера недостающие копии создаются на других; данные пользователей хранятся только на устройствах с отметкой «Для пользователей».</p></div>`
      : '';
  put(
    $('storageBody'),
    `<div class="block"><div class="head"><h2>Файлы</h2><button class="primary" data-fupload>${icon('upload', 16)}Загрузить файл</button></div>${tools}${list}</div>${devs}`,
  );
  const fq = $('fQuery');
  if (fq && document.activeElement === fq) fq.setSelectionRange(fq.value.length, fq.value.length);
  if (fq) {
    fq.oninput = () => {
      storageQuery = fq.value;
      renderStorage();
    };
    $('fSort').onchange = () => {
      storageSort = $('fSort').value;
      renderStorage();
    };
  }
}

// openFile shows a file: settings, the beginning of its text, devices and
// chunks with their copies.
async function openFile(id, keep = false) {
  const [d, p] = await Promise.all([api('storage/file', { ID: id }), keep ? Promise.resolve(sheetState?.preview) : api('storage/preview', { ID: id }).catch((e) => ({ Error: e.message }))]);
  if (keep && sheetState?.id !== id) return;
  const f = d.File;
  const [state, hint] = copiesText(f);
  const chunks = d.Chunks || [];
  const copy = (c) => `<span class="copy${c.Online ? '' : ' off'}" title="${esc(c.Machine)}${c.Online ? '' : ', не в сети'}">${esc(c.Device)}</span>`;
  const shown = sheetState?.allChunks ? chunks : chunks.slice(0, 40);
  const html = `<div class="sheetHead"><span>${gib(f.Size / 1048576)}</span><span>${count(f.Chunks, 'кусок', 'куска', 'кусков')}</span><span title="${hint}">${state}</span>${f.OwnerName && role === 'admin' ? `<span class="ownerTag">${esc(f.OwnerName)}</span>` : ''}</div>
<form id="fileForm" class="grid"><div class="cols"><label>Имя<input id="ffName" value="${esc(f.Name)}" maxlength="200" required></label><label>Копий на разных компьютерах<input id="ffCopies" type="number" min="1" max="${d.MaxCopies}" value="${f.Replicas}"></label></div>
<p class="hint">При изменении числа копий Main создаёт недостающие копии на других компьютерах или удаляет лишние в течение минуты. Если компьютеров меньше, чем копий, создаётся столько копий, сколько компьютеров.</p>
<div class="actions"><button class="primary">Сохранить</button></div></form>
<h3>Начало файла</h3>${p?.Error ? `<p class="badText">${esc(p.Error)}</p>` : p?.Binary ? '<p class="muted">Двоичные данные; предпросмотр недоступен.</p>' : `<pre class="log preview">${esc(p?.Text || '')}</pre><p class="hint">Показаны первые ${p?.Text?.length >= 65536 ? '64 КиБ' : 'данные'} файла.</p>`}
<h3>Распределение по устройствам</h3><div class="byWorker">${(d.Devices || []).map((x) => `<div><b>${esc(x.Device)}</b><span>${count(x.Chunks, 'кусок', 'куска', 'кусков')}${x.Online ? '' : ', не в сети'}</span></div>`).join('') || '<p class="muted">Куски временно хранит Main.</p>'}</div>
<h3>Куски</h3><div class="tableWrap"><table class="files chunks"><thead><tr><th>№</th><th>Размер</th><th>Копии</th></tr></thead><tbody>${shown.map((c) => `<tr><td>${c.Index}</td><td>${gib(c.Size / 1048576)}</td><td>${(c.Devices || []).map(copy).join('') || '<span class="badText">нет копий</span>'}</td></tr>`).join('')}</tbody></table></div>${chunks.length > shown.length ? `<button class="link" data-fallchunks>Показать все ${chunks.length}</button>` : ''}
<div class="actions"><button class="ghost danger" data-fdel="${f.ID}">${icon('trash', 16)}Удалить</button><button class="ghost" data-fget="${f.ID}">${icon('download', 16)}Скачать</button><button class="primary" data-fjob="${f.ID}">${icon('tasks', 16)}Обработать</button></div>`;
  const scroll = $('sheet').scrollTop;
  const all = sheetState?.allChunks;
  if (keep) put($('sheetBody'), html);
  else sheet(f.Name, html, { type: 'file', id });
  Object.assign(sheetState, { preview: p, allChunks: all, refreshed: Date.now() });
  sheetState.refresh = () => {
    if (Date.now() - sheetState.refreshed > 5000 && !$('fileForm')?.contains(document.activeElement)) openFile(id, true).catch(() => {});
  };
  if (keep) $('sheet').scrollTop = scroll;
  $('fileForm').onsubmit = async (e) => {
    e.preventDefault();
    try {
      await api('storage/update', { ID: id, Name: $('ffName').value.trim(), Replicas: +$('ffCopies').value });
      toast('Настройки файла сохранены');
      openFile(id, true);
    } catch (err) {
      fail(err);
    }
  };
}

function uploadFile() {
  modal(
    'Загрузка в хранилище',
    `<form id="upForm" class="grid">
<label>Файл<input id="upFile" type="file" required></label>
<label>Имя в хранилище<input id="upName" maxlength="200" placeholder="По имени файла"></label>
<div class="cols"><label>Копий на разных компьютерах<input id="upCopies" type="number" min="1" max="10" value="2"></label><label>Размер куска, МиБ<input id="upChunk" type="number" min="1" max="4096" placeholder="Автоматически"></label></div>
<p class="hint">Файл делится на куски по границам строк; по умолчанию кусок занимает не менее 64 МиБ, а файл — не более 500 кусков. Каждая копия куска хранится на отдельном физическом компьютере; если компьютеров меньше, чем копий, создаётся столько копий, сколько компьютеров. Данные передаются через Main на устройства хранения без сохранения на диске Main.</p>
<div id="upProgress" hidden><span class="progress"><i style="width:0%"></i></span><p class="hint" id="upText"></p></div>
<div class="actions"><button class="primary">Загрузить</button></div></form>`,
  );
  $('upFile').onchange = () => ($('upName').placeholder = $('upFile').files[0]?.name || 'По имени файла');
  $('upForm').onsubmit = (e) => {
    e.preventDefault();
    const file = $('upFile').files[0];
    if (!file) return;
    const name = $('upName').value.trim() || file.name;
    const params = new URLSearchParams({ name, replicas: $('upCopies').value });
    if (+$('upChunk').value) params.set('chunk', $('upChunk').value);
    const xhr = new XMLHttpRequest();
    xhr.open('POST', '/storage/upload?' + params);
    xhr.setRequestHeader('Authorization', 'Bearer ' + key);
    const started = Date.now();
    $('upProgress').hidden = false;
    $('upForm').querySelector('button.primary').disabled = true;
    xhr.upload.onprogress = (ev) => {
      const pct = ev.lengthComputable ? (100 * ev.loaded) / ev.total : 0;
      const speed = ev.loaded / Math.max(1, (Date.now() - started) / 1000);
      $('upProgress').querySelector('i').style.width = pct + '%';
      $('upText').textContent = `${gib(ev.loaded / 1048576)} из ${gib(ev.total / 1048576)}, ${gib(speed / 1048576)}/с${speed && ev.total > ev.loaded ? `, осталось ${span((ev.total - ev.loaded) / speed)}` : ''}`;
    };
    xhr.onload = () => {
      if (xhr.status === 200) {
        closeLayer($('modal'));
        toast('Файл сохранён в хранилище');
      } else fail(Error(xhr.responseText.slice(0, 300) || 'Ошибка загрузки'));
      $('upForm') && ($('upForm').querySelector('button.primary').disabled = false);
    };
    xhr.onerror = () => fail(Error('Соединение с Main прервано во время загрузки'));
    xhr.send(file);
  };
}

document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-fupload],[data-fjob],[data-fget],[data-fdel],[data-fopen],[data-fallchunks]');
  if (!b) return;
  if (b.dataset.fopen && e.target.closest('button,a,input,select')) return; // buttons inside a row
  const d = b.dataset;
  try {
    if (d.fopen) return openFile(d.fopen);
    if (d.fallchunks !== undefined) {
      sheetState.allChunks = true;
      return openFile(sheetState.id, true);
    }
    if (d.fupload !== undefined) return uploadFile();
    if (d.fjob) return createJob('', d.fjob);
    if (d.fget) {
      const r = await api('storage/link', { ID: d.fget });
      location.href = r.URL;
      return;
    }
    if (d.fdel) {
      const f = data.Storage?.Files?.find((x) => x.ID === d.fdel);
      if (!(await ask('Удалить файл ' + (f?.Name || '') + '?', 'Куски файла будут удалены со всех устройств.', 'Удалить'))) return;
      await api('storage/delete', { ID: d.fdel });
      if (sheetState?.type === 'file' && sheetState.id === d.fdel) closeLayer($('sheet'));
      toast('Файл удалён; его куски удаляются с устройств');
    }
  } catch (err) {
    fail(err);
  }
});

document.addEventListener('keydown', (e) => {
  if (e.key === 'Enter' && e.target.matches('tr[data-fopen]')) openFile(e.target.dataset.fopen);
});
