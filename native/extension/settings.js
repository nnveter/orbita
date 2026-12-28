// What Main wrote into the archive (config.json) and what this browser keeps:
// whether it is on, its name and session. Limits are changed in the panel.
const random = (n) => Array.from(crypto.getRandomValues(new Uint8Array(n)), (b) => 'abcdefghijklmnopqrstuvwxyz234567'[b & 31]).join('');
const brands = { 'Microsoft Edge': 'edge', Opera: 'opera', YaBrowser: 'yandex', Brave: 'brave' };
const browserName = () => brands[(navigator.userAgentData?.brands || []).find((b) => brands[b.brand])?.brand] || 'chrome';

// The whole computer. navigator.deviceMemory is rounded and capped, so it only
// stands in where the system API is missing.
async function measure() {
  const info = await chrome.system?.memory?.getInfo().catch(() => null);
  return { CPU: navigator.hardwareConcurrency || 2, MiB: info?.capacity ? Math.floor(info.capacity / 2 ** 20) : (navigator.deviceMemory || 4) * 1024 };
}

export async function load() {
  const config = await (await fetch(chrome.runtime.getURL('config.json'))).json();
  let s = await chrome.storage.local.get(['on', 'key', 'name', 'session']);
  // A name belongs to the key it first connected with, so another key gets
  // another name. The session outlives restarts of the browser: Main knows
  // the agent at once instead of waiting until the old connection expires.
  if (s.key !== config.Key) {
    const fresh = { on: true, key: config.Key, name: config.Shared ? `${browserName()}-${random(5)}` : config.Name, session: random(26) };
    await chrome.storage.local.set(fresh);
    s = fresh;
  }
  const capacity = await measure();
  return {
    on: s.on,
    server: config.Server,
    key: config.Key,
    name: s.name,
    session: s.session,
    // "All resources" leaves the system the same reserve as the native agent.
    cpu: Math.min(capacity.CPU, config.CPU || capacity.CPU),
    mib: Math.min(capacity.MiB, config.MiB || capacity.MiB - Math.min(2048, Math.floor(capacity.MiB / 10))),
    capacity,
    version: config.Version,
    level: config.Level,
    engine: config.Engine || '',
    engineSum: config.EngineSum || '',
  };
}

export const save = (change) => chrome.storage.local.set(change);
