"""То, что нужно каждому инструменту: вход, выход и ход работы."""
import json
import os
import subprocess

OUT = os.environ["CLUSTER_OUTPUT"]


def stream():
    """Имя и адрес файла, который читается по диапазонам, без скачивания целиком."""
    return next(iter(json.loads(os.environ["CLUSTER_STREAMS"]).items()))


def progress(value=None, step="", **more):
    line = {k: v for k, v in {"progress": value, "step": step, **more}.items() if v not in (None, "")}
    with open(os.environ["CLUSTER_PROGRESS"], "a", encoding="utf-8") as f:
        f.write(json.dumps(line, ensure_ascii=False) + "\n")


def run(*args):
    done = subprocess.run(args, capture_output=True, text=True, encoding="utf-8", errors="replace", stdin=subprocess.DEVNULL)
    if done.returncode:
        raise SystemExit((done.stderr.strip().splitlines() or [args[0] + " завершился с ошибкой"])[-1])
    return done.stdout


def duration(url):
    text = run("ffprobe", "-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0", url).strip()
    try:
        return float(text)
    except ValueError:
        raise SystemExit("У файла нет длительности: выберите видео")
