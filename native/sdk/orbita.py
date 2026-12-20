"""Orbita HTTP client. Python 3.10+, standard library only."""
import ast
import base64
import inspect
import json
import os
from pathlib import Path
import textwrap
import time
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

    def _api(self, path, **body):
        req = request.Request(self.base + '/' + path, data=json.dumps(body, ensure_ascii=False).encode(),
                              headers={'Authorization': 'Bearer ' + self.token, 'Content-Type': 'application/json'})
        try:
            with self.http.open(req, timeout=30) as resp:
                return json.load(resp)
        except error.HTTPError as ex:
            raise RuntimeError(f"HTTP {ex.code}: {ex.read(512).decode(errors='replace')}") from ex

    def status(self):
        return self._api('status')

    def detail(self, job):
        return self._api('action', Action='detail', ID=job)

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
            time.sleep(1)

    def map(self, fn, values, *, cpu=4, memory_mib=1024, part_mib=256, target='',
            gpu=False, timeout=600, chunksize=2000):
        """Pass a profile name, a Path to a WASI module, or an arithmetic Python function."""
        common = dict(CPU=cpu, MiB=memory_mib, PartMiB=part_mib, Target=target, GPU=gpu)
        if not (1 <= chunksize <= 2400 and 128 <= part_mib <= memory_mib and cpu >= 1):
            raise ValueError("Check chunksize (1..2400), CPU and memory")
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
            if module:
                common.update(Kind='wasm', Name=module.name)
            else:
                common.update(Kind='local', Profile=fn, Name=fn)
            def blocks():
                for x in items:
                    yield str(x)
        if module:
            common['Binary'] = base64.b64encode(module.read_bytes()).decode()
        source = blocks()
        answer = []
        # Bound the result size of each group even with 64 KiB per output.
        while batch := list(islice(source, 48)):
            if len(batch) == 1:
                spec = dict(common, Mode='single', CPU=1, MiB=part_mib, Input=batch[0])
            else:
                spec = dict(common, Mode='distributed', Merge='json', Batch=batch)
            job = self._api('submit', **spec)
            output = self.wait(job['ID'], timeout)['Output']
            rows = json.loads(output) if len(batch) > 1 else [output]
            if callable(fn):
                for block, row in zip(batch, rows, strict=True):
                    result = [int(x) for x in row.split()]
                    if len(result) != len(block.split(';', 1)[1].split()):
                        raise RuntimeError("Result length mismatch")
                    answer.extend(result)
            else:
                answer.extend(rows)
        return answer
