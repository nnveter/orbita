/* Chains: the editor of the graph, a run on the graph, and the pages of the
   section «Задачи» about everything that starts by itself or is compared. */

const stageKinds = {
  task: ['Программа', 'local', 'Скрипт, проект или контейнер'],
  split: ['Разделение', 'sweep', 'Программа формирует список частей работы'],
  parts: ['Обработка частей', 'tasks', 'Отдельный запуск на каждую часть'],
  reduce: ['Сборка частей', 'check', 'Программа проверяет и объединяет результаты частей'],
  template: ['Шаблон', 'copy', 'Готовый шаблон задачи или цепочки'],
  files: ['Файлы', 'folder', 'Копирование, перенос, запись'],
  merge: ['Объединение', 'share', 'Сбор результатов этапов'],
  http: ['HTTP-запрос', 'globe', 'Обращение к внешней службе без устройства'],
  condition: ['Условие', 'help', 'Выбор ветви да или нет'],
  confirm: ['Подтверждение', 'shield', 'Ожидание решения пользователя'],
  notify: ['Уведомление', 'link', 'Telegram, Slack или вебхук'],
};
const starters = { py: 'print("готово")\n', js: 'console.log("готово")\n', sh: 'echo "готово"\n', ps1: 'Write-Output "готово"\n', ts: 'const text: string = "готово";\nconsole.log(text);\n', go: 'package main\n\nimport "fmt"\n\nfunc main() {\n\tfmt.Println("готово")\n}\n', rb: 'puts "готово"\n', php: '<?php\necho "готово\\n";\n' };
const systems = { linux: ['Linux', 'linux'], windows: ['Windows', 'windows'], darwin: ['macOS', 'apple'], android: ['Android', 'android'] };
// Languages that run in WebAssembly, and those with packages of their own.
const inWasm = ['py', 'js'],
  packagesOf = { py: 'numpy pandas==2.2.*', js: 'lodash sharp@^0.33', ts: 'lodash sharp@^0.33' };
const stageStates = { waiting: 'Ожидает', running: 'Выполняется', done: 'Готов', failed: 'Ошибка', skipped: 'Пропущен', cancelled: 'Отменён' };
const chainStates = { running: 'Выполняется', done: 'Готово', failed: 'Ошибка', cancelled: 'Отменена' };
const kindOf = (s) => s.type || (s.task ? 'task' : s.template != null ? 'template' : s.files ? 'files' : s.merge ? 'merge' : s.if != null ? 'condition' : s.notify ? 'notify' : s.http ? 'http' : s.confirm ? 'confirm' : 'task');
const forks = (kind) => kind === 'condition' || kind === 'confirm'; // stages with the ways yes and no
const asked = (r) => r.Kind === 'confirm' && r.State === 'running';
const afterID = (a) => a.split('.')[0];
const NW = 208,
  NH = 74;

/* Drawing: the same graph shows a chain being made and a running one */
function layout(stages, gap = 70) {
  if (stages.every((s) => s.x || s.y)) return;
  const level = {};
  const depth = (id, seen = new Set()) => {
    if (level[id] != null) return level[id];
    const s = stages.find((x) => x.id === id);
    if (!s || seen.has(id)) return 0;
    seen.add(id);
    return (level[id] = Math.max(-1, ...(s.after || []).map((a) => depth(afterID(a), seen))) + 1);
  };
  const cols = [];
  for (const s of stages) (cols[depth(s.id)] ||= []).push(s);
  // In a column the stages follow the order of those they come after: fewer
  // links cross.
  const row = {};
  cols.forEach((list, d) => {
    const mean = (s) => {
      const before = (s.after || []).map((a) => row[afterID(a)] + (a.endsWith('.no') ? 0.4 : 0)).filter((v) => v >= 0);
      return before.length ? before.reduce((a, b) => a + b, 0) / before.length : Infinity;
    };
    const rank = new Map(list.map((s, i) => [s, d ? mean(s) : i]));
    list.sort((a, b) => (rank.get(a) === rank.get(b) ? 0 : rank.get(a) - rank.get(b)));
    list.forEach((s, i) => {
      row[s.id] = i;
      s.x = 30 + d * (NW + gap);
      s.y = 30 + i * (NH + 34);
    });
  });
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
  const w = Math.max(view.edit ? 600 : 0, ...stages.map((s) => s.x + NW + (view.edit ? 60 : 30))),
    h = Math.max(view.edit ? 260 : 0, ...stages.map((s) => s.y + NH + (view.edit ? 60 : 30)));
  const by = Object.fromEntries(stages.map((s) => [s.id, s]));
  const edges = stages
    .flatMap((s) =>
      (s.after || []).map((a) => {
        const [id, br] = a.split('.');
        if (!by[id]) return '';
        const cls = view.state ? view.state(by[id])?.State || '' : '';
        const p = edgePath(by[id], s, br);
        return `<g class="edge ${cls}"><path d="${p}" marker-end="url(#arrow)"/>${view.edit ? `<path class="hit" d="${p}" data-edge="${esc(s.id)}|${esc(a)}"><title>Меню связи</title></path>` : ''}</g>`;
      }),
    )
    .join('');
  const nodes = stages
    .map((s) => {
      const k = kindOf(s),
        r = view.state?.(s),
        [title, ic] = stageKinds[k];
      const cond = forks(k);
      return `<div class="gnode ${k === 'parts' ? '' : k} ${r?.State || ''} ${view.sel === s.id || view.many?.includes(s.id) ? 'sel' : ''} ${view.bad?.has(s.id) ? 'bad' : ''}" style="left:${s.x}px;top:${s.y}px" data-node="${esc(s.id)}" tabindex="0" role="button" aria-label="${esc(title + ': ' + (s.name || s.id) + (r ? ', ' + stageStates[r.State] : ''))}">
${view.edit ? '<i class="port in" data-in></i>' : ''}<span class="kind">${icon(ic, 16)}</span><span class="gt"><b>${esc(s.name || s.id)}</b><small>${r ? view.note(s, r) : esc(s.when ? 'если ' + s.when : s.if || s.http?.url || s.confirm?.text || title)}</small></span>
${view.edit ? (cond ? '<i class="port out yes" data-out="yes" title="Да">да</i><i class="port out no" data-out="no" title="Нет">нет</i>' : '<i class="port out" data-out="" title="Перетащите к следующему этапу"></i>') : cond && r?.Branch ? `<em class="branch">${r.Branch === 'yes' ? 'да' : 'нет'}</em>` : ''}</div>`;
    })
    .join('');
  const k = view.k || 1;
  return `<div class="graph" style="width:${w * k}px;height:${h * k}px"><div class="gscale" style="width:${w}px;height:${h}px;${k === 1 ? '' : `transform:scale(${k})`}"><svg width="${w}" height="${h}" aria-hidden="true"><defs><marker id="arrow" viewBox="0 0 8 8" refX="6" refY="4" markerWidth="7" markerHeight="7" orient="auto"><path d="M0 0 8 4 0 8z" fill="currentColor"/></marker></defs>${edges}<path id="rubber" class="rubber" d=""/></svg>${nodes}</div></div>`;
}

/* The editor */
let ce = null; // { doc, tpl, sel, plan, errors, past }
const newChain = () => ({ orbita: 1, name: 'Новая цепочка', stages: [] });
function openChainEditor(doc, tpl) {
  const all = readDrafts();
  if (tpl && all.chain && !all.chain.tpl) (all.chainKept = all.chain), writeDrafts(all); // comes back afterwards
  ce = { doc: structuredClone(doc), tpl, sel: '', past: [] };
  delete ce.doc.schedule;
  layout(ce.doc.stages);
  saveChainDraft();
  go('new/chain');
  if (view === 'new') renderNew(true);
}
// leaveTemplate ends the work on a template: back to the chain that was made
// before it, or on with this one as a chain of its own.
function leaveTemplate(back) {
  if (!back) return (ce.tpl = null), saveChainDraft();
  const all = readDrafts();
  all.chainKept ? (all.chain = all.chainKept) : delete all.chain;
  delete all.chainKept;
  writeDrafts(all);
  ce = null;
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
  put(box, loading, true);
  await Promise.all([templates ? 0 : loadTemplates(), loadSecrets()]).catch(() => {});
  if (!location.hash.startsWith('#new/chain')) return;
  if (studio.on) return studioPage(box);
  put(box, `<div class="ceHead"><input id="ceName" value="${esc(ce.doc.name || '')}" aria-label="Название цепочки" maxlength="120"><div class="row"><button type="button" class="ghost" data-ce="undo">${icon('undo', 16)}Отменить</button><button type="button" class="ghost icon" data-ce="redo" title="Вернуть" aria-label="Вернуть">${icon('redo', 16)}</button><button type="button" class="ghost" data-ce="params"><span>Параметры: <span id="cePN">${ce.doc.params?.length || 0}</span></span></button><button type="button" class="ghost" data-ce="tidy">Выровнять</button><button type="button" class="ghost" data-ce="yaml">YAML</button><button type="button" class="ghost" data-ce="new">Очистить</button><button type="button" data-ce="studio">${icon('expand', 16)}На весь экран</button></div></div>
${tplNote(ce.tpl, 'chain')}
<div class="palette" role="toolbar" aria-label="Добавить этап">${Object.entries(stageKinds).map(([k, [t, ic, d]]) => `<button type="button" data-ceadd="${k}" title="${d}">${icon(ic, 16)}${t}</button>`).join('')}</div>
<div class="ceBody"><div class="canvas" id="ceCanvas" tabindex="-1" role="application" aria-label="Схема цепочки. Стрелки перемещают выбранный этап, Delete удаляет, Enter открывает"></div><aside class="inspector" id="ceSide" aria-label="Настройки этапа"></aside></div>
<div class="ceFoot"><p id="ceState" class="ntState" role="status"></p><div class="row"><button type="button" class="primary" data-ce="run">${icon('play', 16)}Запустить</button><button type="button" data-ce="check">Проверить</button><button type="button" data-ce="schedule">${icon('clock', 16)}По расписанию</button><button type="button" data-ce="save">${ce.tpl ? 'Сохранить новую версию' : 'Сохранить шаблон'}</button></div></div><ul class="errList" id="ceErrors"></ul><p class="error" id="ceError" role="alert"></p><form id="ceParams" class="grid" novalidate></form>`, true);
  $('ceName').oninput = (e) => ((ce.doc.name = e.target.value), saveChainDraft());
  bindCanvas($('ceCanvas'));
  paintChain();
  paintSide();
  checkChain();
}
const stageOf = (id) => ce.doc.stages.find((s) => s.id === id);
function mark() {
  ce.past.push(JSON.stringify(ce.doc));
  if (ce.past.length > 100) ce.past.shift();
  ce.future = [];
}
// stepBack undoes the last change, or brings back one that was undone.
function stepBack(forward) {
  const from = forward ? ce.future : ce.past;
  if (!from?.length) return;
  (forward ? ce.past : (ce.future ||= [])).push(JSON.stringify(ce.doc));
  ce.doc = JSON.parse(from.pop());
  ce.editing = '';
  setChosen(chosen());
  if ($('ceName')) $('ceName').value = ce.doc.name || '';
  touchChain(true);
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
  put(c, ce.doc.stages.length ? graphHTML(ce.doc.stages, { edit: true, sel: ce.sel, many: ce.many, bad: ce.bad, k: canvasK, ...studioStates() }) : `<div class="emptyGraph"><p>Двойное нажатие на свободное место добавляет этап. Связь создаётся перетаскиванием линии от правого края одного этапа к другому.</p><div class="row"><button type="button" class="primary" data-ce="add">${icon('plus', 16)}Добавить этап</button><button type="button" data-ce="demo">Показать пример</button></div></div>`, true);
  c.scrollTop = y;
  c.scrollLeft = x;
  chainMoved();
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
  c.scrollTo(0, 0); // the room of an earlier visit is gone
  let last = null, // the latest move while something is dragged
    frame = 0;
  const stopAll = () => {
    c.onpointermove = c.onpointerup = null;
    cancelAnimationFrame(frame);
    last = null;
  };
  // drag calls f for every move and scrolls on when the pointer is held at an
  // edge: what is dragged may go further than the eye sees.
  const drag = (f) => {
    c.onpointermove = (ev) => f((last = ev));
    const step = () => {
      frame = requestAnimationFrame(step);
      if (!last) return;
      const r = c.getBoundingClientRect(),
        by = (v, from, to) => (v < from + 36 ? -10 : v > to - 36 ? 10 : 0),
        dx = by(last.clientX, r.left, r.right),
        dy = by(last.clientY, r.top, r.bottom);
      if (!dx && !dy) return;
      roomy(c);
      c.scrollBy(dx, dy);
      f(last);
    };
    frame = requestAnimationFrame(step);
  };
  c.onpointercancel = stopAll;
  c.ondblclick = (e) => {
    // A pressed pointer belongs to the canvas: ask what lies under it.
    const under = document.elementFromPoint(e.clientX, e.clientY),
      node = under?.closest('#ceCanvas [data-node]');
    if (node) return openStage(node.dataset.node);
    if (!under || !c.contains(under) || under.closest('[data-edge], button')) return;
    stageKindMenu({ x: e.clientX, y: e.clientY }, { place: graphAt(c, e) });
  };
  c.onclick = (e) => {
    const edge = e.target.closest('[data-edge]');
    if (edge) edgeMenu(edge.dataset.edge, { x: e.clientX, y: e.clientY });
  };
  c.onpointerdown = (e) => {
    // The right button opens the menu, the middle one moves the picture.
    if (e.button || (e.ctrlKey && onMac)) return;
    const port = e.target.closest('[data-out]'),
      node = e.target.closest('[data-node]'),
      more = e.shiftKey || e.ctrlKey || e.metaKey;
    if (e.target.closest('[data-edge], button')) return;
    if (!node) {
      if (!c.querySelector('.graph') || e.pointerType === 'touch') return; // a finger scrolls
      e.preventDefault();
      c.focus({ preventScroll: true });
      return e.shiftKey ? marquee(c, e) : panCanvas(c, e, () => pick(''));
    }
    const id = node.dataset.node,
      s = stageOf(id);
    e.preventDefault();
    c.setPointerCapture(e.pointerId);
    if (port) {
      const br = port.dataset.out,
        start = { x: s.x, y: s.y };
      drag((ev) => {
        const [x, y] = graphAt(c, ev);
        c.querySelector('#rubber').setAttribute('d', edgePath(start, { x: x + 6, y: y - NH / 2 }, br));
      });
      c.onpointerup = (ev) => {
        stopAll();
        const hit = document.elementsFromPoint(ev.clientX, ev.clientY),
          over = hit.find((n) => n.closest?.('#ceCanvas [data-node]'))?.closest('[data-node]');
        c.querySelector('#rubber')?.setAttribute('d', '');
        if (over) return linkStages(id, br, over.dataset.node);
        // Let go in an empty place, the link asks what it should lead to.
        if (hit.includes(c) && Math.hypot(ev.clientX - e.clientX, ev.clientY - e.clientY) > 30) {
          const [x, y] = graphAt(c, ev);
          stageKindMenu({ x: ev.clientX, y: ev.clientY }, { from: id, branch: br, place: [x, y - NH / 2] });
        }
      };
      return;
    }
    const [x0, y0] = graphAt(c, e),
      set = chosen().includes(id) ? chosen() : [id],
      was = set.map((x) => [stageOf(x), stageOf(x).x, stageOf(x).y]),
      least = [Math.min(...was.map((w) => w[1])), Math.min(...was.map((w) => w[2]))];
    let moved = false;
    drag((ev) => {
      const [x, y] = graphAt(c, ev);
      if (!moved && Math.hypot(x - x0, y - y0) * canvasK < 4) return;
      if (!moved) {
        mark();
        if (!chosen().includes(id)) (ce.sel = id), (ce.many = []);
      }
      moved = true;
      const dx = Math.max(10 - least[0], Math.round((x - x0) / 10) * 10),
        dy = Math.max(10 - least[1], Math.round((y - y0) / 10) * 10);
      for (const [st, ox, oy] of was) (st.x = ox + dx), (st.y = oy + dy);
      paintChain();
    });
    c.onpointerup = () => {
      stopAll();
      if (moved) return saveChainDraft(), paintSide();
      if (more) return toggleStage(id);
      selectStage(id);
    };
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
      if (e.key === 'Enter' && ce.sel === id) return openStage(id);
      pick(id);
    } else return;
    c.querySelector(`[data-node="${CSS.escape(id)}"]`)?.focus({ preventScroll: true });
  };
}
/* Both pictures of a chain, the editor and a run */
// roomy adds free space around the graph, so that it can be moved even when
// it fits. The graph stays where it is seen.
function roomy(c) {
  if (c.style.getPropertyValue('--room-x')) return;
  const x = Math.max(0, c.clientWidth - 80),
    y = Math.max(0, c.clientHeight - 80);
  const [left, top] = [c.scrollLeft, c.scrollTop];
  if (c.id === 'runCanvas') c.style.height = c.offsetHeight + 'px'; // else it grows with the room
  c.style.setProperty('--room-x', x + 'px');
  c.style.setProperty('--room-y', y + 'px');
  c.scrollTo(left + x, top + y);
  if (c.id === 'runCanvas') run.room = c.getAttribute('style');
}
function noRoom(c) {
  c.removeAttribute('style');
  c.scrollTo(0, 0);
}
// Without it the browser starts scrolling by itself on the middle button.
document.addEventListener('mousedown', (e) => {
  if (e.button === 1 && e.target.closest?.('.canvas')?.querySelector('.graph')) e.preventDefault();
});
document.addEventListener('pointerdown', (e) => {
  const c = e.button === 1 && e.target.closest?.('.canvas');
  if (c && c.querySelector('.graph')) panCanvas(c, e);
});
// panCanvas moves the picture with the pointer; tap is a press without a move.
function panCanvas(c, e, tap) {
  let from = null;
  const move = (ev) => {
    if (ev.pointerId !== e.pointerId) return;
    if (!from) {
      if (Math.hypot(ev.clientX - e.clientX, ev.clientY - e.clientY) < 4) return;
      roomy(c);
      from = [c.scrollLeft, c.scrollTop];
      document.documentElement.classList.add('panning');
    }
    c.scrollTo(from[0] - ev.clientX + e.clientX, from[1] - ev.clientY + e.clientY);
  };
  const end = (ev) => {
    if (ev.pointerId !== e.pointerId) return;
    document.documentElement.classList.remove('panning');
    c.removeEventListener('pointermove', move);
    for (const t of ['pointerup', 'pointercancel', 'lostpointercapture']) c.removeEventListener(t, end);
    if (!from && ev.type === 'pointerup') tap?.();
  };
  c.setPointerCapture(e.pointerId);
  c.addEventListener('pointermove', move);
  for (const t of ['pointerup', 'pointercancel', 'lostpointercapture']) c.addEventListener(t, end);
}
// marquee selects the stages a frame touches.
function marquee(c, e) {
  const frame = document.createElement('div');
  frame.className = 'marquee';
  document.body.append(frame);
  frame.popover = 'manual';
  frame.showPopover();
  const old = chosen();
  c.setPointerCapture(e.pointerId);
  c.onpointermove = (ev) => {
    const x = Math.min(e.clientX, ev.clientX),
      y = Math.min(e.clientY, ev.clientY),
      w = Math.abs(e.clientX - ev.clientX),
      h = Math.abs(e.clientY - ev.clientY);
    Object.assign(frame.style, { left: x + 'px', top: y + 'px', width: w + 'px', height: h + 'px' });
    const inside = [...c.querySelectorAll('.gnode')].filter((n) => {
      const r = n.getBoundingClientRect();
      return r.left < x + w && r.right > x && r.top < y + h && r.bottom > y;
    });
    setChosen([...new Set([...old, ...inside.map((n) => n.dataset.node)])]);
    paintChain();
  };
  c.onpointerup = c.onpointercancel = () => {
    c.onpointermove = c.onpointerup = c.onpointercancel = null;
    frame.remove();
    paintSide();
  };
}
/* Scale of the editor */
let canvasK = 1;
// graphAt is the place of the pointer on the graph, whatever its scale.
function graphAt(c, e) {
  const g = c.querySelector('.graph');
  if (!g) return [30, 30];
  const r = g.getBoundingClientRect();
  return [(e.clientX - r.left - g.clientLeft) / canvasK, (e.clientY - r.top - g.clientTop) / canvasK];
}
function zoomChain(k, x, y) {
  const c = $('ceCanvas');
  if (!c?.querySelector('.graph')) return;
  k = Math.min(2, Math.max(0.2, k));
  roomy(c);
  const g = c.querySelector('.graph'),
    px = x ?? c.clientWidth / 2,
    py = y ?? c.clientHeight / 2,
    at = [(c.scrollLeft + px - g.clientLeft) / canvasK, (c.scrollTop + py - g.clientTop) / canvasK];
  canvasK = k;
  paintChain();
  c.scrollTo(at[0] * k + g.clientLeft - px, at[1] * k + g.clientTop - py);
  chainMoved();
}
// fitChain shows the whole graph in the middle, never larger than it is.
function fitChain() {
  const c = $('ceCanvas'),
    list = ce.doc.stages;
  if (!c || !list.length) return;
  const x0 = Math.min(...list.map((s) => s.x)),
    y0 = Math.min(...list.map((s) => s.y)),
    w = Math.max(...list.map((s) => s.x)) + NW + 20 - x0,
    h = Math.max(...list.map((s) => s.y)) + NH - y0;
  canvasK = Math.min(1, Math.max(0.2, Math.min((c.clientWidth - 60) / w, (c.clientHeight - (studio.on ? 130 : 60)) / h)));
  paintChain();
  roomy(c);
  const g = c.querySelector('.graph');
  c.scrollTo(g.clientLeft + (x0 + w / 2) * canvasK - c.clientWidth / 2, g.clientTop + (y0 + h / 2) * canvasK - (c.clientHeight - (studio.on ? 60 : 0)) / 2);
  chainMoved();
}
// revealStage moves the picture just enough to show a stage.
function revealStage(id, room = 24) {
  const c = $('ceCanvas'),
    s = stageOf(id),
    g = c?.querySelector('.graph');
  if (!g || !s || !c.clientWidth) return;
  const by = (from, size, at, view, after) => (from < at + 24 ? from - 24 - at : from + size > at + view - after ? from + size + after - at - view : 0);
  const dx = by(g.clientLeft + s.x * canvasK, (NW + 20) * canvasK, c.scrollLeft, c.clientWidth, room),
    dy = by(g.clientTop + s.y * canvasK, NH * canvasK, c.scrollTop, c.clientHeight, studio.on ? 80 : 24);
  if (!dx && !dy) return;
  roomy(c);
  c.scrollBy(dx, dy);
}
document.addEventListener(
  'wheel',
  (e) => {
    const c = e.target.closest?.('#ceCanvas');
    // As on the scheme of the network: with Ctrl, or on the whole screen.
    if (!c || !(e.ctrlKey || e.metaKey || (studio.on && !e.shiftKey))) return;
    e.preventDefault();
    const r = c.getBoundingClientRect();
    zoomChain(canvasK * Math.exp(-Math.max(-60, Math.min(60, e.deltaY)) / 240), e.clientX - r.left - c.clientLeft, e.clientY - r.top - c.clientTop);
  },
  { passive: false },
);
/* What is selected: one stage in ce.sel, or several in ce.many */
const onMac = /Mac/.test(navigator.platform);
const chosen = () => (ce.many?.length ? ce.many : ce.sel ? [ce.sel] : []);
function setChosen(ids) {
  ids = ids.filter(stageOf);
  ce.many = ids.length > 1 ? ids : [];
  ce.sel = ids.length === 1 ? ids[0] : '';
}
function pick(id) {
  ce.editing = '';
  setChosen(id ? [id] : []);
  paintChain();
  paintSide();
}
function toggleStage(id) {
  const had = chosen();
  setChosen(had.includes(id) ? had.filter((x) => x !== id) : [...had, id]);
  paintChain();
  paintSide();
}
// openStage goes to what is worked on in a stage: its code, else its settings.
function openStage(id) {
  if (stageOf(id)?.task?.program?.code != null) return openCode(id, 0, true);
  selectStage(id);
  showSide();
  $('ceSide')?.querySelector('[data-s="name"]')?.focus();
}
// goProblem opens a stage at the field a problem is about.
function goProblem(id, field) {
  if (/\.program(\.code)?$/.test(field) && codeOf(id) != null && studio.on) return openCode(id, 0, true);
  selectStage(id);
  showSide();
  const what = { input: 'inKind', if: 'if', template: 'template', when: 'when', notify: 'ntext', files: 'ffrom', http: 'hurl', confirm: 'cask' }[/^stages\[\d+\]\.(?:task\.)?(\w+)/.exec(field)?.[1]];
  const el = what && $('ceSide')?.querySelector(`[data-s="${what}"]`);
  el?.closest('details')?.setAttribute('open', '');
  el?.focus();
}
// stageKindMenu asks for the kind of a new stage. how: { from, branch, place }.
function stageKindMenu(at, how = {}) {
  popMenu(
    Object.entries(stageKinds).map(([kind, [t, i]]) => [kind, t, i]),
    at,
    (kind) => addStage(kind, how),
    { icon: 'plus', title: how.from ? 'Следующий этап' : 'Новый этап', note: how.from ? stageOf(how.from)?.name || how.from : 'Вид этапа' },
  );
}
document.addEventListener('contextmenu', (e) => {
  const c = e.target.closest?.('#ceCanvas, #runCanvas'),
    node = c && e.target.closest('[data-node]'),
    edge = c && e.target.closest('[data-edge]');
  if (!node && !edge) {
    if (c?.id !== 'ceCanvas') return;
    e.preventDefault();
    return placeMenu(c, e);
  }
  e.preventDefault();
  c.onpointercancel?.(e); // a long press has begun to carry the stage
  let at = { x: e.clientX, y: e.clientY };
  if (node) {
    // From the keyboard the menu opens at the stage.
    const r = node.getBoundingClientRect();
    if (at.x < r.left || at.x > r.right || at.y < r.top || at.y > r.bottom) at = { x: r.left + 24, y: r.bottom - 12 };
  }
  if (edge) edgeMenu(edge.dataset.edge, at);
  else if (c.id === 'ceCanvas') stageMenu(node.dataset.node, at);
  else runMenu(node.dataset.node, at);
});
function selectStage(id) {
  pick(id);
  revealStage(id);
  $('ceCanvas').querySelector(`[data-node="${CSS.escape(id)}"]`)?.focus({ preventScroll: true });
}
function stageMenu(id, at) {
  const s = stageOf(id),
    [title, ic] = stageKinds[kindOf(s)];
  if (chosen().length > 1 && chosen().includes(id))
    return popMenu(
      [['dup', 'Дублировать', 'copy'], ['copy', 'Копировать', 'file', 'Ctrl+C'], null, ['delete', 'Удалить', 'trash', 'Del']],
      at,
      (k) => (k === 'delete' ? dropStages(chosen()) : chainAct(k)),
      { icon: 'check', title: `Выбрано: ${chosen().length}`, note: 'Действие применяется ко всем' },
    );
  selectStage(id);
  const linked = s.after?.length || ce.doc.stages.some((o) => o.after?.some((a) => afterID(a) === id));
  popMenu(
    [
      ['next', 'Добавить следующий этап', 'plus'],
      s.task?.program?.code != null && ['code', 'Открыть код', 'local'],
      ['only', 'Выполнить только этот этап', 'play'],
      ['dup', 'Дублировать', 'copy'],
      ['copy', 'Копировать', 'file', 'Ctrl+C'],
      s.task && ['stageYaml', 'Все настройки этапа', 'settings'],
      ...(linked ? [null, ['unlink', 'Удалить связи', 'link']] : []),
      null,
      ['delete', 'Удалить', 'trash', 'Del'],
    ].filter((x) => x !== false && x !== undefined),
    at,
    (k) => {
      if (!stageOf(id)) return; // gone while the menu was open
      setChosen([id]);
      if (k === 'next') return stageKindMenu(at, { from: id });
      if (k === 'unlink') return unlinkStage(id);
      if (k === 'delete') return dropStage(id);
      return chainAct(k);
    },
    { icon: ic, title: s.name || id, note: s.name === title ? id : title },
  );
}
// placeMenu is for an empty place of the editor.
function placeMenu(c, e) {
  const at = { x: e.clientX, y: e.clientY },
    place = graphAt(c, e),
    some = ce.doc.stages.length;
  popMenu(
    [['add', 'Добавить этап', 'plus'], stageClip && ['paste', 'Вставить', 'copy', 'Ctrl+V'], some && null, some && ['all', 'Выделить все', 'check', 'Ctrl+A'], some && ['fit', 'Показать целиком', 'eye'], some && ['tidy', 'Выровнять', 'overview']].filter((x) => x || x === null),
    at,
    (k) => {
      if (k === 'add') return stageKindMenu(at, { place });
      if (k === 'paste') return pasteStages(place);
      if (k === 'all') return pickAll();
      return chainAct(k);
    },
  );
}
function pickAll() {
  setChosen(ce.doc.stages.map((s) => s.id));
  paintChain();
  paintSide();
}
function dropEdge(key) {
  const [to, ref] = key.split('|'),
    s = stageOf(to);
  if (!s?.after?.includes(ref)) return;
  mark();
  s.after = s.after.filter((a) => a !== ref);
  if (!s.after.length) delete s.after;
  touchChain(true);
}
function edgeMenu(key, at) {
  const [to, ref] = key.split('|'),
    named = (id) => stageOf(id)?.name || id;
  popMenu([['insert', 'Вставить этап', 'plus'], null, ['delete', 'Удалить связь', 'trash']], at, (k) => (k === 'insert' ? stageKindMenu(at, { edge: key }) : dropEdge(key)), { icon: 'link', title: `${named(afterID(ref))} → ${named(to)}`, note: 'Связь этапов' });
}
function unlinkStage(id) {
  mark();
  for (const s of ce.doc.stages) {
    if (!s.after) continue;
    s.after = s.id === id ? [] : s.after.filter((a) => afterID(a) !== id);
    if (!s.after.length) delete s.after;
  }
  touchChain(true);
}
// runMenu offers what the card of the stage does.
function runMenu(id, at) {
  run.sel = id;
  paintRun($('jobsExtra'));
  const g = run.detail.Graph.find((x) => x.ID === id),
    card = document.querySelector('.ceBody.alone .inspector');
  if (!g || !card) return;
  const icons = { 'chain-retry': 'repeat', 'chain-skip': 'close' };
  const label = (b) => esc(b.textContent.trim());
  const jobs = [...card.querySelectorAll('[data-open]')].slice(0, 8).map((b) => ['open:' + b.dataset.open, label(b), 'external']);
  const steps = [...card.querySelectorAll('[data-run]')].map((b) => ['run:' + b.dataset.run, label(b), icons[b.dataset.run]]);
  const acts = [...jobs, ...(jobs.length && steps.length ? [null] : []), ...steps];
  if (!acts.length) return;
  const [title, ic] = stageKinds[g.Kind] || stageKinds.task;
  popMenu(acts, at, (k) => document.querySelector(`.ceBody.alone .inspector [data-${k.split(':')[0]}="${CSS.escape(k.slice(k.indexOf(':') + 1))}"]`)?.click(), { icon: ic, title: g.Title || title, note: stageStates[g.State] });
}
function freeID(base) {
  for (let i = 1; ; i++) if (!stageOf(base + i)) return base + i;
}
const dropStage = (id) => dropStages([id]);
function dropStages(ids) {
  if (!ids.length) return;
  mark();
  ce.doc.stages = ce.doc.stages.filter((s) => !ids.includes(s.id));
  for (const s of ce.doc.stages) {
    if (s.after) s.after = s.after.filter((a) => !ids.includes(afterID(a)));
    if (s.after && !s.after.length) delete s.after;
  }
  setChosen(chosen());
  touchChain(true);
}
// putStages adds copies of stages. Links and references between them lead to
// the copies; those to other stages stay when outer allows and they exist.
function putStages(list, dx, dy, outer) {
  mark();
  const names = {};
  for (const s of list) {
    const base = s.id.replace(/\d+$/, '') || 'step';
    let i = 1;
    while (stageOf(base + i) || Object.values(names).includes(base + i)) i++;
    names[s.id] = base + i;
  }
  const text = JSON.stringify(list).replace(/stages\.([A-Za-z][A-Za-z0-9_-]*)/g, (all, id) => (names[id] ? 'stages.' + names[id] : all));
  const made = JSON.parse(text).map((s) => {
    const after = (s.after || []).filter((a) => names[afterID(a)] || (outer && stageOf(afterID(a)))).map((a) => (names[afterID(a)] || afterID(a)) + a.slice(afterID(a).length));
    const c = { ...s, id: names[s.id], name: outer ? (s.name || s.id) + ' (копия)' : s.name, x: Math.max(10, s.x + dx), y: Math.max(10, s.y + dy), after };
    if (!after.length) delete c.after;
    return c;
  });
  while (made.some((s) => ce.doc.stages.some((o) => Math.abs(o.x - s.x) < 20 && Math.abs(o.y - s.y) < 20))) for (const s of made) (s.x += 30), (s.y += 30);
  ce.doc.stages.push(...made);
  setChosen(made.map((s) => s.id));
  touchChain(true);
  revealStage(made[0].id);
}
let stageClip = null; // copied stages, for this chain or another one
function copyStages() {
  const list = chosen().map(stageOf);
  if (!list.length) return;
  stageClip = structuredClone(list);
  toast(list.length > 1 ? `Скопировано этапов: ${list.length}` : 'Этап скопирован');
}
function pasteStages(place) {
  if (!stageClip) return;
  const x = Math.min(...stageClip.map((s) => s.x)),
    y = Math.min(...stageClip.map((s) => s.y));
  putStages(stageClip, place ? place[0] - x : 30, place ? place[1] - y : 30, false);
}
// What the blocks of split work start with: each runs as it is.
const demoSplit = `import json, os

# Любое число частей: id постоянен, input — произвольные данные.
parts = [{"id": f"{i + 1:03d}", "input": {"from": i * 100, "to": (i + 1) * 100}} for i in range(5)]
with open(os.path.join(os.environ["CLUSTER_OUTPUT"], "manifest.json"), "w") as f:
    json.dump({"version": 1, "parts": parts}, f)
print(len(parts))
`;
const demoPart = `import json, os, sys

part = json.load(sys.stdin)
with open(os.path.join(os.environ["CLUSTER_OUTPUT"], os.environ["CLUSTER_PART_ID"] + ".txt"), "w") as f:
    f.write("\\n".join(str(x) for x in range(part["from"], part["to"])))
print(json.dumps({"count": part["to"] - part["from"]}))
`;
const demoReduce = `import json, os, sys

parts = json.load(sys.stdin)  # в порядке манифеста: id, state, output, files
bad = [p["id"] for p in parts if p["state"] != "done" or not p["files"]]
if bad:  # указанные части выполняются повторно, затем повторяется сборка
    with open(os.environ["CLUSTER_PROGRESS"], "a") as f:
        f.write(json.dumps({"redo": bad}) + "\\n")
    sys.exit("Непригодные части: " + ", ".join(bad))
with open(os.path.join(os.environ["CLUSTER_OUTPUT"], "итог.txt"), "w") as out:
    for p in parts:
        out.write(open(p["files"][0]["name"]).read() + "\\n")
print(sum(p["output"]["count"] for p in parts))
`;
function addStage(kind, how = {}) {
  mark();
  const sel = stageOf(how.edge ? afterID(how.edge.split('|')[1]) : how.from || (how.place ? '' : ce.sel)),
    id = freeID({ task: 'step', split: 'split', parts: 'parts', reduce: 'join', template: 'tpl', files: 'files', merge: 'merge', condition: 'check', notify: 'notify', http: 'http', confirm: 'confirm' }[kind]);
  const s = {
    id,
    name: stageKinds[kind][0],
    ...{
      task: { task: { program: { language: 'py', code: starters.py }, resources: { cpu: 1, memory_mib: 512, timeout: 600 } } },
      split: { type: 'split', task: { program: { language: 'py', code: demoSplit }, resources: { cpu: 1, memory_mib: 512, timeout: 600 } } },
      parts: { type: 'parts', task: { program: { language: 'py', code: demoPart }, input: { manifest: sel ? `\${{ stages.${sel.id}.job }}` : '' }, distribute: { merge: 'parts' }, resources: { cpu: 1, memory_mib: 512, timeout: 600 }, control: { retries: 2 } } },
      reduce: { type: 'reduce', redo: 2, task: { program: { language: 'py', code: demoReduce }, input: { from: sel ? `\${{ stages.${sel.id}.job }}` : '' }, ...(sel ? { environment: { files: [`\${{ stages.${sel.id}.files }}`] } } : {}), resources: { cpu: 1, memory_mib: 512, timeout: 600 } } },
      template: { template: '', params: {} },
      files: { files: { do: 'copy', from: [sel ? `\${{ stages.${sel.id}.files }}` : ''], to: 'Готово' } },
      merge: { merge: { how: 'lines' } },
      condition: { if: sel ? `stages.${sel.id}.state == "done"` : 'params.x > 0' },
      notify: { notify: { text: 'Цепочка завершена' } },
      http: { http: { url: 'https://' } },
      confirm: { confirm: { text: 'Продолжить выполнение?' } },
    }[kind],
  };
  if (sel) Object.assign(s, { after: [forks(kindOf(sel)) ? sel.id + '.' + (how.branch || 'yes') : sel.id], x: sel.x + NW + 70, y: sel.y });
  else Object.assign(s, { x: 30, y: 30 });
  if (how.place) {
    // Left of the first stage or above it there is no place: all move over.
    const [x, y] = how.place.map((v) => Math.round(v / 10) * 10),
      dx = Math.max(0, 10 - x),
      dy = Math.max(0, 10 - y);
    for (const o of ce.doc.stages) (o.x += dx), (o.y += dy);
    Object.assign(s, { x: x + dx, y: y + dy });
  }
  while (ce.doc.stages.some((o) => Math.abs(o.x - s.x) < NW && Math.abs(o.y - s.y) < NH + 10)) s.y += NH + 34;
  ce.doc.stages.push(s);
  if (how.edge) {
    const [to, ref] = how.edge.split('|'),
      next = stageOf(to);
    s.after = [ref];
    if (next?.after) next.after = next.after.map((a) => (a === ref ? (forks(kind) ? id + '.yes' : id) : a));
    // Those that follow move over to make room.
    if (next && next.x < s.x + NW + 40) for (const o of ce.doc.stages) if (o !== s && o.x >= next.x) o.x += NW + 70;
  }
  setChosen([id]);
  if (!s.task) showSide(); // its settings are all there is to it
  touchChain(true);
  revealStage(id, 200); // the next one goes to the right of it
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
  studioSync();
  if (chosen().length > 1) {
    put(box, `<h2>Выбрано этапов: ${chosen().length}</h2><div class="row"><button type="button" data-ce="dup">${icon('copy', 16)}Дублировать</button><button type="button" class="danger" data-ce="del">${icon('trash', 16)}Удалить</button></div><p class="hint">Выбранные этапы перемещаются вместе.</p>`, true);
    box.oninput = box.onchange = null;
    return;
  }
  if (!s) {
    put(box, `<h2>Цепочка</h2><form class="grid"><label>Описание<textarea rows="2" data-c="description">${esc(ce.doc.description || '')}</textarea></label><label>Адрес уведомления о завершении<input data-c="notify" type="url" value="${esc(ce.doc.notify || '')}" placeholder="https://…"></label></form><p class="hint">Двойное нажатие на свободное место добавляет этап. Связь создаётся перетаскиванием от правого края этапа; если отпустить её на свободном месте, создаётся следующий этап. Правая кнопка мыши открывает меню, Shift позволяет выбрать несколько этапов.</p><details class="more"><summary>Передача данных между этапами</summary><p class="hint">Вывод этапа — <code>\${{ stages.ИМЯ.output }}</code>, файлы — <code>\${{ stages.ИМЯ.files }}</code>, поле из JSON — <code>\${{ stages.ИМЯ.json.поле }}</code>. Вывод большого объёма передаётся ссылкой: вход <code>from: \${{ stages.ИМЯ.job }}</code>.</p><p class="hint">В условиях работают <code>== != &lt; &gt; &amp;&amp; || !</code>, <code>contains()</code>, <code>starts()</code>, <code>ends()</code>, <code>length()</code>, <code>success()</code>, <code>failure()</code>, <code>always()</code>.</p></details>`, true);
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
  const inKind = inp.values != null ? 'values' : inp.files != null ? (inp.per_file ? 'each' : 'files') : inp.manifest != null ? 'manifest' : inp.from != null ? 'from' : inp.text != null ? 'text' : inp.range || inp.matrix ? 'other' : 'none';
  const src = p.code != null ? 'code' : p.image != null ? 'image' : p.profile != null ? 'local' : 'other';
  const many = ['values', 'files', 'each', 'manifest'].includes(inKind);
  const taskForm = () => `<div class="pills" role="radiogroup" aria-label="Источник">${[['code', 'Код'], ['image', 'Контейнер'], ['local', 'Программа']].map(([v, n]) => `<label><input type="radio" name="sgSrc" value="${v}" ${src === v ? 'checked' : ''}>${n}</label>`).join('')}</div>
${src === 'code' ? `<label>Язык<select data-s="lang">${Object.entries(codeLangs).map(([v, [n]]) => opt(v, n, p.language || 'py')).join('')}</select></label><label class="codeField">Код<textarea class="code" rows="8" data-s="code" spellcheck="false" wrap="off">${esc(p.code)}</textarea></label><button type="button" class="ghost fit" data-ce="code">${icon('local', 16)}Открыть в редакторе кода</button>${packagesOf[p.language || 'py'] ? `<label>Библиотеки<input data-s="packages" value="${esc([].concat(t.environment?.packages || []).join(' '))}" placeholder="${packagesOf[p.language || 'py']}" spellcheck="false" autocapitalize="off"></label>` : ''}` : src === 'image' ? `<label>Образ<input data-s="image" value="${esc(p.image)}"></label><label>Команда<input data-s="args" value="${esc((p.args || []).map(quoteArg).join(' '))}"></label>` : src === 'local' ? `<label>Программа<input data-s="profile" value="${esc(p.profile)}" list="sgProfiles"></label><datalist id="sgProfiles">${[...new Set(data.Nodes.flatMap((n) => n.Profiles || []))].map((x) => `<option value="${esc(x)}">`).join('')}</datalist>` : '<p class="hint">Проект из GitHub или загруженный файл. Изменяется в полных настройках.</p>'}
<label>Вход<select data-s="inKind">${[['none', 'Не требуется'], ['text', 'Текст'], ['from', 'Результат этапа целиком'], ['manifest', 'Части из манифеста'], ['values', 'Список: запуск на каждый элемент'], ['each', 'Файлы: запуск на каждый файл'], ['files', 'Большой файл по частям'], ...(inKind === 'other' ? [['other', 'Перебор параметров']] : [])].map(([v, n]) => opt(v, n, inKind)).join('')}</select></label>
${inKind === 'text' ? `<label>Текст<textarea rows="2" data-s="text" id="sgText">${esc(inp.text)}</textarea></label>${insert('sgText')}` : inKind === 'from' || inKind === 'manifest' ? `<label>${inKind === 'from' ? 'Этап' : 'Этап разделения'}<select data-s="${inKind}">${refs.filter(([v]) => v.endsWith('.job }}')).map(([v, n]) => opt(v, n.split(':')[0], inp[inKind])).join('') || '<option value="">Требуется связь с предыдущим этапом</option>'}</select></label>` : inKind === 'values' ? `<label>Значения<textarea rows="2" data-s="values" id="sgValues" placeholder="По одному в строке или данные этапа">${esc(Array.isArray(inp.values) ? inp.values.join('\n') : inp.values)}</textarea></label>${insert('sgValues')}` : inKind === 'each' || inKind === 'files' ? `<label>Файлы или папка<input data-s="files" id="sgFiles" value="${esc([].concat(inp.files).join(', '))}" list="sgFolders"></label>${insert('sgFiles')}<datalist id="sgFolders" data-folders="folder:">${folderOptions('folder:')}</datalist>` : ''}
${many ? `<label>Сборка результата<select data-s="merge">${Object.entries({ lines: 'Общий текст', json: 'Список JSON', sum: 'Сумма чисел', table: 'Таблица CSV', parts: 'Результаты и файлы частей' }).map(([v, n]) => opt(v, n, t.distribute?.merge || 'json')).join('')}</select></label>` : ''}
<label>Файлы рядом с программой<input data-s="attach" id="sgAttach" value="${esc([].concat(t.environment?.files || []).join(', '))}" placeholder="Папки, файлы или данные этапа"></label>${insert('sgAttach')}
${src === 'other' ? '' : waysForm(s, p, src)}<div class="cols"><label>CPU<input type="number" min="1" data-s="cpu" value="${esc(t.resources?.cpu ?? 1)}"></label><label>Память, МиБ<input type="number" min="128" step="128" data-s="mem" value="${esc(t.resources?.memory_mib ?? 512)}"></label></div>
<button type="button" class="ghost fit" data-ce="stageYaml">${icon('settings', 16)}Все настройки этапа</button>`;
  const body = {
    task: taskForm,
    split: () => taskForm() + '<p class="hint">Программа записывает список частей в файл <code>manifest.json</code> папки <code>CLUSTER_OUTPUT</code>. Для каждой части допускается указать вход, файлы, ресурсы и вес.</p>',
    parts: taskForm,
    reduce: () => taskForm() + `<label>Повторов непригодных частей<input type="number" min="0" data-s="redo" value="${esc(s.redo ?? 0)}"></label><p class="hint">Этап указывает непригодные части строкой <code>{"redo": ["003"]}</code> в <code>CLUSTER_PROGRESS</code> и завершается с ошибкой; повторно выполняются только указанные части.</p>`,
    template: () => {
      const x = (templates || []).find((y) => y.ID === s.template);
      return `<label>Шаблон<select data-s="template"><option value="">Выберите</option>${[['task', 'Задачи'], ['chain', 'Цепочки']].map(([kind, title]) => [title, (templates || []).filter((y) => (kind === 'task') === (y.Kind === 'task') && has(y, 'run') && y.ID !== ce.tpl?.ID)]).filter(([, list]) => list.length).map(([title, list]) => `<optgroup label="${title}">${list.map((y) => opt(y.ID, y.Name, s.template)).join('')}</optgroup>`).join('')}</select></label>${x && x.Kind !== 'task' ? '<p class="hint">Результат этапа — вывод и файлы последних этапов вложенной цепочки.</p>' : ''}${x ? `<label>Версия<select data-s="version">${opt('', 'Последняя', s.version || '')}${Array.from({ length: x.Versions }, (_, i) => opt(x.Version - i > 0 ? x.Version - i : 1, `Версия ${x.Version - i}`, s.version || '')).join('')}</select></label><div id="sgParams" class="grid">${paramForm(x.Params, s.params || {}, refs.map(([v, n]) => [v.slice(4, -3), n]))}</div>` : ''}`;
    },
    files: () => `<label>Действие<select data-s="fdo">${Object.entries({ copy: 'Копировать', move: 'Переместить', delete: 'Удалить в корзину', write: 'Записать текст в файл', list: 'Составить список' }).map(([v, n]) => opt(v, n, s.files.do)).join('')}</select></label>${s.files.do === 'write' ? `<label>Текст<textarea rows="3" data-s="ftext" id="sgFText">${esc(s.files.text || '')}</textarea></label>${insert('sgFText')}` : `<label>Файлы или папка<input data-s="ffrom" id="sgFFrom" value="${esc([].concat(s.files.from || []).join(', '))}"></label>${insert('sgFFrom')}`}${['copy', 'move', 'write'].includes(s.files.do) ? `<label>${s.files.do === 'write' ? 'Имя файла' : 'Папка назначения'}<input data-s="fto" id="sgFTo" value="${esc(s.files.to || '')}" placeholder="${s.files.do === 'write' ? 'Отчёты/итог.txt' : 'Папка'}"></label>${insert('sgFTo')}` : ''}${['copy', 'move'].includes(s.files.do) ? `<label class="check"><input type="checkbox" data-s="ftree" ${s.files.tree ? 'checked' : ''}>Сохранять подпапки</label>` : ''}`,
    merge: () => `<label>Как объединить<select data-s="mhow">${Object.entries({ lines: 'Соединить текст', json: 'Собрать список JSON', sum: 'Сложить числа' }).map(([v, n]) => opt(v, n, s.merge.how || 'lines')).join('')}</select></label><label>Сохранить в файл<input data-s="mto" value="${esc(s.merge.to || '')}" placeholder="Не сохранять"></label><p class="hint">Объединяются результаты предшествующих этапов. Файлы передаются в полном составе.</p>`,
    condition: () => `<label>Условие<textarea rows="2" data-s="if" id="sgIf" spellcheck="false">${esc(s.if)}</textarea></label>${refs.length ? `<select class="eventPick" data-insertraw="sgIf" aria-label="Подставить значение"><option value="">Подставить…</option>${refs.map(([v, n]) => opt(v.slice(4, -3), n)).join('')}</select>` : ''}<p class="hint">Например: <code>stages.step1.json.count &gt; 10</code>. Последующие этапы соедините с выходами «да» и «нет».</p>`,
    notify: () => `<label>Текст<textarea rows="3" data-s="ntext" id="sgNText">${esc(s.notify.text || '')}</textarea></label>${insert('sgNText')}<label>Адрес<input type="url" data-s="nto" value="${esc(s.notify.to || '')}" placeholder="По умолчанию для цепочки или кластера"></label><p class="hint">Поддерживаются Slack, Mattermost, Discord, собственный вебхук и Telegram: <code>https://api.telegram.org/botТОКЕН/sendMessage?chat_id=ID</code>.</p>`,
    http: () => {
      const h = s.http,
        lines = (o, sep) => Object.entries(o || {}).map(([a, b]) => a + sep + b).join('\n');
      return `<label>Адрес<input type="url" data-s="hurl" id="sgHUrl" value="${esc(h.url || '')}" placeholder="https://example.org/api" spellcheck="false"></label>${insert('sgHUrl')}<div class="cols"><label>Метод<select data-s="hmethod">${['GET', 'POST', 'PUT', 'PATCH', 'DELETE', 'HEAD'].map((m) => opt(m, m, h.method || (h.body ? 'POST' : 'GET'))).join('')}</select></label><label>Ожидание, с<input type="number" min="1" max="600" data-s="htimeout" value="${esc(h.timeout ?? '')}" placeholder="30"></label></div>
<label>Тело запроса<textarea rows="3" class="code" data-s="hbody" id="sgHBody" spellcheck="false" placeholder="Например: {&quot;id&quot;: 1}">${esc(h.body || '')}</textarea></label>${insert('sgHBody')}
<label>Заголовки<textarea rows="2" class="code" data-s="hheaders" spellcheck="false" placeholder="Authorization: Bearer {TOKEN}">${esc(lines(h.headers, ': '))}</textarea></label>
<label>Секреты<textarea rows="1" class="code" data-s="hsecrets" spellcheck="false" placeholder="TOKEN=имя секрета">${esc(lines(h.secrets, '='))}</textarea></label><p class="hint">Секрет подставляется в заголовки и тело вместо <code>{TOKEN}</code>.${secretList?.length ? ` Доступны: ${secretList.slice(0, 8).map((x) => `<code>${esc(x.Name)}</code>`).join(', ')}.` : ''}</p>
<div class="cols"><label>Файл для ответа<input data-s="hto" value="${esc(h.to || '')}" placeholder="Не сохранять"></label><label>Повторов<input type="number" min="0" max="10" data-s="hretries" value="${esc(h.retries ?? '')}" placeholder="0"></label></div>
<label class="check"><input type="checkbox" data-s="hany" ${h.any_status ? 'checked' : ''}>Любой код ответа считать успешным</label><p class="hint">Запрос отправляет Main. Код ответа доступен как <code>stages.${esc(s.id)}.status</code>.</p>`;
    },
    confirm: () => `<label>Вопрос<textarea rows="3" data-s="cask" id="sgCAsk">${esc(s.confirm.text || '')}</textarea></label>${insert('sgCAsk')}<div class="cols"><label>Ожидать, мин<input type="number" min="1" data-s="ctime" value="${esc(s.confirm.timeout ? s.confirm.timeout / 60 : '')}" placeholder="Бессрочно"></label><label>По истечении<select data-s="celse" ${s.confirm.timeout ? '' : 'disabled'}>${opt('', 'Отклонить', s.confirm.otherwise === 'yes' ? 'yes' : '')}${opt('yes', 'Подтвердить', s.confirm.otherwise || '')}</select></label></div><label>Адрес уведомления<input type="url" data-s="cto" value="${esc(s.confirm.notify || '')}" placeholder="По умолчанию для цепочки или кластера"></label><p class="hint">Решение принимается в студии или на странице запуска. Этапы, соединённые с выходом «нет», выполняются после отклонения.</p>`,
  }[k]();
  const others = ce.doc.stages.filter((o) => o.id !== s.id);
  put(box, `<div class="head"><h2>${stageKinds[k][0]}</h2><span class="row"><button type="button" class="ghost icon" data-ce="only" title="Выполнить только этот этап" aria-label="Выполнить только этот этап">${icon('play', 16)}</button><button type="button" class="ghost icon" data-ce="dup" title="Дублировать" aria-label="Дублировать">${icon('copy', 16)}</button><button type="button" class="ghost icon" data-ce="del" title="Удалить" aria-label="Удалить этап">${icon('trash', 16)}</button><button type="button" class="ghost icon" data-ce="close" title="Закрыть" aria-label="Закрыть настройки">${icon('close', 16)}</button></span></div>
<form class="grid" novalidate><div class="cols"><label>Название<input data-s="name" value="${esc(s.name || '')}" maxlength="80"></label><label>Имя для ссылок<input data-s="id" value="${esc(s.id)}" maxlength="40" spellcheck="false"></label></div>${body}
<details class="more" ${s.when || s.on_error || others.length > 6 ? 'open' : ''}><summary>Связи и ошибки</summary><div class="grid"><fieldset class="plain"><legend>Предшествующие этапы</legend>${others.flatMap((o) => (forks(kindOf(o)) ? [[o.id + '.yes', (o.name || o.id) + ': да'], [o.id + '.no', (o.name || o.id) + ': нет']] : [[o.id, o.name || o.id]])).map(([v, n]) => `<label class="check"><input type="checkbox" data-after="${esc(v)}" ${(s.after || []).includes(v) ? 'checked' : ''}>${esc(n)}</label>`).join('') || '<p class="hint">Другие этапы отсутствуют.</p>'}</fieldset>
<label>Запускать, если<input data-s="when" value="${esc(s.when || '')}" placeholder="предыдущие этапы успешны" spellcheck="false"></label><label>При ошибке этапа<select data-s="on_error">${opt('', 'Остановить зависящие этапы', s.on_error || '')}${opt('continue', 'Продолжать цепочку', s.on_error || '')}</select></label><label>Доля в общем ходе<input type="number" min="0" max="1000" step="any" data-s="weight" value="${esc(s.weight ?? '')}" placeholder="1"></label></div></details></form>`, true);
  box.onchange = box.oninput = (e) => stageInput(s, e);
}
/* Further files of a program, actions for systems, WebAssembly */
// A document of a stage is named "stage" for its code, or "stage|system|file"
// for another file, or for the action of a system.
const docKey = (id, os = '', file = '') => (os || file ? [id, os, file].join('|') : id);
function docOf(key) {
  const [id, os = '', file = ''] = String(key || '').split('|'),
    s = stageOf(id),
    p = s?.task?.program,
    at = os ? p?.systems?.find((x) => x.os === os) : p;
  if (!at || (file ? at.files?.[file] == null : at.code == null)) return null;
  const lang = file ? Object.keys(codeLangs).find((k) => file.endsWith('.' + k)) || '' : at.language || 'py';
  return { id, os, file, at, lang, name: file || codeLangs[lang]?.[1] || 'main.py', text: file ? at.files[file] : at.code, set: (v) => (file ? (at.files[file] = v) : (at.code = v)) };
}
const docsOf = (s) => {
  const p = s.task?.program;
  if (!p) return [];
  const own = (at, os) => (at.code == null ? [] : [docKey(s.id, os), ...Object.keys(at.files || {}).sort().map((f) => docKey(s.id, os, f))]);
  return [...own(p, ''), ...(p.systems || []).flatMap((x) => own(x, x.os))];
};
const wayText = (x) => (x.code != null ? codeLangs[x.language || 'py']?.[0] : x.image != null ? 'Контейнер ' + x.image : x.profile != null ? 'Программа ' + x.profile : x.command || '');
function waysForm(s, p, src) {
  const files = Object.keys(p.files || {}).sort(),
    ways = p.systems || [],
    lang = p.language || 'py',
    wasm = src === 'code' && inWasm.includes(lang);
  const line = (what, key, name, note, ic) => `<li>${icon(ic, 15)}<button type="button" class="link" data-ceway="${what}" data-key="${esc(key)}"><span>${esc(name)}</span>${note ? `<small>${esc(note)}</small>` : ''}</button><button type="button" class="ghost icon" data-ceway="drop-${what}" data-key="${esc(key)}" title="Удалить" aria-label="Удалить: ${esc(name)}">${icon('close', 14)}</button></li>`;
  return `${src === 'code' ? `<fieldset class="plain ways"><legend>Исходные файлы</legend>${files.length ? `<ul>${files.map((f) => line('file', f, f, '', 'file')).join('')}</ul>` : ''}<button type="button" class="ghost fit" data-ceway="new-file">${icon('plus', 15)}Добавить файл</button></fieldset>` : ''}
<fieldset class="plain ways"><legend>Действия по системам</legend>${ways.length ? `<ul>${ways.map((x) => line('system', x.os, systems[x.os]?.[0] || x.os, wayText(x), systems[x.os]?.[1] || 'devices')).join('')}</ul><p class="hint">На остальных устройствах выполняется основное действие.</p>` : ''}${ways.length < Object.keys(systems).length ? `<button type="button" class="ghost fit" data-ceway="new-system">${icon('plus', 15)}Добавить систему</button>` : ''}</fieldset>
${wasm || p.convert ? `<label class="check"><input type="checkbox" data-s="convert" ${p.convert ? 'checked' : ''}>Преобразовать для WebAssembly</label><p class="hint">Этап выполняется и на устройствах, где запуск программ запрещён. Сеть, библиотеки и запуск других программ в этом режиме недоступны.</p>` : ''}`;
}
// fileDialog asks for the name of one more file; os is the system it is for.
function fileDialog(id, os = '', old = '') {
  formModal(old ? 'Переименовать файл' : 'Новый файл', `<form class="grid"><label>Имя файла<input id="cfName" value="${esc(old)}" placeholder="lib/util.py" autocomplete="off" spellcheck="false" autocapitalize="off" required maxlength="200"></label><p class="hint">Имя указывается относительно программы. Подпапки создаются автоматически.</p><div class="actions"><button class="primary">${old ? 'Переименовать' : 'Создать'}</button></div></form>`, () => {
    const name = $('cfName').value.trim().replace(/\\/g, '/'),
      p = stageOf(id).task.program,
      at = os ? p.systems.find((x) => x.os === os) : p;
    if (!name || /^[./]|[<>:"|?*]|\/\/|(^|\/)\.\.?(\/|$)|\/$/.test(name) || name.startsWith('_on/')) throw Error('Имя файла указывается относительно программы, например lib/util.py');
    const taken = [codeLangs[at.language || 'py'][1], ...Object.keys(at.files || {})].filter((x) => x !== old).map((x) => x.toLowerCase());
    if (taken.includes(name.toLowerCase())) throw Error('Такой файл уже есть');
    mark();
    const text = old ? at.files[old] : '';
    if (old) delete at.files[old];
    (at.files ||= {})[name] = text;
    closeLayer($('modal'));
    touchChain(true);
    if (old && studio.open) studio.open = studio.open.map((k) => (k === docKey(id, os, old) ? docKey(id, os, name) : k));
    openCode(docKey(id, os, name), 0, true);
  });
}
async function dropFile(id, os, file) {
  const p = stageOf(id).task.program,
    at = os ? p.systems.find((x) => x.os === os) : p;
  mark();
  delete at.files[file];
  if (!Object.keys(at.files).length) delete at.files;
  touchChain(true);
}
// systemDialog sets what devices with one system do.
function systemDialog(id, os) {
  const p = stageOf(id).task.program,
    x = p.systems?.find((y) => y.os === os) || { os, language: os === 'windows' ? 'ps1' : 'sh' },
    way = x.image != null ? 'image' : x.profile != null ? 'local' : x.code == null && x.command != null ? 'command' : 'code';
  const kinds = [['code', 'Код'], ...(p.code != null ? [['command', 'Команда']] : []), ['image', 'Контейнер'], ['local', 'Программа']];
  formModal(`Действие для ${systems[os][0]}`, `<form class="grid" id="swForm"><div class="pills" role="radiogroup" aria-label="Действие">${kinds.map(([v, n]) => `<label><input type="radio" name="swKind" value="${v}" ${v === way ? 'checked' : ''}>${n}</label>`).join('')}</div>
<label data-way="code">Язык<select id="swLang">${Object.entries(codeLangs).map(([v, [n]]) => opt(v, n, x.language || 'py')).join('')}</select></label><p class="hint" data-way="code">Код изменяется в редакторе студии.</p>
<label data-way="command">Команда запуска<input id="swCommand" value="${esc(x.code == null ? x.command || '' : '')}" placeholder="python main.py --fast" spellcheck="false"></label><p class="hint" data-way="command">Выполняется код этапа с другой командой.</p>
<label data-way="image">Образ<input id="swImage" value="${esc(x.image || '')}" placeholder="python:3.13-slim" spellcheck="false"></label><label data-way="image">Команда<input id="swArgs" value="${esc((x.args || []).map(quoteArg).join(' ') || (x.image != null && x.command) || '')}" placeholder="Как в образе" spellcheck="false"></label>
<label data-way="local">Программа<input id="swProfile" value="${esc(x.profile || '')}" list="sgProfiles" spellcheck="false"></label><div class="actions"><button class="primary">Готово</button></div></form>`, () => {
    const kind = document.querySelector('[name=swKind]:checked').value,
      need = (v, text) => { if (!v) throw Error(text); return v; };
    const lang = $('swLang').value,
      same = x.code != null && !Object.values(starters).includes(x.code);
    const next = { code: () => ({ os, language: lang, code: same ? x.code : starters[lang], ...(x.files ? { files: x.files } : {}) }), command: () => ({ os, command: need($('swCommand').value.trim(), 'Укажите команду запуска') }), image: () => { const args = splitArgs($('swArgs').value); return { os, image: need($('swImage').value.trim(), 'Укажите образ контейнера'), ...(args.length ? { args } : {}) }; }, local: () => ({ os, profile: need($('swProfile').value.trim(), 'Укажите программу устройства') }) }[kind]();
    mark();
    const list = (stageOf(id).task.program.systems ||= []),
      i = list.findIndex((y) => y.os === os);
    i < 0 ? list.push(next) : (list[i] = next);
    closeLayer($('modal'));
    touchChain(true);
    if (kind === 'code') openCode(docKey(id, os), 0, true);
  });
  const show = () => {
    const kind = document.querySelector('[name=swKind]:checked').value;
    for (const n of document.querySelectorAll('#swForm [data-way]')) n.hidden = n.dataset.way !== kind;
  };
  $('swForm').addEventListener('change', show);
  show();
}
async function dropSystem(id, os) {
  const p = stageOf(id).task.program;
  mark();
  p.systems = p.systems.filter((x) => x.os !== os);
  if (!p.systems.length) delete p.systems;
  touchChain(true);
}
const newSystem = (id, at) => popMenu(Object.entries(systems).filter(([os]) => !stageOf(id).task.program.systems?.some((x) => x.os === os)).map(([os, [n, ic]]) => [os, n, ic]), at, (os) => systemDialog(id, os), { icon: 'devices', title: 'Система', note: 'Для неё задаётся отдельное действие' });
document.addEventListener('click', (e) => {
  const b = e.target.closest('[data-ceway]');
  if (!b || !ce?.sel) return;
  const id = ce.sel,
    key = b.dataset.key;
  if (b.dataset.ceway === 'new-file') return fileDialog(id);
  if (b.dataset.ceway === 'new-system') return newSystem(id, b);
  if (b.dataset.ceway === 'file') return openCode(docKey(id, '', key), 0, true);
  if (b.dataset.ceway === 'system') return systemDialog(id, key);
  if (b.dataset.ceway === 'drop-file') return dropFile(id, '', key);
  if (b.dataset.ceway === 'drop-system') return dropSystem(id, key);
});
/* One stage by itself: on the results of the latest run that has them */
function sourceRun(id) {
  const need = new Set(),
    walk = (x) => (stageOf(x)?.after || []).forEach((a) => !need.has(afterID(a)) && (need.add(afterID(a)), walk(afterID(a))));
  walk(id);
  if (!need.size) return '';
  const last = studio.run?.detail && studio.run.detail.State !== 'running' ? [studio.run.detail] : [],
    all = (data.Chains || []).filter((c) => c.Name === ce.doc.name && c.State !== 'running' && !c.Parent).reverse();
  const fits = (c) => [...need].every((x) => c.Stages.find((s) => s.ID === x)?.State === 'done');
  return ([...last, ...all].find(fits) || [...last, ...all][0])?.ID || '';
}
async function runOnly(id) {
  const out = await work('launch', { Spec: ce.doc, Params: readParams($('ceParams')), Only: id, From: sourceRun(id), RequestID: requestID() }, 120000);
  return studio.on && out.Chain ? studioRun(out.Chain) : started(out);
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
    s.task.program = { code: { language: 'py', code: starters.py }, image: { image: 'python:3.13-slim' }, local: { profile: data.Nodes.flatMap((n) => n.Profiles || [])[0] || '' } }[v];
    return touchChain(true);
  }
  if (el.dataset.param || el.closest('[data-param]')) {
    s.params = readParams($('sgParams'));
    return touchChain();
  }
  if (!k) return;
  const redraw = ['inKind', 'template', 'fdo', 'lang', 'ctime'].includes(k);
  if (redraw && e.type !== 'change') return;
  if (e.type === 'change' && !redraw && k !== 'id' && el.tagName !== 'SELECT') return;
  if (ce.editing !== s.id + k || Date.now() - ce.editedAt > 3000) mark();
  ce.editing = s.id + k;
  ce.editedAt = Date.now();
  const t = s.task;
  switch (k) {
    case 'name': case 'when': case 'on_error': setIn(s, k, v); break;
    case 'if': s.if = v; break;
    case 'id':
      if (e.type !== 'change') return;
      if (!/^[A-Za-z][A-Za-z0-9_-]{0,39}$/.test(v) || (v !== s.id && stageOf(v))) return (el.value = s.id), toast('Имя для ссылок должно быть уникальным и содержать только латинские буквы, цифры, - и _');
      renameStage(s.id, v);
      break;
    case 'lang':
      if (packagesOf[t.program.language || 'py'] !== packagesOf[v]) setIn(t, 'environment.packages', '');
      // Code nobody has touched changes with the language.
      if (Object.values(starters).includes(t.program.code)) t.program.code = starters[v];
      t.program.language = v;
      if (!inWasm.includes(v)) delete t.program.convert;
      break;
    case 'code': t.program.code = v; break;
    case 'packages': setIn(t, 'environment.packages', v.split(/[\s]+/).filter(Boolean)); break;
    case 'convert': el.checked ? (t.program.convert = 'wasm') : delete t.program.convert; break;
    case 'hmethod': setIn(s, 'http.method', v === (s.http.body ? 'POST' : 'GET') ? '' : v); break;
    case 'hurl': s.http.url = v; break;
    case 'hbody': {
      const m = s.http.method || (s.http.body ? 'POST' : 'GET');
      setIn(s, 'http.body', v);
      if (v && m === 'GET') delete s.http.method;
      const box = $('ceSide').querySelector('[data-s=hmethod]');
      if (box) box.value = s.http.method || (v ? 'POST' : 'GET');
      break;
    }
    case 'hheaders': case 'hsecrets': {
      const sep = k === 'hheaders' ? ':' : '=';
      const pairs = nonEmpty(v).map((x) => { const i = x.indexOf(sep); return i < 0 ? [x.trim(), ''] : [x.slice(0, i).trim(), x.slice(i + 1).trim()]; }).filter(([a]) => a);
      setIn(s, k === 'hheaders' ? 'http.headers' : 'http.secrets', pairs.length ? Object.fromEntries(pairs) : '');
      break;
    }
    case 'hto': setIn(s, 'http.to', v); break;
    case 'htimeout': setIn(s, 'http.timeout', +v || ''); break;
    case 'hretries': setIn(s, 'http.retries', +v || ''); break;
    case 'hany': el.checked ? (s.http.any_status = true) : delete s.http.any_status; break;
    case 'cask': setIn(s, 'confirm.text', v); break;
    case 'ctime': setIn(s, 'confirm.timeout', Math.round(+v * 60) || ''); if (!s.confirm.timeout) delete s.confirm.otherwise; break;
    case 'celse': setIn(s, 'confirm.otherwise', v); break;
    case 'cto': setIn(s, 'confirm.notify', v); break;
    case 'image': t.program.image = v; break;
    case 'args': try { setIn(t, 'program.args', splitArgs(v)); } catch { return; } break;
    case 'profile': t.program.profile = v; break;
    case 'inKind': {
      const refs = refsFor(s), first = (suffix) => refs.find(([r]) => r.endsWith(suffix + ' }}'))?.[0] || '';
      t.input = { none: undefined, text: { text: first('.output') || 'текст' }, from: { from: first('.job') }, manifest: { manifest: first('.job') }, values: { values: first('.json') || ['1', '2'] }, each: { files: first('.files') || [], per_file: true }, files: { files: first('.files') || [] } }[v];
      if (!t.input) delete t.input;
      ['values', 'files', 'each', 'manifest'].includes(v) ? setIn(t, 'distribute.merge', t.distribute?.merge || (v === 'manifest' ? 'parts' : 'json')) : delete t.distribute;
      break;
    }
    case 'text': t.input = { text: v }; break;
    case 'from': t.input = { from: v }; break;
    case 'manifest': t.input = { manifest: v }; break;
    case 'redo': setIn(s, 'redo', +v || ''); break;
    case 'values': t.input = { values: isPh(v) && !v.trim().includes('\n') ? v.trim() : nonEmpty(v) }; break;
    case 'files': t.input.files = refList(v); break;
    case 'merge': setIn(t, 'distribute.merge', v); break;
    case 'attach': setIn(t, 'environment.files', refList(v)); break;
    case 'cpu': setIn(t, 'resources.cpu', +v || 1); break;
    case 'mem': setIn(t, 'resources.memory_mib', +v || 512); break;
    case 'template': Object.assign(s, { template: v, params: {} }); delete s.version; if (!s.name || s.name === 'Шаблон') s.name = templates.find((x) => x.ID === v)?.Name; break;
    case 'version': setIn(s, 'version', +v || ''); break;
    case 'fdo': s.files = { do: v, from: s.files.from, to: s.files.to, text: s.files.text, ...(s.files.tree && ['copy', 'move'].includes(v) ? { tree: true } : {}) }; if (v === 'write') delete s.files.from; else { delete s.files.text; s.files.from ||= ['']; } break;
    case 'ffrom': s.files.from = [].concat(refList(v)); break;
    case 'fto': setIn(s, 'files.to', v); break;
    case 'ftree': el.checked ? (s.files.tree = true) : delete s.files.tree; break;
    case 'weight': setIn(s, 'weight', +v || ''); break;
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
    put($('ceErrors'), '', true);
    return;
  }
  const sig = JSON.stringify(doc.params || []);
  if ($('ceParams').dataset.sig !== sig) {
    $('ceParams').dataset.sig = sig;
    put($('ceParams'), doc.params?.length ? `<h2>Параметры запуска</h2><div class="grid paramGrid">${paramForm(doc.params, ce.values || {})}</div>` : '', true);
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
  put($('ceErrors'), list
    .map((e) => {
      const s = doc.stages[+/^stages\[(\d+)\]/.exec(e.Field || '')?.[1]];
      return `<li>${s ? `<button type="button" class="link" data-cesel="${esc(s.id)}" data-cefield="${esc(e.Field || '')}">${esc(s.name || s.id)}</button> ` : ''}${esc(e.Text)}</li>`;
    })
    .join(''), true);
  ce.errors = list.length;
  studioSync();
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
      return stepBack();
    case 'redo':
      return stepBack(true);
    case 'code':
      return openCode(ce.sel, 0, true);
    case 'only':
      return runOnly(ce.sel);
    case 'studio':
      return studio.on ? leaveStudio() : enterStudio();
    case 'fit':
      return fitChain();
    case 'zoomin':
      return zoomChain(canvasK * 1.25);
    case 'zoomout':
      return zoomChain(canvasK * 0.8);
    case 'more':
      return studioMore(b);
    case 'add':
      return stageKindMenu(b);
    case 'copy':
      return copyStages();
    case 'paste':
      return pasteStages();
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
      canvasK = 1;
      noRoom($('ceCanvas'));
      touchChain();
      if (studio.on) fitChain();
      return;
    case 'params':
      return paramsEditor(ce.doc.params, (list) => {
        mark();
        list.length ? (ce.doc.params = list) : delete ce.doc.params;
        $('cePN').textContent = list.length;
        touchChain(true);
      });
    case 'dup': {
      const list = chosen().map(stageOf);
      if (list.length) putStages(list, 20, Math.max(...list.map((x) => x.y)) - Math.min(...list.map((x) => x.y)) + NH + 34, true);
      return;
    }
    case 'del':
      return dropStages(chosen());
    case 'close':
      return pick('');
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
      return saveTemplate(Text, ce.tpl, () => (ce.tpl ? leaveTemplate(true) : ((ce = null), saveChainDraft())));
    }
    case 'schedule': {
      const { Text } = await work('format', { Spec: ce.doc });
      return scheduleDialog({ Text, Params: readParams($('ceParams')), Name: ce.doc.name });
    }
    case 'run': {
      ce.launch ||= requestID();
      const out = await work('launch', { Spec: ce.doc, Params: readParams($('ceParams')), RequestID: ce.launch }, 120000);
      ce.launch = '';
      return studio.on && out.Chain ? studioRun(out.Chain) : started(out);
    }
  }
}
document.addEventListener('click', (e) => {
  const b = e.target.closest('[data-ce],[data-ceadd],[data-cesel]');
  if (!b || !ce) return;
  if (b.dataset.ceadd) return addStage(b.dataset.ceadd);
  if (b.dataset.cesel) return b.dataset.cefield != null ? goProblem(b.dataset.cesel, b.dataset.cefield) : selectStage(b.dataset.cesel);
  b.disabled = true;
  chainAct(b.dataset.ce, b)
    .catch((err) => {
      ce.launch = '';
      const left = err.list && $('ceParams') ? showParamErrors($('ceParams'), err.list) : [{ Text: err.message }];
      if (!$('modal').open) studioTrouble(!!err.list && !!ce.doc.params?.length);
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
const chainsShown = 25;
let chainsAt = { page: 0, text: '', state: '' };
function chainsPage(box) {
  const all = (data.Chains || []).filter((c) => !c.Parent).reverse(); // those inside others are opened from them
  const q = chainsAt.text.trim().toLowerCase();
  const list = all.filter((c) => (!chainsAt.state || c.State === chainsAt.state) && (!q || [c.Name, c.ID, c.Error].join(' ').toLowerCase().includes(q)));
  const pages = Math.max(1, Math.ceil(list.length / chainsShown));
  const at = (chainsAt.page = Math.min(chainsAt.page, pages - 1));
  const tally = {};
  for (const c of all) tally[c.State] = (tally[c.State] || 0) + 1;
  const chip = (s, text, n) => `<button type="button" data-chainstate="${s}" data-focus="cs-${s}" aria-pressed="${chainsAt.state === s}"><span>${text}</span><b>${n}</b></button>`;
  put(
    box,
    all.length
      ? `<div class="toolbar"><div class="chips" role="group" aria-label="Состояние">${chip('', 'Все', all.length)}${Object.keys(chainStates).filter((s) => tally[s]).map((s) => chip(s, chainStates[s], tally[s])).join('')}</div><div class="tools"><label class="field search"><span data-icon="search">${icon('search', 16)}</span><input type="search" id="chainsText" value="${esc(chainsAt.text)}" placeholder="Поиск" aria-label="Поиск по цепочкам"></label></div></div>${list.length ? '' : '<p class="quiet">Совпадений не найдено.</p>'}`
        + (list.length ? `<div class="tableWrap"><table class="jobs full chainsT"><thead><tr><th>Цепочка</th><th>Состояние</th><th>Этапы</th><th>Создана</th><th>Время</th></tr></thead><tbody>${list
          .slice(at * chainsShown, (at + 1) * chainsShown)
          .map((c) => `<tr data-chainrow="${c.ID}" tabindex="0"><td><div class="task"><span class="kind">${icon('share', 16)}</span><div><b>${esc(c.Name)}</b><small>${c.Origin?.startsWith('rule:') ? 'по событию' : c.Origin ? 'по расписанию' : c.Only ? 'отдельный этап' : 'вручную'}</small></div></div></td><td><span class="state ${c.State}">${chainStates[c.State]}</span>${c.Paused ? '<span class="sub">приостановлена</span>' : c.Stages.some(asked) ? '<span class="sub warnText">ожидает решения</span>' : ''}</td><td data-label="Этапы:"><span class="stageDots">${c.Stages.map((s) => `<i class="${s.State}" title="${esc(s.Name || s.ID)}: ${stageStates[s.State]}"></i>`).join('')}</span></td><td data-label="Создана:" title="${stamp(c.Created)}">${ago(c.Created)}</td><td data-label="Время:">${chainTime(c)}</td></tr>`)
          .join('')}</tbody></table></div>${pages > 1 ? `<div class="pager"><button type="button" data-chainpage="-1" ${at ? '' : 'disabled'}>Назад</button><span>${at + 1} из ${pages}</span><button type="button" data-chainpage="1" ${at + 1 < pages ? '' : 'disabled'}>Далее</button></div>` : ''}` : '')
      : `<p class="quiet">Цепочки отсутствуют. ${ownCode() ? '<a href="#new/chain">Собрать цепочку</a>' : '<a href="#new/templates">Запустить шаблон</a>'}</p>`,
  );
}
document.addEventListener('input', (e) => {
  if (e.target.id !== 'chainsText') return;
  Object.assign(chainsAt, { text: e.target.value, page: 0 });
  chainsPage($('jobsExtra'));
});
document.addEventListener('click', (e) => {
  const s = e.target.closest('[data-chainstate]'),
    p = e.target.closest('[data-chainpage]');
  if (!s && !p) return;
  if (s) Object.assign(chainsAt, { state: s.dataset.chainstate, page: 0 });
  else chainsAt.page += +p.dataset.chainpage;
  chainsPage($('jobsExtra'));
  if (p) scrollTo(0, 0);
});
let run = null; // { id, sel, detail }
async function chainRunPage(box, id, fresh) {
  const c = (data.Chains || []).find((x) => x.ID === id);
  if (fresh) {
    run = { id, sel: '' };
    box._html = null;
    put(box, loading, true);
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
    if (run === me0) put(box, `<p class="quiet">${esc(err.message)} <a href="#jobs/chains">Все цепочки</a></p>`, true);
  } finally {
    me0.busy = false;
  }
}
function paintRun(box) {
  const d = run?.detail;
  if (!d || workKey !== 'chains/' + run.id) return;
  const stages = d.Graph.map((g) => ({ id: g.ID, name: g.Title, type: g.Kind, after: g.After, when: g.When, if: g.If, x: g.X, y: g.Y }));
  layout(stages, 44);
  const st = (s) => d.Graph.find((g) => g.ID === s.id);
  const live = (g) => (g.Job && !g.Jobs?.length ? data.Jobs.find((j) => j.ID === g.Job) : null);
  const note = (s, r) => {
    const j = live(r),
      pct = j?.Plan ? groupPct(j) : j?.Live?.Progress != null ? Math.floor(100 * j.Live.Progress) : null;
    if (asked(r)) return '<span class="state pending">Ожидает решения</span>';
    if (r.State === 'running') return `<span class="state running">${pct != null ? pct + '%' : 'выполняется'}</span>${j?.State === 'pending' ? ' в очереди' : ''} <span data-since="${r.Started}">${span(now() / 1000 - r.Started)}</span>`;
    return `<span class="state ${{ done: 'done', failed: 'failed', skipped: 'cancelled', cancelled: 'cancelled' }[r.State] || 'pending'}">${stageStates[r.State]}</span>${r.Finished && r.Started ? ' ' + span(r.Finished - r.Started) : ''}`;
  };
  const doneN = d.Stages.filter((s) => !['waiting', 'running'].includes(s.State)).length;
  const sel = d.Graph.find((g) => g.ID === run.sel);
  const active = d.State === 'running';
  const own = role !== 'tenant' || d.Owner === me().ID || may('tasks.manage');
  put(
    box,
    `<div class="ntBack"><a href="#jobs/chains">${icon('undo', 16)}Цепочки</a><b>${esc(d.Name)}</b><span class="state ${d.State}">${chainStates[d.State]}</span>${d.Paused ? '<span class="warnText">приостановлена</span>' : ''}${d.Parent ? `<a href="#jobs/chains/${d.Parent}">Внешняя цепочка</a>` : ''}<span class="muted">${doneN} из ${d.Stages.length}, ${chainTime(d)}</span></div>
${d.Error ? `<p class="fit wait slim">${esc(d.Error)}</p>` : ''}
${own ? `<div class="row">${active ? `<button data-run="${d.Paused ? 'chain-resume' : 'chain-pause'}">${icon(d.Paused ? 'play' : 'pause', 16)}${d.Paused ? 'Продолжить' : 'Приостановить'}</button><button class="danger" data-run="chain-cancel">${icon('stop', 16)}Отменить</button>` : `<button data-run="relaunch">${icon('repeat', 16)}Запустить снова</button>`}${d.Source ? `<button data-run="edit">${icon('settings', 16)}Открыть в конструкторе</button>` : ''}<button data-run="logs">${icon('logs', 16)}Журнал</button>${active ? '' : `<button class="danger" data-run="chain-delete">${icon('trash', 16)}Удалить</button>`}</div>` : ''}
<div class="ceBody alone"><div class="canvas" id="runCanvas" ${run.room ? `style="${run.room}"` : ''}>${graphHTML(stages, { state: st, note, sel: run.sel })}</div>${sel ? `<aside class="inspector">${stageCard(sel, own, active)}</aside>` : ''}</div>${runFacts(d)}<section id="runParts" class="block" aria-label="Части" data-own></section>`,
  );
  const c = $('runCanvas');
  if (c._run !== run) (c._run = run), c.scrollTo(0, 0); // another run is seen from its beginning
  paintParts(d, own);
}
// runFacts: what the run was asked for, in the words of its form.
function runFacts(d) {
  const asked = Object.fromEntries((d.Asked || []).map((p) => [p.name, p]));
  const at = Object.keys(asked);
  // In the order of the form, without additional questions left as they were.
  const list = Object.entries(d.Params || {})
    .filter(([k, v]) => v !== '' && v != null && !(asked[k]?.more && String(asked[k].default ?? '') === String(v)))
    .sort(([a], [b]) => at.indexOf(a) - at.indexOf(b));
  const facts = [['Начало', stamp(d.Created)], d.Finished ? ['Завершение', stamp(d.Finished)] : null, d.Event ? ['Событие', esc(d.Event.path || d.Event.name || d.Event.type)] : null, ...list.map(([k, v]) => [esc(asked[k]?.title || k), esc(paramText(asked[k], v))]), ['Идентификатор', `<code>${d.ID}</code>`]].filter(Boolean);
  return `<details class="more runFacts"><summary>Параметры запуска</summary><dl class="facts">${facts.map(([k, v]) => `<div><dt>${k}</dt><dd>${v}</dd></div>`).join('')}</dl></details>`;
}
// askForm lets a person decide; without a run only the question is shown.
const askForm = (s, id) => `<div class="askBox"><p>${esc(s.Ask || 'Требуется решение для продолжения цепочки.')}</p>${id ? `<div class="askActs"><label>Комментарий<input data-asknote maxlength="1000" autocomplete="off"></label><button type="button" class="primary" data-ask="yes" data-id="${id}" data-stage="${esc(s.ID)}">Подтвердить</button><button type="button" data-ask="no" data-id="${id}" data-stage="${esc(s.ID)}">Отклонить</button></div>` : ''}${s.Until ? `<p class="hint">Решение ожидается до ${stamp(s.Until)}.</p>` : ''}</div>`;
document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-ask]');
  if (!b) return;
  const box = b.closest('.askBox');
  for (const x of box.querySelectorAll('button')) x.disabled = true;
  try {
    await work('chain-answer', { ID: b.dataset.id, Stage: b.dataset.stage, Output: b.dataset.ask, Note: box.querySelector('[data-asknote]').value });
    toast(b.dataset.ask === 'yes' ? 'Выполнение подтверждено' : 'Выполнение отклонено');
    if (run) run.stamp = '';
  } catch (err) {
    fail(err);
    for (const x of box.querySelectorAll('button')) x.disabled = false;
  }
});
const bare = (s) => s.Kind === 'confirm' && s.Output === s.Branch; // a decision without a comment
function stageCard(s, own, active) {
  const over = !['waiting', 'running'].includes(s.State);
  return `<div class="head"><h2>${esc(s.Title)}</h2><button type="button" class="ghost icon" data-runsel="" aria-label="Закрыть">${icon('close', 16)}</button></div><p><span class="state ${asked(s) ? 'pending' : { done: 'done', failed: 'failed', running: 'running' }[s.State] || 'cancelled'}">${asked(s) ? 'Ожидает решения' : stageStates[s.State]}</span>${s.Kind === 'confirm' && s.State === 'done' ? `, ${s.Branch === 'yes' ? 'подтверждено' : 'отклонено'}${s.By ? `: ${esc(s.By)}` : ''}` : ''}${s.Status ? `, код ответа ${s.Status}` : ''}${s.Attempt > 1 ? `, попытка ${s.Attempt}` : ''}${s.Note && !asked(s) ? `, ${esc(s.Note)}` : ''}</p>
${asked(s) ? askForm(s, own ? run.id : '') : ''}
${s.Error ? `<pre class="bad">${esc(s.Error)}</pre>` : ''}
<div class="row">${s.Jobs?.length ? s.Jobs.slice(0, 50).map((id, i) => `<button data-open="${id}">${icon('external', 16)}Вариант ${i + 1}</button>`).join('') : s.Job ? `<button data-open="${s.Job}">${icon('external', 16)}Задача этапа</button>` : ''}${s.Chain ? `<a class="button" href="#jobs/chains/${s.Chain}">${icon('share', 16)}Вложенная цепочка</a>` : ''}${own && over ? `<button data-run="chain-retry" data-stage="${esc(s.ID)}">${icon('repeat', 16)}Повторить с этого этапа</button>` : ''}${own && !asked(s) && ['failed', 'cancelled', 'waiting', 'running'].includes(s.State) && (active || over) ? `<button data-run="chain-skip" data-stage="${esc(s.ID)}">Пропустить</button>` : ''}</div>
${s.Output && !bare(s) ? `<h3>${s.Kind === 'confirm' ? 'Комментарий' : 'Вывод'}${s.Cut ? ' (начало)' : ''}</h3><pre id="stageOut">${esc(s.Output.slice(0, 20000))}</pre>${s.Full ? `<p class="hint">Показано начало. Полный вывод сохранён <button class="link" data-fopen="${s.Full}">файлом в хранилище</button>.</p>` : ''}` : ''}
${s.Files?.length ? `<h3>Файлы</h3><ul class="plainList stageFiles">${s.Files.slice(0, 50).map((f) => `<li><button class="link" data-fopen="${f.File}">${esc(f.Name)}</button> <small class="muted">${size(f.Size)}</small></li>`).join('')}${s.Files.length > 50 ? `<li class="muted">и ещё ${s.Files.length - 50}</li>` : ''}</ul>` : ''}`;
}
/* The parts of a stage on a line, wide by their share of the work */
const partsOf = { id: '', at: 0, view: null, sel: '' };
const clockOf = (s) => {
  const t = Math.max(0, s),
    h = Math.floor(t / 3600);
  return (h ? h + ':' : '') + String(Math.floor(t / 60) % 60).padStart(h ? 2 : 1, '0') + ':' + (t % 60).toFixed(1).padStart(4, '0').replace('.', ',');
};
const partInput = (p) => {
  try {
    const x = JSON.parse(p.Input);
    return x && typeof x === 'object' && !Array.isArray(x) ? x : {};
  } catch {
    return {};
  }
};
const partRange = (p) => {
  const x = partInput(p);
  return typeof x.output_start === 'number' ? `${clockOf(x.output_start)} – ${typeof x.output_end === 'number' ? clockOf(x.output_end) : 'конец'}` : '';
};
const partState = (p) => (p.State === 'running' || p.State === 'pending' ? (p.Tries?.length ? 'retry' : p.State) : p.State);
const partStates = { pending: 'Ожидает', running: 'Выполняется', retry: 'Повторное выполнение', done: 'Завершён', failed: 'Ошибка', cancelled: 'Отменён' };
async function paintParts(d, own) {
  // The stage that is chosen, else the one at work, else the last.
  const groups = d.Graph.filter((g) => g.Job && !g.Jobs?.length && g.Kind === 'parts');
  const g = groups.find((x) => x.ID === run.sel) || groups.find((x) => x.State === 'running') || groups.at(-1);
  if (!g) return;
  const c = partsOf;
  if (c.id !== g.Job) Object.assign(c, { id: g.Job, at: 0, view: null, sel: '', bucket: '' });
  const draw = () => {
    const box = $('runParts');
    if (!box || !c.view?.Items || run?.detail?.ID !== d.ID) return;
    put(box, partsHTML(c.view, d, g, own));
    roving(box.querySelector('[role=toolbar]'));
  };
  draw(); // at once, with what is known
  const stale = Date.now() - c.at > (g.State === 'running' ? 1500 + 10 * (c.view?.Items?.length || 0) / 10 : 15000) || c.state !== g.State + g.Started + d.State;
  if (stale && !c.busy) {
    c.busy = true;
    c.at = Date.now();
    c.state = g.State + g.Started + d.State;
    try {
      const at = c.view?.Pieces?.find((b) => String(b.Index) === c.bucket);
      const view = await act('detail', { ID: g.Job, Brief: true, From: at?.From || 0, To: at?.To || 0 });
      if (c.id === g.Job) c.view = view;
    } catch {
      /* deleted meanwhile: the graph says so */
    } finally {
      c.busy = false;
    }
  }
  draw();
}
// partBuckets joins neighbours when there are more parts than a person can
// tell apart: 300 cells at most, each with the state that needs attention most.
// Main counts the pieces of a large group itself and sends only some parts.
function partBuckets(j) {
  if (j.Pieces) return j.Pieces;
  const items = j.Items || [];
  if (items.length <= 600) return null;
  const size = Math.ceil(items.length / 300);
  return Array.from({ length: Math.ceil(items.length / size) }, (_, i) => {
    const Parts = items.slice(i * size, (i + 1) * size),
      n = (s) => Parts.filter((p) => p.State === s).length,
      done = n('done');
    return { Index: i + 1, From: Parts[0].Index, To: Parts.at(-1).Index, Count: Parts.length, Done: done, Failed: n('failed'), Progress: done / Parts.length, State: n('failed') ? 'failed' : done === Parts.length ? 'done' : n('running') || done ? 'running' : Parts.every((p) => p.State === 'cancelled') ? 'cancelled' : 'pending' };
  });
}
const bucketText = (b) => `Части ${b.From}–${b.To}: завершено ${b.Done || 0} из ${b.Count}${b.Failed ? `, ошибок ${b.Failed}` : ''}`;
function partsHTML(j, d, g, own) {
  const items = j.Items || [],
    n = (s) => (j.Pieces ? { done: j.Completed, failed: j.Failed, running: j.Running }[s] || 0 : items.filter((p) => p.State === s).length),
    sum = (f) => items.reduce((a, p) => a + (f(p) || 0), 0);
  const active = d.State === 'running',
    pct = groupPct({ ...j, Live: { Progress: sum((p) => (p.State === 'running' ? p.Progress : 0)) } }),
    share = j.Share ?? pct / 100;
  const rate = (p) => p.Metrics?.fps || 0;
  const by = new Map();
  for (const p of items.filter((p) => p.State === 'running')) {
    const v = by.get(p.Worker) || { parts: 0, fps: 0, video: 0 };
    v.parts++;
    v.fps += rate(p);
    v.video = Math.max(v.video, p.Use?.GPUPeakMiB || 0);
    by.set(p.Worker, v);
  }
  const speed = [...by.values()].reduce((a, v) => a + v.fps, 0),
    // Main adds up every attempt of the chain; the runs at work come on top.
    moved = (j.ChainMovedMiB || 0) + sum((p) => (p.State === 'running' ? (p.Use?.NetInMiB || 0) + (p.Use?.NetOutMiB || 0) : 0)),
    again = j.Pieces ? j.Again || 0 : sum((p) => Math.max(0, (p.Tries?.length || 0) - (p.State === 'done' || p.State === 'failed' ? 1 : 0))),
    left = g.State === 'running' && share > 0.02 ? ((now() / 1000 - g.Started) * (1 - share)) / share : 0;
  // The encoder at work, not those a part might use.
  const how = [...new Set(items.filter((p) => partInput(p).encoders?.includes(p.Step)).map((p) => p.Step))];
  const next = d.Graph.find((x) => x.Kind === 'reduce' && x.After?.some((a) => afterID(a) === g.ID));
  const facts = [
    ['Готово', `${n('done')} из ${j.Plan?.Parts || items.length}`],
    ['Выполняется', n('running')],
    n('failed') ? ['Ошибок', `<span class="badText">${n('failed')}</span>`] : null,
    again ? ['Повторов', again] : null,
    speed ? ['Скорость', `${nf(speed, 0)} кадр/с`] : null,
    left ? ['Осталось', left < 60 ? 'меньше минуты' : 'около ' + span(Math.round(left / 60) * 60)] : null,
    how.length ? ['Энкодер', esc(how.join(', '))] : null,
    moved ? ['Передано по сети', mib(moved)] : null,
    next ? [esc(next.Title), `${stageStates[next.State]}${next.Redone ? `, возвратов частей ${next.Redone}` : ''}`] : null,
  ].filter(Boolean);
  const sel = items.find((p) => String(p.Index) === partsOf.sel);
  // Thousands of parts are shown in groups; a chosen group shows its parts.
  const buckets = partBuckets(j);
  const inside = buckets?.find((b) => String(b.Index) === partsOf.bucket);
  const shown = inside ? items.filter((p) => p.Index >= inside.From && p.Index <= inside.To) : buckets || items;
  return `<div class="head"><h2>${esc(g.Title)}</h2><strong>${pct}%</strong></div>
<progress class="partsBar" max="100" value="${pct}" aria-label="${esc(g.Title)}: готово"></progress>
<dl class="partFacts">${facts.map(([k, v]) => `<div><dt>${k}</dt><dd>${v}</dd></div>`).join('')}</dl>
<div class="timeline" role="toolbar" focusgroup="toolbar wrap" aria-label="Части по порядку">${shown
    .map((p) => {
      if (p.Count) {
        const name = `${bucketText(p)}`;
        return `<button type="button" class="${p.State}" data-bucket="${p.Index}" data-focus="bucket-${p.Index}" aria-pressed="false" aria-label="${esc(name)}" title="${esc(name)}" style="--p:${Math.round(100 * p.Progress)}%"></button>`;
      }
      const s = partState(p),
        name = `Часть ${p.ID || p.Index}: ${partStates[s]}${p.State === 'running' && p.Progress != null ? `, ${Math.floor(100 * p.Progress)}%` : ''}${partRange(p) ? ', ' + partRange(p) : ''}${p.Worker ? ', ' + p.Worker : ''}`;
      return `<button type="button" class="${s}" data-seg="${p.Index}" data-focus="seg-${p.Index}" aria-pressed="${sel === p}" aria-label="${esc(name)}" title="${esc(name)}" style="flex-grow:${p.Weight || 1};--p:${Math.round(100 * (p.State === 'running' ? p.Progress || 0 : 0))}%"></button>`;
    })
    .join('')}</div>
${inside ? `<button type="button" class="link" data-bucket="">${icon('undo', 16)}Все части, показаны ${inside.From}–${inside.To}</button>` : ''}
<p class="legend">${['pending', 'running', 'done', 'failed', 'cancelled', 'retry'].filter((s) => (inside || !buckets ? shown.some((p) => partState(p) === s) : buckets.some((b) => b.State === s))).map((s) => `<span><i class="${s}"></i>${partStates[s]}</span>`).join('')}</p>
${by.size ? `<div class="byWorker">${[...by].map(([w, v]) => `<div><b>${esc(w)}</b><span>${count(v.parts, 'часть', 'части', 'частей')}${v.fps ? `, ${nf(v.fps, 0)} кадр/с` : ''}${v.video ? `, видеопамять ${mib(v.video)}` : ''}</span></div>`).join('')}</div>` : ''}
${own && !active && (j.Pieces ? j.Failed || j.Pieces.some((b) => b.State === 'cancelled') : items.some((p) => p.State === 'failed' || p.State === 'cancelled')) ? `<div class="row"><button data-redo="" data-stage="${esc(g.ID)}">${icon('repeat', 16)}Повторить невыполненные части</button></div>` : ''}
${sel ? partCard(sel, j, g, own) : ''}`;
}
function partCard(p, j, g, own) {
  const x = partInput(p),
    plain = Object.entries(x).filter(([k, v]) => !k.includes('output_') && v != null && (typeof v !== 'object' || Array.isArray(v)) && String(v) !== '');
  const facts = [
    ['Состояние', `<span class="state ${p.State}">${partStates[partState(p)]}</span>${p.Progress != null ? ` ${Math.floor(100 * p.Progress)}%` : ''}${p.Step ? ', ' + esc(p.Step) : ''}`],
    p.Worker ? ['Устройство', esc(p.Worker)] : null,
    partRange(p) ? ['Диапазон', partRange(p)] : null,
    p.Metrics?.fps ? ['Скорость', `${nf(p.Metrics.fps, 1)} кадр/с`] : null,
    p.DurationMS ? ['Время', ms(p.DurationMS)] : null,
    p.Use ? ['Расход', useText(p.Use)] : null,
    p.Files?.length ? ['Файлы', p.Files.slice(0, 5).map((f) => `<button class="link" data-fopen="${f.File}">${esc(f.Name)}</button> <small class="muted">${size(f.Size)}</small>`).join(', ')] : null,
  ].filter(Boolean);
  return `<article class="partCard"><div class="head"><h3>Часть ${esc(p.ID || p.Index)}</h3></div>${p.Error && p.State !== 'done' ? `<pre class="bad">${esc(p.Error)}</pre>` : ''}<dl class="facts">${facts.map(([k, v]) => `<dt>${k}</dt><dd>${v}</dd>`).join('')}</dl>
${plain.length ? `<details class="more"><summary>Параметры</summary><dl class="facts">${plain.map(([k, v]) => `<dt>${esc(k)}</dt><dd>${esc(Array.isArray(v) ? v.join(', ') : v)}</dd>`).join('')}</dl></details>` : ''}
${p.Tries?.length ? `<details class="more" ${p.Tries.length > 1 ? 'open' : ''}><summary>Попытки: ${p.Tries.length}</summary>${triesHTML(p.Tries)}</details>` : ''}
<div class="row"><button data-jobx="part-logs" data-id="${j.ID}" data-part="${p.Index}">${icon('logs', 16)}Журнал</button>${own && ['done', 'failed', 'cancelled'].includes(p.State) ? `<button data-redo="${esc(p.ID || p.Index)}" data-stage="${esc(g.ID)}">${icon('repeat', 16)}Повторить часть</button>` : ''}</div></article>`;
}
// roving gives a toolbar one stop of Tab where the browser has no focusgroup.
function roving(bar) {
  if (!bar || 'focusGroup' in HTMLElement.prototype) return;
  const list = [...bar.querySelectorAll('button')],
    at = list.find((b) => b === document.activeElement) || list.find((b) => b.ariaPressed === 'true') || list[0];
  for (const b of list) b.tabIndex = b === at ? 0 : -1;
  listen(bar, 'focusin', (e) => {
    if (e.target.matches('button')) for (const b of bar.querySelectorAll('button')) b.tabIndex = b === e.target ? 0 : -1;
  });
  listen(bar, 'keydown', (e) => {
    const all = [...bar.querySelectorAll('button')],
      i = all.indexOf(document.activeElement),
      to = { ArrowRight: (i + 1) % all.length, ArrowLeft: (i - 1 + all.length) % all.length, Home: 0, End: all.length - 1 }[e.key];
    if (i < 0 || to == null) return;
    e.preventDefault();
    all[to].focus();
  });
}
document.addEventListener('click', async (e) => {
  const bucket = e.target.closest('[data-bucket]');
  if (bucket && run?.detail) {
    partsOf.bucket = bucket.dataset.bucket;
    partsOf.sel = '';
    partsOf.at = 0; // the parts of the piece are asked for
    return paintRun($('jobsExtra'));
  }
  const seg = e.target.closest('[data-seg]'),
    b = e.target.closest('[data-redo]');
  if (seg && run?.detail) {
    partsOf.sel = partsOf.sel === seg.dataset.seg ? '' : seg.dataset.seg;
    return paintRun($('jobsExtra'));
  }
  if (!b || !run) return;
  const one = b.dataset.redo;
  if (!(await ask(one ? `Повторить часть ${one}?` : 'Повторить невыполненные части?', 'Результаты завершённых частей сохраняются, последующие этапы выполняются повторно. Файлы частей восстанавливаются из корзины; окончательно удалённые части вычисляются заново.', 'Повторить'))) return;
  b.disabled = true;
  try {
    await work('chain-redo', { ID: run.id, Stage: b.dataset.stage, Parts: one ? [one] : [] });
    run.stamp = '';
    partsOf.at = 0;
    toast('Части поставлены в очередь');
  } catch (err) {
    fail(err);
  } finally {
    b.disabled = false;
  }
});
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
    if (what === 'chain-cancel' && !(await ask('Отменить цепочку?', 'Выполняющиеся этапы будут остановлены, остальные не будут запущены. Готовые результаты сохраняются.', 'Отменить цепочку'))) return;
    if (what === 'chain-delete' && !(await ask('Удалить запуск?', 'Запись о запуске будет удалена. Задачи этапов и файлы сохранятся.', 'Удалить'))) return;
    if (what === 'chain-retry' && !(await ask('Повторить с этого этапа?', 'Этап и все зависящие от него этапы будут выполнены повторно. Результаты независимых ветвей сохранятся.', 'Повторить'))) return;
    if (what === 'chain-skip') {
      return formModal('Пропустить этап', `<form class="grid"><p>Последующие этапы выполняются без него.</p><label>Результат вместо выполнения<textarea id="skOut" rows="3" placeholder="Требуется, если последующие этапы используют вывод"></textarea></label><div class="actions"><button class="primary">Пропустить</button></div></form>`, async () => {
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
    put(box, loading, true);
  }
  if (fresh || Date.now() - (autoPage.at || 0) > 5000) {
    autoPage.at = Date.now();
    try {
      await Promise.all([loadRules(), templates ? 0 : loadTemplates()]);
    } catch (err) {
      return fresh && (put(box, `<p class="quiet">${esc(err.message)}</p>`, true));
    }
    if (!workKey.startsWith('auto')) return;
  }
  const what = (s) => {
    if (s.Launch) return esc(s.Launch.Name || templates.find((t) => t.ID === s.Launch.Template)?.Name || 'Цепочка');
    const j = data.Jobs.find((x) => x.ID === s.Job);
    return j ? `<button class="link" data-open="${j.ID}">${esc(jobName(j))}</button>` : 'Задача ' + esc(s.Job.slice(0, 8));
  };
  const watch = (r) => ({ storage: `Файлы ${r.Exts?.length ? r.Exts.map((x) => '.' + x.replace(/^\*?\./, '')).join(', ') + ' ' : ''}${r.Folder ? `в папке «${r.Folder}»` : 'во всём хранилище'}`, github: `Обновление ${r.Repo}${r.Branch ? '@' + r.Branch : ''}`, finished: `${r.Match ? `Задача «${r.Match}» ` : 'Любая задача '}${{ done: 'завершена успешно', failed: 'завершена с ошибкой' }[r.Result] || 'завершена'}`, http: 'HTTP-запрос на адрес правила' })[r.On];
  put(
    box,
    `<section class="block"><div class="head"><h2>Расписания</h2></div>${
      data.Schedules?.length
        ? `<div class="cards2">${data.Schedules.map((s) => `<article class="autoCard ${s.Paused ? 'off' : ''}"><div><b>${what(s)}</b>${s.Jobs?.length > 1 ? `<small>серия из ${s.Jobs.length} задач</small>` : ''}<small><code>${esc(s.Cron)}</code>${s.Zone ? ', ' + esc(s.Zone) : ''}${s.Overlap ? '; ' + overlaps[s.Overlap].toLowerCase() : ''}</small><small>${s.Paused ? 'Приостановлено' : 'Следующий запуск ' + stamp(s.Next)}${s.Runs ? `, выполнено ${s.Runs}` : ''}${s.Skipped ? `, пропущено ${s.Skipped}` : ''}</small>${s.Error ? `<small class="badText">${esc(s.Error)}</small>` : ''}</div><div class="ops"><button class="ghost" data-auto="run" data-id="${s.ID}">Запустить</button><button class="ghost" data-auto="edit" data-id="${s.ID}">Изменить</button><button class="ghost" data-sched="${s.Paused ? 'schedule-resume' : 'schedule-pause'}" data-sid="${s.ID}">${s.Paused ? 'Возобновить' : 'Приостановить'}</button><button class="ghost danger icon" data-sched="schedule-delete" data-sid="${s.ID}" aria-label="Удалить" title="Удалить">${icon('trash', 16)}</button></div></article>`).join('')}</div>`
        : '<p class="quiet">Расписания отсутствуют. Повторение назначается в форме задачи, в шаблоне или в конструкторе.</p>'
    }</section><section class="block"><div class="head"><h2>Правила событий</h2><button data-auto="new">${icon('plus', 16)}Новое правило</button></div>${
      rules.length
        ? `<div class="cards2">${rules.map((r) => `<article class="autoCard ${r.Disabled ? 'off' : ''}"><div><b>${esc(r.Name)}</b><small>${esc(watch(r))}</small><small>Запускает: ${esc(templates.find((t) => t.ID === r.Launch.Template)?.Name || 'собственную конфигурацию')}</small><small>${r.Disabled ? 'Отключено' : `Срабатываний: ${r.Fired || 0}`}</small>${r.Log?.length ? `<details><summary>Журнал</summary><ul class="plainList">${r.Log.slice().reverse().slice(0, 20).map((l) => `<li><small>${stamp(l.At)}</small> ${esc(l.What)} ${l.Error ? `<span class="badText">${esc(l.Error)}</span>` : l.Skip ? `<span class="muted">пропущено: ${esc(l.Skip)}</span>` : l.Run ? ((data.Chains || []).some((c) => c.ID === l.Run) ? `<a href="#jobs/chains/${l.Run}">запуск</a>` : `<button class="link" data-open="${l.Run}">запуск</button>`) : ''}</li>`).join('')}</ul></details>` : ''}</div><div class="ops"><button class="ghost" data-auto="rule" data-id="${r.ID}">Изменить</button><button class="ghost" data-auto="${r.Disabled ? 'rule-on' : 'rule-off'}" data-id="${r.ID}">${r.Disabled ? 'Включить' : 'Отключить'}</button>${r.On === 'http' || r.On === 'github' ? `<button class="ghost" data-auto="rule-key" data-id="${r.ID}">Новый ключ</button>` : ''}<button class="ghost danger icon" data-auto="rule-delete" data-id="${r.ID}" aria-label="Удалить" title="Удалить">${icon('trash', 16)}</button></div></article>`).join('')}</div>`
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
    if (what === 'rule-delete' && !(await ask('Удалить правило?', 'События перестанут инициировать запуски.', 'Удалить'))) return;
    if (what === 'rule-key' && !(await ask('Выпустить новый ключ?', 'Прежний ключ прекратит действовать немедленно.', 'Выпустить'))) return;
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
  put(box, loading, true);
  try {
    await loadSecrets();
  } catch (err) {
    return (put(box, `<p class="quiet">${esc(err.message)}</p>`, true));
  }
  if (workKey !== 'secrets/') return;
  const trusted = data.Nodes.filter((n) => n.Trusted).map((n) => n.Name);
  put(box, `<section class="block"><div class="head"><h2>Секреты</h2><button id="secNew">${icon('plus', 16)}Новый секрет</button></div>${secretList.length ? `<div class="cards2">${secretList.map((s) => `<article class="autoCard"><div><b>${esc(s.Name)}</b>${s.Note ? `<small>${esc(s.Note)}</small>` : ''}<small>${s.Mine ? 'Ваш' : 'Общий'}, версия ${s.Version}, изменён ${ago(s.Updated)}</small></div>${s.Mine || role !== 'tenant' ? `<div class="ops"><button class="ghost" data-secedit="${s.ID}">Изменить</button><button class="ghost danger" data-secrevoke="${s.ID}">Отозвать</button></div>` : ''}</article>`).join('')}</div>` : '<p class="quiet">Секреты отсутствуют.</p>'}<p class="hint">Значения хранятся в зашифрованном виде и передаются только на доверенные устройства${data.Nodes.length && may('devices.view') ? (trusted.length ? `: ${esc(trusted.join(', '))}` : '. Такие устройства отсутствуют: отметка устанавливается в настройках устройства') : ''}.</p></section>`, true);
  const again = () => ((workKey = ''), renderWorkTabs());
  $('secNew').onclick = () => secretDialog(null, again);
  box.onclick = async (e) => {
    const ed = e.target.closest('[data-secedit]'),
      rv = e.target.closest('[data-secrevoke]');
    const s = secretList.find((x) => x.ID === (ed?.dataset.secedit || rv?.dataset.secrevoke));
    if (ed) return secretDialog(s, again);
    if (rv && (await ask(`Отозвать секрет ${s.Name}?`, 'Новые запуски с этим секретом не выполняются. Программы, уже получившие значение, сохранят его до завершения.', 'Отозвать')))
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
  put(box, loading, true);
  try {
    const list = await work('projects');
    if (workKey !== 'projects/') return;
    put(box, list.length
      ? `<div class="cards2">${list.map((p) => `<a class="autoCard" href="#jobs/projects/${encodeURIComponent(p.Name)}"><div><b>${esc(p.Name)}</b><small>${count(p.Tasks, 'задача', 'задачи', 'задач')}, ${count(p.Runs, 'запуск', 'запуска', 'запусков')}</small><small>Готово ${p.Done}${p.Failed ? `, <span class="badText">с ошибкой ${p.Failed}</span>` : ''}${p.Running ? `, в работе ${p.Running}` : ''}</small>${p.Metrics?.length ? `<small>Метрики: ${esc(p.Metrics.join(', '))}</small>` : ''}</div></a>`).join('')}</div>`
      : '<p class="quiet">Проекты отсутствуют. Укажите проект в форме задачи или в её карточке, чтобы сравнивать запуски.</p>', true);
  } catch (err) {
    put(box, `<p class="quiet">${esc(err.message)}</p>`, true);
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
  put(box, loading, true);
  cmp = { q, metric: '', goal: 'max', sort: '', desc: false, text: '', state: '' };
  await loadCompare(box);
}
async function loadCompare(box) {
  try {
    cmp.d = await work('compare', { Project: cmp.q.Project, IDs: cmp.q.IDs, Metric: cmp.metric, Goal: cmp.goal });
  } catch (err) {
    return (put(box, `<p class="quiet">${esc(err.message)}</p>`, true));
  }
  if (!cmp.metric && cmp.d.Metrics.length) {
    cmp.metric = cmp.d.Metrics.find((m) => /acc|score|точн/i.test(m)) || cmp.d.Metrics[0];
    cmp.goal = /loss|err|time|ошиб/i.test(cmp.metric) ? 'min' : 'max';
    return loadCompare(box);
  }
  paintCompare(box);
}
const metricOf = (r, m) => (m === 'time' ? r.Seconds || null : (r.Metrics?.[m] ?? null));
const short = (v) => (v == null ? '—' : typeof v === 'number' ? (Math.abs(v) >= 1000 || Number.isInteger(v) ? nf(v, 2) : Number(v.toPrecision(4)).toLocaleString(LOCALE, { maximumSignificantDigits: 4 })) : v);
function paintCompare(box) {
  const { d, metric } = cmp;
  const every = [...d.Params.map((p) => ['p:' + p, p]), ...d.Metrics.map((m) => ['m:' + m, m]), ['time', 'Время'], ['wait', 'Ожидание'], ['cpu', 'CPU·с'], ['mem', 'Память'], ['worker', 'Устройство'], ['version', 'Версия']];
  const get = (r, k) => (k.startsWith('p:') ? r.Params?.[k.slice(2)] : k.startsWith('m:') ? r.Metrics?.[k.slice(2)] : { time: r.Seconds, wait: r.Wait, cpu: r.CPUSeconds, mem: r.PeakMiB, worker: r.Worker, version: r.Version, state: r.State, name: r.Name + String(r.Part).padStart(5, '0') }[k]);
  // A column with one value for every run compares nothing.
  const differs = ([k]) => k === 'time' || k === cmp.sort || new Set(d.Rows.map((r) => JSON.stringify(get(r, k) ?? ''))).size > 1;
  const cols = cmp.all || d.Rows.length < 2 ? every : every.filter(differs);
  const alike = every.length - every.filter(differs).length;
  let rows = d.Rows.filter((r) => (!cmp.state || r.State === cmp.state) && (!cmp.text || JSON.stringify([r.Name, r.Params, r.Worker, r.Version, r.Error]).toLowerCase().includes(cmp.text.toLowerCase())));
  if (cmp.sort)
    rows = rows.slice().sort((a, b) => {
      const x = get(a, cmp.sort),
        y = get(b, cmp.sort);
      if (x == null || x === '') return 1;
      if (y == null || y === '') return -1;
      const n = !isNaN(+x) && !isNaN(+y) ? +x - +y : String(x).localeCompare(String(y), LOCALE, { numeric: true });
      return cmp.desc ? -n : n;
    });
  const best = d.Rows.find((r) => r.Best);
  const th = (k, t) => `<th aria-sort="${cmp.sort === k ? (cmp.desc ? 'descending' : 'ascending') : 'none'}"><button class="ghost" data-cmpsort="${esc(k)}">${esc(t)}${cmp.sort === k ? icon(cmp.desc ? 'down' : 'up', 12) : ''}</button></th>`;
  put(box, `<div class="ntBack"><a href="${cmp.q.back}">${icon('undo', 16)}${cmp.q.back.includes('projects') ? 'Проекты' : 'Задачи'}</a><b>${esc(cmp.q.title)}</b><span class="grow"></span><button class="ghost" data-cmp="csv">${icon('download', 16)}CSV</button><button class="ghost" data-cmp="json">${icon('download', 16)}JSON</button></div>
<div class="toolbar"><div class="tools"><label class="inl">Лучший по <select id="cmpMetric"><option value="">не определять</option>${[...d.Metrics, 'time'].map((m) => opt(m, m === 'time' ? 'время' : m, metric)).join('')}</select></label><select id="cmpGoal" aria-label="Направление">${opt('max', 'максимум', cmp.goal)}${opt('min', 'минимум', cmp.goal)}</select><select id="cmpState" aria-label="Состояние">${opt('', 'Все состояния', cmp.state)}${['done', 'failed', 'running', 'pending', 'cancelled'].map((s) => opt(s, states[s], cmp.state)).join('')}</select><label class="field search"><span data-icon="search">${icon('search', 16)}</span><input type="search" id="cmpText" value="${esc(cmp.text)}" placeholder="Фильтр" aria-label="Фильтр запусков"></label></div>${alike && d.Rows.length > 1 ? `<label class="check"><input type="checkbox" id="cmpAll" ${cmp.all ? 'checked' : ''}>Совпадающие столбцы (${alike})</label>` : ''}</div>
${best ? `<div class="best"><span class="lbl2">Лучший результат</span><b>${esc(metric === 'time' ? 'время' : metric)} ${short(metricOf(best, metric))}${metric === 'time' ? ' с' : ''}</b><span>${bestText(best, d.Rows)}</span><button data-cmprun="${best.Task}|${best.Part || 0}">${icon('repeat', 16)}Повторить с этими параметрами</button></div>` : ''}
${metric ? scatterHTML(d.Rows, metric) : ''}
<div class="tableWrap"><table class="files cmp"><thead><tr>${th('name', 'Запуск')}${th('state', 'Состояние')}${cols.map(([k, t]) => th(k, t)).join('')}<th></th></tr></thead><tbody>${rows
    .slice(0, 500)
    .map((r) => `<tr class="${r.Best ? 'bestRow' : ''}"><td><button class="link" data-open="${r.Task}">${esc(r.Name)}</button>${r.Part ? ` <small class="muted">№ ${r.Part}</small>` : ''}</td><td><span class="state ${r.State}">${states[r.State] || r.State}</span>${r.Error ? `<small class="badText" title="${esc(r.Error)}">${esc(failNames[r.Fail] || '')}</small>` : ''}</td>${cols.map(([k]) => `<td>${k === 'mem' ? (r.PeakMiB ? mib(r.PeakMiB) : '—') : k === 'time' || k === 'wait' ? (get(r, k) ? span(Math.round(get(r, k))) : '—') : esc(short(get(r, k) === '' ? null : (get(r, k) ?? null)))}</td>`).join('')}<td><button class="ghost icon" data-cmprun="${r.Task}|${r.Part || 0}" title="Повторить этот запуск" aria-label="Повторить">${icon('repeat', 16)}</button></td></tr>`)
    .join('')}</tbody></table></div>${rows.length ? '' : `<p class="quiet">${d.Rows.length ? 'Запуски, соответствующие фильтру, отсутствуют.' : 'Запуски отсутствуют.'}</p>`}${rows.length > 500 ? `<p class="hint">Показаны первые 500 из ${rows.length}. Полный список содержится в файле CSV.</p>` : ''}`, true);
  const reload = () => ((cmp.metric = $('cmpMetric').value), (cmp.goal = $('cmpGoal').value), loadCompare(box));
  $('cmpMetric').onchange = $('cmpGoal').onchange = reload;
  $('cmpState').onchange = (e) => ((cmp.state = e.target.value), paintCompare(box));
  if ($('cmpAll')) $('cmpAll').onchange = (e) => ((cmp.all = e.target.checked), paintCompare(box));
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
// bestText names the parameters that made the difference.
function bestText(best, rows) {
  const all = Object.entries(best.Params || {});
  const own = all.filter(([k, v]) => v !== '' && v != null && String(v).length <= 60 && rows.some((r) => String(r.Params?.[k] ?? '') !== String(v)));
  const shown = own.slice(0, 8);
  return (shown.map(([k, v]) => `${esc(k)} = ${esc(v)}`).join(', ') || esc(best.Name)) + (shown.length && all.length > shown.length ? ` <span class="muted">и ещё ${all.length - shown.length}</span>` : '');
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
    L = 66,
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
  // Charts of the overview have the same attribute with another meaning.
  const f = e.target.closest?.('figure.mchart[data-spark]');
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
  sheet('Журнал: ' + title, loading, { type: 'logs', id, refresh: () => logs && !logs.busy && Date.now() - logs.at > 1500 && loadJobLogs() });
  await loadJobLogs();
}
async function loadJobLogs() {
  const l = logs;
  l.at = Date.now();
  // Answers may come in another order: only the last question counts.
  const turn = (l.turn = (l.turn || 0) + 1);
  l.busy = true;
  let d;
  try {
    d = await work('logs', { ID: l.id, Part: l.Part, Attempt: l.Attempt, Stage: l.Stage, Name: l.Name, Level: l.Level, Query: l.Query });
  } catch (err) {
    if (logs === l && l.turn === turn && sheetState?.type === 'logs') fail(err);
    return;
  } finally {
    if (l.turn === turn) l.busy = false;
  }
  if (logs !== l || l.turn !== turn || sheetState?.type !== 'logs') return;
  const src = d.Sources || [];
  const uniq = (f) => [...new Set(src.map(f).filter(Boolean))];
  const parts = uniq((s) => s.Part),
    tries = uniq((s) => s.Attempt),
    stages = uniq((s) => s.Stage),
    devs = uniq((s) => s.Worker);
  const sel = (k, name, list, f = (x) => x) => (list.length > 1 || l[k] ? `<select data-logf="${k}" aria-label="${name}"><option value="">${name}</option>${list.map((x) => opt(x, f(x), l[k])).join('')}</select>` : '');
  if (!$('logBox')) {
    put($('sheetBody'), `<div class="logTools" id="logTools"></div><div class="logTools"><label class="field search"><span data-icon="search">${icon('search', 16)}</span><input type="search" id="logQ" placeholder="Поиск; варианты разделяет знак |" aria-label="Поиск по журналу"></label><button class="ghost" id="logSave">${icon('download', 16)}Скачать</button></div><div id="logBox" class="logBox" role="log" tabindex="0" aria-label="Строки журнала"></div><p class="hint" id="logNote"></p>`, true);
    let timer;
    $('logQ').oninput = (e) => (clearTimeout(timer), (timer = setTimeout(() => ((l.Query = e.target.value), loadJobLogs()), 300)));
    $('logSave').onclick = async () => {
      try {
        // The browser saves the log as it comes: it may be larger than memory.
        location.href = (await work('log-link', { ID: l.id, Part: l.Part, Attempt: l.Attempt, Stage: l.Stage, Name: l.Name, Level: l.Level, Query: l.Query })).URL;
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
    d.Lines.map((x) => `<div class="ll ${x.s}"><time title="${new Date(x.t).toLocaleString(LOCALE)}">${new Date(x.t).toLocaleTimeString(LOCALE)}</time>${many ? `<i title="${esc(x.worker || '')}">${esc(x.stage || '')}${x.part ? ' №' + x.part : ''}</i>` : ''}<span>${esc(x.m)}</span></div>`).join('') || '<p class="quiet">Строки отсутствуют.</p>',
  );
  if (end) box.scrollTop = box.scrollHeight;
  $('logNote').textContent = d.Unread ? `Показаны журналы последних запусков, пропущено более ранних: ${nf(d.Unread, 0)}. Выберите часть или скачайте полный журнал.` : d.More ? 'Показаны последние 2000 строк. Полный журнал можно скачать.' : '';
}
