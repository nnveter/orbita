import json
import os
import sys

from common import OUT, progress

parts = json.load(sys.stdin)
bad = [p["id"] for p in parts if p["state"] != "done" or not p["output"].get("frames")]
if bad:
    progress(redo=bad)  # повторятся только эти части
    sys.exit("Непригодные части: " + ", ".join(bad))
frames = sum(p["output"]["frames"] for p in parts)
segments = [{"id": p["id"], "start": p["output"]["start"], "end": p["output"]["end"], "brightness": round(p["output"]["sum"] / p["output"]["frames"], 2), "device": p["worker"]} for p in parts]
result = {"frames": frames, "brightness": round(sum(p["output"]["sum"] for p in parts) / frames, 2), "devices": sorted({s["device"] for s in segments}), "segments": segments}
with open(os.path.join(OUT, "brightness.json"), "w", encoding="utf-8") as f:
    json.dump(result, f, ensure_ascii=False, indent=1)
print(json.dumps({k: result[k] for k in ("frames", "brightness", "devices")}, ensure_ascii=False))
