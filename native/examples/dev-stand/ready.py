"""Waits for the agents of the stand, trusts them and says how to get in."""
import json
import time
import urllib.error
import urllib.request

KEY = open("/keys/admin").read().strip()
AGENTS = {"agent-1", "agent-2"}


def call(path, body):
    r = urllib.request.Request("http://127.0.0.1:8080/" + path, json.dumps(body).encode(), {"Authorization": "Bearer " + KEY, "Content-Type": "application/json"})
    with urllib.request.urlopen(r, timeout=10) as answer:
        return json.load(answer)


end, why = time.time() + 45, ""
while True:
    try:
        online = {n["Name"] for n in call("status", {})["Nodes"]}
        if AGENTS <= online:
            break
        why = "нет в сети: " + ", ".join(sorted(AGENTS - online))
    except urllib.error.HTTPError as e:
        raise SystemExit(f"Main ответил {e.code}: {e.read().decode()[:300]}") from None
    except OSError as e:
        why = str(e)
    if time.time() > end:
        raise SystemExit("Агенты не подключились: " + why)
    time.sleep(1)
for name in sorted(AGENTS):
    call("action", {"Action": "trust", "Name": name})
settings = call("status", {}).get("Settings") or {}
if not settings.get("SetupDone"):  # the first-run questions are not for a stand
    call("action", {"Action": "cluster-settings", "Settings": {"Copies": 1, "TrashDays": 7, **settings, "Name": "Стенд", "SetupDone": True}})
print("Стенд готов. Ключ администратора:", KEY, flush=True)
