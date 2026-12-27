// Runs the scripts of the panel without a browser and checks what needs no
// page: a description must come out of the form with the same meaning.
// Called by TestPanelForm: node testdata/panel.js web < descriptions.json
const fs = require('fs'),
  vm = require('vm'),
  path = require('path');
const stub = new Proxy(function () {}, {
  get: (t, k) => (k === Symbol.toPrimitive ? () => '' : k === Symbol.iterator ? function* () {} : k === 'length' ? 0 : stub),
  set: () => true,
  apply: () => stub,
  construct: () => stub,
  has: () => true,
});
const store = {};
const box = {
  document: stub, navigator: stub, history: stub, matchMedia: () => stub, addEventListener() {}, removeEventListener() {}, scrollTo() {}, setTimeout: () => 0, clearTimeout() {}, setInterval: () => 0, clearInterval() {},
  location: { hash: '', origin: 'http://x', protocol: 'http:', pathname: '/', search: '' },
  localStorage: { getItem: (k) => store[k] ?? null, setItem: (k, v) => (store[k] = v), removeItem: (k) => delete store[k] },
  fetch: () => new Promise(() => {}), console, structuredClone, URL, URLSearchParams, Intl, TextEncoder, TextDecoder, AbortController, crypto: globalThis.crypto, Event: class {}, EventSource: class {}, MutationObserver: class { observe() {} }, innerWidth: 1000, innerHeight: 1000, performance, requestAnimationFrame() {}, ResizeObserver: class { observe() {} }, IntersectionObserver: class { observe() {} }, CSS: stub, Element: class {}, HTMLElement: class {},
};
box.sessionStorage = box.localStorage;
box.window = box.self = box.globalThis = box;
vm.createContext(box);
const dir = process.argv[2];
// What theme.js, left out here, tells the others.
let code = "const LANG = 'ru', LOCALE = 'ru-RU', LANGUAGES = [];\n";
for (const [, f] of fs.readFileSync(path.join(dir, 'index.html'), 'utf8').matchAll(/<script (?:defer )?src="\/([\w-]+\.js)"/g)) if (f !== 'theme.js') code += fs.readFileSync(path.join(dir, f), 'utf8') + '\n';
const docs = JSON.parse(fs.readFileSync(0, 'utf8'));
code += `
;data = { Jobs: [], Nodes: [], Storage: { Files: [], Folders: [] }, Settings: {}, Me: { Role: 'admin' }, Agents: {} };
globalThis.__out = {
  form: ${JSON.stringify(docs)}.map((doc) => {
    draft = freshDraft();
    const ok = openDocInForm(doc, null);
    return { ok, gap: formGap, scenario: draft.scenario, back: ok ? draftDoc() : null };
  }),
  cards: deviceExtra({ Name: 'pc', Level: 13, Cards: [{ Index: 0, Name: 'A', MiB: 10, Used: 1 }, { Index: 1, Name: 'B', MiB: 10, Used: 1, Load: 0, Temp: 45 }] }),
};`;
vm.runInContext(code, box);
process.stdout.write(JSON.stringify(box.__out));
