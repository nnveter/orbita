/* Descriptions of work: templates, their questions, secrets, the text editor
   and everything that starts by itself. All of it speaks to POST /work. */

class SpecError extends Error {
  constructor(list, text) {
    super(text || list.map((e) => e.Text).join('\n'));
    this.list = list;
  }
}
// work calls one action of the server; mistakes keep their fields and lines.
async function work(Action, props = {}, slow = 60000) {
  const current = key;
  let res;
  try {
    res = await fetch('/work', { method: 'POST', headers: { Authorization: 'Bearer ' + current, 'Content-Type': 'application/json' }, body: JSON.stringify({ Action, ...props }), signal: AbortSignal.timeout(slow) });
  } catch {
    throw Error('Main не отвечает. Проверьте сетевое подключение.');
  }
  if (current !== key) throw Error('Сеанс завершён');
  if (res.status === 422) {
    const e = await res.json();
    throw new SpecError(e.Errors, e.Text);
  }
  if (!res.ok) {
    const err = await refusalOf(res, 500);
    err.field = res.headers.get('X-Orbita-Field') || '';
    throw err;
  }
  return res.json();
}
const requestID = () => crypto.randomUUID?.() || Date.now() + '-' + Math.random().toString(36).slice(2);
const isPh = (v) => typeof v === 'string' && v.includes('${{');
function saveText(name, text, type = 'text/plain') {
  const a = document.createElement('a');
  a.href = URL.createObjectURL(new Blob([text], { type: type + ';charset=utf-8' }));
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 2000);
}
const fileSafe = (s) => (s || 'задача').replace(/[\\/:*?"<>|\s]+/g, '-').slice(0, 60);
const ownCode = () => role !== 'tenant' || !!data.Account?.Quota?.Programs;
const errText = (e) => (e.Line ? `строка ${e.Line}: ` : '') + e.Text;

/* Secrets */
let secretList = [];
const loadSecrets = async () => (secretList = await work('secrets'));
const secretOptions = (cur) => `<option value="">Выберите секрет</option>${secretList.map((s) => opt(s.Name, s.Name, cur)).join('')}${cur && !isPh(cur) && !secretList.some((s) => s.Name === cur) ? opt(cur, cur + ' (не найден)', cur) : ''}${isPh(cur) ? opt(cur, cur, cur) : ''}`;
function secretDialog(s, done) {
  const users = data.Hosting?.Tenants || [];
  formModal(
    s ? 'Секрет ' + s.Name : 'Новый секрет',
    `<form class="grid"><label>Имя<input id="seName" value="${esc(s?.Name || '')}" maxlength="64" required autocomplete="off" spellcheck="false" placeholder="Например: github-token"></label>
<label>${titled(s ? 'Новое значение' : 'Значение', 'Сохранённое значение повторно не отображается и передаётся только задачам на доверенных устройствах.')}<textarea id="seValue" rows="3" ${s ? '' : 'required'} autocomplete="off" spellcheck="false" placeholder="${s ? 'Пустое поле сохраняет прежнее значение' : ''}"></textarea></label>
<label>Примечание<input id="seNote" value="${esc(s?.Note || '')}" maxlength="300"></label>
${users.length ? `<fieldset class="plain"><legend>Пользователи с правом использования без просмотра значения</legend>${[['*', 'Все пользователи'], ...users.map((u) => [u.ID, u.Name])].map(([id, t]) => `<label class="check"><input type="checkbox" name="seUser" value="${esc(id)}" ${s?.Users?.includes(id) ? 'checked' : ''}>${esc(t)}</label>`).join('')}</fieldset>` : ''}
<div class="actions"><button class="primary">Сохранить</button></div></form>`,
    async () => {
      const Users = [...document.querySelectorAll('[name=seUser]:checked')].map((x) => x.value);
      await work('secret-save', { ID: s?.ID || '', Secret: { Name: $('seName').value.trim(), Value: $('seValue').value, Note: $('seNote').value, Users: users.length ? Users : s?.Users || [] } });
      await loadSecrets();
      closeLayer($('modal'));
      toast('Секрет сохранён');
      done?.($('seName')?.value.trim());
    },
  );
}

/* Questions of a template */
const paramTypes = { string: 'Строка', number: 'Число', range: 'Диапазон', list: 'Список', switch: 'Переключатель', file: 'Файл', folder: 'Папка', secret: 'Секрет' };
// paramForm draws the questions; readParams collects the answers. With events
// an answer may also be a value of the event.
function paramForm(params, values = {}, events) {
  if (!params?.length) return '<p class="hint">Параметры отсутствуют. Шаблон готов к запуску.</p>';
  // Additional questions fold away; the numbers of the fields stay their own.
  const shown = params.map((p, i) => [p, i]),
    main = shown.filter(([p]) => !p.more),
    more = shown.filter(([p]) => p.more);
  const field = ([p, i]) => paramField(p, i, values, events);
  // Check boxes stand together: between the fields they break the rows.
  const group = (list) => {
    const flags = list.filter(([p]) => p.type === 'switch' && !(events && isPh(values[p.name] ?? p.default ?? '')));
    return list.filter((x) => !flags.includes(x)).map(field).join('') + (flags.length ? `<div class="wideField switches">${flags.map(field).join('')}</div>` : '');
  };
  return group(main) + (more.length ? `<details class="more wideField"><summary>Дополнительные параметры</summary><div class="grid paramGrid">${group(more)}</div></details>` : '');
}
function paramField(p, i, values, events) {
      const id = 'pm' + i,
        v = values[p.name] ?? p.default ?? '',
        title = `${esc(p.title || p.name)}${p.required ? ' <span class="req" title="Обязательно">*</span>' : ''}`,
        hint = note(esc(p.hint || '')),
        lim = `${p.min != null ? `min="${p.min}"` : ''} ${p.max != null ? `max="${p.max}"` : ''} step="${p.step || (p.integer ? 1 : 'any')}"`,
        attrs = `id="${id}" data-param="${esc(p.name)}" data-type="${p.type || 'string'}" ${p.required ? 'required' : ''}`;
      let field;
      if (events && isPh(v)) field = `<input ${attrs} data-type="string" value="${esc(v)}">`;
      else if (p.type === 'switch') return `<div class="pfield switchField"><label class="check"><input type="checkbox" ${attrs} ${v === true || v === 'true' ? 'checked' : ''}>${title}</label>${folds(esc(p.hint || '')) ? tip(esc(p.hint)) : ''}${hint}<small class="fieldErr" id="${id}E"></small></div>`;
      else if (p.type === 'number') field = `<input type="number" inputmode="decimal" ${attrs} ${lim} value="${esc(v)}">`;
      else if (p.type === 'range') field = `<span class="cols rangeIn" ${attrs}>${[['from', 'от'], ['to', 'до'], ['step', 'шаг']].map(([k, t]) => `<span class="unitInput"><input type="number" step="any" data-r="${k}" value="${esc(v?.[k] ?? (k === 'step' ? 1 : ''))}" aria-label="${esc(p.title || p.name)}, ${t}"><span>${t}</span></span>`).join('')}</span>`;
      else if (p.options?.length) field = `<select ${attrs}>${p.required || p.default != null ? '' : '<option value="">—</option>'}${p.options.map((o, k) => opt(o, p.labels?.[k] || o, v)).join('')}</select>`;
      else if (p.type === 'list') field = `<textarea rows="3" ${attrs} placeholder="По одному значению в строке">${esc(Array.isArray(v) ? v.join('\n') : v)}</textarea>`;
      else if (p.type === 'file' || p.type === 'folder') field = `<span class="pickField"><input type="hidden" ${attrs} value="${esc(v)}"><button type="button" data-pickfor="${id}" data-folders="${p.type === 'folder' ? 1 : 0}">${icon(p.type === 'folder' ? 'folder' : 'file', 16)}<span>${esc(storeTitle(v) || (p.type === 'folder' ? 'Выбрать папку' : 'Выбрать файл'))}</span></button>${v && !p.required ? `<button type="button" class="ghost icon" data-pickclear="${id}" aria-label="Очистить">${icon('close', 14)}</button>` : ''}</span>`;
      else if (p.type === 'secret') field = `<span class="pickField"><select ${attrs}>${secretOptions(v)}</select><button type="button" class="ghost" data-newsecret="${id}">Создать</button></span>`;
      else field = `<input ${attrs} value="${esc(v)}" ${p.max ? `maxlength="${p.max}"` : ''} autocomplete="off">`;
      const extra = events ? `<select class="eventPick" data-eventfor="${id}" aria-label="Подставить из события"><option value="">Из события…</option>${events.map(([k, t]) => `<option value="\${{ ${k} }}">${t}</option>`).join('')}</select>` : '';
      return `<div class="pfield">${label(title, esc(p.hint || ''), id)}${extra ? `<div class="withEvent">${field}${extra}</div>` : field}${hint}<small class="fieldErr" id="${id}E" role="alert"></small></div>`;
}
// paramText is an answer in the words of its question.
const paramText = (p, v) => (p?.type === 'switch' ? (v === true || v === 'true' ? 'Да' : 'Нет') : p?.labels?.[p.options.indexOf(String(v))] || storeTitle(v) || (typeof v === 'object' ? JSON.stringify(v) : String(v)));
const storeTitle = (id) => {
  if (!id) return '';
  if (isPh(id)) return id;
  if (String(id).startsWith('folder:')) return id.slice(7) || 'Всё хранилище';
  return storedItem(id)?.Name || id;
};
function readParams(box) {
  const out = {};
  for (const el of box.querySelectorAll('[data-param]')) {
    const name = el.dataset.param,
      t = el.dataset.type;
    if (t === 'switch') out[name] = el.checked;
    else if (t === 'range') {
      const r = {};
      for (const x of el.querySelectorAll('[data-r]')) if (x.value !== '') r[x.dataset.r] = +x.value;
      if (Object.keys(r).length) out[name] = r;
    } else if (el.value === '') continue;
    else if (t === 'number') out[name] = +el.value;
    else if (t === 'list' && el.tagName === 'TEXTAREA') out[name] = el.value.split(/\r?\n/).map((x) => x.trim()).filter(Boolean);
    else out[name] = el.value;
  }
  return out;
}
// showParamErrors puts mistakes next to their questions and returns the rest.
function showParamErrors(box, list) {
  for (const e of box.querySelectorAll('.fieldErr')) e.textContent = '';
  const left = [];
  let first;
  for (const e of list) {
    const el = e.Field?.startsWith('params.') && box.querySelector(`[data-param="${CSS.escape(e.Field.slice(7))}"]`);
    if (!el) left.push(e);
    else {
      $(el.id + 'E').textContent = e.Text;
      first ||= el;
    }
  }
  first?.focus?.();
  return left;
}
// pickStored chooses one file or folder of the storage.
function pickStored(folders, title, done) {
  modal(title, `<div class="picker"><input type="search" id="psQ" placeholder="Найти" aria-label="Найти" autocomplete="off"><div class="pickList" id="psList"></div></div>`);
  itemSearch($('psQ'), $('psList'), folders, pickItemRow, 'Ничего не найдено. <a href="#storage">Открыть хранилище</a>');
  $('psList').onclick = (e) => {
    const b = e.target.closest('[data-ps]');
    if (b) done(b.dataset.ps), closeLayer($('modal'));
  };
  $('psQ').focus();
}
const pickItemRow = (x) => `<button type="button" class="pickRow" data-ps="${esc(x.ID)}">${icon(x.folder ? 'folder' : 'file', 16)}<span>${esc(x.Name)}</span><small>${itemNote(x)}</small></button>`;
document.addEventListener('click', (e) => {
  const b = e.target.closest('[data-pickfor],[data-pickclear],[data-newsecret]');
  if (!b) return;
  if (b.dataset.pickfor) {
    // The choice opens over a dialog too: the value goes back by the id.
    const input = $(b.dataset.pickfor);
    pickOver(b.dataset.folders === '1', b.dataset.folders === '1' ? 'Папка хранилища' : 'Файл хранилища', (id) => {
      input.value = id;
      b.lastElementChild.textContent = storeTitle(id);
      input.dispatchEvent(new Event('change', { bubbles: true }));
    });
  } else if (b.dataset.pickclear) {
    const input = $(b.dataset.pickclear);
    input.value = '';
    b.previousElementSibling.lastElementChild.textContent = 'Выбрать';
    input.dispatchEvent(new Event('change', { bubbles: true }));
  } else {
    const sel = $(b.dataset.newsecret);
    secretOver((name) => {
      put(sel, secretOptions(name), true);
      sel.dispatchEvent(new Event('change', { bubbles: true }));
    });
  }
});
document.addEventListener('change', (e) => {
  const s = e.target.closest?.('[data-eventfor]');
  if (!s || !s.value) return;
  const old = $(s.dataset.eventfor);
  const box = document.createElement('input');
  Object.assign(box, { id: old.id, value: s.value });
  box.dataset.param = old.dataset.param;
  box.dataset.type = 'string';
  (old.closest('.pickField, .rangeIn') || old).replaceWith(box);
  s.value = '';
});
// over opens a small second dialog on top of the current one.
function over(title, html) {
  const d = document.createElement('dialog');
  d.className = 'modal';
  put(d, `<header><h2>${esc(title)}</h2><button class="ghost icon close" aria-label="Закрыть">${icon('close')}</button></header><div class="body">${html}</div><p class="error" role="alert"></p>`, true);
  document.body.append(d);
  d.querySelector('.close').onclick = () => d.close();
  d.addEventListener('close', () => d.remove());
  d.addEventListener('click', (e) => e.target === d && d.close());
  d.showModal();
  return d;
}
function pickOver(folders, title, done) {
  if (!$('modal').open) return pickStored(folders, title, done);
  const d = over(title, '<div class="picker"><input type="search" placeholder="Найти" aria-label="Найти"><div class="pickList"></div></div>');
  const box = d.querySelector('.pickList');
  itemSearch(d.querySelector('input'), box, !!folders, pickItemRow);
  box.onclick = (e) => {
    const b = e.target.closest('[data-ps]');
    if (b) done(b.dataset.ps), d.close();
  };
}
function secretOver(done) {
  const d = over('Новый секрет', '<form class="grid"><label>Имя<input name="n" required maxlength="64" autocomplete="off" spellcheck="false"></label><label>Значение<textarea name="v" rows="3" required autocomplete="off" spellcheck="false"></textarea></label><div class="actions"><button class="primary">Сохранить</button></div></form>');
  const f = d.querySelector('form');
  f.onsubmit = async (e) => {
    e.preventDefault();
    try {
      const Name = f.n.value.trim();
      await work('secret-save', { Secret: { Name, Value: f.v.value } });
      await loadSecrets();
      done(Name);
      d.close();
    } catch (err) {
      d.querySelector('.error').textContent = err.message;
    }
  };
}

/* The plan of the server, in words */
function planHTML(p) {
  if (!p) return '<p class="hint">Проверка…</p>';
  const devs = (p.Devices || [])
    .map((d) => {
      const n = data.Nodes.find((x) => x.Name === d.Name);
      return `<li class="${d.Max ? '' : 'off'}"><i class="dot ${d.Max && n ? nodeState(n) : 'paused'}"></i><span>${esc(d.Name)}</span><small>${esc(d.Now ? (p.Runs > 1 ? 'сейчас до ' + count(Math.min(d.Now, p.Runs), 'запуска', 'запусков', 'запусков') : 'готово') : d.Reason || 'занято')}</small></li>`;
    })
    .join('');
  const e = p.Estimate;
  const unknown = [...new Set(p.Unknown || [])];
  return `${p.Runs ? `<div class="planLine"><span class="lbl2">Запуски</span><b>${p.Stages ? count(p.Runs, 'этап', 'этапа', 'этапов') : count(p.Runs, 'запуск', 'запуска', 'запусков')}</b>${p.Each?.CPU ? `<small>${p.Each.CPU} CPU и ${mib(p.Each.MiB)} каждому${p.EachDiskMiB ? ', диск ' + mib(p.EachDiskMiB) : ''}${p.Runs > 1 ? `; одновременно до ${p.Parallel}, сейчас начнётся ${p.Start}` : ''}</small>` : ''}</div>` : ''}
${p.Stages ? `<ul class="planDevs">${p.Stages.map((s) => `<li class="${s.State === 'invalid' ? 'off' : ''}"><i class="dot ${{ ready: 'idle', busy: 'busy', invalid: 'paused', none: 'paused' }[s.State] || 'busy'}"></i><span>${esc(s.Name)}</span><small>${esc(s.Text || { ready: 'готов', busy: 'ожидает устройство' }[s.State] || '')}</small></li>`).join('')}</ul>` : ''}
${devs ? `<div class="planLine"><span class="lbl2">Устройства</span><ul class="planDevs">${devs}</ul></div>` : !data.Nodes.length && may('devices.connect') ? '<div class="planLine"><small>Не подключены. <button type="button" class="link" data-pair>Подключить устройство</button></small></div>' : ''}
${e ? `<div class="planLine"><span class="lbl2">Оценка</span><b>${span(Math.max(1, Math.round(e.Total || e.Each)))}</b><small>один запуск около ${span(Math.max(1, Math.round(e.Each)))}, от ${span(Math.max(1, Math.round(e.Low)))} до ${span(Math.max(1, Math.round(e.High)))}${e.PeakMiB ? `; память до ${mib(Math.round(e.PeakMiB))}` : ''}. По ${count(e.Runs, 'похожему запуску', 'похожим запускам', 'похожим запускам')}</small></div>` : ''}
${p.Next?.length ? `<div class="planLine"><span class="lbl2">Ближайшие запуски</span>${p.Next.slice(0, 3).map((t) => `<small>${stamp(t)}</small>`).join('')}</div>` : ''}
${(p.Warnings || []).map((w) => `<p class="fit wait slim">${esc(w)}</p>`).join('')}
${unknown.length ? `<details class="planLine"><summary>Параметры, определяемые при запуске</summary>${unknown.map((u) => `<p><small>${esc(u)}</small></p>`).join('')}</details>` : ''}`;
}
const planTone = (p) => (p.State === 'ready' ? 'ok' : 'wait');

/* Templates */
let templates = null;
const loadTemplates = async () => (templates = await work('templates'));
let tplQuery = '',
  tplFilter = 'all';
const has = (t, right) => t.Rights?.includes(right);
async function templatesPage(box) {
  if (!templates) put(box, loading, true);
  try {
    await Promise.all([loadTemplates(), loadSecrets()]);
  } catch (err) {
    put(box, `<p class="quiet">${esc(err.message)}</p>`, true);
    return;
  }
  put(box, `<div class="toolbar"><div class="chips" id="tplChips"></div><div class="tools"><label class="field search"><span data-icon="search">${icon('search', 16)}</span><input type="search" id="tplQ" value="${esc(tplQuery)}" placeholder="Поиск по шаблонам" aria-label="Поиск по шаблонам"></label>${ownCode() ? `<label class="button ghost">${icon('upload', 16)}Импорт<input type="file" hidden id="tplImport" accept=".yaml,.yml,.json"></label><a class="button" href="#new">${icon('plus', 16)}Новый</a>` : ''}</div></div><div class="tplGrid" id="tplGrid"></div>`, true);
  const paint = () => {
    const q = tplQuery.toLowerCase();
    const kinds = [['all', 'Все', () => true], ['mine', 'Мои', (t) => t.Mine], ['shared', 'Общие', (t) => !t.Builtin && !t.Plugin && (t.Shared || !t.Mine)], ['plugin', 'Из плагинов', (t) => t.Plugin], ['builtin', 'Встроенные', (t) => t.Builtin]];
    put($('tplChips'), kinds.filter(([k, , f]) => k === 'all' || k === tplFilter || templates.some(f)).map(([k, t, f]) => `<button aria-pressed="${tplFilter === k}" data-tplfilter="${k}">${t}<em>${templates.filter(f).length}</em></button>`).join(''), true);
    const list = templates.filter(kinds.find(([k]) => k === tplFilter)[2]).filter((t) => !q || [t.Name, t.Description, t.About?.category].join(' ').toLowerCase().includes(q));
    put($('tplGrid'), list
        .map((t) => `<a class="tplCard" href="#new/templates/${t.ID}"><span class="ic">${icon(t.About?.icon && paths[t.About.icon] ? t.About.icon : t.Kind === 'chain' ? 'share' : 'tasks', 20)}</span><b>${esc(t.Name)}</b><small>${esc(t.Description || '')}</small><span class="tags">${t.Builtin ? '<i>Встроенный</i>' : t.Mine ? '<i>Мой</i>' : `<i>${esc(t.OwnerName || 'Администратор')}</i>`}${t.Kind === 'chain' ? '<i>Цепочка</i>' : ''}${t.Approved && !t.Plugin ? '<i class="ok">Утверждён</i>' : ''}</span></a>`)
        .join('') || `<p class="quiet">${templates.length ? 'Ничего не найдено.' : 'Шаблоны отсутствуют.'}</p>`, true);
  };
  paint();
  $('tplQ').oninput = (e) => ((tplQuery = e.target.value), paint());
  $('tplChips').onclick = (e) => {
    const b = e.target.closest('[data-tplfilter]');
    if (b) (tplFilter = b.dataset.tplfilter), paint();
  };
  if ($('tplImport'))
    $('tplImport').onchange = async (e) => {
      try {
        const text = await e.target.files[0].text();
        const out = await work('template-save', { Save: { Text: text, Note: 'Импорт из файла' } });
        toast('Шаблон импортирован');
        go('new/templates/' + out.ID);
      } catch (err) {
        modal('Файл не импортирован', `<ul class="errList">${(err.list || [{ Text: err.message }]).map((x) => `<li>${esc(errText(x))}</li>`).join('')}</ul>`);
      }
    };
}
let tplOpen = null; // { t, params, trial }
async function templatePage(box, id) {
  put(box, loading, true);
  let t;
  try {
    [t] = await Promise.all([work('template', { ID: id }), loadSecrets()]);
  } catch (err) {
    put(box, `<p class="quiet">${esc(err.message)} <a href="#new/templates">Все шаблоны</a></p>`, true);
    return;
  }
  if (location.hash !== '#new/templates/' + id) return;
  const last = lastAnswers(t);
  const again = tplOpen?.t.ID === id;
  // From the menu of a file only the file is known, the rest is as last time.
  const keep = again ? (tplOpen.t.Params ? tplOpen.values : { ...last, ...tplOpen.values }) : last || {};
  const reset = !!last;
  tplOpen = { t, values: keep };
  const a = t.About || {};
  const facts = [['Вход', a.inputs], ['Результат', a.outputs], ['Требуется', a.needs], ['Устройства', a.devices], ['Ограничения', a.limits]].filter(([, v]) => v);
  const canApprove = may('templates.approve') && !t.Plugin;
  const cur = t.Items?.[0];
  put(box, `<div class="nt tplRun"><div class="ntForm"><p class="ntBack"><a href="#new/templates">${icon('undo', 16)}Шаблоны</a><b>${esc(t.Name)}</b></p>
<p class="lead">${esc(t.Description || '')}</p>
<form id="tplForm" class="ntSect" novalidate><div class="head"><h2>Параметры запуска</h2>${reset ? '<button type="button" class="link" data-tpl="reset" title="Подставлены значения предыдущего запуска">Вернуть исходные значения</button>' : ''}</div><div class="grid paramGrid">${paramForm(t.Params, keep)}</div></form>
${facts.length || t.Plugin ? `<section class="ntSect"><h2>О шаблоне</h2><dl class="facts">${facts.map(([k, v]) => `<dt>${k}</dt><dd>${esc(v)}</dd>`).join('')}${t.Plugin ? `<dt>Плагин</dt><dd><a href="#plugins/${esc(t.Plugin)}">${esc(t.PluginName)}</a> ${esc(t.PluginVersion)}</dd>` : ''}</dl></section>` : ''}
<section class="ntSect"><h2>Действия</h2><div class="row">
<button type="button" data-tpl="schedule">${icon('clock', 16)}По расписанию</button><button type="button" data-tpl="rule">${icon('repeat', 16)}По событию</button>
${has(t, 'view') && ownCode() && !t.Plugin ? `<button type="button" data-tpl="${has(t, 'edit') ? 'edit' : 'use'}">${icon('settings', 16)}${has(t, 'edit') ? 'Изменить' : 'Использовать как основу'}</button><button type="button" data-tpl="copy">${icon('copy', 16)}Создать копию</button>` : ''}
${has(t, 'view') ? `<button type="button" data-tpl="export-yaml">${icon('download', 16)}YAML</button><button type="button" data-tpl="export-json">${icon('download', 16)}JSON</button>` : ''}
${!t.Builtin && !t.Plugin && t.Items?.length && has(t, 'view') ? `<button type="button" data-tpl="versions">${icon('journal', 16)}Версии (${t.Items.length})</button>` : ''}
${!t.Builtin && has(t, 'publish') ? `<button type="button" data-tpl="access">${icon('users', 16)}Доступ</button>` : ''}
${canApprove && cur ? (cur.Approved ? `<button type="button" data-tpl="unapprove">Снять утверждение</button>` : `<button type="button" data-tpl="approve">${icon('shield', 16)}Утвердить версию ${cur.N}</button>`) : ''}
${!t.Builtin && !t.Plugin && (t.Mine || role !== 'tenant') ? `<button type="button" class="danger" data-tpl="delete">${icon('trash', 16)}Удалить</button>` : ''}</div>
${canApprove ? `<p class="hint">${t.Approved ? `Версия ${t.Approved} утверждена и доступна пользователям без права на собственный код.` : 'Без утверждения шаблон доступен только пользователям с правом на собственный код.'}</p>` : ''}</section></div>
<aside class="ntPlan" aria-label="План выполнения"><h2>План выполнения</h2><div id="tplPlan"></div><p id="tplState" class="ntState" role="status"></p><div class="planActs"><button type="button" class="primary wide" data-tpl="run">${icon('play', 16)}Запустить</button>${t.Kind === 'task' ? '<button type="button" class="wide" data-tpl="trial">Пробный запуск</button>' : ''}</div><p class="error" id="tplError" role="alert"></p></aside></div>`, true);
  const form = $('tplForm');
  form.oninput = form.onchange = () => {
    tplOpen.values = readParams(form);
    clearTimeout(tplOpen.timer);
    tplOpen.timer = setTimeout(checkTemplate, 350);
  };
  form.onsubmit = (e) => (e.preventDefault(), templateAct('run'));
  checkTemplate();
}
async function checkTemplate() {
  const o = tplOpen;
  if (!$('tplPlan') || !o) return;
  const form = $('tplForm');
  o.values = readParams(form);
  // Empty required questions are not mistakes until something is started.
  const empty = (o.t.Params || []).filter((p) => p.required && p.default == null && o.values[p.name] == null);
  if (empty.length) {
    put($('tplPlan'), '');
    $('tplState').className = 'ntState wait';
    $('tplState').textContent = 'Заполните: ' + empty.map((p) => p.title || p.name).join(', ');
    return;
  }
  try {
    const p = await work('launch', { Template: o.t.ID, Params: o.values, Check: true });
    if (tplOpen !== o || !$('tplPlan')) return;
    const left = showParamErrors(form, p.Errors || []);
    put($('tplPlan'), planHTML(p));
    $('tplState').className = 'ntState ' + planTone(p);
    $('tplState').textContent = left.length ? left[0].Text : p.Text;
  } catch (err) {
    if ($('tplState')) $('tplState').textContent = err.message;
  }
}
// lastAnswers are those of the last launch that still fit the questions.
// Files are chosen anew, secrets are not kept.
function lastAnswers(t) {
  const was = remembered('tpl.' + t.ID);
  if (!was) return null;
  const fit = (t.Params || []).filter((p) => was[p.name] != null && !['file', 'secret'].includes(p.type) && !(p.options?.length && !p.options.map(String).includes(String(was[p.name]))));
  const changed = fit.filter((p) => JSON.stringify(was[p.name]) !== JSON.stringify(p.default));
  return changed.length ? Object.fromEntries(fit.map((p) => [p.name, was[p.name]])) : null;
}
const rememberAnswers = (t, values) =>
  remember('tpl.' + t.ID, Object.fromEntries((t.Params || []).filter((p) => !['file', 'secret'].includes(p.type) && !secretish.test(p.name) && values[p.name] != null).map((p) => [p.name, values[p.name]])));
const consentKey = (id) => 'orbita.consent.' + id;
async function templateAct(what) {
  const { t } = tplOpen;
  const err = $('tplError');
  if (err) err.textContent = '';
  try {
    if (what === 'run' || what === 'trial') {
      const Params = readParams($('tplForm'));
      if (t.About?.consent && !localStorage.getItem(consentKey(t.ID))) {
        if (!(await ask('Требуется подтверждение', t.About.consent, 'Разрешить'))) return;
        localStorage.setItem(consentKey(t.ID), '1');
      }
      if (what === 'trial' && !(await trialWarning())) return;
      const out = await work('launch', { Template: t.ID, Params, RequestID: requestID(), Trial: what === 'trial' ? { Index: 1 } : undefined }, 600000);
      rememberAnswers(t, Params);
      delete $('newBody').dataset.kind; // drawn again with a way back to the defaults
      started(out);
      return;
    }
    if (what === 'reset') {
      remember('tpl.' + t.ID, null);
      tplOpen = null;
      return templatePage($('entryBody'), t.ID);
    }
    if (what === 'schedule') return scheduleDialog({ Template: t.ID, Params: readParams($('tplForm')), Name: t.Name });
    if (what === 'rule') return (await openRule({ Launch: { Template: t.ID, Params: readParams($('tplForm')) }, Name: t.Name }));
    if (what === 'edit' || what === 'use') return editText(t.Text, what === 'edit' ? { ID: t.ID, Version: t.At, Name: t.Name } : null);
    if (what === 'copy') {
      const out = await work('template-copy', { ID: t.ID });
      toast('Копия создана');
      return go('new/templates/' + out.ID);
    }
    if (what.startsWith('export')) {
      const json = what.endsWith('json');
      const out = await work('format', { Text: t.Text, Format: json ? 'json' : 'yaml' });
      return saveText(fileSafe(t.Name) + (json ? '.json' : '.yaml'), out.Text);
    }
    if (what === 'versions') return versionsDialog(t);
    if (what === 'access') return accessDialog(t);
    if (what === 'approve') {
      if (!(await ask('Утвердить версию?', 'Версию смогут запускать пользователи без права на собственный код, имеющие доступ к шаблону. Проверьте команды и код. Изменённый код потребует повторного утверждения.', 'Утвердить'))) return;
      await work('template-approve', { ID: t.ID, Version: t.Items[0].N });
    }
    if (what === 'unapprove') await work('template-unapprove', { ID: t.ID, Version: t.Items[0].N });
    if (what === 'delete') {
      if (!(await ask('Удалить шаблон?', 'Будут удалены все версии шаблона. Созданные задачи сохранятся.', 'Удалить'))) return;
      await work('template-delete', { ID: t.ID });
      toast('Шаблон удалён');
      return go('new/templates');
    }
    templatePage($('entryBody'), t.ID);
  } catch (e) {
    const left = e.list && $('tplForm') ? showParamErrors($('tplForm'), e.list) : [{ Text: e.message }];
    if (left.length && err) err.textContent = left.map(errText).join('\n');
  }
}
const trialWarning = () => ask('Пробный запуск', 'Программа выполняется в полном объёме для одного файла, части или набора параметров, включая отправку писем, запись в базы данных и обращения к внешним системам. Результат сохранится отдельно, расписание и уведомления не применяются.', 'Запустить пробную задачу');
// started leads to what a launch has made.
function started(out) {
  if (out.Chain) {
    toast(out.Repeated ? 'Цепочка уже была запущена' : 'Цепочка запущена');
    return go('jobs/chains/' + out.Chain);
  }
  if (out.Schedule && (out.State === 'template' || !out.ID)) {
    toast('Расписание создано. Первый запуск ' + stamp(out.Schedule.Next));
    return go('jobs/auto');
  }
  toast(out.Trial ? 'Пробный запуск начат' : out.SeriesJobs ? `Поставлено задач: ${out.SeriesJobs.length}` : out.Plan ? `Запущено: ${count(out.Plan.Parts, 'часть', 'части', 'частей')}` : 'Задача запущена');
  go('jobs');
  if (!out.SeriesJobs) openJob(out.ID).catch(() => {});
}
function versionsDialog(t) {
  modal('Версии шаблона', `<table class="files"><thead><tr><th>Версия</th><th>Автор</th><th>Создана</th><th></th></tr></thead><tbody>${t.Items.map((v, i) => `<tr><td><b>${v.N}</b>${v.Approved ? ' <span class="okText">утверждена</span>' : ''}<small class="muted">${esc(v.Note || '')}</small></td><td>${esc(v.Author || '')}</td><td>${stamp(v.Created)}</td><td><div class="ops">${t.Items[i + 1] ? `<button class="ghost" data-vdiff="${v.N}">Изменения</button>` : ''}${i && has(t, 'edit') ? `<button class="ghost" data-vrestore="${v.N}">Восстановить</button>` : ''}</div></td></tr>`).join('')}</tbody></table><div id="vDiff"></div>`);
  $('modalBody').onclick = async (e) => {
    const b = e.target.closest('[data-vdiff],[data-vrestore]');
    if (!b) return;
    try {
      if (b.dataset.vrestore) {
        await work('template-restore', { ID: t.ID, Version: +b.dataset.vrestore });
        closeLayer($('modal'));
        toast(`Версия ${b.dataset.vrestore} восстановлена`);
        return templatePage($('entryBody'), t.ID);
      }
      const n = +b.dataset.vdiff,
        prev = t.Items[t.Items.findIndex((v) => v.N === n) + 1].N;
      const { Lines } = await work('diff', { ID: t.ID, Version: prev, Other: n });
      put($('vDiff'), `<h3>Изменения с версии ${prev} до ${n}</h3><pre class="diff">${Lines.filter((l, i) => l[0] !== ' ' || Lines.slice(Math.max(0, i - 2), i + 3).some((x) => x[0] !== ' ')).map((l) => `<span class="${{ '+': 'add', '-': 'del' }[l[0]] || ''}">${esc(l)}</span>`).join('\n') || 'Отличий нет'}</pre>`, true);
    } catch (err) {
      fail(err);
    }
  };
}
function accessDialog(t) {
  const users = [{ ID: '*', Name: 'Все пользователи' }, ...(data.Hosting?.Tenants || [])];
  const names = { view: 'Просмотр', run: 'Запуск', edit: 'Изменение', publish: 'Публикация' };
  formModal(
    'Доступ к шаблону',
    `<form class="grid"><div class="tableWrap"><table class="files access"><thead><tr><th>Пользователь</th>${Object.values(names).map((n) => `<th>${n}</th>`).join('')}</tr></thead><tbody>${users.map((u) => `<tr><td>${esc(u.Name)}</td>${Object.entries(names).map(([k, n]) => `<td><input type="checkbox" data-who="${esc(u.ID)}" value="${k}" aria-label="${esc(u.Name)}: ${n}" ${t.Access?.[u.ID]?.includes(k) ? 'checked' : ''}></td>`).join('')}</tr>`).join('')}</tbody></table></div><p class="hint">Право «Просмотр» открывает доступ к исходному коду, право «Запуск» — только к параметрам. Пользователям без права на собственный код доступны только утверждённые версии.</p><div class="actions"><button class="primary">Сохранить</button></div></form>`,
    async () => {
      const Access = {};
      for (const x of $('modalBody').querySelectorAll('[data-who]:checked')) (Access[x.dataset.who] ||= []).push(x.value);
      await work('template-access', { ID: t.ID, Save: { Access } });
      closeLayer($('modal'));
      toast('Доступ сохранён');
      templatePage($('entryBody'), t.ID);
    },
  );
}
document.addEventListener('click', (e) => {
  const b = e.target.closest('[data-tpl]');
  if (!b) return;
  b.disabled = true;
  templateAct(b.dataset.tpl).finally(() => (b.disabled = false));
});

/* Questions of a template being written */
function paramsEditor(list, done) {
  let rows = structuredClone(list || []);
  const paint = () => {
    put($('peRows'), rows
        .map(
          (p, i) => `<fieldset class="peRow" data-i="${i}"><div class="cols"><label>Имя<input data-k="name" value="${esc(p.name || '')}" maxlength="40" spellcheck="false" placeholder="folder"></label><label>Название<input data-k="title" value="${esc(p.title || '')}"></label><label>Тип<select data-k="type">${Object.entries(paramTypes).map(([k, t]) => opt(k, t, p.type || 'string')).join('')}</select></label></div>
<div class="cols">${p.type === 'secret' ? '' : `<label>По умолчанию<input data-k="default" value="${esc(p.type === 'range' && p.default ? `${p.default.from}..${p.default.to}${p.default.step ? '/' + p.default.step : ''}` : Array.isArray(p.default) ? p.default.join(', ') : p.default ?? '')}" placeholder="${{ range: '1..10/2', list: 'a, b, c', switch: 'true или false' }[p.type] || ''}"></label>`}${['number', 'range', 'string', undefined].includes(p.type) ? `<label>${p.type === 'number' || p.type === 'range' ? 'От' : 'Длина от'}<input type="number" step="any" data-k="min" value="${p.min ?? ''}"></label><label>${p.type === 'number' || p.type === 'range' ? 'До' : 'до'}<input type="number" step="any" data-k="max" value="${p.max ?? ''}"></label>` : ''}${['string', 'list', undefined].includes(p.type) ? `<label>Варианты<input data-k="options" value="${esc((p.options || []).join(', '))}" placeholder="через запятую"></label>` : ''}</div>
<label>Подсказка<input data-k="hint" value="${esc(p.hint || '')}"></label><div class="row"><label class="check"><input type="checkbox" data-k="required" ${p.required ? 'checked' : ''}>Обязательный</label>${p.type === 'number' ? `<label class="check"><input type="checkbox" data-k="integer" ${p.integer ? 'checked' : ''}>Целое</label>` : ''}<button type="button" class="ghost danger" data-pedel>Удалить</button></div></fieldset>`,
        )
        .join('') || '<p class="hint">Параметры отсутствуют.</p>', true);
  };
  formModal('Параметры шаблона', `<form class="grid"><p class="hint">Параметр подставляется в поле задачи как <code>\${{ имя }}</code>. Программа также получит его в переменной <code>PARAM_ИМЯ</code>. Код, образ и репозиторий от параметров не зависят.</p><div id="peRows" class="grid"></div><button type="button" class="ghost fit" id="peAdd">${icon('plus', 16)}Добавить параметр</button><div class="actions"><button class="primary">Готово</button></div></form>`, async () => {
    const names = new Set();
    for (const p of rows) {
      if (!/^[A-Za-z][A-Za-z0-9_]{0,39}$/.test(p.name || '')) throw Error('Имя параметра — латинские буквы, цифры и _');
      if (names.has(p.name)) throw Error(`Параметр «${p.name}» указан дважды`);
      names.add(p.name);
    }
    closeLayer($('modal'));
    done(rows);
  });
  paint();
  $('peAdd').onclick = () => (rows.push({ name: '', type: 'string' }), paint());
  $('peRows').onclick = (e) => {
    if (e.target.closest('[data-pedel]')) rows.splice(+e.target.closest('[data-i]').dataset.i, 1), paint();
  };
  $('peRows').onchange = (e) => {
    const k = e.target.dataset.k,
      p = rows[+e.target.closest('[data-i]').dataset.i],
      v = e.target.type === 'checkbox' ? e.target.checked : e.target.value.trim();
    if (k === 'min' || k === 'max') v === '' ? delete p[k] : (p[k] = +v);
    else if (k === 'options') delete p.labels, p.options = v ? v.split(',').map((x) => x.trim()).filter(Boolean) : undefined;
    else if (k === 'default') {
      const r = /^(-?[\d.]+)\.\.(-?[\d.]+)(?:\/(-?[\d.]+))?$/.exec(v);
      p.default = v === '' ? undefined : p.type === 'number' ? +v.replace(',', '.') : p.type === 'switch' ? v === 'true' : p.type === 'list' && !p.options?.length ? v.split(',').map((x) => x.trim()).filter(Boolean) : p.type === 'range' && r ? { from: +r[1], to: +r[2], ...(r[3] ? { step: +r[3] } : {}) } : v;
    } else p[k] = v === '' || v === false ? undefined : v;
    if (k === 'type') {
      delete p.default;
      paint();
    }
  };
}

/* Schedules and rules */
const zones = () => ['', ...(Intl.supportedValuesOf?.('timeZone') || ['Europe/Moscow', 'UTC'])];
const overlaps = { '': 'Запустить параллельно', skip: 'Пропустить запуск', queue: 'Запустить после завершения', replace: 'Отменить предыдущий' };
const taskPresets = [['*/15 * * * *', 'Каждые 15 минут'], ['0 * * * *', 'Каждый час'], ['0 3 * * *', 'Каждый день в 3:00'], ['0 9 * * 1-5', 'По будням в 9:00'], ['0 0 * * 0', 'Каждое воскресенье']];
const schedFields = (s = { Cron: taskPresets[2][0] }) => `<label>Повторять<select id="sdPreset"><option value="">Своё расписание</option>${taskPresets.map(([v, t]) => opt(v, t, s.Cron || '')).join('')}</select></label>
<label>Расписание cron<input id="sdCron" value="${esc(s.Cron || '')}" placeholder="минута час день месяц день-недели" required autocomplete="off" spellcheck="false"></label>
<label>Часовой пояс<input id="sdZone" list="sdZones" value="${esc(s.Zone || Intl.DateTimeFormat().resolvedOptions().timeZone || '')}" placeholder="Как на Main"></label><datalist id="sdZones">${zones().filter(Boolean).map((z) => `<option value="${z}">`).join('')}</datalist>
<label>Если предыдущий запуск не завершён<select id="sdOverlap">${Object.entries(overlaps).map(([k, t]) => opt(k, t, s.Overlap || '')).join('')}</select></label><div id="sdNext" class="hint" role="status"></div>`;
function bindSched() {
  let timer;
  const show = async () => {
    if (!$('sdCron')) return;
    const Cron = $('sdCron').value.trim();
    if (!Cron) return ($('sdNext').textContent = '');
    try {
      const { Next } = await act('schedule-preview', { Cron, Zone: $('sdZone').value.trim() });
      $('sdNext').textContent = 'Ближайшие запуски: ' + Next.map(stamp).join('; ');
    } catch (err) {
      if ($('sdNext')) $('sdNext').textContent = err.message;
    }
  };
  $('sdPreset').onchange = (e) => (e.target.value && ($('sdCron').value = e.target.value), show());
  for (const id of ['sdCron', 'sdZone']) $(id).addEventListener('input', () => (clearTimeout(timer), (timer = setTimeout(show, 300))));
  show();
}
const readSched = () => ({ Cron: $('sdCron').value.trim(), Zone: $('sdZone').value.trim(), Overlap: $('sdOverlap').value });
function scheduleDialog(launch) {
  formModal('Запуск по расписанию', `<form class="grid"><p>${esc(launch.Name || '')}</p>${schedFields()}<div class="actions"><button class="primary">Создать</button></div></form>`, async () => {
    await work('schedule', { Schedule: { ...launch, ...readSched() } });
    closeLayer($('modal'));
    toast('Расписание создано');
    go('jobs/auto');
  });
  bindSched();
}
function editSchedule(s) {
  formModal('Расписание', `<form class="grid">${schedFields(s)}<div class="actions"><button class="primary">Сохранить</button></div></form>`, async () => {
    await act('schedule-update', { ID: s.ID, ...readSched() });
    closeLayer($('modal'));
    toast('Расписание сохранено');
  });
  bindSched();
}
const ruleKinds = { storage: 'Новый файл', github: 'Обновление GitHub', finished: 'Завершение задачи', http: 'HTTP-запрос' };
const eventFields = {
  storage: [['event.file', 'Файл'], ['event.folder', 'Папка файла'], ['event.name', 'Имя файла'], ['event.stem', 'Имя без расширения'], ['event.path', 'Полный путь'], ['event.size', 'Размер']],
  github: [['event.sha', 'Коммит'], ['event.branch', 'Ветка'], ['event.message', 'Сообщение'], ['event.author', 'Автор']],
  finished: [['event.id', 'ID задачи'], ['event.name', 'Название'], ['event.state', 'Состояние'], ['event.output', 'Вывод'], ['event.files.0', 'Первый файл результата']],
  http: [['event.body', 'Тело запроса'], ['event.query', 'Параметры адреса']],
};
async function openRule(r = {}, folder) {
  await Promise.all([loadTemplates(), loadSecrets()]);
  r = { On: folder != null ? 'storage' : 'storage', Folder: folder ?? '', Launch: {}, ...r };
  const runnable = templates.filter((t) => has(t, 'run'));
  const pick = () => templates.find((t) => t.ID === r.Launch.Template);
  // A single question about a file is what the event answers.
  const guess = () => {
    const t = pick();
    if (!t || Object.keys(r.Launch.Params || {}).length || r.On !== 'storage') return;
    const q = (t.Params || []).find((p) => p.type === 'file') || (t.Params || []).find((p) => p.type === 'folder' && p.required);
    if (q) r.Launch.Params = { [q.name]: '${{ event.file }}' };
  };
  const draw = () => {
    guess();
    const t = pick();
    formModal(
      r.ID ? 'Правило' : 'Новое правило',
      `<form class="grid" novalidate><label>Название<input id="ruName" value="${esc(r.Name || '')}" maxlength="100" required></label>
<div class="lbl">Условие запуска</div>${tabsRow('ruOn', Object.entries(ruleKinds), r.On, 'Событие')}
${
  {
    storage: `<div class="pfield"><label for="ruFolder">Папка</label><span class="pickField"><input id="ruFolder" value="${esc(r.Folder || '')}" list="ruFolders" placeholder="Всё хранилище"><datalist id="ruFolders" data-folders>${folderOptions()}</datalist></span></div><label>Расширения<input id="ruExts" value="${esc((r.Exts || []).join(', '))}" placeholder="Любые, например: csv, xlsx"></label><label class="check"><input type="checkbox" id="ruFlat" ${r.Flat ? 'checked' : ''}>Не учитывать вложенные папки</label><p class="hint">Правило применяется к новым файлам и новым версиям. Файлы, созданные запуском этого же правила, пропускаются.</p>`,
    github: `<label>Репозиторий<input id="ruRepo" value="${esc(r.Repo || '')}" placeholder="owner/name" required></label><label>Ветка<input id="ruBranch" value="${esc(r.Branch || '')}" placeholder="Основная"></label><div class="pfield"><label for="ruToken">Токен для закрытого репозитория</label><span class="pickField"><select id="ruToken">${secretOptions(r.Token)}</select><button type="button" class="ghost" data-newsecret="ruToken">Создать</button></span></div><label>Только изменения в папках<input id="ruPaths" value="${esc((r.Paths || []).join(', '))}" placeholder="Любые, например: src, data"></label><p class="hint">Новые коммиты проверяются раз в минуту. Для немедленного запуска добавьте в GitHub вебхук с адресом правила.</p>`,
    finished: `<label>Название содержит<input id="ruMatch" value="${esc(r.Match || '')}" placeholder="Любая задача или цепочка"></label><label>Результат<select id="ruResult">${opt('', 'Любой', r.Result || '')}${opt('done', 'Успешно', r.Result)}${opt('failed', 'С ошибкой', r.Result)}</select></label>`,
    http: `<p class="hint">Правилу назначаются адрес и ключ. Запрос POST с заголовком <code>Authorization: Bearer КЛЮЧ</code> начнёт запуск. Тело JSON доступно в параметрах, повтор с тем же <code>Idempotency-Key</code> не создаст второй запуск.</p>`,
  }[r.On]
}
<div class="lbl">Запускаемое описание</div>${r.Launch.Text ? '<p class="hint">Собственное описание, сохранённое в правиле.</p>' : `<select id="ruTpl" aria-label="Шаблон" required><option value="">Выберите шаблон</option>${runnable.map((x) => opt(x.ID, x.Name, r.Launch.Template)).join('')}</select>`}
<div id="ruParams" class="grid paramGrid">${t ? paramForm(t.Params, r.Launch.Params, eventFields[r.On]) : ''}</div>
<details><summary>Ограничения</summary><div class="cols"><label>Одновременно запусков<input id="ruActive" type="number" min="1" max="100" value="${r.MaxActive || 5}"></label><label>В час, не больше<input id="ruHour" type="number" min="1" max="2000" value="${r.MaxHour || 120}"></label></div><p class="hint">Остальные события обрабатываются в порядке очереди.</p></details>
<div class="actions"><button class="primary">${r.ID ? 'Сохранить' : 'Создать'}</button></div></form>`,
      async () => {
        read();
        const out = await work('rule-save', { ID: r.ID || '', Rule: r });
        toast('Правило сохранено');
        await loadRules();
        if (out.Key) showRuleKey(out);
        else closeLayer($('modal'));
        go('jobs/auto');
      },
    );
    const list = (id) => $(id)?.value.split(',').map((x) => x.trim()).filter(Boolean);
    const read = () => {
      r.Name = $('ruName').value.trim();
      if ($('ruFolder')) Object.assign(r, { Folder: $('ruFolder').value.trim(), Exts: list('ruExts'), Flat: $('ruFlat').checked });
      if ($('ruRepo')) Object.assign(r, { Repo: $('ruRepo').value.trim(), Branch: $('ruBranch').value.trim(), Token: $('ruToken').value, Paths: list('ruPaths') });
      if ($('ruResult')) Object.assign(r, { Match: $('ruMatch').value.trim(), Result: $('ruResult').value });
      r.MaxActive = +$('ruActive').value || 0;
      r.MaxHour = +$('ruHour').value || 0;
      if (pick()) r.Launch.Params = readParams($('ruParams'));
    };
    for (const x of document.querySelectorAll('[name=ruOn]')) x.onchange = () => (read(), (r.On = x.value), (r.Launch.Params = {}), draw());
    if ($('ruTpl'))
      $('ruTpl').onchange = (e) => {
        read();
        r.Launch = { Template: e.target.value, Params: {} };
        if (!r.Name) r.Name = pick()?.Name || '';
        draw();
      };
  };
  draw();
}
function showRuleKey(out) {
  const url = location.origin + '/work/hook/' + out.ID;
  modal('Адрес правила', `<p>Ключ отображается однократно. Сохраните его в системе, отправляющей запросы.</p><h3>Адрес</h3><pre id="rkUrl">${esc(url)}</pre><h3>Ключ</h3><pre id="rkKey">${esc(out.Key)}</pre><h3>Пример</h3><pre id="rkCurl">curl -X POST ${esc(url)} \\
  -H "Authorization: Bearer ${esc(out.Key)}" \\
  -H "Content-Type: application/json" \\
  -d '{"value": 1}'</pre><p class="hint">Для вебхука GitHub укажите тот же адрес, тип application/json и ключ в поле Secret.</p><div class="row"><button data-copy="rkUrl">${icon('copy', 16)}Адрес</button><button data-copy="rkKey">${icon('copy', 16)}Ключ</button></div>`);
}
let rules = [];
const loadRules = async () => (rules = await work('rules'));

/* The text editor */
// tplNote says which template is being changed and offers a way out of it.
const tplNote = (tpl, where, more = '') => (tpl ? `<p class="fit slim tplNote"><span>Изменяется шаблон «${esc(tpl.Name)}», версия ${tpl.Version}.</span>${more}<button type="button" class="link" data-leavetpl="${where}" aria-haspopup="menu">Завершить изменение</button></p>` : '');
document.addEventListener('click', (e) => {
  const b = e.target.closest('[data-leavetpl]');
  if (!b) return;
  const where = b.dataset.leavetpl,
    tpl = { chain: () => ce.tpl, task: () => draft.tpl, config: () => cfg.tpl }[where]();
  popMenu([['back', 'Вернуться к шаблону без сохранения', 'undo'], ['own', 'Продолжить как новую работу', 'copy']], b, (k) => {
    const back = k === 'back';
    if (where === 'chain') leaveTemplate(back);
    else if (where === 'task') back ? setDraft(freshDraft()) : (draft.tpl = null), saveDrafts();
    else back ? Object.assign(cfg, { text: '', tpl: null, params: {} }) : (cfg.tpl = null), saveDrafts();
    if (back) return go('new/templates/' + tpl.ID);
    toast('Шаблон отсоединён, изменения сохранены в черновике');
    renderNew(true);
  }, { icon: 'copy', title: tpl.Name, note: `Шаблон, версия ${tpl.Version}` });
});
let cfg = { text: '', format: 'yaml', tpl: null, params: {} };
const cfgStart = `# Поля задачи: program, input, distribute, environment,
# resources, result, control.
orbita: 1
name: Моя задача
task:
  program:
    code: |
      print("Привет из кластера!")
  resources: {cpu: 1, memory_mib: 512, timeout: 600}
`;
function editText(text, tpl) {
  cfg = { ...cfg, text, tpl, params: {} };
  work('parse', { Text: text })
    .then(({ Doc }) => {
      if (Doc.stages) return openChainEditor(Doc, tpl);
      if (openDocInForm(Doc, tpl)) return;
      go('new/config');
      if (view === 'new') renderNew(true);
    })
    .catch(fail);
}
function configPage(box) {
  if (!cfg.text) cfg.text = cfgStart;
  put(box, `<div class="nt cfg"><div class="ntForm">${tplNote(cfg.tpl, 'config')}<div class="toolbar"><div class="segmented" role="radiogroup" aria-label="Формат"><label><input type="radio" name="cfgF" value="yaml" ${cfg.format === 'yaml' ? 'checked' : ''}>YAML</label><label><input type="radio" name="cfgF" value="json" ${cfg.format === 'json' ? 'checked' : ''}>JSON</label></div><div class="tools"><label class="button ghost">${icon('upload', 16)}Импорт<input type="file" hidden id="cfgImport" accept=".yaml,.yml,.json"></label><button type="button" class="ghost" data-cfg="export">${icon('download', 16)}Экспорт</button><button type="button" class="ghost" data-cfg="form">${icon('settings', 16)}Открыть в форме</button></div></div>
<div class="codeBox cfgBox"><div class="gutter" id="cfgLines" aria-hidden="true"></div><textarea id="cfgText" class="code" spellcheck="false" autocapitalize="off" wrap="off" aria-label="Описание">${esc(cfg.text)}</textarea></div>
<ul class="errList" id="cfgErrors" role="alert"></ul><form id="cfgParams" class="grid paramGrid" novalidate></form></div>
<aside class="ntPlan" aria-label="План выполнения"><h2>План выполнения</h2><div id="cfgPlan"></div><p id="cfgState" class="ntState" role="status"></p><div class="planActs"><button type="button" class="primary wide" data-cfg="run">${icon('play', 16)}Запустить</button><button type="button" class="wide" data-cfg="trial">Пробный запуск</button><button type="button" class="wide" data-cfg="check">Проверить</button>${ownCode() ? `<button type="button" class="wide" data-cfg="save">${cfg.tpl ? 'Сохранить новую версию' : 'Сохранить шаблон'}</button>` : ''}</div><p class="error" id="cfgError" role="alert"></p></aside></div>`, true);
  const t = $('cfgText');
  const lines = () => {
    const n = t.value.split('\n').length;
    put($('cfgLines'), Array.from({ length: n }, (_, i) => `<span class="${cfg.bad?.has(i + 1) ? 'bad' : ''}">${i + 1}</span>`).join(''), true);
    $('cfgLines').scrollTop = t.scrollTop;
  };
  cfg.paintLines = lines;
  t.oninput = () => {
    cfg.text = t.value;
    lines();
    saveDrafts();
    clearTimeout(cfg.timer);
    cfg.timer = setTimeout(checkConfig, 500);
  };
  t.onscroll = () => ($('cfgLines').scrollTop = t.scrollTop);
  t.onkeydown = (e) => {
    if (e.key === 'Escape') t.dataset.leave = 1;
    if (e.key !== 'Tab' || e.shiftKey || t.dataset.leave) return void (e.key !== 'Escape' && delete t.dataset.leave);
    e.preventDefault();
    t.setRangeText('  ', t.selectionStart, t.selectionEnd, 'end');
    t.oninput();
  };
  $('cfgParams').onchange = () => ((cfg.params = readParams($('cfgParams'))), checkConfig());
  $('cfgErrors').onclick = (e) => {
    const b = e.target.closest('[data-line]');
    if (b) selectLine(t, +b.dataset.line);
  };
  for (const r of document.querySelectorAll('[name=cfgF]'))
    r.onchange = async () => {
      try {
        const out = await work('format', { Text: t.value, Format: r.value });
        cfg.format = r.value;
        t.value = cfg.text = out.Text;
        lines();
        checkConfig();
      } catch (err) {
        document.querySelector(`[name=cfgF][value=${cfg.format}]`).checked = true;
        showConfigErrors(err.list || [{ Text: err.message }]);
      }
    };
  $('cfgImport').onchange = async (e) => {
    const f = e.target.files[0];
    t.value = cfg.text = await f.text();
    cfg.format = /\.json$/i.test(f.name) ? 'json' : 'yaml';
    document.querySelector(`[name=cfgF][value=${cfg.format}]`).checked = true;
    t.oninput();
  };
  lines();
  checkConfig();
}
function selectLine(t, n) {
  const before = t.value.split('\n').slice(0, n - 1).join('\n').length + (n > 1 ? 1 : 0);
  t.focus();
  t.setSelectionRange(before, before + t.value.split('\n')[n - 1].length);
  t.scrollTop = Math.max(0, (n - 5) * 20);
}
function showConfigErrors(list) {
  if (!$('cfgErrors')) return;
  cfg.bad = new Set(list.map((e) => e.Line).filter(Boolean));
  cfg.paintLines?.();
  put($('cfgErrors'), list.map((e) => `<li>${e.Line ? `<button type="button" class="link" data-line="${e.Line}">Строка ${e.Line}</button> ` : ''}${e.Field ? `<code>${esc(e.Field)}</code> ` : ''}${esc(e.Text)}</li>`).join(''), true);
}
async function checkConfig() {
  const text = cfg.text;
  try {
    const { Doc, Errors } = await work('parse', { Text: text });
    if (cfg.text !== text || !$('cfgText')) return;
    const sig = JSON.stringify(Doc.params || []);
    if ($('cfgParams').dataset.sig !== sig) {
      if (JSON.stringify(Doc.params || []).includes('"secret"')) await loadSecrets();
      $('cfgParams').dataset.sig = sig;
      put($('cfgParams'), Doc.params?.length ? `<h2 class="wideField">Параметры</h2>${paramForm(Doc.params, cfg.params)}` : '', true);
    }
    if (Errors?.length) {
      showConfigErrors(Errors);
      $('cfgState').className = 'ntState wait';
      $('cfgState').textContent = 'Исправьте ошибки в описании';
      return put($('cfgPlan'), '');
    }
    cfg.params = readParams($('cfgParams'));
    const p = await work('launch', { Text: text, Params: cfg.params, Check: true });
    if (cfg.text !== text || !$('cfgText')) return;
    const left = showParamErrors($('cfgParams'), p.Errors || []);
    showConfigErrors(left);
    put($('cfgPlan'), planHTML(p));
    $('cfgState').className = 'ntState ' + planTone(p);
    $('cfgState').textContent = p.Text;
  } catch (err) {
    showConfigErrors(err.list || [{ Text: err.message }]);
    if ($('cfgState')) {
      $('cfgState').className = 'ntState wait';
      $('cfgState').textContent = 'Описание содержит ошибки и не может быть прочитано';
    }
  }
}
async function configAct(what) {
  $('cfgError').textContent = '';
  try {
    if (what === 'check') return await checkConfig();
    if (what === 'export') return saveText(`orbita.${cfg.format}`, cfg.text);
    if (what === 'form') {
      const { Doc } = await work('parse', { Text: cfg.text });
      if (Doc.stages) return openChainEditor(Doc, cfg.tpl);
      if (!openDocInForm(Doc, cfg.tpl)) throw Error(`Форма не поддерживает часть описания: ${formGap.join(', ') || 'задача не описана'}. Описание сохранено без изменений и доступно для правки в конфигурации`);
      return;
    }
    if (what === 'save') return saveTemplate(cfg.text, cfg.tpl);
    if (what === 'trial' && !(await trialWarning())) return;
    const out = await work('launch', { Text: cfg.text, Params: readParams($('cfgParams')), RequestID: requestID(), Trial: what === 'trial' ? { Index: 1 } : undefined }, 600000);
    started(out);
  } catch (err) {
    if (err.list) showConfigErrors(showParamErrors($('cfgParams'), err.list));
    else $('cfgError').textContent = err.message;
  }
}
document.addEventListener('click', (e) => {
  const b = e.target.closest('[data-cfg]');
  if (!b) return;
  b.disabled = true;
  configAct(b.dataset.cfg).finally(() => (b.disabled = false));
});
// saveTemplate asks for the name and saves a new template or its version.
async function saveTemplate(text, tpl, done) {
  const { Doc } = await work('parse', { Text: text });
  formModal(
    tpl ? 'Новая версия шаблона' : 'Сохранить шаблон',
    `<form class="grid"><label>Название<input id="stName" value="${esc(Doc.name || '')}" maxlength="120" required></label><label>Описание<textarea id="stDesc" rows="2">${esc(Doc.description || '')}</textarea></label>${tpl ? '<label>Описание изменений<input id="stNote" maxlength="300"></label>' : ''}<p class="hint">Расписание не входит в шаблон и назначается запускам. Из секретов сохраняются только имена.</p><div class="actions">${tpl ? '<button type="button" id="stNew">Сохранить как новый</button>' : ''}<button class="primary">Сохранить</button></div></form>`,
    () => save(tpl),
  );
  if ($('stNew')) $('stNew').onclick = () => save(null).catch(fail);
  async function save(to) {
    const doc = { ...Doc, name: $('stName').value.trim(), description: $('stDesc').value.trim() || undefined };
    delete doc.schedule;
    const { Text } = await work('format', { Spec: doc });
    const Save = { Text, Note: $('stNote')?.value || '', Version: to?.Version || 0 };
    let out;
    try {
      out = await work('template-save', { ID: to?.ID || '', Save });
    } catch (err) {
      if (!/появилась версия/.test(err.message)) throw err;
      if (!(await ask('Шаблон уже изменён', err.message, 'Сохранить поверх'))) return;
      out = await work('template-save', { ID: to.ID, Save: { ...Save, Force: true } });
    }
    closeLayer($('modal'));
    toast(to ? `Сохранена версия ${out.Version}${out.Approved ? '' : '. Изменённый код требует повторного утверждения'}` : 'Шаблон сохранён');
    done?.();
    go('new/templates/' + out.ID);
  }
}
