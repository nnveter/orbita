'use strict';
/* Drawing without blinking. The panel makes the whole markup of a block again
   when any figure changes; morph brings the page to that markup by touching
   only what differs. Nodes stay, and with them what belongs to the person and
   the browser: unfolded blocks, scrolling, focus, a selection, typed text and
   running animations. */

// What names a node among its siblings, so that a list is reordered and not
// rewritten.
function nodeKey(n) {
  if (n.nodeType !== 1) return '';
  const d = n.dataset || {};
  const k = n.id || d.key || d.focus || d.open || d.chainrow || d.node || d.seg || d.fopen || d.file || d.id || d.name;
  return k ? n.nodeName + '#' + k : '';
}
const firstClass = (n) => (n.nodeType === 1 ? (n.getAttribute('class') || '').trim().split(/\s+/)[0] : '');
const alike = (a, b) => a.nodeName === b.nodeName && !nodeKey(a) && !nodeKey(b);

// What the page itself sets on an open explanation: its place and state.
const ownAttribute = (n, name) => (name === 'style' && n.classList.contains('tipBox')) || (name === 'aria-expanded' && n.classList.contains('tip'));

function morphAttributes(old, next, reset) {
  const was = {};
  for (const { name, value } of [...old.attributes]) {
    was[name] = value;
    // Whether a block is unfolded is up to the person; the markup only says
    // how it begins, until it says something else.
    if (name === 'open' && old.nodeName === 'DETAILS') continue;
    if (ownAttribute(old, name)) continue;
    if (!next.hasAttribute(name)) old.removeAttribute(name);
  }
  for (const { name, value } of [...next.attributes]) {
    if (name === 'open' && old.nodeName === 'DETAILS') continue;
    if (ownAttribute(old, name)) continue;
    if (was[name] !== value) old.setAttribute(name, value);
  }
  if (old.nodeName === 'DETAILS') {
    const open = next.hasAttribute('open');
    if (old._open !== undefined && old._open !== open) old.open = open;
    old._open = open;
  }
  if (old.nodeName === 'INPUT') {
    // The state of a control follows the markup only when the markup changed.
    if (old.type === 'checkbox' || old.type === 'radio') {
      const on = next.hasAttribute('checked');
      if (reset || on !== 'checked' in was) old.checked = on;
    } else if (old.type !== 'file') {
      const value = next.getAttribute('value') ?? '';
      if (reset ? old.value !== value : value !== (was.value ?? '') && old !== document.activeElement) old.value = value;
    }
  }
}

function morphNode(old, next, reset) {
  if (old.nodeType !== 1) {
    if (old.nodeValue !== next.nodeValue) old.nodeValue = next.nodeValue;
    return;
  }
  const chosen = old.nodeName === 'SELECT' ? markedOption(old) : null;
  morphAttributes(old, next, reset);
  // The inside of such a block is drawn by its own code.
  if (next.hasAttribute('data-own')) return;
  if (old.nodeName === 'TEXTAREA') {
    if (reset || old.defaultValue !== next.defaultValue) {
      old.defaultValue = next.defaultValue;
      if (reset || old !== document.activeElement) old.value = next.defaultValue;
    }
    return;
  }
  const value = old.nodeName === 'SELECT' ? old.value : null;
  morphChildren(old, next, reset);
  if (value !== null) {
    const want = markedOption(old);
    if (reset || want !== chosen) old.value = want;
    else if (old.value !== value && [...old.options].some((o) => o.value === value)) old.value = value;
  }
  if (old._html !== undefined) old._html = undefined; // its own cache is out of date
}
const markedOption = (s) => ([...s.options].find((o) => o.hasAttribute('selected')) || s.options[0])?.value;

function place(parent, node, before) {
  if (node === before) return;
  // moveBefore keeps focus and animations of a node that changes its place.
  if (node.isConnected && parent.moveBefore) parent.moveBefore(node, before);
  else parent.insertBefore(node, before);
}

function morphChildren(old, next, reset) {
  const fresh = [...next.childNodes];
  const keyed = new Map(),
    wanted = new Set();
  for (const n of old.childNodes) {
    const k = nodeKey(n);
    if (k) keyed.has(k) ? keyed.get(k).push(n) : keyed.set(k, [n]);
  }
  for (const n of fresh) wanted.add(nodeKey(n));
  let at = old.firstChild;
  const skip = () => {
    // Nodes that are not wanted any more make way.
    while (at && nodeKey(at) && !wanted.has(nodeKey(at))) {
      const gone = at;
      at = at.nextSibling;
      gone.remove();
    }
  };
  fresh.forEach((n, i) => {
    skip();
    const k = nodeKey(n);
    let match = null;
    if (k) {
      match = keyed.get(k)?.shift() || null;
    } else if (at && alike(at, n)) {
      const c = firstClass(n);
      if (firstClass(at) === c) match = at;
      else {
        // Another class may be another state of this node, or another node
        // put before it: look whether either one is met further on.
        let later = at.nextSibling;
        while (later && !(alike(later, n) && firstClass(later) === c)) later = later.nextSibling;
        const stays = fresh.slice(i + 1).some((x) => alike(at, x) && firstClass(x) === firstClass(at));
        match = later || (stays ? null : at);
      }
    } else if (at) {
      let later = at.nextSibling;
      while (later && !(alike(later, n) && firstClass(later) === firstClass(n))) later = later.nextSibling;
      match = n.nodeType === 1 ? later : null;
    }
    if (!match) {
      old.insertBefore(n, at);
      return;
    }
    if (match === at) at = at.nextSibling;
    else if (k) place(old, match, at);
    else {
      // What lies between is gone from the markup, unless it has a name.
      while (at && at !== match) {
        const between = at;
        at = at.nextSibling;
        if (!nodeKey(between) || !wanted.has(nodeKey(between))) between.remove();
      }
      at = match.nextSibling;
    }
    morphNode(match, n, reset);
  });
  while (at) {
    const gone = at;
    at = at.nextSibling;
    gone.remove();
  }
}

// listen replaces the handler it set before: a node that stays when its block
// is drawn again must not answer twice.
function listen(el, type, fn) {
  if (!el) return;
  const mine = (el._listeners ||= {});
  if (mine[type]) el.removeEventListener(type, mine[type]);
  el.addEventListener(type, (mine[type] = fn));
}

// morph draws html inside el. With reset the fields of forms return to what
// the markup says, as after saving or cancelling.
function morph(el, html, reset = false) {
  const t = document.createElement('template');
  const svg = el.namespaceURI === 'http://www.w3.org/2000/svg';
  t.innerHTML = svg ? `<svg>${html}</svg>` : html;
  morphChildren(el, svg ? t.content.firstChild : t.content, reset);
}
