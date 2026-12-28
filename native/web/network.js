/* The cluster's own machinery: controllers, gateways, the exchange between
   devices. Someone with one Main and nothing else sees none of it, except
   the section in the settings where it is turned on. */

const net = () => data.Control || {};
const mains = () => net().Members || [];
const quietAfter = 25; // seconds, as Main counts
const spares = () => mains().filter((m) => m.State === 'standby' && m.Age < quietAfter);
const linkOf = (n) => net().Links?.[n.Name];
// Agents since 1.8 open the exchange port when the panel asks.
// The name of a flag is not broken at its dash.
const whyOff = (n) => esc(n.NoPeer).replace('(-', '(-\u2060');
const canExchange = (n) => (n.Level || 0) >= 12 && n.DiskMiB > 0 && n.OS !== 'browser';

/* What a device can do for the others */
function peerState(n) {
  // Main tells the state of the network only to those who may see it.
  if (!n.Peer || !data.Control) return null;
  if (!n.PeerPort && !net().Fixed) return { tone: '', text: 'только исходящие соединения' + (n.NoPeer ? `: ${whyOff(n)}` : ''), short: 'Только исходящие' };
  const l = linkOf(n);
  if (!l) return { tone: 'busy', text: 'проверяется…', short: 'Проверяется' };
  if (!l.Tried) return { tone: '', text: 'для проверки требуется второе устройство', short: 'Не проверен' };
  if (!l.OK) return { tone: 'warn', closed: true, text: `порт ${n.PeerPort || ''} недоступен для других устройств`, short: 'Порт недоступен' };
  if (l.OK < l.Tried) return { tone: 'ok', text: `доступен напрямую для ${l.OK} из ${l.Tried} проверенных, для остальных используется ретранслятор`, short: 'Ограниченно' };
  return { tone: 'ok', text: `доступен напрямую, ${esc(l.Addr)}, ${l.MS} мс`, short: 'Напрямую' };
}
const peerTag = (s) => `<span class="statusTag ${s.tone === 'ok' ? '' : s.tone || 'plain'}">${s.short}</span>`;
const relayReady = () => data.Nodes.some((n) => n.PeerRelay && linkOf(n)?.OK > 0);
// detour names the way data takes past a closed port.
const detour = () => (relayReady() ? 'Данные передаются через ретранслятор.' : 'Данные передаются через Main.');

function peerFacts(n) {
  const s = peerState(n);
  if (!s) return data.Control && n.NoPeer && canExchange(n) ? `<dt>Прямой обмен</dt><dd>отключён: ${whyOff(n)}</dd>` : '';
  return `<dt>Прямой обмен</dt><dd>${s.closed ? `<span class="warnText">${s.text}.</span> ${detour()} <button class="link" data-net="port" data-name="${esc(n.Name)}">Инструкция</button>` : s.text}</dd>
<dt>Передано с запуска</dt><dd>получено напрямую ${size(n.PeerReceived || 0)}, через ретранслятор ${size(n.RelayReceived || 0)}${n.PeerRelay ? `, переслано для других ${size(n.PeerForwarded || 0)}` : ''}</dd>`;
}

/* Lists */
const nodeRow = (dot, name, sub, right, ops = '') =>
  `<div class="hostrow netrow"><div class="who"><b><i class="dot ${dot}"></i><span>${esc(name)}</span></b><small>${sub}</small></div><div>${right}</div><div class="ops">${ops}</div></div>`;
const since = (t) => (now() / 1000 - t < 45 ? 'только что' : ago(t));
function mainRows() {
  const c = net();
  if (!c.HA) return '';
  return mains()
    .toSorted((a, b) => (b.State === 'leader') - (a.State === 'leader') || a.Host.localeCompare(b.Host))
    .map((m) => {
      const lead = m.State === 'leader',
        gone = !lead && m.Age >= quietAfter;
      const right = lead
        ? `<span class="statusTag">Управляет</span> <small class="muted">с ${stamp(m.Since)}${c.Prev ? `, до этого ${esc(c.Prev)}` : ''}</small>`
        : gone
          ? `<span class="statusTag bad">Не отвечает</span> <small class="muted">${span(m.Age)}</small>`
          : '<span class="statusTag plain">В резерве</span>';
      return nodeRow(lead ? 'busy' : gone ? 'failed' : 'idle', m.Host, `Main ${esc(m.Version)}${m.URL ? `, ${esc(m.URL)}` : ''}`, right);
    })
    .join('');
}
const sitesOf = (g) => Object.keys(g.Serving || {}).length;
function gatewayRows(manage) {
  const c = net();
  const edges = Object.keys(c.Edges || {}).sort();
  const revoke = (name) => (manage && c.Keys?.includes(name) ? `<button type="button" class="ghost danger" data-net="gw-revoke" data-name="${esc(name)}">Отозвать</button>` : '');
  return (
    edges
      .map((name) => {
        const live = edgeLive(name);
        return nodeRow(live ? 'busy' : 'paused', name, `Шлюз на устройстве, ${esc(c.Edges[name].Host)}`, `${edgeWord(name)}${live && sitesOf(live) ? ` <small class="muted">${count(sitesOf(live), 'сайт', 'сайта', 'сайтов')}</small>` : ''}`, `<button type="button" class="ghost" data-net="gateway-steps" data-name="${esc(name)}">Подробности</button>`);
      })
      .join('') +
    (c.Gateways || [])
      .filter((g) => !edges.includes(g.Name))
      .map((g) =>
        nodeRow(
          g.Lost ? 'failed' : 'busy',
          g.Name,
          `Шлюз ${esc(g.Version)}${g.URL ? `, ${esc(g.URL)}` : ''}`,
          g.Lost ? `<span class="statusTag bad">Не отвечает</span> <small class="muted">${since(g.Seen)}</small>` : `<span class="statusTag">Работает</span> <small class="muted">${sitesOf(g) ? count(sitesOf(g), 'сайт', 'сайта', 'сайтов') : 'без сайтов'}${g.URL ? '' : ', адрес не указан'}</small>`,
          revoke(g.Name),
        ),
      )
      .join('') + (c.Waiting || []).map((name) => nodeRow('paused', name, 'Шлюз', '<span class="statusTag busy">Ожидает подключения</span>', revoke(name))).join('')
  );
}

/* Overview */
const flowParts = [
  ['Direct', 'Напрямую между устройствами', 'direct'],
  ['Relay', 'Через ретранслятор', 'relay'],
  ['Edge', 'Сайты через шлюзы', 'edge'],
  ['Mesh', 'Обмен внутри задач', 'mesh'],
  ['InMain', 'Через Main', 'main'],
];
function flowBar() {
  const f = net().Flow || {};
  const shown = flowParts.filter(([k]) => f[k]);
  return shown.length ? `<div class="traffic" role="img" aria-label="${shown.map(([k, t]) => `${t}: ${size(f[k])}`).join('; ')}">${shown.map(([k, t, c]) => `<i class="${c}" style="flex:${f[k]}" title="${t}: ${size(f[k])}"></i>`).join('')}</div>` : '';
}
// Three figures; the details are in the settings. Nothing at all with one
// Main, no gateways and no exchange.
function renderNet() {
  const c = net(),
    f = c.Flow || {},
    gates = c.Gateways || [];
  const exchange = f.Direct || f.Relay || f.Edge || f.Mesh || data.Nodes.some((n) => n.Peer);
  $('netBlock').hidden = !c.HA && !gates.length && !exchange;
  if ($('netBlock').hidden) return;
  const tile = (label, value, unit, note, extra = '') => `<div class="kpi"><span class="label">${label}</span><div class="value"><b>${value}</b>${unit ? `<span>${unit}</span>` : ''}</div><span class="note">${note}</span>${extra}</div>`;
  const total = flowParts.reduce((x, [k]) => x + (f[k] || 0), 0);
  const lost = gates.filter((g) => g.Lost).length,
    sites = Math.max(0, ...gates.map(sitesOf));
  const tiles = [];
  if (c.HA) tiles.push(tile('Управляющий узел', esc(c.Host), '', spares().length ? `в резерве: ${esc(spares().map((m) => m.Host).join(', '))}` : '<span class="badText">резерв отсутствует</span>'));
  if (gates.length) tiles.push(tile('Шлюзы', String(gates.length - lost), `из ${gates.length}`, lost ? `<span class="badText">не отвечают: ${lost}</span>` : sites ? `обслуживают ${count(sites, 'сайт', 'сайта', 'сайтов')}` : 'сайты отсутствуют'));
  if (exchange) tiles.push(tile('Передача без участия Main', total ? Math.floor((100 * (total - (f.InMain || 0))) / total) + '%' : '—', total ? 'за сутки' : '', total ? `${size(total - (f.InMain || 0))} из ${size(total)}` : 'данные не передавались', flowBar()));
  put($('netBlock'), `<div class="head"><h2>Сеть</h2><a class="more" href="#network">Схема и настройки</a></div><div class="kpis net" style="--cols:${tiles.length}">${tiles.join('')}</div>`);
}

/* The page: a map, then what it is made of */
function networkLede() {
  const c = net(),
    gates = c.Gateways || [];
  const peers = data.Nodes.filter((n) => n.Peer);
  return `Управление: <b>${esc(c.Host || 'Main')}</b>${c.HA ? `, резервных узлов ${spares().length}` : ''}. Шлюзов в работе: ${gates.filter((g) => !g.Lost).length}.${peers.length ? ` Прямые соединения принимают ${peers.filter((n) => linkOf(n)?.OK > 0).length} из ${count(peers.length, 'устройства', 'устройств', 'устройств')}.` : ''}`;
}
// mapPath is the kind of traffic picked in the list; '' shows all of them.
let mapPath = '';
const nameList = (list, word) => {
  const names = list.map((x) => `<b>${esc(x)}</b>`);
  return names.length > 3 ? `${names.slice(0, 3).join(', ')} и ещё ${names.length - 3}` : names.length > 1 ? `${names.slice(0, -1).join(', ')} ${word} ${names.at(-1)}` : names[0] || '';
};
// How a device gives its files to others. Whoever needs a file connects to its
// holder; to a closed port nobody can, so both sides meet at a relay; what is
// left goes through Main.
const givesBy = (n) => (!n.Peer || !data.Control ? 'main' : peerState(n)?.closed ? (relayReady() ? 'relay' : 'main') : linkOf(n)?.OK ? 'direct' : 'main');
const relays = () => data.Nodes.filter((n) => n.PeerRelay && linkOf(n)?.OK > 0);
function fileWays() {
  const f = net().Flow || {},
    of = (k) => data.Nodes.filter((n) => givesBy(n) === k),
    names = (list) => nameList(list.map((n) => n.Name), 'и'),
    direct = of('direct'),
    rest = of('main'),
    shut = data.Nodes.filter((n) => n.Peer && peerState(n)?.closed),
    via = relays();
  return [
    (direct.length || f.Direct || f.Mesh) && {
      kind: 'direct',
      title: 'Файлы напрямую',
      volume: (f.Direct || 0) + (f.Mesh || 0),
      text: `Части распределённых задач и копии данных: получатель сам подключается к устройству, на котором они лежат. Так отдают файлы ${count(direct.length, 'устройство', 'устройства', 'устройств')}.`,
    },
    (shut.length || f.Relay) && {
      kind: 'relay',
      title: 'Файлы через ретранслятор',
      volume: f.Relay || 0,
      text: `${shut.length ? `Порт закрыт: ${names(shut)}. К такому устройству нельзя подключиться. ` : 'Закрытых портов сейчас нет. '}${via.length ? `Файлы пересылает ${nameList(via.map((n) => n.Name), 'или')} в зашифрованном виде.` : 'Доступных ретрансляторов нет, поэтому файлы идут через Main.'}`,
    },
    {
      kind: 'main',
      title: 'Файлы через Main',
      volume: f.InMain || 0,
      text: `${rest.length ? `Без прямого обмена: ${names(rest)}. ` : ''}Так же всегда передаются загрузки и скачивания в панели и файлы, приложенные к задачам, а остальное — когда другие пути недоступны.`,
    },
  ].filter(Boolean);
}
// mapPaths tells in words what each kind of line means here and now.
function mapPaths() {
  const c = net(),
    f = c.Flow || {},
    gates = (c.Gateways || []).filter((g) => !g.Lost),
    lost = (c.Gateways || []).filter((g) => g.Lost),
    hosts = data.Nodes.filter((n) => n.Replicas),
    spare = spares().map((m) => m.Host);
  const lead = `<b>${esc(c.Host || 'Main')}</b>`;
  const where = hosts.length ? `устройства с сайтами: ${nameList(hosts.map((n) => n.Name), 'и')}` : 'устройства с сайтами';
  return [
    [
      'site',
      'Посетители сайтов',
      (gates.length ? `Посетитель обращается к шлюзу ${nameList(gates.map((g) => g.Name), 'или')}, шлюз передаёт запрос на ${where}. Main в этом не участвует.` : `Шлюзов в работе нет: посетитель обращается к ${lead}, который передаёт запрос на ${where}.`) +
        (lost.length ? ` <span class="badText">Не отвечает: ${nameList(lost.map((g) => g.Name), 'и')}.</span>` : ''),
      gates.length ? size(f.Edge || 0) : '',
    ],
    [
      'ctl',
      'Управление',
      `${lead} назначает задачи и передаёт настройки всем устройствам. ` + (spare.length ? `При его отказе управление примет ${nameList(spare, 'или')}.` : c.HA ? '<span class="badText">Резервного узла нет.</span>' : 'Резервный узел не настроен.'),
      '',
    ],
    ...fileWays().map((w) => [w.kind, w.title, w.text, size(w.volume)]),
  ];
}
// networkMap is the frame of the scheme; drawMap fills it.
function networkMap() {
  const how = 'Нажатие на карточку открывает сведения. Карточки и свободное место перетаскиваются мышью; карточка в фокусе сдвигается стрелками. Масштаб: кнопки, щипок двумя пальцами или Ctrl и колесо мыши. При наведении на карточку остаются только её соединения. Справа от устройства — путь, которым оно отдаёт файлы. Пунктир обозначает соединение, которое сейчас не действует.';
  return `<div class="netScheme${cam.big ? ' big' : ''}" data-path="${mapPath}"><div class="mapHead"><h2>Схема ${tip(how)}</h2><div class="mapTools" id="mapTools" data-own role="toolbar" focusgroup="toolbar wrap" aria-label="Вид схемы" aria-controls="netCanvas"></div></div>
<div class="netCanvas" id="netCanvas" data-own tabindex="0" role="group" aria-label="Схема сети" aria-describedby="mapKeys"></div>
<p class="sr" id="mapKeys">Стрелки сдвигают схему, на карточке — саму карточку. Плюс и минус меняют масштаб, ноль показывает схему целиком. Виды соединений описаны ниже.</p>
<p class="sr" id="mapSaid" role="status" data-own></p>
<div class="mapPaths" role="group" aria-label="Виды соединений">${mapPaths()
    .map(([k, title, text, volume]) => `<button type="button" class="mapPath" data-map-path="${k}" data-focus="path-${k}" aria-pressed="${mapPath === k}"><i class="${k}" aria-hidden="true"></i><span><b>${title}</b><small>${text}</small></span>${volume ? `<em>${volume}<small>за сутки</small></em>` : ''}</button>`)
    .join('')}</div></div>`;
}
document.addEventListener('click', (e) => {
  const b = e.target.closest('[data-map-path]');
  if (!b) return;
  mapPath = mapPath === b.dataset.mapPath ? '' : b.dataset.mapPath;
  renderNetwork();
});
const mapWatch = new ResizeObserver(() => drawMap());
function exchangeRows() {
  const own = (n) => data.Agents?.[n.Name]?.Peer || '';
  return data.Nodes.filter((n) => n.OS !== 'browser' && n.DiskMiB)
    .map((n) => {
      const p = peerState(n);
      const got = (n.PeerReceived || 0) + (n.RelayReceived || 0);
      const state = !canExchange(n) ? '<span class="statusTag plain">Требуется агент 1.8</span>' : p ? peerTag(p) : '<span class="statusTag plain">Отключён</span>';
      const note = n.NoPeer ? whyOff(n) : p?.closed ? `порт ${n.PeerPort}` : p && linkOf(n)?.OK ? `${esc(linkOf(n).Addr || '')}, ${linkOf(n).MS || 0} мс` : '';
      return nodeRow(
        nodeState(n),
        n.Name,
        got ? `получено от устройств ${size(got)}` : esc(osName(n.OS)),
        `${state}${note ? ` <small class="muted">${note}</small>` : ''}`,
        `${p?.closed ? `<button type="button" class="ghost" data-net="port" data-name="${esc(n.Name)}">Инструкция</button>` : ''}${
          canExchange(n)
            ? `<select data-exchange="${esc(n.Name)}" data-focus="ex-${esc(n.Name)}" aria-label="Прямой обмен: ${esc(n.Name)}">${[['', 'Как в кластере'], ['on', 'Включён'], ['off', 'Отключён']].map(([v, t]) => `<option value="${v}" ${own(n) === v ? 'selected' : ''}>${t}</option>`).join('')}</select>`
            : ''
        }`,
      );
    })
    .join('');
}
function renderNetwork() {
  const body = $('netBody'),
    c = net();
  // An open list is not taken from under the pointer.
  if (body.contains(document.activeElement) && document.activeElement.matches('select') && body._html) return;
  const mode = data.Settings?.Raw?.Peer || '';
  const rows = exchangeRows(),
    gates = gatewayRows(true);
  const block = (title, hint, control, content) => `<div class="block"><div class="head"><h2>${title}${hint ? ' ' + tip(hint) : ''}</h2><div class="headOps">${control}</div></div>${content}</div>`;
  put(
    body,
    `${networkMap()}
${block(
  'Обмен между устройствами',
  `Файлы и сообщения задач передаются без участия Main, в зашифрованном виде, через TCP-порт 8791.${c.Fixed ? ' Адреса заданы переменной ORBITA_PEERS.' : ''}`,
  `<button type="button" class="ghost" data-net="check">${icon('repeat', 16)}Проверить</button><select data-exchange="" data-focus="ex-all" aria-label="Обмен в кластере">${[['on', 'Включён'], ['', 'По параметрам агентов'], ['off', 'Отключён']].map(([v, t]) => `<option value="${v}" ${mode === v ? 'selected' : ''}>${t}</option>`).join('')}</select>`,
  rows ? `<div class="hostlist exchange">${rows}</div>` : '<p class="quiet">Устройства не подключены.</p>',
)}
${block('Шлюзы', 'Шлюзы принимают посетителей сайтов и сохраняют доступность сайтов при отказе Main. Шлюзом может быть любое устройство с публичным адресом.', `<button type="button" data-net="gateway">${icon('plus', 16)}Добавить шлюз</button>`, gates ? `<div class="hostlist">${gates}</div>` : '<p class="quiet">Шлюзы не подключены, запросы принимает Main.</p>')}
${block(
  'Управляющие узлы',
  'Резервный узел принимает управление при отказе основного.',
  `<button type="button" data-net="standby">${c.HA ? `${icon('plus', 16)}Добавить узел` : 'Настроить резервирование'}</button>`,
  `${c.HA && !spares().length ? '<p class="fit wait">Резерв отсутствует: при отказе Main управление не будет передано.</p>' : ''}${c.HA ? `<div class="hostlist">${mainRows()}</div>` : `<div class="hostlist">${nodeRow('busy', c.Host || 'Main', `Main ${esc(data.Version || '')}`, '<span class="statusTag">Управляет</span> <small class="muted">без резерва</small>')}</div>`}`,
)}`,
  );
  mapWatch.disconnect();
  if ($('netCanvas')) mapWatch.observe($('netCanvas'));
  if (cam.big) holdPage();
  drawMap();
}
document.addEventListener('change', async (e) => {
  const s = e.target.closest('[data-exchange]');
  if (!s) return;
  const name = s.dataset.exchange;
  const old = [...s.options].find((o) => o.defaultSelected)?.value ?? '';
  try {
    if (name) await configureDevice(name, { Peer: s.value });
    else {
      const x = data.Settings || {};
      await act('cluster-settings', { Settings: { Copies: x.Copies || 2, TrashDays: x.TrashDays || 7, ...(x.Raw || {}), SetupDone: true, Peer: s.value } });
    }
    toast('Настройки обмена сохранены');
  } catch (err) {
    s.value = old;
    fail(err);
  }
  s.blur();
});

/* What needs attention */
function netAttention(add) {
  const c = net();
  const open = (what, name = '') => `data-net="${what}" data-name="${esc(name)}"`;
  if (c.HA && !spares().length) add('bad', 'Резервный управляющий узел отсутствует', 'При отказе Main управление не будет передано.', open('settings'), 'Открыть');
  for (const m of mains().filter((m) => m.State !== 'leader' && m.Age >= quietAfter && spares().length)) add('warn', `Резервный Main ${m.Host} не отвечает`, `Нет связи ${span(m.Age)}.`, open('settings'), 'Открыть');
  for (const g of (c.Gateways || []).filter((g) => g.Lost)) add('bad', `Шлюз ${g.Name} не отвечает`, `Последнее соединение: ${since(g.Seen)}.${(c.Gateways || []).some((x) => !x.Lost) ? ' Запросы принимают остальные шлюзы при наличии балансировки.' : ''}`, open('settings'), 'Открыть');
  for (const name of Object.keys(c.Edges || {})) {
    const w = edgeSteps(name);
    const now = w.online && !w.done && w.steps.find(([k]) => k === 'bad' || k === 'todo');
    if (now) add('warn', `Шлюз ${w.host}: ${now[1].charAt(0).toLowerCase() + now[1].slice(1)}`, now[0] === 'todo' ? 'Требуется действие.' : 'Настройка не завершена.', open('gateway-steps', name), 'Подробности');
  }
  for (const n of data.Nodes) if (peerState(n)?.closed) add('info', `${n.Name}: порт прямого обмена недоступен`, `${detour()}`, open('port', n.Name), 'Инструкция');
}

/* Losing and finding Main */
let lostAt = 0,
  ledBy = '';
function lostText() {
  const sites = (net().Gateways || []).some((g) => !g.Lost && sitesOf(g));
  const keep = sites ? ' Сайты доступны через шлюзы.' : '';
  if (net().HA && spares().length) {
    const other = (net().Gateways || []).find((g) => !g.Lost && g.URL && g.URL !== location.origin);
    const direct = mains().some((m) => m.State === 'leader' && m.URL === location.origin);
    return `Main недоступен. Управление передаётся резервному узлу, это занимает до 15 секунд.${keep}${direct && other ? `  Страница открыта на недоступном сервере: <a href="${esc(other.URL)}">перейти на шлюз</a>.` : ''}`;
  }
  if (sites) return `Main недоступен.${keep} Соединение восстановится автоматически.`;
  return 'Соединение с Main прервано. Отображаются последние полученные данные.';
}
function linkLost() {
  lostAt ||= Date.now();
}
function linkBack() {
  const host = net().Host || '';
  if (lostAt && ledBy && host && host !== ledBy) toast(`Управление передано узлу ${host}, перерыв ${span((Date.now() - lostAt) / 1000)}`);
  lostAt = 0;
  ledBy = host;
}

/* A project and a task */
function sitePath(s) {
  if (!data.Control || !s) return '';
  const through = (net().Gateways || []).filter((g) => !g.Lost && g.Serving?.[s.ID]);
  if (through.length) return `<p class="hint">Доступен через ${through.length > 1 ? 'шлюзы' : 'шлюз'} ${through.map((g) => (g.URL ? `<a href="${esc(g.URL)}" target="_blank" rel="noopener">${esc(g.Name)}</a>` : esc(g.Name))).join(', ')}.</p>`;
  if (!(net().Gateways || []).length) return '';
  return '<p class="hint warnText">Шлюзы не обслуживают проект, запросы проходят через Main.</p>';
}
const meshFact = (j) => (j.Plan?.Mesh ? ['Обмен данными', j.MeshVia ? `через устройство ${esc(j.MeshVia)}${j.MeshGone ? ' <span class="warnText">не отвечает</span>' : ''}` : 'через Main'] : null);
const meshNote = (j) =>
  j.MeshGone ? `<p class="fit wait">Устройство ${esc(j.MeshVia)}, координирующее обмен данными, недоступно. При отсутствии связи в течение минуты ${j.Retries ? 'группа будет запущена повторно' : 'группа завершится с ошибкой'}.</p>` : '';

/* Dialogs */
const cmdBox = (id, text) => `<div class="cmdbox"><pre id="${id}" class="cmd">${esc(text)}</pre><button type="button" class="ghost icon" data-copy="${id}" aria-label="Скопировать" title="Скопировать">${icon('copy', 16)}</button></div>`;
function portHelp(name) {
  const n = data.Nodes.find((x) => x.Name === name);
  if (!n) return toast('Устройство не в сети');
  const p = n.PeerPort || 8791;
  const how = {
    windows: ['Выполните в PowerShell от имени администратора', `New-NetFirewallRule -DisplayName "Orbita ${p}" -Direction Inbound -Protocol TCP -LocalPort ${p} -Action Allow`],
    linux: ['Выполните на устройстве', `if command -v ufw >/dev/null; then sudo ufw allow ${p}/tcp; elif command -v firewall-cmd >/dev/null; then sudo firewall-cmd --permanent --add-port=${p}/tcp && sudo firewall-cmd --reload; else sudo iptables -I INPUT -p tcp --dport ${p} -j ACCEPT; fi`],
    darwin: ['Разрешите входящие подключения агенту: «Системные настройки → Сеть → Брандмауэр → Параметры»', ''],
  }[n.OS];
  modal(
    `${name}: порт ${p}`,
    `<p class="prose">Соединения других устройств с ${esc(name)} не устанавливаются${linkOf(n)?.Failed?.length ? ` (проверка с ${esc(linkOf(n).Failed.join(', '))})` : ''}. ${detour()} Открытие порта повысит скорость обмена.</p>
${how ? `<h3>Межсетевой экран</h3><p class="hint">${how[0]}${how[1] ? ':' : '.'}</p>${how[1] ? cmdBox('portCmd', how[1]) : ''}` : ''}
<h3>Роутер</h3><p class="hint">Для устройств в разных сетях требуется перенаправление TCP-порта ${p} на это устройство. Одного доступного устройства достаточно: остальные используют его как ретранслятор.</p>
<div class="actions"><button type="button" class="primary" data-net="check">${icon('repeat', 16)}Повторить проверку</button></div>`,
  );
}

const shq2 = (s) => `'${s.replace(/'/g, `'\\''`)}'`;
function gatewayScript(o) {
  const apps = data.Settings?.Domain;
  return `#!/bin/sh
# Шлюз Орбиты «${o.name}». Храните файл в секрете: в нём ключ шлюза.
# Запуск: sudo sh orbita-gateway-${o.name}.sh          установить и включить автозапуск
#         sudo sh orbita-gateway-${o.name}.sh remove   остановить и убрать
set -eu
umask 077
[ "$(id -u)" = 0 ] || { echo "Запустите через sudo"; exit 1; }
[ -d /run/systemd/system ] || { echo "Требуется Linux с systemd"; exit 1; }
if [ "\${1:-}" = remove ]; then
  systemctl disable --now orbita-gateway 2>/dev/null || true
  rm -f /etc/systemd/system/orbita-gateway.service /usr/local/bin/orbita-gateway /etc/orbita-gateway.env
  if [ -f /etc/caddy/orbita-gateway.caddy ]; then sed -i '\\#import /etc/caddy/orbita-gateway.caddy#d' /etc/caddy/Caddyfile; rm -f /etc/caddy/orbita-gateway.caddy; systemctl reload caddy || true; fi
  echo "Шлюз остановлен и удалён"; exit 0
fi
case "$(uname -m)" in x86_64|amd64) ARCH=amd64;; aarch64|arm64) ARCH=arm64;; *) echo "Процессор $(uname -m) не поддерживается"; exit 1;; esac
echo "Загрузка программы ($ARCH)..."
# Отвечает только активный Main: пробуем все.
got=
for main in ${o.mains.join(' ')}; do
  if curl -fsSL --connect-timeout 8 -H "Authorization: Bearer ${o.key}" "$main/agent/linux-$ARCH" -o /usr/local/bin/orbita-gateway.new 2>/dev/null; then got=1; break; fi
done
[ -n "$got" ] || { rm -f /usr/local/bin/orbita-gateway.new; echo "Ни один Main не отдал программу. Проверьте, что с этого сервера открывается ${o.mains.join(' или ')}"; exit 1; }
chmod 755 /usr/local/bin/orbita-gateway.new
mv /usr/local/bin/orbita-gateway.new /usr/local/bin/orbita-gateway
cat >/etc/orbita-gateway.env <<'ORBITA'
CLUSTER_GATEWAY_TOKEN=${o.key}
ORBITA_CONTROLLERS=${o.mains.join(',')}
ORBITA_GATEWAY_URL=${o.url}
ORBITA
cat >/etc/systemd/system/orbita-gateway.service <<'ORBITA'
[Unit]
Description=Orbita gateway
After=network-online.target
Wants=network-online.target

[Service]
DynamicUser=yes
EnvironmentFile=/etc/orbita-gateway.env
ExecStart=/usr/local/bin/orbita-gateway gateway -listen 127.0.0.1:8081
Restart=always
RestartSec=3
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
ORBITA
systemctl daemon-reload
systemctl enable orbita-gateway >/dev/null 2>&1
systemctl restart orbita-gateway
# HTTPS: Caddy получает сертификаты сам. Настройки другого веб-сервера не изменяются.
busy=$(ss -ltnpH '( sport = :443 )' 2>/dev/null | grep -v '"caddy"' || true)
if ! command -v caddy >/dev/null && [ -z "$busy" ] && command -v apt-get >/dev/null; then
  echo "Установка Caddy..."
  apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq caddy >/dev/null || true
fi
if command -v caddy >/dev/null && [ -z "$busy" ] && [ -f /etc/caddy/Caddyfile ]; then
  cp /etc/caddy/Caddyfile /etc/caddy/Caddyfile.before-orbita
  umask 022
  cat >/etc/caddy/orbita-gateway.caddy <<'ORBITA'
${o.host}${apps ? `, *.${apps}` : ''} {
${apps ? '	tls {\n		on_demand\n	}\n' : ''}	reverse_proxy 127.0.0.1:8081 {
		flush_interval -1
	}
}
ORBITA
  ${apps ? `grep -q on_demand_tls /etc/caddy/Caddyfile || { printf '{\\n\\ton_demand_tls {\\n\\t\\task http://127.0.0.1:8081/hosting/ask\\n\\t}\\n}\\n' | cat - /etc/caddy/Caddyfile >/etc/caddy/Caddyfile.new && cat /etc/caddy/Caddyfile.new >/etc/caddy/Caddyfile; rm -f /etc/caddy/Caddyfile.new; }\n  ` : ''}grep -q 'import /etc/caddy/orbita-gateway.caddy' /etc/caddy/Caddyfile || echo 'import /etc/caddy/orbita-gateway.caddy' >>/etc/caddy/Caddyfile
  if caddy validate --adapter caddyfile --config /etc/caddy/Caddyfile >/dev/null 2>&1 && systemctl reload-or-restart caddy; then
    echo "HTTPS настроен через Caddy"
  else
    cat /etc/caddy/Caddyfile.before-orbita >/etc/caddy/Caddyfile
    echo "Caddy не принял настройку, прежняя восстановлена. Направьте ${o.host} на http://127.0.0.1:8081 вручную"
  fi
else
  echo "Направьте ${o.host} на http://127.0.0.1:8081 в веб-сервере (без буферизации, с WebSocket)"
fi
sleep 2
systemctl is-active --quiet orbita-gateway && echo "Шлюз работает. Агенты с сайтами подключатся к нему автоматически." || { journalctl -u orbita-gateway -n 5 --no-pager; exit 1; }
`;
}
const originOf = (v) => {
  try {
    const u = new URL(/^https?:/.test(v) ? v : 'https://' + v);
    return u.pathname === '/' && !u.search && !u.username ? u.origin : '';
  } catch {
    return '';
  }
};
/* A gateway on a device: a domain is all it takes */
const edgeOf = (name) => net().Edges?.[name];
const gatewayable = (n) => n.CanGateway && !edgeOf(n.Name);
const trusts = (name) => !!data.Agents?.[name]?.Trusted;
const edgeLive = (name) => (net().Gateways || []).find((g) => g.Name === name && !g.Lost);
// punycode turns a Cyrillic name into what DNS knows.
const punycode = (v) => {
  try {
    return new URL('https://' + v.trim().replace(/^https?:\/\//, '').replace(/\/.*$/, '')).hostname;
  } catch {
    return '';
  }
};
function gatewayDialog(name = '') {
  const list = data.Nodes.filter(gatewayable);
  const n = data.Nodes.find((x) => x.Name === name);
  if (name && edgeOf(name)) return gatewayProgress(name);
  if (!list.length) return gatewayWizard();
  const base = (data.Settings?.PublicURL || '').replace(/^https?:\/\//, '').replace(/[:/].*$/, '');
  const hint = /^[a-z0-9.-]+\.[a-z]+$/i.test(base) ? 'gw.' + base.split('.').slice(-2).join('.') : 'gw.example.com';
  formModal(
    name ? `Сделать ${name} шлюзом` : 'Новый шлюз',
    `<form class="devSet"><p class="prose">Устройство будет принимать посетителей сайтов из интернета. Требуются публичный адрес и свободные порты 80 и 443; сертификат HTTPS оформляется автоматически.</p>
<section class="setSection"><div class="setRows">
${name ? '' : setRow('Устройство', '', `<select id="gdName">${list.map((x) => `<option>${esc(x.Name)}</option>`).join('')}</select>`, 'gdName')}
${setRow('Домен шлюза', 'Отдельное имя, для которого доступно создание записи DNS.', `<input id="gdHost" required placeholder="${esc(hint)}" autocomplete="off" spellcheck="false" inputmode="url">`, 'gdHost')}
</div></section>
<p class="fit wait" id="gdBox" ${n?.Container ? '' : 'hidden'}>Агент работает в контейнере: порты 80 и 443 контейнера должны быть опубликованы.</p>
<div id="gdTrustRow"><label class="check"><input type="checkbox" id="gdTrust" aria-describedby="gdTrustText">Отметить устройство доверенным</label><p class="hint" id="gdTrustText">Владелец устройства получает доступ к расшифрованным запросам посетителей, включая пароли. Устройству также разрешаются задачи с секретами.</p></div>
<div class="devActions">${name ? '' : '<button type="button" class="ghost" data-net="gateway-server">Отдельный сервер без агента</button>'}<span class="grow"></span><button class="primary">Сделать шлюзом</button></div></form>`,
    async () => {
      const device = name || $('gdName').value,
        host = punycode($('gdHost').value);
      if (!host.includes('.')) throw Error('Укажите доменное имя, например ' + hint);
      const consent = !trusts(device);
      if (consent) await act('trust', { Name: device });
      try {
        await act('gateway-device', { Name: device, Input: host });
      } catch (err) {
        // The consent was for a gateway: without one it does not hold.
        if (consent) await act('untrust', { Name: device }).catch(() => {});
        throw err;
      }
      gatewayProgress(device, host);
    },
  );
  const sync = () => {
    const device = name || $('gdName').value;
    $('gdBox').hidden = !data.Nodes.find((x) => x.Name === device)?.Container;
    $('gdTrustRow').hidden = trusts(device);
    $('gdTrust').required = !trusts(device);
    $('gdTrust').checked = false; // consent is for one device
  };
  if ($('gdName')) $('gdName').onchange = sync;
  sync();
}
// edgeSteps: what is done, what is under way and what a person has to do.
function edgeSteps(name) {
  const c = edgeOf(name),
    n = data.Nodes.find((x) => x.Name === name);
  if (!c) return null;
  const e = n?.Edge?.Host === c.Host ? n.Edge : {};
  const on = !!edgeLive(name);
  const want = c.Want || '';
  const dnsOK = c.Ready || c.Open;
  const record = `<dl class="facts"><dt>Тип</dt><dd>A</dd><dt>Имя</dt><dd>${esc(c.Host)}</dd><dt>Значение</dt><dd>${want ? cmdBox('gdRecord', want) : 'публичный адрес сети, в которой находится устройство'}</dd></dl>`;
  const other = c.DNS?.length ? `Домен указывает на ${esc(c.DNS.join(', '))}. ` : '';
  const steps = [];
  steps.push([
    dnsOK ? 'ok' : 'todo',
    'Запись DNS',
    dnsOK
      ? `${esc(c.Host)} указывает на ${esc((c.DNS || []).join(', ') || want)}.`
      : `${other}Создайте у регистратора домена запись:${record}Проверка повторяется автоматически. Обновление DNS занимает от минуты до нескольких часов.${c.DNS?.length ? `<p><button type="button" class="link" data-net="gateway-force" data-name="${esc(name)}" data-host="${esc(c.Host)}">Адрес верный, продолжить</button></p>` : ''}`,
  ]);
  const denied = {
    linux: ['Агент запущен не от root, поэтому порты 80 и 443 недоступны. Однократно выполните на устройстве:', "echo 'net.ipv4.ip_unprivileged_port_start=80' | sudo tee /etc/sysctl.d/50-orbita-gateway.conf && sudo sysctl --system"],
  }[n?.OS] || ['Система не разрешает агенту занять порты 80 и 443.', ''];
  const ports = !dnsOK ? 'wait' : !e.State || e.State === 'wait' ? 'run' : e.State === 'denied' || e.State === 'busy' ? 'bad' : 'ok';
  steps.push([
    ports,
    'Порты 80 и 443',
    ports === 'ok' ? 'Заняты шлюзом.' : ports === 'wait' ? 'Будут открыты после проверки DNS.' : ports === 'run' ? 'Устройство получает настройку…' : e.State === 'denied' ? `${denied[0]}${denied[1] ? cmdBox('gdPorts', denied[1]) : ''}` : `Порт ${esc((e.Detail || '').replace(/^.*:/, ''))} занят другой программой, например веб-сервером. Остановите её или выберите другое устройство; попытка повторяется каждые 10 секунд.`,
  ]);
  const cert = ports !== 'ok' ? 'wait' : e.State === 'on' ? 'ok' : e.Detail ? 'bad' : 'run';
  steps.push([cert, 'Сертификат HTTPS', cert === 'ok' ? 'Получен, продлевается автоматически.' : cert === 'run' ? 'Оформляется в Let’s Encrypt, обычно до минуты.' : cert === 'wait' ? 'Оформляется после открытия портов.' : `Не получен. Проверьте доступность портов 80 и 443; попытка повторяется автоматически.<p class="hint">${esc(e.Detail)}</p>`]);
  const open = cert !== 'ok' ? 'wait' : c.Open ? 'ok' : 'run';
  steps.push([open, 'Доступ из интернета', open === 'ok' ? `Шлюз отвечает: <a href="https://${esc(c.Host)}" target="_blank" rel="noopener">https://${esc(c.Host)}</a>` : open === 'wait' ? 'Проверяется после получения сертификата.' : esc(c.Detail || 'Проверяется…')]);
  return { host: c.Host, steps, done: open === 'ok' && on, online: !!n };
}
const edgeWord = (name) => {
  const s = edgeSteps(name);
  if (!s) return '';
  if (!s.online) return '<span class="statusTag bad">Устройство не в сети</span>';
  if (s.done) return '<span class="statusTag">Работает</span>';
  const now = s.steps.find(([k]) => k !== 'ok') || s.steps.at(-1);
  return `<span class="statusTag ${now[0] === 'bad' ? 'bad' : now[0] === 'todo' ? 'warn' : 'busy'}">${{ todo: 'Требуется ', bad: 'Ошибка: ' }[now[0]] || 'Проверяется: '}${now[1].charAt(0).toLowerCase() + now[1].slice(1)}</span>`;
};
function gatewayProgress(name, host = '') {
  const body = () => {
    const s = edgeSteps(name);
    if (!s) return `<p class="hint">Настройка передаётся устройству…</p>`;
    return `${s.done ? `<p class="fit">Шлюз работает. Сайты доступны через ${esc(s.host)} и остаются доступны при отказе Main.</p>` : ''}${s.online ? '' : '<p class="fit wait">Устройство не в сети.</p>'}${trusts(name) ? '' : '<p class="fit wait">Устройство не отмечено доверенным, однако обрабатывает расшифрованные запросы посетителей. Отметьте его доверенным в настройках устройства или отключите шлюз.</p>'}
<ol class="gateSteps">${s.steps.map(([k, t, d]) => `<li class="${k}"><i aria-hidden="true">${{ ok: icon('check', 16), run: '<span class="spinner"></span>', bad: '!' }[k] || ''}</i><div><b>${t}</b><div class="text">${d}</div></div></li>`).join('')}</ol>
<div class="actions"><button type="button" class="ghost danger" data-net="gateway-off" data-name="${esc(name)}">Отключить шлюз</button><button type="button" data-net="gateway-recheck" data-name="${esc(name)}">${icon('repeat', 16)}Проверить сейчас</button></div>`;
  };
  modal(`Шлюз ${host || edgeOf(name)?.Host || name}`, `<div id="gateProgress" role="status" data-device="${esc(name)}">${body()}</div>`);
  const timer = setInterval(() => {
    const el = $('gateProgress');
    // Another gateway may have been opened in the same window meanwhile.
    if (!el || el.dataset.device !== name || !$('modal').open) return clearInterval(timer);
    if (!getSelection().toString()) put(el, body());
  }, 1000);
}

function gatewayWizard() {
  const direct = net().Direct || [];
  if (!direct.length)
    return modal('Новый шлюз', '<p class="prose">Отдельному серверу требуется адрес Main. Укажите публичный адрес с HTTPS: «Настройки → Общие».</p><div class="actions"><a class="button primary" href="#settings">Открыть настройки</a></div>');
  formModal(
    'Шлюз на отдельном сервере',
    `<form class="devSet"><p class="prose">Для сервера Linux с публичным адресом без агента. Настройку выполняет сценарий; адреса Main он получает автоматически.</p>
<section class="setSection"><div class="setRows">
${setRow('Название', '', '<input id="gwName" maxlength="64" pattern="[A-Za-z0-9][A-Za-z0-9._\\-]*" required placeholder="gw-1" autocomplete="off">', 'gwName')}
${setRow('Домен шлюза', 'Доменное имя сервера шлюза.', '<input id="gwURL" required placeholder="gw1.example.com" autocomplete="off" spellcheck="false">', 'gwURL')}
</div></section>
<div class="devActions"><span class="grow"></span><button class="primary">Создать</button></div></form>`,
    async () => {
      const name = $('gwName').value.trim(),
        url = originOf($('gwURL').value.trim());
      const list = direct;
      if (!url) throw Error('Проверьте адрес шлюза: требуется имя вида gw1.example.com');
      if (list.includes(url)) throw Error('Адрес шлюза совпадает с адресом Main. Это приводит к циклической переадресации');
      const { Token } = await act('gateway-issue', { Name: name });
      const o = { name, url, host: new URL(url).host, key: Token, mains: list };
      const text = gatewayScript(o);
      modal(
        'Шлюз ' + name,
        `<ol class="todo"><li><b>Скачайте сценарий</b> и перенесите его на сервер шлюза.<div class="row"><button type="button" class="primary" data-net="gw-save">${icon('download', 16)}orbita-gateway-${esc(name)}.sh</button></div></li>
<li><b>Запустите его на сервере</b>${cmdBox('gwRun', `sudo sh orbita-gateway-${name}.sh`)}</li>
<li><b>Проверьте подключение</b><p id="gwWait" class="hint" role="status">Ожидание подключения…</p></li></ol>
<p class="hint">Ключ содержится в сценарии и повторно не отображается. Для автоматического переключения посетителей требуется балансировка с проверкой <code>/gateway/health</code>.</p>`,
      );
      $('modalBody').querySelector('[data-net=gw-save]').onclick = (e) => {
        e.stopPropagation();
        const a = document.createElement('a');
        a.href = URL.createObjectURL(new Blob([text], { type: 'text/x-sh' }));
        a.download = `orbita-gateway-${name}.sh`;
        a.click();
        setTimeout(() => URL.revokeObjectURL(a.href), 2000);
      };
      const timer = setInterval(() => {
        const el = $('gwWait');
        if (!el) return clearInterval(timer);
        if ((net().Gateways || []).some((g) => g.Name === name && !g.Lost)) {
          el.innerHTML = '<span class="okText">Шлюз подключён.</span>';
          clearInterval(timer);
        }
      }, 1000);
    },
  );
}

function standbyWizard() {
  const s = data.Settings || {},
    c = net();
  const step = (ok, title, text) => `<li class="${ok ? 'ok' : ''}"><span class="n">${ok ? icon('check', 16) : ''}</span><div><b>${title}</b><span>${text}</span></div></li>`;
  const pg = s.Database === 'PostgreSQL';
  const state = s.State || '/srv/orbita/shared/jobs.json';
  const run = (n) => `cluster main -ha -listen 127.0.0.1:8080 \\\n  -state ${shq2(state)} \\\n  -url https://main-${n}.example.net`;
  modal(
    'Резервный управляющий узел',
    `<p class="prose">Резервный узел принимает управление через 2–3 секунды после сбоя программы и через 10–15 секунд после отказа сервера.</p>
<div class="start inDialog"><ol>
${step(pg, 'Общая PostgreSQL', pg ? 'Main уже хранит состояние в PostgreSQL. База данных должна быть доступна со второго сервера.' : 'Состояние хранится в файле. Перенесите его в PostgreSQL: раздел 2.6 руководства.')}
${step(c.HA, 'Режим -ha у этого Main', c.HA ? 'Включён.' : 'Перезапустите этот Main командой ниже с адресом main-a.')}
${step(spares().length > 0, 'Резервный узел', spares().length ? `Готовы: ${esc(spares().map((m) => m.Host).join(', '))}.` : 'Состояние обновится после запуска.')}
</ol></div>
<h3>Общий каталог</h3><p class="hint">${state.includes('/') ? `Каталог <code>${esc(state.replace(/\/[^/]*$/, '') || '/')}</code>` : 'Рабочий каталог Main'} размещается на сетевом диске, доступном обоим серверам. Копия каталога не допускается.</p>
<h3>Команда для каждого сервера</h3>${cmdBox('haRun', run(c.HA ? 'b' : 'a'))}
<p class="hint">Переменные окружения (<code>main.env</code>, <code>database.env</code>) одинаковы на обоих серверах. Требуется автоматический перезапуск средствами systemd или Docker. Устройства и посетители подключаются через шлюз.</p>`,
  );
}

document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-net]');
  if (!b) return;
  e.preventDefault();
  const name = b.dataset.name || '';
  try {
    switch (b.dataset.net) {
      case 'settings':
        go('network');
        break;
      case 'port':
        portHelp(name);
        break;
      case 'check':
        b.disabled = true;
        await act('peer-check');
        toast('Проверка запущена');
        setTimeout(() => (b.disabled = false), 5000);
        break;
      case 'gateway':
        gatewayDialog(name);
        break;
      case 'gateway-server':
        gatewayWizard();
        break;
      case 'gateway-steps':
        gatewayProgress(name);
        break;
      case 'gateway-recheck':
        b.disabled = true;
        await act('gateway-check', { Name: name });
        setTimeout(() => (b.disabled = false), 3000);
        break;
      case 'gateway-force':
        await act('gateway-device', { Name: name, Input: b.dataset.host, Force: true });
        toast('Адрес принят, оформляется сертификат');
        break;
      case 'gateway-off':
        if (!(await ask(`Отключить шлюз на устройстве ${name}?`, 'Запросы по адресу шлюза останутся без ответа. Устройство сохраняется в кластере.', 'Отключить'))) return;
        await act('gateway-device', { Name: name, Input: '' });
        toast('Шлюз отключён');
        closeLayer($('modal'));
        break;
      case 'gw-revoke':
        if (!(await ask(`Отозвать ключ шлюза ${name}?`, 'Шлюз прекратит обслуживать сайты в течение двух минут.', 'Отозвать'))) return;
        await act('gateway-revoke', { Name: name });
        toast('Ключ шлюза отозван');
        break;
      case 'standby':
        standbyWizard();
        break;
      case 'repeat': {
        b.disabled = true;
        const j = await act('repeat', { ID: b.dataset.job });
        toast('Группа запущена повторно');
        if (j?.ID) await openJob(j.ID);
      }
    }
  } catch (err) {
    b.disabled = false;
    fail(err);
  }
});

/* The scheme of the network: a canvas that is moved, scaled and arranged by
   hand. Boxes have one size, so every line is computed from their places and
   never leaves a gap. */

const MW = 212,
  MH = 52,
  mapRows = 8, // devices in one column
  mapMost = 60; // devices in the picture, the rest is on their page
const cam = { x: 0, y: 0, k: 1, auto: true, big: false };
let mapHot = '', // the box under the pointer: its connections stand out
  mapPlaces = null; // places given by hand, by the shape of the picture
const mapShape = () => (($('netCanvas')?.clientWidth || innerWidth) < 700 ? 'tall' : 'wide');
function placesOf(shape) {
  const who = me().ID || 'owner';
  if (mapPlaces?.who !== who) mapPlaces = { who, ...remembered('netmap2') };
  return (mapPlaces[shape] ??= {});
}

/* What is in the picture. Every line joins two boxes and never a frame: a
   frame only says what its boxes have in common. */
function mapScene() {
  const c = net(),
    f = c.Flow || {},
    gates = c.Gateways || [],
    lead = mains().find((m) => m.State === 'leader'),
    leadID = 'main:' + (lead?.Host || c.Host || 'Main');
  const boxes = [],
    edges = [];
  const box = (id, group, cls, title, sub, more = {}) => boxes.push({ id, group, cls, title, sub, kinds: new Set(), ...more });
  // way says which lane the line takes.
  const edge = (a, b, kind, way, cls = kind) => edges.push({ a, b, kind, way, cls });

  box('users', '', '', 'Посетители', 'из интернета');
  for (const g of gates) {
    box('gate:' + g.Name, 'gates', g.Lost ? 'mBad' : 'mLive', g.Name, g.Lost ? 'не отвечает' : sitesOf(g) ? `обслуживает ${count(sitesOf(g), 'сайт', 'сайта', 'сайтов')}` : 'сайты отсутствуют');
    edge('users', 'gate:' + g.Name, 'site', 'visit', g.Lost ? 'site bad' : 'site');
    edge(leadID, 'gate:' + g.Name, 'ctl', 'gates', g.Lost ? 'ctl off' : 'ctl');
  }
  for (const x of [...(c.Waiting || []), ...Object.keys(c.Edges || {}).filter((x) => !gates.some((g) => g.Name === x))]) box('gate:' + x, 'gates', 'mIdle', x, 'настраивается');
  box(leadID, 'mains', 'mLead', lead?.Host || c.Host || 'Main', 'управляет сейчас');
  for (const m of mains().filter((x) => x.State !== 'leader')) box('main:' + m.Host, 'mains', m.Age >= quietAfter ? 'mBad' : 'mIdle', m.Host, m.Age >= quietAfter ? 'не отвечает' : 'в резерве');

  // Devices stand by what they are joined with.
  const exchange = data.Nodes.some((n) => n.Peer),
    ways = fileWays(),
    via = relays();
  const way = (n) => (peerState(n)?.closed ? 'shut' : givesBy(n) === 'direct' ? 'open' : 'none');
  const group = (n) => (n.Replicas ? 'site' : exchange ? way(n) : 'none');
  const order = ['site', 'open', 'shut', 'none'];
  const nodes = data.Nodes.toSorted((a, b) => order.indexOf(group(a)) - order.indexOf(group(b)) || a.Name.localeCompare(b.Name, LOCALE, { numeric: true }));
  const shown = nodes.slice(0, mapMost);
  const doors = gates.filter((g) => !g.Lost && sitesOf(g)).map((g) => 'gate:' + g.Name);
  if (!gates.some((g) => !g.Lost)) edge('users', leadID, 'site', 'visit');
  for (const n of shown) {
    const id = 'dev:' + n.Name,
      w = way(n);
    const notes = [
      n.Paused ? 'приостановлено' : '',
      n.Replicas ? `сайты: ${count(n.Replicas, 'копия', 'копии', 'копий')}` : '',
      gates.some((g) => g.Name === n.Name) ? 'шлюз' : '',
      w === 'shut' ? 'порт закрыт' : w === 'open' && n.PeerRelay && via.length <= 2 ? 'ретранслятор' : '',
    ].filter(Boolean);
    // What the frame does not say already.
    if (!notes.length) notes.push(w === 'open' ? 'порт открыт' : exchange && n.Peer && (n.PeerPort || c.Fixed) && !linkOf(n)?.Tried ? 'обмен проверяется' : exchange ? 'обмен отключён' : osName(n.OS));
    box(id, group(n), 'dev' + (w === 'shut' ? ' shut' : ''), n.Name, notes.join(', '), { node: n.Name, dot: nodeState(n) });
    edge(leadID, id, 'ctl', 'devs', n.Paused ? 'ctl off' : 'ctl');
    if (n.Replicas) for (const d of doors.length ? doors : [leadID]) edge(d, id, 'site', 'sites');
    edge(id, 'way:' + givesBy(n), givesBy(n), 'files');
  }
  if (nodes.length > shown.length) box('more', group(shown.at(-1)), 'dev', `Ещё ${nodes.length - shown.length}`, 'все устройства', { go: 'nodes' });
  for (const w of ways) box('way:' + w.kind, 'ways', 'mWay ' + w.kind, { direct: 'Напрямую', relay: 'Через ретранслятор', main: 'Через Main' }[w.kind], `${size(w.volume)} за сутки`);
  // Who forwards: always in sight when it is one or two, else on request.
  if (ways.some((w) => w.kind === 'relay'))
    for (const n of via) if (shown.includes(n) && (via.length <= 2 || mapHot === 'way:relay' || mapHot === 'dev:' + n.Name)) edge('way:relay', 'dev:' + n.Name, 'relay', 'files', 'relay by');
  const titles = {
    gates: 'Шлюзы: вход для посетителей',
    mains: 'Main: управление кластером',
    site: 'Устройства с сайтами',
    open: 'Отдают файлы напрямую',
    shut: 'Порт закрыт для входящих',
    none: exchange ? 'Без прямого обмена' : 'Устройства',
    ways: 'Как передаются файлы',
  };
  return { boxes, edges, titles };
}

const mapGap = 10,
  mapHead = 34,
  mapSide = 14;
const stackH = (n) => mapHead + n * MH + (n - 1) * mapGap + mapSide;
// placeBoxes gives every box its place and every kind of line its lane:
// columns from left to right, one column on a narrow screen. What was moved
// by hand stays where it was put.
function placeBoxes({ boxes, titles }, shape) {
  const tall = shape === 'tall';
  const of = (g) => boxes.filter((b) => b.group === g),
    by = (id) => boxes.find((b) => b.id === id);
  const frames = [];
  const stack = (id, title, list, x, y) => {
    list.forEach((b, i) => Object.assign(b, { x, y: y + mapHead + i * (MH + mapGap) }));
    frames.push({ id, title, list });
    return y + stackH(list.length);
  };
  // A long group goes on in the next column.
  const parts = [];
  for (const g of ['site', 'open', 'shut', 'none']) {
    const list = of(g);
    for (let i = 0; i < list.length; i += mapRows) parts.push([g + i, titles[g] + (i ? ', продолжение' : ''), list.slice(i, i + mapRows)]);
  }
  const gates = of('gates'),
    ms = of('mains'),
    users = by('users'),
    ways = of('ways');
  const lanes = { cols: [] };
  if (tall) {
    Object.assign(users, { x: 0, y: 0 });
    let y = MH + 30;
    if (gates.length) y = stack('gates', titles.gates, gates, 0, y) + 22;
    y = stack('mains', titles.mains, ms, 0, y) + 22;
    for (const p of parts) y = stack(...p, 0, y) + 22;
    stack('ways', titles.ways, ways, 0, y);
    lanes.cols = [{ x: 0, site: -26, ctl: -40, files: MW + 22 }];
    lanes.ways = 0;
    lanes.visit = MW + 26;
    lanes.gates = -40;
  } else {
    const cols = [];
    let room = 0;
    for (const p of parts) {
      const h = stackH(p[2].length) + 22;
      if (!cols.length || h > room) cols.push([]), (room = 740);
      cols.at(-1).push(p);
      room -= h;
    }
    // The ways of files stand under the last column when they fit there.
    const waysH = stackH(ways.length) + 22,
      under = cols.length > 1 && room >= waysH - 40;
    const tallest = (list) => list.reduce((s, p) => s + stackH(p[2].length) + 22, -22);
    const midH = (gates.length ? stackH(gates.length) + 40 : 0) + stackH(ms.length),
      H = Math.max(midH, ...cols.map((c, i) => tallest(c) + (under && i === cols.length - 1 ? waysH + 14 : 0)));
    const mid = MW + 100;
    let y = -midH / 2;
    if (gates.length) y = stack('gates', titles.gates, gates, mid, y) + 40;
    stack('mains', titles.mains, ms, mid, y);
    Object.assign(users, { x: 0, y: (gates.length ? (gates[0].y + gates.at(-1).y) / 2 : ms[0].y) });
    lanes.visit = MW + 28;
    lanes.gates = mid - mapSide - 18;
    lanes.top = -H / 2 - 18;
    lanes.bottom = H / 2 + 12;
    let x = mid + MW + mapSide * 2 + 84;
    for (const list of cols) {
      let t = -H / 2;
      for (const p of list) t = stack(...p, x, t) + 22;
      lanes.cols.push({ x, site: x - mapSide - 18, ctl: x - mapSide - 34, files: x + MW + mapSide + 14 });
      if (under && list === cols.at(-1)) stack('ways', titles.ways, ways, x, t + 14);
      x += MW + mapSide * 2 + 104;
    }
    if (!under) stack('ways', titles.ways, ways, x - 30, -stackH(ways.length) / 2);
    // Lines gather in the lane before the ways; the column above them has its own.
    lanes.ways = under ? cols.length - 2 : cols.length - 1;
  }
  // The lane belongs to the column a box began in, wherever it was dragged.
  for (const b of boxes) b.col = b.group === 'ways' ? 0 : Math.max(0, lanes.cols.findIndex((c) => c.x === b.x));
  const put = placesOf(shape);
  for (const b of boxes) if (put[b.id]) [b.x, b.y] = put[b.id];
  for (const f of frames)
    Object.assign(f, {
      l: Math.min(...f.list.map((b) => b.x)) - mapSide,
      t: Math.min(...f.list.map((b) => b.y)) - mapHead,
      r: Math.max(...f.list.map((b) => b.x)) + MW + mapSide,
      b: Math.max(...f.list.map((b) => b.y)) + MH + mapSide,
    });
  const all = [...boxes.map((b) => ({ l: b.x, t: b.y, r: b.x + MW, b: b.y + MH })), ...frames];
  const many = lanes.cols.length > 1;
  const area = {
    l: Math.min(...all.map((r) => r.l), tall ? -46 : 0),
    t: Math.min(...all.map((r) => r.t)) - (many ? 26 : 0),
    r: Math.max(...all.map((r) => r.r), tall ? MW + 50 : lanes.ways < lanes.cols.length - 1 ? lanes.cols.at(-1).files + 26 : 0),
    b: Math.max(...all.map((r) => r.b)) + (lanes.ways > 0 ? 34 : 0),
  };
  return { frames, area, lanes };
}

const n1 = (v) => Math.round(v * 10) / 10;
// roundWay draws straight pieces with rounded turns.
function roundWay(points) {
  const p = points.filter((q, i) => !i || Math.abs(q[0] - points[i - 1][0]) > 0.5 || Math.abs(q[1] - points[i - 1][1]) > 0.5);
  let d = `M${n1(p[0][0])} ${n1(p[0][1])}`;
  for (let i = 1; i < p.length; i++) {
    const [x, y] = p[i];
    if (i === p.length - 1) return d + `L${n1(x)} ${n1(y)}`;
    const back = Math.hypot(x - p[i - 1][0], y - p[i - 1][1]),
      on = Math.hypot(p[i + 1][0] - x, p[i + 1][1] - y),
      r = Math.min(9, back / 2, on / 2);
    const near = (q, len) => [x + ((q[0] - x) * r) / len, y + ((q[1] - y) * r) / len];
    const [a, b] = [near(p[i - 1], back), near(p[i + 1], on)];
    d += `L${n1(a[0])} ${n1(a[1])}Q${n1(x)} ${n1(y)} ${n1(b[0])} ${n1(b[1])}`;
  }
  return d;
}
// mapLine leads a line along the lane of its kind to the very box.
function mapLine(e, by, lanes, tall) {
  const a = by.get(e.a),
    b = by.get(e.b);
  if (!a || !b) return null;
  // A box is met from the side the lane is on; lines of two kinds do not share a spot.
  const meet = (box, x, dy, tip) => (x < box.x + MW / 2 ? [box.x - tip, box.y + dy] : [box.x + MW + tip, box.y + dy]);
  const mid = MH / 2;
  const straight = (x, ya, yb) => {
    const s = meet(a, x, ya, 0),
      t = meet(b, x, yb, e.way === 'files' && e.cls !== 'relay by' ? 0 : 7);
    return [s, [x, s[1]], [x, t[1]], t];
  };
  if (e.way === 'visit') return straight(lanes.visit, mid, e.b.startsWith('gate:') && !tall ? mid - 9 : mid);
  if (e.way === 'gates') return straight(lanes.gates, tall ? mid + 9 : mid, tall ? mid - 9 : mid + 9);
  const first = lanes.cols[0];
  if (e.way === 'files') {
    // Every way has a lane of its own, side by side.
    const shift = { direct: 0, relay: 10, main: 20 }[e.kind],
      device = a.group === 'ways' ? b : a,
      col = device.col > lanes.ways ? device.col : lanes.ways,
      own = lanes.cols[device.col].files + shift,
      last = lanes.cols[col].files + shift;
    // The line to a relay ends beside the one its own files leave by.
    const at = e.cls === 'relay by' ? mid + 12 : mid;
    if (own === last) return straight(own, mid, at);
    const under = lanes.bottom + shift,
      s = meet(a, a === device ? own : last, mid, 0),
      t = meet(b, b === device ? own : last, at, e.cls === 'relay by' ? 7 : 0),
      [x1, x2] = a === device ? [own, last] : [last, own];
    return [s, [x1, s[1]], [x1, under], [x2, under], [x2, t[1]], t];
  }
  const lane = e.way === 'sites' ? 'site' : 'ctl',
    dy = e.way === 'sites' ? mid - 9 : b.group === 'site' ? mid + 9 : mid;
  const from = tall && e.way === 'devs' ? mid + 9 : mid;
  if (!b.col) return straight(first[lane], from, dy);
  const over = lanes.top - (lane === 'ctl' ? 0 : 9),
    own = lanes.cols[b.col][lane],
    s = meet(a, first[lane], from, 0),
    t = meet(b, own, dy, 7);
  return [s, [first[lane], s[1]], [first[lane], over], [own, over], [own, t[1]], t];
}

/* The picture itself */
let mapNow = null; // the last scene with its places
const mapKinds = (s) => {
  const near = new Set([mapHot]);
  for (const e of s.edges) {
    for (const id of [e.a, e.b]) s.boxes.find((x) => x.id === id)?.kinds.add(e.kind);
    e.hot = e.a === mapHot || e.b === mapHot;
    if (e.hot) near.add(e.a).add(e.b);
  }
  return near;
};
function drawMap() {
  const el = $('netCanvas');
  if (!el?.checkVisibility()) return;
  const shape = mapShape(),
    tall = shape === 'tall',
    s = mapScene(),
    { frames, area, lanes } = placeBoxes(s, shape);
  if (mapHot && !s.boxes.some((b) => b.id === mapHot)) mapHot = '';
  const near = mapKinds(s);
  const W = el.clientWidth,
    pad = tall ? 12 : 24,
    w = area.r - area.l,
    h = area.b - area.t;
  const whole = Math.min(1, (W - pad * 2) / w);
  const H = cam.big ? el.clientHeight : Math.round(Math.max(240, Math.min(h * whole + pad * 2, tall ? Infinity : innerHeight * 0.76)));
  if (cam.auto) {
    cam.k = Math.max(0.2, tall ? whole : Math.min(cam.big ? 1.4 : 1, (W - pad * 2) / w, (H - pad * 2) / h));
    cam.x = (W - w * cam.k) / 2 - area.l * cam.k;
    cam.y = (tall ? pad : (H - h * cam.k) / 2) - area.t * cam.k;
  }
  mapNow = { s, shape, W, H };
  const by = new Map(s.boxes.map((b) => [b.id, b]));
  // Kind by kind: a line that crosses another kind goes over it like a bridge.
  // The lines of the box under the pointer lie on top.
  const lines = ['ctl', 'site', 'main', 'relay', 'direct']
    .flatMap((k) => [false, true].map((hot) => [k, hot, s.edges.filter((e) => e.kind === k && e.hot === hot).sort((a, b) => b.cls.includes(' ') - a.cls.includes(' '))]))
    .map(([k, hot, list]) => {
      const ways = list.map((e) => [e, mapLine(e, by, lanes, tall)]).filter(([, p]) => p).map(([e, p]) => [e, roundWay(p)]);
      if (!ways.length) return '';
      return `<g class="mLines ${k} ${mapHot && !hot ? 'far' : ''}" data-key="${k}${hot}">` + ways.map(([, d]) => `<path class="mBridge" d="${d}"/>`).join('') + ways.map(([e, d]) => `<path class="mEdge ${e.cls} ${hot ? 'near' : ''}" ${e.way === 'files' && e.cls !== 'relay by' ? '' : `marker-end="url(#mtip-${e.cls.replace(' ', '-')})"`} d="${d}"/>`).join('') + '</g>';
    })
    .join('');
  const tips = ['site', 'ctl', 'site-bad', 'ctl-off', 'relay-by'].map((k) => `<marker id="mtip-${k}" viewBox="0 0 8 8" refX="2" refY="4" markerWidth="7" markerHeight="7" markerUnits="userSpaceOnUse" orient="auto"><path class="mTip ${k}" d="M0 0L8 4L0 8z"/></marker>`).join('');
  const boxes = s.boxes
    .map((b) => {
      const attrs = b.node ? `data-node="${esc(b.node)}"` : b.go ? `data-go="${b.go}"` : `data-net-card="${esc(b.id)}"`;
      return `<button type="button" ${attrs} class="mapNode ${b.cls} ${[...b.kinds].map((k) => 'k-' + k).join(' ')} ${mapHot && !near.has(b.id) ? 'far' : ''}" data-map="${esc(b.id)}" data-focus="map-${esc(b.id)}" style="left:${n1(b.x)}px;top:${n1(b.y)}px"><b>${b.dot ? `<i class="dot ${b.dot}"></i>` : ''}<span>${esc(b.title)}</span></b><small>${esc(b.sub)}</small>${b.node ? `<span class="sr">, отдаёт файлы ${{ direct: 'напрямую', relay: 'через ретранслятор', main: 'через Main' }[givesBy(data.Nodes.find((n) => n.Name === b.node))]}</span>` : ''}</button>`;
    })
    .join('');
  const grid = 20 * cam.k * (cam.k < 0.5 ? 2 : 1);
  put(
    el,
    `<div class="mapView" style="height:${cam.big ? '100%' : H + 'px'};background-size:${n1(grid)}px ${n1(grid)}px;background-position:${n1(cam.x)}px ${n1(cam.y)}px"><div class="mapWorld" style="transform:translate(${n1(cam.x)}px,${n1(cam.y)}px) scale(${cam.k.toFixed(3)})">${frames
      .map((r) => `<section class="mapFrame" data-key="${r.id}" style="left:${n1(r.l)}px;top:${n1(r.t)}px;width:${n1(r.r - r.l)}px;height:${n1(r.b - r.t)}px"><h3>${esc(r.title)}</h3></section>`)
      .join('')}<svg aria-hidden="true"><defs>${tips}</defs>${lines}</svg>${boxes}</div></div>`,
  );
  const moved = Object.keys(placesOf(shape)).length > 0;
  // A button with nothing to do stays in reach: focus is never lost with it.
  const idle = (on) => (on ? 'aria-disabled="true"' : '');
  put(
    $('mapTools'),
    `<span class="mapZoom" role="group" aria-label="Масштаб"><button type="button" class="ghost icon" data-map-do="out" aria-label="Уменьшить" title="Уменьшить" ${idle(cam.k <= 0.2)}>−</button><span class="mapScale">${Math.round(cam.k * 100)}%</span><button type="button" class="ghost icon" data-map-do="in" aria-label="Увеличить" title="Увеличить" ${idle(cam.k >= 2.5)}>+</button></span><button type="button" class="ghost" data-map-do="fit" ${idle(cam.auto)}>Показать целиком</button><button type="button" class="ghost" data-map-do="tidy" title="Вернуть карточки на исходные места" ${idle(!moved)}>Выровнять</button><button type="button" class="ghost" data-map-do="big">${cam.big ? 'Свернуть' : 'Развернуть'}</button>`,
  );
  roving($('mapTools'));
}

/* Cards of what is not a device */
function openNetCard(id) {
  const [kind, name] = [id.split(':')[0], id.slice(id.indexOf(':') + 1)];
  const card = { gate: gateCard, main: mainCard, users: sitesCard, way: wayCard }[kind];
  const made = card?.(name);
  if (!made) return;
  sheet(made[0], made[1], { type: 'net', id, refresh: () => openNetCard(id) });
}
const factList = (rows) => `<dl class="facts">${rows.filter(Boolean).map(([k, v]) => `<dt>${k}</dt><dd>${v}</dd>`).join('')}</dl>`;
const deviceLinks = (list, text) => (list.length ? `<div class="byWorker">${list.map((n) => `<div><b><button type="button" class="link" data-node="${esc(n.Name)}">${esc(n.Name)}</button></b><span>${text(n)}</span></div>`).join('')}</div>` : '<p class="hint">Устройства отсутствуют.</p>');
const siteName = (service) => (hs().Projects || []).find((p) => 'p-' + p.ID === service);
function gateCard(name) {
  const c = net(),
    g = (c.Gateways || []).find((x) => x.Name === name),
    own = edgeOf(name),
    key = c.Keys?.includes(name);
  if (!g && !own && !(c.Waiting || []).includes(name)) return null;
  const sites = Object.entries(g?.Serving || {});
  const word = !g ? ['pending', 'Ожидает подключения'] : g.Lost ? ['failed', 'Не отвечает'] : ['done', 'Работает'];
  const buttons = [
    key ? `<button type="button" class="danger" data-net="gw-revoke" data-name="${esc(name)}">Отозвать ключ</button>` : '',
    own ? `<button type="button" data-node="${esc(name)}">Открыть устройство</button><button type="button" class="primary" data-net="gateway" data-name="${esc(name)}">Настройка шлюза</button>` : '',
  ].join('');
  return [
    'Шлюз ' + name,
    `<div class="sheetHead"><span class="state ${word[0]}">${word[1]}</span></div>
${g?.Lost ? '<p class="fit wait">Посетители не попадают на сайты через этот шлюз. Проверьте сервер шлюза и его связь с Main.</p>' : !g ? '<p class="fit wait">Ключ выдан, шлюз ещё не подключался. Запустите его на сервере с этим ключом.</p>' : ''}
${factList([
  ['Размещение', own ? `устройство <button type="button" class="link" data-node="${esc(name)}">${esc(name)}</button>` : 'отдельный сервер'],
  ['Адрес', g?.URL ? `<a href="${esc(g.URL)}" target="_blank" rel="noopener">${esc(g.URL)}</a>` : own ? esc(own.Host) : 'не указан'],
  g && ['Версия', esc(g.Version)],
  g && ['Последнее соединение', since(g.Seen)],
  ['Получает от Main', 'список сайтов и устройств, на которых они размещены'],
  ['Передаёт запросы', 'напрямую на устройства с сайтами, без участия Main'],
])}
<h3>Обслуживает сайты</h3>${sites.length ? `<div class="byWorker">${sites.map(([id, n]) => { const p = siteName(id); return `<div><b>${p ? `<a href="#hosting/${p.ID}">${esc(p.Name)}</a>` : esc(id)}</b><span>${count(n, 'копия', 'копии', 'копий')}</span></div>`; }).join('')}</div>` : '<p class="hint">Сайты отсутствуют.</p>'}
${buttons ? `<div class="actions">${buttons}</div>` : ''}`,
  ];
}
function mainCard(host) {
  const c = net(),
    f = c.Flow || {},
    m = mains().find((x) => x.Host === host),
    lead = m ? m.State === 'leader' : true,
    gone = !lead && m.Age >= quietAfter,
    md = data.MainDisk;
  if (!m && host !== (c.Host || 'Main')) return null;
  const others = mains().filter((x) => x.Host !== host);
  return [
    m ? 'Main ' + host : host,
    `<div class="sheetHead"><span class="state ${gone ? 'failed' : lead ? 'done' : 'pending'}">${gone ? 'Не отвечает' : lead ? 'Управляет кластером' : 'В резерве'}</span></div>
${gone ? '<p class="fit wait">Этот узел не примет управление при отказе основного. Проверьте сервер.</p>' : lead && c.HA && !spares().length ? '<p class="fit wait">Резерв отсутствует: при отказе Main управление не будет передано.</p>' : ''}
${factList([
  ['Версия', esc(m?.Version || data.Version || '')],
  m?.URL && ['Адрес', `<a href="${esc(m.URL)}" target="_blank" rel="noopener">${esc(m.URL)}</a>`],
  lead ? ['Управляет', `с ${stamp(m?.Since || c.Since)}${c.Prev ? `, до этого ${esc(c.Prev)}` : ''}`] : ['Последний сигнал', gone ? span(m.Age) + ' назад' : 'только что'],
  lead && ['Назначает задачи', `${count(data.Nodes.filter((n) => !n.Paused).length, 'устройству', 'устройствам', 'устройствам')}${data.Nodes.some((n) => n.Paused) ? `, приостановлено ${data.Nodes.filter((n) => n.Paused).length}` : ''}`],
  lead && ['Передано через Main', `${size(f.InMain || 0)} за сутки`],
  lead && md?.Total && ['Свободно на диске', `${gib(md.Free)} из ${gib(md.Total)}`],
  others.length && [lead ? 'Резервные узлы' : 'Другие узлы', others.map((x) => `<button type="button" class="link" data-net-card="main:${esc(x.Host)}">${esc(x.Host)}</button>${x.State === 'leader' ? ' (управляет)' : x.Age >= quietAfter ? ' <span class="badText">не отвечает</span>' : ''}`).join(', ')],
])}
<div class="actions"><button type="button" data-net="standby">${c.HA ? 'Добавить узел' : 'Настроить резервирование'}</button>${lead ? `<button type="button" data-go="settings">${icon('settings', 16)}Настройки кластера</button>` : ''}</div>`,
  ];
}
function sitesCard() {
  const c = net(),
    ps = hs().Projects || [],
    gates = (c.Gateways || []).filter((g) => !g.Lost);
  return [
    'Посетители сайтов',
    `${factList([
      ['Путь запроса', gates.length ? `посетитель → шлюз → устройство с сайтом` : 'посетитель → Main → устройство с сайтом'],
      gates.length && ['Шлюзы', gates.map((g) => `<button type="button" class="link" data-net-card="gate:${esc(g.Name)}">${esc(g.Name)}</button>`).join(', ')],
      gates.length && ['Передано через шлюзы', `${size(c.Flow?.Edge || 0)} за сутки`],
    ])}
<h3>Сайты</h3>${ps.length ? `<div class="byWorker">${ps.map((p) => `<div><b><a href="#hosting/${p.ID}">${esc(p.Name)}</a></b><span class="state ${projectStatus(p)[0]}">${projectStatus(p)[1]}</span></div>`).join('')}</div>` : '<p class="hint">Проекты отсутствуют.</p>'}`,
  ];
}
function wayCard(kind) {
  const w = fileWays().find((x) => x.kind === kind);
  if (!w) return null;
  const list = data.Nodes.filter((n) => givesBy(n) === kind),
    via = relays();
  const why = (n) => (peerState(n)?.closed ? 'порт закрыт' : n.Peer ? peerState(n)?.text || '' : n.NoPeer ? whyOff(n) : 'обмен отключён');
  const steps = {
    direct: ['получатель подключается к устройству с файлом', 'Main только сообщает адрес и выдаёт разрешение'],
    relay: ['устройство с файлом и получатель подключаются к третьему устройству', 'ретранслятор пересылает зашифрованные данные и не может их прочитать'],
    main: ['устройство передаёт файл Main, Main — получателю', 'скорость ограничена каналом Main'],
  }[kind];
  return [
    w.title,
    `${factList([['Как это работает', steps[0]], ['Участие Main', kind === 'main' ? steps[1] : 'только адрес и разрешение, без данных'], kind === 'relay' && ['Безопасность', steps[1]],
  ['Что передаётся', kind === 'main' ? 'загрузки и скачивания в панели, файлы, приложенные к задачам, и всё, для чего нет другого пути' : 'части распределённых задач и копии данных между устройствами'], ['Передано', `${size(w.volume)} за сутки`]])}
<h3>${{ direct: 'Отдают файлы напрямую', relay: 'Отдают файлы через ретранслятор', main: 'Отдают файлы только через Main' }[kind]}</h3>${deviceLinks(list, (n) => (kind === 'direct' ? `${linkOf(n)?.MS || 0} мс` : why(n)))}
${kind === 'relay' ? `<h3>Могут пересылать</h3>${deviceLinks(via, (n) => `переслано ${size(n.PeerForwarded || 0)}`)}<p class="hint">Чтобы устройство отдавало файлы напрямую, откройте на нём порт прямого обмена: инструкция находится в карточке устройства.</p>` : ''}
${kind === 'main' && list.length ? '<p class="hint">Прямой обмен включается ниже на этой странице, для всего кластера или для отдельного устройства.</p>' : ''}
<div class="actions"><button type="button" data-net="check">${icon('repeat', 16)}Проверить соединения</button></div>`,
  ];
}
document.addEventListener('click', (e) => {
  const b = e.target.closest('[data-net-card]');
  if (b) openNetCard(b.dataset.netCard);
});

/* Moving and scaling */
function zoomMap(by, x = mapNow.W / 2, y = mapNow.H / 2) {
  const k = Math.min(2.5, Math.max(0.2, cam.k * by));
  cam.x = x - ((x - cam.x) * k) / cam.k;
  cam.y = y - ((y - cam.y) * k) / cam.k;
  cam.k = k;
  cam.auto = false;
  drawMap();
}
function bigMap(on) {
  cam.big = on;
  cam.auto = true;
  document.querySelector('.netScheme')?.classList.toggle('big', on);
  holdPage();
  drawMap();
  if (view === 'network') document.querySelector('[data-map-do=big]')?.focus({ preventScroll: true });
}
// The scheme on the whole screen is a window: the page behind it is out of
// reach for the keyboard and screen readers.
function holdPage() {
  const box = document.querySelector('.netScheme');
  if (!box) return;
  const on = cam.big;
  on ? (box.setAttribute('role', 'dialog'), box.setAttribute('aria-modal', 'true'), box.setAttribute('aria-label', 'Схема сети')) : ['role', 'aria-modal', 'aria-label'].forEach((a) => box.removeAttribute(a));
  for (let el = box; el.id !== 'app' && el.parentElement; el = el.parentElement) for (const x of el.parentElement.children) if (x !== el) x.inert = on;
}
let saidTimer;
function sayMap(text) {
  if (!$('mapSaid')) return;
  $('mapSaid').textContent = text;
  clearTimeout(saidTimer);
  saidTimer = setTimeout(() => $('mapSaid') && ($('mapSaid').textContent = ''), 1500);
}
const mapAt = (e) => {
  const r = $('netCanvas').getBoundingClientRect();
  return [e.clientX - r.left, e.clientY - r.top];
};
document.addEventListener('click', (e) => {
  const b = e.target.closest('[data-map-do]'),
    what = b?.dataset.mapDo;
  if (!what || b.ariaDisabled === 'true') return;
  if (what === 'in' || what === 'out') return zoomMap(what === 'in' ? 1.25 : 0.8);
  if (what === 'big') return bigMap(!cam.big);
  if (what === 'tidy') {
    mapPlaces[mapShape()] = {};
    remember('netmap2', { wide: mapPlaces.wide, tall: mapPlaces.tall });
    sayMap('Карточки возвращены на исходные места');
  }
  cam.auto = true;
  drawMap();
});
// The wheel scrolls the page; with Ctrl, or on the whole screen, it scales.
document.addEventListener(
  'wheel',
  (e) => {
    if (!e.target.closest?.('#netCanvas') || !(e.ctrlKey || e.metaKey || cam.big)) return;
    e.preventDefault();
    zoomMap(Math.exp(-Math.max(-60, Math.min(60, e.deltaY)) / 240), ...mapAt(e));
  },
  { passive: false },
);
const fingers = new Map();
let grip = null, // what is being moved
  gripped = false; // it did move: the click that follows is not a click
document.addEventListener('pointerdown', (e) => {
  const el = e.target.closest?.('#netCanvas');
  if (!el || e.button) return;
  gripped = false;
  fingers.set(e.pointerId, mapAt(e));
  if (fingers.size === 2) {
    grip = null;
    return;
  }
  // On a phone a finger moves the picture; boxes are arranged on the whole screen.
  const id = e.pointerType === 'touch' && !cam.big ? '' : e.target.closest('[data-map]')?.dataset.map;
  const b = id && mapNow.s.boxes.find((x) => x.id === id);
  grip = { pointer: e.pointerId, from: mapAt(e), id: b ? id : '', x: b ? b.x : cam.x, y: b ? b.y : cam.y };
});
document.addEventListener('pointermove', (e) => {
  if (!fingers.has(e.pointerId)) return;
  const at = mapAt(e);
  if (fingers.size === 2) {
    const other = [...fingers].find(([id]) => id !== e.pointerId)[1],
      was = fingers.get(e.pointerId);
    const span = (p) => Math.hypot(p[0] - other[0], p[1] - other[1]) || 1;
    const c = [(at[0] + other[0]) / 2, (at[1] + other[1]) / 2],
      c0 = [(was[0] + other[0]) / 2, (was[1] + other[1]) / 2];
    fingers.set(e.pointerId, at);
    gripped = true;
    cam.x += c[0] - c0[0];
    cam.y += c[1] - c0[1];
    return zoomMap(span(at) / span(was), ...c);
  }
  fingers.set(e.pointerId, at);
  if (!grip || grip.pointer !== e.pointerId) return;
  const dx = at[0] - grip.from[0],
    dy = at[1] - grip.from[1];
  if (!gripped) {
    if (Math.hypot(dx, dy) < 4) return;
    gripped = true;
    $('netCanvas').setPointerCapture(e.pointerId);
    $('netCanvas').classList.add('held');
    // The picture keeps its scale while a box is carried.
    cam.auto = false;
  }
  if (grip.id) placesOf(mapNow.shape)[grip.id] = [Math.round((grip.x + dx / cam.k) / 4) * 4, Math.round((grip.y + dy / cam.k) / 4) * 4];
  else [cam.x, cam.y] = [grip.x + dx, grip.y + dy];
  drawMap();
});
for (const type of ['pointerup', 'pointercancel'])
  document.addEventListener(type, (e) => {
    if (!fingers.delete(e.pointerId)) return;
    if (gripped && grip?.id) remember('netmap2', { wide: mapPlaces.wide, tall: mapPlaces.tall });
    grip = null;
    $('netCanvas')?.classList.remove('held');
  });
document.addEventListener(
  'click',
  (e) => {
    if (!gripped || !e.target.closest?.('#netCanvas')) return;
    gripped = false;
    e.preventDefault();
    e.stopPropagation();
  },
  true,
);
document.addEventListener('pointerover', (e) => {
  if (!mapNow || fingers.size || e.pointerType === 'touch') return;
  const id = e.target.closest?.('#netCanvas [data-map]')?.dataset.map || '';
  if (id === mapHot) return;
  mapHot = id;
  drawMap();
});
document.addEventListener('focusin', (e) => {
  const b = e.target.closest?.('#netCanvas [data-map]');
  if (!b?.matches(':focus-visible')) return;
  // The browser scrolls a focused box into sight on its own: here the picture moves.
  const view = b.closest('.mapView');
  view.scrollLeft = view.scrollTop = 0;
  const x = mapNow.s.boxes.find((n) => n.id === b.dataset.map);
  const inside = (v, len, most) => (v < 12 ? 12 - v : v + len > most - 12 ? most - 12 - v - len : 0);
  const dx = inside(cam.x + x.x * cam.k, MW * cam.k, mapNow.W),
    dy = inside(cam.y + x.y * cam.k, MH * cam.k, mapNow.H);
  if (!dx && !dy) return;
  cam.x += dx;
  cam.y += dy;
  cam.auto = false;
  drawMap();
});
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape' && cam.big && !document.querySelector('dialog[open], .tipBox:popover-open')) return bigMap(false);
  const card = e.target.closest?.('#netCanvas [data-map]');
  const way = { ArrowLeft: [-20, 0, 'влево'], ArrowRight: [20, 0, 'вправо'], ArrowUp: [0, -20, 'вверх'], ArrowDown: [0, 20, 'вниз'] }[e.key];
  if (card && way && !e.ctrlKey && !e.metaKey && !e.altKey) {
    e.preventDefault();
    const b = mapNow.s.boxes.find((x) => x.id === card.dataset.map);
    placesOf(mapNow.shape)[b.id] = [b.x + way[0], b.y + way[1]];
    remember('netmap2', { wide: mapPlaces.wide, tall: mapPlaces.tall });
    cam.auto = false;
    sayMap(`${b.title}: перемещено ${way[2]}`);
    return drawMap();
  }
  if ((e.target.id !== 'netCanvas' && !card) || e.ctrlKey || e.metaKey || e.altKey) return;
  const step = { ArrowLeft: [60, 0], ArrowRight: [-60, 0], ArrowUp: [0, 60], ArrowDown: [0, -60] }[e.key];
  if (step) {
    cam.x += step[0];
    cam.y += step[1];
    cam.auto = false;
    drawMap();
  } else if (e.key === '+' || e.key === '=') zoomMap(1.25);
  else if (e.key === '-') zoomMap(0.8);
  else if (e.key === '0') (cam.auto = true), drawMap();
  else return;
  e.preventDefault();
});
addEventListener('hashchange', () => cam.big && bigMap(false));
