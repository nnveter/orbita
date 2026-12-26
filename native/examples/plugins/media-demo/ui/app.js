// Страница плагина: только window.orbita, без доступа к панели и сети.
const $ = (id) => document.getElementById(id);
const { files, tools, runs, store, ui } = orbita;
let file = null,
  data = null,
  range = null, // [с, по] в секундах
  running = null;

const time = (s) => `${Math.floor(s / 60)}:${(s % 60).toFixed(1).padStart(4, '0')}`;
const kbps = (v) => Math.round(v).toLocaleString('ru-RU') + ' кбит/с';
const say = (text, bad = false) => {
  $('status').textContent = text;
  $('status').className = bad ? 'bad' : '';
};
const color = (name) => getComputedStyle(document.documentElement).getPropertyValue('--orbita-' + name).trim();

function choose(f) {
  file = f;
  $('file').textContent = f.name;
  $('run').disabled = false;
}

async function analyze() {
  $('run').disabled = $('pick').disabled = true;
  $('result').hidden = true;
  $('bar').hidden = $('cancel').hidden = false;
  try {
    const step = Math.min(60, Math.max(0.1, +$('step').value || 1));
    store.set('step', step).catch(() => {});
    running = await tools.run('bitrate', { source: file.id, step }, { name: 'Битрейт: ' + file.name });
    const done = await runs.wait(running.id, (r) => {
      $('bar').value = r.progress ?? 0;
      say({ pending: 'В очереди', running: r.step || 'Выполняется', done: 'Готово' }[r.state] || '');
    });
    const result = done.files.find((f) => f.name === 'bitrate.json');
    data = JSON.parse(await files.text(result.id));
    range = null;
    $('shot').hidden = true;
    $('result').hidden = false;
    say(`Проанализировано: ${data.name}`);
    draw();
  } catch (e) {
    say(e.message, true);
  } finally {
    running = null;
    $('run').disabled = $('pick').disabled = false;
    $('bar').hidden = $('cancel').hidden = true;
  }
}

/* График */
const canvas = $('chart');
const left = 58, bottom = 24, top = 10;
const span = () => data.kbps.length * data.step;
const toX = (s) => left + (s / span()) * (canvas.clientWidth - left);
const toTime = (x) => Math.min(span(), Math.max(0, ((x - left) / (canvas.clientWidth - left)) * span()));

function draw() {
  if (!data) return;
  const w = canvas.clientWidth, h = canvas.clientHeight, k = devicePixelRatio || 1;
  canvas.width = w * k;
  canvas.height = h * k;
  const g = canvas.getContext('2d');
  g.scale(k, k);
  g.font = '12px system-ui, sans-serif';
  const most = Math.max(1, data.peak) * 1.05, toY = (v) => top + (1 - v / most) * (h - top - bottom);
  g.strokeStyle = color('line');
  g.fillStyle = color('muted');
  g.textAlign = 'right';
  for (let i = 0; i <= 4; i++) {
    const v = (most * i) / 4;
    g.beginPath();
    g.moveTo(left, toY(v));
    g.lineTo(w, toY(v));
    g.stroke();
    g.fillText(Math.round(v).toLocaleString('ru-RU'), left - 8, toY(v) + 4);
  }
  g.textAlign = 'center';
  const ticks = Math.max(2, Math.floor((w - left) / 110));
  for (let i = 0; i < ticks; i++) g.fillText(time((span() * i) / ticks), Math.max(left + 18, toX((span() * i) / ticks)), h - 6);
  if (range) {
    g.globalAlpha = 0.18;
    g.fillStyle = color('accent');
    g.fillRect(toX(range[0]), top, Math.max(1, toX(range[1]) - toX(range[0])), h - top - bottom);
    g.globalAlpha = 1;
  }
  g.beginPath();
  data.kbps.forEach((v, i) => {
    g.lineTo(toX(i * data.step), toY(v));
    g.lineTo(toX((i + 1) * data.step), toY(v));
  });
  g.strokeStyle = color('accent');
  g.lineWidth = 2;
  g.lineJoin = 'round';
  g.stroke();
  facts();
}

function chosen() {
  const [from, to] = range || [0, span()];
  const a = Math.floor(from / data.step), b = Math.max(a + 1, Math.ceil(to / data.step));
  return { from, to, list: data.kbps.slice(a, b), first: a };
}
function facts() {
  const { from, to, list } = chosen();
  const rows = [['Отрезок', `${time(from)} – ${time(Math.min(to, data.duration))}`], ['Средний битрейт', kbps(list.reduce((s, v) => s + v, 0) / list.length)], ['Пик', kbps(Math.max(...list))], ['Минимум', kbps(Math.min(...list))]];
  $('facts').replaceChildren(...rows.map(([k, v]) => {
    const box = document.createElement('div'), dt = document.createElement('dt'), dd = document.createElement('dd');
    dt.textContent = k;
    dd.textContent = v;
    box.append(dt, dd);
    return box;
  }));
}

let start = null;
const at = (e) => toTime(e.clientX - canvas.getBoundingClientRect().left);
canvas.onpointerdown = (e) => {
  start = at(e);
  range = null;
  canvas.setPointerCapture(e.pointerId);
  draw();
};
canvas.onpointermove = (e) => {
  if (start === null) return;
  range = [Math.min(start, at(e)), Math.max(start, at(e))];
  draw();
};
canvas.onpointerup = canvas.onpointercancel = () => {
  start = null;
  if (range && range[1] - range[0] < span() / 500) range = null;
  draw();
};
canvas.onkeydown = (e) => {
  if (e.key === 'Escape') range = null;
  else if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
    const d = data.step * (e.key === 'ArrowLeft' ? -1 : 1);
    range ||= [0, Math.min(span(), data.step * 5)];
    if (e.shiftKey) range = [range[0], Math.min(span(), Math.max(range[0] + data.step, range[1] + d))];
    else if (range[0] + d >= 0 && range[1] + d <= span() + 1e-6) range = [range[0] + d, range[1] + d];
  } else return;
  e.preventDefault();
  draw();
};
new ResizeObserver(draw).observe(canvas);
orbita.on('look', draw);

/* Действия */
$('pick').onclick = async () => {
  const [f] = await files.pick({ title: 'Видео для анализа', types: ['mp4', 'mkv', 'mov', 'webm', 'avi'] });
  if (f) choose(f);
};
$('run').onclick = analyze;
$('cancel').onclick = () => running && runs.cancel(running.id).catch((e) => say(e.message, true));
$('frame').onclick = async () => {
  $('frame').disabled = true;
  try {
    const r = await tools.run('frame', { source: file.id, at: +chosen().from.toFixed(2) });
    say('Извлекается кадр');
    const done = await runs.wait(r.id);
    const image = done.files[0];
    $('shot').hidden = false;
    $('shot').querySelector('img').src = await files.url(image.id);
    $('shot').querySelector('figcaption').textContent = image.name;
    say('Кадр сохранён в хранилище');
  } catch (e) {
    say(e.message, true);
  } finally {
    $('frame').disabled = false;
  }
};
$('save').onclick = async () => {
  const { list, first } = chosen();
  const text = 'seconds;kbps\n' + list.map((v, i) => `${((first + i) * data.step).toFixed(2)};${v}`).join('\n');
  try {
    const f = await files.save(file.name.replace(/\.[^.]+$/, '') + '-bitrate.csv', text);
    ui.toast('Сохранено: ' + f.path);
  } catch (e) {
    say(e.message, true);
  }
};

const context = await orbita.ready;
store.get('step').then((v) => v && ($('step').value = v)).catch(() => {});
if (context.files[0]) {
  choose(context.files[0]); // открыто из меню файла
  analyze();
}
