"""Orbita HTTP client. Python 3.10+, standard library only."""
import ast
import base64
import inspect
import io
import json
import locale
import math
import os
import re
import shutil
import sys
import uuid
import zipfile
from pathlib import Path
import textwrap
import time
from collections import deque
from urllib import request, parse, error
from itertools import islice


class NoRedirect(request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def _program(fn):
    """Lower a single, side-effect-free integer expression to postfix instructions."""
    tree = ast.parse(textwrap.dedent(inspect.getsource(fn)))
    if len(tree.body) != 1 or not isinstance(tree.body[0], ast.FunctionDef):
        raise ValueError("Use a named function with one return statement")
    func = tree.body[0]
    if (len(func.args.args) != 1 or len(func.body) != 1 or func.decorator_list
            or not isinstance(func.body[0], ast.Return) or func.args.vararg
            or func.args.kwarg or func.args.kwonlyargs or func.args.posonlyargs):
        raise ValueError("Expected def f(x): return expression")
    name = func.args.args[0].arg
    def emit(node):
        if isinstance(node, ast.Name) and node.id == name:
            return ['x']
        if isinstance(node, ast.Constant) and type(node.value) is int and node.value < 2**63:
            return ['c' + str(node.value)]
        if isinstance(node, ast.UnaryOp) and isinstance(node.op, ast.USub):
            return ['c0'] + emit(node.operand) + ['-']
        if isinstance(node, ast.BinOp):
            if isinstance(node.op, ast.Pow) and isinstance(node.right, ast.Constant):
                power = node.right.value
                if type(power) is int and 0 <= power <= 16:
                    left = emit(node.left)
                    if len(left) * power > 128:
                        raise ValueError("Expression is too long")
                    return left + (left + ['*']) * (power - 1) if power else ['c1']
            operator = {ast.Add: '+', ast.Sub: '-', ast.Mult: '*'}.get(type(node.op))
            if operator:
                return emit(node.left) + emit(node.right) + [operator]
        raise ValueError("Only integer constants, +, -, *, and powers 0..16 are supported")
    words = emit(func.body[0].value)
    if len(words) > 128:
        raise ValueError("Expression exceeds 128 instructions")
    return " ".join(words) + " ; "


class SpecError(ValueError):
    """A description has mistakes; `errors` lists them with Line, Field and Text."""

    def __init__(self, errors):
        self.errors = errors
        super().__init__("\n".join(
            (f"line {e['Line']}, " if e.get('Line') else "") + (e.get('Field') or '') + ": " + e['Text'] for e in errors))


class SeriesError(RuntimeError):
    """Some tasks of a series did not succeed; `runs` are all of them in order."""

    def __init__(self, runs):
        self.runs = runs
        bad = [(i, r) for i, r in enumerate(runs, 1) if r['State'] != 'done']
        super().__init__(f"{len(bad)} of {len(runs)} tasks did not succeed: " + "; ".join(
            f"#{i} {r.get('ID', '')}: {r.get('Error') or r['State']}" for i, r in bad))


# What stays home when a project folder is packed; the command line follows
# the same lists (native/pack.go).
PACK_SKIP = """.git/ .hg/ .svn/ node_modules/ venv/ .venv/ __pycache__/ *.pyc .mypy_cache/ .pytest_cache/ .ruff_cache/
.tox/ .ipynb_checkpoints/ .idea/ .vscode/ .vs/ .DS_Store Thumbs.db .gitignore .orbitaignore""".split()
PACK_SECRETS = """.env .env.* *.env !.env.example !.env.sample !.env.template !*.example.env *.pem *.key *.p12 *.pfx *.jks
*.keystore *.kdbx id_rsa* id_dsa* id_ecdsa* id_ed25519* .netrc _netrc .npmrc .pypirc .git-credentials credentials.json
client_secret*.json service-account*.json .aws/ .ssh/ .kube/ .gnupg/ .docker/""".split()
MAX_PROJECT = 2 << 30  # it is packed in memory; Main has a limit of its own


def _pack_rules(base, lines):
    rules = []
    for line in lines:
        line = line.rstrip()
        if not line or line.startswith('#'):
            continue
        keep = line.startswith('!')
        line = line[1:] if keep else line
        only_dir = line.endswith('/')
        line = line.rstrip('/')
        rooted, line = '/' in line, line.removeprefix('/')
        if not line:
            continue
        out = '' if rooted else '(?:.*/)?'
        for part in re.findall(r'\*\*/|\*\*|\*|\?|[^*?]+', line):
            out += {'**/': '(?:.*/)?', '**': '.*', '*': '[^/]*', '?': '[^/]'}.get(part) or re.escape(part)
        rules.append((re.compile((re.escape(base + '/') if base else '') + out), keep, only_dir))
    return rules


def _packed(rules, name, is_dir):
    """True or False by the last rule about a path, None without one."""
    found = None
    for pattern, keep, only_dir in rules:
        if (is_dir or not only_dir) and pattern.fullmatch(name):
            found = not keep
    return found


def pack_project(folder):
    """Return (archive, secrets): the zip of a project folder and the names of
    files left out because they look like secrets. .gitignore and .orbitaignore
    of the project are followed; `!name` in .orbitaignore sends a file anyway."""
    root = Path(folder)
    rules, hidden, own = _pack_rules('', PACK_SKIP), _pack_rules('', PACK_SECRETS), []
    files, secrets, total = [], [], 0

    def walk(at, base):
        nonlocal total
        for name, into in (('.gitignore', rules), ('.orbitaignore', own)):
            if (at / name).is_file():
                into.extend(_pack_rules(base, (at / name).read_text(encoding='utf-8', errors='replace').splitlines()))
        for item in sorted(at.iterdir()):
            if item.is_symlink():
                continue  # links could lead out of the project
            name, is_dir = f'{base}/{item.name}' if base else item.name, item.is_dir()
            mine = _packed(own, name, is_dir)
            if _packed(hidden, name, is_dir) and mine is not False:
                secrets.append(name)
            elif (_packed(rules, name, is_dir) if mine is None else mine):
                pass
            elif is_dir:
                walk(item, name)
            elif item.is_file():
                total += item.stat().st_size
                if total > 1 << 30:
                    raise ValueError("The project is over 1 GiB: list data in .orbitaignore and upload it to the storage")
                files.append((name, item))

    walk(root, '')
    if not files:
        raise ValueError("The project folder has no files to send")
    out = io.BytesIO()
    with zipfile.ZipFile(out, 'w', zipfile.ZIP_DEFLATED) as z:
        for name, item in sorted(files):
            info = zipfile.ZipInfo(name)  # a fixed date: the same files make the same archive
            info.create_system = 3
            info.compress_type = zipfile.ZIP_DEFLATED
            executable = name.endswith('.sh') or os.name != 'nt' and item.stat().st_mode & 0o111
            info.external_attr = (0o100755 if executable else 0o100644) << 16
            z.writestr(info, item.read_bytes())
    if out.tell() > MAX_PROJECT:
        raise ValueError(f"The archive is {out.tell() >> 20} MiB, the limit is 32: use .orbitaignore and the storage")
    return out.getvalue(), secrets


def _local_programs(doc):
    """Programs a description names by a path next to it."""
    tasks = [doc.get('task')] + [s.get('task') for s in doc.get('stages') or [] if isinstance(s, dict)]
    programs = [t['program'] for t in tasks if isinstance(t, dict) and isinstance(t.get('program'), dict)]
    return [p for p in programs if isinstance(p.get('file'), str) and '${{' not in p['file']
            and not any(p.get(k) for k in ('code', 'module', 'job', 'git'))]


def _write_whole(to, source, size=None):
    """Put a stream into a file only when all of it has come: until then the
    file stays as it was."""
    to = Path(os.path.realpath(to))  # a link goes on leading to the same file
    part = to.with_name(f'.{to.name[:100]}.{uuid.uuid4().hex}.part')
    try:
        with open(part, 'xb') as out:
            shutil.copyfileobj(source, out)
            if size is not None and out.tell() != int(size):
                raise ConnectionError(f'the log broke off: {out.tell()} bytes of {size}')
        if to.exists():
            shutil.copymode(to, part)
        os.replace(part, to)
    finally:
        part.unlink(missing_ok=True)


class Cluster:
    def __init__(self, server=None, token=None):
        self.base = (server or os.getenv('CLUSTER_SERVER') or 'http://127.0.0.1:18080').rstrip('/')
        u = parse.urlsplit(self.base)
        if (not u.hostname or u.username or u.query or u.fragment or u.path
                or not (u.scheme == 'https' or u.scheme == 'http' and u.hostname in ('127.0.0.1', '::1'))):
            raise ValueError("Expected HTTPS origin or loopback HTTP")
        self.token = token or os.environ['CLUSTER_ADMIN_TOKEN']
        self.http = request.build_opener(NoRedirect)
        # Main answers in this language; agents and stored texts do not change.
        self.lang = (os.getenv('ORBITA_LANG') or locale.getlocale()[0] or 'en')[:2].lower()

    def _send(self, path, body, retry):
        raw = isinstance(body, bytes)
        data = body if raw else json.dumps(body, ensure_ascii=False).encode()
        for attempt in range(4 if retry else 1):
            req = request.Request(self.base + '/' + path, data=data,
                                  headers={'Authorization': 'Bearer ' + self.token, 'Accept-Language': self.lang,
                                           'Content-Type': 'application/octet-stream' if raw else 'application/json'})
            try:
                with self.http.open(req, timeout=300 if path.startswith('work') else 30) as resp:
                    return resp.read()
            except error.HTTPError as ex:
                if retry and ex.code >= 500 and attempt < 3:
                    time.sleep(0.5 * 2 ** attempt)
                    continue
                text = ex.read(256 << 10).decode(errors='replace')
                fault = RuntimeError(f"HTTP {ex.code}: {text[:512]}")
                fault.body = text
                raise fault from ex
            except (error.URLError, TimeoutError, ConnectionError):
                if not retry or attempt == 3:
                    raise
                time.sleep(0.5 * 2 ** attempt)

    def _api(self, path, retry=False, **body):
        return json.loads(self._send(path, body, retry))

    def status(self):
        return self._api('status', retry=True)

    def detail(self, job):
        return self._api('action', retry=True, Action='detail', ID=job)

    def download(self, job):
        """Return the full text result of a task."""
        return self._send('download', {'ID': job}, True).decode('utf-8', errors='replace')

    def priority(self, job, value):
        return self._api('action', Action='priority', ID=job, Priority=value)

    def cancel(self, job):
        return self._api('action', Action='cancel', ID=job)

    def wait(self, job, timeout=600):
        """Wait for a task and return it. A list of IDs is a series: see wait_series."""
        if isinstance(job, (list, tuple)):
            return self.wait_series(job, timeout)
        deadline = time.monotonic() + timeout
        while True:
            result = self.detail(job)
            if result['State'] == 'done':
                return result
            if result['State'] in ('failed', 'cancelled'):
                raise RuntimeError(job + ': ' + (result['Error'] or result['State']))
            if time.monotonic() >= deadline:
                raise TimeoutError(f"{job} is still queued or running")
            time.sleep(0.5)

    def work(self, action, retry=False, **body):
        """Call POST /work: descriptions, templates, chains, history (see README)."""
        try:
            return json.loads(self._send('work', dict(body, Action=action), retry))
        except RuntimeError as ex:
            cause = getattr(ex, 'body', '')
            if '"Errors"' in cause:
                raise SpecError(json.loads(cause)['Errors']) from None
            raise

    def _program(self, name, data, part=16 << 20):
        """Send a program of any size in parts; a broken part is sent again."""
        kept = {}
        at = 0
        while True:
            piece = data[at:at + part]
            query = dict(offset=at, file=name)
            if kept.get('Upload'):
                query['upload'] = kept['Upload']
            if at + len(piece) >= len(data):
                query['done'] = 1
            kept = json.loads(self._send('work/program?' + parse.urlencode(query), piece, bool(kept) and 'done' not in query))
            if 'done' in query:
                return kept
            at = kept['Committed']

    def _launch(self, source, params, name, project, check, trial, request_id):
        body = dict(Params=params or {}, Name=name, RequestID=request_id or uuid.uuid4().hex, Check=check)
        if trial:
            body['Trial'] = {'Index': trial}
        if isinstance(source, dict):
            doc, folder = json.loads(json.dumps(source)), Path('.')
            body['Spec'] = doc
        elif isinstance(source, str) and source.startswith('template:'):
            return dict(body, Template=source.removeprefix('template:'))
        else:
            if isinstance(source, str) and '\n' in source:
                text, folder = source, Path('.')
            else:
                text, folder = Path(source).read_text(encoding='utf-8'), Path(source).parent
            body['Text'] = text
            doc = self.work('parse', Text=text)['Doc']
        local = _local_programs(doc)
        if not local:
            if project:
                raise ValueError("project needs a description with program.file")
            return body
        # The original text is checked first: errors point at its lines.
        plan = self.work('launch', **dict(body, Check=True, HasBinary=True))
        if plan['State'] == 'invalid' or check:
            return dict(body, Check=True, HasBinary=True)
        for p in local:
            at = Path(project) if project else folder / p['file']
            if at.is_dir():
                data, secrets = pack_project(at)
                if secrets:
                    print("Not sent, look like secrets:", ', '.join(secrets))
                file = 'project.zip'
            else:
                data, file = at.read_bytes(), at.name
            kept = self._program(file, data)
            p['file'], p['module'] = kept['File'], kept['Module']
        body.pop('Text', None)
        return dict(body, Spec=doc)

    def check(self, source, params=None, *, project=None):
        """Check a description without starting anything. Returns the plan: State
        ("ready", "busy", "blocked" or "invalid"), Text, Errors, Devices, Runs."""
        return self.work('launch', **self._launch(source, params, '', project, True, 0, ''))

    def run(self, source, params=None, *, name='', project=None, trial=0, wait=False, timeout=3600, request_id=''):
        """Start a task or a chain from a YAML or JSON file, its text, a dict or
        "template:ID". `project` is the folder with the program instead of the one
        in program.file; trial=1 runs only the first part.

        Returns the ID, or with wait=True the finished task or chain. For values run
        as separate tasks (distribute.mode: separate) it is the list of all IDs, or
        the result of wait_series. A description that only makes a schedule
        (schedule.later) gives the ID of the schedule, also with wait=True: there is
        nothing to wait for. The same request_id never starts the work twice."""
        body = self._launch(source, params, name, project, False, trial, request_id)
        out = self.work('launch', retry=True, **body)
        if body['Check']:
            raise SpecError(out.get('Errors') or [{'Text': out['Text']}])
        if out.get('Chain'):
            return self.wait_chain(out['Chain'], timeout) if wait else out['Chain']
        if out.get('Schedule') and (not out.get('ID') or out.get('State') == 'template'):
            return out['Schedule']['ID']
        if len(out.get('SeriesJobs') or []) > 1:
            return self.wait_series(out['SeriesJobs'], timeout) if wait else out['SeriesJobs']
        return self.wait(out['ID'], timeout) if wait else out['ID']

    def export(self, job, format='yaml'):
        """Return a task or a chain as a description. Values of secrets are never in it."""
        return self.work('export', retry=True, ID=job, Format='' if format == 'yaml' else format)['Text']

    def redo(self, run, parts=(), stage=''):
        """Run parts of a task, or of a `stage` of a chain, again in their places;
        without `parts` those that did not succeed. The others keep their results,
        and the stages after them run again."""
        return self.work('chain-redo', ID=run, Stage=stage, Parts=[str(p) for p in parts])

    def templates(self):
        return self.work('templates', retry=True)

    def logs(self, job, part=0, to=None):
        """Return the log of a task or a chain as text. With `to`, the name of a
        file, write it there instead: a log may be larger than the memory."""
        if to is None:
            return self.work('log-file', retry=True, ID=job, Part=part)['Text']
        body = json.dumps(dict(Action='log-file', ID=job, Part=part, Format='text')).encode()
        req = request.Request(self.base + '/work', data=body,
                              headers={'Authorization': 'Bearer ' + self.token, 'Accept-Language': self.lang,
                                       'Content-Type': 'application/json'})
        with self.http.open(req, timeout=3600) as resp:
            if resp.headers.get('Content-Type', '').startswith('application/json'):  # an older Main
                _write_whole(to, io.BytesIO(json.load(resp)['Text'].encode()))
            else:
                _write_whole(to, resp, resp.headers.get('Content-Length'))
        return to

    def chain(self, chain):
        return self.work('chain', retry=True, ID=chain)

    def wait_chain(self, chain, timeout=3600):
        deadline = time.monotonic() + timeout
        while True:
            run = self.chain(chain)
            if run['State'] == 'done':
                return run
            if run['State'] in ('failed', 'cancelled'):
                errors = [f"{s['ID']}: {s['Error']}" for s in run['Stages'] if s.get('Error')]
                raise RuntimeError(f"{chain}: {run['State']}. " + '; '.join(errors))
            if time.monotonic() >= deadline:
                raise TimeoutError(f"{chain} is still running")
            time.sleep(1)

    def wait_series(self, jobs, timeout=600):
        """Wait until every task of a series has ended, `timeout` seconds in all.

        Returns {"State": "done", "Runs": [...], "Outputs": [...]} in the order of
        the values. If a task did not succeed, SeriesError is raised, with the same
        list in `runs`, only after the others have ended too."""
        deadline = time.monotonic() + timeout
        runs = {}
        while True:
            for job in jobs:
                if job not in runs:
                    result = self.detail(job)
                    if result['State'] in ('done', 'failed', 'cancelled'):
                        runs[job] = result
            if len(runs) == len(jobs):
                break
            if time.monotonic() >= deadline:
                raise TimeoutError(f"{len(jobs) - len(runs)} of {len(jobs)} tasks are still queued or running")
            time.sleep(0.5)
        runs = [runs[job] for job in jobs]
        if any(r['State'] != 'done' for r in runs):
            raise SeriesError(runs)
        return {'State': 'done', 'Runs': runs, 'Outputs': [r.get('Output', '') for r in runs]}

    def map(self, fn, values, *, cpu=4, memory_mib=1024, part_mib=256, target='',
            gpu=False, timeout=600, chunksize=2000, retries=2, priority=0, inflight=4,
            command='', disk_mib=0):
        """Pass a profile name, a Path to a WASI module, a Path to your own program
        (exe, script or zipped project with `command`), or an arithmetic Python function.

        disk_mib reserves scratch disk space for every run on the device.
        Your own code runs only on agents started with -allow-code. Each value
        becomes one line of stdin for one run; the result is the list of outputs.

        Up to `inflight` groups wait in the queue at once, so the cluster keeps
        working while earlier results are collected. Failed parts are retried
        `retries` times, preferably on another device.
        """
        common = dict(CPU=cpu, MiB=memory_mib, PartMiB=part_mib, Target=target, GPU=gpu,
                      Retries=retries, Priority=priority, DiskMiB=disk_mib)
        if not (1 <= chunksize <= 2400 and 128 <= part_mib <= memory_mib and cpu >= 1):
            raise ValueError("Check chunksize (1..2400), CPU and memory")
        if not (0 <= retries <= 10 and -10 <= priority <= 10 and 1 <= inflight <= 16):
            raise ValueError("Check retries (0..10), priority (-10..10) and inflight (1..16)")
        items = iter(values)
        if callable(fn):
            code = _program(fn)
            if hasattr(values, '__len__'):
                slots = min(cpu, memory_mib // part_mib)
                chunksize = min(chunksize, max(1, (len(values) + 2*slots - 1) // (2*slots)))
            module = Path(__file__).resolve().parents[1] / 'kernels' / 'map.wasm'
            common.update(Kind='wasm', Name=fn.__name__)
            def blocks():
                while batch := list(islice(items, chunksize)):
                    if any(type(x) is not int or abs(x) >= 2**63 for x in batch):
                        raise ValueError("Expected signed integers with magnitude below 2**63")
                    yield code + ' '.join(map(str, batch))
        else:
            module = fn if isinstance(fn, Path) else None
            if module and module.suffix.lower() == '.wasm':
                common.update(Kind='wasm', Name=module.name)
            elif module:
                if module.stat().st_size > 32 << 20:
                    raise ValueError("Program or project archive must be at most 32 MiB")
                common.update(Kind='program', Name=module.name, File=module.name, Command=command)
            else:
                common.update(Kind='local', Profile=fn, Name=fn)
            def blocks():
                for x in items:
                    yield str(x)
        if module:
            common['Binary'] = base64.b64encode(module.read_bytes()).decode()
        source = blocks()
        answer = []
        pending = deque()

        def submit(batch):
            # Bound the result size of each group even with 64 KiB per output.
            if len(batch) == 1:
                spec = dict(common, Mode='single', CPU=1, MiB=part_mib, Input=batch[0])
            else:
                spec = dict(common, Mode='distributed', Merge='json', Batch=batch)
            pending.append((self._api('submit', **spec)['ID'], batch))

        def collect():
            job, batch = pending.popleft()
            output = self.wait(job, timeout)['Output']
            if len(output) > 60000 or len(batch) > 1 and not output.startswith('['):
                output = self.download(job)
            rows = json.loads(output) if len(batch) > 1 else [output]
            if callable(fn):
                for block, row in zip(batch, rows, strict=True):
                    result = [int(x) for x in row.split()]
                    if len(result) != len(block.split(';', 1)[1].split()):
                        raise RuntimeError("Result length mismatch")
                    answer.extend(result)
            else:
                answer.extend(rows)

        try:
            while batch := list(islice(source, 48)):
                submit(batch)
                if len(pending) >= inflight:
                    collect()
            while pending:
                collect()
        except BaseException:
            for job, _ in pending:
                try:
                    self.cancel(job)
                except Exception:
                    pass
            raise
        return answer


class Progress:
    """Tell the panel how a run goes. Without the cluster it does nothing, so the
    same program works at home.

        from orbita import Progress
        progress = Progress()
        for i, item in enumerate(items):
            progress(i / len(items), step="Обработка", files=i)
        progress.result("model.bin")          # a file for the storage
    """

    def __init__(self):
        self.path = os.environ.get('CLUSTER_PROGRESS')

    def _write(self, **line):
        if self.path:
            with open(self.path, 'a', encoding='utf-8') as f:
                f.write(json.dumps(line, ensure_ascii=False) + '\n')

    def __call__(self, progress=None, step='', message='', metrics=None, **more):
        """`progress` is from 0 to 1; metrics are numbers, e.g. progress(0.5, loss=0.1)."""
        line = {}
        if progress is not None:
            line['progress'] = min(1.0, max(0.0, float(progress)))
        if step:
            line['step'] = str(step)
        if message:
            line['message'] = str(message)
        numbers = {k: float(v) for k, v in {**(metrics or {}), **more}.items() if math.isfinite(float(v))}
        if numbers:
            line['metrics'] = numbers
        if line:
            self._write(**line)

    def metrics(self, **values):
        self(metrics=values)

    def result(self, file, name=None):
        """Copy a file to the results of the run; returns its path there."""
        out = os.environ.get('CLUSTER_OUTPUT')
        if not out:
            return str(file)
        to = Path(out) / (name or Path(file).name)
        if not to.resolve().is_relative_to(Path(out).resolve()):
            raise ValueError("The name leads out of the folder of results")
        to.parent.mkdir(parents=True, exist_ok=True)
        if Path(file).resolve() != to.resolve():
            shutil.copyfile(file, to)
        self._write(file=to.resolve().relative_to(Path(out).resolve()).as_posix())
        return str(to)


_MISSING = object()


class Split:
    """Split work into any number of parts, run each as a task of its own and
    join the results. One stage of a chain writes the manifest, another has
    `input: {manifest: "${{ stages.split.job }}"}`, a third reads the results:

        from orbita import Split
        split = Split()                       # the splitter
        for i in range(100):
            split.part(f"{i:03}", {"from": i * 10, "to": (i + 1) * 10}, weight=10)
        split.write()

        part = Split.read()                   # a worker: the input of its part
        name = Split.id()

        for r in Split.results():             # the reducer, in the order of the manifest
            r["id"], r["state"], r["output"], r["files"]
        Split.redo(["007"], "a damaged file") # these parts run again, then the reducer
    """

    def __init__(self):
        self.parts, self.variants = [], []

    def part(self, id, input=_MISSING, *, weight=None, files=(), streams=(), bytes=None, tools=(), **resources):
        """Add a part. `files` and `streams` name files the splitter wrote or was
        given, else files of the storage; `resources` replace those of the task:
        cpu, memory_mib, disk_mib, timeout, gpu={...}, labels=[...]."""
        id = str(id)
        if not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._-]{0,63}', id, re.ASCII):
            raise ValueError("The id of a part: up to 64 of A-Z a-z 0-9 . _ -")
        if any(p['id'].lower() == id.lower() for p in self.parts):
            raise ValueError(f"Part {id} is already there")
        line = {'id': id}
        if input is not _MISSING:  # None is a value of its own; text keeps its quotes on the way
            line.update(input=input, format='json')
        for key, value in (('weight', weight), ('files', list(files)), ('streams', list(streams)),
                           ('bytes', bytes and list(bytes)), ('tools', list(tools)), ('resources', resources)):
            if value is not None and value != [] and value != {}:
                line[key] = value
        self.parts.append(line)
        return line

    def variant(self, name='', *, input=None, tools=(), **resources):
        """Add a way to run the parts, the best first: the cluster takes the first
        one a connected device can run. `input` joins the input of every part."""
        line = {k: v for k, v in (('name', name), ('input', input), ('tools', list(tools)), ('resources', resources)) if v}
        self.variants.append(line)
        return line

    def write(self):
        """Save the manifest among the files of the run; returns its path."""
        if not self.parts:
            raise ValueError("A manifest has at least one part")
        path = Path(os.environ['CLUSTER_OUTPUT']) / 'manifest.json'
        path.write_text(json.dumps({'version': 1, 'parts': self.parts} | ({'variants': self.variants} if self.variants else {}), ensure_ascii=False), encoding='utf-8')
        return str(path)

    @staticmethod
    def id():
        return os.environ['CLUSTER_PART_ID']

    @staticmethod
    def read(stream=None):
        """The input of this part: JSON as it was given, or text."""
        text = (stream or sys.stdin).read()
        try:
            return json.loads(text)
        except ValueError:
            return text

    results = read  # distribute.merge: parts

    @staticmethod
    def path(file):
        """Where a file of the results lies next to this run: r["files"][0], or its
        ID. Names of files may repeat, IDs do not."""
        file = file['file'] if isinstance(file, dict) else file
        at = json.loads(Path(os.environ['CLUSTER_FILES_MAP']).read_text(encoding='utf-8'))[file]
        return at if at.startswith('http://') else str(Path(os.environ['CLUSTER_FILES']) / at)

    @staticmethod
    def redo(ids, why):
        """End the reducer and send parts back; its stage allows it with `redo: N`."""
        Progress()._write(redo=[str(i) for i in ids])
        raise SystemExit(why)


def stream(name=None):
    """The address of a file of environment.streams: any program reads and seeks
    it over HTTP, and only the ranges it asks for are brought to the device."""
    files = json.loads(os.environ.get('CLUSTER_STREAMS') or '{}')
    if not files:
        raise RuntimeError("The task has no environment.streams")
    return files[name] if name else next(iter(files.values()))


class Checkpoint:
    """Save the state of a long run and go on from it after a failure or on
    another device. Turn «Контрольные точки» on in the task (control.checkpoints).

        from orbita import Checkpoint
        cp = Checkpoint()
        start = 0
        if cp.restored:                       # a folder with the last finished save
            start = json.loads((cp.restored / "state.json").read_text())["epoch"]
        for epoch in range(start, 100):
            ...
            with cp.save() as folder:         # finished only when the block ends well
                (folder / "state.json").write_text(json.dumps({"epoch": epoch + 1}))
    """

    def __init__(self):
        root, restored = os.environ.get('CLUSTER_CHECKPOINTS'), os.environ.get('CLUSTER_RESTORE')
        self.root = Path(root) if root else None
        self.restored = Path(restored) if restored and Path(restored).is_dir() else None
        self._count = 0

    @property
    def enabled(self):
        return self.root is not None

    def save(self, name=None):
        return _Save(self, name)


class _Save:
    def __init__(self, owner, name):
        self.owner, self.name = owner, name

    def __enter__(self):
        import tempfile
        if not self.owner.enabled:
            self.folder = Path(tempfile.mkdtemp(prefix='orbita-checkpoint-'))
            return self.folder
        self.owner._count += 1
        self.name = str(self.name or f'{int(time.time() * 1000)}-{self.owner._count:04}')
        if not re.fullmatch(r'[\w.-]{1,64}', self.name, re.ASCII) or self.name.startswith('.'):
            raise ValueError("The name of a checkpoint: up to 64 of A-Z a-z 0-9 . _ -")
        self.folder = self.owner.root / self.name
        self.folder.mkdir(parents=True)
        return self.folder

    def __exit__(self, kind, *_):
        if kind or not self.owner.enabled:
            shutil.rmtree(self.folder, ignore_errors=True)
        else:
            Progress()._write(checkpoint=self.name)


class Mesh:
    """Data exchange between the parts of a distributed task started with
    «Части обмениваются данными». Inside a part:

        from orbita import Mesh
        mesh = Mesh()
        grad = mesh.allreduce(local_grad, op="mean")   # same result in every part
        mesh.barrier("epoch-1")
        mesh.put("best", b"...") ; mesh.get("best", wait=60)
    """

    def __init__(self):
        self.url = os.environ["CLUSTER_MESH_URL"]
        self.token = os.environ["CLUSTER_MESH_TOKEN"]
        self.part = int(os.environ["CLUSTER_PART"])
        self.parts = int(os.environ["CLUSTER_PARTS"])
        self._step = 0

    def _call(self, method, path, body=b"", timeout=660):
        req = request.Request(self.url + path, data=body if method != "GET" else None, method=method,
                              headers={"X-Mesh-Token": self.token})
        with request.urlopen(req, timeout=timeout) as resp:
            return resp.read()

    def _name(self, name):
        if name is None:
            self._step += 1
            name = f"step-{self._step}"
        return parse.quote(str(name), safe="")

    def barrier(self, name=None):
        """Wait until every part reaches the barrier."""
        self._call("POST", f"/barrier?part={self.part}&name={self._name(name)}")

    def allreduce(self, values, op="sum", name=None):
        """Combine a list of numbers from every part: sum, mean, max or min."""
        body = json.dumps([float(v) for v in values]).encode()
        return json.loads(self._call("POST", f"/allreduce?part={self.part}&op={op}&name={self._name(name)}", body))

    def gather(self, data, name=None):
        """Collect a string from every part, in part order."""
        if isinstance(data, str):
            data = data.encode()
        return json.loads(self._call("POST", f"/gather?part={self.part}&name={self._name(name)}", data))

    def put(self, key, value):
        """Share a value with the other parts."""
        if isinstance(value, str):
            value = value.encode()
        self._call("PUT", "/kv/" + parse.quote(key, safe=""), value)

    def get(self, key, wait=0):
        """Read a shared value, waiting up to `wait` seconds for it; None if absent."""
        try:
            return self._call("GET", "/kv/" + parse.quote(key, safe="") + (f"?wait={int(wait)}" if wait else ""))
        except error.HTTPError as e:
            if e.code == 404:
                return None
            raise
