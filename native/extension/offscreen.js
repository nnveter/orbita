// Connects the agent, which runs in a worker (timers of hidden pages are
// slowed down, those of workers are not), with the rest of the extension.
const agent = new Worker('agent.js', { type: 'module' });
let status = { state: 'connecting', tasks: 0, done: 0 };
agent.onmessage = (e) => {
  status = e.data;
  chrome.runtime.sendMessage({ to: 'background', type: 'status', status }).catch(() => {});
  chrome.runtime.sendMessage({ to: 'popup', type: 'status', status }).catch(() => {}); // no popup is open
};
chrome.runtime.onMessage.addListener((m, _, reply) => {
  if (m.to !== 'agent') return;
  if (m.type === 'settings') agent.postMessage(m.settings);
  reply(status);
});
agent.postMessage(await chrome.runtime.sendMessage({ to: 'background', type: 'settings' }));
