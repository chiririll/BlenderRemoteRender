"""Run with python3 integration_test.py from BRR_Server. No Blender required."""
import hashlib
import os
from pathlib import Path
import secrets
import subprocess
import sys
import tempfile
import time
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'BRR_Client'))
from client import Client


class Integration(unittest.TestCase):
    def test_workflow(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            binary = root / 'server'
            subprocess.run(['go', 'build', '-o', binary, '.'], check=True)
            blender = root / 'blender'
            blender.write_text('''#!/usr/bin/env python3
import os, sys, time
from pathlib import Path
assert 'BRR_TOKEN' not in os.environ
blend, output, animation, frame = sys.argv[-4:]
assert Path(blend).read_bytes() == b'scene'
assert Path('input/images/image.png').read_bytes() == b'asset'
if frame == '2':
    time.sleep(30)
Path(output, 'frame 1.png').write_bytes(b'render')
print('BRR_DONE')
''')
            blender.chmod(0o700)
            token = secrets.token_hex(32)
            def launch():
                proc = subprocess.Popen([binary, '-listen', '127.0.0.1:0', '-data', root / 'data',
                                         '-blender', blender], stderr=subprocess.PIPE, text=True,
                                        env=dict(os.environ, BRR_TOKEN=token))
                self.addCleanup(proc.stderr.close)
                self.addCleanup(proc.wait, 10)
                self.addCleanup(proc.terminate)
                line = proc.stderr.readline()
                self.assertIn('Listening on ', line)
                return proc, 'http://' + line.split()[-1]

            proc, url = launch()
            with self.assertRaisesRegex(RuntimeError, '401'):
                Client(url, 'wrong').connect()
            client = Client(url, token)
            self.assertEqual(client.connect(), [])
            blend = root / 'test.blend'
            blend.write_bytes(b'scene')
            asset = root / 'image.png'
            asset.write_bytes(b'asset')
            digest = hashlib.sha256(b'scene').hexdigest()
            with asset.open('rb') as stream, self.assertRaisesRegex(RuntimeError, '400'):
                client.request('PUT', '/blobs/' + digest, upload=stream)
            notifications = []
            def submit(frame):
                return client.submit({'test.blend': blend, 'images/image.png': asset}, 'test.blend',
                                     False, frame, notifications.append)['id']

            def wait(identifier, status):
                for _ in range(200):
                    job = client.status(identifier)
                    if job['status'] == status:
                        return
                    time.sleep(.025)
                self.fail(job)

            first = submit(1)
            wait(first, 'completed')
            directory = client.download(first, root, notifications.append)
            self.assertEqual((Path(directory) / 'frame 1.png').read_bytes(), b'render')
            with self.assertRaisesRegex(RuntimeError, '400'):
                client.request('POST', '/jobs', {'blend_file': '../bad.blend', 'files': {'../bad.blend': digest}})
            notifications.clear()
            running = submit(2)
            wait(running, 'rendering')
            queued = submit(1)
            self.assertEqual(client.status(queued, cancel=True)['status'], 'cancelled')
            self.assertEqual(client.status(running, cancel=True)['status'], 'cancelled')
            active = submit(2)
            wait(active, 'rendering')
            pending = submit(1)
            self.assertFalse(any(n.startswith('Uploading') for n in notifications))
            proc.terminate()
            self.assertEqual(proc.wait(10), 0)
            _, url = launch()
            client = Client(url, token)
            wait(pending, 'completed')
            self.assertEqual(client.status(active)['status'], 'interrupted')
            self.assertEqual(client.connect()[0]['id'], pending)


if __name__ == '__main__':
    unittest.main()
