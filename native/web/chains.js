/* Chains: the editor of the graph, a run on the graph, and the pages of the
   section «Задачи» about everything that starts by itself or is compared. */

const stageKinds = {
  task: ['Программа', 'local', 'Скрипт, проект или контейнер'],
  template: ['Шаблон', 'copy', 'Готовый шаблон задачи'],
  files: ['Файлы', 'folder', 'Копирование, перенос, запись'],
  merge: ['Объединение', 'share', 'Сбор результатов этапов'],
  condition: ['Условие', 'help', 'Выбор ветви да или нет'],
  notify: ['Уведомление', 'link', 'Telegram, Slack или вебхук'],
};
const stageStates = { waiting: 'Ожидает', running: 'Выполняется', done: 'Готов', failed: 'Ошибка', skipped: 'Пропущен', cancelled: 'Отменён' };
const chainStates = { running: 'Выполняется', done: 'Готово', failed: 'Ошибка', cancelled: 'Отменена' };
const kindOf = (s) => s.type || (s.task ? 'task' : s.template ? 'template' : s.files ? 'files' : s.merge ? 'merge' : s.if ? 'condition' : s.notify ? 'notify' : 'task');
const afterID = (a) => a.split('.')[0];
const NW = 208,
  NH = 74;

/* Drawing: the same graph shows a chain being made and a running one */
function layout(stages) {
  if (stages.every((s) => s.x || s.y)) return;
  const level = {};
  const depth = (id, seen = new Set()) => {
    if (level[id] != null) return level[id];
    const s = stages.find((x) => x.id === id);
    if (!s || seen.has(id)) return 0;
    seen.add(id);
    return (level[id] = Math.max(-1, ...(s.after || []).map((a) => depth(afterID(a), seen))) + 1);
  };
  const col = {};
  for (const s of stages) {
    const d = depth(s.id);
    col[d] = (col[d] || 0) + 1;
    s.x = 30 + d * (NW + 70);
    s.y = 30 + (col[d] - 1) * (NH + 34);
  }
}
function edgePath(a, b, branch) {
  const x1 = a.x + NW,
    y1 = a.y + (branch === 'yes' ? NH * 0.3 : branch === 'no' ? NH * 0.75 : NH / 2),
    x2 = b.x,
    y2 = b.y + NH / 2,
    c = Math.max(40, Math.abs(x2 - x1) / 2);
  return `M${x1} ${y1} C${x1 + c} ${y1} ${x2 - c} ${y2} ${x2 - 6} ${y2}`;
}
function graphHTML(stages, view) {
  const w = Math.max(600, ...stages.map((s) => s.x + NW + 60)),
    h = Math.max(260, ...stages.map((s) => s.y + NH + 60));
  const by = Object.fromEntries(stages.map((s) => [s.id, s]));
  const edges = stages
    .flatMap((s) =>
      (s.after || []).map((a) => {
        const [id, br] = a.split('.');
        if (!by[id]) return '';
        const cls = view.state ? view.state(by[id])?.State || '' : '';
        const p = edgePath(by[id], s, br);
        return `<g class="edge ${cls}"><path d="${p}" marker-end="url(#arrow)"/>${view.edit ? `<path class="hit" d="${p}" data-edge="${esc(s.id)}|${esc(a)}"><title>Нажмите, чтобы удалить связь</title></path>` : ''}</g>`;
      }),
    )
    .join('');
  const nodes = stages
    .map((s) => {
      const k = kindOf(s),
        r = view.state?.(s),
        [title, ic] = stageKinds[k];
      const cond = k === 'condition';
      return `<div class="gnode ${k} ${r?.State || ''} ${view.sel === s.id ? 'sel' : ''} ${view.bad?.has(s.id) ? 'bad' : ''}" style="left:${s.x}px;top:${s.y}px" data-node="${esc(s.id)}" tabindex="0" role="button" aria-label="${esc(title + ': ' + (s.name || s.id) + (r ? ', ' + stageStates[r.State] : ''))}">
${view.edit ? '<i class="port in" data-in></i>' : ''}<span class="kind">${icon(ic, 16)}</span><span class="gt"><b>${esc(s.name || s.id)}</b><small>${r ? view.note(s, r) : esc(s.when ? 'если ' + s.when : s.if || title)}</small></span>
${view.edit ? (cond ? '<i class="port out yes" data-out="yes" title="Да">да</i><i class="port out no" data-out="no" title="Нет">нет</i>' : '<i class="port out" data-out="" title="Перетащите к следующему этапу"></i>') : cond && r?.Branch ? `<em class="branch">${r.Branch === 'yes' ? 'да' : 'нет'}</em>` : ''}</div>`;
    })
    .join('');
  return `<div class="graph" style="width:${w}px;height:${h}px"><svg width="${w}" height="${h}" aria-hidden="true"><defs><marker id="arrow" viewBox="0 0 8 8" refX="6" refY="4" markerWidth="7" markerHeight="7" orient="auto"><path d="M0 0 8 4 0 8z" fill="currentColor"/></marker></defs>${edges}<path id="rubber" class="rubber" d=""/></svg>${nodes}</div>`;
}

/* The editor */
let ce = null; // { doc, tpl, sel, plan, errors, past }
const newChain = () => ({ orbita: 1, name: 'Новая цепочка', stages: [] });
function openChainEditor(doc, tpl) {
  ce = { doc: structuredClone(doc), tpl, sel: '', past: [] };
  delete ce.doc.schedule;
  layout(ce.doc.stages);
  saveChainDraft();
  go('new/chain');
  if (view === 'new') renderNew(true);
}
function saveChainDraft() {
  const all = readDrafts();
  if (ce?.doc.stages.length) all.chain = { at: Date.now(), doc: ce.doc, tpl: ce.tpl };
  else delete all.chain;
  writeDrafts(all);
}
async function chainEditorPage(box) {
  if (!ce) {
    const d = readDrafts().chain;
    ce = d ? { doc: d.doc, tpl: d.tpl, sel: '', past: [] } : { doc: newChain(), tpl: null, sel: '', past: [] };
  }
  box.innerHTML = '<p class="quiet">Загрузка…</p>';
  await Promise.all([templates ? 0 : loadTemplates(), loadSecrets()]).catch(() => {});
  if (!location.hash.startsWith('#new/chain')) return;
  box.innerHTML = `<div class="ceHead"><input id="ceName" value="${esc(ce.doc.name || '')}" aria-label="Название цепочки" maxlength="120"><div class="row"><button type="button" class="ghost" data-ce="undo">${icon('undo', 16)}Отменить</button><button type="button" class="ghost" data-ce="params"><span>Параметры: <span id="cePN">${ce.doc.params?.length || 0}</span></span></button><button type="button" class="ghost" data-ce="tidy">Выровнять</button><button type="button" class="ghost" data-ce="yaml">YAML</button><button type="button" class="ghost" data-ce="new">Очистить</button></div></div>
${ce.tpl ? `<p class="fit slim">Изменяется шаблон «${esc(ce.tpl.Name)}», версия ${ce.tpl.Version}.</p>` : ''}
<div class="palette" role="toolbar" aria-label="Добавить этап">${Object.entries(stageKinds).map(([k, [t, ic, d]]) => `<button type="button" data-ceadd="${k}" title="${d}">${icon(ic, 16)}${t}</button>`).join('')}</div>
<div class="ceBody"><div class="canvas" id="ceCanvas" role="application" aria-label="Схема цепочки. Стрелки перемещают выбранный этап, Delete удаляет"></div><aside class="inspector" id="ceSide" aria-label="Настройки этапа"></aside></div>
<div class="ceFoot"><p id="ceState" class="ntState" role="status"></p><div class="row"><button type="button" class="primary" data-ce="run">${icon('play', 16)}Запустить</button><button type="button" data-ce="check">Проверить</button><button type="button" data-ce="schedule">${icon('clock', 16)}По расписанию</button><button type="button" data-ce="save">${ce.tpl ? 'Сохранить новую версию' : 'Сохранить шаблон'}</button></div></div><ul class="errList" id="ceErrors"></ul><p class="error" id="ceError" role="alert"></p><form id="ceParams" class="grid" novalidate></form>`;
  $('ceName').oninput = (e) => ((ce.doc.name = e.target.value), saveChainDraft());
  bindCanvas($('ceCanvas'));
  paintChain();
  paintSide();
  checkChain();
}
const stageOf = (id) => ce.doc.stages.find((s) => s.id === id);
function mark() {
  ce.past.push(JSON.stringify(ce.doc));
  if (ce.past.length > 50) ce.past.shift();
}
function touchChain(side = false) {
  saveChainDraft();
  paintChain();
  if (side) paintSide();
  clearTimeout(ce.timer);
  ce.timer = setTimeout(checkChain, 500);
}
function paintChain() {
  const c = $('ceCanvas');
  if (!c) return;
  layout(ce.doc.stages);
  const y = c.scrollTop,
    x = c.scrollLeft;
  c.innerHTML = ce.doc.stages.length ? graphHTML(ce.doc.stages, { edit: true, sel: ce.sel, bad: ce.bad }) : '<div class="emptyGraph"><p>Добавьте этапы с помощью кнопок выше. Чтобы связать этапы, перетащите линию от правого края одного этапа к другому.</p><button type="button" data-ce="demo">Показать пример</button></div>';
  c.scrollTop = y;
  c.scrollLeft = x;
}
const reaches = (from, to) => {
  // to is before from already: a link back would close a circle.
  const seen = new Set(),
    walk = (id) => id === to || (!seen.has(id) && (seen.add(id), (stageOf(id)?.after || []).some((a) => walk(afterID(a)))));
  return walk(from);
};
function linkStages(from, branch, to) {
  const s = stageOf(to),
    ref = branch ? from + '.' + branch : from;
  if (!s || from === to) return;
  if ((s.after || []).includes(ref)) return;
  if (reaches(from, to)) return toast('Связь образует цикл и не может быть добавлена');
  mark();
  s.after = [...(s.after || []), ref];
  touchChain(true);
}
function bindCanvas(c) {
  c.onpointerdown = (e) => {
    const port = e.target.closest('[data-out]'),
      node = e.target.closest('[data-node]');
    if (e.target.closest('[data-edge]')) {
      const [to, ref] = e.target.closest('[data-edge]').dataset.edge.split('|');
      mark();
      const s = stageOf(to);
      s.after = s.after.filter((a) => a !== ref);
      if (!s.after.length) delete s.after;
      return touchChain(true);
    }
    if (!node) return;
    const id = node.dataset.node,
      s = stageOf(id),
      g = c.querySelector('.graph').getBoundingClientRect(),
      at = (ev) => [ev.clientX - g.left, ev.clientY - g.top];
    e.preventDefault();
    c.setPointerCapture(e.pointerId);
    if (port) {
      const br = port.dataset.out,
        start = { x: s.x, y: s.y };
      c.onpointermove = (ev) => {
        const [x, y] = at(ev);
        c.querySelector('#rubber').setAttribute('d', edgePath(start, { x: x + 6, y: y - NH / 2 }, br));
      };
      c.onpointerup = (ev) => {
        stop();
        const over = document.elementsFromPoint(ev.clientX, ev.clientY).find((n) => n.closest?.('[data-node]'))?.closest('[data-node]');
        c.querySelector('#rubber')?.setAttribute('d', '');
        if (over) linkStages(id, br, over.dataset.node);
      };
    } else {
      const [x0, y0] = at(e),
        ox = s.x,
        oy = s.y;
      let moved = false;
      c.onpointermove = (ev) => {
        const [x, y] = at(ev);
        if (!moved && Math.hypot(x - x0, y - y0) < 4) return;
        if (!moved) mark();
        moved = true;
        s.x = Math.max(10, Math.round((ox + x - x0) / 10) * 10);
        s.y = Math.max(10, Math.round((oy + y - y0) / 10) * 10);
        paintChain();
      };
      c.onpointerup = () => {
        stop();
        if (moved) return saveChainDraft();
        ce.sel = id;
        paintChain();
        paintSide();
        c.querySelector(`[data-node="${CSS.escape(id)}"]`)?.focus({ preventScroll: true });
      };
    }
    function stop() {
      c.onpointermove = c.onpointerup = null;
    }
    c.onpointercancel = stop;
  };
  c.onkeydown = (e) => {
    const id = e.target.closest?.('[data-node]')?.dataset.node;
    if (!id) return;
    const s = stageOf(id),
      step = { ArrowLeft: [-10, 0], ArrowRight: [10, 0], ArrowUp: [0, -10], ArrowDown: [0, 10] }[e.key];
    if (step) {
      e.preventDefault();
      s.x = Math.max(10, s.x + step[0]);
      s.y = Math.max(10, s.y + step[1]);
      touchChain();
    } else if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault();
      ce.sel = id;
      paintChain();
      paintSide();
    } else if (e.key === 'Delete') return dropStage(id);
    else return;
    c.querySelector(`[data-node="${CSS.escape(id)}"]`)?.focus({ preventScroll: true });
  };
}
function freeID(base) {
  for (let i = 1; ; i++) if (!stageOf(base + i)) return base + i;
}
function dropStage(id) {
  mark();
  ce.doc.stages = ce.doc.stages.filter((s) => s.id !== id);
  for (const s of ce.doc.stages) {
    if (s.after) s.after = s.after.filter((a) => afterID(a) !== id);
    if (s.after && !s.after.length) delete s.after;
  }
  if (ce.sel === id) ce.sel = '';
  touchChain(true);
}
function addStage(kind) {
  mark();
  const sel = stageOf(ce.sel),
    id = freeID({ task: 'step', template: 'tpl', files: 'files', merge: 'merge', condition: 'check', notify: 'notify' }[kind]);
  const s = {
    id,
    name: stageKinds[kind][0],
    ...{
      task: { task: { program: { language: 'py', code: 'print("готово")\n' }, resources: { cpu: 1, memory_mib: 512, timeout: 600 } } },
      template: { template: '', params: {} },
      files: { files: { do: 'copy', from: [sel ? `\${{ stages.${sel.id}.files }}` : ''], to: 'Готово' } },
      merge: { merge: { how: 'lines' } },
      condition: { if: sel ? `stages.${sel.id}.state == "done"` : 'params.x > 0' },
      notify: { notify: { text: 'Цепочка завершена' } },
    }[kind],
  };
  if (sel) Object.assign(s, { after: [kindOf(sel) === 'condition' ? sel.id + '.yes' : sel.id], x: sel.x + NW + 70, y: sel.y });
  else Object.assign(s, { x: 30, y: 30 });
  while (ce.doc.stages.some((o) => Math.abs(o.x - s.x) < NW && Math.abs(o.y - s.y) < NH + 10)) s.y += NH + 34;
  ce.doc.stages.push(s);
  ce.sel = id;
  touchChain(true);
}
// What a stage can take from those before it.
function refsFor(s) {
  const before = [];
  const walk = (id) => {
    for (const a of stageOf(id)?.after || [])
      if (!before.includes(afterID(a))) {
        before.push(afterID(a));
        walk(afterID(a));
      }
  };
  walk(s.id);
  return [...before.flatMap((id) => [['output', 'вывод'], ['files', 'файлы'], ['json', 'данные JSON'], ['job', 'весь результат по ссылке']].map(([k, t]) => [`\${{ stages.${id}.${k} }}`, `${stageOf(id)?.name || id}: ${t}`])), ...(ce.doc.params || []).map((p) => [`\${{ ${p.name} }}`, 'Параметр ' + (p.title || p.name)]), ['${{ event.file }}', 'Файл события'], ['${{ run.date }}', 'Дата запуска']];
}
function paintSide() {
  const box = $('ceSide');
  if (!box) return;
  const s = stageOf(ce.sel);
  if (!s) {
    box.innerHTML = `<h2>Цепочка</h2><form class="grid"><label>Описание<textarea rows="2" data-c="description">${esc(ce.doc.description || '')}</textarea></label><label>Адрес уведомления о завершении<input data-c="notify" type="url" value="${esc(ce.doc.notify || '')}" placeholder="https://…"></label></form><p class="hint">Для настройки выберите этап. Для удаления связи нажмите на неё.</p><details class="more"><summary>Как передать данные дальше</summary><p class="hint">Вывод этапа — <code>\${{ stages.ИМЯ.output }}</code>, файлы — <code>\${{ stages.ИМЯ.files }}</code>, поле из JSON — <code>\${{ stages.ИМЯ.json.поле }}</code>. Большой вывод передавайте ссылкой: вход <code>from: \${{ stages.ИМЯ.job }}</code>.</p><p class="hint">В условиях работают <code>== != &lt; &gt; &amp;&amp; || !</code>, <code>contains()</code>, <code>starts()</code>, <code>ends()</code>, <code>length()</code>, <code>success()</code>, <code>failure()</code>, <code>always()</code>.</p></details>`;
    box.oninput = (e) => {
      const k = e.target.dataset.c;
      if (k) (e.target.value ? (ce.doc[k] = e.target.value) : delete ce.doc[k]), saveChainDraft();
    };
    box.onchange = null;
    return;
  }
  const k = kindOf(s),
    refs = refsFor(s),
    t = s.task || {},
    p = t.program || {},
    inp = t.input || {};
  const insert = (target) => (refs.length ? `<select class="eventPick" data-insert="${target}" aria-label="Подставить значение"><option value="">Подставить…</option>${refs.map(([v, n]) => opt(v, n)).join('')}</select>` : '');
  const inKind = inp.values != null ? 'values' : inp.files != null ? (inp.per_file ? 'each' : 'files') : inp.from != null ? 'from' : inp.text != null ? 'text' : inp.range || inp.matrix ? 'other' : 'none';
  const src = p.code != null ? 'code' : p.image != null ? 'image' : p.profile != null ? 'local' : 'other';
  const many = ['values', 'files', 'each'].includes(inKind);
  const body = {
    task: () => `<div class="pills" role="radiogroup" aria-label="Источник">${[['code', 'Код'], ['image', 'Контейнер'], ['local', 'Программа']].map(([v, n]) => `<label><input type="radio" name="sgSrc" value="${v}" ${src === v ? 'checked' : ''}>${n}</label>`).join('')}</div>
${src === 'code' ? `<label>Язык<select data-s="lang">${Object.entries(codeLangs).map(([v, [n]]) => opt(v, n, p.language || 'py')).join('')}</select></label><label>Код<textarea class="code" rows="8" data-s="code" spellcheck="false">${esc(p.code)}</textarea></label>` : src === 'image' ? `<label>Образ<input data-s="image" value="${esc(p.image)}"></label><label>Команда<input data-s="args" value="${esc((p.args || []).map(quoteArg).join(' '))}"></label>` : src === 'local' ? `<label>Программа<input data-s="profile" value="${esc(p.profile)}" list="sgProfiles"></label><datalist id="sgProfiles">${[...new Set(data.Nodes.flatMap((n) => n.Profiles || []))].map((x) => `<option value="${esc(x)}">`).join('')}</datalist>` : '<p class="hint">Проект из GitHub или загруженный файл. Меняется в полных настройках.</p>'}
<label>Вход<select data-s="inKind">${[['none', 'Не требуется'], ['text', 'Текст'], ['from', 'Результат этапа целиком'], ['values', 'Список: запуск на каждый элемент'], ['each', 'Файлы: запуск на каждый файл'], ['files', 'Большой файл по частям'], ...(inKind === 'other' ? [['other', 'Перебор параметров']] : [])].map(([v, n]) => opt(v, n, inKind)).join('')}</select></label>
${inKind === 'text' ? `<label>Текст<textarea rows="2" data-s="text" id="sgText">${esc(inp.text)}</textarea></label>${insert('sgText')}` : inKind === 'from' ? `<label>Этап<select data-s="from">${refs.filter(([v]) => v.endsWith('.job }}')).map(([v, n]) => opt(v, n.split(':')[0], inp.from)).join('') || '<option value="">Сначала соедините этап с предыдущим</option>'}</select></label>` : inKind === 'values' ? `<label>Значения<textarea rows="2" data-s="values" id="sgValues" placeholder="По одному в строке или данные этапа">${esc(Array.isArray(inp.values) ? inp.values.join('\n') : inp.values)}</textarea></label>${insert('sgValues')}` : inKind === 'each' || inKind === 'files' ? `<label>Файлы или папка<input data-s="files" id="sgFiles" value="${esc([].concat(inp.files).join(', '))}" list="sgFolders"></label>${insert('sgFiles')}<datalist id="sgFolders">${storageInputs().filter((x) => x.folder).map((x) => `<option value="${esc(x.ID)}">`).join('')}</datalist>` : ''}
${many ? `<label>Сборка результата<select data-s="merge">${Object.entries({ lines: 'Общий текст', json: 'Список JSON', sum: 'Сумма чисел', table: 'Таблица CSV' }).map(([v, n]) => opt(v, n, t.distribute?.merge || 'json')).join('')}</select></label>` : ''}
<label>Файлы рядом с программой<input data-s="attach" id="sgAttach" value="${esc([].concat(t.environment?.files || []).join(', '))}" placeholder="Папки, файлы или данные этапа"></label>${insert('sgAttach')}
<div class="cols"><label>CPU<input type="number" min="1" data-s="cpu" value="${esc(t.resources?.cpu ?? 1)}"></label><label>Память, МиБ<input type="number" min="128" step="128" data-s="mem" value="${esc(t.resources?.memory_mib ?? 512)}"></label></div>
<button type="button" class="ghost fit" data-ce="stageYaml">${icon('settings', 16)}Все настройки этапа</button>`,
    template: () => {
      const x = (templates || []).find((y) => y.ID === s.template);
      return `<label>Шаблон<select data-s="template"><option value="">Выберите</option>${(templates || []).filter((y) => y.Kind === 'task' && has(y, 'run')).map((y) => opt(y.ID, y.Name, s.template)).join('')}</select></label>${x ? `<label>Версия<select data-s="version">${opt('', 'Последняя', s.version || '')}${Array.from({ length: x.Versions }, (_, i) => opt(x.Version - i > 0 ? x.Version - i : 1, `Версия ${x.Version - i}`, s.version || '')).join('')}</select></label><div id="sgParams" class="grid">${paramForm(x.Params, s.params || {}, refs.map(([v, n]) => [v.slice(4, -3), n]))}</div>` : ''}`;
    },
    files: () => `<label>Действие<select data-s="fdo">${Object.entries({ copy: 'Копировать', move: 'Переместить', delete: 'Удалить в корзину', write: 'Записать текст в файл', list: 'Составить список' }).map(([v, n]) => opt(v, n, s.files.do)).join('')}</select></label>${s.files.do === 'write' ? `<label>Текст<textarea rows="3" data-s="ftext" id="sgFText">${esc(s.files.text || '')}</textarea></label>${insert('sgFText')}` : `<label>Файлы или папка<input data-s="ffrom" id="sgFFrom" value="${esc([].concat(s.files.from || []).join(', '))}"></label>${insert('sgFFrom')}`}${['copy', 'move', 'write'].includes(s.files.do) ? `<label>${s.files.do === 'write' ? 'Имя файла' : 'Куда'}<input data-s="fto" id="sgFTo" value="${esc(s.files.to || '')}" placeholder="${s.files.do === 'write' ? 'Отчёты/итог.txt' : 'Папка'}"></label>${insert('sgFTo')}` : ''}`,
    merge: () => `<label>Как объединить<select data-s="mhow">${Object.entries({ lines: 'Соединить текст', json: 'Собрать список JSON', sum: 'Сложить числа' }).map(([v, n]) => opt(v, n, s.merge.how || 'lines')).join('')}</select></label><label>Сохранить в файл<input data-s="mto" value="${esc(s.merge.to || '')}" placeholder="Не сохранять"></label><p class="hint">Объединяются результаты предшествующих этапов. Файлы передаются в полном составе.</p>`,
    condition: () => `<label>Условие<textarea rows="2" data-s="if" id="sgIf" spellcheck="false">${esc(s.if)}</textarea></label>${refs.length ? `<select class="eventPick" data-insertraw="sgIf" aria-label="Подставить значение"><option value="">Подставить…</option>${refs.map(([v, n]) => opt(v.slice(4, -3), n)).join('')}</select>` : ''}<p class="hint">Например: <code>stages.step1.json.count &gt; 10</code>. Последующие этапы соедините с выходами «да» и «нет».</p>`,
    notify: () => `<label>Текст<textarea rows="3" data-s="ntext" id="sgNText">${esc(s.notify.text || '')}</textarea></label>${insert('sgNText')}<label>Адрес<input type="url" data-s="nto" value="${esc(s.notify.to || '')}" placeholder="По умолчанию для цепочки или кластера"></label><p class="hint">Подходят адреса Slack, Mattermost, Discord, свой вебхук и Telegram: <code>https://api.telegram.org/botТОКЕН/sendMessage?chat_id=ID</code>.</p>`,
  }[k]();
  const others = ce.doc.stages.filter((o) => o.id !== s.id);
  box.innerHTML = `<div class="head"><h2>${stageKinds[k][0]}</h2><span class="row"><button type="button" class="ghost icon" data-ce="dup" title="Дублировать" aria-label="Дублировать">${icon('copy', 16)}</button><button type="button" class="ghost icon" data-ce="del" title="Удалить" aria-label="Удалить этап">${icon('trash', 16)}</button><button type="button" class="ghost icon" data-ce="close" title="Закрыть" aria-label="Закрыть настройки">${icon('close', 16)}</button></span></div>
<form class="grid" novalidate><div class="cols"><label>Название<input data-s="name" value="${esc(s.name || '')}" maxlength="80"></label><label>Имя для ссылок<input data-s="id" value="${esc(s.id)}" maxlength="40" spellcheck="false"></label></div>${body}
<details class="more" ${s.when || s.on_error || others.length > 6 ? 'open' : ''}><summary>Связи и ошибки</summary><div class="grid"><fieldset class="plain"><legend>Предшествующие этапы</legend>${others.flatMap((o) => (kindOf(o) === 'condition' ? [[o.id + '.yes', (o.name || o.id) + ': да'], [o.id + '.no', (o.name || o.id) + ': нет']] : [[o.id, o.name || o.id]])).map(([v, n]) => `<label class="check"><input type="checkbox" data-after="${esc(v)}" ${(s.after || []).includes(v) ? 'checked' : ''}>${esc(n)}</label>`).join('') || '<p class="hint">Другие этапы отсутствуют.</p>'}</fieldset>
<label>Запускать, если<input data-s="when" value="${esc(s.when || '')}" placeholder="предыдущие этапы успешны" spellcheck="false"></label><label>При ошибке этапа<select data-s="on_error">${opt('', 'Остановить зависящие этапы', s.on_error || '')}${opt('continue', 'Продолжать цепочку', s.on_error || '')}</select></label></div></details></form>`;
  box.onchange = box.oninput = (e) => stageInput(s, e);
}
const setIn = (o, path, v) => {
  const ks = path.split('.');
  const last = ks.pop();
  for (const k of ks) o = o[k] ||= {};
  v === '' || v == null || (Array.isArray(v) && !v.length) ? delete o[last] : (o[last] = v);
};
const refList = (v) => (isPh(v) && !v.includes(',') ? v.trim() : listOf(v));
function stageInput(s, e) {
  const el = e.target,
    k = el.dataset.s,
    v = el.value;
  if (el.dataset.insert || el.dataset.insertraw) {
    if (e.type !== 'change' || !v) return;
    const to = $(el.dataset.insert || el.dataset.insertraw);
    const whole = ['sgValues', 'sgFiles', 'sgAttach', 'sgFFrom'].includes(to.id);
    if (whole) to.value = v;
    else to.setRangeText(v, to.selectionStart ?? to.value.length, to.selectionEnd ?? to.value.length, 'end');
    el.value = '';
    return to.dispatchEvent(new Event('input', { bubbles: true }));
  }
  if (el.dataset.after) {
    if (e.type !== 'change') return;
    const from = el.dataset.after;
    if (el.checked) {
      el.checked = false;
      return linkStages(...(from.includes('.') ? from.split('.') : [from, '']), s.id);
    }
    mark();
    s.after = s.after.filter((a) => a !== from);
    if (!s.after.length) delete s.after;
    return touchChain();
  }
  if (el.name === 'sgSrc') {
    if (e.type !== 'change') return;
    mark();
    s.task.program = { code: { language: 'py', code: 'print("готово")\n' }, image: { image: 'python:3.13-slim' }, local: { profile: data.Nodes.flatMap((n) => n.Profiles || [])[0] || '' } }[v];
    return touchChain(true);
  }
  if (el.dataset.param || el.closest('[data-param]')) {
    s.params = readParams($('sgParams'));
    return touchChain();
  }
  if (!k) return;
  const redraw = ['inKind', 'template', 'fdo'].includes(k);
  if (redraw && e.type !== 'change') return;
  if (e.type === 'change' && !redraw && k !== 'id' && el.tagName !== 'SELECT') return;
  if (!ce.editing || ce.editing !== s.id + k) mark();
  ce.editing = s.id + k;
  const t = s.task;
  switch (k) {
    case 'name': case 'when': case 'on_error': setIn(s, k, v); break;
    case 'if': s.if = v; break;
    case 'id':
      if (e.type !== 'change') return;
      if (!/^[A-Za-z][A-Za-z0-9_-]{0,39}$/.test(v) || (v !== s.id && stageOf(v))) return (el.value = s.id), toast('Имя для ссылок должно быть уникальным и содержать только латинские буквы, цифры, - и _');
      renameStage(s.id, v);
      break;
    case 'lang': t.program.language = v; break;
    case 'code': t.program.code = v; break;
    case 'image': t.program.image = v; break;
    case 'args': try { setIn(t, 'program.args', splitArgs(v)); } catch { return; } break;
    case 'profile': t.program.profile = v; break;
    case 'inKind': {
      const refs = refsFor(s), first = (suffix) => refs.find(([r]) => r.endsWith(suffix + ' }}'))?.[0] || '';
      t.input = { none: undefined, text: { text: first('.output') || 'текст' }, from: { from: first('.job') }, values: { values: first('.json') || ['1', '2'] }, each: { files: first('.files') || [], per_file: true }, files: { files: first('.files') || [] } }[v];
      if (!t.input) delete t.input;
      ['values', 'files', 'each'].includes(v) ? setIn(t, 'distribute.merge', t.distribute?.merge || 'json') : delete t.distribute;
      break;
    }
    case 'text': t.input = { text: v }; break;
    case 'from': t.input = { from: v }; break;
    case 'values': t.input = { values: isPh(v) && !v.trim().includes('\n') ? v.trim() : nonEmpty(v) }; break;
    case 'files': t.input.files = refList(v); break;
    case 'merge': setIn(t, 'distribute.merge', v); break;
    case 'attach': setIn(t, 'environment.files', refList(v)); break;
    case 'cpu': setIn(t, 'resources.cpu', +v || 1); break;
    case 'mem': setIn(t, 'resources.memory_mib', +v || 512); break;
    case 'template': Object.assign(s, { template: v, params: {} }); delete s.version; if (!s.name || s.name === 'Шаблон') s.name = templates.find((x) => x.ID === v)?.Name; break;
    case 'version': setIn(s, 'version', +v || ''); break;
    case 'fdo': s.files = { do: v, from: s.files.from, to: s.files.to, text: s.files.text }; if (v === 'write') delete s.files.from; else { delete s.files.text; s.files.from ||= ['']; } break;
    case 'ffrom': s.files.from = [].concat(refList(v)); break;
    case 'fto': setIn(s, 'files.to', v); break;
    case 'ftext': setIn(s, 'files.text', v); break;
    case 'mhow': s.merge.how = v; break;
    case 'mto': setIn(s, 'merge.to', v); break;
    case 'ntext': setIn(s, 'notify.text', v); break;
    case 'nto': setIn(s, 'notify.to', v); break;
  }
  touchChain(redraw || k === 'id');
}
function renameStage(from, to) {
  const re = new RegExp(`stages\\.${from}(?![A-Za-z0-9_-])`, 'g');
  ce.doc.stages = JSON.parse(JSON.stringify(ce.doc.stages).replace(re, 'stages.' + to));
  for (const s of ce.doc.stages) {
    if (s.id === from) s.id = to;
    if (s.after) s.after = s.after.map((a) => (afterID(a) === from ? to + a.slice(from.length) : a));
  }
  ce.sel = to;
}
async function checkChain() {
  if (!$('ceState') || !ce) return;
  const doc = ce.doc;
  if (!doc.stages.length) {
    $('ceState').textContent = '';
    $('ceErrors').innerHTML = '';
    return;
  }
  const sig = JSON.stringify(doc.params || []);
  if ($('ceParams').dataset.sig !== sig) {
    $('ceParams').dataset.sig = sig;
    $('ceParams').innerHTML = doc.params?.length ? `<h2>Параметры запуска</h2>${paramForm(doc.params, ce.values || {})}` : '';
    $('ceParams').onchange = () => ((ce.values = readParams($('ceParams'))), checkChain());
  }
  let list = [],
    text = '',
    ok = false;
  try {
    const empty = (doc.params || []).filter((p) => p.required && p.default == null && (ce.values || {})[p.name] == null);
    if (empty.length) {
      const { Errors } = await work('parse', { Spec: doc });
      list = Errors || [];
      text = list.length ? '' : 'Для запуска заполните параметры: ' + empty.map((p) => p.title || p.name).join(', ');
    } else {
      const p = await work('launch', { Spec: doc, Params: ce.values || {}, Check: true });
      list = p.Errors || [];
      text = p.Text;
      ok = p.State === 'ready';
    }
  } catch (err) {
    list = err.list || [{ Text: err.message }];
  }
  if (ce.doc !== doc || !$('ceState')) return;
  ce.bad = new Set(list.map((e) => /^stages\[(\d+)\]/.exec(e.Field || '')?.[1]).filter((x) => x != null).map((i) => doc.stages[+i]?.id));
  paintChain();
  $('ceState').className = 'ntState ' + (ok ? 'ok' : 'wait');
  $('ceState').textContent = list.length ? `Ошибок: ${list.length}` : text;
  $('ceErrors').innerHTML = list
    .map((e) => {
      const s = doc.stages[+/^stages\[(\d+)\]/.exec(e.Field || '')?.[1]];
      return `<li>${s ? `<button type="button" class="link" data-cesel="${esc(s.id)}">${esc(s.name || s.id)}</button> ` : ''}${esc(e.Text)}</li>`;
    })
    .join('');
}
const demoChain = () => ({
  orbita: 1,
  name: 'Обработка файла по частям',
  params: [{ name: 'source', title: 'Файл', type: 'file', required: true }],
  stages: [
    { id: 'split', name: 'Разделить на части', task: { program: { language: 'py', code: 'import glob, json, os\n\nname = glob.glob("*")[0]\nlines = open(name, encoding="utf-8").read().splitlines()\nn = 100\nprint(json.dumps(["\\n".join(lines[i:i + n]) for i in range(0, len(lines), n)], ensure_ascii=False))\n' }, environment: { files: ['${{ source }}'] } } },
    { id: 'work', name: 'Обработать части', after: ['split'], task: { program: { language: 'py', code: 'import sys\n\ntext = sys.stdin.read()\nprint(len(text.split()))\n' }, input: { values: '${{ stages.split.json }}' }, distribute: { merge: 'json' } } },
    { id: 'report', name: 'Отчёт', after: ['work'], task: { program: { language: 'py', code: 'import json, sys\n\nparts = json.load(sys.stdin)\nprint("Частей:", len(parts), "слов:", sum(int(p) for p in parts))\n' }, input: { from: '${{ stages.work.job }}' } } },
    { id: 'preview', name: 'Превью', after: ['work'], task: { program: { language: 'py', code: 'import sys\n\nprint(sys.stdin.read()[:200])\n' }, input: { text: '${{ stages.work.output }}' } } },
    { id: 'save', name: 'Сохранить отчёт', after: ['report', 'preview'], files: { do: 'write', to: 'Отчёты/${{ run.date }}.txt', text: '${{ stages.report.output }}\n\n${{ stages.preview.output }}' } },
  ],
});
async function chainAct(what, b) {
  $('ceError').textContent = '';
  const s = stageOf(ce.sel);
  switch (what) {
    case 'undo':
      if (!ce.past.length) return;
      ce.doc = JSON.parse(ce.past.pop());
      if (!stageOf(ce.sel)) ce.sel = '';
      return touchChain(true);
    case 'demo':
      mark();
      ce.doc = demoChain();
      saveChainDraft();
      return renderNew(true);
    case 'new':
      if (ce.doc.stages.length && !(await ask('Очистить схему?', 'Этапы будут удалены. Сохранённые шаблоны не изменятся.', 'Очистить'))) return;
      ce = { doc: newChain(), tpl: null, sel: '', past: ce.past };
      saveChainDraft();
      return renderNew(true);
    case 'tidy':
      mark();
      for (const x of ce.doc.stages) x.x = x.y = 0;
      return touchChain();
    case 'params':
      return paramsEditor(ce.doc.params, (list) => {
        mark();
        list.length ? (ce.doc.params = list) : delete ce.doc.params;
        $('cePN').textContent = list.length;
        touchChain(true);
      });
    case 'dup': {
      mark();
      const id = freeID(s.id.replace(/\d+$/, '') || 'step');
      ce.doc.stages.push({ ...structuredClone(s), id, name: (s.name || s.id) + ' (копия)', x: s.x + 20, y: s.y + NH + 34 });
      ce.sel = id;
      return touchChain(true);
    }
    case 'del':
      return dropStage(s.id);
    case 'close':
      ce.sel = '';
      paintChain();
      return paintSide();
    case 'stageYaml': {
      const { Text } = await work('format', { Spec: { orbita: 1, task: s.task } });
      return formModal('Настройки этапа', `<form class="grid"><textarea class="code" id="sgYaml" rows="18" spellcheck="false" aria-label="Описание задачи">${esc(Text)}</textarea><div class="actions"><button class="primary">Готово</button></div></form>`, async () => {
        const { Doc } = await work('parse', { Text: $('sgYaml').value });
        if (!Doc.task) throw Error('Опишите задачу в поле task');
        mark();
        stageOf(ce.sel).task = Doc.task;
        closeLayer($('modal'));
        touchChain(true);
      });
    }
    case 'yaml': {
      const { Text } = await work('format', { Spec: ce.doc });
      cfg = { ...cfg, text: Text, format: 'yaml', tpl: ce.tpl, params: ce.values || {} };
      return go('new/config');
    }
    case 'check':
      return checkChain();
    case 'save': {
      const { Text } = await work('format', { Spec: ce.doc });
      return saveTemplate(Text, ce.tpl, () => ((ce = null), saveChainDraft()));
    }
    case 'schedule': {
      const { Text } = await work('format', { Spec: ce.doc });
      return scheduleDialog({ Text, Params: readParams($('ceParams')), Name: ce.doc.name });
    }
    case 'run': {
      ce.launch ||= requestID();
      const out = await work('launch', { Spec: ce.doc, Params: readParams($('ceParams')), RequestID: ce.launch }, 120000);
      ce.launch = '';
      return started(out);
    }
  }
}
document.addEventListener('click', (e) => {
  const b = e.target.closest('[data-ce],[data-ceadd],[data-cesel]');
  if (!b || !ce) return;
  if (b.dataset.ceadd) return addStage(b.dataset.ceadd);
  if (b.dataset.cesel) return (ce.sel = b.dataset.cesel), paintChain(), paintSide();
  b.disabled = true;
  chainAct(b.dataset.ce, b)
    .catch((err) => {
      ce.launch = '';
      const left = err.list && $('ceParams') ? showParamErrors($('ceParams'), err.list) : [{ Text: err.message }];
      if ($('modal').open) fail(err);
      else if ($('ceError')) $('ceError').textContent = left.map(errText).join('\n');
    })
    .finally(() => (b.disabled = false));
});

/* Section «Задачи» */
const jobTabs = () => [['', 'Задачи'], ['chains', 'Цепочки', (data.Chains || []).filter((c) => c.State === 'running').length], ['auto', 'Автоматизация', (data.Schedules || []).length + rules.length || ''], ['projects', 'Проекты'], ['secrets', 'Секреты']];
let workKey = '',
  cmpQ = null; // tasks chosen for a comparison
function renderWorkTabs() {
  const [, tab = '', ...rest] = location.hash.slice(1).split('/');
  const id = decodeURIComponent(rest.join('/'));
  put($('jobTabs'), jobTabs().map(([k, t, n]) => `<a role="tab" aria-selected="${tab === k}" href="#jobs${k ? '/' + k : ''}">${t}${n ? `<em>${n}</em>` : ''}</a>`).join(''));
  $('jobsMain').hidden = !!tab;
  $('jobsExtra').hidden = !tab;
  if ($('jobTabs').dataset.at !== tab) {
    $('jobTabs').dataset.at = tab;
    showTab($('jobTabs'));
  }
  if (!tab) return (workKey = ''), false;
  const k = tab + '/' + id,
    fresh = workKey !== k,
    box = $('jobsExtra');
  workKey = k;
  if (tab === 'chains') id ? chainRunPage(box, id, fresh) : chainsPage(box);
  else if (tab === 'auto') autoPage(box, fresh);
  else if (tab === 'projects') id ? projectPage(box, id, fresh) : projectsPage(box, fresh);
  else if (tab === 'compare' && cmpQ) fresh && comparePage(box, cmpQ);
  else if (tab === 'secrets') secretsPage(box, fresh);
  else location.replace('#jobs');
  return true;
}
const chainTime = (c) => (c.State === 'running' ? `<span data-since="${c.Created}">${span(now() / 1000 - c.Created)}</span>` : span((c.Finished || c.Created) - c.Created));
function chainsPage(box) {
  const list = (data.Chains || []).slice().reverse();
  put(
    box,
    list.length
      ? `<div class="tableWrap"><table class="jobs full chainsT"><thead><tr><th>Цепочка</th><th>Состояние</th><th>Этапы</th><th>Создана</th><th>Время</th></tr></thead><tbody>${list
          .slice(0, 200)
          .map((c) => `<tr data-chainrow="${c.ID}" tabindex="0"><td><div class="task"><span class="kind">${icon('share', 16)}</span><div><b>${esc(c.Name)}</b><small>${c.Origin?.startsWith('rule:') ? 'по событию' : c.Origin ? 'по расписанию' : 'вручную'}</small></div></div></td><td><span class="state ${c.State}">${chainStates[c.State]}</span>${c.Paused ? '<span class="sub">приостановлена</span>' : ''}</td><td data-label="Этапы:"><span class="stageDots">${c.Stages.map((s) => `<i class="${s.State}" title="${esc(s.Name || s.ID)}: ${stageStates[s.State]}"></i>`).join('')}</span></td><td data-label="Создана:" title="${stamp(c.Created)}">${ago(c.Created)}</td><td data-label="Время:">${chainTime(c)}</td></tr>`)
          .join('')}</tbody></table></div>`
      : `<p class="quiet">Цепочки отсутствуют. ${ownCode() ? '<a href="#new/chain">Собрать цепочку</a>' : '<a href="#new/templates">Запустить шаблон</a>'}</p>`,
  );
}
let run = null; // { id, sel, detail }
async function chainRunPage(box, id, fresh) {
  const c = (data.Chains || []).find((x) => x.ID === id);
  if (fresh) {
    run = { id, sel: '' };
    box._html = null;
    box.innerHTML = '<p class="quiet">Загрузка…</p>';
  }
  const stampNow = c ? JSON.stringify([c.State, c.Paused, c.Stages]) : 'gone';
  if (!fresh && run.stamp === stampNow) return paintRun(box);
  if (run.busy) return;
  run.busy = true;
  const me0 = run;
  try {
    run.detail = await work('chain', { ID: id });
    run.stamp = stampNow;
    if (run === me0) paintRun(box);
  } catch (err) {
    if (run === me0) box.innerHTML = `<p class="quiet">${esc(err.message)} <a href="#jobs/chains">Все цепочки</a></p>`;
  } finally {
    me0.busy = false;
  }
}
function paintRun(box) {
  const d = run?.detail;
  if (!d || workKey !== 'chains/' + run.id) return;
  const stages = d.Graph.map((g) => ({ id: g.ID, name: g.Title, type: g.Kind, after: g.After, when: g.When, if: g.If, x: g.X, y: g.Y }));
  layout(stages);
  const st = (s) => d.Graph.find((g) => g.ID === s.id);
  const live = (g) => (g.Job && !g.Jobs?.length ? data.Jobs.find((j) => j.ID === g.Job) : null);
  const note = (s, r) => {
    const j = live(r),
      pct = j?.Plan ? Math.floor((100 * (j.Completed + (j.Live?.Progress || 0))) / j.Plan.Parts) : j?.Live?.Progress != null ? Math.floor(100 * j.Live.Progress) : null;
    if (r.State === 'running') return `<span class="state running">${pct != null ? pct + '%' : 'выполняется'}</span>${j?.State === 'pending' ? ' в очереди' : ''} <span data-since="${r.Started}">${span(now() / 1000 - r.Started)}</span>`;
    return `<span class="state ${{ done: 'done', failed: 'failed', skipped: 'cancelled', cancelled: 'cancelled' }[r.State] || 'pending'}">${stageStates[r.State]}</span>${r.Finished && r.Started ? ' ' + span(r.Finished - r.Started) : ''}`;
  };
  const doneN = d.Stages.filter((s) => !['waiting', 'running'].includes(s.State)).length;
  const sel = d.Graph.find((g) => g.ID === run.sel);
  const active = d.State === 'running';
  const own = role !== 'tenant' || d.Owner === me().ID || may('tasks.manage');
  put(
    box,
    `<div class="ntBack"><a href="#jobs/chains">${icon('undo', 16)}Цепочки</a><b>${esc(d.Name)}</b><span class="state ${d.State}">${chainStates[d.State]}</span>${d.Paused ? '<span class="warnText">приостановлена</span>' : ''}<span class="muted">${doneN} из ${d.Stages.length}, ${chainTime(d)}</span></div>
${d.Error ? `<p class="fit wait slim">${esc(d.Error)}</p>` : ''}
${own ? `<div class="row">${active ? `<button data-run="${d.Paused ? 'chain-resume' : 'chain-pause'}">${icon(d.Paused ? 'play' : 'pause', 16)}${d.Paused ? 'Продолжить' : 'Приостановить'}</button><button class="danger" data-run="chain-cancel">${icon('stop', 16)}Отменить</button>` : `<button data-run="relaunch">${icon('repeat', 16)}Запустить снова</button><button class="danger" data-run="chain-delete">${icon('trash', 16)}Удалить</button>`}${d.Source ? `<button data-run="edit">${icon('settings', 16)}Открыть в конструкторе</button>` : ''}<button data-run="logs">${icon('logs', 16)}Журнал</button></div>` : ''}
<div class="ceBody"><div class="canvas" id="runCanvas">${graphHTML(stages, { state: st, note, sel: run.sel })}</div><aside class="inspector">${sel ? stageCard(sel, own, active) : `<h2>Запуск</h2><dl class="facts"><dt>Начат</dt><dd>${stamp(d.Created)}</dd>${d.Finished ? `<dt>Завершён</dt><dd>${stamp(d.Finished)}</dd>` : ''}${Object.entries(d.Params || {}).map(([k, v]) => `<dt>${esc(k)}</dt><dd>${esc(typeof v === 'object' ? JSON.stringify(v) : storeTitle(v) || v)}</dd>`).join('')}${d.Event ? `<dt>Событие</dt><dd>${esc(d.Event.path || d.Event.name || d.Event.type)}</dd>` : ''}<dt>ID</dt><dd><code>${d.ID}</code></dd></dl><p class="hint">Для просмотра результата и журнала выберите этап.</p>`}</aside></div>`,
  );
}
function stageCard(s, own, active) {
  const over = !['waiting', 'running'].includes(s.State);
  return `<div class="head"><h2>${esc(s.Title)}</h2><button type="button" class="ghost icon" data-runsel="" aria-label="Закрыть">${icon('close', 16)}</button></div><p><span class="state ${{ done: 'done', failed: 'failed', running: 'running' }[s.State] || 'cancelled'}">${stageStates[s.State]}</span>${s.Attempt > 1 ? `, попытка ${s.Attempt}` : ''}${s.Note ? `, ${esc(s.Note)}` : ''}</p>
${s.Error ? `<pre class="bad">${esc(s.Error)}</pre>` : ''}
<div class="row">${s.Jobs?.length ? s.Jobs.slice(0, 50).map((id, i) => `<button data-open="${id}">${icon('external', 16)}Вариант ${i + 1}</button>`).join('') : s.Job ? `<button data-open="${s.Job}">${icon('external', 16)}Задача этапа</button>` : ''}${own && over ? `<button data-run="chain-retry" data-stage="${esc(s.ID)}">${icon('repeat', 16)}Повторить с этого этапа</button>` : ''}${own && ['failed', 'cancelled', 'waiting', 'running'].includes(s.State) && (active || over) ? `<button data-run="chain-skip" data-stage="${esc(s.ID)}">Пропустить</button>` : ''}</div>
${s.Output ? `<h3>Вывод${s.Cut ? ' (начало)' : ''}</h3><pre id="stageOut">${esc(s.Output.slice(0, 20000))}</pre>` : ''}
${s.Files?.length ? `<h3>Файлы</h3><ul class="plainList">${s.Files.slice(0, 50).map((f) => `<li><button class="link" data-fopen="${f.File}">${esc(f.Name)}</button> <small class="muted">${size(f.Size)}</small></li>`).join('')}${s.Files.length > 50 ? `<li class="muted">и ещё ${s.Files.length - 50}</li>` : ''}</ul>` : ''}`;
}
document.addEventListener('click', async (e) => {
  const row = e.target.closest('[data-chainrow]');
  if (row) return go('jobs/chains/' + row.dataset.chainrow);
  const node = e.target.closest('#runCanvas [data-node]'),
    sel = e.target.closest('[data-runsel]');
  if (node || sel) {
    run.sel = node ? node.dataset.node : '';
    return paintRun($('jobsExtra'));
  }
  const b = e.target.closest('[data-run]');
  if (!b || !run) return;
  const what = b.dataset.run,
    Stage = b.dataset.stage || '';
  b.disabled = true;
  try {
    if (what === 'logs') return openLogs(run.id, run.detail.Name);
    if (what === 'edit') return await editJob(run.id);
    if (what === 'relaunch') return started(await work('relaunch', { ID: run.id, RequestID: requestID() }, 120000));
    if (what === 'chain-cancel' && !(await ask('Отменить цепочку?', 'Выполняющиеся этапы остановятся, остальные не начнутся. Готовые результаты сохранятся.', 'Отменить цепочку'))) return;
    if (what === 'chain-delete' && !(await ask('Удалить запуск?', 'Запись о запуске будет удалена. Задачи этапов и файлы сохранятся.', 'Удалить'))) return;
    if (what === 'chain-retry' && !(await ask('Повторить с этого этапа?', 'Этап и все зависящие от него этапы будут выполнены повторно. Результаты независимых ветвей сохранятся.', 'Повторить'))) return;
    if (what === 'chain-skip') {
      return formModal('Пропустить этап', `<form class="grid"><p>Следующие этапы продолжат работу без него.</p><label>Результат вместо выполнения<textarea id="skOut" rows="3" placeholder="Требуется, если последующие этапы используют вывод"></textarea></label><div class="actions"><button class="primary">Пропустить</button></div></form>`, async () => {
        await work(what, { ID: run.id, Stage, Output: $('skOut').value });
        closeLayer($('modal'));
        run.stamp = '';
      });
    }
    await work(what, { ID: run.id, Stage });
    run.stamp = '';
    if (what === 'chain-delete') go('jobs/chains');
  } catch (err) {
    fail(err);
  } finally {
    b.disabled = false;
  }
});
document.addEventListener('keydown', (e) => {
  if (e.key !== 'Enter') return;
  if (e.target.matches('[data-chainrow]')) go('jobs/chains/' + e.target.dataset.chainrow);
  if (e.target.matches('#runCanvas [data-node]')) e.target.click();
});

/* Schedules and rules */
async function autoPage(box, fresh) {
  if (fresh) {
    box._html = null;
    box.innerHTML = '<p class="quiet">Загрузка…</p>';
  }
  if (fresh || Date.now() - (autoPage.at || 0) > 5000) {
    autoPage.at = Date.now();
    try {
      await Promise.all([loadRules(), templates ? 0 : loadTemplates()]);
    } catch (err) {
      return fresh && (box.innerHTML = `<p class="quiet">${esc(err.message)}</p>`);
    }
    if (!workKey.startsWith('auto')) return;
  }
  const what = (s) => {
    if (s.Launch) return esc(s.Launch.Name || templates.find((t) => t.ID === s.Launch.Template)?.Name || 'Цепочка');
    const j = data.Jobs.find((x) => x.ID === s.Job);
    return j ? `<button class="link" data-open="${j.ID}">${esc(jobName(j))}</button>` : 'Задача ' + esc(s.Job.slice(0, 8));
  };
  const watch = (r) => ({ storage: `файлы ${r.Exts?.length ? r.Exts.map((x) => '.' + x.replace(/^\*?\./, '')).join(', ') + ' ' : ''}в «${r.Folder || 'всём хранилище'}»`, github: `${r.Repo}${r.Branch ? '@' + r.Branch : ''}`, finished: `${r.Match ? `«${r.Match}» ` : 'любая задача '}${{ done: 'завершена успешно', failed: 'завершена с ошибкой' }[r.Result] || 'завершена'}`, http: 'запрос на адрес правила' })[r.On];
  put(
    box,
    `<section class="block"><div class="head"><h2>Расписания</h2></div>${
      data.Schedules?.length
        ? `<div class="cards2">${data.Schedules.map((s) => `<article class="autoCard ${s.Paused ? 'off' : ''}"><div><b>${what(s)}</b>${s.Jobs?.length > 1 ? `<small>серия из ${s.Jobs.length} задач</small>` : ''}<small><code>${esc(s.Cron)}</code>${s.Zone ? ', ' + esc(s.Zone) : ''}${s.Overlap ? '; ' + overlaps[s.Overlap].toLowerCase() : ''}</small><small>${s.Paused ? 'Приостановлено' : 'Следующий запуск ' + stamp(s.Next)}${s.Runs ? `, выполнено ${s.Runs}` : ''}${s.Skipped ? `, пропущено ${s.Skipped}` : ''}</small>${s.Error ? `<small class="badText">${esc(s.Error)}</small>` : ''}</div><div class="ops"><button class="ghost" data-auto="run" data-id="${s.ID}">Запустить сейчас</button><button class="ghost" data-auto="edit" data-id="${s.ID}">Изменить</button><button class="ghost" data-sched="${s.Paused ? 'schedule-resume' : 'schedule-pause'}" data-sid="${s.ID}">${s.Paused ? 'Возобновить' : 'Приостановить'}</button><button class="ghost danger" data-sched="schedule-delete" data-sid="${s.ID}">Удалить</button></div></article>`).join('')}</div>`
        : '<p class="quiet">Расписания отсутствуют. Повторение назначается в форме задачи, в шаблоне или в конструкторе.</p>'
    }</section><section class="block"><div class="head"><h2>Правила событий</h2><button data-auto="new">${icon('plus', 16)}Новое правило</button></div>${
      rules.length
        ? `<div class="cards2">${rules.map((r) => `<article class="autoCard ${r.Disabled ? 'off' : ''}"><div><b>${esc(r.Name)}</b><small>${ruleKinds[r.On]}: ${esc(watch(r))}</small><small>→ ${esc(templates.find((t) => t.ID === r.Launch.Template)?.Name || 'собственное описание')}</small><small>${r.Disabled ? 'Отключено' : `Срабатываний ${r.Fired || 0}`}</small>${r.Log?.length ? `<details><summary>Журнал</summary><ul class="plainList">${r.Log.slice().reverse().slice(0, 20).map((l) => `<li><small>${stamp(l.At)}</small> ${esc(l.What)} ${l.Error ? `<span class="badText">${esc(l.Error)}</span>` : l.Skip ? `<span class="muted">пропущено: ${esc(l.Skip)}</span>` : l.Run ? ((data.Chains || []).some((c) => c.ID === l.Run) ? `<a href="#jobs/chains/${l.Run}">запуск</a>` : `<button class="link" data-open="${l.Run}">запуск</button>`) : ''}</li>`).join('')}</ul></details>` : ''}</div><div class="ops"><button class="ghost" data-auto="rule" data-id="${r.ID}">Изменить</button><button class="ghost" data-auto="${r.Disabled ? 'rule-on' : 'rule-off'}" data-id="${r.ID}">${r.Disabled ? 'Включить' : 'Отключить'}</button>${r.On === 'http' || r.On === 'github' ? `<button class="ghost" data-auto="rule-key" data-id="${r.ID}">Новый ключ</button>` : ''}<button class="ghost danger" data-auto="rule-delete" data-id="${r.ID}">Удалить</button></div></article>`).join('')}</div>`
        : '<p class="quiet">Правила отсутствуют. Правило запускает шаблон при появлении файла, обновлении ветки, завершении задачи или получении запроса.</p>'
    }</section>`,
  );
}
document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-auto]');
  if (!b) return;
  const { auto: what, id } = b.dataset;
  try {
    if (what === 'new') return await openRule({});
    if (what === 'rule') return await openRule(structuredClone(rules.find((r) => r.ID === id)));
    if (what === 'edit') return editSchedule(data.Schedules.find((s) => s.ID === id));
    if (what === 'run') return await act('schedule-run', { ID: id }), toast('Запуск начат');
    if (what === 'rule-delete' && !(await ask('Удалить правило?', 'События больше не будут инициировать запуски.', 'Удалить'))) return;
    if (what === 'rule-key' && !(await ask('Выпустить новый ключ?', 'Прежний ключ сразу перестанет работать.', 'Выпустить'))) return;
    const out = await work(what, { ID: id });
    if (what === 'rule-key') showRuleKey(out);
    autoPage.at = 0;
    renderWorkTabs();
  } catch (err) {
    fail(err);
  }
});

/* Secrets */
async function secretsPage(box, fresh) {
  if (!fresh) return;
  box._html = null;
  box.innerHTML = '<p class="quiet">Загрузка…</p>';
  try {
    await loadSecrets();
  } catch (err) {
    return (box.innerHTML = `<p class="quiet">${esc(err.message)}</p>`);
  }
  if (workKey !== 'secrets/') return;
  const trusted = data.Nodes.filter((n) => n.Trusted).map((n) => n.Name);
  box.innerHTML = `<section class="block"><div class="head"><h2>Секреты</h2><button id="secNew">${icon('plus', 16)}Новый секрет</button></div>${secretList.length ? `<div class="cards2">${secretList.map((s) => `<article class="autoCard"><div><b>${esc(s.Name)}</b><small>${esc(s.Note || '')}</small><small>${s.Mine ? 'Ваш' : 'Общий'}, версия ${s.Version}, изменён ${ago(s.Updated)}</small></div>${s.Mine || role !== 'tenant' ? `<div class="ops"><button class="ghost" data-secedit="${s.ID}">Изменить</button><button class="ghost danger" data-secrevoke="${s.ID}">Отозвать</button></div>` : ''}</article>`).join('')}</div>` : '<p class="quiet">Секреты отсутствуют.</p>'}<p class="hint">Значения хранятся зашифрованными и не показываются. Их получают только разрешённые задачи и проекты на доверенных устройствах${data.Nodes.length && may('devices.view') ? `: ${trusted.length ? esc(trusted.join(', ')) : 'доверенные устройства отсутствуют, отметка устанавливается в настройках устройства'}` : ''}. Программа, получившая секрет, может прочитать его значение, поэтому передавайте секреты только проверенному коду.</p></section>`;
  const again = () => ((workKey = ''), renderWorkTabs());
  $('secNew').onclick = () => secretDialog(null, again);
  box.onclick = async (e) => {
    const ed = e.target.closest('[data-secedit]'),
      rv = e.target.closest('[data-secrevoke]');
    const s = secretList.find((x) => x.ID === (ed?.dataset.secedit || rv?.dataset.secrevoke));
    if (ed) return secretDialog(s, again);
    if (rv && (await ask(`Отозвать секрет ${s.Name}?`, 'Новые запуски с ним не начнутся. Программы, уже получившие значение, сохранят его до завершения.', 'Отозвать')))
      try {
        await work('secret-delete', { ID: s.ID });
        again();
      } catch (err) {
        fail(err);
      }
  };
}

/* Projects of experiments */
async function projectsPage(box, fresh) {
  if (!fresh) return;
  box._html = null;
  box.innerHTML = '<p class="quiet">Загрузка…</p>';
  try {
    const list = await work('projects');
    if (workKey !== 'projects/') return;
    box.innerHTML = list.length
      ? `<div class="cards2">${list.map((p) => `<a class="autoCard" href="#jobs/projects/${encodeURIComponent(p.Name)}"><div><b>${esc(p.Name)}</b><small>${count(p.Tasks, 'задача', 'задачи', 'задач')}, ${count(p.Runs, 'запуск', 'запуска', 'запусков')}</small><small>готово ${p.Done}${p.Failed ? `, <span class="badText">с ошибкой ${p.Failed}</span>` : ''}${p.Running ? `, в работе ${p.Running}` : ''}</small>${p.Metrics?.length ? `<small>метрики: ${esc(p.Metrics.join(', '))}</small>` : ''}</div></a>`).join('')}</div>`
      : '<p class="quiet">Проекты отсутствуют. Укажите проект в форме задачи или в её карточке, чтобы сравнивать запуски.</p>';
  } catch (err) {
    box.innerHTML = `<p class="quiet">${esc(err.message)}</p>`;
  }
}
let cmp = null;
async function projectPage(box, name, fresh) {
  if (!fresh) return;
  await comparePage(box, { Project: name, title: name, back: '#jobs/projects' });
}
async function comparePage(box, q) {
  scrollTo(0, 0);
  box._html = null;
  box.innerHTML = '<p class="quiet">Загрузка…</p>';
  cmp = { q, metric: '', goal: 'max', sort: '', desc: false, text: '', state: '' };
  await loadCompare(box);
}
async function loadCompare(box) {
  try {
    cmp.d = await work('compare', { Project: cmp.q.Project, IDs: cmp.q.IDs, Metric: cmp.metric, Goal: cmp.goal });
  } catch (err) {
    return (box.innerHTML = `<p class="quiet">${esc(err.message)}</p>`);
  }
  if (!cmp.metric && cmp.d.Metrics.length) {
    cmp.metric = cmp.d.Metrics.find((m) => /acc|score|точн/i.test(m)) || cmp.d.Metrics[0];
    cmp.goal = /loss|err|time|ошиб/i.test(cmp.metric) ? 'min' : 'max';
    return loadCompare(box);
  }
  paintCompare(box);
}
const metricOf = (r, m) => (m === 'time' ? r.Seconds || null : (r.Metrics?.[m] ?? null));
const short = (v) => (v == null ? '—' : typeof v === 'number' ? (Math.abs(v) >= 1000 || Number.isInteger(v) ? nf(v, 2) : Number(v.toPrecision(4)).toLocaleString('ru-RU', { maximumSignificantDigits: 4 })) : v);
function paintCompare(box) {
  const { d, metric } = cmp;
  const cols = [...d.Params.map((p) => ['p:' + p, p]), ...d.Metrics.map((m) => ['m:' + m, m]), ['time', 'Время'], ['wait', 'Ожидание'], ['cpu', 'CPU·с'], ['mem', 'Память'], ['worker', 'Устройство'], ['version', 'Версия']];
  const get = (r, k) => (k.startsWith('p:') ? r.Params?.[k.slice(2)] : k.startsWith('m:') ? r.Metrics?.[k.slice(2)] : { time: r.Seconds, wait: r.Wait, cpu: r.CPUSeconds, mem: r.PeakMiB, worker: r.Worker, version: r.Version, state: r.State, name: r.Name + String(r.Part).padStart(5, '0') }[k]);
  let rows = d.Rows.filter((r) => (!cmp.state || r.State === cmp.state) && (!cmp.text || JSON.stringify([r.Name, r.Params, r.Worker, r.Version, r.Error]).toLowerCase().includes(cmp.text.toLowerCase())));
  if (cmp.sort)
    rows = rows.slice().sort((a, b) => {
      const x = get(a, cmp.sort),
        y = get(b, cmp.sort);
      if (x == null || x === '') return 1;
      if (y == null || y === '') return -1;
      const n = !isNaN(+x) && !isNaN(+y) ? +x - +y : String(x).localeCompare(String(y), 'ru', { numeric: true });
      return cmp.desc ? -n : n;
    });
  const best = d.Rows.find((r) => r.Best);
  const th = (k, t) => `<th aria-sort="${cmp.sort === k ? (cmp.desc ? 'descending' : 'ascending') : 'none'}"><button class="ghost" data-cmpsort="${esc(k)}">${esc(t)}${cmp.sort === k ? icon(cmp.desc ? 'down' : 'up', 12) : ''}</button></th>`;
  box.innerHTML = `<div class="ntBack"><a href="${cmp.q.back}">${icon('undo', 16)}Назад</a><b>${esc(cmp.q.title)}</b><span class="grow"></span><button class="ghost" data-cmp="csv">${icon('download', 16)}CSV</button><button class="ghost" data-cmp="json">${icon('download', 16)}JSON</button></div>
<div class="toolbar"><div class="tools"><label class="inl">Лучший по <select id="cmpMetric"><option value="">не определять</option>${[...d.Metrics, 'time'].map((m) => opt(m, m === 'time' ? 'время' : m, metric)).join('')}</select></label><select id="cmpGoal" aria-label="Направление">${opt('max', 'максимум', cmp.goal)}${opt('min', 'минимум', cmp.goal)}</select><select id="cmpState" aria-label="Состояние">${opt('', 'Все состояния', cmp.state)}${['done', 'failed', 'running', 'pending', 'cancelled'].map((s) => opt(s, states[s], cmp.state)).join('')}</select><label class="field search"><span data-icon="search">${icon('search', 16)}</span><input type="search" id="cmpText" value="${esc(cmp.text)}" placeholder="Фильтр" aria-label="Фильтр запусков"></label></div></div>
${best ? `<div class="best"><span class="lbl2">Лучший результат</span><b>${esc(metric === 'time' ? 'время' : metric)} ${short(metricOf(best, metric))}${metric === 'time' ? ' с' : ''}</b><span>${Object.entries(best.Params || {}).map(([k, v]) => `${esc(k)} = ${esc(v)}`).join(', ') || esc(best.Name)}</span><button data-cmprun="${best.Task}|${best.Part || 0}">${icon('repeat', 16)}Повторить с этими параметрами</button></div>` : ''}
${metric ? scatterHTML(d.Rows, metric) : ''}
<div class="tableWrap"><table class="files cmp"><thead><tr>${th('name', 'Запуск')}${th('state', 'Состояние')}${cols.map(([k, t]) => th(k, t)).join('')}<th></th></tr></thead><tbody>${rows
    .slice(0, 500)
    .map((r) => `<tr class="${r.Best ? 'bestRow' : ''}"><td><button class="link" data-open="${r.Task}">${esc(r.Name)}</button>${r.Part ? ` <small class="muted">№ ${r.Part}</small>` : ''}</td><td><span class="state ${r.State}">${states[r.State] || r.State}</span>${r.Error ? `<small class="badText" title="${esc(r.Error)}">${esc(failNames[r.Fail] || '')}</small>` : ''}</td>${cols.map(([k]) => `<td>${k === 'mem' ? (r.PeakMiB ? mib(r.PeakMiB) : '—') : k === 'time' || k === 'wait' ? (get(r, k) ? span(Math.round(get(r, k))) : '—') : esc(short(get(r, k) ?? null))}</td>`).join('')}<td><button class="ghost icon" data-cmprun="${r.Task}|${r.Part || 0}" title="Повторить этот запуск" aria-label="Повторить">${icon('repeat', 16)}</button></td></tr>`)
    .join('')}</tbody></table></div>${rows.length ? '' : `<p class="quiet">${d.Rows.length ? 'Запуски, соответствующие фильтру, отсутствуют.' : 'Запуски отсутствуют.'}</p>`}${rows.length > 500 ? `<p class="hint">Показаны первые 500 из ${rows.length}. Полный список есть в CSV.</p>` : ''}`;
  const reload = () => ((cmp.metric = $('cmpMetric').value), (cmp.goal = $('cmpGoal').value), loadCompare(box));
  $('cmpMetric').onchange = $('cmpGoal').onchange = reload;
  $('cmpState').onchange = (e) => ((cmp.state = e.target.value), paintCompare(box));
  $('cmpText').onchange = (e) => ((cmp.text = e.target.value), paintCompare(box));
  box.onclick = async (e) => {
    const s = e.target.closest('[data-cmpsort]'),
      x = e.target.closest('[data-cmp]'),
      r = e.target.closest('[data-cmprun]');
    try {
      if (s) {
        cmp.desc = cmp.sort === s.dataset.cmpsort && !cmp.desc;
        cmp.sort = s.dataset.cmpsort;
        paintCompare(box);
      }
      if (x) {
        const { Text } = await work('report', { Project: cmp.q.Project, IDs: cmp.q.IDs, Metric: cmp.metric, Goal: cmp.goal, Format: x.dataset.cmp });
        saveText(fileSafe(cmp.q.title) + '.' + x.dataset.cmp, Text, x.dataset.cmp === 'csv' ? 'text/csv' : 'application/json');
      }
      if (r) {
        const [ID, Part] = r.dataset.cmprun.split('|');
        +Part ? await work('rerun-one', { ID, Part: +Part }) : await act('repeat', { ID });
        toast('Запуск поставлен в очередь');
      }
    } catch (err) {
      fail(err);
    }
  };
  bindScatter(box, metric);
}
// scatterHTML shows one metric for every run in their order: one series, so
// one colour; failed runs stand on the axis with a cross.
function scatterHTML(rows, m) {
  const list = rows.map((r, i) => ({ r, i, v: metricOf(r, m) })).filter((x) => x.v != null || x.r.State === 'failed');
  const vals = list.filter((x) => x.v != null).map((x) => x.v);
  if (vals.length < 2) return '';
  let lo = Math.min(...vals),
    hi = Math.max(...vals);
  if (lo === hi) (lo -= 1), (hi += 1);
  const W = 900,
    H = 200,
    L = 64,
    B = 24,
    X = (i) => L + 10 + ((W - L - 24) * i) / Math.max(1, rows.length - 1),
    Y = (v) => 12 + (H - B - 24) * (1 - (v - lo) / (hi - lo));
  const ticks = [lo, (lo + hi) / 2, hi];
  return `<figure class="mchart"><figcaption>${esc(m === 'time' ? 'Время, с' : m)} по запускам</figcaption><div class="plot"><svg viewBox="0 0 ${W} ${H}" role="img" aria-label="${esc(m)} по запускам, от ${short(lo)} до ${short(hi)}">${ticks.map((t) => `<line class="gridl" x1="${L}" x2="${W}" y1="${Y(t)}" y2="${Y(t)}"/><text x="${L - 8}" y="${Y(t) + 4}" text-anchor="end">${esc(short(t))}</text>`).join('')}<text x="${L + 10}" y="${H - 4}">1</text><text x="${W - 4}" y="${H - 4}" text-anchor="end">${rows.length}</text>${list.map((x) => (x.v == null ? `<path class="miss" d="M${X(x.i) - 4} ${H - B - 4}l8 8m0 -8l-8 8" data-pt="${x.i}"/>` : `<circle class="${x.r.Best ? 'top' : ''}" cx="${X(x.i)}" cy="${Y(x.v)}" r="${x.r.Best ? 6 : 4}" data-pt="${x.i}"/>`)).join('')}</svg><div class="tip" hidden></div></div></figure>`;
}
function bindScatter(box, m) {
  const p = box.querySelector('.plot');
  if (!p) return;
  const tip = p.querySelector('.tip'),
    pts = [...p.querySelectorAll('[data-pt]')];
  p.onpointermove = (e) => {
    let near,
      d0 = 26;
    for (const c of pts) {
      const b = c.getBoundingClientRect(),
        d = Math.hypot(b.x + b.width / 2 - e.clientX, b.y + b.height / 2 - e.clientY);
      if (d < d0) (d0 = d), (near = c);
    }
    tip.hidden = !near;
    if (!near) return;
    const r = cmp.d.Rows[+near.dataset.pt],
      f = p.getBoundingClientRect(),
      b = near.getBoundingClientRect();
    tip.innerHTML = `<b>${metricOf(r, m) == null ? 'Ошибка' : short(metricOf(r, m))}</b><small>${esc(r.Name)}${r.Part ? ' № ' + r.Part : ''}</small>${Object.entries(r.Params || {}).slice(0, 8).map(([k, v]) => `<small>${esc(k)}: ${esc(v)}</small>`).join('')}`;
    tip.style.left = Math.min(f.width - tip.offsetWidth - 4, Math.max(4, b.x - f.x - tip.offsetWidth / 2)) + 'px';
    tip.style.top = Math.max(0, b.y - f.y - tip.offsetHeight - 10) + 'px';
  };
  p.onpointerleave = () => (tip.hidden = true);
}
// lineHTML shows how one metric changed during a run.
function lineHTML(name, pts) {
  if (pts.length < 2) return '';
  const W = 520,
    H = 130,
    L = 52,
    t0 = pts[0].T,
    t1 = pts[pts.length - 1].T || t0 + 1;
  let lo = Math.min(...pts.map((p) => p.V)),
    hi = Math.max(...pts.map((p) => p.V));
  if (lo === hi) (lo -= 1), (hi += 1);
  const X = (t) => L + ((W - L - 8) * (t - t0)) / Math.max(1, t1 - t0),
    Y = (v) => 10 + (H - 28) * (1 - (v - lo) / (hi - lo));
  return `<figure class="mchart small" data-spark='${esc(JSON.stringify(pts.map((p) => [Math.round(X(p.T)), Math.round(Y(p.V)), p.V, p.T - t0])))}'><figcaption>${esc(name)} <b>${short(pts[pts.length - 1].V)}</b></figcaption><div class="plot"><svg viewBox="0 0 ${W} ${H}" role="img" aria-label="${esc(name)}: от ${short(lo)} до ${short(hi)}, последнее ${short(pts[pts.length - 1].V)}">${[lo, hi].map((v) => `<line class="gridl" x1="${L}" x2="${W}" y1="${Y(v)}" y2="${Y(v)}"/><text x="${L - 6}" y="${Y(v) + 4}" text-anchor="end">${esc(short(v))}</text>`).join('')}<polyline points="${pts.map((p) => X(p.T).toFixed(1) + ',' + Y(p.V).toFixed(1)).join(' ')}"/><circle r="4" hidden class="cur"/></svg><div class="tip" hidden></div></div></figure>`;
}
document.addEventListener('pointermove', (e) => {
  const f = e.target.closest?.('[data-spark]');
  if (!f) return;
  const pts = (f._pts ||= JSON.parse(f.dataset.spark)),
    svg = f.querySelector('svg'),
    b = svg.getBoundingClientRect(),
    x = ((e.clientX - b.x) / b.width) * 520;
  const p = pts.reduce((a, c) => (Math.abs(c[0] - x) < Math.abs(a[0] - x) ? c : a)),
    tip = f.querySelector('.tip'),
    cur = f.querySelector('.cur');
  cur.removeAttribute('hidden');
  cur.setAttribute('cx', p[0]);
  cur.setAttribute('cy', p[1]);
  tip.hidden = false;
  tip.innerHTML = `<b>${short(p[2])}</b><small>${ms(p[3])} от начала</small>`;
  tip.style.left = Math.min(b.width - tip.offsetWidth, Math.max(0, (p[0] / 520) * b.width - tip.offsetWidth / 2)) + 'px';
  tip.style.top = '-6px';
});

/* Logs of a task or a chain */
let logs = null;
async function openLogs(id, title, part) {
  logs = { id, title, Part: part || 0, Attempt: 0, Stage: '', Name: '', Level: '', Query: '' };
  sheet('Журнал: ' + title, '<p class="quiet">Загрузка…</p>', { type: 'logs', id, refresh: () => logs && Date.now() - logs.at > 1500 && loadJobLogs() });
  await loadJobLogs();
}
async function loadJobLogs() {
  const l = logs;
  l.at = Date.now();
  let d;
  try {
    d = await work('logs', { ID: l.id, Part: l.Part, Attempt: l.Attempt, Stage: l.Stage, Name: l.Name, Level: l.Level, Query: l.Query });
  } catch (err) {
    return fail(err);
  }
  if (logs !== l || sheetState?.type !== 'logs') return;
  const src = d.Sources || [];
  const uniq = (f) => [...new Set(src.map(f).filter(Boolean))];
  const parts = uniq((s) => s.Part),
    tries = uniq((s) => s.Attempt),
    stages = uniq((s) => s.Stage),
    devs = uniq((s) => s.Worker);
  const sel = (k, name, list, f = (x) => x) => (list.length > 1 || l[k] ? `<select data-logf="${k}" aria-label="${name}"><option value="">${name}</option>${list.map((x) => opt(x, f(x), l[k])).join('')}</select>` : '');
  if (!$('logBox')) {
    $('sheetBody').innerHTML = `<div class="logTools" id="logTools"></div><div class="logTools"><label class="field search"><span data-icon="search">${icon('search', 16)}</span><input type="search" id="logQ" placeholder="Поиск, можно через |" aria-label="Поиск по журналу"></label><button class="ghost" id="logSave">${icon('download', 16)}Скачать</button></div><div id="logBox" class="logBox" role="log" tabindex="0" aria-label="Строки журнала"></div><p class="hint" id="logNote"></p>`;
    let timer;
    $('logQ').oninput = (e) => (clearTimeout(timer), (timer = setTimeout(() => ((l.Query = e.target.value), loadJobLogs()), 300)));
    $('logSave').onclick = async () => {
      try {
        const { Text } = await work('log-file', { ID: l.id, Part: l.Part, Attempt: l.Attempt, Stage: l.Stage, Name: l.Name, Level: l.Level, Query: l.Query });
        saveText(fileSafe(l.title) + '.log', Text);
      } catch (err) {
        fail(err);
      }
    };
    $('logTools').onchange = (e) => {
      const k = e.target.dataset.logf;
      l[k] = k === 'Part' || k === 'Attempt' ? +e.target.value : e.target.value;
      loadJobLogs();
    };
  }
  put($('logTools'), sel('Stage', 'Все этапы', stages) + sel('Part', 'Все части', parts, (x) => 'Часть ' + x) + sel('Attempt', 'Все попытки', tries, (x) => 'Попытка ' + x) + sel('Name', 'Все устройства', devs) + `<select data-logf="Level" aria-label="Что показать">${[['', 'Всё'], ['out', 'Только вывод'], ['diag', 'Только диагностика']].map(([v, t]) => opt(v, t, l.Level)).join('')}</select>`);
  const box = $('logBox'),
    end = box.scrollTop + box.clientHeight >= box.scrollHeight - 30;
  const many = parts.length > 1 || stages.length > 1;
  put(
    box,
    d.Lines.map((x) => `<div class="ll ${x.s}"><time title="${new Date(x.t).toLocaleString('ru-RU')}">${new Date(x.t).toLocaleTimeString('ru-RU')}</time>${many ? `<i title="${esc(x.worker || '')}">${esc(x.stage || '')}${x.part ? ' №' + x.part : ''}</i>` : ''}<span>${esc(x.m)}</span></div>`).join('') || '<p class="quiet">Строки отсутствуют.</p>',
  );
  if (end) box.scrollTop = box.scrollHeight;
  $('logNote').textContent = d.More ? 'Показаны последние 2000 строк. Полный журнал можно скачать.' : '';
}
