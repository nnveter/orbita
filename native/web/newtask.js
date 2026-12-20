/* New task. Three questions in order: what runs, on which data, with
   which resources per run. Distribution follows from the data: one input is
   one run; a list, a range or a stored file make many runs whose results
   are merged. A live summary below tells what will happen. */

const whatKinds = [
  ['grep', 'search', 'Поиск текста', 'Подсчёт строк или вхождений текста. Код не нужен.'],
  ['program', 'upload', 'Программа или скрипт', 'Файл .exe, .py, .sh, .js или zip-архив проекта.'],
  ['image', 'docker', 'Образ контейнера', 'Образ Docker (OCI) из реестра: python:3.13, ghcr.io/…'],
  ['local', 'local', 'Программа устройства', 'Программа, установленная на устройствах (профиль).'],
  ['wasm', 'wasm', 'WebAssembly', 'Модуль WASI, выполняется в изолированной среде.'],
  ['pi', 'pi', 'Проверка кластера', 'Расчёт числа π, распределённый по устройствам.'],
];
const dataKinds = {
  none: 'Без входных данных',
  text: 'Текст',
  list: 'Список запусков',
  range: 'Перебор чисел',
  file: 'Файл из хранилища',
  prev: 'Результат задачи',
};
const mergeNames = { sum: 'Сумма чисел', json: 'Массив JSON', lines: 'Строки по порядку', separate: 'Не объединять: отдельная задача на каждый запуск' };

// splitArgs splits a command line into arguments, honouring quotes.
function splitArgs(s) {
  const out = [];
  let cur = '',
    quote = '',
    has = false;
  for (const ch of s) {
    if (quote) {
      if (ch === quote) quote = '';
      else cur += ch;
    } else if (ch === '"' || ch === "'") {
      quote = ch;
      has = true;
    } else if (/\s/.test(ch)) {
      if (cur || has) out.push(cur);
      cur = '';
      has = false;
    } else cur += ch;
  }
  if (quote) throw Error('В команде не закрыта кавычка');
  if (cur || has) out.push(cur);
  return out;
}

function createJob(target = '', dataset = '') {
  if (role === 'tenant' && !can('compute')) return;
  const quota = role === 'tenant' ? data.Account?.Quota : null;
  const profiles = [...new Set(data.Nodes.flatMap((n) => n.Profiles || []))].sort();
  const files = (data.Storage?.Files || []).filter((f) => !f.Deleted);
  // Folders are inputs too: every chunk of every file inside is a run.
  const folderSet = new Set();
  for (const f of files) for (let p = f.Name.includes('/') ? f.Name.slice(0, f.Name.lastIndexOf('/')) : ''; p; p = p.includes('/') ? p.slice(0, p.lastIndexOf('/')) : '') folderSet.add(p);
  const folderInputs = [...folderSet].sort().map((p) => {
    const inside = files.filter((f) => f.Name.startsWith(p + '/'));
    return { ID: 'folder:' + p, Name: p + '/', Size: inside.reduce((s, f) => s + f.Size, 0), Chunks: inside.reduce((s, f) => s + f.Chunks, 0), Files: inside.length };
  });
  const inputs = [...folderInputs, ...files];
  const recent = data.Jobs.slice(0, 50);
  const allowed = whatKinds.filter(([k]) => !quota || quota.Programs || !['program', 'wasm', 'image'].includes(k));
  const card = ([k, ic, title, text]) =>
    `<label class="kindCard" title="${text}"><input type="radio" name="what" value="${k}" ${k === 'grep' ? 'checked' : ''}><span class="ic">${icon(ic, 18)}</span><b>${title}</b></label>`;
  const labelsAll = [...new Set(data.Nodes.flatMap((n) => n.Labels || []))].sort();
  sheet(
    'Новая задача',
    `<form id="taskForm" class="grid taskform">
<section><h3>Что запустить</h3><div class="kindCards">${allowed.map(card).join('')}</div><p class="hint" id="whatHint"></p>
<div class="grid" id="w-grep"><div class="cols"><label>Искомый текст<input id="tPattern" maxlength="1024" placeholder="Например: /me" autocomplete="off" spellcheck="false"></label><label>Считать<select id="tCount"><option value="lines">Строки, содержащие текст</option><option value="matches">Все вхождения</option></select></label></div></div>
<div class="grid" id="w-program" hidden><label>Программа или zip-архив проекта, до 32 МиБ<input id="tCode" type="file"></label><label>Команда запуска<input id="tCommand" placeholder="Например: python main.py. Для одного файла можно не указывать" autocomplete="off" spellcheck="false"></label><p class="hint">Программа читает stdin и пишет результат в stdout; файлы, записанные в папку из переменной CLUSTER_OUTPUT, сохраняются в хранилище и прикрепляются к задаче.</p></div>
<div class="grid" id="w-image" hidden><label>Образ<input id="tImage" placeholder="Например: python:3.13-slim или ghcr.io/owner/tool:1.0" autocomplete="off" spellcheck="false"></label><label>Команда<input id="tArgs" placeholder="Например: python -c &quot;import sys; print(len(sys.stdin.read().split()))&quot;" autocomplete="off" spellcheck="false"></label><p class="hint">Запускается на устройствах с Docker (агент с -allow-docker и -allow-code) с ограничением CPU и памяти. Входные данные поступают в stdin, результат — stdout; файлы, записанные в /output, сохраняются в хранилище.</p></div>
<div class="grid" id="w-local" hidden><label>Программа устройства<select id="tProfile">${profiles.map((p) => `<option>${esc(p)}</option>`).join('') || '<option value="">На устройствах нет профилей</option>'}</select></label></div>
<div class="grid" id="w-wasm" hidden><label>Модуль WASI, до 8 МиБ<input id="tWasm" type="file" accept=".wasm"></label></div>
<div class="grid" id="w-pi" hidden><div class="cols"><label>Число шагов<input id="tSteps" type="number" min="2" value="100000000"></label><label>Частей<input id="tParts" type="number" min="2" max="512" placeholder="Автоматически"></label></div></div>
</section>

<section id="dataSection"><h3>Данные</h3>
<div class="pills" role="radiogroup" aria-label="Данные">${Object.entries(dataKinds)
      .map(([k, t]) => `<label data-src="${k}"><input type="radio" name="src" value="${k}" ${k === (dataset ? 'file' : 'text') ? 'checked' : ''}>${t}</label>`)
      .join('')}</div>
<div id="d-text" class="grid"><label><span class="sr">Входные данные</span><textarea id="tText" rows="4" placeholder="Данные поступят программе в stdin"></textarea></label></div>
<div id="d-list" class="grid" hidden><label><span class="sr">Список</span><textarea id="tList" rows="5" placeholder="Каждая непустая строка — отдельный запуск на любом свободном устройстве"></textarea></label></div>
<div id="d-range" class="grid" hidden><div class="cols"><label>От<input id="tFrom" type="number" value="1"></label><label>До<input id="tTo" type="number" value="100"></label><label>Шаг<input id="tStep" type="number" min="1" value="1"></label></div><p class="hint">Каждое число — отдельный запуск; число поступает программе в stdin. Удобно для перебора параметров.</p></div>
<div id="d-file" class="grid" hidden><label><span class="sr">Файл</span><select id="tFile">${
  inputs.length
    ? `${folderInputs.length ? `<optgroup label="Папки целиком">${folderInputs.map((f) => `<option value="${esc(f.ID)}" ${f.ID === dataset ? 'selected' : ''}>${esc(f.Name)} — ${count(f.Files, 'файл', 'файла', 'файлов')}, ${gib(f.Size / 1048576)}</option>`).join('')}</optgroup>` : ''}<optgroup label="Файлы">${files.map((f) => `<option value="${f.ID}" ${f.ID === dataset ? 'selected' : ''}>${esc(f.Name)} — ${gib(f.Size / 1048576)}, ${count(f.Chunks, 'кусок', 'куска', 'кусков')}</option>`).join('')}</optgroup>`
    : '<option value="">Хранилище пусто</option>'
}</select></label><p class="hint">Каждый кусок файла — отдельный запуск, по возможности на устройстве, где кусок хранится. Кусок заканчивается на границе строки. Для папки обрабатываются все файлы внутри, включая вложенные папки.</p></div>
<div id="d-prev" class="grid" hidden><label><span class="sr">Задача</span><select id="tPrev">${recent.map((j) => `<option value="${j.ID}">${esc(jobName(j))} — ${states[j.State].toLowerCase()}</option>`).join('') || '<option value="">Задач нет</option>'}</select></label><p class="hint">Задача начнётся после выбранной и получит её результат в stdin. Так строится свёртка после распределённой обработки (MapReduce).</p></div>
</section>

<section id="mergeSection" hidden><h3>Результат</h3><label><span class="sr">Объединение</span><select id="tMerge">${Object.entries(mergeNames)
      .map(([k, t]) => `<option value="${k}">${t}</option>`)
      .join('')}</select></label>
<label class="check" id="specRow"><input type="checkbox" id="tSpec" checked>Повторять медленные части на других устройствах: засчитывается результат, полученный первым</label>
<label class="check" id="meshRow"><input type="checkbox" id="tMesh">Части обмениваются данными: все запускаются одновременно и получают адрес обмена CLUSTER_MESH_URL (барьер, allreduce, общий словарь; в Python — класс Mesh из orbita.py)</label></section>

<section><h3 id="resTitle">Ресурсы</h3>
<div class="cols"><label>CPU<input id="tCPU" type="number" min="1" max="4096" value="1"></label><label>Память, МиБ<input id="tMem" type="number" min="128" step="128" value="512"></label><label>Тайм-аут, мин<input id="tTimeout" type="number" min="1" max="1440" value="10"></label></div>
<div class="cols" id="concRow" hidden><label>Одновременно не более<input id="tConc" type="number" min="1" max="512" placeholder="Сколько позволят устройства"></label><label>Диск на запуск, ГиБ<input id="tDiskMany" type="number" min="0" step="0.5" value="0"></label></div>
<div class="cols" id="diskRow"><label>Диск, ГиБ<input id="tDisk" type="number" min="0" step="0.5" value="0"></label><label class="check" id="gpuRow2"><input type="checkbox" id="tGPU">Видеокарта NVIDIA</label></div>
</section>

<details class="more"><summary>Дополнительно</summary><div class="grid">
<label>Название<input id="tName" maxlength="120" placeholder="По умолчанию — по программе"></label>
<div class="cols"><label>Устройство<select id="tTarget"><option value="">Любое подходящее</option>${data.Nodes.map((n) => `<option value="${esc(n.Name)}" ${n.Name === target ? 'selected' : ''}>${esc(n.Name)}</option>`).join('')}</select></label><label>Метки устройств<input id="tLabels" placeholder="${esc(labelsAll.join(', ') || 'Например: ssd, fast-net')}" list="labelList" autocomplete="off"></label><datalist id="labelList">${labelsAll.map((l) => `<option value="${esc(l)}">`).join('')}</datalist></div>
<label>Запустить после задачи<select id="tAfter"><option value="">Сразу</option>${recent.filter((j) => j.State === 'pending' || j.State === 'running' || j.State === 'done').map((j) => `<option value="${j.ID}">${esc(jobName(j))} — ${states[j.State].toLowerCase()}</option>`).join('')}</select></label>
<label id="envRow">Переменные окружения<textarea id="tEnv" rows="2" placeholder="KEY=value, по одной на строке"></textarea></label>
<div class="cols"><label>Повторов при ошибке<input id="tRetries" type="number" min="0" max="10" value="0"></label><label>Приоритет, −10…10<input id="tPriority" type="number" min="-10" max="10" value="0"></label></div>
<label>Повторять по расписанию<span class="qfield"><input id="tCron" placeholder="Не повторять; формат cron, например 0 3 * * *" autocomplete="off" spellcheck="false"><select id="tCronPreset" aria-label="Готовое расписание"><option value="">Шаблон</option><option value="0 * * * *">Каждый час</option><option value="0 3 * * *">Каждый день в 3:00</option><option value="0 9 * * 1-5">По будням в 9:00</option><option value="0 0 * * 0">Каждое воскресенье</option><option value="*/15 * * * *">Каждые 15 минут</option></select></span></label>
<label>Папка для файлов результата<input id="tOutDir" list="outDirs" placeholder="По умолчанию — outputs/&lt;номер задачи&gt;" autocomplete="off" spellcheck="false"></label><datalist id="outDirs">${[...folderSet].sort().map((p) => `<option value="${esc(p)}">`).join('')}</datalist>
<label>Уведомление о завершении<input id="tNotify" type="url" placeholder="https://… — получит событие CloudEvents" autocomplete="off"></label>
</div></details>

<p id="tSummary" class="fit" role="status"></p>
<div class="actions"><button type="button" class="close-form">Отмена</button><button class="primary">Запустить</button></div>
</form>`,
    { type: 'new' },
  );
  const f = $('taskForm');
  const what = () => f.what.value;
  const src = () => (what() === 'pi' ? 'none' : f.src.value);
  const lines = () => $('tList').value.split(/\r?\n/).filter((s) => s.trim());
  const range = () => {
    const a = +$('tFrom').value,
      b = +$('tTo').value,
      st = Math.max(1, +$('tStep').value || 1);
    const out = [];
    for (let x = a; x <= b && out.length <= 512; x += st) out.push(String(x));
    return out;
  };
  const file = () => inputs.find((x) => x.ID === $('tFile').value);
  // runs is the number of runs the choice makes.
  const runs = () => {
    const s = src();
    if (what() === 'pi') return +$('tParts').value || 0;
    if (s === 'list') return lines().length;
    if (s === 'range') return range().length;
    if (s === 'file') return file()?.Chunks || 0;
    return 1;
  };
  const many = () => what() === 'pi' || ['list', 'range', 'file'].includes(src());
  const merge = () => (what() === 'pi' ? 'pi' : $('tMerge').value);
  let mergeTouched = false;
  $('tMerge').oninput = () => (mergeTouched = true);
  $('tCronPreset').onchange = () => {
    if ($('tCronPreset').value) $('tCron').value = $('tCronPreset').value;
  };

  function sync() {
    const w = what(),
      s = src();
    for (const [k] of whatKinds) $('w-' + k).hidden = k !== w;
    $('whatHint').textContent = whatKinds.find(([k]) => k === w)[3];
    $('dataSection').hidden = w === 'pi';
    // Search needs data; a stored file or a list suit it best.
    f.querySelector('[data-src=none]').hidden = w === 'grep';
    if (w === 'grep' && s === 'none') f.src.value = 'text';
    for (const k of Object.keys(dataKinds)) $('d-' + k) && ($('d-' + k).hidden = k !== src());
    $('mergeSection').hidden = !many() || w === 'pi';
    $('meshRow').hidden = !['program', 'image', 'local'].includes(w) || $('tMerge').value === 'separate';
    $('specRow').hidden = $('tMerge').value === 'separate' || (!$('meshRow').hidden && $('tMesh').checked);
    f.querySelector('#tMerge option[value=separate]').hidden = src() === 'file';
    if (src() === 'file' && $('tMerge').value === 'separate') $('tMerge').value = 'sum';
    if (!mergeTouched) $('tMerge').value = w === 'grep' ? 'sum' : 'json';
    $('resTitle').textContent = many() ? 'Ресурсы одного запуска' : 'Ресурсы';
    $('concRow').hidden = !many();
    $('diskRow').querySelector('label:first-child').hidden = many();
    const gpuOk = (w === 'program' || w === 'local' || w === 'image') && (!quota || quota.GPU);
    $('gpuRow2').hidden = !gpuOk;
    $('envRow').hidden = !(w === 'program' || w === 'image');
    if (w === 'pi' || w === 'wasm' || w === 'grep') $('tCPU').value = 1;
    $('tCPU').disabled = w === 'pi' || w === 'wasm';
    if (w === 'pi' && !$('tMem').dataset.touched) $('tMem').value = 256;
    summary();
  }
  $('tMem').addEventListener('input', () => ($('tMem').dataset.touched = 1));

  // summary predicts the runs, where they may go and when they start.
  function summary() {
    const w = what(),
      n = runs(),
      cpu = +$('tCPU').value || 1,
      mem = +$('tMem').value || 128,
      gpu = !$('gpuRow2').hidden && $('tGPU').checked;
    const labels = $('tLabels').value.split(',').map((x) => x.trim()).filter(Boolean);
    const nodes = data.Nodes.filter(
      (x) =>
        !x.Paused &&
        (!$('tTarget').value || x.Name === $('tTarget').value) &&
        (w !== 'program' || x.Code) &&
        (w !== 'image' || (x.Code && x.Builders?.includes('image'))) &&
        (w !== 'local' || x.Profiles?.includes($('tProfile').value)) &&
        (!gpu || x.GPU) &&
        labels.every((l) => (x.Labels || []).includes(l)),
    );
    const fits = nodes.filter((x) => x.Total.CPU >= cpu && x.Total.MiB >= mem);
    const slots = fits.reduce((s, x) => s + Math.min(Math.floor(x.Free.CPU / cpu), Math.floor(x.Free.MiB / mem), gpu ? 1 : Infinity), 0);
    let ok = true,
      text;
    if (!nodes.length)
      [ok, text] = [false, w === 'image' ? 'Нет устройств с Docker: агент запускается с флагами -allow-docker и -allow-code.' : w === 'program' ? 'Нет устройств, допускающих собственный код (флаг -allow-code).' : labels.length ? 'Нет устройств со всеми указанными метками.' : 'Нет подходящих устройств в сети.'];
    else if (!fits.length) [ok, text] = [false, `Ни одно подходящее устройство не располагает ${cpu} CPU и ${mib(mem)} для одного запуска.`];
    else if (many() && w !== 'pi' && !n) [ok, text] = [false, src() === 'file' ? 'Выберите файл из хранилища.' : 'Добавьте хотя бы один запуск.'];
    else if (many() && n > 512) [ok, text] = [false, 'Допускается не более 512 запусков; укрупните шаг или объедините строки.'];
    else if (many() && !$('meshRow').hidden && $('tMesh').checked)
      text = `${count(n, 'часть', 'части', 'частей')} по ${cpu} CPU и ${mib(mem)} запустятся одновременно, когда место найдётся для всех; сейчас свободно мест: ${slots}. Части обмениваются данными через Main.`;
    else if (many()) {
      const conc = Math.min(n || 512, +$('tConc').value || Infinity, Math.max(slots, 0));
      const what = merge() === 'separate' ? 'отдельными задачами' : `результат: ${(mergeNames[merge()] || 'сумма').toLowerCase()}`;
      text = `${n ? count(n, 'запуск', 'запуска', 'запусков') : 'Запуски'} по ${cpu} CPU и ${mib(mem)}, ${what}. ${conc ? `Сейчас могут выполняться одновременно ${conc}.` : 'Свободных ресурсов пока нет: запуски будут ожидать в очереди.'}`;
    } else text = slots ? `Один запуск: ${cpu} CPU и ${mib(mem)}. Может начаться сразу.` : `Один запуск: ${cpu} CPU и ${mib(mem)}. Подходящие устройства заняты, задача подождёт в очереди.`;
    if ($('tAfter').value || src() === 'prev') text += ' Начнётся после завершения выбранной задачи.';
    if ($('tCron').value.trim()) text += ' Будет повторяться по расписанию.';
    $('tSummary').className = 'fit' + (ok ? '' : ' wait');
    $('tSummary').textContent = text;
  }
  sheetState.update = summary;
  f.oninput = (e) => (['what', 'src'].includes(e.target.name) || ['tMesh', 'tMerge'].includes(e.target.id) ? sync() : summary());
  f.querySelector('.close-form').onclick = () => closeLayer($('sheet'));
  sync();

  f.onsubmit = async (e) => {
    e.preventDefault();
    const btn = f.querySelector('button.primary');
    btn.disabled = true;
    try {
      const w = what(),
        s = src(),
        n = runs();
      const cpu = +$('tCPU').value || 1,
        mem = +$('tMem').value || 128;
      const t = {
        Kind: w === 'grep' ? 'grep' : w,
        Name: $('tName').value.trim(),
        Target: $('tTarget').value,
        Timeout: Math.round((+$('tTimeout').value || 10) * 60),
        Retries: +$('tRetries').value || 0,
        Priority: +$('tPriority').value || 0,
        GPU: !$('gpuRow2').hidden && $('tGPU').checked,
        Labels: $('tLabels').value.split(',').map((x) => x.trim()).filter(Boolean),
        Notify: $('tNotify').value.trim(),
        OutputDir: $('tOutDir').value.trim().replace(/^\/+|\/+$/g, ''),
        After: $('tAfter').value ? [$('tAfter').value] : [],
      };
      const env = {};
      if (!$('envRow').hidden)
        for (const line of $('tEnv').value.split(/\r?\n/)) {
          const i = line.indexOf('=');
          if (i > 0) env[line.slice(0, i).trim()] = line.slice(i + 1);
        }
      if (Object.keys(env).length) t.Env = env;
      if (w === 'grep') {
        t.Pattern = $('tPattern').value;
        if (!t.Pattern) throw Error('Укажите искомый текст');
        t.Count = $('tCount').value;
        t.Name ||= `Поиск «${t.Pattern}»`;
      }
      if (w === 'program') {
        const fl = $('tCode').files[0];
        if (!fl || fl.size > 32 << 20) throw Error('Выберите программу или zip-архив до 32 МиБ');
        Object.assign(t, { Binary: await base64(fl), File: fl.name, Command: $('tCommand').value.trim() });
        t.Name ||= fl.name;
      }
      if (w === 'image') {
        t.Image = $('tImage').value.trim();
        if (!t.Image) throw Error('Укажите образ контейнера');
        t.Args = splitArgs($('tArgs').value.trim());
        t.Name ||= t.Image;
      }
      if (w === 'local') {
        t.Profile = $('tProfile').value;
        if (!t.Profile) throw Error('На устройствах нет программ (профилей)');
        t.Name ||= t.Profile;
      }
      if (w === 'wasm') {
        const fl = $('tWasm').files[0];
        if (!fl || fl.size > 8 << 20) throw Error('Выберите модуль .wasm до 8 МиБ');
        t.Binary = await base64(fl);
        t.Name ||= fl.name;
      }
      if (w === 'pi') {
        t.Kind = 'pi';
        t.Steps = +$('tSteps').value || 0;
        Object.assign(t, { Mode: 'distributed', Parts: +$('tParts').value || 0, PartMiB: mem, CPU: +$('tConc').value || 512, MiB: (+$('tConc').value || 512) * mem });
        t.Name ||= 'Проверка кластера';
      } else if (many()) {
        if (n > 512) throw Error('Допускается не более 512 запусков');
        const mesh = !$('meshRow').hidden && $('tMesh').checked;
        const conc = mesh ? n : Math.max(1, Math.min(n || 1, +$('tConc').value || n || 1));
        Object.assign(t, { CPU: cpu * conc, MiB: mem * conc, PartCPU: cpu, PartMiB: mem, DiskMiB: Math.round((+$('tDiskMany').value || 0) * 1024), Mesh: mesh, NoSpec: !$('tSpec').checked });
        if (s === 'file') {
          if (!file()) throw Error('Выберите файл из хранилища');
          Object.assign(t, { Dataset: file().ID, Mode: 'distributed', Merge: merge() });
          t.Name = t.Name || file().Name.replace(/\/$/, '');
        } else {
          const batch = s === 'range' ? range() : lines();
          if (!batch.length) throw Error('Добавьте хотя бы один запуск');
          if (merge() === 'separate') Object.assign(t, { Mode: 'parallel', Batch: batch, CPU: cpu, MiB: mem, PartCPU: 0, PartMiB: 0 });
          else if (batch.length === 1) Object.assign(t, { Mode: 'single', Input: batch[0], CPU: cpu, MiB: mem, PartCPU: 0, PartMiB: 0 });
          else Object.assign(t, { Mode: 'distributed', Batch: batch, Merge: merge() });
        }
      } else {
        Object.assign(t, { Mode: 'single', CPU: cpu, MiB: mem, DiskMiB: Math.round((+$('tDisk').value || 0) * 1024) });
        if (s === 'text') t.Input = $('tText').value;
        if (s === 'prev') {
          if (!$('tPrev').value) throw Error('Выберите задачу, результат которой станет входом');
          t.InputFrom = $('tPrev').value;
        }
      }
      const job = await api('submit', t);
      const cron = $('tCron').value.trim();
      if (cron) await act('schedule', { ID: job.ID, Cron: cron });
      closeLayer($('sheet'));
      toast(job.Plan ? `Задача поставлена: ${count(job.Plan.Parts, 'часть', 'части', 'частей')}` : t.Batch && t.Mode === 'parallel' ? `Поставлено задач: ${t.Batch.length}` : 'Задача поставлена в очередь');
      if (view !== 'jobs') go('jobs');
    } catch (err) {
      fail(err);
    } finally {
      btn.disabled = false;
    }
  };
}
