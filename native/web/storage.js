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
  if (f.Copies < f.Replicas) return [`<span class="warnText">${f.Copies} из ${f.Replicas} копий</span>`, 'Недостающие копии восстанавливаются автоматически, если есть место на других устройствах.'];
  return [`<span class="okText">${count(f.Copies, 'копия', 'копии', 'копий')}</span>`, 'Все куски доступны в заданном числе копий.'];
}

function renderStorage() {
  const st = data.Storage || {};
  const files = st.Files || [];
  const devices = st.Devices || [];
  const list = files.length
    ? `<div class="tableWrap"><table class="files"><thead><tr><th>Файл</th><th>Размер</th><th>Куски</th><th>Копии</th><th></th></tr></thead><tbody>${files
        .map((f) => {
          const [state, hint] = copiesText(f);
          return `<tr><td><b>${esc(f.Name)}</b><small class="muted">${f.OwnerName && role === 'admin' ? `<span class="ownerTag">${esc(f.OwnerName)}</span> ` : ''}${ago(f.Created)}</small></td><td>${gib(f.Size / 1048576)}</td><td>${f.Chunks}</td><td title="${hint}">${state}</td>
<td><div class="ops"><button data-fjob="${f.ID}">${icon('tasks', 16)}Обработать</button><button class="ghost" data-fget="${f.ID}" title="Скачать">${icon('download', 16)}</button><button class="ghost danger" data-fdel="${f.ID}" aria-label="Удалить ${esc(f.Name)}">${icon('trash', 16)}</button></div></td></tr>`;
        })
        .join('')}</tbody></table></div>`
    : `<div class="start"><h2>Хранилище пусто</h2><ol>
<li><span class="n">1</span><div><b>Загрузите файл</b><span>Например, журнал запросов объёмом в сотни гигабайт. Файл делится на куски по границам строк, куски сохраняются на устройствах в двух копиях.</span></div><button class="primary" data-fupload>Загрузить файл</button></li>
<li><span class="n">2</span><div><b>Запустите задачу по файлу</b><span>Например, «Поиск» подсчитает строки, содержащие /me: каждый кусок обрабатывается на устройстве, где он хранится, а результаты суммируются.</span></div></li></ol></div>`;
  const devs =
    role === 'admin'
      ? `<div class="block"><div class="head"><h2>Устройства хранения</h2></div>${
          devices.length
            ? `<div class="hostlist">${devices
                .map(
                  (d) => `<div class="hostrow"><div class="who"><b><i class="dot idle"></i><span>${esc(d.Name)}</span></b><small>${d.Shared ? 'открыто для пользователей' : 'только для администратора'}</small></div>
<div class="meters"><div class="track thin"><span class="seg" style="left:0;width:${Math.min(100, (100 * d.StoredMiB) / Math.max(1, d.DiskMiB))}%;--h:200"></span></div><small class="muted">хранится ${gib(d.StoredMiB)} из ${gib(d.DiskMiB)}, предоставленных кластеру</small></div></div>`,
                )
                .join('')}</div>`
            : '<p class="fit wait">Устройства хранения не подключены. Пока их нет, загружаемые данные временно хранит Main. Хранение включено на агентах версии 1.3 и новее по умолчанию (флаг -storage).</p>'
        }<p class="legend">Куски хранятся в рабочей папке агента и занимают часть диска, предоставленного кластеру. При отключении устройства недостающие копии создаются на других устройствах; данные пользователей хранятся только на устройствах с отметкой «Для пользователей».</p></div>`
      : '';
  put(
    $('storageBody'),
    `<div class="block"><div class="head"><h2>Файлы</h2><button class="primary" data-fupload>${icon('upload', 16)}Загрузить файл</button></div>${list}</div>${devs}`,
  );
}

function uploadFile() {
  modal(
    'Загрузка в хранилище',
    `<form id="upForm" class="grid">
<label>Файл<input id="upFile" type="file" required></label>
<label>Имя в хранилище<input id="upName" maxlength="200" placeholder="По имени файла"></label>
<div class="cols"><label>Копий каждого куска<select id="upCopies" style="width:100%"><option value="1">1</option><option value="2" selected>2</option><option value="3">3</option></select></label><label>Размер куска, МиБ<input id="upChunk" type="number" min="1" max="4096" placeholder="Автоматически"></label></div>
<p class="hint">Файл делится на куски по границам строк; по умолчанию кусок занимает не менее 64 МиБ, а файл — не более 500 кусков. Данные передаются через Main на устройства хранения без сохранения на диске Main.</p>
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
  const b = e.target.closest('[data-fupload],[data-fjob],[data-fget],[data-fdel]');
  if (!b) return;
  const d = b.dataset;
  try {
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
      toast('Файл удалён');
    }
  } catch (err) {
    fail(err);
  }
});
