/* New task: a page of its own. The first question is what the person wants
   to get done; only the fields that matter for it follow. The panel on the
   right shows at any moment how the task will run: how many runs, on which
   devices, and what comes out. */

const scenarios = {
  run: ['local', 'Запустить программу', 'Один запуск скрипта, проекта из архива или контейнера: посчитать, обучить модель, собрать отчёт.'],
  files: ['storage', 'Обработать большие данные', 'Журнал или таблица любого размера делится по строкам на части, устройства считают их одновременно, результат собирается в один.'],
  each: ['image', 'Обработать каждый файл', 'Картинки, видео, документы: на каждый файл папки свой запуск. Готовые файлы складываются в одну папку.'],
  sweep: ['repeat', 'Перебрать варианты', 'Один и тот же код запускается много раз с разными параметрами: из списка, таблицы или по номерам.'],
  search: ['search', 'Найти текст', 'Подсчитать строки или вхождения в файлах любого размера. Программировать не нужно.'],
  check: ['pi', 'Проверить кластер', 'Расчёт числа π на всех устройствах: сразу видно, что кластер работает и делит нагрузку.'],
};
// Ready tasks: a starting point that runs as it is or after a small change.
const examples = [
  ['Уменьшить картинки', 'Все изображения папки до 1280 пикселей', { scenario: 'each', packages: 'pillow', code: { 'py:each': "import os\nfrom PIL import Image\n\nname = input()  # имя файла этого запуска\nimg = Image.open(name)\nimg.thumbnail((1280, 1280))\n\nout = os.path.join(os.environ['CLUSTER_OUTPUT'], os.path.basename(name))\nimg.save(out)\nprint(name, img.size)\n" } }],
  ['Сжать видео', 'ffmpeg в контейнере, по устройству на ролик', { scenario: 'each', prog: 'image', image: 'linuxserver/ffmpeg:latest', imageCmd: '-i /input/{input} -c:v libx264 -crf 28 /output/{input}', size: 'custom', cpu: 4, mem: 4096, timeout: 14400 }],
  ['Отчёт по таблице', 'pandas читает CSV из хранилища', { scenario: 'run', packages: 'pandas', code: { 'py:run': "import glob\nimport pandas as pd\n\n# Приложите CSV в поле «Файлы рядом с программой».\nfor name in glob.glob('*.csv'):\n    print(name)\n    print(pd.read_csv(name).describe())\n" } }],
  ['Перебор параметров модели', 'Скорость обучения и размер пакета', { scenario: 'sweep', list: '0.1; 16\n0.1; 32\n0.01; 16\n0.01; 32', merge: 'lines', code: { 'py:sweep': "lr, batch = input().split(';')\nlr, batch = float(lr), int(batch)\n\n# Здесь обучение; печатайте параметры и оценку.\nprint(lr, batch, round(1 / (1 + lr * batch), 4), sep='\\t')\n" } }],
  ['Метод Монте-Карло', '100 независимых испытаний, сумма', { scenario: 'sweep', values: 'range', from: 1, to: 100, merge: 'sum', code: { 'py:sweep': "import random\n\nrandom.seed(int(input()))  # номер испытания\nhits = sum(random.random() ** 2 + random.random() ** 2 < 1 for _ in range(200_000))\nprint(4 * hits / 200_000 / 100)  # сумма по 100 запускам даёт число π\n" } }],
  ['Проверить видеокарту', 'Название, память, загрузка', { scenario: 'run', gpuMode: 'whole', code: { 'py:run': "import subprocess\n\nprint(subprocess.run(['nvidia-smi'], capture_output=True, text=True).stdout)\n" } }],
];
const codeLangs = {
  py: ['Python', 'main.py', { run: "import sys\n\ndata = sys.stdin.read()\nprint('Привет из кластера!', len(data))\n", files: "import sys\n\n# Каждый запуск получает свою часть файла, строки не разрываются.\ntotal = 0\nfor line in sys.stdin:\n    total += len(line.split())\nprint(total)\n", sweep: 'value = input()  # значение этого запуска\n\nprint(int(value) ** 2)\n', each: "import os\n\nname = input()  # имя файла этого запуска, сам файл лежит рядом\nprint(name, os.path.getsize(name))\n\n# Готовый файл сохраните сюда:\n# os.path.join(os.environ['CLUSTER_OUTPUT'], os.path.basename(name))\n" }],
  js: ['JavaScript', 'main.js', { run: "const data = require('fs').readFileSync(0, 'utf8');\nconsole.log('Привет из кластера!', data.length);\n", files: "// Каждый запуск получает свою часть файла, строки не разрываются.\nconst text = require('fs').readFileSync(0, 'utf8');\nconsole.log(text.split(/\\s+/).filter(Boolean).length);\n", sweep: "const value = require('fs').readFileSync(0, 'utf8').trim(); // значение этого запуска\nconsole.log(Number(value) ** 2);\n", each: "const fs = require('fs');\nconst name = fs.readFileSync(0, 'utf8').trim(); // имя файла этого запуска\nconsole.log(name, fs.statSync(name).size);\n" }],
  sh: ['Shell', 'main.sh', { run: 'echo "Привет из кластера: $(hostname)"\n', files: '# Каждый запуск получает свою часть файла.\nwc -w | tr -d " "\n', sweep: 'read value  # значение этого запуска\necho $((value * value))\n', each: 'read name  # имя файла этого запуска, сам файл лежит рядом\nwc -c "$name"\n' }],
};
const programKinds = { code: 'Написать код', upload: 'Загрузить файл', image: 'Контейнер', local: 'Программа на устройстве' };
const sizes = { light: ['Лёгкая', 1, 512], medium: ['Средняя', 2, 2048], heavy: ['Тяжёлая', 4, 8192] };
const mergeCards = {
  sum: ['Сложить числа', '3 + 5 + 4 → 12', 'Каждый запуск печатает одно число.'],
  lines: ['Соединить текст', 'строки по порядку', 'Вывод запусков склеивается в исходном порядке.'],
  json: ['Собрать в список', '["…", "…"]', 'Список JSON: по элементу на запуск.'],
  separate: ['Оставить отдельными', 'своя задача на каждый', 'Результаты не объединяются.'],
};
const mergeNames = { sum: 'сумма чисел', json: 'список JSON', lines: 'общий текст', separate: 'отдельные задачи' };
const maxRuns = 2000;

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

// draft is the task being composed; it survives a visit to another section.
const freshDraft = () => ({
  scenario: '',
  prog: 'code',
  lang: 'py',
  code: {},
  file: null, // File chosen on this computer
  reuse: null, // { ID, File } code of an earlier task
  command: '',
  image: '',
  imageCmd: '',
  profile: '',
  input: 'none',
  text: '',
  prev: '',
  dataset: '',
  values: 'list',
  list: '',
  from: 1,
  to: 100,
  step: 1,
  searchIn: 'files',
  pattern: '',
  count: 'lines',
  merge: '',
  size: 'light',
  cpu: 1,
  mem: 512,
  gpuMode: 'none', // none, whole or part
  vram: 4, // GiB
  packages: '',
  attach: [], // IDs of stored files and folders
  timeout: 600,
  level: 'normal',
  name: '',
  target: '',
  labels: '',
  after: '',
  cron: '',
  priority: 0,
  retries: 0,
  conc: '',
  keepGoing: true,
  steps: '',
  parts: '',
  disk: 0,
  env: '',
  outDir: '',
  notify: '',
  spec: true,
  mesh: false,
});
let draft = freshDraft();

// createJob opens the page; a device or a file from the storage may be set.
function createJob(target = '', dataset = '') {
  if (role === 'tenant' && !can('compute')) return;
  if (sheetState) closeLayer($('sheet'));
  if (target || dataset) {
    draft = { ...freshDraft(), target, dataset };
    if (dataset) draft.scenario = 'files';
  }
  go(draft.scenario ? 'new/' + draft.scenario : 'new');
  if (view === 'new') renderNew(true);
}

// editJob starts from an earlier task: everything is filled in, its code is
// taken from the cluster.
async function editJob(id) {
  const j = await act('detail', { ID: id });
  const d = freshDraft();
  const many = !!j.Plan;
  Object.assign(d, {
    name: j.Name || '',
    target: j.Target || '',
    labels: (j.Labels || []).join(', '),
    priority: j.Priority || 0,
    retries: j.Retries || 0,
    timeout: j.Timeout || 600,
    gpuMode: !j.GPU ? 'none' : j.GPUMiB ? 'part' : 'whole',
    vram: j.GPUMiB ? j.GPUMiB / 1024 : 4,
    packages: (j.Packages || []).join(' '),
    attach: (j.Attach || []).map((a) => a.File),
    cpu: many ? j.Plan.PartCPU || 1 : j.CPU,
    mem: many ? j.Plan.PartMiB : j.MiB,
    disk: (j.DiskMiB || 0) / 1024,
    env: Object.entries(j.Env || {}).map(([k, v]) => `${k}=${v}`).join('\n'),
    outDir: j.OutputDir || '',
    notify: j.Notify || '',
    size: 'custom',
  });
  for (const [k, [, c, m]] of Object.entries(sizes)) if (c === d.cpu && m === d.mem) d.size = k;
  if (many) {
    d.merge = j.Plan.Merge;
    d.mesh = !!j.Plan.Mesh;
    d.spec = !j.Plan.NoSpec;
    d.keepGoing = !!j.Plan.KeepGoing;
    const conc = Math.min(Math.floor(j.CPU / (j.Plan.PartCPU || 1)), Math.floor(j.MiB / j.Plan.PartMiB));
    if (conc < j.Plan.Parts) d.conc = conc;
  }
  if (j.Kind === 'pi' || !j.Kind) Object.assign(d, { scenario: 'check', level: 'custom', steps: j.Steps, parts: j.Plan?.Parts || '' });
  else if (j.Kind === 'grep') Object.assign(d, { scenario: 'search', pattern: j.Pattern, count: j.Count || 'lines', searchIn: j.Dataset ? 'files' : 'text', dataset: j.Dataset || '', text: j.Input || (j.Inputs || []).join('\n') });
  else {
    d.scenario = j.PerFile ? 'each' : j.Dataset ? 'files' : many ? 'sweep' : 'run';
    d.dataset = j.Dataset || '';
    d.list = (j.Inputs || []).join('\n');
    if (j.Input) Object.assign(d, { input: 'text', text: j.Input });
    if (j.InputFrom) Object.assign(d, { input: 'prev', prev: j.InputFrom });
    if (j.Kind === 'image') Object.assign(d, { prog: 'image', image: j.Image, imageCmd: (j.Args || []).map((a) => (/[\s"']/.test(a) || !a ? (a.includes('"') ? `'${a}'` : `"${a}"`) : a)).join(' ') });
    else if (j.Kind === 'local') Object.assign(d, { prog: 'local', profile: j.Profile });
    else Object.assign(d, { prog: 'upload', reuse: { ID: j.ID, File: j.File || 'модуль .wasm', wasm: j.Kind === 'wasm' }, command: j.Command || '' });
  }
  draft = d;
  closeLayer($('sheet'));
  go('new/' + d.scenario);
  if (view === 'new') renderNew(true);
}

/* What the draft means */
function storageInputs() {
  const files = (data.Storage?.Files || []).filter((f) => !f.Deleted && f.Size > 0);
  const folders = new Map();
  for (const f of files)
    for (let p = parentPath(f.Name); p; p = parentPath(p)) {
      const v = folders.get(p) || { ID: 'folder:' + p, Name: p, folder: true, Size: 0, Chunks: 0, Files: 0 };
      v.Size += f.Size;
      v.Chunks += f.Chunks;
      v.Files++;
      folders.set(p, v);
    }
  return [...[...folders.values()].sort((a, b) => a.Name.localeCompare(b.Name, 'ru')), ...files.sort((a, b) => b.Created - a.Created)];
}
const picked = () => storageInputs().find((x) => x.ID === draft.dataset);
const nonEmpty = (s) => s.split(/\r?\n/).filter((x) => x.trim());
function sweepValues() {
  if (draft.values === 'list') return nonEmpty(draft.list);
  const out = [];
  const st = Math.max(1, Math.floor(+draft.step) || 1);
  for (let x = +draft.from; x <= +draft.to && out.length <= maxRuns; x += st) out.push(String(x));
  return out;
}
const usesFiles = () => draft.scenario === 'files' || draft.scenario === 'each' || (draft.scenario === 'search' && draft.searchIn === 'files');
const isMany = () => usesFiles() || draft.scenario === 'sweep' || draft.scenario === 'check';
function runCount() {
  if (draft.scenario === 'each') return picked() ? picked().Files || 1 : 0;
  if (usesFiles()) return picked()?.Chunks || 0;
  if (draft.scenario === 'sweep') return sweepValues().length;
  if (draft.scenario === 'check' && +draft.parts) return +draft.parts;
  if (draft.scenario === 'check') return Math.min(maxRuns, Math.max(2, 2 * data.Nodes.filter((n) => !n.Paused).reduce((s, n) => s + n.Total.CPU, 0)));
  return 1;
}
const hasProgram = () => ['run', 'files', 'each', 'sweep'].includes(draft.scenario);
const mergeOf = () => draft.merge || (draft.scenario === 'files' ? 'sum' : 'lines');
const isWasm = () => draft.prog === 'upload' && (draft.reuse?.wasm || /\.wasm$/i.test(draft.file?.name || ''));
function need() {
  if (draft.scenario === 'search') return { cpu: 1, mem: 256 };
  if (draft.scenario === 'check') return { cpu: 1, mem: 256 };
  return { cpu: isWasm() ? 1 : Math.max(1, +draft.cpu || 1), mem: Math.max(128, +draft.mem || 512) };
}
const wantsGPU = () => hasProgram() && draft.gpuMode !== 'none' && !isWasm();
const vramMiB = () => (wantsGPU() && draft.gpuMode === 'part' ? Math.max(1, Math.round((+draft.vram || 0) * 1024)) : 0);
// Python runs the code: libraries can be named.
const isPython = () => hasProgram() && ((draft.prog === 'code' && draft.lang === 'py') || (draft.prog === 'upload' && /\.(py|zip)$/i.test(draft.file?.name || draft.reuse?.File || '')));
const packageList = () => (isPython() ? draft.packages.split(/[\s]+|,(?![<>=!~])/).filter(Boolean) : []);
const canAttach = () => hasProgram() && !isWasm();
const attachedFiles = () => (canAttach() ? draft.attach.filter((id) => storageInputs().some((x) => x.ID === id)) : []);
const newAgent = () => draft.scenario === 'each' || packageList().length || attachedFiles().length || +draft.timeout > 86400;
const splitLabels = () => draft.labels.split(',').map((x) => x.trim()).filter(Boolean);

// placement tells for each device whether the task can run there and how
// many runs start now.
function placement() {
  const { cpu, mem } = need();
  const labels = splitLabels(),
    vram = vramMiB();
  const code = hasProgram() && (draft.prog === 'code' || (draft.prog === 'upload' && !isWasm()));
  return data.Nodes.map((n) => {
    const no = (why) => ({ n, slots: 0, max: 0, why });
    if (draft.target && draft.target !== n.Name) return no('выбрано другое');
    if (role === 'tenant' && !n.Shared) return no('не для пользователей');
    if (n.Paused) return no('на паузе');
    if (code && !n.Code) return no('свой код запрещён');
    if (newAgent() && (n.Level || 0) < 11) return no('агент устарел');
    if (hasProgram() && draft.prog === 'image' && !(n.Code && n.Builders?.includes('image'))) return no('нет Docker');
    if (hasProgram() && draft.prog === 'local' && !n.Profiles?.includes(draft.profile)) return no('программы нет');
    if (data.RequireDiskCrypt && hasProgram() && n.DiskCrypt !== 'on') return no('диск не зашифрован');
    if (!labels.every((l) => (n.Labels || []).includes(l))) return no('нет метки');
    if (wantsGPU() && !n.GPU) return no('нет видеокарты');
    if (wantsGPU() && vram > n.GPUMiB) return no(`видеопамяти всего ${mib(n.GPUMiB)}`);
    if (n.Total.CPU < cpu || n.Total.MiB < mem) return no(`всего ${n.Total.CPU} CPU, ${mib(n.Total.MiB)}`);
    const gpus = (free) => (!wantsGPU() ? Infinity : !free && (n.GPUHeldMiB || !n.GPUFree) && !vram ? 0 : vram ? Math.floor(((free ? n.GPUMiB : n.GPUMiB - n.GPUHeldMiB) || 0) / vram) : 1);
    const fit = (r, free) => Math.max(0, Math.min(Math.floor(r.CPU / cpu), Math.floor(r.MiB / mem), gpus(free)));
    return { n, slots: fit(n.Free, false), max: fit(n.Total, true) };
  });
}

// problem names the first thing that keeps the task from starting; field is
// where to fix it.
function problem() {
  const d = draft;
  if (hasProgram()) {
    if (d.prog === 'code' && !codeText().trim()) return ['Напишите код программы', 'ntCode'];
    if (d.prog === 'upload' && !d.file && !d.reuse) return ['Выберите файл программы', 'ntFile'];
    if (d.prog === 'upload' && d.file?.size > (isWasm() ? 8 : 32) << 20) return [`Файл больше ${isWasm() ? 8 : 32} МиБ`, 'ntFile'];
    if (d.prog === 'upload' && /\.zip$/i.test(d.file?.name || '') && !d.command.trim()) return ['Укажите, какой командой запускать проект из архива', 'ntCommand'];
    if (d.prog === 'image' && !d.image.trim()) return ['Укажите образ контейнера', 'ntImage'];
    if (d.prog === 'local' && !d.profile) return ['Выберите программу на устройстве', 'ntProfile'];
  }
  if (usesFiles() && !picked()) return [storageInputs().length ? 'Выберите файл или папку' : 'В хранилище пока нет файлов', 'ntPick'];
  if (d.scenario === 'search' && !d.pattern) return ['Введите искомый текст', 'ntPattern'];
  if (d.scenario === 'search' && d.searchIn === 'text' && !d.text) return ['Вставьте текст, в котором искать', 'ntText'];
  if (d.scenario === 'sweep') {
    const n = sweepValues().length;
    if (!n) return ['Добавьте значения для перебора', d.values === 'list' ? 'ntList' : 'ntTo'];
    if (n > maxRuns) return [`Больше ${maxRuns} запусков за раз нельзя: увеличьте шаг или разделите задачу`, d.values === 'list' ? 'ntList' : 'ntStep'];
    if (mergeOf() === 'separate' && n > 500) return ['Отдельными задачами можно поставить до 500 запусков', 'ntList'];
  }
  if (usesFiles() && runCount() > maxRuns) return [`В папке больше ${maxRuns} частей: выберите папку поменьше`, 'ntPick'];
  if (d.scenario === 'run' && d.input === 'prev' && !d.prev) return ['Выберите задачу, результат которой взять', 'ntPrev'];
  if (wantsGPU() && draft.gpuMode === 'part' && !(+draft.vram > 0)) return ['Укажите, сколько нужно видеопамяти', 'ntVRAM'];
  return null;
}
// waiting tells why nothing can start right now although the form is right:
// the task may still be queued and starts when a device fits.
function waiting() {
  if (!data.Nodes.length) return 'Устройства не подключены: задача подождёт первого.';
  const can = placement().filter((x) => x.max > 0);
  if (!can.length) return 'Сейчас ни одно устройство не подходит, причины указаны выше. Задача подождёт подходящего.';
  if (draft.mesh && canMesh() && can.reduce((s, x) => s + x.max, 0) < runCount()) return 'Запуски обмениваются данными и должны идти одновременно, а столько места нет ни на каких устройствах.';
  if (!placement().some((x) => x.slots)) return 'Устройства заняты: задача подождёт в очереди.';
  return '';
}
const canMesh = () => ['sweep', 'files', 'each'].includes(draft.scenario) && !isWasm() && mergeOf() !== 'separate';

/* Page */
const codeKey = () => draft.lang + ':' + draft.scenario;
const codeText = () => draft.code[codeKey()] ?? codeLangs[draft.lang][2][draft.scenario] ?? '';
const opt = (v, t, cur) => `<option value="${esc(v)}" ${String(v) === String(cur) ? 'selected' : ''}>${esc(t)}</option>`;
const tabsRow = (name, list, cur, label) =>
  `<div class="pills" role="radiogroup" aria-label="${label}">${list.map(([k, t]) => `<label><input type="radio" name="${name}" value="${k}" ${k === cur ? 'checked' : ''}>${t}</label>`).join('')}</div>`;

function renderNew(force = false) {
  const s = location.hash.slice(1).split('/')[1] || '';
  if (scenarios[s] && draft.scenario !== s) {
    draft.scenario = s;
    draft.merge = '';
    force = true;
  }
  if (!s && draft.scenario && !force) draft.scenario = '';
  if (!s) draft.scenario = '';
  const box = $('newBody');
  const kind = draft.scenario || 'choose';
  if (!force && box.dataset.kind === kind) {
    if (draft.scenario) renderPlan();
    return;
  }
  box.dataset.kind = kind;
  if (!draft.scenario) return chooseScenario(box);
  box.innerHTML = `<div class="nt"><form id="ntForm" class="ntForm" novalidate>${ntSections()}</form><aside class="ntPlan" aria-label="Как выполнится задача"><h2>Как это выполнится</h2><div id="ntPlan"></div>
<label class="ntName">Название<input id="ntName" maxlength="120" value="${esc(draft.name)}" autocomplete="off"></label>
<p id="ntState" class="ntState" role="status"></p>
<button type="submit" form="ntForm" class="primary wide" id="ntGo">${icon('play', 16)}Запустить</button><p class="error" id="ntError" role="alert"></p></aside></div>`;
  bindNew();
  renderPlan();
}

function chooseScenario(box) {
  const own = role !== 'tenant' || data.Account?.Quota?.Programs;
  const recent = data.Jobs.filter((j) => j.State !== 'pending' && !['build', 'fetch'].includes(j.Kind)).slice(-6).reverse();
  box.innerHTML = `<div class="scen">${Object.entries(scenarios)
    .map(([k, [ic, t, text]]) => `<a class="scenCard" href="#new/${k}"><span class="ic">${icon(ic, 22)}</span><b>${t}</b><small>${text}</small></a>`)
    .join('')}</div>${
    own
      ? `<section class="block"><div class="head"><h2>Готовые примеры</h2></div><div class="quick">${examples.map(([t, d], i) => `<button type="button" data-ntexample="${i}"><b>${t}</b><small>${d}</small></button>`).join('')}</div></section>`
      : ''
  }${
    recent.length
      ? `<section class="block"><div class="head"><h2>Повторить с изменениями</h2></div><div class="quick">${recent.map((j) => `<button type="button" data-ntedit="${j.ID}"><b>${esc(jobName(j))}</b><small>${states[j.State]}, ${ago(j.Finished || j.Created)}</small></button>`).join('')}</div></section>`
      : ''
  }`;
}

function ntSections() {
  const s = draft.scenario;
  const cols = {
    run: [[sectProgram], [sectInput, sectSize]],
    files: [[sectFiles, sectProgram], [sectMerge, sectSize]],
    each: [[sectFiles, sectProgram], [sectMerge, sectSize]],
    sweep: [[sectValues, sectProgram], [sectMerge, sectSize]],
    search: [[sectSearch], [sectFiles]],
    check: [[sectCheck], [sectCheckExact]],
  }[s];
  let n = 0;
  return `<p class="ntBack"><a href="#new">${icon('undo', 16)}Другое действие</a><b>${scenarios[s][1]}</b></p>
<div class="ntCols">${cols
    .map(
      (list) =>
        `<div class="ntCol">${list
          .map((f) => {
            const [title, hint, html] = f();
            return `<section class="ntSect"><h2><span class="n">${++n}</span>${title}</h2>${hint ? `<p class="hint">${hint}</p>` : ''}<div class="grid">${html}</div></section>`;
          })
          .join('')}</div>`,
    )
    .join('')}</div>${sectMore()}`;
}

// extras: libraries and files that go with the program.
function programExtras() {
  const att = attachedFiles().map((id) => storageInputs().find((x) => x.ID === id));
  return `${isPython() ? `<label>Библиотеки Python<input id="ntPackages" data-d="packages" value="${esc(draft.packages)}" placeholder="Например: numpy pandas==2.2.*" autocomplete="off" spellcheck="false"></label><p class="hint">Установятся на устройстве один раз и останутся для следующих запусков.${draft.prog === 'upload' ? ' Слово <code>requirements.txt</code> возьмёт список из архива.' : ''}</p>` : ''}${
    canAttach()
      ? `<div class="attach"><span class="lab">Файлы рядом с программой</span><div class="chipsRow">${att.map((x) => `<span class="fileChip">${icon(x.folder ? 'folder' : 'file', 14)}${esc(baseName(x.Name))}<small>${size(x.Size)}</small><button type="button" data-ntdetach="${esc(x.ID)}" aria-label="Убрать ${esc(x.Name)}">${icon('close', 12)}</button></span>`).join('')}
<button type="button" class="ghost" data-ntattach>${icon('plus', 16)}Из хранилища</button><label class="button ghost">${icon('upload', 16)}С компьютера<input type="file" multiple hidden id="ntAttachUp"></label></div><p class="hint">Модель, таблица, картинки: то, что нужно ${isMany() ? 'каждому запуску' : 'программе'}. ${draft.prog === 'image' ? 'В контейнере лежат в папке <code>/input</code>.' : draft.prog === 'code' ? 'Открываются по имени, как обычные файлы рядом со скриптом.' : 'Папка с ними указана в переменной <code>CLUSTER_FILES</code>.'}</p></div>`
      : ''
  }`;
}

function sectProgram() {
  const quota = role === 'tenant' ? data.Account?.Quota : null;
  const own = !quota || quota.Programs;
  const list = Object.entries(programKinds).filter(([k]) => own || k === 'local');
  if (!list.some(([k]) => k === draft.prog)) draft.prog = list[0][0];
  const profiles = [...new Set(data.Nodes.flatMap((n) => n.Profiles || []))].sort();
  if (!profiles.includes(draft.profile)) draft.profile = profiles[0] || '';
  const value = { sweep: 'значение запуска', files: 'часть файла', each: 'имя своего файла' }[draft.scenario] || 'входные данные';
  const io = `Программа читает ${value} из стандартного ввода (stdin) и печатает результат. Файлы, сохранённые в папку из переменной <code>CLUSTER_OUTPUT</code>, попадут в хранилище.`;
  const mark = draft.scenario === 'sweep' ? ' Значение можно подставить в команду: <code>{input}</code> целиком, <code>{1}</code>, <code>{2}</code> по столбцам.' : draft.scenario === 'each' ? ' Имя файла можно подставить в команду: <code>{input}</code>.' : '';
  const body = {
    code: () =>
      `<div class="codeBox"><div class="codeHead"><select id="ntLang" aria-label="Язык">${Object.entries(codeLangs).map(([k, [t]]) => opt(k, t, draft.lang)).join('')}</select><button type="button" class="ghost" data-ntreset>Вернуть пример</button></div><textarea id="ntCode" class="code" rows="11" spellcheck="false" autocapitalize="off" aria-label="Код программы">${esc(codeText())}</textarea></div><p class="hint">${io}</p>`,
    upload: () =>
      `<label class="filePick" id="ntDrop"><input id="ntFile" type="file" class="sr">${icon('upload', 20)}<span>${draft.file ? `<b>${esc(draft.file.name)}</b><small>${size(draft.file.size)}. Нажмите, чтобы заменить</small>` : draft.reuse ? `<b>${esc(draft.reuse.File)}</b><small>Код прошлой задачи. Нажмите, чтобы взять другой файл</small>` : '<b>Выберите файл или перетащите его сюда</b><small>Скрипт .py, .js, .sh, программа .exe, модуль .wasm или zip-архив проекта, до 32 МиБ</small>'}</span></label>
<label ${isWasm() ? 'hidden' : ''}>Команда запуска<input id="ntCommand" data-d="command" value="${esc(draft.command)}" placeholder="${{ sweep: 'Например: python main.py --lr {1} --batch {2}', each: 'Например: python main.py {input}' }[draft.scenario] || 'Например: python main.py'}" autocomplete="off" spellcheck="false"></label><p class="hint">Для одиночного скрипта команда не нужна. ${io}${mark}</p>`,
    image: () =>
      `<label>Образ<input id="ntImage" data-d="image" value="${esc(draft.image)}" placeholder="Например: python:3.13-slim" autocomplete="off" spellcheck="false"></label><label>Команда<input id="ntImageCmd" data-d="imageCmd" value="${esc(draft.imageCmd)}" placeholder="${{ sweep: 'Например: python -c &quot;print({input}**2)&quot;', each: 'Например: -i /input/{input} /output/{input}' }[draft.scenario] || 'Как в образе'}" autocomplete="off" spellcheck="false"></label><p class="hint">Образ загрузится из реестра на устройствах с Docker. Контейнер читает ${value} из stdin; файлы из папки <code>/output</code> сохранятся в хранилище.${mark}</p>`,
    local: () =>
      profiles.length
        ? `<label>Программа<select id="ntProfile" data-d="profile">${profiles.map((p) => opt(p, p, draft.profile)).join('')}</select></label><p class="hint">Программы установлены владельцами устройств; команда запуска задана там же.</p>`
        : `<p class="fit wait" id="ntProfile">На устройствах нет готовых программ. Их описывает файл профилей агента (параметр <code>-profiles</code>).</p>`,
  }[draft.prog]();
  return ['Программа', '', tabsRow('ntProg', list, draft.prog, 'Откуда взять программу') + body + programExtras()];
}

function sectInput() {
  const recent = data.Jobs.filter((j) => j.State !== 'failed' && j.State !== 'cancelled').slice(-50).reverse();
  const body = {
    none: '',
    text: `<textarea id="ntText" data-d="text" rows="5" aria-label="Входные данные" placeholder="Этот текст программа прочитает из stdin">${esc(draft.text)}</textarea>`,
    prev: `<label>Задача<select id="ntPrev" data-d="prev"><option value="">Выберите</option>${recent.map((j) => opt(j.ID, `${jobName(j)} (${states[j.State].toLowerCase()})`, draft.prev)).join('')}</select></label><p class="hint">Запуск начнётся, когда она завершится, и получит её результат.</p>`,
  }[draft.input];
  return ['Входные данные', '', tabsRow('ntInput', [['none', 'Не нужны'], ['text', 'Текст'], ['prev', 'Результат другой задачи']], draft.input, 'Входные данные') + body + `<p class="hint">Файлы для программы приложите в первом разделе.</p>`];
}

function sectFiles() {
  if (draft.scenario === 'search' && draft.searchIn === 'text')
    return ['Где искать', '', searchTabs() + `<textarea id="ntText" data-d="text" rows="6" aria-label="Текст" placeholder="Вставьте текст">${esc(draft.text)}</textarea>`];
  const list = storageInputs();
  const title = { search: 'Где искать', each: 'Папка с файлами' }[draft.scenario] || 'Что обработать';
  const top = draft.scenario === 'search' ? searchTabs() : '';
  if (!list.length) return [title, '', `${top}<div class="fit wait" id="ntPick">В хранилище пока нет файлов. <a href="#storage">Загрузите их в хранилище</a> и вернитесь: введённое здесь сохранится.</div>`];
  return [
    title,
    { files: 'Файл режется по концам строк: подходит для текста, журналов, CSV и JSONL.', each: 'Файлы не режутся: каждый запуск получает один файл целиком.' }[draft.scenario] || '',
    `${top}<div class="picker" id="ntPick"><input type="search" id="ntPickQ" placeholder="Найти файл или папку" aria-label="Найти файл или папку" autocomplete="off"><div class="pickList" id="ntPickList" role="radiogroup" aria-label="Файлы">${pickRows('')}</div></div>`,
  ];
}
const searchTabs = () => tabsRow('ntWhere', [['files', 'В файлах хранилища'], ['text', 'Во вставленном тексте']], draft.searchIn, 'Где искать');
function pickRows(q) {
  q = q.trim().toLowerCase();
  const all = storageInputs().filter((x) => !q || x.Name.toLowerCase().includes(q));
  const cur = all.findIndex((x) => x.ID === draft.dataset);
  if (cur > 0) all.unshift(...all.splice(cur, 1));
  return (
    all
      .slice(0, 100)
      .map(
        (x) =>
          `<label class="pickRow"><input type="radio" name="ntDataset" value="${esc(x.ID)}" ${x.ID === draft.dataset ? 'checked' : ''}>${icon(x.folder ? 'folder' : 'file', 16)}<span>${esc(x.Name)}</span><small>${x.folder ? count(x.Files, 'файл', 'файла', 'файлов') + ', ' : ''}${size(x.Size)}</small></label>`,
      )
      .join('') || '<p class="quiet">Ничего не найдено.</p>'
  );
}

function sectValues() {
  const list = draft.values === 'list';
  return [
    'Значения',
    'На каждое значение приходится отдельный запуск.',
    tabsRow('ntValues', [['list', 'Список'], ['range', 'Числа по порядку']], draft.values, 'Значения') +
      (list
        ? `<label class="button ghost fit">${icon('upload', 16)}Взять из файла<input type="file" accept=".txt,.csv,.tsv" hidden id="ntListFile"></label><textarea id="ntList" data-d="list" rows="6" aria-label="Список значений" placeholder="По одному запуску в строке. Несколько параметров разделяйте точкой с запятой:&#10;0.1; 32&#10;0.01; 64">${esc(draft.list)}</textarea>`
        : `<div class="cols"><label>От<input id="ntFrom" data-d="from" type="number" value="${draft.from}"></label><label>До<input id="ntTo" data-d="to" type="number" value="${draft.to}"></label><label>Шаг<input id="ntStep" data-d="step" type="number" min="1" value="${draft.step}"></label></div>`),
  ];
}

function sectMerge() {
  const list = Object.entries(mergeCards).filter(([k]) => k !== 'separate' || draft.scenario === 'sweep');
  return [
    'Что сделать с результатами',
    '',
    `<div class="mergeCards" role="radiogroup" aria-label="Объединение">${list
      .map(([k, [t, ex, d]]) => `<label title="${d}"><input type="radio" name="ntMerge" value="${k}" ${mergeOf() === k ? 'checked' : ''}><span><b>${t}</b><code>${esc(ex)}</code><small>${d}</small></span></label>`)
      .join('')}</div>`,
  ];
}

const timeUnits = { 60: 'мин', 3600: 'ч', 86400: 'дн' };
const timeUnit = (s) => (s % 86400 === 0 ? 86400 : s % 3600 === 0 ? 3600 : 60);
function sectSize() {
  const quota = role === 'tenant' ? data.Account?.Quota : null;
  const gpus = [...new Set(data.Nodes.filter((n) => n.GPU).map((n) => n.GPU + (n.GPUMiB ? ', ' + mib(n.GPUMiB) : '')))];
  const gpuOK = !quota || quota.GPU;
  const u = timeUnit(+draft.timeout);
  return [
    isMany() ? 'Ресурсы одного запуска' : 'Ресурсы',
    '',
    `<div class="pills" id="ntSize" role="radiogroup" aria-label="Готовые размеры">${Object.entries(sizes)
      .map(([k, [t, c, m]]) => `<label title="${c} CPU, ${mib(m)}"><input type="radio" name="ntSize" value="${k}" ${draft.size === k ? 'checked' : ''}>${t}</label>`)
      .join('')}<label><input type="radio" name="ntSize" value="custom" ${draft.size === 'custom' ? 'checked' : ''}>Своя</label></div>
<div class="resGrid"><label>Процессор<span class="unitInput"><input id="ntCPU" data-d="cpu" type="number" min="1" max="4096" value="${draft.cpu}" ${isWasm() ? 'disabled' : ''}><span>CPU</span></span></label>
<label>Память<span class="unitInput"><input id="ntMem" data-gib="mem" type="number" min="0.125" step="0.125" value="${+(draft.mem / 1024).toFixed(3)}"><span>ГиБ</span></span></label>
<label>Диск для временных файлов<span class="unitInput"><input id="ntDisk" data-d="disk" type="number" min="0" step="0.5" value="${draft.disk}"><span>ГиБ</span></span></label>
<label>Не дольше<span class="unitInput"><input id="ntTimeout" type="number" min="1" value="${draft.timeout / u}"><select id="ntTimeUnit" aria-label="Единица времени">${Object.entries(timeUnits).map(([v, t]) => opt(v, t, u)).join('')}</select></span></label>
<label>Видеокарта<select id="ntGPU" ${gpuOK && !isWasm() ? '' : 'disabled'}>${opt('none', 'Не нужна', draft.gpuMode)}${opt('part', 'Часть видеопамяти', draft.gpuMode)}${opt('whole', 'Вся карта', draft.gpuMode)}</select></label>
<label class="${draft.gpuMode === 'part' ? '' : 'dim'}">Видеопамять<span class="unitInput"><input id="ntVRAM" data-d="vram" type="number" min="0.5" step="0.5" value="${draft.gpuMode === 'part' ? draft.vram : ''}" placeholder="${draft.gpuMode === 'whole' ? 'вся' : 'нет'}" ${draft.gpuMode === 'part' ? '' : 'disabled'}><span>ГиБ</span></span></label></div>
<p class="hint">${!gpuOK ? 'Видеокарта не входит в ваши лимиты.' : gpus.length ? `Видеокарты в кластере: ${esc(gpus.join('; '))}.` : 'Сейчас в кластере нет устройств с разрешённой видеокартой NVIDIA.'}${draft.gpuMode === 'part' ? ' Несколько задач разделят карту, пока хватает её памяти.' : ''}</p>`,
  ];
}

function sectSearch() {
  return [
    'Что найти',
    '',
    `<label>Текст<input id="ntPattern" data-d="pattern" maxlength="1024" value="${esc(draft.pattern)}" placeholder="Например: ERROR" autocomplete="off" spellcheck="false"></label>${tabsRow('ntCount', [['lines', 'Считать строки с этим текстом'], ['matches', 'Считать все вхождения']], draft.count, 'Что считать')}<p class="hint">Регистр букв учитывается.</p>`,
  ];
}
const checkLevels = { quick: ['Быстрая', 2e8], normal: ['Обычная', 2e9], long: ['Нагрузочная', 1e10], custom: ['Своя', 0] };
const checkSteps = () => (draft.level === 'custom' ? +draft.steps || 2e9 : checkLevels[draft.level][1]);
function sectCheck() {
  return ['Насколько подробно', '', tabsRow('ntLevel', Object.entries(checkLevels).map(([k, [t]]) => [k, t]), draft.level, 'Проверка') + '<p class="hint">Все устройства, где есть место, посчитают свою долю числа π. Правильный ответ: 3,14159… Быстрая занимает секунды, нагрузочная загружает процессоры на несколько минут.</p>'];
}
function sectCheckExact() {
  return ['Объём расчёта', '', `<div class="resGrid"><label>Шагов<input id="ntSteps" type="number" min="2" max="10000000000" value="${checkSteps()}"></label><label>Частей<input data-d="parts" type="number" min="2" max="${maxRuns}" value="${draft.parts}" placeholder="Автоматически"></label></div><p class="hint">Чем больше частей, тем ровнее нагрузка между быстрыми и медленными устройствами.</p>`];
}

function sectMore() {
  const recent = data.Jobs.filter((j) => ['pending', 'running', 'done'].includes(j.State)).slice(-50).reverse();
  const labelsAll = [...new Set(data.Nodes.flatMap((n) => n.Labels || []))].sort();
  const d = draft,
    many = isMany(),
    prog = hasProgram(),
    parts = many && d.scenario !== 'check' && d.scenario !== 'search';
  const group = (t, html) => (html ? `<fieldset><legend>${t}</legend><div class="grid">${html}</div></fieldset>` : '');
  return `<section class="ntSect ntMore" id="ntMore"><h2>Дополнительно</h2><div class="ntGroups">
${group('Где выполнять', `<label>Устройство<select data-d="target"><option value="">Любое подходящее</option>${data.Nodes.map((n) => opt(n.Name, n.Name, d.target)).join('')}${d.target && !data.Nodes.some((n) => n.Name === d.target) ? opt(d.target, d.target + ' (не в сети)', d.target) : ''}</select></label><label>Метки устройств<input data-d="labels" value="${esc(d.labels)}" list="ntLabels" placeholder="${esc(labelsAll.join(', ') || 'Например: ssd')}" autocomplete="off"></label><datalist id="ntLabels">${labelsAll.map((l) => `<option value="${esc(l)}">`).join('')}</datalist>${many ? `<label>Одновременных запусков, не больше<input data-d="conc" type="number" min="1" max="${maxRuns}" value="${d.conc}" placeholder="Сколько поместится"></label>` : ''}`)}
${group('Когда', `<label>После задачи<select data-d="after"><option value="">Сразу</option>${recent.map((j) => opt(j.ID, `${jobName(j)} (${states[j.State].toLowerCase()})`, d.after)).join('')}</select></label>
<label>Повторять<select id="ntCronPreset">${[['', 'Не повторять'], ['*/15 * * * *', 'Каждые 15 минут'], ['0 * * * *', 'Каждый час'], ['0 3 * * *', 'Каждый день в 3:00'], ['0 9 * * 1-5', 'По будням в 9:00'], ['0 0 * * 0', 'Каждое воскресенье'], ...(d.cron && !['*/15 * * * *', '0 * * * *', '0 3 * * *', '0 9 * * 1-5', '0 0 * * 0'].includes(d.cron) ? [[d.cron, 'Своё расписание']] : [])].map(([v, t]) => opt(v, t, d.cron)).join('')}</select></label><label>Своё расписание cron<input id="ntCron" data-d="cron" value="${esc(d.cron)}" placeholder="0 3 * * *" autocomplete="off" spellcheck="false"></label>
<label>Приоритет, от −10 до 10<input data-d="priority" type="number" min="-10" max="10" value="${d.priority}"></label>`)}
${group('Ошибки и уведомления', `<label>Повторов при ошибке<input data-d="retries" type="number" min="0" max="10" value="${d.retries}"></label>${parts ? `<label class="check"><input type="checkbox" data-d="keepGoing" ${d.keepGoing ? 'checked' : ''}>Продолжать, если часть запусков не удалась</label><label class="check"><input type="checkbox" data-d="spec" ${d.spec ? 'checked' : ''}>Дублировать отстающие запуски на свободных устройствах</label>` : ''}<label>Сообщить о завершении на адрес<input data-d="notify" type="url" value="${esc(d.notify)}" placeholder="https://…" autocomplete="off"></label>`)}
${prog ? group('Данные программы', `${d.prog !== 'local' ? `<label>Переменные окружения<textarea data-d="env" rows="3" placeholder="KEY=значение, по одной в строке">${esc(d.env)}</textarea></label>` : ''}<label>Папка для файлов результата<input data-d="outDir" value="${esc(d.outDir)}" placeholder="По имени задачи" autocomplete="off"></label>${parts ? `<label class="check" id="ntMesh"><input type="checkbox" data-d="mesh" ${d.mesh ? 'checked' : ''}><span>Запуски обмениваются данными <small class="muted">класс Mesh из orbita.py, все стартуют вместе</small></span></label>` : ''}`) : ''}
</div></section>`;
}

/* The panel on the right */
function renderPlan() {
  const box = $('ntPlan');
  if (!box) return;
  const n = runCount(),
    { cpu, mem } = need(),
    list = placement(),
    bad = problem();
  const slots = list.reduce((s, x) => s + x.slots, 0);
  const now = Math.min(n, +draft.conc || Infinity, slots);
  const src = usesFiles() ? picked() : null;
  const dots = Math.min(n, 96);
  let left = now;
  const devs = list
    .slice()
    .sort((a, b) => b.slots - a.slots || b.max - a.max)
    .map((x) => {
      const take = Math.min(x.slots, left);
      left -= take;
      return `<li class="${x.max ? '' : 'off'}"><i class="dot ${x.max ? nodeState(x.n) : 'paused'}"></i><span>${esc(x.n.Name)}</span><small>${x.why || (x.slots ? (isMany() ? !n ? `есть место для ${x.slots}` : `сейчас ${count(take || 0, 'запуск', 'запуска', 'запусков')}` : 'может начать сразу') : 'занято, подождёт')}</small></li>`;
    })
    .join('');
  const runs = isMany()
    ? `${n ? `<div class="dots" aria-hidden="true">${Array.from({ length: dots }, (_, i) => `<i class="${i < now ? 'on' : ''}"></i>`).join('')}</div>` : ''}<b>${n ? count(n, 'запуск', 'запуска', 'запусков') : 'Запусков пока нет'}</b><small>${cpu} CPU и ${mib(mem)}${wantsGPU() ? `, видеокарта ${vramMiB() ? mib(vramMiB()) : 'целиком'}` : ''} каждому${n > now && now ? `; одновременно ${now}, остальные по очереди` : ''}</small>`
    : `<b>Один запуск</b><small>${cpu} CPU, ${mib(mem)}${wantsGPU() ? `, видеокарта ${vramMiB() ? mib(vramMiB()) : 'целиком'}` : ''}</small>`;
  const out = draft.scenario === 'check' ? 'Число π' : draft.scenario === 'search' ? (draft.count === 'matches' ? 'Число вхождений' : 'Число строк') : !isMany() ? 'Вывод программы' : { sum: 'Сумма чисел', lines: 'Общий текст', json: 'Список JSON', separate: 'Результат у каждой задачи' }[mergeOf()];
  put(
    box,
    `<ol class="flow">
${src ? `<li><span class="lbl2">Данные</span><b>${esc(baseName(src.Name))}</b><small>${src.folder ? count(src.Files, 'файл', 'файла', 'файлов') + ', ' : ''}${size(src.Size)}</small></li>` : ''}
<li><span class="lbl2">Запуски</span>${runs}</li>
<li><span class="lbl2">Устройства</span>${devs ? `<ul class="planDevs">${devs}</ul>` : '<small>Не подключены. <button type="button" class="link" data-pair>Подключить устройство</button></small>'}</li>
<li><span class="lbl2">Результат</span><b>${out}</b>${draft.after || (draft.scenario === 'run' && draft.input === 'prev') ? '<small>начнётся после выбранной задачи</small>' : ''}${draft.cron ? '<small>повторяется по расписанию</small>' : ''}</li></ol>`,
  );
  $('ntName').placeholder = defaultName();
  const wait = bad ? '' : waiting();
  $('ntState').className = 'ntState ' + (bad || wait ? 'wait' : 'ok');
  put($('ntState'), bad ? (bad[1] ? `<button type="button" class="link" data-ntfix="${bad[1]}">${esc(bad[0])}</button>` : esc(bad[0])) : wait || 'Всё готово, запуск начнётся сразу.');
}
function defaultName() {
  const d = draft;
  if (d.scenario === 'check') return 'Проверка кластера';
  if (d.scenario === 'search') return d.pattern ? `Поиск «${d.pattern.slice(0, 60)}»` : 'Поиск текста';
  const p = { code: 'Скрипт ' + codeLangs[d.lang][0], upload: d.file?.name || d.reuse?.File || 'Программа', image: d.image || 'Контейнер', local: d.profile || 'Программа' }[d.prog];
  if (usesFiles() && picked()) return `${p}: ${baseName(picked().Name)}`;
  return p;
}

/* Events of the page */
const radioFields = { ntProg: 'prog', ntInput: 'input', ntWhere: 'searchIn', ntValues: 'values', ntMerge: 'merge', ntSize: 'size', ntCount: 'count', ntLevel: 'level', ntDataset: 'dataset' };
const redraws = new Set(['ntProg', 'ntInput', 'ntWhere', 'ntValues', 'ntSize']);
function redrawNew() {
  const y = scrollY,
    f = document.activeElement,
    sel = f?.name ? `[name="${f.name}"]:checked` : f?.id ? '#' + f.id : '';
  renderNew(true);
  scrollTo(0, y);
  if (sel) document.querySelector(sel)?.focus({ preventScroll: true });
}
function bindNew() {
  const f = $('ntForm');
  f.addEventListener('input', (e) => {
    const t = e.target;
    if (t.id === 'ntPickQ') return void ($('ntPickList').innerHTML = pickRows(t.value));
    if (t.id === 'ntCode') draft.code[codeKey()] = t.value;
    if (t.dataset.d) draft[t.dataset.d] = t.type === 'checkbox' ? t.checked : t.value;
    if (t.dataset.gib) draft[t.dataset.gib] = Math.max(128, Math.round((+t.value || 0) * 1024));
    if (t.dataset.d === 'cpu' || t.dataset.gib === 'mem') {
      // The presets follow the exact numbers.
      draft.size = Object.keys(sizes).find((k) => sizes[k][1] === +draft.cpu && sizes[k][2] === +draft.mem) || 'custom';
      f.querySelector(`[name=ntSize][value=${draft.size}]`).checked = true;
    }
    if (t.id === 'ntTimeout' || t.id === 'ntTimeUnit') draft.timeout = Math.max(1, +$('ntTimeout').value || 1) * +$('ntTimeUnit').value;
    if (t.id === 'ntSteps') Object.assign(draft, { level: 'custom', steps: +t.value }), (f.querySelector('[name=ntLevel][value=custom]').checked = true);
    if (t.name === 'ntLevel') Object.assign(draft, { level: t.value }), ($('ntSteps').value = checkSteps());
    if (radioFields[t.name]) {
      draft[radioFields[t.name]] = t.value;
      if (t.name === 'ntSize' && sizes[t.value]) [, draft.cpu, draft.mem] = sizes[t.value];
      if (redraws.has(t.name)) return redrawNew();
    }
    if (t.id === 'ntLang') return (draft.lang = t.value), redrawNew();
    if (t.id === 'ntGPU') return (draft.gpuMode = t.value), redrawNew(), draft.gpuMode === 'part' && $('ntVRAM').focus();
    if (t.id === 'ntCronPreset') $('ntCron').value = draft.cron = t.value;
    renderPlan();
  });
  $('ntListFile')?.addEventListener('change', async (e) => {
    draft.list = (await e.target.files[0].text()).trim();
    redrawNew();
  });
  $('ntAttachUp')?.addEventListener('change', async (e) => {
    try {
      for (const file of e.target.files) {
        toast(`Загрузка ${file.name}…`);
        const res = await fetch('/storage/upload?' + new URLSearchParams({ name: 'Файлы задач/' + file.name }), { method: 'POST', headers: { Authorization: 'Bearer ' + key }, body: file });
        if (!res.ok) throw Error((await res.text()).slice(0, 300));
        const f = await res.json();
        // The list of files arrives with the next update.
        if (!data.Storage.Files.some((x) => x.ID === f.ID)) data.Storage.Files.push({ ID: f.ID, Name: f.Name, Size: f.Size, Chunks: f.Chunks?.length || 0, Created: f.Created });
        draft.attach.push(f.ID);
      }
      toast('Файлы приложены');
    } catch (err) {
      fail(err);
    }
    redrawNew();
  });
  $('ntFile')?.addEventListener('change', (e) => takeFile(e.target.files[0]));
  $('ntCode')?.addEventListener('keydown', (e) => {
    // Tab indents; Escape first lets the keyboard leave the field.
    if (e.key === 'Escape') e.target.dataset.leave = 1;
    if (e.key !== 'Tab' || e.shiftKey || e.target.dataset.leave) return void (e.key !== 'Escape' && delete e.target.dataset.leave);
    e.preventDefault();
    e.target.setRangeText('    ', e.target.selectionStart, e.target.selectionEnd, 'end');
    draft.code[codeKey()] = e.target.value;
  });
  const drop = $('ntDrop');
  if (drop) {
    drop.ondragover = (e) => (e.preventDefault(), drop.classList.add('over'));
    drop.ondragleave = () => drop.classList.remove('over');
    drop.ondrop = (e) => (e.preventDefault(), takeFile(e.dataTransfer.files[0]));
  }
  f.onsubmit = submitNew;
}
function takeFile(file) {
  if (!file) return;
  draft.file = file;
  draft.reuse = null;
  redrawNew();
}
document.addEventListener('input', (e) => {
  if (e.target.id === 'ntName') draft.name = e.target.value;
});
document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-ntreset],[data-ntfix],[data-ntedit],[data-ntexample],[data-ntattach],[data-ntdetach]');
  if (!b) return;
  e.preventDefault();
  try {
    if (b.dataset.ntreset !== undefined) {
      delete draft.code[codeKey()];
      redrawNew();
    }
    if (b.dataset.ntexample) {
      const [name, , set] = examples[+b.dataset.ntexample];
      draft = { ...freshDraft(), name, ...structuredClone(set) };
      go('new/' + draft.scenario);
    }
    if (b.dataset.ntdetach) {
      draft.attach = draft.attach.filter((x) => x !== b.dataset.ntdetach);
      redrawNew();
    }
    if (b.dataset.ntattach !== undefined) attachDialog();
    if (b.dataset.ntfix) showField(b.dataset.ntfix);
    if (b.dataset.ntedit) await editJob(b.dataset.ntedit);
  } catch (err) {
    fail(err);
  }
});
function attachDialog() {
  const list = storageInputs();
  formModal(
    'Файлы из хранилища',
    `<form class="grid"><div class="picker"><input type="search" id="atQ" placeholder="Найти файл или папку" aria-label="Найти" autocomplete="off"><div class="pickList" id="atList"></div></div><div class="actions"><button class="primary">Приложить</button></div></form>`,
    async () => {
      draft.attach = [...chosen];
      closeLayer($('modal'));
      redrawNew();
    },
  );
  const chosen = new Set(draft.attach);
  const paint = () => {
    const q = $('atQ').value.trim().toLowerCase();
    $('atList').innerHTML =
      list
        .filter((x) => !q || x.Name.toLowerCase().includes(q))
        .slice(0, 100)
        .map((x) => `<label class="pickRow"><input type="checkbox" value="${esc(x.ID)}" ${chosen.has(x.ID) ? 'checked' : ''}>${icon(x.folder ? 'folder' : 'file', 16)}<span>${esc(x.Name)}</span><small>${size(x.Size)}</small></label>`)
        .join('') || '<p class="quiet">Файлов не найдено.</p>';
  };
  $('atQ').oninput = paint;
  $('atList').onchange = (e) => (e.target.checked ? chosen.add(e.target.value) : chosen.delete(e.target.value));
  paint();
}
function showField(id) {
  const el = $(id);
  if (!el) return;
  el.closest('details')?.setAttribute('open', '');
  el.scrollIntoView({ block: 'center', behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' });
  (el.matches('input,textarea,select') ? el : el.querySelector('input,select,textarea'))?.focus({ preventScroll: true });
}

function envObject(text) {
  const env = {};
  for (const line of text.split(/\r?\n/)) {
    const i = line.indexOf('=');
    if (i > 0 && !line.trim().startsWith('#')) env[line.slice(0, i).trim()] = line.slice(i + 1).trim().replace(/^(["'])(.*)\1$/, '$2');
  }
  return env;
}

async function submitNew(e) {
  e.preventDefault();
  const bad = problem();
  if (bad) return showField(bad[1]);
  const d = draft,
    btn = $('ntGo'),
    { cpu, mem } = need(),
    n = runCount(),
    many = isMany();
  btn.disabled = true;
  $('ntError').textContent = '';
  try {
    const t = {
      Name: d.name.trim() || defaultName(),
      Target: d.target,
      Labels: splitLabels(),
      Timeout: +d.timeout || 600,
      Retries: +d.retries || 0,
      Priority: +d.priority || 0,
      Notify: d.notify.trim(),
      After: d.after ? [d.after] : [],
      CPU: cpu,
      MiB: mem,
    };
    if (hasProgram()) {
      Object.assign(t, { GPU: wantsGPU(), GPUMiB: vramMiB(), AttachIDs: attachedFiles(), Packages: packageList(), PerFile: d.scenario === 'each', DiskMiB: Math.round((+d.disk || 0) * 1024), OutputDir: d.outDir.trim().replace(/^\/+|\/+$/g, '') });
      const env = envObject(d.env);
      if (d.prog !== 'local' && Object.keys(env).length) t.Env = env;
      if (d.prog === 'code') {
        const [, file] = codeLangs[d.lang];
        Object.assign(t, { Kind: 'program', File: file, Command: d.lang === 'js' ? 'node ' + file : d.lang === 'sh' ? 'sh ' + file : '', Binary: await base64(new Blob([codeText().replace(/\r\n/g, '\n')])) });
      } else if (d.prog === 'upload') {
        t.Kind = isWasm() ? 'wasm' : 'program';
        if (!isWasm()) t.Command = d.command.trim();
        if (d.file) Object.assign(t, { Binary: await base64(d.file), File: d.file.name });
        else Object.assign(t, { Reuse: d.reuse.ID, File: isWasm() ? '' : d.reuse.File });
      } else if (d.prog === 'image') Object.assign(t, { Kind: 'image', Image: d.image.trim(), Args: splitArgs(d.imageCmd.trim()) });
      else Object.assign(t, { Kind: 'local', Profile: d.profile });
    }
    if (d.scenario === 'search') Object.assign(t, { Kind: 'grep', Pattern: d.pattern, Count: d.count });
    if (d.scenario === 'check') {
      const conc = Math.max(1, +d.conc || maxRuns);
      Object.assign(t, { Kind: 'pi', Steps: checkSteps(), Parts: +d.parts || 0, Mode: 'distributed', PartMiB: mem, CPU: conc, MiB: conc * mem });
    } else if (many) {
      const mesh = d.mesh && canMesh();
      const conc = mesh ? n : Math.max(1, Math.min(n, +d.conc || n));
      Object.assign(t, { Mode: 'distributed', CPU: cpu * conc, MiB: mem * conc, PartCPU: cpu, PartMiB: mem, Mesh: mesh, NoSpec: !d.spec, KeepGoing: d.scenario !== 'search' && d.keepGoing && !mesh, Merge: d.scenario === 'search' ? 'sum' : mergeOf() });
      if (usesFiles()) t.Dataset = d.dataset;
      else {
        const batch = sweepValues();
        if (mergeOf() === 'separate' || batch.length === 1) Object.assign(t, { CPU: cpu, MiB: mem, PartCPU: 0, PartMiB: 0, Merge: '', Mesh: false });
        if (batch.length === 1) Object.assign(t, { Mode: 'single', Input: batch[0] });
        else Object.assign(t, { Mode: mergeOf() === 'separate' ? 'parallel' : 'distributed', Batch: batch });
      }
    } else {
      t.Mode = 'single';
      if (d.scenario === 'search' || d.input === 'text') t.Input = d.text;
      if (d.scenario === 'run' && d.input === 'prev') t.InputFrom = d.prev;
    }
    const job = await api('submit', t);
    if (d.cron.trim()) await act('schedule', { ID: job.ID, Cron: d.cron.trim() });
    draft = freshDraft();
    toast(job.Plan ? `Запущено: ${count(job.Plan.Parts, 'часть', 'части', 'частей')}` : t.Mode === 'parallel' ? `Поставлено задач: ${t.Batch.length}` : 'Задача запущена');
    go('jobs');
    if (t.Mode !== 'parallel') openJob(job.ID).catch(() => {});
  } catch (err) {
    if ($('ntError')) $('ntError').textContent = err.message;
    else fail(err);
  } finally {
    btn.disabled = false;
  }
}
