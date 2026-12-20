"""Offline tests for the SDK. Run: python -m unittest discover -s sdk"""
import json
import unittest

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


if __name__ == '__main__':
    unittest.main()
