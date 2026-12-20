"""Orbita HTTP client. Python 3.10+, standard library only."""
import ast
import base64
import inspect
import json
import os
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


class Cluster:
    def __init__(self, server=None, token=None):
        self.base = (server or os.getenv('CLUSTER_SERVER') or 'http://127.0.0.1:18080').rstrip('/')
        u = parse.urlsplit(self.base)
        if (not u.hostname or u.username or u.query or u.fragment or u.path
                or not (u.scheme == 'https' or u.scheme == 'http' and u.hostname in ('127.0.0.1', '::1'))):
            raise ValueError("Expected HTTPS origin or loopback HTTP")
        self.token = token or os.environ['CLUSTER_ADMIN_TOKEN']
        self.http = request.build_opener(NoRedirect)

    def _send(self, path, body, retry):
        data = json.dumps(body, ensure_ascii=False).encode()
        for attempt in range(4 if retry else 1):
            req = request.Request(self.base + '/' + path, data=data,
                                  headers={'Authorization': 'Bearer ' + self.token,
                                           'Content-Type': 'application/json'})
            try:
                with self.http.open(req, timeout=30) as resp:
                    return resp.read()
            except error.HTTPError as ex:
                if retry and ex.code >= 500 and attempt < 3:
                    time.sleep(0.5 * 2 ** attempt)
                    continue
                raise RuntimeError(f"HTTP {ex.code}: {ex.read(512).decode(errors='replace')}") from ex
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
