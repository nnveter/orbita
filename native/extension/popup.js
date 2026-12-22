import { load, save } from './settings.js';

const $ = (id) => document.getElementById(id);
const plural = (n, one, few, many) => `${n} ${n % 10 === 1 && n % 100 !== 11 ? one : n % 10 >= 2 && n % 10 <= 4 && (n % 100 < 12 || n % 100 > 14) ? few : many}`;
const labels = { online: 'Свободно', connecting: 'Подключение…', offline: 'Нет связи', denied: 'Доступ закрыт', off: 'Выключено' };
let settings;

const apply = () => chrome.runtime.sendMessage({ to: 'background', type: 'apply' });

function show(status) {
  $('state').textContent = status.state === 'online' && status.tasks ? `Выполняет ${plural(status.tasks, 'задачу', 'задачи', 'задач')}` : labels[status.state];
  $('error').textContent = status.error || '';
  $('error').hidden = !status.error;
  // Set when connecting and in the panel, only shown here.
  const { cpu, mib } = status.limits || settings;
  $('limits').textContent = `Отдано кластеру: ${cpu} CPU, ${(mib / 1024).toLocaleString('ru-RU', { maximumFractionDigits: 2 })} ГиБ памяти`;
  $('done').textContent = status.done ? `Выполнено: ${status.done}` : '';
  $('tasks').replaceChildren(
    ...(status.list || []).map((t) => {
      const li = document.createElement('li');
      const [name, cpu] = [document.createElement('span'), document.createElement('span')];
      name.textContent = t.name;
      cpu.textContent = `${t.cpu} CPU`;
      li.append(name, cpu);
      return li;
    }),
  );
}
async function refresh() {
  settings = await load();
  $('name').textContent = $('name').title = settings.name;
  $('on').checked = settings.on;
  $('panel').href = settings.server;
  // Nobody answers while the agent is off or only starting.
  const status = settings.on && (await chrome.runtime.sendMessage({ to: 'agent' }).catch(() => null));
  show(status || { state: settings.on ? 'connecting' : 'off' });
}

chrome.runtime.onMessage.addListener((m) => {
  if (m.to === 'popup' && settings?.on) show(m.status);
});
$('on').onchange = async () => {
  await save({ on: $('on').checked });
  await apply();
  refresh();
};
refresh();
