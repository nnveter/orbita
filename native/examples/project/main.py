"""Счёт с продолжением: после сбоя или на другом устройстве начинается с последней контрольной точки."""
import json
import os
import time

from orbita import Checkpoint, Progress  # sdk/orbita.py рядом с программой

epochs = int(os.environ.get("PARAM_EPOCHS", 5))
progress, checkpoint = Progress(), Checkpoint()
state = {"epoch": 0, "total": 0}
if checkpoint.restored:
    state = json.loads((checkpoint.restored / "state.json").read_text())
    print("Продолжение с шага", state["epoch"])

for epoch in range(state["epoch"], epochs):
    time.sleep(0.3)
    state = {"epoch": epoch + 1, "total": state["total"] + epoch}
    progress((epoch + 1) / epochs, step=f"шаг {epoch + 1}", total=state["total"])
    with checkpoint.save() as folder:
        (folder / "state.json").write_text(json.dumps(state))

with open("report.json", "w") as f:
    json.dump(state, f)
progress.result("report.json")
print("Итог:", state["total"])
