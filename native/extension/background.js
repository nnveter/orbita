// The service worker only keeps the offscreen page alive: the browser stops
// service workers after half a minute, the page works until it is closed.
import { load } from './settings.js';

let queue = Promise.resolve();
// One change at a time: only one offscreen page may exist.
const sync = () => (queue = queue.then(apply).catch((e) => console.error(e)));

async function apply() {
  const settings = await load();
  const open = (await chrome.runtime.getContexts({ contextTypes: ['OFFSCREEN_DOCUMENT'] })).length > 0;
  if (!settings.on) {
    if (open) await chrome.offscreen.closeDocument();
    badge({ state: 'off' });
  } else if (!open) {
    await chrome.offscreen.createDocument({ url: 'offscreen.html', reasons: ['WORKERS'], justification: 'Вычисления кластера в фоновых потоках' });
  } else {
    await chrome.runtime.sendMessage({ to: 'agent', type: 'settings', settings });
  }
}

function badge(s) {
  const [text, color] = { online: [s.tasks ? String(s.tasks) : '', '#3d3bf3'], off: ['', '#646a76'], connecting: ['…', '#646a76'] }[s.state] || ['!', '#cf3745'];
  chrome.action.setBadgeText({ text });
  chrome.action.setBadgeBackgroundColor({ color });
}

chrome.runtime.onMessage.addListener((m, _, reply) => {
  if (m.to !== 'background') return;
  if (m.type === 'settings') {
    load().then(reply);
    return true;
  }
  if (m.type === 'apply') {
    sync().then(() => reply(true));
    return true;
  }
  if (m.type === 'status') badge(m.status);
});
chrome.runtime.onInstalled.addListener(sync);
chrome.runtime.onStartup.addListener(sync);
// Brings the page back if the browser closed it.
chrome.alarms.get('keep').then((a) => a || chrome.alarms.create('keep', { periodInMinutes: 1 }));
chrome.alarms.onAlarm.addListener(async () => {
  if (!(await chrome.runtime.getContexts({ contextTypes: ['OFFSCREEN_DOCUMENT'] })).length) sync();
});
