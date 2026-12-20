'use strict';
const paths = {
  grid: 'M3 3h7v7H3z M14 3h7v7h-7z M3 14h7v7H3z M14 14h7v7h-7z',
  monitor: 'M4 4h16q2 0 2 2v10q0 2-2 2H4q-2 0-2-2V6q0-2 2-2M12 18v3M8 21h8',
  server: 'M3 3h18v7H3z M3 14h18v7H3z M6 6.5h2 M6 17.5h2',
  list: 'M9 5h12M9 12h12M9 19h12M3 5l1 1 2-2M3 12l1 1 2-2M3 19l1 1 2-2',
  exit: 'M10 4H5q-2 0-2 2v12q0 2 2 2h5 M10 12h11 M16 7l5 5-5 5',
  moon: 'M21 13A9 9 0 1 1 11 3a8 8 0 0 0 10 10Z',
  sun: 'M17 12a5 5 0 1 1-10 0 5 5 0 0 1 10 0M12 2v2m0 16v2M2 12h2m16 0h2M5 5l1 1m12 12 1 1M5 19l1-1M18 6l1-1',
  help: 'M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0 M9 9a3 3 0 1 1 5 2.2Q12 12 12 14 M12 17h.01',
  info: 'M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0M12 11v5m0-9h.01',
  arrow: 'M4 12h16M14 6l6 6-6 6',
  chevron: 'M9 6l6 6-6 6',
  plus: 'M5 12h14M12 5v14',
  search: 'M18 10.5A7.5 7.5 0 1 1 3 10.5a7.5 7.5 0 1 1 15 0M16 16l5 5',
  connect: 'M19 11V6a2 2 0 0 0-2-2H4a2 2 0 0 0-2 2v9a2 2 0 0 0 2 2h8M10 17v3M6 20h6M18 14v8m-4-4h8',
  expand: 'M9 4H4v5M15 4h5v5M4 15v5h5m6 0h5v-5',
  key: 'M21 8a6 6 0 1 0-11.6 2.3L2 17.7V22h4v-3h3v-3h2l2.4-2.3A6 6 0 0 0 21 8M16 7h.01',
  eye: 'M2 12Q12 -4 22 12Q12 28 2 12ZM15 12a3 3 0 1 1-6 0 3 3 0 1 1 6 0',
  hide: 'M3 3l18 18M10 5q7-1 12 7l-3 4M6 6q-2 2-4 6 6 10 14 6',
  close: 'M6 6l12 12M6 18 18 6',
  gpu: 'M2 5h20v13H2zM5 18v2h9v-2M11 11.5a3 3 0 1 1-6 0 3 3 0 1 1 6 0M15 10h4m-4 3h4',
  cpu: 'M5 5h14v14H5zM9 9h6v6H9zM9 2v3m6-3v3M9 19v3m6-3v3M2 9h3m-3 6h3M19 9h3m-3 6h3',
  ram: 'M2 6h20v10H2z M5 10v2m4-2v2m6-2v2m4-2v2M5 16v2m4-2v2m6-2v2m4-2v2',
  wasm: 'M12 2l9 5v10l-9 5-9-5V7zM3 7l9 5 9-5m-9 5v10m-5-17 9 5',
  local: 'M3 4h18v16H3zM7 9l3 3-3 3m6 0h4',
  pi: 'M4 8q1-3 4-3h13M10 5q0 12-4 14M16 5v11q0 5 5 2',
  running: 'M12 2a10 10 0 1 0 10 10M12 6v6l4 2M17 3l.1.1M21 7l.1.1',
  done: 'M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0M7 12l3.5 3.5L17 9',
  pending: 'M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0M12 6v6l4 2',
  failed: 'M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0M12 7v6m0 4h.01',
  cancelled: 'M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0M9 9l6 6m-6 0 6-6',
  copy: 'M9 9h12v12H9zM5 15H3V3h12v2',
  download: 'M3 16v5h18v-5M12 3v13M7 11l5 5 5-5',
  pause: 'M7 5v14m10-14v14',
  play: 'M6 4l13 8-13 8z',
  repeat: 'M20 7H8q-5 0-5 6m13-10 4 4-4 4M4 17h12q5 0 5-6M8 21l-4-4 4-4',
};
const icon = (name) =>
  `<svg class="ico" width="20" height="20" aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="${paths[name] || paths.grid}"/></svg>`;
document.querySelectorAll('[data-icon]').forEach((n) => (n.innerHTML = icon(n.dataset.icon)));
document.querySelectorAll('.host').forEach((n) => (n.textContent = location.host));

// Reusable isometric tiles, built from light, side and top faces.
const gradients = {
  lid: ['#a4d5ff', '#5277fb'],
  front: ['#638bff', '#3654db'],
  edge: ['#2742bb', '#1e339d'],
  bevel: ['#e8f2ff', '#acbee7'],
  slab: ['#fff', '#e4ecff'],
  screen: ['#1b2e68', '#3e65d3'],
};
const defs = Object.entries(gradients)
  .map(
    ([id, [a, b]]) =>
      `<linearGradient id="${id}" x2="90%" y2="100%"><stop stop-color="${a}"/><stop offset="1" stop-color="${b}"/></linearGradient>`,
  )
  .join('');
const tile = (y, blue) => `<g transform="translate(0 ${y})">
<path d="M-57 0v13q0 4 5 7l46 24q6 3 12 0l46-24q5-3 5-7V0Z" fill="url(#${blue ? 'front' : 'bevel'})"/>
<path d="M0 29v16q3 0 6-1l46-24q5-3 5-7V0Z" fill="${blue ? 'url(#edge)' : '#99b1df'}"/>
<path d="M-52 -5l46-24q6-3 12 0L52-5q10 5 0 10L6 29q-6 3-12 0L-52 5q-10-5 0-10Z" fill="url(#${blue ? 'lid' : 'slab'})" stroke="${blue ? '#a1c6ff' : '#fff'}" stroke-width="1.6"/>
${blue ? '<path d="M-48 12l17 9" stroke="#bae7ff" stroke-width="3" stroke-linecap="round"/><circle cx="44" cy="15" r="2.4" fill="#6affd7"/><circle cx="36" cy="19" r="2" fill="#82acff"/>' : ''}</g>`;
document.body.insertAdjacentHTML(
  'afterbegin',
  `<svg width="0" height="0" style="position:absolute" aria-hidden="true"><defs>${defs}
<g id="mainArt">
${tile(6, true)}${tile(-15, true)}${tile(-36, true)}
<g transform="translate(0,-36) scale(1,.54)"><circle r="16" stroke="white" fill="none" stroke-width="3"/><ellipse rx="25" ry="9" stroke="white" fill="none" stroke-width="3" transform="rotate(-32)"/><circle r="4" fill="white"/></g></g>
<g id="pcArt">
<path d="M-68 17v5l62 32q5 3 11 0l61-32v-6Z" fill="url(#bevel)"/>
<path d="M-68 17l62 31q6 3 11 0l61-32L3-15Z" fill="url(#slab)" stroke="#fff"/>
<path d="M-50 17l35 18 51-26-35-18Z" fill="#819ddb"/>
<path d="M-43 21L8 -5M-36 25L15 -1M-29 29L22 3M-22 33L29 7" stroke="#d7e5ff" stroke-width="2"/>
<path d="M-3 33l14 7 22-11-14-7Z" fill="#c0d0f0"/>
<g transform="matrix(1 -.5 -.12 1 -59 -49)"><rect x="-2" y="0" width="73" height="67" rx="5" fill="#91addd"/><rect x="1" y="2" width="70" height="65" rx="4" fill="#344678" stroke="#c3d6fd"/><rect x="5" y="6" width="62" height="56" rx="2" fill="url(#screen)"/>
<path d="M12 16l6 6-6 6m10 0h11" stroke="#a9f6fc" fill="none" stroke-width="3" stroke-linecap="round"/><path d="M13 39h40m-40 7h26m-26 7h34" stroke="#90baff" stroke-width="2" stroke-linecap="round"/></g>
<path d="M26 41l10-5" stroke="#5279d9" stroke-width="2"/></g>
</defs></svg>`,
);
const art = (name) =>
  `<svg aria-hidden="true" viewBox="-82 -90 164 160" class="machine"><use href="#${name}Art"/></svg>`;
const cable = `<svg class="cable" viewBox="0 0 300 60" preserveAspectRatio="none" aria-hidden="true"><path d="M0 30H300" stroke="currentColor" stroke-width="2" stroke-dasharray="5 6"/><path class="pulse" d="M0 30H300" stroke="currentColor" stroke-width="5" stroke-linecap="round" stroke-dasharray="5 305"/></svg>`;
document.getElementById('coverArt').innerHTML =
  `<div>${art('main')}</div>${cable}<div>${art('pc')}</div>`;
