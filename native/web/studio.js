/* The studio: the editor of chains on the whole screen. A tree of the stages
   on the left, the scheme and the code in the middle, the settings of a stage
   on the right, problems and a run below. It works on the same chain (ce) and
   with the same canvas and settings as the page. */

const studio = {
  on: false,
  tab: '', // the stage whose code is shown, '' for the scheme
  open: [], // stages with open code
  split: false, // the scheme and the code together
  low: 'errors', // the tab below
  find: '',
  lines: [], // the code in front, marked up
  drawn: '', // which of them are on the screen
  places: {}, // where the code of each stage was left
  run: null, // { id, detail }
  size: { l: 270, r: 340, b: 200, c: 55 },
  hide: { l: false, r: false, b: true },
  follow: false, // code was in front before a stage without any was chosen
};
// The code of a stage, or of one of its further documents (docOf).
const codeOf = (key) => docOf(key)?.text;
const idOf = (key) => key.split('|')[0];
const narrow = () => innerWidth < 900; // the side panels lie over the scheme
// What a small screen folds is not carried to a large one.
const saveStudio = () => narrow() || remember('studio', { size: studio.size, hide: studio.hide, split: studio.split });

function enterStudio(id = '') {
  const was = remembered('studio');
  if (was) Object.assign(studio.size, was.size), Object.assign(studio.hide, was.hide), (studio.split = !!was.split);
  if (narrow()) Object.assign(studio.hide, { l: true, r: true, b: true });
  studio.on = true;
  studio.tab = '';
  studio.open = studio.open.filter((x) => codeOf(x) != null);
  studioPage($('entryBody'));
  id ? openCode(id) : fitChain();
}
function leaveStudio() {
  studio.on = false;
  holdStudio();
  canvasK = 1;
  if (location.hash.startsWith('#new/chain')) return renderNew(true);
  $('studio')?.remove(); // the page behind scrolls again
  $('newBody').dataset.kind = '';
}
// The page behind is out of reach for the keyboard and screen readers.
function holdStudio() {
  const box = $('studio');
  for (const x of document.querySelectorAll('[data-held]')) (x.inert = false), x.removeAttribute('data-held');
  if (!studio.on || !box) return;
  for (let el = box; el.id !== 'app' && el.parentElement; el = el.parentElement)
    for (const x of el.parentElement.children) if (x !== el && !x.inert) (x.inert = true), x.setAttribute('data-held', '');
}
addEventListener('hashchange', () => studio.on && !location.hash.startsWith('#new/chain') && leaveStudio());

function studioPage(box) {
  const tool = (what, ic, text, more = '') => `<button type="button" class="ghost icon" data-ce="${what}" title="${text}" aria-label="${text}" ${more}>${icon(ic, 17)}</button>`;
  const side = (k, text) => `<button type="button" class="ghost icon" data-st-side="${k}" title="${text}" aria-label="${text}" aria-pressed="${!studio.hide[k]}"><svg class="i" width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" aria-hidden="true"><path d="M3 5h18v14H3z"/><path d="${{ l: 'M9 5v14', r: 'M15 5v14', b: 'M3 14h18' }[k]}"/></svg></button>`;
  const split = (k, text) => `<div class="stSplit ${k}" role="separator" tabindex="0" aria-orientation="${k === 'b' || k === 'c' ? 'horizontal' : 'vertical'}" aria-label="${text}" data-st-split="${k}"></div>`;
  put(
    box,
    `<div class="studio" id="studio" role="dialog" aria-modal="true" aria-label="Студия цепочек">
<header class="stBar"><input id="ceName" value="${esc(ce.doc.name || '')}" aria-label="Название цепочки" maxlength="120" spellcheck="false">${ce.tpl ? `<button type="button" class="ghost stTpl" data-leavetpl="chain" aria-haspopup="menu" title="Завершить изменение шаблона">Шаблон, версия ${ce.tpl.Version}${icon('close', 14)}</button>` : ''}<span class="stTools">${tool('undo', 'undo', 'Отменить (Ctrl+Z)')}${tool('redo', 'redo', 'Вернуть (Ctrl+Shift+Z)')}</span>
<span class="stTools">${side('l', 'Дерево этапов')}${side('b', 'Нижняя панель')}${side('r', 'Настройки')}</span><span class="grow"></span>
<button type="button" class="ghost" data-ce="save">${ce.tpl ? 'Сохранить новую версию' : 'Сохранить шаблон'}</button><button type="button" class="ghost icon" data-ce="more" aria-haspopup="menu" title="Другие действия" aria-label="Другие действия">${icon('more', 17)}</button><button type="button" class="primary" data-ce="run" title="Запустить (Ctrl+Enter)" aria-label="Запустить">${icon('play', 16)}<span>Запустить</span></button><button type="button" class="ghost icon" data-ce="studio" title="Выйти из полноэкранного режима (Esc)" aria-label="Выйти из полноэкранного режима">${icon('close', 18)}</button></header>
<div class="stMid"><nav class="stTree" aria-label="Этапы цепочки"><div class="stFind"><input type="search" id="stFind" value="${esc(studio.find)}" placeholder="Поиск по этапам и коду" aria-label="Поиск по этапам и коду" autocomplete="off" spellcheck="false"><button type="button" class="ghost icon" data-ce="add" title="Добавить этап" aria-label="Добавить этап">${icon('plus', 17)}</button></div><ul id="stTree" role="tree" aria-label="Этапы" aria-multiselectable="true" data-own></ul></nav>${split('l', 'Ширина дерева')}
<div class="stMain"><div class="stTabs"><div id="stTabs" role="tablist" aria-label="Открытые документы" data-own></div><button type="button" class="ghost icon" data-st-split-view aria-pressed="${studio.split}" title="Схема и код рядом" aria-label="Схема и код рядом">${icon('overview', 16)}</button></div>
<div class="stDocs"><div class="stScheme"><div class="canvas" id="ceCanvas" tabindex="-1" role="application" aria-label="Схема цепочки. Стрелки перемещают выбранный этап, Delete удаляет, Enter открывает"></div><div class="stZoom"><button type="button" class="ghost icon" data-ce="zoomout" title="Уменьшить (-)" aria-label="Уменьшить">−</button><span id="stScale">100%</span><button type="button" class="ghost icon" data-ce="zoomin" title="Увеличить (+)" aria-label="Увеличить">+</button><button type="button" class="ghost" data-ce="fit" title="Показать целиком (0)">Целиком</button></div><div class="stMini" id="stMini" data-own aria-hidden="true"></div></div>${split('c', 'Высота кода')}
<div class="stCode" id="stCode"><div class="gutter" id="stLines" aria-hidden="true" data-own></div><div class="stPaper"><pre id="stPaint" aria-hidden="true" data-own></pre><textarea id="stText" class="code" wrap="off" spellcheck="false" autocapitalize="off" autocomplete="off" aria-label="Код этапа. Tab добавляет отступ, Escape возвращает к вкладкам" data-own></textarea></div></div></div></div>
${split('r', 'Ширина настроек')}<aside class="inspector" id="ceSide" aria-label="Настройки этапа"></aside></div>
${split('b', 'Высота нижней панели')}<section class="stLow" aria-label="Проверка и выполнение"><div class="stTabs"><div id="stLowTabs" role="tablist" aria-label="Нижняя панель" data-own></div><p id="ceState" class="ntState" role="status"></p></div>
<div class="stLowBody"><div data-st-pane="errors" role="tabpanel"><ul class="errList" id="ceErrors"></ul><p class="error" id="ceError" role="alert"></p><p class="quiet" id="stClean">Ошибок нет.</p></div><div data-st-pane="params" role="tabpanel"><form id="ceParams" class="grid" novalidate></form><p class="hint" id="stNoParams">Параметры отсутствуют. Они добавляются в меню «Другие действия».</p></div><div data-st-pane="run" role="tabpanel" id="stRun" data-own></div></div></section></div>`,
    true,
  );
  box.classList.remove('entryGrid');
  $('ceName').oninput = (e) => ((ce.doc.name = e.target.value), saveChainDraft());
  $('stFind').oninput = (e) => ((studio.find = e.target.value), paintTree());
  bindCanvas($('ceCanvas'));
  bindCode($('stText'));
  studioLayout();
  holdStudio();
  paintChain();
  paintSide();
  checkChain();
}
// showSide opens the settings for what has to be typed there.
function showSide() {
  if (!studio.on || !studio.hide.r) return;
  studio.hide.r = false;
  if (narrow()) studio.hide.l = true;
  studioLayout();
  if (ce.sel && !studio.tab) revealStage(ce.sel); // the scheme has become narrower
}
function studioLayout() {
  const el = $('studio');
  if (!el) return;
  const { l, r, b, c } = studio.size;
  el.style.cssText = `--l:${l}px;--r:${r}px;--b:${b}px;--c:${c}%`;
  for (const k of ['l', 'r', 'b']) {
    el.classList.toggle('no-' + k, studio.hide[k]);
    el.querySelector(`[data-st-side="${k}"]`)?.setAttribute('aria-pressed', !studio.hide[k]);
  }
  el.classList.toggle('coding', !!studio.tab);
  el.classList.toggle('both', studio.split && !!studio.tab);
  el.querySelector('[data-st-split-view]')?.setAttribute('aria-pressed', studio.split);
  for (const t of el.querySelectorAll('[data-st-low]')) t.setAttribute('aria-selected', !studio.hide.b && t.dataset.stLow === studio.low);
}
// studioSync follows any change of the chain or of what is selected.
function studioSync() {
  if (!studio.on || !$('studio')) return;
  studio.open = studio.open.filter((id) => codeOf(id) != null);
  if (studio.tab && codeOf(studio.tab) == null) studio.tab = '';
  // While code is in front, choosing another stage shows its code. One that
  // has none is shown on the scheme, until the next one with code.
  if (ce.sel && ce.sel !== idOf(studio.tab) && codeOf(ce.sel) != null && (studio.tab || studio.follow)) return openCode(ce.sel);
  if (studio.tab && !studio.split && ce.sel && codeOf(ce.sel) == null) {
    leaveCode();
    studio.tab = '';
    studio.follow = true;
    studioLayout();
    revealStage(ce.sel);
  }
  studioLayout();
  paintTree();
  paintTabs();
  paintCode();
  paintLow();
}
// chainMoved follows the picture: the scale and the small map.
function chainMoved() {
  if (!studio.on || !$('stMini')) return;
  $('stScale').textContent = Math.round(canvasK * 100) + '%';
  const c = $('ceCanvas'),
    g = c.querySelector('.graph'),
    list = ce.doc.stages;
  const all = g && list.length;
  const w = all ? Math.max(...list.map((s) => s.x)) + NW + 30 : 1,
    h = all ? Math.max(...list.map((s) => s.y)) + NH + 30 : 1;
  const show = all && c.clientHeight > 320 && (w * canvasK > c.clientWidth || h * canvasK > c.clientHeight);
  $('stMini').hidden = !show;
  if (!show) return;
  const k = Math.min(150 / w, 90 / h);
  const x = (c.scrollLeft - g.clientLeft) / canvasK,
    y = (c.scrollTop - g.clientTop) / canvasK;
  put($('stMini'), `<svg width="${Math.round(w * k)}" height="${Math.round(h * k)}" viewBox="0 0 ${w} ${h}" data-k="${k}">${list.map((s) => `<rect class="${chosen().includes(s.id) ? 'sel' : ''} ${ce.bad?.has(s.id) ? 'bad' : ''}" x="${s.x}" y="${s.y}" width="${NW}" height="${NH}" rx="12"/>`).join('')}<rect class="view" x="${x}" y="${y}" width="${c.clientWidth / canvasK}" height="${c.clientHeight / canvasK}"/></svg>`, true);
}
document.addEventListener('scroll', (e) => e.target.id === 'ceCanvas' && chainMoved(), true);
document.addEventListener('pointerdown', (e) => {
  const map = e.target.closest?.('#stMini');
  if (!map || e.button) return;
  e.preventDefault();
  const go = (ev) => {
    const svg = map.querySelector('svg'),
      r = svg.getBoundingClientRect(),
      k = +svg.dataset.k,
      c = $('ceCanvas');
    roomy(c);
    const g = c.querySelector('.graph');
    c.scrollTo(((ev.clientX - r.left) / k) * canvasK + g.clientLeft - c.clientWidth / 2, ((ev.clientY - r.top) / k) * canvasK + g.clientTop - c.clientHeight / 2);
  };
  go(e);
  map.setPointerCapture(e.pointerId);
  map.onpointermove = go;
  map.onpointerup = map.onpointercancel = () => (map.onpointermove = null);
});

/* The tree */
// treeRows puts each stage below the first one it follows. A line of stages
// stays on one level; only a fork goes deeper.
function treeRows() {
  const kids = {},
    roots = [];
  for (const s of ce.doc.stages) {
    const up = (s.after || []).map(afterID).find((id) => stageOf(id));
    up ? (kids[up] ||= []).push(s) : roots.push(s);
  }
  const out = [],
    seen = new Set();
  const walk = (s, depth) => {
    if (seen.has(s.id)) return;
    seen.add(s.id);
    out.push([s, depth]);
    const next = kids[s.id] || [];
    for (const n of next) walk(n, depth + (next.length > 1 ? 1 : 0));
  };
  for (const s of roots) walk(s, 0);
  for (const s of ce.doc.stages) walk(s, 0); // a circle has no beginning
  return out;
}
function paintTree() {
  const box = $('stTree');
  if (!box || studio.naming) return;
  const q = studio.find.trim().toLowerCase(),
    state = studioStates().state,
    had = chosen();
  const mark = (text) => {
    const i = q ? text.toLowerCase().indexOf(q) : -1;
    return i < 0 ? esc(text) : `${esc(text.slice(0, i))}<mark>${esc(text.slice(i, i + q.length))}</mark>${esc(text.slice(i + q.length))}`;
  };
  let rows = treeRows(),
    first = true;
  if (q) rows = rows.map(([s]) => [s, 0, docsOf(s).flatMap((k) => codeOf(k).split('\n').flatMap((t, i) => (t.toLowerCase().includes(q) ? [[i + 1, t.trim(), k]] : [])))]).filter(([s, , lines]) => lines.length || (s.name || '').toLowerCase().includes(q) || s.id.toLowerCase().includes(q));
  const stop = had[0] && rows.some(([s]) => s.id === had[0]) ? had[0] : rows[0]?.[0].id;
  put(
    box,
    rows
      .map(([s, depth, lines]) => {
        const k = kindOf(s),
          branch = /\.(yes|no)$/.exec((s.after || []).find((a) => stageOf(afterID(a))) || '')?.[1],
          r = state?.(s);
        const row = `<li role="treeitem" data-key="${esc(s.id)}" data-cetree="${esc(s.id)}" aria-level="${depth + 1}" aria-selected="${had.includes(s.id)}" tabindex="${s.id === stop && first ? 0 : -1}" style="--d:${depth}" class="${ce.bad?.has(s.id) ? 'bad' : ''}">${icon(stageKinds[k][1], 15)}${branch ? `<em>${branch === 'yes' ? 'да' : 'нет'}</em>` : ''}<span class="stName">${mark(s.name || s.id)}</span>${r ? `<i class="stDot ${r.State}" title="${stageStates[r.State]}"></i>` : ''}${ce.bad?.has(s.id) ? '<i class="stDot failed" title="Есть ошибка"></i>' : ''}<small>${docOf(s.id)?.name.split('.')[1] || ''}</small></li>${q ? '' : docRows(s, depth)}`;
        first = first && s.id !== stop;
        return row + (lines || []).slice(0, 6).map(([n, t, k]) => `<li role="treeitem" class="stHit" data-key="${esc(k)}:${n}" data-cehit="${esc(k)}:${n}" aria-level="2" tabindex="-1" title="${esc(docOf(k).name)}"><small>${n}</small><code>${mark(t.slice(0, 160))}</code></li>`).join('');
      })
      .join('') || `<li class="quiet" role="none">${q ? 'Совпадений нет.' : 'Этапы отсутствуют.'}</li>`,
    true,
  );
}
// docRows are the further documents of a stage below it.
function docRows(s, depth) {
  const p = s.task?.program,
    keys = docsOf(s).slice(p?.code == null ? 0 : 1),
    other = (p?.systems || []).filter((x) => x.code == null);
  const row = (key, name, note, ic) => `<li role="treeitem" class="stDoc ${studio.tab === key ? 'on' : ''}" data-key="${esc(key)}" data-cedoc="${esc(key)}" aria-level="${depth + 2}" aria-selected="false" tabindex="-1" style="--d:${depth + 1}">${icon(ic, 14)}<span class="stName">${esc(name)}</span><small>${esc(note)}</small></li>`;
  return [...keys.map((k) => { const d = docOf(k); return row(k, d.os && !d.file ? systems[d.os][0] : d.name, d.os && !d.file ? d.name.split('.')[1] : d.file && d.os ? systems[d.os][0] : '', d.file ? 'file' : systems[d.os][1]); }), ...other.map((x) => row(docKey(s.id, x.os), systems[x.os]?.[0] || x.os, x.image != null ? 'контейнер' : x.profile != null ? 'программа' : 'команда', systems[x.os]?.[1] || 'devices'))].join('');
}
// openDoc opens a document, or the settings of an action without code.
function openDoc(key) {
  if (docOf(key)) return openCode(key, 0, true);
  const [id, os] = key.split('|');
  pick(id);
  systemDialog(id, os);
}
function docMenu(key, at) {
  const [id, os, file] = key.split('|'),
    d = docOf(key);
  popMenu([d && ['open', 'Открыть', 'local'], ...(file ? [['rename', 'Переименовать', 'edit']] : [['settings', 'Настройки действия', 'settings'], d && ['file', 'Добавить файл', 'plus']]), null, ['delete', 'Удалить', 'trash']].filter((x) => x || x === null), at, (k) => {
    if (ce.sel !== id) pick(id);
    if (k === 'open') return openDoc(key);
    if (k === 'rename') return fileDialog(id, os, file);
    if (k === 'file') return fileDialog(id, os);
    if (k === 'settings') return systemDialog(id, os);
    return file ? dropFile(id, os, file) : dropSystem(id, os);
  }, { icon: file ? 'file' : systems[os][1], title: file || systems[os][0], note: stageOf(id).name || id });
}
function goHit(key) {
  const i = key.lastIndexOf(':');
  openCode(key.slice(0, i), +key.slice(i + 1));
}
function renameInTree(id) {
  const li = $('stTree')?.querySelector(`[data-cetree="${CSS.escape(id)}"]`),
    s = stageOf(id);
  if (!li || !s) return;
  studio.naming = true;
  const span = li.querySelector('.stName');
  put(span, `<input value="${esc(s.name || '')}" maxlength="80" aria-label="Название этапа">`, true);
  const box = span.firstChild;
  box.focus();
  box.select();
  let over = false;
  const end = (keep) => {
    if (over) return;
    over = true;
    studio.naming = false;
    const v = box.value.trim();
    if (keep && v && v !== s.name) mark(), (stageOf(id).name = v), touchChain(true);
    else paintTree();
    $('stTree').querySelector(`[data-cetree="${CSS.escape(id)}"]`)?.focus();
  };
  box.onblur = () => end(true);
  box.onkeydown = (e) => {
    e.stopPropagation();
    if (e.key === 'Enter' && !e.isComposing) end(true);
    if (e.key === 'Escape') end(false);
  };
}
document.addEventListener('click', (e) => {
  const row = e.target.closest('[data-cetree]'),
    hit = e.target.closest('[data-cehit]');
  if (hit) return goHit(hit.dataset.cehit);
  const doc = e.target.closest('[data-cedoc]');
  if (doc) return openDoc(doc.dataset.cedoc);
  if (!row || e.target.closest('input')) return;
  const id = row.dataset.cetree;
  if (e.ctrlKey || e.metaKey) return toggleStage(id);
  if (e.shiftKey && chosen().length) {
    const list = treeRows().map(([s]) => s.id),
      [a, b] = [list.indexOf(chosen()[0]), list.indexOf(id)].sort((x, y) => x - y);
    setChosen(list.slice(a, b + 1));
    return paintChain(), paintSide();
  }
  pick(id);
  if (studio.tab && studio.tab !== id && idOf(studio.tab) === id) openCode(id); // from a further file to the code
  if (narrow()) (studio.hide.l = true), studioLayout();
  revealStage(id);
  focusTree(id);
});
document.addEventListener('dblclick', (e) => {
  const row = e.target.closest('[data-cetree]');
  if (row && !e.target.closest('input')) openStage(row.dataset.cetree);
});
document.addEventListener('contextmenu', (e) => {
  const row = e.target.closest?.('[data-cetree], [data-cedoc]');
  if (!row) return;
  e.preventDefault();
  const r = row.getBoundingClientRect(),
    inside = e.clientY >= r.top && e.clientY <= r.bottom && e.clientX >= r.left;
  const at = inside ? { x: e.clientX, y: e.clientY } : { x: r.left + 24, y: r.bottom };
  row.dataset.cedoc ? docMenu(row.dataset.cedoc, at) : stageMenu(row.dataset.cetree, at);
});
const focusTree = (id) => $('stTree')?.querySelector(`[data-cetree="${CSS.escape(id)}"]`)?.focus();
document.addEventListener('keydown', (e) => {
  if (e.target.id === 'stFind') {
    if (e.key === 'Enter' || e.key === 'ArrowDown') {
      const to = $('stTree').querySelector('[data-cehit], [data-cetree]');
      if (!to) return;
      e.preventDefault();
      if (e.key === 'ArrowDown') to.focus();
      else to.dataset.cehit ? goHit(to.dataset.cehit) : pick(to.dataset.cetree);
    } else if (e.key === 'Escape' && studio.find) {
      e.preventDefault();
      e.stopImmediatePropagation();
      e.target.value = studio.find = '';
      paintTree();
    }
    return;
  }
  const row = e.target.closest?.('#stTree [role=treeitem]');
  if (!row || e.ctrlKey || e.metaKey || e.altKey) return;
  const all = [...$('stTree').querySelectorAll('[role=treeitem]')],
    i = all.indexOf(row),
    to = { ArrowDown: all[i + 1], ArrowUp: all[i - 1], Home: all[0], End: all.at(-1) }[e.key];
  if (to) {
    e.preventDefault();
    if (to.dataset.cetree) pick(to.dataset.cetree), revealStage(to.dataset.cetree), focusTree(to.dataset.cetree);
    else to.focus();
  } else if (e.key === 'Enter') {
    e.preventDefault();
    row.dataset.cehit ? goHit(row.dataset.cehit) : row.dataset.cedoc ? openDoc(row.dataset.cedoc) : openStage(row.dataset.cetree);
  }
});

/* The code */
// openCode shows the code of a stage; focus: it was asked for, not followed.
function openCode(id, line, focus) {
  if (codeOf(id) == null) return;
  if (!studio.on) return enterStudio(id), line && goLine(line);
  if (!studio.open.includes(id)) studio.open.push(id);
  leaveCode();
  studio.tab = id;
  studio.follow = false;
  if (narrow() && (focus || line)) studio.hide.l = studio.hide.r = true;
  if (ce.sel !== idOf(id)) setChosen([idOf(id)]), paintChain();
  studioLayout();
  paintSide();
  if (studio.split) revealStage(idOf(id));
  if (line) goLine(line);
  // From the tree the arrows go on; else the code takes the keyboard.
  if (focus || line || !document.activeElement?.closest?.('#stTree')) $('stText').focus({ preventScroll: true });
}
function goLine(n) {
  const t = $('stText'),
    lines = t.value.split('\n'),
    at = lines.slice(0, n - 1).reduce((s, l) => s + l.length + 1, 0);
  t.focus();
  t.setSelectionRange(at, at + (lines[n - 1]?.length || 0));
  t.scrollTop = Math.max(0, n * 20 - t.clientHeight / 2);
  t.scrollLeft = 0;
}
function leaveCode() {
  const t = $('stText');
  if (t?.dataset.id) studio.places[t.dataset.id] = [t.scrollTop, t.scrollLeft, t.selectionStart, t.selectionEnd];
}
function showScheme() {
  leaveCode();
  studio.tab = '';
  studio.follow = false;
  studioSync();
  chainMoved();
  if (ce.sel) revealStage(ce.sel);
}
function closeCode(id) {
  leaveCode();
  const i = studio.open.indexOf(id);
  studio.open = studio.open.filter((x) => x !== id);
  if (studio.tab === id) {
    studio.tab = studio.open[Math.min(i, studio.open.length - 1)] || '';
    if (studio.tab) setChosen([idOf(studio.tab)]), paintChain(), paintSide();
  }
  studioSync();
}
function paintTabs() {
  const tab = (id, text, note) => `<span class="stTab ${studio.tab === id ? 'on' : ''}" data-key="tab-${esc(id)}"><button type="button" role="tab" aria-selected="${studio.tab === id}" data-st-tab="${esc(id)}">${esc(text)}${note ? `<small>${note}</small>` : ''}</button>${id ? `<button type="button" class="ghost icon" data-st-close="${esc(id)}" title="Закрыть" aria-label="Закрыть ${esc(text)}">${icon('close', 13)}</button>` : ''}</span>`;
  put($('stTabs'), tab('', 'Схема') + studio.open.map((k) => { const d = docOf(k), s = stageOf(d.id); return tab(k, s.name || s.id, d.os ? `${systems[d.os][0]}, ${d.name}` : d.name); }).join(''), true);
  $('stTabs').querySelector('.on')?.scrollIntoView({ block: 'nearest', inline: 'nearest' });
}
function paintCode() {
  const t = $('stText'),
    id = studio.tab;
  if (!id) return;
  const code = codeOf(id);
  if (t.dataset.id !== id || t.value !== code) {
    const same = t.dataset.id === id,
      place = same ? [t.scrollTop, t.scrollLeft, t.selectionStart, t.selectionEnd] : studio.places[id] || [0, 0, 0, 0];
    t.dataset.id = id;
    t.value = code;
    t.setSelectionRange(place[2], place[3]);
    drawCode();
    [t.scrollTop, t.scrollLeft] = place;
  } else drawCode();
}
const codeWords = {
  py: 'and as assert async await break class continue def del elif else except False finally for from global if import in is lambda None nonlocal not or pass raise return True try while with yield match case',
  js: 'async await break case catch class const continue default delete do else export extends false finally for function if import in instanceof let new null of return static super switch this throw true try typeof undefined var void while yield',
  ts: 'abstract any as async await boolean break case catch class const continue declare default delete do else enum export extends false finally for from function if implements import in instanceof interface is keyof let namespace never new null number of private protected public readonly return static string super switch this throw true try type typeof undefined unknown var void while yield',
  go: 'break case chan const continue default defer else error fallthrough false for func go goto if import interface map nil package range return select string struct switch true type var int int64 float64 bool byte',
  rb: 'alias and begin break case class def defined do else elsif end ensure false for if in module next nil not or redo require require_relative rescue retry return self super then true undef unless until when while yield puts',
  php: 'abstract and array as break callable case catch class clone const continue declare default do echo else elseif empty extends false final finally fn for foreach function global if implements include instanceof interface isset match namespace new null or print private protected public readonly require require_once return static switch throw trait true try unset use var while yield',
  ps1: 'begin break catch class continue data do dynamicparam else elseif end enum exit filter finally for foreach function if in param process return switch throw trap try until using while',
  sh: 'if then else elif fi for while until do done case esac in function return exit export local set shift echo read test',
};
const codeRules = Object.fromEntries(
  Object.entries(codeWords).map(([k, words]) => {
    const c = ['js', 'ts', 'go', 'php'].includes(k); // comments as in C
    const note = c ? '\\/\\/.*|\\/\\*[^]*?(?:\\*\\/|(?![^]))' : k === 'sh' ? '(?<=^|\\s)#.*' : k === 'ps1' ? '<#[^]*?(?:#>|(?![^]))|(?<![\\w`])#.*' : '#.*';
    const text = k === 'ps1' ? '@"\\n[^]*?(?:\\n"@|(?![^]))|@\'\\n[^]*?(?:\\n\'@|(?![^]))|"(?:`[^]|[^"`])*"?|\'[^\']*\'?' : (k === 'py' ? '"""[^]*?(?:"""|(?![^]))|\'\'\'[^]*?(?:\'\'\'|(?![^]))|' : ['js', 'ts', 'go'].includes(k) ? '`(?:\\\\.|[^`\\\\])*`?|' : '') + '"(?:\\\\.|[^"\\\\\\n])*"?|\'(?:\\\\.|[^\'\\\\\\n])*\'?';
    return [k, new RegExp(`(${note})|(${text})|\\b(${words.split(' ').join('|')})\\b|\\b(\\d+(?:\\.\\d+)?)\\b`, k === 'ps1' ? 'gim' : 'gm')];
  }),
);
// colored marks up a program, every line whole in itself. A very long one
// stays plain: typing must not lag.
function colored(code, lang) {
  if (code.length > 200000) return esc(code);
  let out = '',
    at = 0;
  for (const m of code.matchAll(codeRules[lang] || codeRules.py)) {
    const tag = `<i class="${m[1] ? 'n' : m[2] ? 's' : m[3] ? 'k' : 'd'}">`;
    out += esc(code.slice(at, m.index)) + tag + esc(m[0]).replaceAll('\n', `</i>\n${tag}`) + '</i>';
    at = m.index + m[0].length;
  }
  return out + esc(code.slice(at));
}
function drawCode() {
  const t = $('stText'),
    d = docOf(t.dataset.id);
  if (!d) return;
  studio.lines = (d.lang ? colored(t.value, d.lang) : esc(t.value)).split('\n');
  studio.drawn = '';
  const n = studio.lines.length;
  if ($('stLines').childElementCount !== n) put($('stLines'), Array.from({ length: n }, (_, i) => `<span>${i + 1}</span>`).join(''), true);
  followCode();
}
function followCode() {
  const t = $('stText');
  if (!t?.dataset.id) return;
  $('stLines').scrollTop = t.scrollTop;
  // Only the lines in sight and some around them are drawn.
  const first = Math.max(0, Math.floor(t.scrollTop / 200) * 10 - 20),
    last = first + Math.ceil((t.clientHeight || 600) / 200) * 10 + 60;
  if (studio.drawn !== `${first}-${last}`) put($('stPaint'), studio.lines.slice(first, last).join('\n') + '\n', true);
  studio.drawn = `${first}-${last}`;
  $('stPaint').style.transform = `translate(${-t.scrollLeft}px,${first * 20 - t.scrollTop}px)`;
}
function bindCode(t) {
  delete t.dataset.id;
  t.onscroll = followCode;
  new ResizeObserver(followCode).observe(t);
  t.oninput = () => {
    const d = docOf(t.dataset.id);
    if (!d) return;
    if (ce.editing !== t.dataset.id + 'code' || Date.now() - ce.editedAt > 3000) mark();
    ce.editing = t.dataset.id + 'code';
    ce.editedAt = Date.now();
    d.set(t.value);
    drawCode();
    saveChainDraft();
    clearTimeout(ce.timer);
    ce.timer = setTimeout(checkChain, 700);
  };
}
// Keys of a program: in the studio and in the field on the page. Changes go
// through the browser, so its own undo knows them.
document.addEventListener('keydown', (e) => {
  const t = e.target;
  if (!t.matches?.('#stText, #ceSide textarea[data-s="code"]') || e.isComposing) return;
  const type = (text) => document.execCommand('insertText', false, text) || (t.setRangeText(text, t.selectionStart, t.selectionEnd, 'end'), t.dispatchEvent(new Event('input', { bubbles: true })));
  const v = t.value,
    a = t.selectionStart,
    b = t.selectionEnd,
    from = v.lastIndexOf('\n', a - 1) + 1,
    ends = v.indexOf('\n', b > a && v[b - 1] === '\n' ? b - 1 : b),
    to = ends < 0 ? v.length : ends;
  // lines replaces the lines of the selection and keeps them selected.
  const lines = (f) => {
    const old = v.slice(from, to),
      next = old.split('\n').map(f).join('\n');
    if (next === old) return;
    t.setSelectionRange(from, to);
    type(next);
    a === b ? t.setSelectionRange(Math.max(from, a + next.length - old.length), Math.max(from, a + next.length - old.length)) : t.setSelectionRange(from, from + next.length);
  };
  const lang = docOf(t.dataset.id || ce.sel)?.lang || 'py';
  if (e.key === 'Tab' && !e.ctrlKey && !e.altKey && !e.metaKey) {
    e.preventDefault();
    if (e.shiftKey) return lines((l) => l.replace(/^( {1,4}|\t)/, ''));
    if (v.slice(a, b).includes('\n')) return lines((l) => (l ? '    ' + l : l));
    return type(' '.repeat(4 - ((a - from) % 4)));
  }
  if (e.key === 'Enter' && !e.ctrlKey && !e.metaKey && !e.altKey && !e.shiftKey) {
    e.preventDefault();
    const line = v.slice(from, a),
      pad = /^[ \t]*/.exec(line)[0];
    return type('\n' + pad + (/(:|\{|\(|\[)\s*$/.test(line.replace(/#.*/, '')) ? '    ' : ''));
  }
  if (e.code === 'Slash' && (e.ctrlKey || e.metaKey)) {
    e.preventDefault();
    const sign = ['js', 'ts', 'go', 'php'].includes(lang) ? '//' : '#',
      all = v.slice(from, to).split('\n').filter((l) => l.trim());
    const off = all.length && all.every((l) => l.trimStart().startsWith(sign));
    return lines((l) => (!l.trim() ? l : off ? l.replace(new RegExp(`^(\\s*)${sign} ?`), '$1') : l.replace(/^(\s*)/, `$1${sign} `)));
  }
  if (e.key === 'Escape' && t.id === 'stText') {
    // The way out for the keyboard: Tab belongs to the program.
    e.preventDefault();
    e.stopImmediatePropagation();
    $('stTabs').querySelector('[aria-selected=true]')?.focus();
  }
});

/* The panel below and a run */
function paintLow() {
  const n = ce.errors || 0,
    params = ce.doc.params?.length || 0;
  const tab = (k, text) => `<button type="button" role="tab" aria-selected="${studio.low === k && !studio.hide.b}" data-st-low="${k}">${text}</button>`;
  put($('stLowTabs'), tab('errors', `Проблемы${n ? ` <b class="stCount">${n}</b>` : ''}`) + tab('params', `Параметры запуска${params ? `: ${params}` : ''}`) + (studio.run ? tab('run', 'Выполнение') : ''), true);
  for (const p of document.querySelectorAll('[data-st-pane]')) p.hidden = p.dataset.stPane !== studio.low;
  $('stClean').hidden = !!n || !ce.doc.stages.length;
  $('stNoParams').hidden = !!params;
  if (studio.run) paintStudioRun();
}
// studioTrouble opens the panel where a refusal is explained.
function studioTrouble(params) {
  if (!studio.on) return;
  studio.low = params ? 'params' : 'errors';
  studio.hide.b = false;
  studioSync();
}
function studioRun(id) {
  studio.run = { id, detail: null };
  studio.low = 'run';
  studio.hide.b = false;
  studioSync();
  followRun(studio.run);
}
async function followRun(r) {
  while (studio.run === r && studio.on) {
    try {
      r.detail = await work('chain', { ID: r.id });
      r.error = '';
    } catch (err) {
      r.error = err.message;
    }
    if (studio.run !== r || !studio.on) return;
    paintChain();
    paintTree();
    if (r.detail?.Graph.some((g) => asked(g) && r.asked !== g.ID + g.Attempt) && !document.activeElement?.closest('#stText')) {
      const g = r.detail.Graph.find(asked); // once for a question
      r.asked = g.ID + g.Attempt;
      pick(g.ID);
    }
    paintStudioRun();
    if (r.detail && r.detail.State !== 'running') return;
    await new Promise((ok) => setTimeout(ok, 1200));
  }
}
// studioStates shows the last run on the scheme.
function studioStates() {
  const g = studio.on && studio.run?.detail?.Graph;
  if (!g) return {};
  return {
    state: (s) => g.find((x) => x.ID === s.id),
    note: (s, r) => asked(r) ? '<span class="state pending">Ожидает решения</span>' : `<span class="state ${{ done: 'done', failed: 'failed', running: 'running', skipped: 'cancelled', cancelled: 'cancelled' }[r.State] || 'pending'}">${stageStates[r.State]}</span>${r.Finished && r.Started ? ' ' + span(r.Finished - r.Started) : ''}`,
  };
}
// errorPlace finds the document and the line an error names. Python tells the
// place last, the others first.
function errorPlace(s, text) {
  const found = [];
  for (const key of docsOf(s)) {
    const d = docOf(key),
      name = d.name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&').replace(/\//g, '[\\\\/]');
    for (const m of text.matchAll(new RegExp(`([^\\s"'(]*)${name}(?:", line |:(?: line)? ?| on line )(\\d+)`, 'g')))
      if (/_on[\\/](\w+)[\\/]/.exec(m[1])?.[1] == (d.os || undefined) && +m[2] <= d.text.split('\n').length) found.push([m.index, key, +m[2], d.lang]);
  }
  found.sort((a, b) => a[0] - b[0]);
  return found.at(found[0]?.[3] === 'py' ? -1 : 0)?.slice(1, 3);
}
function paintStudioRun() {
  const r = studio.run,
    d = r?.detail,
    box = $('stRun');
  if (!box) return;
  if (!d) return put(box, r?.error ? `<p class="error">${esc(r.error)}</p>` : loading, true);
  const live = d.State === 'running',
    sel = d.Graph.find((g) => g.ID === ce.sel) || d.Graph.find(asked) || d.Graph.find((g) => g.State === 'failed') || d.Graph.filter((g) => g.Output).at(-1);
  // Where the program itself says it broke: the last of its own lines.
  const hit = sel?.State === 'failed' && stageOf(sel.ID) && errorPlace(stageOf(sel.ID), `${sel.Error}\n${sel.Output || ''}`);
  put(
    box,
    `<div class="stRunHead"><span class="state ${d.State}">${chainStates[d.State]}</span><span class="muted">${d.Graph.filter((g) => !['waiting', 'running'].includes(g.State)).length} из ${d.Graph.length}</span>${live ? `<button type="button" class="ghost" data-st-run="stop" title="Остановить" aria-label="Остановить">${icon('stop', 15)}<span>Остановить</span></button>` : ''}<button type="button" class="ghost" data-st-run="page" title="Страница запуска" aria-label="Страница запуска">${icon('external', 15)}<span>Страница запуска</span></button><button type="button" class="ghost" data-st-run="clear">Скрыть</button></div>
<div class="stRunBody"><ul>${d.Graph.map((g) => `<li><button type="button" class="${sel?.ID === g.ID ? 'on' : ''}" data-cesel="${esc(g.ID)}"><i class="stDot ${g.State}"></i><span>${esc(g.Title || g.ID)}</span><small>${asked(g) ? 'Ожидает решения' : g.Finished && g.Started ? span(g.Finished - g.Started) : stageStates[g.State]}</small></button></li>`).join('')}</ul><div class="stOut">${hit ? `<button type="button" class="ghost" data-cehit="${esc(hit[0])}:${hit[1]}">${icon('local', 15)}Перейти к строке ${hit[1]}${docsOf(stageOf(sel.ID)).length > 1 ? ` файла ${esc(docOf(hit[0]).name)}` : ''}</button>` : ''}${sel && asked(sel) ? askForm(sel, r.id) : ''}${sel?.Chain ? `<a class="button" href="#jobs/chains/${sel.Chain}">${icon('share', 15)}Вложенная цепочка</a>` : ''}${sel ? `${sel.Error ? `<pre class="bad">${esc(sel.Error)}</pre>` : ''}${sel.Kind === 'confirm' && sel.State === 'done' ? `<p class="quiet">${sel.Branch === 'yes' ? 'Выполнение подтверждено' : 'Выполнение отклонено'}${sel.By ? `: ${esc(sel.By)}` : ''}</p>` : ''}${sel.Output && !bare(sel) ? `<pre>${esc(sel.Output.slice(0, 20000))}</pre>` : sel.Error || asked(sel) || bare(sel) ? '' : `<p class="quiet">${sel.State === 'done' ? 'Вывод отсутствует.' : stageStates[sel.State]}</p>`}` : '<p class="quiet">Вывод появится после завершения этапа.</p>'}</div></div>`,
  );
}
function studioMore(b) {
  popMenu(
    [
      ...(narrow() ? [['save', 'Сохранить шаблон', 'copy'], ['redo', 'Вернуть', 'redo'], null] : []),
      ['params', 'Параметры цепочки', 'settings'],
      ['schedule', 'Запускать по расписанию', 'clock'],
      ['yaml', 'Описание в YAML', 'logs'],
      null,
      ['tidy', 'Выровнять схему', 'overview'],
      ['demo', 'Загрузить пример', 'copy'],
      ['keys', 'Сочетания клавиш', 'help'],
      null,
      ['new', 'Очистить схему', 'trash'],
    ],
    b,
    (k) => (k === 'keys' ? studioKeys() : chainAct(k)),
  );
}
function studioKeys() {
  const rows = [
    ['Ctrl+Enter', 'Запустить'], ['Ctrl+Shift+Enter', 'Выполнить только выбранный этап'], ['Ctrl+S', 'Сохранить шаблон'], ['Ctrl+Z, Ctrl+Shift+Z', 'Отменить, вернуть'], ['Ctrl+F', 'Поиск по этапам и коду'],
    ['Ctrl+C, Ctrl+V, Ctrl+D', 'Копировать, вставить, дублировать'], ['Ctrl+A', 'Выделить все этапы'], ['Shift + нажатие или рамка', 'Выбрать несколько этапов'],
    ['Enter, двойное нажатие', 'Открыть код или настройки'], ['F2', 'Переименовать этап'], ['Delete', 'Удалить'], ['Колесо, + и −', 'Масштаб'], ['0', 'Показать схему целиком'], ['Ctrl+/', 'Закомментировать строки кода'], ['Escape', 'Снять выделение, выйти'],
  ];
  modal('Сочетания клавиш', `<dl class="facts stKeys">${rows.map(([k, t]) => `<dt>${k.split(', ').map((x) => `<kbd>${x}</kbd>`).join(' ')}</dt><dd>${t}</dd>`).join('')}</dl>`);
}
document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-st-tab], [data-st-close], [data-st-low], [data-st-side], [data-st-split-view], [data-st-run]');
  if (!b) return;
  const d = b.dataset;
  if (d.stTab != null) return d.stTab ? openCode(d.stTab) : showScheme();
  if (d.stClose) return closeCode(d.stClose);
  if (d.stLow) {
    // The open tab folds the panel, as a second press does everywhere.
    studio.hide.b = studio.low === d.stLow && !studio.hide.b;
    studio.low = d.stLow;
    studioLayout();
    paintLow();
    return saveStudio();
  }
  if (d.stSide) {
    studio.hide[d.stSide] = !studio.hide[d.stSide];
    if (narrow() && !studio.hide[d.stSide] && d.stSide !== 'b') studio.hide[d.stSide === 'l' ? 'r' : 'l'] = true;
    studioLayout();
    chainMoved();
    return saveStudio();
  }
  if (d.stSplitView != null) {
    studio.split = !studio.split;
    if (studio.split && !studio.tab) {
      const id = codeOf(ce.sel) != null ? ce.sel : studio.open[0] || ce.doc.stages.find((s) => codeOf(s.id) != null)?.id;
      if (id) openCode(id);
    }
    studioLayout();
    chainMoved();
    if (studio.split && ce.sel) revealStage(ce.sel);
    return saveStudio();
  }
  if (d.stRun === 'page') return go('jobs/chains/' + studio.run.id);
  if (d.stRun === 'clear') {
    studio.run = null;
    studio.low = 'errors';
    paintChain();
    return studioSync();
  }
  if (d.stRun === 'stop') {
    b.disabled = true;
    await work('chain-cancel', { ID: studio.run.id }).catch(fail);
  }
});
// The middle button closes a tab, as in a browser.
document.addEventListener('auxclick', (e) => {
  const tab = e.button === 1 && e.target.closest?.('.stTab')?.querySelector('[data-st-close]');
  if (tab) e.preventDefault(), closeCode(tab.dataset.stClose);
});

/* Sizes of the panels */
const sizeLimits = { l: [180, 520], r: [260, 620], b: [90, 560], c: [20, 80] };
function resizeStudio(k, v) {
  studio.size[k] = Math.round(Math.min(sizeLimits[k][1], Math.max(sizeLimits[k][0], v)));
  studioLayout();
  chainMoved();
}
document.addEventListener('pointerdown', (e) => {
  const el = e.target.closest?.('[data-st-split]');
  if (!el || e.button) return;
  e.preventDefault();
  const k = el.dataset.stSplit,
    from = studio.size[k],
    docs = document.querySelector('.stDocs').clientHeight || 1;
  el.setPointerCapture(e.pointerId);
  el.classList.add('on');
  el.onpointermove = (ev) => resizeStudio(k, from + { l: ev.clientX - e.clientX, r: e.clientX - ev.clientX, b: e.clientY - ev.clientY, c: ((e.clientY - ev.clientY) / docs) * 100 }[k]);
  el.onpointerup = el.onpointercancel = () => {
    el.onpointermove = null;
    el.classList.remove('on');
    saveStudio();
  };
});
document.addEventListener('dblclick', (e) => {
  const k = e.target.closest?.('[data-st-split]')?.dataset.stSplit;
  if (k) resizeStudio(k, { l: 270, r: 340, b: 200, c: 55 }[k]), saveStudio();
});
document.addEventListener('keydown', (e) => {
  const k = e.target.closest?.('[data-st-split]')?.dataset.stSplit;
  if (!k) return;
  const by = { l: { ArrowLeft: -1, ArrowRight: 1 }, r: { ArrowLeft: 1, ArrowRight: -1 }, b: { ArrowUp: 1, ArrowDown: -1 }, c: { ArrowUp: 1, ArrowDown: -1 } }[k][e.key];
  if (!by) return;
  e.preventDefault();
  resizeStudio(k, studio.size[k] + by * (k === 'c' ? 5 : 20));
  saveStudio();
});

/* Keys of the editor. By their place, so that any layout will do. */
document.addEventListener('keydown', (e) => {
  if (!ce || !$('ceCanvas') || e.defaultPrevented || document.querySelector('dialog[open], .fsmenu')) return;
  const main = e.ctrlKey || e.metaKey,
    t = e.target,
    typing = t.matches?.('textarea, select, input:not([type=checkbox], [type=radio])'),
    near = studio.on || t.closest?.('#ceCanvas');
  const act = (f) => (e.preventDefault(), Promise.resolve(f()).catch((err) => $('ceError') && ($('ceError').textContent = err.message)));
  if (studio.on && main && e.shiftKey && e.key === 'Enter' && ce.sel) return act(() => runOnly(ce.sel).catch((err) => { studioTrouble(false); throw err; }));
  if (studio.on && main && e.key === 'Enter') return act(() => document.querySelector('#studio [data-ce=run]').click());
  if (studio.on && main && e.code === 'KeyS') return act(() => document.querySelector('#studio [data-ce=save]').click());
  if (studio.on && main && e.code === 'KeyF') {
    const text = typing && t.selectionStart !== t.selectionEnd ? t.value.slice(t.selectionStart, t.selectionEnd) : '';
    return act(() => {
      if (studio.hide.l) (studio.hide.l = false), studioLayout();
      if (text && !text.includes('\n')) ($('stFind').value = studio.find = text), paintTree();
      $('stFind').focus();
      $('stFind').select();
    });
  }
  if (typing) return;
  if (main && e.code === 'KeyZ') return act(() => stepBack(e.shiftKey));
  if (main && e.code === 'KeyY') return act(() => stepBack(true));
  if (!near) return;
  if (main && e.code === 'KeyA') return act(pickAll);
  if (main && e.code === 'KeyD') return act(() => chainAct('dup'));
  if (main && e.code === 'KeyC' && !String(getSelection())) return act(copyStages);
  if (main && e.code === 'KeyV') return act(pasteStages);
  if (main || e.altKey) return;
  if (e.key === 'Delete' || (onMac && e.key === 'Backspace')) return act(() => dropStages(chosen()));
  if (e.key === '+' || e.key === '=') return act(() => zoomChain(canvasK * 1.25));
  if (e.key === '-') return act(() => zoomChain(canvasK * 0.8));
  if (e.key === '0') return act(fitChain);
  if (e.key === 'F2' && ce.sel) return act(() => (studio.on && !studio.hide.l ? renameInTree(ce.sel) : (showSide(), $('ceSide').querySelector('[data-s=name]')?.focus())));
  if (e.key === 'Escape') return act(() => (chosen().length ? pick('') : studio.on && leaveStudio()));
});
