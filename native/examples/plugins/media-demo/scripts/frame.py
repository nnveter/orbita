import os

from common import OUT, progress, run, stream

name, url = stream()
at = float(os.environ.get("PARAM_AT") or 0)
file = f"{os.path.splitext(name)[0]}-{at:g}s.jpg"
progress(0.1, "Извлечение кадра")
run("ffmpeg", "-v", "error", "-ss", str(at), "-i", url, "-frames:v", "1", "-q:v", os.environ.get("PLUGIN_QUALITY", "3"), "-y", os.path.join(OUT, file))
if not os.path.exists(os.path.join(OUT, file)):
    raise SystemExit(f"На {at:g} с кадра нет: видео короче")
print(file)
