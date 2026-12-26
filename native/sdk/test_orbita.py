"""Offline tests for the SDK. Run: python -m unittest discover -s sdk"""
import base64
import contextlib
import http.server
import io
import json
import os
import pathlib
import tempfile
import threading
import unittest
import zipfile
from pathlib import Path
from unittest import mock

import orbita


def square_plus_one(x):
    return x ** 2 + 1


def uses_call(x):
    return abs(x)


class FakeCluster(orbita.Cluster):
    """Answers like Main would, without a network."""

    def __init__(self, fail_after=None):
        super().__init__(server='http://127.0.0.1:1', token='t' * 40)
        self.jobs, self.max_pending, self.cancelled = {}, 0, []
        self.fail_after = fail_after

    def _api(self, path, retry=False, **body):
        if path == 'submit':
            if self.fail_after is not None and len(self.jobs) >= self.fail_after:
                raise RuntimeError('HTTP 400: queue full')
            job = f'J{len(self.jobs)}'
            self.jobs[job] = body
            waiting = sum(1 for b in self.jobs.values() if not b.get('_done'))
            self.max_pending = max(self.max_pending, waiting)
            return {'ID': job}
        if path == 'action' and body['Action'] == 'detail':
            spec = self.jobs[body['ID']]
            spec['_done'] = True
            rows = spec.get('Batch') or [spec['Input']]
            if spec.get('Kind') in ('local', 'program'):
                out = [f'<{r}>' for r in rows]
            else:
                out = [' '.join(str(int(x) ** 2 + 1) for x in r.split(';', 1)[1].split()) for r in rows]
            return {'State': 'done', 'Output': json.dumps(out) if 'Batch' in spec else out[0]}
        if path == 'action' and body['Action'] == 'cancel':
            self.cancelled.append(body['ID'])
            return True
        raise AssertionError(path)


class ProgramTest(unittest.TestCase):
    def test_lowering(self):
        self.assertEqual(orbita._program(square_plus_one), 'x x * c1 + ; ')

    def test_rejects_calls(self):
        with self.assertRaises(ValueError):
            orbita._program(uses_call)

    def test_origin_check(self):
        with self.assertRaises(ValueError):
            orbita.Cluster(server='http://example.com', token='t' * 40)


class MapTest(unittest.TestCase):
    def test_keeps_order_and_pipelines(self):
        c = FakeCluster()
        out = c.map(square_plus_one, range(500), chunksize=2, inflight=3)
        self.assertEqual(out, [x * x + 1 for x in range(500)])
        self.assertEqual(c.max_pending, 3)
        first = next(iter(c.jobs.values()))
        self.assertEqual(first['Retries'], 2)

    def test_profiles(self):
        c = FakeCluster()
        self.assertEqual(c.map('stats', ['1 2', '3 4', '5']), ['<1 2>', '<3 4>', '<5>'])

    def test_uploads_own_program(self):
        import tempfile, pathlib
        with tempfile.TemporaryDirectory() as d:
            script = pathlib.Path(d) / 'job.py'
            script.write_text('print(input())')
            c = FakeCluster()
            self.assertEqual(c.map(script, ['a', 'b'], command='python job.py'), ['<a>', '<b>'])
            spec = c.jobs['J0']
            self.assertEqual((spec['Kind'], spec['File'], spec['Command']), ('program', 'job.py', 'python job.py'))
            self.assertTrue(spec['Binary'])

    def test_cancels_outstanding_groups_on_error(self):
        c = FakeCluster(fail_after=2)
        with self.assertRaises(RuntimeError):
            c.map('stats', [str(i) for i in range(48 * 5)], inflight=4)
        self.assertEqual(c.cancelled, ['J0', 'J1'])

    def test_validates_arguments(self):
        with self.assertRaises(ValueError):
            FakeCluster().map('stats', ['1'], retries=11)


def tree(folder, **files):
    for name, text in files.items():
        p = pathlib.Path(folder) / name
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text, encoding='utf-8')


class PackTest(unittest.TestCase):
    """The same project as in native/cli_test.go."""

    def test_leaves_secrets_and_rubbish(self):
        with tempfile.TemporaryDirectory() as d:
            tree(d, **{
                'main.py': 'print(1)', 'src/lib.py': 'x=1', 'src/data/big.bin': 'no', 'src/keep.log': 'yes', 'logs/a.log': 'no',
                '.gitignore': '*.log\n/src/data/\n!keep.log\n', 'src/.gitignore': 'tmp*\n', 'src/tmp1': 'no', '.env': 'KEY=1', '.env.example': 'KEY=',
                'deploy/prod.env': 'S=1', 'certs/site.pem': 'no', 'allowed.key': 'public', '.orbitaignore': '!allowed.key\ndocs/**/draft?.md\n',
                'docs/a/draft1.md': 'no', 'docs/draft2.md': 'no', 'docs/ok.md': 'yes', '.git/config': 'no', 'venv/bin/python': 'no',
                'node_modules/x/index.js': 'no', 'src/__pycache__/lib.pyc': 'no', 'данные/файл.txt': 'yes'})
            data, secrets = orbita.pack_project(d)
            self.assertEqual(zipfile.ZipFile(io.BytesIO(data)).namelist(),
                             ['.env.example', 'allowed.key', 'docs/ok.md', 'main.py', 'src/keep.log', 'src/lib.py', 'данные/файл.txt'])
            self.assertEqual(sorted(secrets), ['.env', 'certs/site.pem', 'deploy/prod.env'])
            self.assertEqual(orbita.pack_project(d)[0], data)


class FakeWork(orbita.Cluster):
    def __init__(self, doc, plan=None):
        super().__init__(server='http://127.0.0.1:1', token='t' * 40)
        self.doc, self.plan, self.calls = doc, plan or {'State': 'ready'}, []
        self.sent = []

    def _send(self, path, body, retry):
        if isinstance(body, bytes):
            self.sent.append((path, body))
            return json.dumps({'Module': 'abc', 'File': 'project.zip'} if 'done=1' in path else {'Upload': 'U', 'Committed': 16 << 20}).encode()
        self.calls.append(body)
        out = {'parse': {'Doc': self.doc}, 'export': {'Text': 'orbita: 1'},
               'launch': self.plan if body.get('Check') else {'ID': 'J1'}}[body['Action']]
        return json.dumps(out).encode()


class LogsTest(unittest.TestCase):
    """logs(to=...) against a real server: a broken answer leaves the file."""

    TEXT = ('Журнал\n' + 'a' * 140000 + '\nконец\n').encode()

    def setUp(self):
        text = self.TEXT

        class Main(http.server.BaseHTTPRequestHandler):
            protocol_version = 'HTTP/1.1'

            def do_POST(self):
                how = json.loads(self.rfile.read(int(self.headers['Content-Length'])))['ID']
                self.close_connection = True
                body = json.dumps({'Text': text.decode()}).encode() if how == 'older' else text
                self.send_response(200)
                self.send_header('Content-Type', 'application/json' if how == 'older' else 'text/plain; charset=utf-8')
                chunked = how.startswith('chunked')
                self.send_header(*(('Transfer-Encoding', 'chunked') if chunked else ('Content-Length', str(len(body)))))
                self.end_headers()
                if chunked:
                    self.wfile.write(b'10000\r\n' + body[:65536] + b'\r\n')
                    if how == 'chunked':
                        self.wfile.write(b'%x\r\n' % len(body[65536:]) + body[65536:] + b'\r\n0\r\n\r\n')
                else:
                    self.wfile.write(body[:65536] if how == 'short' else body)

            def log_message(self, *args):
                pass

        self.server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Main)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        self.cluster = orbita.Cluster(f'http://127.0.0.1:{self.server.server_port}', 'key')

    def test_whole_or_nothing(self):
        with tempfile.TemporaryDirectory() as d:
            to = Path(d) / 'task.log'
            for how in ('whole', 'older', 'chunked'):
                to.write_bytes(b'before')
                self.cluster.logs(how, to=to)
                self.assertEqual(to.read_bytes(), self.TEXT, how)
            for how in ('short', 'chunked-short'):
                to.write_bytes(b'before')
                with self.assertRaises(Exception):
                    self.cluster.logs(how, to=to)
                self.assertEqual(to.read_bytes(), b'before', how)
            self.assertEqual([p.name for p in Path(d).iterdir()], ['task.log'])
            self.cluster.logs('whole', to=str(Path(d) / 'new.log'))
            if os.name != 'nt':
                to.chmod(0o640)
                link = Path(d) / 'link.log'
                link.symlink_to(to)
                self.cluster.logs('whole', to=link)
                self.assertTrue(link.is_symlink())
                self.assertEqual((to.stat().st_mode & 0o777, to.read_bytes()), (0o640, self.TEXT))


class RunTest(unittest.TestCase):
    DOC = {'orbita': 1, 'name': 'x', 'task': {'program': {'file': 'app', 'command': 'python main.py'}}}

    def test_sends_the_project_folder(self):
        with tempfile.TemporaryDirectory() as d, contextlib.redirect_stdout(io.StringIO()) as said:
            tree(d, **{'app/main.py': 'print(1)', 'app/.env': 'KEY=1', 'task.yaml': 'text'})
            c = FakeWork(self.DOC)
            self.assertEqual(c.run(pathlib.Path(d) / 'task.yaml', {'n': 5}), 'J1')
            self.assertEqual([b['Action'] for b in c.calls], ['parse', 'launch', 'launch'])
            names = zipfile.ZipFile(io.BytesIO(c.sent[0][1])).namelist()
            self.assertEqual(names, ['main.py'])
            last = c.calls[2]
            self.assertEqual(last['Spec']['task']['program'], {'file': 'project.zip', 'module': 'abc', 'command': 'python main.py'})
            self.assertEqual((last['Params'], 'Text' in last, last['Check']), ({'n': 5}, False, False))
            self.assertIn('.env', said.getvalue())

    def test_check_sends_nothing(self):
        with tempfile.TemporaryDirectory() as d:
            tree(d, **{'app/main.py': 'print(1)', 'task.yaml': 'text'})
            c = FakeWork(self.DOC)
            self.assertEqual(c.check(pathlib.Path(d) / 'task.yaml')['State'], 'ready')
            self.assertEqual(c.sent, [])

    def test_program_goes_in_parts(self):
        c = FakeWork(self.DOC)
        c._program('big.zip', b'x' * (20 << 20))
        self.assertEqual([len(b) for _, b in c.sent], [16 << 20, 4 << 20])
        self.assertIn('upload=U', c.sent[1][0])

    def test_mistakes_stop_the_launch(self):
        with tempfile.TemporaryDirectory() as d:
            tree(d, **{'app/main.py': 'print(1)', 'task.yaml': 'text'})
            c = FakeWork(self.DOC, {'State': 'invalid', 'Text': 'x', 'Errors': [{'Line': 5, 'Field': 'task', 'Text': 'wrong'}]})
            with self.assertRaisesRegex(orbita.SpecError, 'line 5, task: wrong'):
                c.run(pathlib.Path(d) / 'task.yaml')

    def test_templates_and_export(self):
        c = FakeWork({})
        self.assertEqual(c.run('template:orbita-images', {'folder': 'Фото'}, trial=1), 'J1')
        self.assertEqual((c.calls[0]['Template'], c.calls[0]['Trial']), ('orbita-images', {'Index': 1}))
        self.assertEqual(c.export('J1'), 'orbita: 1')


class SeriesTest(unittest.TestCase):
    def cluster(self, answer, details):
        c = FakeWork({})
        c._send = lambda path, body, retry: json.dumps(answer).encode()
        c.detail = lambda job: details[job].pop(0) if len(details[job]) > 1 else details[job][0]
        return c

    def test_waits_for_every_task(self):
        busy = {'State': 'running'}
        details = {'A': [busy, busy, {'ID': 'A', 'State': 'failed', 'Error': 'code 7'}], 'B': [{'ID': 'B', 'State': 'done', 'Output': 'b'}]}
        c = self.cluster({'ID': 'B', 'SeriesJobs': ['A', 'B']}, details)
        with mock.patch('time.sleep'), self.assertRaises(orbita.SeriesError) as caught:
            c.run({'orbita': 1}, wait=True)
        self.assertEqual([r['State'] for r in caught.exception.runs], ['failed', 'done'])
        self.assertIn('#1 A: code 7', str(caught.exception))
        details['A'] = [{'ID': 'A', 'State': 'done', 'Output': 'a'}]
        self.assertEqual(c.run({'orbita': 1}, wait=True)['Outputs'], ['a', 'b'])
        self.assertEqual(c.run({'orbita': 1}), ['A', 'B'])

    def test_one_deadline_for_all(self):
        c = self.cluster({}, {'A': [{'State': 'running'}], 'B': [{'State': 'running'}]})
        with self.assertRaises(TimeoutError):
            c.wait(['A', 'B'], timeout=0)

    def test_only_a_schedule(self):
        for answer in ({'Schedule': {'ID': 'S'}}, {'ID': 'J', 'State': 'template', 'Schedule': {'ID': 'S'}}):
            c = self.cluster(answer, {})
            self.assertEqual([c.run({'orbita': 1}), c.run({'orbita': 1}, wait=True)], ['S', 'S'])
        # A schedule that also starts now is a task as before.
        c = self.cluster({'ID': 'J', 'State': 'pending', 'Schedule': {'ID': 'S'}}, {'J': [{'State': 'done'}]})
        self.assertEqual((c.run({'orbita': 1}), c.run({'orbita': 1}, wait=True)), ('J', {'State': 'done'}))


class ReportTest(unittest.TestCase):
    def test_progress_lines(self):
        with tempfile.TemporaryDirectory() as d:
            tree(d, **{'a.txt': 'result'})
            out = pathlib.Path(d) / 'out'
            out.mkdir()
            with mock.patch.dict(os.environ, {'CLUSTER_PROGRESS': d + '/progress', 'CLUSTER_OUTPUT': str(out)}):
                p = orbita.Progress()
                p(1.5, step='эпоха 1', loss=0.5, bad=float('nan'))
                p.result(d + '/a.txt', 'sub/b.txt')
                with self.assertRaises(ValueError):
                    p.result(d + '/a.txt', '../b.txt')
            lines = [json.loads(x) for x in (pathlib.Path(d) / 'progress').read_text(encoding='utf-8').splitlines()]
            self.assertEqual(lines, [{'progress': 1.0, 'step': 'эпоха 1', 'metrics': {'loss': 0.5}}, {'file': 'sub/b.txt'}])
            self.assertEqual((out / 'sub/b.txt').read_text(), 'result')

    def test_silent_without_the_cluster(self):
        with mock.patch.dict(os.environ, clear=True):
            orbita.Progress()(0.5, step='x')
            cp = orbita.Checkpoint()
            self.assertEqual((cp.enabled, cp.restored), (False, None))

    def test_checkpoints(self):
        with tempfile.TemporaryDirectory() as d:
            tree(d, **{'restore/state.txt': '7'})
            with mock.patch.dict(os.environ, {'CLUSTER_PROGRESS': d + '/progress', 'CLUSTER_CHECKPOINTS': d + '/cps', 'CLUSTER_RESTORE': d + '/restore'}):
                cp = orbita.Checkpoint()
                self.assertEqual((cp.restored / 'state.txt').read_text(), '7')
                with cp.save('one') as folder:
                    (folder / 'state.txt').write_text('8')
                with self.assertRaises(KeyError):
                    with cp.save('two'):
                        raise KeyError
            self.assertEqual([p.name for p in pathlib.Path(d, 'cps').iterdir()], ['one'])
            self.assertEqual(json.loads(pathlib.Path(d, 'progress').read_text()), {'checkpoint': 'one'})


class SplitTest(unittest.TestCase):
    def test_manifest_and_results(self):
        with tempfile.TemporaryDirectory() as d:
            with mock.patch.dict(os.environ, {'CLUSTER_OUTPUT': d, 'CLUSTER_PROGRESS': d + '/progress', 'CLUSTER_PART_ID': '002',
                                              'CLUSTER_STREAMS': '{"a.bin": "http://127.0.0.1:1/x/a.bin"}'}):
                s = orbita.Split()
                with self.assertRaises(ValueError):
                    s.write()
                s.part('001', {'from': 1}, weight=2, streams=['a.bin'], bytes=(0, 9), cpu=2, gpu={'memory_mib': 100})
                s.part('002')
                for wrong in ('001', '../x', ''):
                    with self.assertRaises(ValueError):
                        s.part(wrong)
                self.assertEqual(json.loads(pathlib.Path(s.write()).read_text(encoding='utf-8')), {'version': 1, 'parts': [
                    {'id': '001', 'input': {'from': 1}, 'format': 'json', 'weight': 2, 'streams': ['a.bin'], 'bytes': [0, 9], 'resources': {'cpu': 2, 'gpu': {'memory_mib': 100}}}, {'id': '002'}]})
                s.part('003', None)
                s.variant('gpu', tools=['ffmpeg.hevc_nvenc'], gpu={'memory_mib': 1}, input={'encoder': 'hevc_nvenc'})
                kept = json.loads(pathlib.Path(s.write()).read_text(encoding='utf-8'))
                self.assertEqual(kept['parts'][2], {'id': '003', 'input': None, 'format': 'json'})
                self.assertEqual(kept['variants'], [{'name': 'gpu', 'input': {'encoder': 'hevc_nvenc'}, 'tools': ['ffmpeg.hevc_nvenc'], 'resources': {'gpu': {'memory_mib': 1}}}])
                self.assertEqual(orbita.Split.read(io.StringIO('{"a": 1}')), {'a': 1})
                self.assertEqual(orbita.Split.results(io.StringIO('[1]')), [1])
                self.assertEqual(orbita.Split.read(io.StringIO('text')), 'text')
                self.assertEqual((orbita.Split.id(), orbita.stream(), orbita.stream('a.bin')), ('002',) + ('http://127.0.0.1:1/x/a.bin',) * 2)
                tree(d, **{'map.json': '{"F1": "work/A/r.bin", "F2": "http://127.0.0.1:1/x"}'})
                with mock.patch.dict(os.environ, {'CLUSTER_FILES_MAP': d + '/map.json', 'CLUSTER_FILES': d}):
                    self.assertEqual(orbita.Split.path({'file': 'F1'}), str(pathlib.Path(d, 'work/A/r.bin')))
                    self.assertEqual(orbita.Split.path('F2'), 'http://127.0.0.1:1/x')
                with self.assertRaises(SystemExit) as end:
                    orbita.Split.redo(['002'], 'damaged')
                self.assertEqual(str(end.exception), 'damaged')
                self.assertEqual(json.loads(pathlib.Path(d, 'progress').read_text()), {'redo': ['002']})


if __name__ == '__main__':
    unittest.main()
