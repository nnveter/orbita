import json
import os

from common import OUT, duration, stream

name, url = stream()
total, length = duration(url), float(os.environ["PARAM_SEGMENT"])
parts, start = [], 0.0
while start < total - 0.05:
    end = min(total, start + length)
    parts.append({"id": f"{len(parts) + 1:04d}", "input": {"start": start, "end": end}, "weight": end - start, "streams": [name]})
    start = end
with open(os.path.join(OUT, "manifest.json"), "w", encoding="utf-8") as f:
    json.dump({"version": 1, "parts": parts}, f, ensure_ascii=False)
print(len(parts))
