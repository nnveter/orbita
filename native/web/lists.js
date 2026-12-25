/* Files of the storage come from Main in pages. This keeps what was asked:
   single items by their IDs, the names of folders, and rows to choose from. */

const filesRev = () => data?.Storage?.Totals?.Rev || '';
const hasFiles = () => {
  const t = data?.Storage?.Totals || {};
  return !!(t.Files || t.S3Files || t.Shared);
};
const listFiles = async (List) => {
  const r = await api('storage/list', { List });
  for (const f of r.Files) keepItem(f);
  return r;
};

/* Items: a file, or folder:PATH with everything below it */
const storedItems = new Map(); // ID → { rev, item }: item is null when it is gone
let itemsWanted = new Set(),
  itemsTimer = 0;
const keepItem = (f) => storedItems.set(f.ID, { rev: filesRev(), item: f.Deleted ? null : f, file: f });
const folderItem = (d) => ({ ID: 'folder:' + d.Path, Name: d.Path, folder: true, Size: d.Size, Chunks: d.Chunks, Files: d.Count });
// storedItem returns undefined until the answer comes; then the page is drawn
// again. An answer about an earlier list stays in use while a new one is asked.
function storedItem(id) {
  if (!id || typeof id !== 'string' || !data?.Storage || isPh(id) || !/^(folder:.+|[A-Za-z0-9_-]{16,64})$/.test(id)) return null;
  const have = storedItems.get(id);
  if (have?.rev !== filesRev()) {
    itemsWanted.add(id);
    itemsTimer ||= setTimeout(askItems, have ? 3000 : 20);
  }
  return have?.item;
}
async function askItems() {
  const asked = [...itemsWanted],
    rev = filesRev();
  itemsWanted = new Set();
  itemsTimer = 0;
  const before = JSON.stringify(asked.map((id) => storedItems.get(id)?.item));
  const ids = asked.filter((id) => !id.startsWith('folder:'));
  try {
    const got = ids.length ? new Map((await listFiles({ IDs: ids })).Files.map((f) => [f.ID, f])) : new Map();
    for (const id of ids) if (!got.has(id)) storedItems.set(id, { rev, item: null });
    for (const id of asked.filter((x) => x.startsWith('folder:'))) {
      const r = await listFiles({ Section: 'all', Deep: true, Data: true, Only: 'folders', Pick: id, Limit: 1 });
      storedItems.set(id, { rev, item: r.Picked ? folderItem(r.Picked) : null });
    }
  } catch {
    return; // asked again with the next update
  }
  if (JSON.stringify(asked.map((id) => storedItems.get(id)?.item)) === before) return;
  nameItems(asked);
  if (view === 'new') redrawNew();
  else render();
}
// Open dialogs are not drawn anew: names take the places of their IDs there.
function nameItems(ids) {
  const named = ids.map((id) => [id, storedItems.get(id)?.item?.Name]).filter(([, n]) => n);
  if (!named.length) return;
  for (const d of document.querySelectorAll('dialog[open]')) {
    const w = document.createTreeWalker(d, NodeFilter.SHOW_TEXT);
    while (w.nextNode()) for (const [id, n] of named) if (w.currentNode.data.includes(id)) w.currentNode.data = w.currentNode.data.replaceAll(id, n);
  }
}

/* Names of folders for fields with suggestions */
const folderNames = { rev: null, list: [] };
function folderOptions(prefix = '') {
  if (folderNames.rev !== filesRev() && data?.Storage) {
    folderNames.rev = filesRev();
    listFiles({ Section: 'all', Deep: true, Only: 'folders', Limit: 1000 })
      .then((r) => {
        folderNames.list = r.Folders.map((d) => d.Path);
        for (const el of document.querySelectorAll('datalist[data-folders]')) put(el, folderOptions(el.dataset.folders));
      })
      .catch(() => (folderNames.rev = null));
  }
  return folderNames.list.map((p) => `<option value="${esc(prefix + p)}">`).join('');
}

/* Choosing: rows of files and folders for a query */
// folders: true for folders only, false for files only, null for both.
async function searchItems(query, folders = null, limit = 100) {
  const r = await listFiles({ Section: 'all', Deep: true, Data: true, Query: query, Sort: 'new', Limit: limit, Only: folders ? 'folders' : folders === false ? 'files' : '' });
  return { rows: [...r.Folders.map(folderItem), ...r.Files], total: r.TotalFolders + r.Total };
}
const itemNote = (x) => `${x.folder ? count(x.Files, 'файл', 'файла', 'файлов') + ', ' : ''}${size(x.Size)}`;
const moreItems = (r) => (r.total > r.rows.length ? `<p class="hint">Показаны ${r.rows.length} из ${nf(r.total, 0)}. Уточните запрос.</p>` : '');
// itemSearch fills box with rows for what is typed into input.
function itemSearch(input, box, folders, row, empty = 'Ничего не найдено.') {
  let turn = 0,
    timer = 0;
  const paint = async () => {
    const me = ++turn;
    try {
      const r = await searchItems(input.value, folders);
      if (me === turn && box.isConnected) put(box, r.rows.map(row).join('') + moreItems(r) || `<p class="quiet">${empty}</p>`, true);
    } catch (e) {
      if (me === turn) put(box, `<p class="badText">${esc(e.message)}</p>`, true);
    }
  };
  input.oninput = () => {
    clearTimeout(timer);
    timer = setTimeout(paint, 200);
  };
  put(box, '<p class="quiet">Загрузка списка…</p>', true);
  paint();
}
