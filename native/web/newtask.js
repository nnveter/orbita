/* New task: a page of its own. The first question is what the person wants
   to get done; only the fields that matter for it follow. The panel on the
   right shows at any moment how the task will run: how many runs, on which
   devices, and what comes out. */

const scenarios = {
  run: ['local', 'Запустить программу', 'Однократное выполнение скрипта, проекта или контейнера.'],
  files: ['storage', 'Обработать большой файл', 'Параллельная обработка частей файла с объединением результатов.'],
  each: ['image', 'Обработать каждый файл', 'Отдельный запуск для каждого файла папки.'],
  sweep: ['repeat', 'Перебрать варианты', 'Многократный запуск программы с различными параметрами.'],
  search: ['search', 'Найти текст', 'Подсчёт строк или вхождений без написания программы.'],
  check: ['pi', 'Проверить кластер', 'Расчёт числа π на всех доступных устройствах.'],
};
// Ready tasks: a starting point that runs as it is or after a small change.
const examples = [
  ['Уменьшить изображения', 'Масштабирование до 1280 пикселей', { scenario: 'each', packages: 'pillow', code: { 'py:each': "import os\nfrom PIL import Image\n\nname = input()  # имя файла этого запуска\nimg = Image.open(name)\nimg.thumbnail((1280, 1280))\n\nout = os.path.join(os.environ['CLUSTER_OUTPUT'], os.path.basename(name))\nimg.save(out)\nprint(name, img.size)\n" } }],
  ['Сжать видео', 'ffmpeg в контейнере', { scenario: 'each', prog: 'image', image: 'linuxserver/ffmpeg:latest', imageCmd: '-i /input/{input} -c:v libx264 -crf 28 /output/{input}', size: 'custom', cpu: 4, mem: 4096, timeout: 14400 }],
  ['Отчёт по таблице', 'pandas читает CSV из хранилища', { scenario: 'run', packages: 'pandas', code: { 'py:run': "import glob\nimport pandas as pd\n\n# Приложите CSV в поле «Файлы рядом с программой».\nfor name in glob.glob('*.csv'):\n    print(name)\n    print(pd.read_csv(name).describe())\n" } }],
  ['Перебор параметров модели', 'Скорость обучения и размер пакета', { scenario: 'sweep', values: 'matrix', matrix: [{ name: 'learning_rate', kind: 'list', list: '0.001, 0.01, 0.1' }, { name: 'batch_size', kind: 'range', from: 16, to: 48, step: 16 }], merge: 'table', code: { 'py:sweep': "import os\n\nlr = float(os.environ['PARAM_LEARNING_RATE'])\nbatch = int(os.environ['PARAM_BATCH_SIZE'])\n\n# Обучение модели; выведите оценку варианта.\nprint(round(1 / (1 + lr * batch), 4))\n" } }],
  ['Метод Монте-Карло', '100 независимых испытаний', { scenario: 'sweep', values: 'range', from: 1, to: 100, merge: 'sum', code: { 'py:sweep': "import random\n\nrandom.seed(int(input()))  # номер испытания\nhits = sum(random.random() ** 2 + random.random() ** 2 < 1 for _ in range(200_000))\nprint(4 * hits / 200_000 / 100)  # сумма по 100 запускам даёт число π\n" } }],
  ['Проверить видеокарту', 'Производитель, название, загрузка', { scenario: 'run', gpuMode: 'whole', gpuVendors: ['any'], code: { 'py:run': "import os, shutil, subprocess\n\nprint(\"Производитель:\", os.environ[\"CLUSTER_GPU_VENDOR\"])\nprint(\"Карта:\", os.environ[\"CLUSTER_GPU_NAMES\"], os.environ[\"CLUSTER_GPU_BUS\"])\nfor tool in ([\"nvidia-smi\"], [\"rocm-smi\"], [\"xpu-smi\", \"discovery\"]):\n    if shutil.which(tool[0]):\n        print(subprocess.run(tool, capture_output=True, text=True).stdout)\n" } }],
];
const codeLangs = {
  py: ['Python', 'main.py', { run: "import sys\n\ndata = sys.stdin.read()\nprint('Привет из кластера!', len(data))\n", files: "import sys\n\n# Каждый запуск получает свою часть файла, строки не разрываются.\ntotal = 0\nfor line in sys.stdin:\n    total += len(line.split())\nprint(total)\n", sweep: 'value = input()  # значение этого запуска\n\nprint(int(value) ** 2)\n', each: "import os\n\nname = input()  # имя файла этого запуска, сам файл находится в рабочей папке\nprint(name, os.path.getsize(name))\n\n# Готовый файл сохраните сюда:\n# os.path.join(os.environ['CLUSTER_OUTPUT'], os.path.basename(name))\n" }],
  js: ['JavaScript', 'main.js', { run: "const data = require('fs').readFileSync(0, 'utf8');\nconsole.log('Привет из кластера!', data.length);\n", files: "// Каждый запуск получает свою часть файла, строки не разрываются.\nconst text = require('fs').readFileSync(0, 'utf8');\nconsole.log(text.split(/\\s+/).filter(Boolean).length);\n", sweep: "const value = require('fs').readFileSync(0, 'utf8').trim(); // значение этого запуска\nconsole.log(Number(value) ** 2);\n", each: "const fs = require('fs');\nconst name = fs.readFileSync(0, 'utf8').trim(); // имя файла этого запуска\nconsole.log(name, fs.statSync(name).size);\n" }],
  sh: ['Shell', 'main.sh', { run: 'echo "Привет из кластера: $(hostname)"\n', files: '# Каждый запуск получает свою часть файла.\nwc -w | tr -d " "\n', sweep: 'read value  # значение этого запуска\necho $((value * value))\n', each: 'read name  # имя файла этого запуска, сам файл находится в рабочей папке\nwc -c "$name"\n' }],
  ps1: ['PowerShell', 'main.ps1', { run: '$data = [Console]::In.ReadToEnd()\nWrite-Output "Привет из кластера! $($data.Length)"\n', files: "# Каждый запуск получает свою часть файла, строки не разрываются.\n$text = [Console]::In.ReadToEnd()\nWrite-Output ($text -split '\\s+' -ne '').Count\n", sweep: '$value = [int][Console]::In.ReadLine()  # значение этого запуска\nWrite-Output ($value * $value)\n', each: '$name = [Console]::In.ReadLine()  # имя файла этого запуска, сам файл находится в рабочей папке\nWrite-Output "$name $((Get-Item -LiteralPath $name).Length)"\n' }],
  ts: ['TypeScript', 'main.ts', { run: "import { readFileSync } from 'node:fs';\n\nconst data: string = readFileSync(0, 'utf8');\nconsole.log('Привет из кластера!', data.length);\n", files: "import { readFileSync } from 'node:fs';\n\n// Каждый запуск получает свою часть файла, строки не разрываются.\nconst text: string = readFileSync(0, 'utf8');\nconsole.log(text.split(/\\s+/).filter(Boolean).length);\n", sweep: "import { readFileSync } from 'node:fs';\n\nconst value: number = Number(readFileSync(0, 'utf8')); // значение этого запуска\nconsole.log(value ** 2);\n", each: "import { readFileSync, statSync } from 'node:fs';\n\nconst name: string = readFileSync(0, 'utf8').trim(); // имя файла этого запуска\nconsole.log(name, statSync(name).size);\n" }],
  go: ['Go', 'main.go', { run: 'package main\n\nimport (\n\t"fmt"\n\t"io"\n\t"os"\n)\n\nfunc main() {\n\tdata, _ := io.ReadAll(os.Stdin)\n\tfmt.Println("Привет из кластера!", len(data))\n}\n', files: 'package main\n\nimport (\n\t"fmt"\n\t"io"\n\t"os"\n\t"strings"\n)\n\n// Каждый запуск получает свою часть файла, строки не разрываются.\nfunc main() {\n\tdata, _ := io.ReadAll(os.Stdin)\n\tfmt.Println(len(strings.Fields(string(data))))\n}\n', sweep: 'package main\n\nimport "fmt"\n\nfunc main() {\n\tvar value int // значение этого запуска\n\tfmt.Scan(&value)\n\tfmt.Println(value * value)\n}\n', each: 'package main\n\nimport (\n\t"fmt"\n\t"os"\n)\n\nfunc main() {\n\tvar name string // имя файла этого запуска\n\tfmt.Scanln(&name)\n\tinfo, err := os.Stat(name)\n\tif err != nil {\n\t\tpanic(err)\n\t}\n\tfmt.Println(name, info.Size())\n}\n' }],
  rb: ['Ruby', 'main.rb', { run: 'data = $stdin.read\nputs "Привет из кластера! #{data.length}"\n', files: '# Каждый запуск получает свою часть файла, строки не разрываются.\nputs $stdin.read.split.length\n', sweep: 'value = gets.to_i # значение этого запуска\nputs value**2\n', each: 'name = gets.chomp # имя файла этого запуска\nputs "#{name} #{File.size(name)}"\n' }],
  php: ['PHP', 'main.php', { run: "<?php\n$data = stream_get_contents(STDIN);\necho 'Привет из кластера! ', strlen($data), PHP_EOL;\n", files: "<?php\n// Каждый запуск получает свою часть файла, строки не разрываются.\n$text = stream_get_contents(STDIN);\necho count(preg_split('/\\s+/', $text, -1, PREG_SPLIT_NO_EMPTY)), PHP_EOL;\n", sweep: "<?php\n$value = (int) fgets(STDIN); // значение этого запуска\necho $value ** 2, PHP_EOL;\n", each: "<?php\n$name = trim(fgets(STDIN)); // имя файла этого запуска\necho $name, ' ', filesize($name), PHP_EOL;\n" }],
};
const sizes = { light: ['Лёгкая', 1, 512], medium: ['Средняя', 2, 2048], heavy: ['Тяжёлая', 4, 8192] };
const mergeCards = {
  sum: ['Сложить числа', '3 + 5 + 4 → 12', 'Каждый запуск выводит одно число.'],
  lines: ['Соединить текст', 'строки по порядку', 'Вывод объединяется в исходном порядке.'],
  json: ['Собрать в список', '["…", "…"]', 'Список JSON: по элементу на запуск.'],
  table: ['Собрать таблицу', 'параметры → результат', 'CSV: параметры и результат каждого запуска.'],
  separate: ['Оставить отдельными', 'своя задача на каждый', 'Результаты не объединяются.'],
};
const maxRuns = () => data.Settings?.Limits?.Queue || 1e6; // as many as the queue holds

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

// draft is the task being composed; it survives a visit to another section
// and a reload of the page.
const freshDraft = () => ({
  scenario: '',
  prog: 'code',
  lang: 'py',
  code: {},
  file: null, // File chosen on this computer
  lostFile: '', // name of a file to choose again after a reload
  module: null, // { Module, File, Size } a program kept by Main
  command: '',
  folder: '',
  image: '',
  imageCmd: '',
  profile: '',
  repo: '',
  ref: '',
  sha: '',
  gitToken: '',
  input: 'none',
  text: '',
  prev: '',
  dataset: '',
  values: 'list',
  list: '',
  from: 1,
  to: 100,
  step: 1,
  matrix: [{ name: 'learning_rate', kind: 'list', list: '0.001, 0.01, 0.1' }, { name: 'batch_size', kind: 'list', list: '16, 32, 64' }],
  searchIn: 'files',
  pattern: '',
  count: 'lines',
  merge: '',
  size: 'light',
  cpu: 1,
  mem: 512,
  gpuMode: 'none', // none, whole or part
  vram: 4, // GiB
  gpuCount: 1,
  gpuModel: '',
  gpuIndex: '',
  gpuVendors: [], // makers of cards; empty: as the description says nothing
  packages: '',
  setup: '',
  tools: '',
  secrets: [], // { env, name }
  mounts: [], // { folder, write, mode }
  attach: [], // IDs of stored files and folders
  timeout: 600,
  level: 'normal',
  name: '',
  target: '',
  labels: '',
  after: [],
  cron: '',
  zone: '',
  overlap: '',
  later: false,
  priority: 0,
  retries: 0,
  retryOn: [],
  retryDelay: 0,
  checkpoints: false,
  project: '',
  conc: '',
  keepGoing: true,
  steps: '',
  parts: '',
  disk: 0,
  env: '',
  lostEnv: [], // names of secret-looking values that were not kept
  outDir: '',
  notify: '',
  dataOnly: false,
  spec: true,
  mesh: false,
  trial: 1,
  rest: null, // the description it came from, with what the form does not show
  tpl: null, // { ID, Version, Name } the template being changed
});
let draft = freshDraft();
let plan = null, // the last answer of Main about the draft
  planErr = [];

/* Drafts: kept in this browser, without secrets */
const draftKey = () => 'orbita.drafts.' + (me().ID || 'owner');
const secretish = /pass|secret|token|key|pwd|credential|auth|private/i;
const readDrafts = () => {
  try {
    return JSON.parse(localStorage.getItem(draftKey())) || {};
  } catch {
    return {};
  }
};
const writeDrafts = (d) => {
  try {
    localStorage.setItem(draftKey(), JSON.stringify(d));
  } catch {
    toast('Черновик не сохранён: хранилище браузера заполнено');
  }
};
function storable(d) {
  const x = { ...d, file: null, lostFile: d.file?.name || d.lostFile };
  const lost = new Set(d.lostEnv);
  x.env = String(d.env || '')
    .split('\n')
    .filter((line) => {
      const i = line.indexOf('=');
      const hide = i > 0 && secretish.test(line.slice(0, i)) && line.slice(i + 1).trim();
      if (hide) lost.add(line.slice(0, i).trim());
      return !hide;
    })
    .join('\n');
  if (x.rest) {
    x.rest = structuredClone(x.rest);
    if (x.rest.task?.environment) delete x.rest.task.environment.env;
    if (x.rest.task?.program) delete x.rest.task.program.code;
  }
  x.lostEnv = [...lost];
  return x;
}
let draftTimer;
function saveDrafts() {
  clearTimeout(draftTimer);
  draftTimer = setTimeout(() => {
    const all = readDrafts();
    if (draft.scenario && touched()) all.current = { at: Date.now(), draft: storable(draft) };
    else delete all.current;
    if (cfg.text && cfg.text !== cfgStart && !secretish.test(cfg.text.match(/^\s*env(ironment)?:[\s\S]*$/m)?.[0].match(/^\s+\w*(pass|token|secret)\w*:.+$/im)?.[0] || '')) all.config = { at: Date.now(), text: cfg.text, format: cfg.format, tpl: cfg.tpl };
    writeDrafts(all);
    const s = $('ntSaved');
    if (s) s.textContent = all.current ? 'Черновик сохранён в браузере' : '';
  }, 400);
}
const touched = () => {
  const a = freshDraft();
  return Object.keys(a).some((k) => !['scenario', 'rest', 'trial', 'zone', 'profile'].includes(k) && JSON.stringify(draft[k]) !== JSON.stringify(a[k]));
};
function restoreDrafts() {
  const all = readDrafts();
  if (all.current && !draft.scenario) draft = { ...freshDraft(), ...all.current.draft };
  if (all.config && !cfg.text) Object.assign(cfg, { text: all.config.text, format: all.config.format, tpl: all.config.tpl });
}
// setDraft replaces the draft; unfinished work moves to the named ones.
function setDraft(d) {
  if (touched() && draft.scenario) {
    const all = readDrafts();
    all.named ||= {};
    all.named['Прежний черновик'] = { at: Date.now(), draft: storable(draft) };
    writeDrafts(all);
  }
  draft = d;
  plan = null;
  planErr = [];
}
addEventListener('beforeunload', (e) => {
  // Only what the browser does not keep is worth a question.
  if (draft.file || (draft.env && draft.env.split('\n').some((l) => secretish.test(l.split('=')[0]) && l.includes('=')))) e.preventDefault();
});
function draftsDialog() {
  const all = readDrafts();
  const list = Object.entries(all.named || {}).sort((a, b) => b[1].at - a[1].at);
  formModal(
    'Черновики',
    `<form class="grid"><div class="row"><input id="drName" placeholder="Название черновика" maxlength="60" aria-label="Название черновика" value="${esc(draft.name || '')}"><button class="primary">Сохранить текущий</button></div>${list.length ? `<div class="pickList">${list.map(([n, x]) => `<div class="pickRow"><span><b>${esc(n)}</b></span><small>${stamp(x.at / 1000)}</small><button type="button" class="ghost" data-dropen="${esc(n)}">Открыть</button><button type="button" class="ghost icon" data-drdel="${esc(n)}" aria-label="Удалить ${esc(n)}">${icon('trash', 16)}</button></div>`).join('')}</div>` : '<p class="hint">Сохранённых черновиков нет.</p>'}<p class="hint">Черновики хранятся только в этом браузере. Значения, похожие на пароли и ключи, и выбранные файлы в них не попадают.</p></form>`,
    async () => {
      const n = $('drName').value.trim() || defaultName();
      if (all.named?.[n] && !(await ask('Заменить черновик?', `Черновик «${n}» уже есть.`, 'Заменить'))) return;
      const cur = readDrafts();
      (cur.named ||= {})[n] = { at: Date.now(), draft: storable(draft) };
      writeDrafts(cur);
      closeLayer($('modal'));
      toast('Черновик сохранён');
    },
  );
  $('modalBody').onclick = (e) => {
    const b = e.target.closest('[data-dropen],[data-drdel]');
    if (!b) return;
    const cur = readDrafts();
    if (b.dataset.drdel) {
      delete cur.named[b.dataset.drdel];
      writeDrafts(cur);
      return draftsDialog();
    }
    const d = cur.named[b.dataset.dropen];
    closeLayer($('modal'));
    setDraft({ ...freshDraft(), ...d.draft });
    go('new/' + draft.scenario);
    if (view === 'new') renderNew(true);
  };
}

// createJob opens the page; a device or a file from the storage may be set.
function createJob(target = '', dataset = '') {
  if (role === 'tenant' && !can('compute')) return;
  if (sheetState) closeLayer($('sheet'));
  if (target || dataset) {
    setDraft({ ...freshDraft(), target, dataset });
    if (dataset) draft.scenario = dataset.startsWith('folder:') ? 'each' : 'files';
  }
  go(draft.scenario && (target || dataset) ? 'new/' + draft.scenario : 'new');
  if (view === 'new') renderNew(true);
}

// editJob starts from an earlier task: its description comes from Main with
// the text of the program, the language and every option.
async function editJob(id) {
  const { Doc, Params } = await work('export', { ID: id, Format: 'doc' });
  delete Doc.schedule;
  closeLayer($('sheet'));
  if (Doc.stages) return openChainEditor(Doc, null);
  if (Doc.params?.length) {
    cfg = { ...cfg, text: (await work('format', { Spec: Doc })).Text, format: 'yaml', tpl: null, params: Params || {} };
    go('new/config');
    return view === 'new' && renderNew(true);
  }
  if (!openDocInForm(Doc, null)) {
    cfg = { ...cfg, text: (await work('format', { Spec: Doc })).Text, format: 'yaml', tpl: null, params: {} };
    go('new/config');
    if (view === 'new') renderNew(true);
  }
}

/* What the form would lose. A description is opened in the form only if the
   form writes the same thing back; this compares the two by meaning. */
const plainValue = (v) => (v && typeof v === 'object' ? JSON.stringify(v) : String(v));
function meaning(doc) {
  const d = structuredClone(doc),
    t = d.task || {};
  delete d.orbita;
  d.name = t.name || d.name || '';
  delete t.name;
  const p = (t.program ||= {}),
    inp = (t.input ||= {}),
    dist = (t.distribute ||= {}),
    res = (t.resources ||= {}),
    env = (t.environment ||= {}),
    r = (t.result ||= {});
  if (p.code != null) {
    p.code = p.code.replace(/\r\n/g, '\n');
    p.language ||= Object.keys(codeLangs).find((k) => (p.file || '').endsWith('.' + k)) || 'py';
    if (p.file === codeLangs[p.language]?.[1]) delete p.file;
  }
  if (p.image) {
    p.args = [...splitArgs(p.command || ''), ...(p.args || [])];
    delete p.command;
  }
  if (p.search?.count === 'lines') delete p.search.count;
  if (p.pi) p.pi.steps ||= 2e9;
  // Text that is cut into lines is a list of values.
  if (dist.mode === 'parts' && inp.text && !isPh(inp.text)) {
    inp.values = nonEmpty(inp.text);
    delete inp.text;
  }
  if (Array.isArray(inp.values)) inp.values = inp.values.map(plainValue);
  if (inp.range && !isPh(inp.range)) inp.range = { ...inp.range, step: inp.range.step || 1 };
  if (inp.matrix && !isPh(inp.matrix)) inp.matrix = Object.entries(inp.matrix).map(([k, v]) => [k, Array.isArray(v) ? v.map(plainValue) : v && typeof v === 'object' ? { ...v, step: v.step || 1 } : v]);
  if (inp.files) inp.files = [].concat(inp.files);
  const many = !!(inp.values || inp.range || inp.matrix || inp.files || p.pi);
  if (many ? dist.mode === 'parts' : dist.mode === 'single') delete dist.mode;
  if (many && !dist.mode && !p.pi) dist.merge ||= p.search ? 'sum' : inp.per_file ? 'lines' : 'json';
  res.cpu ||= 1;
  res.memory_mib ||= 512;
  res.timeout ||= 600;
  if (res.gpu) {
    res.gpu = { ...res.gpu, count: res.gpu.count || 1 };
    if (res.gpu.index != null) res.gpu.index = String(res.gpu.index);
    if (res.gpu.vendors) res.gpu.vendors = [].concat(res.gpu.vendors).map((v) => v.toLowerCase());
  }
  for (const k of ['packages', 'tools', 'files']) if (env[k]) env[k] = [].concat(env[k]);
  if (env.env) env.env = Object.fromEntries(Object.entries(env.env).map(([k, v]) => [k, String(v)]));
  if (env.mounts) env.mounts = env.mounts.map((m) => ({ ...m, folder: String(m.folder).replace(/^folder:/, '') }));
  if (res.labels) res.labels = [].concat(res.labels);
  if (r.stdout === 'all') delete r.stdout;
  if (r.folder) r.folder = r.folder.replace(/^folder:/, '').replace(/^\/+|\/+$/g, '');
  if (t.control?.after) t.control.after = [].concat(t.control.after);
  return d;
}
function sameMeaning(a, b, path = '', gap = []) {
  const empty = (v) => v == null || v === '' || v === false || v === 0 || (typeof v === 'object' && Object.values(v).every(empty));
  if (empty(a) && empty(b)) return gap;
  if (a && b && typeof a === 'object' && typeof b === 'object' && Array.isArray(a) === Array.isArray(b)) {
    if (Array.isArray(a) && a.length !== b.length) return gap.push(path), gap;
    for (const k of new Set([...Object.keys(a), ...Object.keys(b)])) sameMeaning(a[k], b[k], Array.isArray(a) ? path : path ? path + '.' + k : k, gap);
  } else if (a !== b && !(typeof a !== 'object' && typeof b !== 'object' && String(a) === String(b))) gap.push(path);
  return gap;
}
let formGap = []; // fields the form could not show

/* The draft and its description */
const quoteArg = (a) => (/[\s"']/.test(a) || !a ? (a.includes('"') ? `'${a}'` : `"${a}"`) : a);
// openDocInForm fills the form from a description; false when the form cannot
// show it.
function openDocInForm(doc, tpl) {
  const t = doc.task;
  if (!t) return false;
  const d = freshDraft(),
    p = t.program || {},
    inp = { ...t.input },
    dist = t.distribute || {},
    env = t.environment || {},
    res = t.resources || {},
    ctl = t.control || {};
  formGap = [];
  const refuse = (...fields) => ((formGap = fields), false);
  Object.assign(d, { rest: structuredClone(doc), tpl, name: t.name || doc.name || '' });
  d.cpu = res.cpu ?? 1;
  d.mem = res.memory_mib ?? 512;
  d.disk = isPh(res.disk_mib) ? res.disk_mib : (res.disk_mib || 0) / 1024;
  d.timeout = res.timeout ?? 600;
  d.target = res.device || '';
  d.labels = [].concat(res.labels || []).join(', ');
  if (res.gpu) Object.assign(d, { gpuMode: res.gpu.memory_mib ? 'part' : 'whole', vram: isPh(res.gpu.memory_mib) ? res.gpu.memory_mib : (res.gpu.memory_mib || 4096) / 1024, gpuCount: res.gpu.count || 1, gpuModel: res.gpu.model || '', gpuIndex: res.gpu.index ?? '', gpuVendors: [].concat(res.gpu.vendors || []) });
  d.size = Object.keys(sizes).find((k) => sizes[k][1] === d.cpu && sizes[k][2] === d.mem) || 'custom';
  Object.assign(d, {
    packages: [].concat(env.packages || []).join(' '),
    setup: env.setup || '',
    tools: [].concat(env.tools || []).join(', '),
    attach: [].concat(env.files || []),
    env: Object.entries(env.env || {}).map(([k, v]) => `${k}=${v}`).join('\n'),
    secrets: Object.entries(env.secrets || {}).map(([k, v]) => ({ env: k, name: v })),
    mounts: (env.mounts || []).map((m) => ({ folder: m.folder, write: !!m.write, mode: m.mode || '', path: m.path })),
    outDir: t.result?.folder || '',
    notify: t.result?.notify || '',
    dataOnly: t.result?.stdout === 'data',
    priority: ctl.priority || 0,
    retries: ctl.retries || 0,
    retryOn: ctl.retry?.on || [],
    retryDelay: ctl.retry?.delay || 0,
    checkpoints: !!ctl.checkpoints,
    project: ctl.project || '',
    after: [].concat(ctl.after || []),
    merge: dist.mode === 'separate' ? 'separate' : dist.merge || '',
    conc: dist.parallel || '',
    keepGoing: !!dist.keep_going,
    spec: !dist.no_copies,
    mesh: !!dist.exchange,
    folder: p.folder || '',
  });
  if (doc.schedule) Object.assign(d, { cron: doc.schedule.cron || '', zone: doc.schedule.zone || '', overlap: doc.schedule.overlap || '', later: !!doc.schedule.later });
  if (p.search) Object.assign(d, { scenario: 'search', pattern: p.search.text, count: p.search.count || 'lines', searchIn: inp.files ? 'files' : 'text', text: inp.text || (inp.values || []).join('\n') });
  else if (p.pi) Object.assign(d, { scenario: 'check', level: 'custom', steps: p.pi.steps || '', parts: p.pi.parts || '' });
  else {
    // Lines of a text, a run for each, are a list of values.
    if (dist.mode === 'parts' && inp.text && !isPh(inp.text)) {
      inp.values = nonEmpty(inp.text);
      delete inp.text;
    }
    d.scenario = inp.files ? (inp.per_file ? 'each' : 'files') : inp.values || inp.range || inp.matrix ? 'sweep' : 'run';
    // The usual way to join results differs between the form and a description.
    if (d.scenario !== 'run' && !d.merge) d.merge = inp.per_file ? 'lines' : 'json';
    if (p.code != null) {
      d.lang = codeLangs[p.language] ? p.language : 'py';
      d.code[d.lang + ':' + d.scenario] = p.code;
      d.command = p.command || '';
      d.convert = p.convert === 'wasm';
    } else if (p.git) Object.assign(d, { prog: 'git', repo: p.git.repo, ref: p.git.ref || '', sha: p.git.sha || '', gitToken: p.git.token || '', command: p.command || '' });
    else if (p.image) Object.assign(d, { prog: 'image', image: p.image, imageCmd: [p.command, ...(p.args || []).map(quoteArg)].filter(Boolean).join(' ') });
    else if (p.profile) Object.assign(d, { prog: 'local', profile: p.profile });
    else Object.assign(d, { prog: 'upload', module: p.module ? { Module: p.module, File: p.file || 'программа' } : null, lostFile: p.module ? '' : p.file || '', command: p.command || '' });
  }
  if (inp.files) {
    const files = [].concat(inp.files);
    if (files.length !== 1) return refuse('task.input.files');
    d.dataset = files[0];
  }
  if (inp.text) Object.assign(d, { input: 'text', text: inp.text });
  if (inp.from) Object.assign(d, { input: 'prev', prev: inp.from });
  if (inp.values) Object.assign(d, { values: 'list', list: Array.isArray(inp.values) ? inp.values.join('\n') : inp.values });
  if (inp.range) Object.assign(d, isPh(inp.range) ? { values: 'list', list: inp.range } : { values: 'range', from: inp.range.from, to: inp.range.to, step: inp.range.step || 1 });
  if (inp.matrix) {
    if (isPh(inp.matrix)) return refuse('task.input.matrix');
    d.values = 'matrix';
    d.matrix = Object.entries(inp.matrix).map(([name, v]) => (v && typeof v === 'object' && !Array.isArray(v) ? { name, kind: 'range', from: v.from, to: v.to, step: v.step || 1 } : { name, kind: 'list', list: Array.isArray(v) ? v.map((x) => (typeof x === 'object' ? JSON.stringify(x) : /[,"]/.test(x) ? JSON.stringify(x) : x)).join(', ') : v }));
  }
  const now = draft;
  draft = d; // the helpers read the current draft
  const back = draftDoc(d);
  draft = now;
  if (!doc.name && !t.name) delete back.name;
  // The program of a file chosen on a computer is asked for in the form.
  if (d.lostFile) back.task.program.file = d.lostFile;
  formGap = [...new Set(sameMeaning(meaning(doc), meaning(back)))];
  if (formGap.length) return false;
  setDraft(d);
  go('new/' + d.scenario);
  if (view === 'new') renderNew(true);
  return true;
}
// listValues reads "a, b, "c, d", [1, 2]" the way it is written in JSON.
function listValues(text) {
  if (isPh(text)) return text.trim();
  const out = [];
  let cur = '',
    q = false,
    deep = 0;
  for (const ch of String(text).replace(/\r?\n/g, ',') + ',') {
    if (ch === '"') q = !q;
    if (!q && ch === '[') deep++;
    if (!q && ch === ']') deep--;
    if (ch === ',' && !q && !deep) {
      const s = cur.trim();
      if (s) {
        try {
          out.push(/^["[]/.test(s) || /^-?\d+(\.\d+)?$/.test(s) ? JSON.parse(s) : s);
        } catch {
          out.push(s);
        }
      }
      cur = '';
    } else cur += ch;
  }
  return out;
}
const numOr = (v, usual) => (isPh(v) ? v : +v || usual);
const listOf = (s) => String(s).split(',').map((x) => x.trim()).filter(Boolean);
// draftDoc is the description of the draft. What the form does not know stays
// as it was in the description it came from.
function draftDoc(own = draft) {
  const d = own,
    doc = structuredClone(d.rest || {}),
    t = (doc.task ||= {});
  doc.orbita = 1;
  delete t.name;
  doc.name = String(d.name).trim() || defaultName();
  const put = (o, k, v) => (v === '' || v == null || v === false || v === 0 || (Array.isArray(v) && !v.length) || (typeof v === 'object' && !Array.isArray(v) && !Object.keys(v).length) ? delete o[k] : (o[k] = v));
  const section = (k) => (t[k] ||= {});
  const p = (t.program = {}),
    prog = hasProgram();
  if (d.scenario === 'search') p.search = { text: d.pattern, ...(d.count === 'matches' ? { count: 'matches' } : {}) };
  else if (d.scenario === 'check') p.pi = { steps: checkSteps(), ...(+d.parts ? { parts: +d.parts } : {}) };
  else if (d.prog === 'code') {
    Object.assign(p, { language: d.lang, code: codeText().replace(/\r\n/g, '\n') });
    put(p, 'command', d.command.trim());
    put(p, 'convert', d.convert && inWasm.includes(d.lang) ? 'wasm' : '');
  } else if (d.prog === 'git') {
    p.git = { repo: d.repo.trim() };
    put(p.git, 'ref', d.ref.trim());
    put(p.git, 'sha', d.sha);
    put(p.git, 'token', d.gitToken);
    put(p, 'command', d.command.trim());
    put(p, 'folder', d.folder.trim());
  } else if (d.prog === 'image') {
    p.image = d.image.trim();
    put(p, 'args', splitArgs(d.imageCmd.trim()));
    if (d.rest?.task?.program?.workdir) p.workdir = d.rest.task.program.workdir;
  } else if (d.prog === 'local') p.profile = d.profile;
  else {
    p.file = d.file?.name || d.module?.File || 'программа';
    if (!d.file && d.module) p.module = d.module.Module;
    if (!isWasm()) put(p, 'command', d.command.trim());
    put(p, 'folder', d.folder.trim());
  }
  const inp = (t.input = {});
  if (usesFiles()) Object.assign(inp, { files: [d.dataset], ...(d.scenario === 'each' ? { per_file: true } : {}) });
  else if (d.scenario === 'sweep') {
    if (d.values === 'range') inp.range = { from: numOr(d.from, 0), to: numOr(d.to, 0), step: numOr(d.step, 1) };
    else if (d.values === 'matrix') inp.matrix = Object.fromEntries(d.matrix.filter((m) => m.name).map((m) => [m.name, m.kind === 'range' ? { from: +m.from || 0, to: +m.to || 0, step: +m.step || 1 } : listValues(m.list)]));
    else inp.values = isPh(d.list) ? d.list.trim() : nonEmpty(d.list);
  } else if (d.scenario === 'search' || (d.scenario === 'run' && d.input === 'text')) put(inp, 'text', d.text);
  else if (d.scenario === 'run' && d.input === 'prev') put(inp, 'from', d.prev);
  const dist = section('distribute');
  for (const k of ['mode', 'merge', 'parallel', 'keep_going', 'no_copies', 'exchange']) delete dist[k];
  if (isMany()) {
    const sep = d.scenario === 'sweep' && mergeOf() === 'separate';
    if (sep) dist.mode = 'separate';
    else if (d.scenario === 'search' && d.searchIn === 'text') dist.mode = 'parts';
    else if (d.scenario !== 'check' && d.scenario !== 'search') dist.merge = mergeOf();
    put(dist, 'parallel', +d.conc || 0);
    if (!sep && d.scenario !== 'check' && d.scenario !== 'search') {
      put(dist, 'keep_going', d.keepGoing && !(d.mesh && canMesh()));
      put(dist, 'no_copies', !d.spec);
      put(dist, 'exchange', d.mesh && canMesh());
    }
  }
  const env = section('environment');
  put(env, 'packages', packageList());
  put(env, 'setup', prog && ['upload', 'git'].includes(d.prog) ? d.setup.trim() : '');
  put(env, 'tools', prog ? listOf(d.tools) : []);
  put(env, 'env', prog && d.prog !== 'local' ? envObject(d.env) : {});
  put(env, 'secrets', prog && d.prog !== 'local' ? Object.fromEntries(d.secrets.filter((s) => s.env && s.name).map((s) => [s.env, s.name])) : {});
  put(env, 'files', canAttach() ? d.attach : []);
  put(env, 'mounts', prog && ['code', 'upload', 'git', 'image'].includes(d.prog) && !isWasm() ? d.mounts.filter((m) => m.folder).map((m) => ({ folder: m.folder.replace(/^folder:/, ''), ...(m.path ? { path: m.path } : {}), ...(m.write ? { write: true } : {}), ...(m.mode ? { mode: m.mode } : {}) })) : []);
  const res = section('resources'),
    { cpu, mem } = need();
  Object.assign(res, { cpu, memory_mib: mem, timeout: numOr(d.timeout, 600) });
  if (!prog && d.rest?.task) {
    // The form does not ask about these for a search and a check.
    put(res, 'cpu', d.rest.task.resources?.cpu);
    put(res, 'memory_mib', d.rest.task.resources?.memory_mib);
  }
  put(res, 'disk_mib', isPh(d.disk) ? d.disk : Math.round((+d.disk || 0) * 1024));
  put(res, 'device', d.target);
  put(res, 'labels', splitLabels());
  delete res.gpu;
  if (wantsGPU()) {
    res.gpu = {};
    put(res.gpu, 'memory_mib', vramMiB());
    put(res.gpu, 'count', +d.gpuCount > 1 ? +d.gpuCount : 0);
    put(res.gpu, 'model', d.gpuModel.trim());
    put(res.gpu, 'index', String(d.gpuIndex).trim());
    put(res.gpu, 'vendors', [...d.gpuVendors]);
    if (!Object.keys(res.gpu).length) res.gpu.count = 1;
  }
  const r = section('result');
  put(r, 'folder', prog ? d.outDir.trim().replace(/^\/+|\/+$/g, '') : '');
  put(r, 'notify', d.notify.trim());
  put(r, 'stdout', prog && d.dataOnly ? 'data' : '');
  const c = section('control');
  put(c, 'priority', +d.priority || 0);
  put(c, 'after', d.after);
  put(c, 'retries', +d.retries || 0);
  put(c, 'retry', +d.retries && (d.retryOn.length || +d.retryDelay) ? { ...(d.retryOn.length ? { on: d.retryOn } : {}), ...(+d.retryDelay ? { delay: +d.retryDelay } : {}) } : null);
  put(c, 'checkpoints', prog && d.checkpoints);
  put(c, 'project', d.project.trim());
  for (const k of ['input', 'distribute', 'environment', 'resources', 'result', 'control']) if (t[k] && !Object.keys(t[k]).length) delete t[k];
  delete doc.schedule;
  if (d.cron.trim()) {
    doc.schedule = { cron: d.cron.trim() };
    put(doc.schedule, 'zone', d.zone.trim());
    put(doc.schedule, 'overlap', d.overlap);
    put(doc.schedule, 'later', d.later);
  }
  return doc;
}

/* What the draft means */
// picked is the chosen file or folder, undefined until Main has told.
const picked = () => storedItem(draft.dataset);
const nonEmpty = (s) => String(s).split(/\r?\n/).filter((x) => x.trim());
const rangeCount = (from, to, step) => {
  const st = +step || (+to < +from ? -1 : 1);
  const n = Math.floor((+to - +from) / st + 1e-9) + 1;
  return n > 0 && isFinite(n) ? n : 0;
};
const rangeValue = (r, i) => {
  const dec = Math.max(...[r.from, r.step].map((x) => (String(x).split('.')[1] || '').length));
  return (+r.from + i * (+r.step || 1)).toFixed(dec);
};
const axisCount = (m) => (m.kind === 'range' ? rangeCount(m.from, m.to, m.step) : isPh(m.list) ? 1 : listValues(m.list).length);
// The number of runs is found without making them.
function sweepCount() {
  if (draft.values === 'range') return rangeCount(draft.from, draft.to, draft.step);
  if (draft.values === 'matrix') return draft.matrix.filter((m) => m.name).reduce((n, m) => n * axisCount(m), draft.matrix.some((m) => m.name) ? 1 : 0);
  return isPh(draft.list) ? 1 : nonEmpty(draft.list).length;
}
// sweepValue is one run in words: for the preview.
function sweepValue(i) {
  if (draft.values === 'range') return rangeValue(draft, i);
  if (draft.values !== 'matrix') return nonEmpty(draft.list)[i] ?? '';
  const axes = draft.matrix.filter((m) => m.name),
    out = [];
  for (const m of [...axes].reverse()) {
    const n = axisCount(m) || 1,
      at = i % n;
    i = Math.floor(i / n);
    const v = m.kind === 'range' ? rangeValue(m, at) : listValues(m.list)[at];
    out.unshift(`${m.name} = ${typeof v === 'object' ? JSON.stringify(v) : v}`);
  }
  return out.join(', ');
}
const usesFiles = () => draft.scenario === 'files' || draft.scenario === 'each' || (draft.scenario === 'search' && draft.searchIn === 'files');
const isMany = () => usesFiles() || ['sweep', 'check', 'search'].includes(draft.scenario);
function runCount() {
  if (draft.scenario === 'each') return picked() ? picked().Files || 1 : 0;
  if (usesFiles()) return picked()?.Chunks || 0;
  if (draft.scenario === 'sweep') return sweepCount();
  if (draft.scenario === 'check' && +draft.parts) return +draft.parts;
  if (draft.scenario === 'check') return Math.min(maxRuns(), Math.max(2, 2 * data.Nodes.filter((n) => !n.Paused).reduce((s, n) => s + n.Total.CPU, 0)));
  return 1;
}
const hasProgram = () => ['run', 'files', 'each', 'sweep'].includes(draft.scenario);
const mergeOf = () => draft.merge || (draft.scenario === 'files' ? 'sum' : draft.scenario === 'sweep' && draft.values === 'matrix' ? 'table' : 'lines');
const isWasm = () => draft.prog === 'upload' && /\.wasm$/i.test(draft.file?.name || draft.module?.File || '');
function need() {
  if (draft.scenario === 'search' || draft.scenario === 'check') return { cpu: 1, mem: 256 };
  return { cpu: isWasm() ? 1 : isPh(draft.cpu) ? draft.cpu : Math.max(1, +draft.cpu || 1), mem: isPh(draft.mem) ? draft.mem : Math.max(128, +draft.mem || 512) };
}
// What a task without a word about makers runs on: NVIDIA, or whatever has the
// named model.
const vendorsNow = () => (draft.gpuVendors.length ? draft.gpuVendors : draft.gpuModel || /\D/.test(draft.gpuIndex) ? ['any'] : ['nvidia']);
const clusterVendors = () => [...new Set(data.Nodes.filter((n) => n.GPU).flatMap((n) => (n.Cards || [{}]).map((c) => c.Vendor || 'nvidia')))];
const wantsGPU = () => hasProgram() && draft.gpuMode !== 'none' && !isWasm();
const vramMiB = () => (wantsGPU() && draft.gpuMode === 'part' ? (isPh(draft.vram) ? draft.vram : Math.max(1, Math.round((+draft.vram || 0) * 1024))) : 0);
// Python runs the code: libraries can be named.
const isNode = () => draft.prog === 'code' && ['js', 'ts'].includes(draft.lang);
const isPython = () => hasProgram() && ((draft.prog === 'code' && draft.lang === 'py') || draft.prog === 'git' || (draft.prog === 'upload' && /\.(py|zip)$/i.test(draft.file?.name || draft.module?.File || draft.lostFile || '')));
const packageList = () => (isPython() || isNode() ? draft.packages.split(/[\s]+|,(?![<>=!~])/).filter(Boolean) : []);
const canAttach = () => hasProgram() && !isWasm();
const splitLabels = () => listOf(draft.labels);
const canMesh = () => ['sweep', 'files', 'each'].includes(draft.scenario) && !isWasm() && mergeOf() !== 'separate';

// problem names the first thing the form itself knows to be missing; Main
// checks the rest.
function problem() {
  const d = draft;
  if (hasProgram()) {
    if (d.prog === 'code' && !codeText().trim()) return ['Введите код программы', 'ntCode'];
    if (d.prog === 'upload' && !d.file && !d.module) return [d.lostFile ? `Повторно выберите файл ${d.lostFile}: содержимое файлов в черновике не сохраняется` : 'Выберите файл программы', 'ntFile'];
    if (d.prog === 'upload' && d.file && programTooLarge(d.file)) return [programTooLarge(d.file), 'ntFile'];
    if (d.prog === 'image' && !d.image.trim()) return ['Укажите образ контейнера', 'ntImage'];
    if (d.prog === 'local' && !d.profile) return ['Выберите программу на устройстве', 'ntProfile'];
    if (d.prog === 'git' && !d.repo.trim()) return ['Укажите репозиторий', 'ntRepo'];
    if (d.prog === 'git' && !d.command.trim()) return ['Укажите команду запуска проекта', 'ntCommand'];
    try {
      if (d.prog === 'image') splitArgs(d.imageCmd.trim());
    } catch (e) {
      return [e.message, 'ntImageCmd'];
    }
  }
  if (usesFiles() && !d.dataset) return [hasFiles() ? 'Выберите файл или папку' : 'Хранилище не содержит файлов', 'ntPick'];
  if (usesFiles() && picked() === undefined) return ['Загрузка сведений о данных', 'ntPick'];
  if (usesFiles() && !picked() && !isPh(d.dataset)) return ['Выбранный файл удалён или недоступен. Выберите другой', 'ntPick'];
  if (d.scenario === 'search' && !d.pattern) return ['Введите искомый текст', 'ntPattern'];
  if (d.scenario === 'search' && d.searchIn === 'text' && !d.text) return ['Вставьте текст для поиска', 'ntText'];
  if (d.scenario === 'sweep') {
    const n = sweepCount();
    const at = d.values === 'list' ? 'ntList' : d.values === 'range' ? 'ntTo' : 'ntMatrix';
    if (d.values === 'matrix' && d.matrix.some((m) => m.name && !/^[A-Za-z][A-Za-z0-9_]*$/.test(m.name))) return ['Имя параметра может содержать латинские буквы, цифры и _', at];
    if (!n) return ['Добавьте значения для перебора', at];
    if (n > maxRuns()) return [`Число запусков: ${nf(n, 0)}, предел очереди: ${nf(maxRuns(), 0)}`, at];
  }
  if (d.scenario === 'run' && d.input === 'prev' && !d.prev) return ['Выберите задачу — источник данных', 'ntPrev'];
  if (wantsGPU() && d.gpuMode === 'part' && !(+d.vram > 0) && !isPh(d.vram)) return ['Укажите требуемый объём видеопамяти', 'ntVRAM'];
  const gone = d.after.find((id) => !data.Jobs.some((j) => j.ID === id));
  if (gone) return ['Одна из предшествующих задач удалена. Исключите её из списка', 'ntAfter'];
  if (d.lostEnv.length) return [`Повторно введите значения: ${d.lostEnv.join(', ')}. Такие значения не сохраняются в браузере; рекомендуется использовать секреты`, 'ntEnv'];
  return null;
}

/* Page */
const codeKey = () => draft.lang + ':' + draft.scenario;
const codeText = () => draft.code[codeKey()] ?? (draft.values === 'matrix' && draft.scenario === 'sweep' && draft.lang === 'py' ? `import os\n\n# Параметры этого запуска: ${draft.matrix.filter((m) => m.name).map((m) => 'PARAM_' + m.name.toUpperCase()).join(', ')}\n${draft.matrix.filter((m) => m.name).map((m) => `${m.name} = os.environ["PARAM_${m.name.toUpperCase()}"]`).join('\n')}\n\nprint(${draft.matrix.filter((m) => m.name).map((m) => m.name).join(', ')})\n` : codeLangs[draft.lang][2][draft.scenario]) ?? '';
const opt = (v, t, cur) => `<option value="${esc(v)}" ${String(v) === String(cur) ? 'selected' : ''}>${esc(t)}</option>`;
const tabsRow = (name, list, cur, label) =>
  `<div class="pills" role="radiogroup" aria-label="${label}">${list.map(([k, t]) => `<label><input type="radio" name="${name}" value="${k}" ${k === cur ? 'checked' : ''}>${t}</label>`).join('')}</div>`;
// num is a number field that also shows a parameter of a template.
const ntNum = (id, field, value, more = '') => `<input id="${id}" data-d="${field}" ${isPh(value) ? '' : 'type="number"'} ${more} value="${esc(value)}">`;

const entries = () => [['', 'Быстрый запуск'], ['templates', 'Шаблоны'], ...(ownCode() ? [['chain', 'Конструктор']] : []), ['config', 'Конфигурация']];
let restored = false;
function renderNew(force = false) {
  if (!restored) {
    restored = true;
    restoreDrafts();
  }
  const [, s = '', id = ''] = location.hash.slice(1).split('/');
  const box = $('newBody'),
    tab = scenarios[s] ? '' : s;
  const kind = s + '/' + id;
  if (scenarios[s] && draft.scenario !== s) {
    draft.scenario = s;
    draft.merge = '';
    plan = null;
    force = true;
  }
  if (!force && box.dataset.kind === kind) {
    if (scenarios[s]) renderPlan();
    if (scenarios[s] && Date.now() - planAt > 5000) checkDraft();
    return;
  }
  box.dataset.kind = kind;
  const tabs = `<div class="chips entry" role="tablist" aria-label="Способ создания">${entries().map(([k, t]) => `<a role="tab" aria-selected="${tab === k}" href="#new${k ? '/' + k : ''}">${t}</a>`).join('')}</div>`;
  if (tab && !(scenarios[s] && id)) {
    put(box, tabs + '<div id="entryBody"></div>', true);
    showTab(box.firstChild);
    const inner = $('entryBody');
    if (tab === 'templates' && id) {
      return templatePage($('entryBody'), id);
    }
    if (tab === 'templates') return templatesPage(inner);
    if (tab === 'config') return configPage(inner);
    if (tab === 'chain' && ownCode()) return chainEditorPage(inner);
    location.replace('#new');
    return;
  }
  if (!scenarios[s]) {
    put(box, tabs + '<div id="entryBody" class="entryGrid"></div>', true);
    return chooseScenario($('entryBody'));
  }
  put(box, `<div class="nt"><form id="ntForm" class="ntForm" novalidate>${ntSections()}</form><aside class="ntPlan" aria-label="План выполнения"><h2>План выполнения</h2><div id="ntPlan" class="planBody" data-own></div>
<label class="ntName">Название<input id="ntName" maxlength="120" value="${esc(draft.name)}" autocomplete="off"></label>
<p id="ntState" class="ntState" role="status"></p>
<div class="planActs"><button type="submit" form="ntForm" class="primary wide" id="ntGo">${icon('play', 16)}<span>${draft.cron ? 'Запустить по расписанию' : 'Запустить'}</span></button>
${draft.scenario === 'check' ? '' : `<button type="button" class="wide" data-nt="trial" id="ntTrialGo">Пробный запуск</button>`}<button type="button" class="wide" data-nt="check">Проверить</button>${ownCode() ? `<button type="button" class="wide" data-nt="save">${draft.tpl ? 'Сохранить новую версию' : 'Сохранить шаблон'}</button>` : ''}<button type="button" class="ghost wide planToggle" data-nt="plan" aria-expanded="false">Показать план</button></div><p class="error" id="ntError" role="alert"></p></aside></div>`, true);
  bindNew();
  renderPlan();
  checkDraft();
  if (hasProgram() && !secretList.length) loadSecrets().then(() => draft.secrets.length && redrawNew()).catch(() => {});
}

function chooseScenario(box) {
  const own = ownCode();
  const recent = data.Jobs.filter((j) => j.State !== 'pending' && !['build', 'fetch'].includes(j.Kind) && !j.Chain && !j.Trial).slice(-6).reverse();
  const all = readDrafts(),
    cur = all.current;
  put(box, `${
    cur ? `<div class="fit wait draftNote"><span>Сохранён незавершённый черновик${cur.draft.name ? ` «${esc(cur.draft.name)}»` : ''}, ${ago(cur.at / 1000)}.</span><span class="row"><a class="button" href="#new/${cur.draft.scenario}">Продолжить</a><button type="button" class="ghost" data-nt="forget">Удалить</button></span></div>` : ''
  }<div class="scen">${Object.entries(scenarios)
    .map(([k, [ic, t, text]]) => `<a class="scenCard" href="#new/${k}"><span class="ic">${icon(ic, 22)}</span><b>${t}</b><small>${text}</small></a>`)
    .join('')}</div>${
    own
      ? `<section class="block"><div class="head"><h2>Готовые примеры</h2></div><div class="quick wide">${examples.map(([t, d], i) => `<button type="button" data-ntexample="${i}"><b>${t}</b><small>${d}</small></button>`).join('')}</div></section>`
      : ''
  }${
    recent.length
      ? `<section class="block"><div class="head"><h2>На основе предыдущей задачи</h2></div><div class="quick">${recent.slice(0, 4).map((j) => `<button type="button" data-ntedit="${j.ID}"><b>${esc(jobName(j))}</b><small>${states[j.State]}, ${ago(j.Finished || j.Created)}</small></button>`).join('')}</div></section>`
      : ''
  }${Object.keys(all.named || {}).length ? '<p><button type="button" class="link" data-nt="drafts">Сохранённые черновики</button></p>' : ''}`, true);
}

function ntSections() {
  const s = draft.scenario;
  const list = {
    run: [sectProgram, sectInput, sectEnv, sectSize, sectResult, sectAuto],
    files: [sectFiles, sectProgram, sectMerge, sectEnv, sectSize, sectResult, sectAuto],
    each: [sectFiles, sectProgram, sectMerge, sectEnv, sectSize, sectResult, sectAuto],
    sweep: [sectValues, sectProgram, sectMerge, sectEnv, sectSize, sectResult, sectAuto],
    search: [sectSearch, sectFiles, sectWhere, sectAuto],
    check: [sectCheck, sectWhere, sectAuto],
  }[s];
  let n = 0;
  return `<div class="ntBack"><a href="#new">${icon('undo', 16)}Тип задачи</a><b>${scenarios[s][1]}</b><span class="grow"></span><span id="ntSaved" class="muted" role="status"></span><button type="button" class="ghost" data-nt="drafts">Черновики</button><button type="button" class="ghost" data-nt="yaml">YAML</button></div>
${tplNote(draft.tpl, 'task', `<button type="button" class="link" data-nt="params">Параметры (${draft.rest?.params?.length || 0})</button>`)}
${list
  .map((f) => {
    const [title, hint, html, more] = f();
    return `<section class="ntSect card"><h2><span class="n">${++n}</span>${title}</h2>${hint ? `<p class="hint">${hint}</p>` : ''}<div class="grid">${html}</div>${more?.html ? `<details class="more" ${more.open ? 'open' : ''} data-more="${f.name}"><summary>${more.title}${more.set ? `<em>${more.set}</em>` : ''}</summary><div class="grid">${more.html}</div></details>` : ''}</section>`;
  })
  .join('')}`;
}
// Opened groups stay open while the form is redrawn.
const openMore = new Set();
const moreOf = (name, title, html, set) => ({ title, html, set: set.filter(Boolean).length || '', open: openMore.has(name) });

// extras: files that go with the program.
function attachField() {
  return `<div class="attach"><span class="lab">Файлы рядом с программой</span><div class="chipsRow">${draft.attach
    .map((id) => {
      const x = storedItem(id);
      return `<span class="fileChip ${x === null && !isPh(id) ? 'gone' : ''}">${icon(x?.folder || String(id).startsWith('folder:') ? 'folder' : 'file', 14)}${esc(x ? baseName(x.Name) : isPh(id) ? id : x === null ? 'файл удалён' : 'загрузка…')}${x ? `<small>${size(x.Size)}</small>` : ''}<button type="button" data-ntdetach="${esc(id)}" aria-label="Убрать ${esc(x?.Name || id)}">${icon('close', 12)}</button></span>`;
    })
    .join('')}
<button type="button" class="ghost" data-ntattach>${icon('plus', 16)}Из хранилища</button><label class="button ghost">${icon('upload', 16)}С компьютера<input type="file" multiple hidden id="ntAttachUp"></label></div><p class="hint">Дополнительные данные, доступные ${isMany() ? 'каждому запуску' : 'программе'}. ${draft.prog === 'image' ? 'В контейнере находятся в папке <code>/input</code>.' : draft.prog === 'code' ? 'Доступны по имени в рабочем каталоге.' : 'Путь к папке указан в переменной <code>CLUSTER_FILES</code>.'}</p></div>`;
}

const sourceKinds = { code: 'Написать код', upload: 'Загрузить файл', git: 'GitHub', image: 'Контейнер', local: 'Программа на устройстве' };
function sectProgram() {
  const own = ownCode();
  const list = Object.entries(sourceKinds).filter(([k]) => own || k === 'local');
  if (!list.some(([k]) => k === draft.prog)) draft.prog = list[0][0];
  const profiles = [...new Set(data.Nodes.flatMap((n) => n.Profiles || []))].sort();
  if (!draft.profile) draft.profile = profiles[0] || '';
  const value = { sweep: 'значение запуска', files: 'часть файла', each: 'имя своего файла' }[draft.scenario] || 'входные данные';
  const io = `Программа читает ${value} из стандартного ввода (stdin) и печатает результат. Файлы, сохранённые в папку из переменной <code>CLUSTER_OUTPUT</code>, попадут в хранилище.`;
  const named = draft.scenario === 'sweep' && draft.values === 'matrix';
  const mark = named ? ` Параметры доступны в команде как ${draft.matrix.filter((m) => m.name).slice(0, 2).map((m) => `<code>{${esc(m.name)}}</code>`).join(' и ')}, в программе — как переменные <code>PARAM_ИМЯ</code>.` : draft.scenario === 'sweep' ? ' Значение можно подставить в команду: <code>{input}</code> целиком, <code>{1}</code>, <code>{2}</code> по столбцам.' : draft.scenario === 'each' ? ' Имя файла можно подставить в команду: <code>{input}</code>.' : '';
  const hintCmd = { sweep: named ? 'Например: python main.py --lr {' + (draft.matrix[0]?.name || 'lr') + '}' : 'Например: python main.py --lr {1} --batch {2}', each: 'Например: python main.py {input}' }[draft.scenario] || 'Например: python main.py';
  const command = (req) => `<label>Команда запуска<input id="ntCommand" data-d="command" value="${esc(draft.command)}" placeholder="${hintCmd}" autocomplete="off" spellcheck="false" ${req ? 'required' : ''}></label>`;
  const folder = `<label>Рабочая папка в проекте<input id="ntFolder" data-d="folder" value="${esc(draft.folder)}" placeholder="Корень проекта" autocomplete="off" spellcheck="false"></label>`;
  const body = {
    code: () =>
      `<div class="codeBox"><div class="codeHead"><select id="ntLang" aria-label="Язык">${Object.entries(codeLangs).map(([k, [t]]) => opt(k, t, draft.lang)).join('')}</select><button type="button" class="ghost" data-ntreset>Вернуть пример</button></div><textarea id="ntCode" class="code" rows="11" spellcheck="false" autocapitalize="off" aria-label="Код программы">${esc(codeText())}</textarea></div>${inWasm.includes(draft.lang) ? `<label class="check"><input type="checkbox" id="ntConvert" ${draft.convert ? 'checked' : ''}>Преобразовать для WebAssembly</label><p class="hint">Задача выполняется и на устройствах, где запуск программ запрещён. Сеть, библиотеки и запуск других программ в этом режиме недоступны.</p>` : ''}<p class="hint">${io}${named ? mark : ''}</p>`,
    upload: () =>
      `<label class="filePick ${draft.lostFile && !draft.file ? 'again' : ''}" id="ntDrop"><input id="ntFile" type="file" class="sr">${icon('upload', 20)}<span>${draft.file ? `<b>${esc(draft.file.name)}</b><small>${size(draft.file.size)}. Нажмите для замены</small>` : draft.module ? `<b>${esc(draft.module.File)}</b><small>Программа сохранена на Main. Нажмите для замены</small>` : draft.lostFile ? `<b>Повторно выберите файл: ${esc(draft.lostFile)}</b><small>В черновике сохраняется только имя файла</small>` : '<b>Выберите файл или перетащите его сюда</b><small>Скрипт .py, .js, .sh, программа .exe, модуль .wasm или zip-архив проекта</small>'}</span></label>
${isWasm() ? '' : command() + (/\.zip$/i.test(draft.file?.name || draft.module?.File || '') ? folder : '')}<p class="hint">Для одиночного скрипта команда не требуется. ${io}${mark}</p>`,
    git: () =>
      `<div class="cols"><label>Репозиторий<input id="ntRepo" data-d="repo" value="${esc(draft.repo)}" placeholder="owner/name" autocomplete="off" spellcheck="false" list="ntRepos"></label><label>Ветка, тег или коммит<input id="ntRef" data-d="ref" value="${esc(draft.ref)}" list="ntRefs" placeholder="Основная ветка" autocomplete="off" spellcheck="false"></label><datalist id="ntRefs"></datalist></div>
<div class="pfield"><label for="ntToken">Токен для закрытого репозитория</label><span class="pickField"><select id="ntToken" data-d="gitToken">${secretOptions(draft.gitToken)}</select><button type="button" class="ghost" data-newsecret="ntToken">Создать</button><button type="button" data-nt="git">Проверить репозиторий</button></span></div>${draft.sha ? `<p class="fit slim">Закреплён коммит <code>${esc(draft.sha.slice(0, 10))}</code>. <button type="button" class="link" data-nt="unpin">Использовать последний коммит ветки</button></p>` : ''}
<div class="cols">${command(true)}${folder}</div><p class="hint">Main загружает код и фиксирует коммит. ${io}${mark}</p>`,
    image: () =>
      `<label>Образ<input id="ntImage" data-d="image" value="${esc(draft.image)}" placeholder="Например: python:3.13-slim" autocomplete="off" spellcheck="false"></label><label>Команда<input id="ntImageCmd" data-d="imageCmd" value="${esc(draft.imageCmd)}" placeholder="${{ sweep: 'Например: python -c &quot;print({input}**2)&quot;', each: 'Например: -i /input/{input} /output/{input}' }[draft.scenario] || 'Как в образе'}" autocomplete="off" spellcheck="false"></label><p class="hint">Образ загрузится из реестра на устройствах с Docker. Контейнер читает ${value} из stdin; файлы из папки <code>/output</code> сохранятся в хранилище.${mark}</p>`,
    local: () =>
      profiles.length || draft.profile
        ? `<label>Программа<select id="ntProfile" data-d="profile">${[...new Set([...profiles, draft.profile].filter(Boolean))].map((p) => opt(p, p + (profiles.includes(p) ? '' : ' (не найдена)'), draft.profile)).join('')}</select></label><p class="hint">Программы установлены владельцами устройств; команды запуска заданы в профилях агентов.</p>`
        : `<p class="fit wait" id="ntProfile">Готовые программы на устройствах отсутствуют. Их описывает файл профилей агента (параметр <code>-profiles</code>).</p>`,
  }[draft.prog]();
  return ['Источник программы', '', tabsRow('ntProg', list, draft.prog, 'Источник программы') + body + (canAttach() ? attachField() : '')];
}

const jobLine = (id) => {
  const j = data.Jobs.find((x) => x.ID === id);
  if (!j) return { gone: true, name: isPh(id) ? id : 'Удалённая или недоступная задача', note: id };
  return { name: jobName(j), note: states[j.State], bad: j.State === 'failed' || j.State === 'cancelled' };
};
function sectInput() {
  const x = draft.prev ? jobLine(draft.prev) : null;
  const body = {
    none: '',
    text: `<textarea id="ntText" data-d="text" rows="5" aria-label="Входные данные" placeholder="Текст передаётся программе через stdin">${esc(draft.text)}</textarea>`,
    prev: `<div id="ntPrev" class="depList">${x ? `<span class="fileChip ${x.gone || x.bad ? 'gone' : ''}">${esc(x.name)}<small>${esc(x.note)}</small></span>` : ''}<button type="button" data-nt="prev">${x ? 'Выбрать другую' : 'Выбрать задачу'}</button></div>${x?.bad ? '<p class="hint badText">Исходная задача не завершена успешно, поэтому новая задача не будет запущена.</p>' : '<p class="hint">Запуск начнётся после завершения исходной задачи и получит её результат.</p>'}`,
  }[draft.input];
  return ['Входные данные', '', tabsRow('ntInput', [['none', 'Не требуются'], ['text', 'Текст'], ['prev', 'Результат другой задачи']], draft.input, 'Входные данные') + body];
}

function sectFiles() {
  if (draft.scenario === 'search' && draft.searchIn === 'text')
    return ['Где искать', '', searchTabs() + `<textarea id="ntText" data-d="text" rows="6" aria-label="Текст" placeholder="Вставьте текст">${esc(draft.text)}</textarea>`];
  const title = { search: 'Где искать', each: 'Папка с файлами' }[draft.scenario] || 'Входные данные';
  const top = draft.scenario === 'search' ? searchTabs() : '';
  if (isPh(draft.dataset)) return [title, '', `${top}<label>Файл или папка<input id="ntPick" data-d="dataset" value="${esc(draft.dataset)}"></label>`];
  if (!hasFiles()) return [title, '', `${top}<div class="fit wait" id="ntPick">Хранилище не содержит файлов. <a href="#storage">Загрузите их в хранилище</a>. Введённые данные сохранятся.</div>`];
  return [
    title,
    { files: 'Файл делится по границам строк. Поддерживаются текст, журналы, CSV и JSONL.', each: 'Каждый запуск получает один файл целиком.' }[draft.scenario] || '',
    `${top}<div class="picker" id="ntPick"><input type="search" id="ntPickQ" placeholder="Найти файл или папку" aria-label="Найти файл или папку" autocomplete="off" value="${esc(ntRows.query)}"><div class="pickList" id="ntPickList" role="radiogroup" aria-label="Файлы">${pickRows()}</div></div>`,
  ];
}
const searchTabs = () => tabsRow('ntWhere', [['files', 'В файлах хранилища'], ['text', 'Во вставленном тексте']], draft.searchIn, 'Где искать');
// The rows come from Main: what it said last is shown until it answers.
const ntRows = { key: '', query: '', rows: null, total: 0, timer: 0 };
function pickRows(q = ntRows.query) {
  ntRows.query = q;
  const key = filesRev() + '\n' + q.trim().toLowerCase();
  if (ntRows.key !== key) {
    ntRows.key = key;
    clearTimeout(ntRows.timer);
    ntRows.timer = setTimeout(async () => {
      try {
        const r = await searchItems(q);
        if (ntRows.key !== key) return;
        Object.assign(ntRows, r);
        if ($('ntPickList')) put($('ntPickList'), pickRows());
      } catch (e) {
        if (ntRows.key === key) ntRows.key = '';
      }
    }, ntRows.rows ? 200 : 0);
  }
  if (!ntRows.rows) return '<p class="quiet">Загрузка списка…</p>';
  const cur = !q.trim() && picked();
  const rows = cur ? [cur, ...ntRows.rows.filter((x) => x.ID !== cur.ID)] : ntRows.rows;
  return (
    rows
      .map(
        (x) =>
          `<label class="pickRow"><input type="radio" name="ntDataset" value="${esc(x.ID)}" ${x.ID === draft.dataset ? 'checked' : ''}>${icon(x.folder ? 'folder' : 'file', 16)}<span>${esc(x.Name)}</span><small>${itemNote(x)}</small></label>`,
      )
      .join('') + moreItems(ntRows) || '<p class="quiet">Ничего не найдено.</p>'
  );
}

function sectValues() {
  const body = {
    list: () => `<label class="button ghost fit">${icon('upload', 16)}Загрузить из файла<input type="file" accept=".txt,.csv,.tsv" hidden id="ntListFile"></label><textarea id="ntList" data-d="list" rows="6" aria-label="Список значений" placeholder="По одному запуску в строке. Несколько параметров разделяйте точкой с запятой:&#10;0.1; 32&#10;0.01; 64">${esc(draft.list)}</textarea>`,
    range: () => `<div class="cols"><label>От${ntNum('ntFrom', 'from', draft.from, 'step="any"')}</label><label>До${ntNum('ntTo', 'to', draft.to, 'step="any"')}</label><label>Шаг${ntNum('ntStep', 'step', draft.step, 'step="any"')}</label></div>`,
    matrix: () =>
      `<div id="ntMatrix" class="matrix">${draft.matrix
        .map(
          (m, i) => `<div class="mxRow" data-mx="${i}"><input data-m="name" value="${esc(m.name)}" placeholder="имя" aria-label="Имя параметра" spellcheck="false" autocomplete="off"><select data-m="kind" aria-label="Вид значений">${opt('list', 'Список', m.kind)}${opt('range', 'Диапазон', m.kind)}</select>${m.kind === 'range' ? `<span class="mxRange">${[['from', 'от'], ['to', 'до'], ['step', 'шаг']].map(([k, t]) => `<input type="number" step="any" data-m="${k}" value="${m[k] ?? (k === 'step' ? 1 : '')}" aria-label="${t}" placeholder="${t}">`).join('')}</span>` : `<input data-m="list" value="${esc(m.list || '')}" placeholder="0.1, 0.01 или adam, sgd" aria-label="Значения через запятую" autocomplete="off">`}<output>${axisCount(m)}</output><button type="button" class="ghost icon" data-mxdel="${i}" aria-label="Убрать параметр">${icon('close', 14)}</button></div>`,
        )
        .join('')}<button type="button" class="ghost fit" data-mxadd>${icon('plus', 16)}Параметр</button></div>`,
  }[draft.values]();
  return [
    'Значения',
    draft.values === 'matrix' ? 'Запуски получат все сочетания значений.' : 'На каждое значение приходится отдельный запуск.',
    tabsRow('ntValues', [['list', 'Список'], ['range', 'Диапазон чисел'], ['matrix', 'Все комбинации']], draft.values, 'Значения') + body + '<div id="ntPreview"></div>',
  ];
}
function previewHTML() {
  const n = sweepCount();
  if (!n) return '';
  const show = Math.min(n, 5);
  return `<p class="hint"><b>${count(n, 'запуск', 'запуска', 'запусков')}</b>${draft.values === 'matrix' ? ': ' + draft.matrix.filter((m) => m.name).map(axisCount).join(' × ') : ''}</p><ol class="preview">${Array.from({ length: show }, (_, i) => `<li>${esc(sweepValue(i))}</li>`).join('')}${n > show ? `<li class="muted">и ещё ${nf(n - show, 0)}</li>` : ''}</ol>`;
}

function concField() {
  return `<label>Предел одновременных запусков<input id="ntConc" data-d="conc" type="number" min="1" max="${maxRuns()}" value="${draft.conc}" placeholder="Без ограничения"></label>`;
}
function sectMerge() {
  const list = Object.entries(mergeCards).filter(([k]) => (k !== 'separate' && k !== 'table') || draft.scenario === 'sweep');
  const parts = mergeOf() !== 'separate';
  return [
    'Распределение и сборка результата',
    '',
    `<div class="mergeCards" role="radiogroup" aria-label="Объединение">${list
      .map(([k, [t, ex, d]]) => `<label title="${d}"><input type="radio" name="ntMerge" value="${k}" ${mergeOf() === k ? 'checked' : ''}><span><b>${t}</b><code>${esc(ex)}</code><small>${d}</small></span></label>`)
      .join('')}</div>${parts ? concField() : ''}`,
    parts
      ? moreOf(
          'sectMerge',
          'Поведение запусков',
          `<label class="check"><input type="checkbox" data-d="keepGoing" ${draft.keepGoing ? 'checked' : ''}>Продолжать при ошибках отдельных запусков</label><label class="check"><input type="checkbox" data-d="spec" ${draft.spec ? 'checked' : ''}>Дублировать отстающие запуски</label>${canMesh() ? `<label class="check" id="ntMesh"><input type="checkbox" data-d="mesh" ${draft.mesh ? 'checked' : ''}><span>Запуски обмениваются данными <small class="muted">класс Mesh из orbita.py, одновременный запуск</small></span></label>` : ''}`,
          [!draft.keepGoing, !draft.spec, draft.mesh],
        )
      : null,
  ];
}

function sectEnv() {
  const d = draft;
  const tools = [...new Set(data.Nodes.flatMap((n) => Object.keys(n.Tools || {})))].sort();
  const useEnv = d.prog !== 'local';
  const basic = `${isNode() ? `<label>Библиотеки npm<input id="ntPackages" data-d="packages" value="${esc(d.packages)}" placeholder="Например: lodash sharp@^0.33" autocomplete="off" spellcheck="false"></label><p class="hint">Устанавливаются однократно и сохраняются для последующих запусков.</p>` : ''}${isPython() ? `<label>Библиотеки Python<input id="ntPackages" data-d="packages" value="${esc(d.packages)}" placeholder="Например: numpy pandas==2.2.*" autocomplete="off" spellcheck="false"></label><p class="hint">Устанавливаются однократно и сохраняются для последующих запусков.${d.prog !== 'code' ? ' Значение <code>requirements.txt</code> подключает список из проекта.' : ''}</p>` : ''}${['upload', 'git'].includes(d.prog) && !isWasm() ? `<label>Подготовка проекта<input id="ntSetup" data-d="setup" value="${esc(d.setup)}" placeholder="Например: npm ci" autocomplete="off" spellcheck="false"></label><p class="hint">Выполняется однократно для каждой версии кода; последующие запуски используют готовую папку.</p>` : ''}`;
  const more = `<label>Требуемые программы и версии<input id="ntTools" data-d="tools" value="${esc(d.tools)}" list="ntToolList" placeholder="Например: python>=3.12, ffmpeg" autocomplete="off" spellcheck="false"></label><datalist id="ntToolList">${tools.map((t) => `<option value="${esc(t)}">`).join('')}</datalist>
${
  useEnv
    ? `<label>Переменные окружения<textarea id="ntEnv" data-d="env" rows="3" placeholder="KEY=значение, по одной в строке" spellcheck="false">${esc(d.env)}</textarea></label>
<div class="lbl">Секреты</div><div class="rowsEdit">${d.secrets.map((s, i) => `<div class="kv" data-sec="${i}"><input data-s="env" value="${esc(s.env)}" placeholder="ПЕРЕМЕННАЯ" aria-label="Переменная" spellcheck="false"><select data-s="name" id="ntSec${i}" aria-label="Секрет">${secretOptions(s.name)}</select><button type="button" class="ghost icon" data-secdel="${i}" aria-label="Убрать">${icon('close', 14)}</button></div>`).join('')}<span class="row"><button type="button" class="ghost" data-nt="secadd">${icon('plus', 16)}Добавить секрет</button><a href="#jobs/secrets" class="button ghost">Все секреты</a></span></div><p class="hint">Значение передаётся только на доверенные устройства. В задаче сохраняется только имя.</p>`
    : ''
}
${useEnv && !isWasm() ? `<div class="lbl">Папки хранилища внутри задачи</div><div class="rowsEdit">${d.mounts.map((m, i) => `<div class="kv" data-mnt="${i}"><input data-f="folder" value="${esc(m.folder)}" list="ntFolders" placeholder="Папка" aria-label="Папка хранилища"><select data-f="write" aria-label="Доступ">${opt('', 'Чтение', m.write ? '1' : '')}${opt('1', 'Чтение и запись', m.write ? '1' : '')}</select><select data-f="mode" aria-label="Способ">${opt('', 'Автоматически', m.mode)}${opt('mount', 'Только подключение', m.mode)}${opt('copy', 'Копия файлов', m.mode)}</select><button type="button" class="ghost icon" data-mntdel="${i}" aria-label="Убрать">${icon('close', 14)}</button></div>`).join('')}<datalist id="ntFolders" data-folders>${folderOptions()}</datalist><button type="button" class="ghost" data-nt="mntadd">${icon('plus', 16)}Добавить папку</button></div><p class="hint">Пути указаны в переменных <code>CLUSTER_MOUNT</code> (первая папка) и <code>CLUSTER_MOUNTS</code> (все). Без FUSE файлы копируются до запуска, изменённые отправляются после него.</p>` : ''}`;
  return ['Среда выполнения', '', basic || '<p class="hint">Для этой программы дополнительная подготовка не требуется.</p>', moreOf('sectEnv', 'Версии, переменные, секреты, папки', more, [d.tools, d.env, d.secrets.length, d.mounts.length])];
}

const timeUnits = { 60: 'мин', 3600: 'ч', 86400: 'дн' };
const timeUnit = (s) => (s % 86400 === 0 ? 86400 : s % 3600 === 0 ? 3600 : 60);
function whereFields() {
  const d = draft,
    labelsAll = [...new Set(data.Nodes.flatMap((n) => n.Labels || []))].sort();
  return `<label>Устройство<select id="ntTarget" data-d="target"><option value="">Любое подходящее</option>${data.Nodes.map((n) => opt(n.Name, n.Name, d.target)).join('')}${d.target && !data.Nodes.some((n) => n.Name === d.target) ? opt(d.target, d.target + ' (не в сети)', d.target) : ''}</select></label><label>Метки устройств<input id="ntLabelsIn" data-d="labels" value="${esc(d.labels)}" list="ntLabels" placeholder="${esc(labelsAll.join(', ') || 'Например: ssd')}" autocomplete="off"></label><datalist id="ntLabels">${labelsAll.map((l) => `<option value="${esc(l)}">`).join('')}</datalist>`;
}
const sectWhere = () => ['Место выполнения', '', `<div class="cols">${whereFields()}</div>${isMany() ? concField() : ''}`];
function sectSize() {
  const quota = role === 'tenant' ? data.Account?.Quota : null;
  const cards = data.Nodes.flatMap((n) => (n.Cards || []).map((c) => c.Name));
  const gpus = [...new Set(data.Nodes.filter((n) => n.GPU).map((n) => n.GPU + (n.GPUMiB ? ', ' + mib(n.GPUMiB) : '')))];
  const gpuOK = !quota || quota.GPU;
  const u = isPh(draft.timeout) ? 1 : timeUnit(+draft.timeout);
  const gpu = draft.gpuMode !== 'none';
  return [
    isMany() ? 'Ресурсы запуска' : 'Ресурсы',
    '',
    `<div class="pills" id="ntSize" role="radiogroup" aria-label="Готовые размеры">${Object.entries(sizes)
      .map(([k, [t, c, m]]) => `<label title="${c} CPU, ${mib(m)}"><input type="radio" name="ntSize" value="${k}" ${draft.size === k ? 'checked' : ''}>${t}</label>`)
      .join('')}<label><input type="radio" name="ntSize" value="custom" ${draft.size === 'custom' ? 'checked' : ''}>Своя</label></div>
<div class="resGrid"><label>Процессор<span class="unitInput">${ntNum('ntCPU', 'cpu', draft.cpu, `min="1" max="4096" ${isWasm() ? 'disabled' : ''}`)}<span>CPU</span></span></label>
<label>Память<span class="unitInput"><input id="ntMem" data-gib="mem" ${isPh(draft.mem) ? '' : 'type="number" min="0.125" step="0.125"'} value="${isPh(draft.mem) ? esc(draft.mem) : +(draft.mem / 1024).toFixed(3)}"><span>${isPh(draft.mem) ? 'МиБ' : 'ГиБ'}</span></span></label>
<label>Диск для временных файлов<span class="unitInput">${ntNum('ntDisk', 'disk', draft.disk, 'min="0" step="0.5"')}<span>ГиБ</span></span></label>
<label>Ограничение времени<span class="unitInput"><input id="ntTimeout" ${isPh(draft.timeout) ? '' : 'type="number" min="1"'} value="${isPh(draft.timeout) ? esc(draft.timeout) : draft.timeout / u}">${isPh(draft.timeout) ? '<span>с</span>' : `<select id="ntTimeUnit" aria-label="Единица времени">${Object.entries(timeUnits).map(([v, t]) => opt(v, t, u)).join('')}</select>`}</span></label>
<label>Видеокарта<select id="ntGPU" ${gpuOK && !isWasm() ? '' : 'disabled'}>${opt('none', 'Не требуется', draft.gpuMode)}${opt('part', 'Часть видеопамяти', draft.gpuMode)}${opt('whole', 'Вся карта', draft.gpuMode)}</select></label>
${draft.gpuMode === 'part' ? `<label>Видеопамять<span class="unitInput">${ntNum('ntVRAM', 'vram', draft.vram, 'min="0.5" step="0.5"')}<span>ГиБ</span></span></label>` : ''}</div>
<p class="hint">${!gpuOK ? 'Видеокарта не входит в установленные лимиты.' : gpus.length ? `Видеокарты в кластере: ${esc(gpus.join('; '))}.` : 'Устройства с доступной видеокартой отсутствуют.'}${draft.gpuMode === 'part' ? ' Объём учитывается при распределении задач; потребление видеопамяти программой не ограничивается.' : ''}</p>${
      gpu
        ? `<fieldset class="plain" id="ntVendors"><legend>Производитель видеокарты ${tip('CUDA — NVIDIA, ROCm — AMD, oneAPI — Intel, Metal — Apple. Вариант «Любой» подходит для Vulkan и OpenCL. Производитель выделенной карты указан в переменной <code>CLUSTER_GPU_VENDOR</code>.')}</legend>${draft.gpuVendors.some(isPh) ? `<code>${esc(draft.gpuVendors.join(', '))}</code>` : `<div class="pills">${[['any', 'Любой'], ...Object.entries(gpuMakers).filter(([k]) => ['nvidia', 'amd', 'intel', 'apple'].includes(k) || clusterVendors().includes(k) || draft.gpuVendors.includes(k))].map(([k, t]) => `<label><input type="checkbox" data-gpuvendor="${k}" ${vendorsNow().includes(k) ? 'checked' : ''}>${t}</label>`).join('')}</div>`}</fieldset>`
        : ''
    }`,
    moreOf(
      'sectSize',
      gpu ? 'Устройство и видеокарты' : 'Выбор устройства',
      `<div class="cols">${whereFields()}</div>${gpu ? `<div class="cols"><label>Число видеокарт<input id="ntGPUCount" data-d="gpuCount" type="number" min="1" max="64" value="${draft.gpuCount}"></label><label>Модель содержит<input data-d="gpuModel" value="${esc(draft.gpuModel)}" list="ntCards" placeholder="Любая"></label><label>Конкретная карта<input data-d="gpuIndex" value="${esc(draft.gpuIndex)}" placeholder="Номер или UUID"></label><datalist id="ntCards">${[...new Set(cards)].map((c) => `<option value="${esc(c)}">`).join('')}</datalist></div>` : ''}`,
      [draft.target, draft.labels, gpu && (+draft.gpuCount > 1 || draft.gpuModel || draft.gpuIndex)],
    ),
  ];
}
function sectResult() {
  const d = draft;
  return [
    'Результат',
    '',
    `<label>Папка для файлов результата<input id="ntOutDir" data-d="outDir" value="${esc(d.outDir)}" list="ntOutDirs" placeholder="По имени задачи" autocomplete="off"></label><datalist id="ntOutDirs" data-folders>${folderOptions()}</datalist><label class="check"><input type="checkbox" data-d="dataOnly" ${d.dataOnly ? 'checked' : ''}><span>Считать результатом только stdout <small class="muted">сообщения из stderr останутся в журнале</small></span></label>`,
    moreOf('sectResult', 'Проект и уведомление', `<label>Проект для сравнения запусков<input data-d="project" value="${esc(d.project)}" list="ntProjects" maxlength="100" placeholder="Без проекта"></label><datalist id="ntProjects">${[...new Set(data.Jobs.map((j) => j.Project).filter(Boolean))].map((x) => `<option value="${esc(x)}">`).join('')}</datalist><label>Адрес уведомления о завершении<input id="ntNotify" data-d="notify" type="url" value="${esc(d.notify)}" placeholder="https://…" autocomplete="off"></label>`, [d.project, d.notify]),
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
  return ['Объём расчёта', 'Расчёт распределяется между устройствами. Ожидаемый результат: 3,14159…', `${tabsRow('ntLevel', Object.entries(checkLevels).map(([k, [t]]) => [k, t]), draft.level, 'Проверка')}<div class="resGrid"><label>Шагов<input id="ntSteps" type="number" min="2" max="10000000000" value="${checkSteps()}"></label><label>Частей<input data-d="parts" type="number" min="2" max="${maxRuns()}" value="${draft.parts}" placeholder="Автоматически"></label></div>`];
}

const failNames = { program: 'ошибка программы', environment: 'ошибка окружения', network: 'сеть', resources: 'нехватка ресурсов', timeout: 'превышено время', agent: 'устройство отключилось' };
function sectAuto() {
  const d = draft,
    prog = hasProgram();
  const deps = d.after.map((id) => [id, jobLine(id)]);
  return [
    'Автоматизация',
    '',
    `<div class="lbl" id="ntAfterL">Начать после задач</div><div id="ntAfter" class="depList" aria-labelledby="ntAfterL">${deps.map(([id, x]) => `<span class="fileChip ${x.gone || x.bad ? 'gone' : ''}" title="${esc(id)}">${esc(x.name)}<small>${esc(x.gone ? 'удалена' : x.note)}</small><button type="button" data-depdel="${esc(id)}" aria-label="Убрать ${esc(x.name)}">${icon('close', 12)}</button></span>`).join('')}<button type="button" data-nt="after">${icon('plus', 16)}${deps.length ? 'Ещё' : 'Выбрать задачи'}</button></div>${deps.some(([, x]) => x.bad) ? '<p class="hint badText">Список содержит отменённую задачу или задачу с ошибкой. Новая задача не будет запущена, пока такая задача не исключена.</p>' : ''}
<div class="cols"><label>Повторять<select id="ntCronPreset">${[['', 'Не повторять'], ...taskPresets, ...(d.cron && !taskPresets.some(([v]) => v === d.cron) ? [[d.cron, 'Своё расписание']] : [])].map(([v, t]) => opt(v, t, d.cron)).join('')}</select></label><label>Расписание cron<input id="ntCron" data-d="cron" value="${esc(d.cron)}" placeholder="0 3 * * *" autocomplete="off" spellcheck="false"></label></div>
${d.cron ? `<div class="cols"><label>Часовой пояс<input id="ntZone" data-d="zone" value="${esc(d.zone)}" list="ntZones" placeholder="Как на Main"></label><datalist id="ntZones">${zones().filter(Boolean).map((z) => `<option value="${z}">`).join('')}</datalist><label>Если предыдущий запуск не завершён<select id="ntOverlap" data-d="overlap">${Object.entries(overlaps).map(([k, t]) => opt(k, t, d.overlap)).join('')}</select></label><label>Первый запуск<select id="ntLater">${opt('', 'Сейчас', d.later ? '1' : '')}${opt('1', 'По расписанию', d.later ? '1' : '')}</select></label></div>` : ''}`,
    moreOf(
      'sectAuto',
      'Приоритет и повторы при ошибках',
      `<div class="cols"><label>Приоритет (−10…10)<input id="ntPriority" data-d="priority" type="number" min="-10" max="10" value="${d.priority}"></label><label>Повторов при ошибке<input id="ntRetries" data-d="retries" type="number" min="0" value="${d.retries}"></label><label>Задержка перед повтором<span class="unitInput"><input data-d="retryDelay" type="number" min="0" max="86400" value="${d.retryDelay}"><span>с</span></span></label></div><fieldset class="plain"><legend>Типы ошибок для повтора ${tip('Если типы не выбраны, повтор выполняется при любой ошибке. Задержка удваивается с каждой попыткой.')}</legend><div class="checks">${Object.entries(failNames).map(([k, t]) => `<label class="check"><input type="checkbox" name="ntRetryOn" value="${k}" ${d.retryOn.includes(k) ? 'checked' : ''}>${t}</label>`).join('')}</div></fieldset>${prog ? `<label class="check"><input type="checkbox" data-d="checkpoints" ${d.checkpoints ? 'checked' : ''}><span>Программа сохраняет контрольные точки <small class="muted">класс Checkpoint из orbita.py; остальные программы начинают повтор с начала</small></span></label>` : ''}`,
      [+d.priority, +d.retries, d.retryOn.length, d.checkpoints],
    ),
  ];
}

/* The panel on the right */
let planAt = 0,
  planTimer,
  planSeq = 0;
// checkDraft asks Main where the runs would go. The form only describes the
// task; every rule of placement lives on the server.
function checkDraft(soon) {
  clearTimeout(planTimer);
  planTimer = setTimeout(async () => {
    if (!$('ntPlan') || view !== 'new') return;
    if (problem()) return renderPlan();
    const seq = ++planSeq;
    planAt = Date.now();
    try {
      const p = await work('launch', { Spec: draftDoc(), Check: true, HasBinary: !!draft.file });
      if (seq !== planSeq) return;
      plan = p;
      planErr = p.Errors || [];
    } catch (err) {
      if (seq !== planSeq) return;
      plan = null;
      planErr = err.list || [{ Text: err.message }];
    }
    renderPlan();
  }, soon ? 350 : 0);
}
// fieldOf leads from a field of the description to the one of the form.
const formFields = {
  'program.code': 'ntCode', 'program.file': 'ntFile', 'program.module': 'ntFile', 'program.git': 'ntRepo', 'program.git.ref': 'ntRef', 'program.git.token': 'ntToken', 'program.command': 'ntCommand', 'program.folder': 'ntFolder', 'program.image': 'ntImage', 'program.profile': 'ntProfile', 'program.search': 'ntPattern', 'program.pi': 'ntSteps',
  'input.matrix': 'ntMatrix', 'input.range': 'ntTo', 'input.values': 'ntList', 'input.files': 'ntPick', 'input.from': 'ntPrev', input: 'ntText', 'distribute.parallel': 'ntConc', distribute: 'ntConc',
  'environment.packages': 'ntPackages', 'environment.setup': 'ntSetup', 'environment.tools': 'ntTools', 'environment.secrets': 'ntSec0', 'environment.env': 'ntEnv', 'environment.mounts': 'ntTools', 'environment.files': 'ntFile',
  'resources.cpu': 'ntCPU', 'resources.memory_mib': 'ntMem', 'resources.disk_mib': 'ntDisk', 'resources.gpu': 'ntGPU', 'resources.timeout': 'ntTimeout', 'resources.device': 'ntTarget', 'resources.labels': 'ntLabelsIn',
  'result.notify': 'ntNotify', 'result.folder': 'ntOutDir', 'control.after': 'ntAfter', 'control.retries': 'ntRetries', 'control.retry': 'ntRetries', 'control.priority': 'ntPriority', name: 'ntName',
  'schedule.cron': 'ntCron', 'schedule.zone': 'ntZone', 'schedule.overlap': 'ntOverlap',
};
function fieldOf(path = '') {
  let p = path.replace(/^task\./, '');
  for (; p; p = p.replace(/(\.|\[)[^.[]*$/, (m) => '')) {
    if (formFields[p]) return formFields[p];
    if (!/[.[]/.test(p)) break;
  }
  return '';
}
function renderPlan() {
  const box = $('ntPlan');
  if (!box) return;
  const bad = problem();
  if ($('ntPreview')) put($('ntPreview'), previewHTML());
  for (const m of document.querySelectorAll('.mxRow')) m.querySelector('output').value = axisCount(draft.matrix[+m.dataset.mx] || {});
  const src = usesFiles() ? picked() : null;
  const out = draft.scenario === 'check' ? 'Число π' : draft.scenario === 'search' ? (draft.count === 'matches' ? 'Число вхождений' : 'Число строк') : !isMany() ? 'Вывод программы' : { sum: 'Сумма чисел', lines: 'Общий текст', json: 'Список JSON', table: 'Таблица CSV с параметрами', separate: 'Отдельный результат каждой задачи' }[mergeOf()];
  const n = runCount();
  put(
    box,
    `${src ? `<div class="planLine"><span class="lbl2">Данные</span><b>${esc(baseName(src.Name))}</b><small>${src.folder ? count(src.Files, 'файл', 'файла', 'файлов') + ', ' : ''}${size(src.Size)}</small></div>` : ''}
${bad || !plan ? (n ? `<div class="planLine"><span class="lbl2">Запуски</span><b>${count(n, 'запуск', 'запуска', 'запусков')}</b></div>` : '') : planHTML(plan)}
<div class="planLine"><span class="lbl2">Результат</span><b>${out}</b>${draft.after.length || (draft.scenario === 'run' && draft.input === 'prev') ? '<small>начнётся после выбранных задач</small>' : ''}${draft.cron ? '<small>повторяется по расписанию</small>' : ''}</div>`,
  );
  $('ntName').placeholder = defaultName();
  // Mistakes stand next to their fields.
  for (const x of document.querySelectorAll('#ntForm .fieldErr.auto')) x.remove();
  const list = bad ? [] : planErr;
  for (const e of list) {
    const el = $(fieldOf(e.Field));
    if (!el || el.id === 'ntName') continue;
    const at = el.closest('label, .pfield, .codeBox, .picker, .depList, .matrix') || el;
    at.insertAdjacentHTML('afterend', `<small class="fieldErr auto" role="alert">${esc(e.Text)}</small>`);
    el.closest('details')?.setAttribute('open', '');
  }
  const first = bad || (list[0] ? [list[0].Text, fieldOf(list[0].Field)] : null);
  const ok = !first && plan?.State === 'ready';
  $('ntState').className = 'ntState ' + (ok ? 'ok' : 'wait');
  put($('ntState'), first ? (first[1] ? `<button type="button" class="link" data-ntfix="${first[1]}">${esc(first[0])}</button>` : esc(first[0])) : esc(plan ? plan.Text : 'Проверка…'));
}
function defaultName() {
  const d = draft;
  if (d.scenario === 'check') return 'Проверка кластера';
  if (d.scenario === 'search') return d.pattern ? `Поиск «${d.pattern.slice(0, 60)}»` : 'Поиск текста';
  const p = { code: 'Скрипт ' + codeLangs[d.lang][0], upload: d.file?.name || d.module?.File || 'Программа', git: d.repo.replace(/^.*github\.com\//, '') || 'Проект из GitHub', image: d.image || 'Контейнер', local: d.profile || 'Программа' }[d.prog];
  if (usesFiles() && picked()) return `${p}: ${baseName(picked().Name)}`;
  return p;
}

/* Events of the page */
const radioFields = { ntProg: 'prog', ntInput: 'input', ntWhere: 'searchIn', ntValues: 'values', ntMerge: 'merge', ntSize: 'size', ntCount: 'count', ntLevel: 'level', ntDataset: 'dataset' };
const redraws = new Set(['ntProg', 'ntInput', 'ntWhere', 'ntValues', 'ntSize', 'ntMerge']);
function redrawNew() {
  const y = scrollY,
    f = document.activeElement,
    sel = f?.name ? `[name="${f.name}"]:checked` : f?.id ? '#' + f.id : '';
  renderNew(true);
  scrollTo(0, y);
  if (sel) document.querySelector(sel)?.focus({ preventScroll: true });
}
function changed() {
  renderPlan();
  checkDraft(true);
  saveDrafts();
}
function bindNew() {
  const f = $('ntForm');
  for (const d of f.querySelectorAll('details[data-more]')) listen(d, 'toggle', () => (d.open ? openMore.add(d.dataset.more) : openMore.delete(d.dataset.more)));
  listen(f, 'input', (e) => {
    const t = e.target;
    if (t.id === 'ntPickQ') return void (put($('ntPickList'), pickRows(t.value), true));
    if (t.id === 'ntCode') draft.code[codeKey()] = t.value;
    if (t.dataset.d) draft[t.dataset.d] = t.type === 'checkbox' ? t.checked : t.value;
    if (t.id === 'ntEnv') draft.lostEnv = draft.lostEnv.filter((k) => !new RegExp('^\\s*' + k + '\\s*=', 'm').test(t.value));
    if (t.id === 'ntRepo' || t.id === 'ntRef') draft.sha = '';
    if (t.dataset.gib) draft[t.dataset.gib] = isPh(t.value) ? t.value : Math.max(128, Math.round((+t.value || 0) * 1024));
    if (t.dataset.d === 'cpu' || t.dataset.gib === 'mem') {
      // The presets follow the exact numbers.
      draft.size = Object.keys(sizes).find((k) => sizes[k][1] === +draft.cpu && sizes[k][2] === +draft.mem) || 'custom';
      f.querySelector(`[name=ntSize][value=${draft.size}]`).checked = true;
    }
    if (t.id === 'ntTimeout' || t.id === 'ntTimeUnit') draft.timeout = isPh($('ntTimeout').value) ? $('ntTimeout').value : Math.max(1, Math.round((+$('ntTimeout').value || 1) * +($('ntTimeUnit')?.value || 60)));
    if (t.id === 'ntSteps') Object.assign(draft, { level: 'custom', steps: +t.value }), (f.querySelector('[name=ntLevel][value=custom]').checked = true);
    if (t.name === 'ntLevel') Object.assign(draft, { level: t.value }), ($('ntSteps').value = checkSteps());
    if (t.name === 'ntRetryOn') draft.retryOn = [...f.querySelectorAll('[name=ntRetryOn]:checked')].map((x) => x.value);
    if (t.id === 'ntLater') draft.later = t.value === '1';
    const mx = t.closest('[data-mx]'),
      sec = t.closest('[data-sec]'),
      mnt = t.closest('[data-mnt]');
    if (mx) {
      draft.matrix[+mx.dataset.mx][t.dataset.m] = t.value;
      if (t.dataset.m === 'kind') return redrawNew();
    }
    if (sec) draft.secrets[+sec.dataset.sec][t.dataset.s] = t.value;
    if (mnt) draft.mounts[+mnt.dataset.mnt][t.dataset.f] = t.dataset.f === 'write' ? !!t.value : t.value;
    if (radioFields[t.name]) {
      draft[radioFields[t.name]] = t.value;
      if (t.name === 'ntSize' && sizes[t.value]) [, draft.cpu, draft.mem] = sizes[t.value];
      if (redraws.has(t.name)) return saveDrafts(), redrawNew();
    }
    if (t.id === 'ntConvert') return (draft.convert = t.checked), saveDrafts(), redrawNew();
    if (t.id === 'ntLang') return (draft.lang = t.value), saveDrafts(), redrawNew();
    if (t.id === 'ntGPU') {
      const have = clusterVendors();
      // Without NVIDIA in the cluster its silent default would never start.
      if (draft.gpuMode === 'none' && !draft.gpuVendors.length && have.length && !have.includes('nvidia')) draft.gpuVendors = have;
      return (draft.gpuMode = t.value), saveDrafts(), redrawNew(), draft.gpuMode === 'part' && $('ntVRAM').focus();
    }
    if (t.dataset.gpuvendor) {
      const k = t.dataset.gpuvendor,
        now = vendorsNow().filter((v) => v !== 'any' && v !== k);
      draft.gpuVendors = k === 'any' ? (t.checked ? ['any'] : ['nvidia']) : t.checked ? [...now, k] : now.length ? now : ['any'];
      return changed(), redrawNew();
    }
    if (t.id === 'ntCronPreset') return (draft.cron = t.value), (draft.zone ||= Intl.DateTimeFormat().resolvedOptions().timeZone || ''), saveDrafts(), redrawNew();
    changed();
  });
  listen(f, 'change', (e) => {
    if (e.target.id === 'ntCron') redrawNew();
  });
  listen($('ntListFile'), 'change', async (e) => {
    draft.list = (await e.target.files[0].text()).trim();
    redrawNew();
  });
  listen($('ntAttachUp'), 'change', async (e) => {
    try {
      for (const file of e.target.files) {
        toast(`Загрузка ${file.name}…`);
        const res = await fetch('/storage/upload?' + new URLSearchParams({ name: 'Файлы задач/' + file.name }), { method: 'POST', headers: { Authorization: 'Bearer ' + key }, body: file });
        if (!res.ok) throw Error((await res.text()).slice(0, 300));
        const f = await res.json();
        keepItem({ ID: f.ID, Name: f.Name, Size: f.Size, Chunks: f.Chunks?.length || 0, Created: f.Created });
        draft.attach.push(f.ID);
      }
      toast('Файлы приложены');
    } catch (err) {
      fail(err);
    }
    saveDrafts();
    redrawNew();
  });
  listen($('ntFile'), 'change', (e) => takeFile(e.target.files[0]));
  listen($('ntCode'), 'keydown', (e) => {
    // Tab indents; Escape first lets the keyboard leave the field.
    if (e.key === 'Escape') e.target.dataset.leave = 1;
    if (e.key !== 'Tab' || e.shiftKey || e.target.dataset.leave) return void (e.key !== 'Escape' && delete e.target.dataset.leave);
    e.preventDefault();
    e.target.setRangeText('    ', e.target.selectionStart, e.target.selectionEnd, 'end');
    draft.code[codeKey()] = e.target.value;
    saveDrafts();
  });
  const drop = $('ntDrop');
  if (drop) {
    drop.ondragover = (e) => (e.preventDefault(), drop.classList.add('over'));
    drop.ondragleave = () => drop.classList.remove('over');
    drop.ondrop = (e) => (e.preventDefault(), takeFile(e.dataTransfer.files[0]));
  }
  f.onsubmit = (e) => (e.preventDefault(), launchDraft(false));
}
function takeFile(file) {
  if (!file) return;
  draft.file = file;
  draft.lostFile = '';
  draft.module = null;
  saveDrafts();
  redrawNew();
}
document.addEventListener('input', (e) => {
  if (e.target.id === 'ntName') (draft.name = e.target.value), saveDrafts();
});
// pickJobs finds tasks by name or ID among the whole history.
function pickJobs(title, chosen, limit, done) {
  const set = new Set(chosen);
  formModal(title, `<form class="grid"><div class="picker"><input type="search" id="pjQ" placeholder="Название или ID" aria-label="Название или ID" autocomplete="off"><div class="pickList" id="pjList"></div></div><p class="hint" id="pjNote" role="status"></p>${limit > 1 ? '<div class="actions"><button class="primary">Выбрать</button></div>' : ''}</form>`, async () => {
    if (limit > 1) done([...set]), closeLayer($('modal'));
  });
  const paint = () => {
    const q = $('pjQ').value.trim().toLowerCase();
    const list = data.Jobs.filter((j) => !['build', 'fetch'].includes(j.Kind) && (!q || (jobName(j) + ' ' + j.ID).toLowerCase().includes(q))).sort((a, b) => set.has(b.ID) - set.has(a.ID) || b.Created - a.Created);
    put($('pjList'), list
        .slice(0, 100)
        .map((j) => {
          const bad = j.State === 'failed' || j.State === 'cancelled';
          return `<label class="pickRow ${bad ? 'dim' : ''}"><input type="${limit > 1 ? 'checkbox' : 'radio'}" name="pj" value="${j.ID}" ${set.has(j.ID) ? 'checked' : ''} ${bad && !set.has(j.ID) ? 'disabled' : ''}><span>${esc(jobName(j))}</span><small>${states[j.State]}${bad ? ': после неё запуск невозможен' : ''}, ${ago(j.Created)}</small></label>`;
        })
        .join('') || '<p class="quiet">Ничего не найдено.</p>', true);
    $('pjNote').textContent = limit > 1 ? `Выбрано ${set.size} из ${limit}${list.length > 100 ? '. Показаны первые 100, уточните поиск' : ''}` : '';
  };
  $('pjQ').oninput = paint;
  $('pjList').onchange = (e) => {
    if (limit === 1) return done([e.target.value]), closeLayer($('modal'));
    if (e.target.checked && set.size >= limit) {
      e.target.checked = false;
      return ($('pjNote').textContent = `Задача может ожидать не более ${limit} других задач`);
    }
    e.target.checked ? set.add(e.target.value) : set.delete(e.target.value);
    $('pjNote').textContent = `Выбрано ${set.size} из ${limit}`;
  };
  paint();
}
document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-ntreset],[data-ntfix],[data-ntedit],[data-ntexample],[data-ntattach],[data-ntdetach],[data-nt],[data-depdel],[data-mxadd],[data-mxdel],[data-secdel],[data-mntdel]');
  if (!b) return;
  e.preventDefault();
  const d = b.dataset;
  const redo = () => (saveDrafts(), redrawNew());
  try {
    if (d.ntreset !== undefined) return delete draft.code[codeKey()], redo();
    if (d.ntexample) {
      const [name, , set] = examples[+d.ntexample];
      setDraft({ ...freshDraft(), name, ...structuredClone(set) });
      saveDrafts();
      return go('new/' + draft.scenario);
    }
    if (d.ntdetach) return (draft.attach = draft.attach.filter((x) => x !== d.ntdetach)), redo();
    if (d.ntattach !== undefined) return attachDialog();
    if (d.ntfix) return showField(d.ntfix);
    if (d.ntedit) return await editJob(d.ntedit);
    if (d.depdel) return (draft.after = draft.after.filter((x) => x !== d.depdel)), redo();
    if (d.mxadd !== undefined) return draft.matrix.push({ name: '', kind: 'list', list: '' }), redo();
    if (d.mxdel) return draft.matrix.splice(+d.mxdel, 1), redo();
    if (d.secdel) return draft.secrets.splice(+d.secdel, 1), redo();
    if (d.mntdel) return draft.mounts.splice(+d.mntdel, 1), redo();
    switch (d.nt) {
      case 'after':
        return pickJobs('Начать после задач', draft.after, 20, (list) => ((draft.after = list), redo()));
      case 'prev':
        return pickJobs('Выбор исходной задачи', [draft.prev], 1, ([id]) => ((draft.prev = id), redo()));
      case 'secadd':
        openMore.add('sectEnv');
        return draft.secrets.push({ env: '', name: '' }), redo();
      case 'mntadd':
        openMore.add('sectEnv');
        return draft.mounts.push({ folder: '', write: false, mode: '' }), redo();
      case 'unpin':
        return (draft.sha = ''), redo();
      case 'drafts':
        return draftsDialog();
      case 'forget': {
        const all = readDrafts();
        delete all.current;
        writeDrafts(all);
        draft = freshDraft();
        return renderNew(true);
      }
      case 'plan': {
        const on = document.querySelector('.ntPlan').classList.toggle('open');
        b.setAttribute('aria-expanded', on);
        b.textContent = on ? 'Скрыть план' : 'Показать план';
        return;
      }
      case 'params':
        return paramsEditor(draft.rest?.params, (list) => ((draft.rest = { ...(draft.rest || {}), params: list }), redo()));
      case 'git':
        b.disabled = true;
        try {
          const g = await work('git', { Repo: draft.repo, Token: draft.gitToken });
          put($('ntRefs'), [...g.Branches.map((x) => [x, 'ветка']), ...g.Tags.map((x) => [x, 'тег'])].map(([x, t]) => `<option value="${esc(x)}">${t}</option>`).join(''), true);
          draft.repo = g.Repo;
          draft.command ||= g.Command;
          draft.setup ||= g.Setup;
          if (g.Requirements && !draft.packages) draft.packages = 'requirements.txt';
          const refs = $('ntRefs').innerHTML;
          redo();
          put($('ntRefs'), refs, true);
          toast(`Репозиторий доступен. Основная ветка ${g.Default}, веток ${g.Branches.length}, тегов ${g.Tags.length}`);
        } finally {
          b.disabled = false;
        }
        return;
      case 'check':
        plan = null;
        renderPlan();
        checkDraft();
        document.querySelector('.ntPlan').classList.add('open');
        return;
      case 'trial':
        return await launchDraft(true);
      case 'yaml': {
        const { Text } = await work('format', { Spec: await savedDoc() });
        cfg = { ...cfg, text: Text, format: 'yaml', tpl: draft.tpl, params: {} };
        return go('new/config');
      }
      case 'save': {
        const bad = problem();
        if (bad && !/Повторно введите|удалена/.test(bad[0])) return showField(bad[1]);
        const { Text } = await work('format', { Spec: await savedDoc() });
        return await saveTemplate(Text, draft.tpl, () => ((draft = freshDraft()), saveDrafts()));
      }
    }
  } catch (err) {
    if (err.list) (planErr = err.list), renderPlan();
    if ($('ntError')) $('ntError').textContent = err.message;
    else fail(err);
  }
});
// savedDoc is the description with the chosen file already on Main, so it can
// be kept or edited as text.
async function savedDoc() {
  if (hasProgram() && draft.prog === 'upload' && draft.file) {
    toast('Загрузка программы…');
    draft.module = await sendProgram(draft.file);
    draft.module.File = draft.file.name;
    draft.file = null;
    saveDrafts();
  }
  return draftDoc();
}
function attachDialog() {
  formModal(
    'Файлы из хранилища',
    `<form class="grid"><div class="picker"><input type="search" id="atQ" placeholder="Найти файл или папку" aria-label="Найти" autocomplete="off"><div class="pickList" id="atList"></div></div><div class="actions"><button class="primary">Приложить</button></div></form>`,
    async () => {
      draft.attach = [...chosen];
      closeLayer($('modal'));
      saveDrafts();
      redrawNew();
    },
  );
  const chosen = new Set(draft.attach);
  itemSearch($('atQ'), $('atList'), null, (x) => `<label class="pickRow"><input type="checkbox" value="${esc(x.ID)}" ${chosen.has(x.ID) ? 'checked' : ''}>${icon(x.folder ? 'folder' : 'file', 16)}<span>${esc(x.Name)}</span><small>${itemNote(x)}</small></label>`, 'Файлов не найдено.');
  $('atList').onchange = (e) => (e.target.checked ? chosen.add(e.target.value) : chosen.delete(e.target.value));
}
function showField(id) {
  const el = $(id);
  if (!el) return;
  el.closest('details')?.setAttribute('open', '');
  // The field of a file is hidden: what the person sees is the box around it.
  (el.closest('.filePick') || el).scrollIntoView({ block: 'center', behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' });
  (el.matches('input,textarea,select') ? el : el.querySelector('input,select,textarea,button'))?.focus({ preventScroll: true });
}

function envObject(text) {
  const env = {};
  for (const line of text.split(/\r?\n/)) {
    const i = line.indexOf('=');
    if (i > 0 && !line.trim().startsWith('#')) env[line.slice(0, i).trim()] = line.slice(i + 1).trim().replace(/^(["'])(.*)\1$/, '$2');
  }
  return env;
}

let launchID = '';
async function launchDraft(trial) {
  const bad = problem();
  if (bad) return showField(bad[1]);
  let Trial;
  if (trial) {
    const n = runCount();
    if (n > 1) {
      const i = await chooseTrial(n);
      if (!i) return;
      Trial = { Index: i };
    } else {
      if (!(await trialWarning())) return;
      Trial = { Index: 1 };
    }
  }
  const btn = $(trial ? 'ntTrialGo' : 'ntGo');
  btn.disabled = true;
  $('ntError').textContent = '';
  // The same request again after a broken connection makes nothing new.
  launchID ||= requestID();
  try {
    const out = await work('launch', { Spec: await savedDoc(), Trial, RequestID: launchID }, 600000);
    launchID = '';
    if (!trial) {
      draft = freshDraft();
      const all = readDrafts();
      delete all.current;
      writeDrafts(all);
    }
    started(out);
  } catch (err) {
    if (!/не отвечает/.test(err.message)) launchID = '';
    if (err.list) (planErr = err.list), renderPlan();
    if ($('ntError')) $('ntError').textContent = err.message;
    else fail(err);
  } finally {
    btn.disabled = false;
  }
}
// chooseTrial asks which of the runs to try.
async function chooseTrial(n) {
  const src = picked();
  const files = draft.scenario === 'each' && src?.folder ? (await listFiles({ Section: 'all', Folder: src.Name, Deep: true, Only: 'files', Sort: 'path', Limit: 200 })).Files : [];
  return new Promise((done) => {
    let value = 0;
    const name = (i) => (files.length ? files[i]?.Name.slice(src.Name.length + 1) : draft.scenario === 'sweep' ? sweepValue(i) : 'Часть ' + (i + 1));
    formModal(
      'Пробный запуск',
      `<form class="grid"><label>Данные для пробного запуска<select id="trPick">${Array.from({ length: Math.min(n, 200) }, (_, i) => opt(i + 1, `${i + 1}. ${name(i) || ''}`.slice(0, 120), 1)).join('')}</select></label>${n > 200 ? `<label>или номер запуска<input id="trNum" type="number" min="1" max="${n}"></label>` : ''}<p class="fit wait slim">Программа выполняется в полном объёме, включая отправку писем, запись в базы данных и обращения к внешним системам.</p><p class="hint">Результат сохранится отдельно, расписание и уведомления не применяются.</p><div class="actions"><button class="primary">Начать пробный запуск</button></div></form>`,
      async () => {
        value = +$('trNum')?.value || +$('trPick').value;
        closeLayer($('modal'));
      },
    );
    $('modal').addEventListener('close', () => done(value), { once: true });
  });
}
