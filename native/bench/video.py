"""Speed of distributed video on 1, 2, 4 and 8 agents of one computer.

    go build -o cluster.exe .
    ORBITA_BENCH_DATABASE_URL=postgresql://… python bench/video.py cluster.exe [seconds] [agents,agents…] [length of a part, 0: chosen by the template]

Every agent is a process with its own folder and 2 CPU for its parts, so eight
of them need 16 threads. Main runs with an empty state in a temporary folder.
All chunks lie on Main, the worst case for its traffic.

Main keeps its state in PostgreSQL. The address must be that of an empty
database made for measurements: every run works in a schema of its own and
deletes it at the end. ORBITA_DATABASE_URL, which may lead to a cluster at
work, is never used. The schemas are made with psql.
"""
import json, os, re, secrets, shutil, subprocess, sys, tempfile, time, urllib.parse, urllib.request
from pathlib import Path

exe = str(Path(sys.argv[1]).resolve())
seconds = int(sys.argv[2]) if len(sys.argv) > 2 else 80
counts = [int(x) for x in (sys.argv[3] if len(sys.argv) > 3 else "1,2,4,8").split(",")]
database = os.environ.get("ORBITA_BENCH_DATABASE_URL", "")
if not database.startswith(("postgres://", "postgresql://")):
    sys.exit("Set ORBITA_BENCH_DATABASE_URL to the address of an empty PostgreSQL database for measurements")
if database == os.environ.get("ORBITA_DATABASE_URL"):
    sys.exit("ORBITA_BENCH_DATABASE_URL is the database of a cluster: measurements need one of their own")
if not shutil.which("psql"):
    sys.exit("psql is not found")
segment = float(sys.argv[4]) if len(sys.argv) > 4 else 5
root = Path(tempfile.mkdtemp(prefix="orbita-bench-"))


def api(base, key, path, **body):
    r = urllib.request.Request(base + path, json.dumps(body).encode(), {"Authorization": "Bearer " + key, "Content-Type": "application/json"})
    with urllib.request.urlopen(r, timeout=60) as f:
        return json.load(f)


def processes():
    """CPU seconds and memory of our processes, by ID."""
    if os.name == "nt":
        text = subprocess.run(["powershell", "-NoProfile", "-Command", "Get-Process | Where-Object Path -eq '%s' | ForEach-Object { \"$($_.Id) $([int64]($_.CPU*1000)) $($_.PeakWorkingSet64)\" }" % exe], capture_output=True, text=True).stdout
        return {int(a): (int(b) / 1000, int(c) >> 20) for a, b, c in (l.split() for l in text.splitlines() if l.strip())}
    out = {}
    for p in Path("/proc").glob("[0-9]*"):
        try:
            if os.readlink(p / "exe") == exe:
                v = (p / "stat").read_text().rsplit(")", 1)[1].split()
                peak = re.search(r"VmHWM:\s+(\d+)", (p / "status").read_text())
                out[int(p.name)] = ((int(v[11]) + int(v[12])) / os.sysconf("SC_CLK_TCK"), int(peak[1]) >> 10)
        except OSError:
            pass
    return out


def sql(text):
    subprocess.run(["psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-d", database, "-c", text], check=True)


def measure(n, port, video):
    home = root / f"run-{n}"
    home.mkdir()
    admin, worker = secrets.token_hex(24), secrets.token_hex(24)
    plain = {k: v for k, v in os.environ.items() if not k.startswith(("CLUSTER_", "ORBITA_", "PG"))}
    schema = "orbita_bench_" + secrets.token_hex(8)
    parts = urllib.parse.urlsplit(database)
    query = [x for x in urllib.parse.parse_qsl(parts.query) if x[0] != "search_path"] + [("search_path", schema)]
    own = urllib.parse.urlunsplit(parts._replace(query=urllib.parse.urlencode(query)))
    sql(f"CREATE SCHEMA {schema}")
    env, agent = dict(plain, CLUSTER_ADMIN_TOKEN=admin, CLUSTER_WORKER_TOKEN=worker, ORBITA_DATABASE_URL=own), dict(plain, CLUSTER_WORKER_TOKEN=worker)
    base, running = f"http://127.0.0.1:{port}", []
    log = open(home / "log.txt", "wb")
    try:
        main = subprocess.Popen([exe, "main", "-listen", f"127.0.0.1:{port}", "-state", str(home / "jobs.json")], env=env, stdout=log, stderr=log)
        running.append(main)
        for _ in range(100):
            try:
                urllib.request.urlopen(base + "/healthz", timeout=1).read()
                break
            except OSError:
                time.sleep(0.1)
        for i in range(n):
            running.append(subprocess.Popen([exe, "worker", "-server", base, "-name", f"w{i}", "-hwid", f"bench-{i}", "-cpu", "2", "-memory-mib", "4096", "-allow-code", "-storage=false", "-bench=false", "-auto-update=false",
                                             "-work-dir", str(home / f"w{i}")], env=agent, stdout=log, stderr=log))
        r = urllib.request.Request(base + "/storage/upload?name=in.mp4", video.read_bytes(), {"Authorization": "Bearer " + admin})
        file = json.load(urllib.request.urlopen(r, timeout=120))
        # The devices first try their encoders; the clock starts after that.
        for _ in range(600):
            nodes = api(base, admin, "/status")["Nodes"]
            if len(nodes) == n and all("ffmpeg.libx265" in (x.get("Tools") or {}) for x in nodes):
                break
            time.sleep(0.2)
        else:
            raise SystemExit("the agents did not find FFmpeg")
        before = processes()[main.pid][0]
        began = time.time()
        chain = api(base, admin, "/work", Action="launch", Template="orbita-video-distributed",
                    Params={"source": file["ID"], "segment": segment, "cpu": 2, "codec": "h265", "preset": "medium", "quality": 24, "keep": True})["Chain"]
        while True:
            run = api(base, admin, "/work", Action="chain", ID=chain)
            if run["State"] != "running":
                break
            time.sleep(0.2)
        wall = time.time() - began
        if run["State"] != "done":
            raise SystemExit(run["Error"])
        cpu, memory = processes()[main.pid]
        stage = {s["ID"]: s for s in run["Stages"]}
        steps = " ".join(f"{k} {stage[k]['Finished'] - run['Created']}" for k in ("analyze", "encode", "join"))
        items = api(base, admin, "/action", Action="detail", ID=stage["encode"]["Job"])["Items"]
        use = [p.get("Use") or {} for p in items]
        disk = sum(f.stat().st_size for i in range(n) for f in (home / f"w{i}").rglob("*") if f.is_file()) >> 20
        return {"agents": n, "seconds": round(wall, 1), "encoding": stage["encode"]["Finished"] - stage["encode"]["Started"], "parts": len(items), "steps": steps, "net_mib": round(sum(u.get("NetInMiB", 0) + u.get("NetOutMiB", 0) for u in use), 1),
                "disk_mib": disk, "main_cpu": round((cpu - before) / wall * 100), "main_mib": memory}
    finally:
        for p in reversed(running):
            p.kill()
            p.wait()
        log.close()
        sql(f"DROP SCHEMA {schema} CASCADE")


try:
    video = root / "in.mp4"
    subprocess.run(["ffmpeg", "-v", "error", "-f", "lavfi", "-i", f"testsrc2=size=1280x720:rate=30:duration={seconds}", "-vf", "noise=alls=3:allf=t", "-c:v", "libx264", "-preset", "ultrafast", "-crf", "26", "-g", "60", "-pix_fmt", "yuv420p", str(video)], check=True)
    began = time.time()
    subprocess.run(["ffmpeg", "-v", "error", "-y", "-i", str(video), "-c:v", "libx265", "-preset", "medium", "-crf", "24", "-x265-params", "log-level=error:pools=2", str(root / "one.mp4")], check=True)
    alone = time.time() - began
    print(f"video: {seconds} s 720p30, {video.stat().st_size >> 20} MiB; plain ffmpeg, H.265, 2 threads: {alone:.1f} s", flush=True)
    first = None
    for k, n in enumerate(counts):
        x = measure(n, 18790 + k, video)
        first = first or x["seconds"]
        print(f"agents {n}: {x['seconds']} s ({first / x['seconds']:.2f}x, {alone / x['seconds']:.2f}x of plain), encoding {x['encoding']} s, {x['parts']} parts, ends: {x['steps']} s, network {x['net_mib']} MiB, disk of agents {x['disk_mib']} MiB, Main {x['main_cpu']}% of a core, {x['main_mib']} MiB", flush=True)
finally:
    shutil.rmtree(root, ignore_errors=True)
