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
const mapDevices = 12;
// mapPath is the kind of traffic picked in the list; '' shows all of them.
let mapPath = '';
const nameList = (list, word) => {
  const names = list.map((x) => `<b>${esc(x)}</b>`);
  return names.length > 3 ? `${names.slice(0, 3).join(', ')} и ещё ${names.length - 3}` : names.length > 1 ? `${names.slice(0, -1).join(', ')} ${word} ${names.at(-1)}` : names[0] || '';
};
// mapPaths tells in words what each kind of line means here and now.
function mapPaths() {
  const c = net(),
    f = c.Flow || {},
    gates = (c.Gateways || []).filter((g) => !g.Lost),
    lost = (c.Gateways || []).filter((g) => g.Lost),
    hosts = data.Nodes.filter((n) => n.Replicas),
    spare = spares().map((m) => m.Host),
    peers = data.Nodes.filter((n) => n.Peer),
    shut = peers.filter((n) => peerState(n).closed);
  const lead = `<b>${esc(c.Host || 'Main')}</b>`;
  const where = hosts.length ? `устройства с сайтами: ${nameList(hosts.map((n) => n.Name), 'и')}` : 'устройства с сайтами (сейчас их нет)';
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
    [
      'swap',
      'Файлы между устройствами',
      peers.length
        ? `Устройства передают файлы друг другу напрямую.${shut.length ? ` У ${nameList(shut.map((n) => n.Name), 'и')} закрыт порт: данные идут ${relayReady() ? 'через соседнее устройство' : 'через Main'}.` : ''} Когда прямого пути нет, файлы передаёт Main.`
        : 'Прямой обмен отключён: файлы передаёт Main.',
      `напрямую ${size((f.Direct || 0) + (f.Relay || 0) + (f.Mesh || 0))}, через Main ${size(f.InMain || 0)}`,
    ],
  ];
}
function networkMap() {
  const c = net(),
    gates = c.Gateways || [],
    lead = mains().find((m) => m.State === 'leader');
  const box = (id, cls, title, sub) => `<div class="mapNode ${cls}" ${id ? `id="${id}"` : ''}><b>${title}</b><small>${sub}</small></div>`;
  const gateBoxes = gates.map((g, i) => box(`mapGate${i}`, g.Lost ? 'mBad' : 'mLive', esc(g.Name), g.Lost ? 'не отвечает' : sitesOf(g) ? `обслуживает ${count(sitesOf(g), 'сайт', 'сайта', 'сайтов')}` : 'сайтов пока нет')).join('') + [...(c.Waiting || []), ...Object.keys(c.Edges || {}).filter((x) => !gates.some((g) => g.Name === x))].map((x) => box('', 'mIdle', esc(x), 'настраивается')).join('');
  const mainBoxes =
    box('mapMain', 'mLead', esc(lead?.Host || c.Host || 'Main'), 'управляет сейчас') +
    mains()
      .filter((m) => m.State !== 'leader')
      .map((m) => box('', m.Age >= quietAfter ? 'mBad' : 'mIdle', esc(m.Host), m.Age >= quietAfter ? 'не отвечает' : 'в резерве'))
      .join('');
  const kind = (n) => (peerState(n)?.closed ? 'shut' : n.Peer && linkOf(n)?.OK ? 'open' : 'none');
  const rank = { shut: 0, open: 1, none: 2 };
  const nodes = data.Nodes.toSorted((a, b) => rank[kind(a)] - rank[kind(b)] || a.Name.localeCompare(b.Name));
  const devs = nodes
    .slice(0, mapDevices)
    .map((n) => {
      const notes = [n.Replicas ? `сайты: ${count(n.Replicas, 'копия', 'копии', 'копий')}` : '', kind(n) === 'shut' ? 'порт закрыт' : kind(n) === 'none' ? (n.Peer && (n.PeerPort || net().Fixed) && !linkOf(n)?.Tried ? 'обмен проверяется' : 'обмен через Main') : ''].filter(Boolean);
      return `<button type="button" class="mapNode dev ${kind(n)}${n.Replicas ? ' hostsSites' : ''}" data-node="${esc(n.Name)}" data-focus="map-${esc(n.Name)}"><b><i class="dot ${nodeState(n)}"></i><span>${esc(n.Name)}</span></b>${notes.length ? `<small>${notes.join(', ')}</small>` : ''}</button>`;
    })
    .join('');
  const rest = data.Nodes.length - mapDevices;
  return `<div class="netScheme" data-path="${mapPath}"><div class="netMap" id="netMap"><svg aria-hidden="true"></svg>
<div class="mapCol"><section class="mapBox bare" id="mapOut">${box('mapUsers', '', 'Посетители', 'из интернета')}</section></div>
<div class="mapCol">${gateBoxes ? `<section class="mapBox" id="mapGates"><h3>Шлюзы: вход для посетителей</h3>${gateBoxes}</section>` : ''}<section class="mapBox" id="mapMains"><h3>Main: управление кластером</h3>${mainBoxes}</section></div>
<div class="mapCol"><section class="mapBox devs" id="mapDevs"><h3>Устройства: задачи, сайты, файлы</h3>${devs || '<small>Не подключены</small>'}${rest > 0 ? `<a class="more" href="#nodes">Ещё ${rest}</a>` : ''}</section></div></div>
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
// drawMap joins the boxes with lines; their places are known only after layout.
function drawMap() {
  const map = $('netMap');
  if (!map || !map.offsetParent) return;
  const svg = map.querySelector('svg'),
    o = map.getBoundingClientRect();
  const at = (id) => {
    const el = $(id);
    if (!el) return null;
    const r = el.getBoundingClientRect();
    return { l: r.left - o.left, r: r.right - o.left, t: r.top - o.top, b: r.bottom - o.top, x: (r.left + r.right) / 2 - o.left, y: (r.top + r.bottom) / 2 - o.top };
  };
  const users = at('mapUsers'),
    lead = at('mapMain'),
    devs = at('mapDevs');
  const lines = [];
  // Narrow: boxes stand under each other, lines go down.
  const down = users && devs && devs.t > users.b;
  // A word on the line, where there is room for it.
  const label = (x, y, text, cls, room) => room > 96 && lines.push(`<text class="${cls}" x="${x}" y="${y - 8}">${text}</text>`);
  const join = (a, b, cls, text = '') => {
    if (!a || !b) return;
    if (down) {
      const y = (a.b + b.t) / 2;
      return lines.push(`<path class="${cls}" d="M${a.x} ${a.b}C${a.x} ${y} ${b.x} ${y} ${b.x} ${b.t}"/>`);
    }
    // A tall box is met at the height of the line.
    const y2 = b === devs ? Math.min(devs.b - 18, Math.max(devs.t + 18, a.y)) : b.y,
      x = (a.r + b.l) / 2;
    const from = b === devs ? at(a === lead ? 'mapMains' : 'mapGates')?.r || a.r : a.r;
    lines.push(`<path class="${cls}" marker-end="url(#tip-${cls})" d="M${a.r} ${a.y}C${x} ${a.y} ${x} ${y2} ${b.l - 7} ${y2}"/>`);
    if (text) label((from + b.l) / 2, y2, text, cls, b.l - from);
  };
  const gates = net().Gateways || [];
  gates.forEach((g, i) => {
    const p = at('mapGate' + i);
    if (!down || !i) join(users, down ? at('mapGates') : p, g.Lost && !down ? 'bad' : 'site');
    if (!down && !g.Lost && sitesOf(g)) join(p, devs, 'site', i ? '' : 'сайты');
  });
  const box = at('mapGates'),
    mainsBox = at('mapMains');
  if (gates.some((g) => !g.Lost) && box && mainsBox) lines.push(`<path class="ctl" d="M${box.x} ${box.b}V${mainsBox.t}"/>`);
  else join(users, down ? mainsBox : lead, 'site');
  join(down ? mainsBox : lead, devs, 'ctl', 'задачи');
  const tips = ['site', 'ctl', 'bad'].map((k) => `<marker id="tip-${k}" viewBox="0 0 8 8" refX="2" refY="4" markerWidth="7" markerHeight="7" markerUnits="userSpaceOnUse" orient="auto"><path class="tip ${k}" d="M0 0L8 4L0 8z"/></marker>`).join('');
  const html = `<defs>${tips}</defs>${lines.join('')}`;
  if (svg._html !== html) (svg.innerHTML = html), (svg._html = html);
}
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
  const block = (title, hint, control, content) => `<div class="block"><div class="head"><h2>${title}</h2><div class="headOps">${control}</div></div>${hint ? `<p class="hint">${hint}</p>` : ''}${content}</div>`;
  put(
    body,
    `${networkMap()}
${block(
  'Обмен между устройствами',
  `Файлы и сообщения задач передаются без участия Main, в зашифрованном виде, через TCP-порт 8791.${c.Fixed ? ' Адреса заданы переменной ORBITA_PEERS.' : ''}`,
  `<button type="button" class="ghost" data-net="check">${icon('repeat', 16)}Проверить</button><select data-exchange="" data-focus="ex-all" aria-label="Обмен в кластере">${[['on', 'Включён'], ['', 'По параметрам агентов'], ['off', 'Отключён']].map(([v, t]) => `<option value="${v}" ${mode === v ? 'selected' : ''}>${t}</option>`).join('')}</select>`,
  rows ? `<div class="hostlist exchange">${rows}</div>` : '<p class="quiet">Устройства не подключены.</p>',
)}
${block('Шлюзы', 'Принимают посетителей сайтов; сайты остаются доступны при недоступности Main. Шлюзом может стать любое устройство с публичным адресом: укажите домен, остальное настраивается автоматически.', `<button type="button" data-net="gateway">${icon('plus', 16)}Добавить шлюз</button>`, gates ? `<div class="hostlist">${gates}</div>` : '<p class="quiet">Шлюзы не подключены, запросы принимает Main.</p>')}
${block(
  'Управляющие узлы',
  'Резервный узел принимает управление при отказе основного.',
  `<button type="button" data-net="standby">${c.HA ? `${icon('plus', 16)}Добавить узел` : 'Настроить резервирование'}</button>`,
  `${c.HA && !spares().length ? '<p class="fit wait">Резерв отсутствует: при отказе Main управление не будет передано.</p>' : ''}${c.HA ? `<div class="hostlist">${mainRows()}</div>` : `<div class="hostlist">${nodeRow('busy', c.Host || 'Main', `Main ${esc(data.Version || '')}`, '<span class="statusTag">Управляет</span> <small class="muted">без резерва</small>')}</div>`}`,
)}`,
  );
  mapWatch.disconnect();
  if ($('netMap')) mapWatch.observe($('netMap'));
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
  for (const g of (c.Gateways || []).filter((g) => g.Lost)) add('bad', `Шлюз ${g.Name} не отвечает`, `Последний раз на связи ${since(g.Seen)}.${(c.Gateways || []).some((x) => !x.Lost) ? ' Запросы принимают остальные шлюзы при наличии балансировки.' : ''}`, open('settings'), 'Открыть');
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
# HTTPS: Caddy получает сертификаты сам. Другой веб-сервер не трогаем.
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
    echo "Caddy не принял настройку, прежняя возвращена. Направьте ${o.host} на http://127.0.0.1:8081 сами"
  fi
else
  echo "Направьте ${o.host} на http://127.0.0.1:8081 в вашем веб-сервере (без буферизации, с WebSocket)"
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
${setRow('Домен шлюза', 'Отдельное имя, запись DNS для которого вы можете создать.', `<input id="gdHost" required placeholder="${esc(hint)}" autocomplete="off" spellcheck="false" inputmode="url">`, 'gdHost')}
</div></section>
<p class="fit wait" id="gdBox" ${n?.Container ? '' : 'hidden'}>Агент работает в контейнере: порты 80 и 443 контейнера должны быть опубликованы.</p>
<div class="devActions">${name ? '' : '<button type="button" class="ghost" data-net="gateway-server">Отдельный сервер без агента</button>'}<span class="grow"></span><button class="primary">Сделать шлюзом</button></div></form>`,
    async () => {
      const device = name || $('gdName').value,
        host = punycode($('gdHost').value);
      if (!host.includes('.')) throw Error('Укажите доменное имя, например ' + hint);
      await act('gateway-device', { Name: device, Input: host });
      gatewayProgress(device, host);
    },
  );
  if ($('gdName')) {
    const sync = () => ($('gdBox').hidden = !data.Nodes.find((x) => x.Name === $('gdName').value)?.Container);
    $('gdName').onchange = sync;
    sync();
  }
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
  const other = c.DNS?.length ? `Сейчас домен указывает на ${esc(c.DNS.join(', '))}. ` : '';
  const steps = [];
  steps.push([
    dnsOK ? 'ok' : 'todo',
    'Запись DNS',
    dnsOK
      ? `${esc(c.Host)} указывает на ${esc((c.DNS || []).join(', ') || want)}.`
      : `${other}Создайте у регистратора домена запись:${record}Проверка повторяется автоматически. Обновление DNS занимает от минуты до нескольких часов.${c.DNS?.length ? `<p><button type="button" class="link" data-net="gateway-force" data-name="${esc(name)}" data-host="${esc(c.Host)}">Адрес верный, продолжить</button></p>` : ''}`,
  ]);
  const denied = {
    linux: ['Агент запущен не от root, поэтому система не даёт занять порты 80 и 443. Выполните на устройстве один раз:', "echo 'net.ipv4.ip_unprivileged_port_start=80' | sudo tee /etc/sysctl.d/50-orbita-gateway.conf && sudo sysctl --system"],
  }[n?.OS] || ['Система не разрешает агенту занять порты 80 и 443.', ''];
  const ports = !dnsOK ? 'wait' : !e.State || e.State === 'wait' ? 'run' : e.State === 'denied' || e.State === 'busy' ? 'bad' : 'ok';
  steps.push([
    ports,
    'Порты 80 и 443',
    ports === 'ok' ? 'Заняты шлюзом.' : ports === 'wait' ? 'Будут открыты после проверки DNS.' : ports === 'run' ? 'Устройство получает настройку…' : e.State === 'denied' ? `${denied[0]}${denied[1] ? cmdBox('gdPorts', denied[1]) : ''}` : `Порт ${esc((e.Detail || '').replace(/^.*:/, ''))} занят другой программой, например веб-сервером. Остановите её или выберите другое устройство; попытка повторяется каждые 10 секунд.`,
  ]);
  const cert = ports !== 'ok' ? 'wait' : e.State === 'on' ? 'ok' : e.Detail ? 'bad' : 'run';
  steps.push([cert, 'Сертификат HTTPS', cert === 'ok' ? 'Получен, продлевается автоматически.' : cert === 'run' ? 'Оформляется в Let’s Encrypt, обычно до минуты.' : cert === 'wait' ? 'Оформляется после открытия портов.' : `Не получен. Обычно это означает, что порты 80 и 443 закрыты межсетевым экраном или не перенаправлены на роутере. Следующая попытка будет выполнена автоматически.<p class="hint">${esc(e.Detail)}</p>`]);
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
    return `${s.done ? `<p class="fit">Шлюз работает. Сайты доступны через ${esc(s.host)} и остаются доступны при отказе Main.</p>` : ''}${s.online ? '' : '<p class="fit wait">Устройство не в сети.</p>'}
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
    return modal('Новый шлюз', '<p class="prose">Отдельному серверу требуется адрес, по которому он найдёт Main. Укажите публичный адрес с HTTPS: «Настройки → Общие».</p><div class="actions"><a class="button primary" href="#settings">Открыть настройки</a></div>');
  formModal(
    'Шлюз на отдельном сервере',
    `<form class="devSet"><p class="prose">Для сервера Linux с публичным адресом, на котором не нужен агент. Настройку выполняет сценарий; адреса Main он получает автоматически.</p>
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
      if (list.includes(url)) throw Error('Адрес шлюза совпадает с адресом Main. Возникла бы циклическая переадресация');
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
    `<p class="prose">Резервный узел автоматически принимает управление: через 2–3 секунды после сбоя программы, через 10–15 секунд после отказа сервера. Требуются общий каталог и общая база данных.</p>
<div class="start inDialog"><ol>
${step(pg, 'Общая PostgreSQL', pg ? 'Main уже хранит состояние в PostgreSQL. База данных должна быть доступна со второго сервера.' : 'Состояние хранится в файле. Перенесите его в PostgreSQL: раздел 2.6 руководства.')}
${step(c.HA, 'Режим -ha у этого Main', c.HA ? 'Включён.' : 'Перезапустите этот Main командой ниже с адресом main-a.')}
${step(spares().length > 0, 'Резервный узел', spares().length ? `Готовы: ${esc(spares().map((m) => m.Host).join(', '))}.` : 'Состояние обновится после запуска.')}
</ol></div>
<h3>Общий каталог</h3><p class="hint">Каталог <code>${esc(state.replace(/\/[^/]*$/, '') || '.')}</code> должен быть одним и тем же на обоих серверах: сетевой диск. Копия каталога не допускается.</p>
<h3>Команда для каждого сервера</h3>${cmdBox('haRun', run(c.HA ? 'b' : 'a'))}
<p class="hint">Переменные окружения (<code>main.env</code>, <code>database.env</code>) у всех Main одинаковые: скопируйте файлы. Запускайте под systemd или Docker с автоматическим перезапуском. Устройства и посетители подключаются через шлюз.</p>`,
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
        if (!(await ask(`Отключить шлюз на устройстве ${name}?`, 'Посетители, пришедшие по его адресу, не получат ответа. Устройство останется в кластере.', 'Отключить'))) return;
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
        toast('Группа запущена заново');
        if (j?.ID) await openJob(j.ID);
      }
    }
  } catch (err) {
    b.disabled = false;
    fail(err);
  }
});
