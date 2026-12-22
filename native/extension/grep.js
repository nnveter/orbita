// grep counts lines with the pattern, or all its occurrences, like search in
// execution.go. Bytes become characters one to one, so any encoding works and
// the browser's own fast indexOf does the search.
const bytes = new TextDecoder('windows-1252');
const longest = 256 << 20;

export async function grep(input, pattern, all) {
  const p = bytes.decode(new TextEncoder().encode(pattern));
  let found = 0;
  const count = (text) => {
    for (let i = text.indexOf(p); i >= 0; i = text.indexOf(p, i)) {
      found++;
      if (all) i += p.length;
      else if ((i = text.indexOf('\n', i)) < 0) return;
    }
  };
  let rest = [],
    size = 0;
  const feed = (chunk) => {
    const cut = chunk.lastIndexOf(10) + 1;
    if (cut) {
      count(rest.join('') + bytes.decode(chunk.subarray(0, cut)));
      rest = [];
      size = 0;
    }
    size += chunk.length - cut;
    if (size > longest) throw new Error('строка длиннее 256 МиБ');
    if (cut < chunk.length) rest.push(bytes.decode(chunk.subarray(cut)));
  };
  if (input instanceof ArrayBuffer) {
    const data = new Uint8Array(input);
    for (let i = 0; i < data.length; i += 16 << 20) feed(data.subarray(i, i + (16 << 20)));
  } else {
    const reader = input.getReader();
    for (let r; !(r = await reader.read()).done; ) feed(r.value);
  }
  count(rest.join(''));
  return found;
}
