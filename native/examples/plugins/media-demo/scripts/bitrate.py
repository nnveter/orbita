import json
import os
import subprocess

from common import OUT, duration, progress, stream

name, url = stream()
step = float(os.environ["PARAM_STEP"])
total = duration(url)
progress(0.02, "Чтение пакетов")
sizes, codec = {}, ""
probe = subprocess.Popen(
    ["ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "packet=pts_time,dts_time,size", "-of", "csv=p=0", url],
    stdout=subprocess.PIPE, text=True, encoding="utf-8", stdin=subprocess.DEVNULL)
shown = 0
for line in probe.stdout:
    cells = line.strip().split(",")
    time = next((float(x) for x in cells[:2] if x and x != "N/A"), None)
    if time is None or len(cells) < 3 or not cells[2].isdigit():
        continue
    slot = max(0, int(time / step))
    sizes[slot] = sizes.get(slot, 0) + int(cells[2])
    if total and time / total > shown + 0.05:
        shown = time / total
        progress(min(0.98, shown), "Чтение пакетов")
if probe.wait():
    raise SystemExit("FFprobe не прочитал файл")
if not sizes:
    raise SystemExit("В файле нет видеодорожки")
points = [round(sizes.get(i, 0) * 8 / 1000 / step, 1) for i in range(max(sizes) + 1)]
result = {"name": name, "duration": total, "step": step, "kbps": points, "mean": round(sum(sizes.values()) * 8 / 1000 / total, 1), "peak": max(points)}
with open(os.path.join(OUT, "bitrate.json"), "w", encoding="utf-8") as f:
    json.dump(result, f, ensure_ascii=False)
print(json.dumps({k: result[k] for k in ("duration", "mean", "peak")}))
