// The page a phone opens from the QR code: it hands out the Android app and
// passes the address and the key on to it. The key is in the part after "#",
// which browsers do not send, and is taken out of the address bar at once.
const $ = (id) => document.getElementById(id);
const problem = (text) => {
  $('problem').textContent = text;
  $('problem').hidden = !text;
};

let hash = location.hash;
try {
  // The browser may drop the tab while the app is being installed.
  if (hash) sessionStorage.setItem('connect', hash);
  else hash = sessionStorage.getItem('connect') || '';
} catch {}
const missing = new URLSearchParams(location.search).has('missing');
history.replaceState(null, '', '/connect');

const part = hash.slice(1).split('.');
if (part.length !== 7 || part[0] !== '1') $('lead').textContent = 'Ссылка неполная или устарела. Отсканируйте QR-код в панели повторно: «Подключить устройство», затем Android.';
else start();

function start() {
  const link = location.origin + '/connect' + hash;
  let name = '';
  try {
    name = new TextDecoder().decode(Uint8Array.from(atob(part[2].replace(/-/g, '+').replace(/_/g, '/')), (c) => c.charCodeAt(0)));
  } catch {}
  $('lead').textContent = part[5].includes('s') || !name ? 'Телефон будет подключён к кластеру.' : `Телефон будет подключён к кластеру под именем ${name}.`;
  $('steps').hidden = $('manual').hidden = false;
  if (!/Android/.test(navigator.userAgent)) problem('Откройте эту страницу на телефоне с Android.');
  else if (missing) problem('Приложение не найдено. Сначала установите его.');
  // Naming the package keeps the key from other apps. Without the app the
  // browser comes back here.
  $('open').href = `intent://connect?u=${encodeURIComponent(link)}#Intent;scheme=orbita;package=org.orbita.agent;S.browser_fallback_url=${encodeURIComponent(location.origin + '/connect?missing')};end`;
  $('copy').onclick = async () => {
    try {
      await navigator.clipboard.writeText(link);
      $('copy').textContent = 'Скопировано';
    } catch {
      prompt('Ссылка подключения', link);
    }
  };
  $('apk').onclick = async () => {
    const b = $('apk');
    b.disabled = true;
    b.textContent = 'Скачиваем…';
    problem('');
    try {
      const r = await fetch('/agent/android-apk', { headers: { Authorization: 'Bearer ' + part[1] } });
      if (!r.ok) throw new Error(r.status === 401 ? 'Срок действия ключа истёк. Создайте новый ключ в панели.' : await r.text());
      const a = document.createElement('a');
      a.href = URL.createObjectURL(new Blob([await r.arrayBuffer()], { type: 'application/vnd.android.package-archive' }));
      a.download = 'orbita.apk';
      a.click();
      setTimeout(() => URL.revokeObjectURL(a.href), 60000);
    } catch (e) {
      problem(e instanceof TypeError ? 'Нет связи с Main. Проверьте подключение к интернету и повторите попытку.' : e.message);
    }
    b.disabled = false;
    b.textContent = 'Скачать приложение';
  };
}
