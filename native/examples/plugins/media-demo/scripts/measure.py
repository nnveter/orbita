import json
import re
import sys

from common import run, stream

part = json.load(sys.stdin)
_, url = stream()
text = run("ffmpeg", "-v", "error", "-ss", str(part["start"]), "-t", str(part["end"] - part["start"]), "-i", url,
           "-an", "-vf", "scale=320:-2,signalstats,metadata=print:key=lavfi.signalstats.YAVG:file=-", "-f", "null", "-")
values = [float(x) for x in re.findall(r"YAVG=([0-9.]+)", text)]
print(json.dumps({**part, "frames": len(values), "sum": sum(values)}))
