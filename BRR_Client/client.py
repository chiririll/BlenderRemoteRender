# SPDX-License-Identifier: GPL-3.0-or-later

import hashlib
import http.client
import json
import math
import os
from pathlib import Path
import re
import shutil
import tempfile
from urllib.parse import quote, urlsplit

REMOTE_ENGINES = {'BRR_CYCLES': 'CYCLES', 'BRR_EEVEE': 'BLENDER_EEVEE'}
ACTIVE = {'queued', 'rendering'}
STATUSES = ACTIVE | {'completed', 'failed', 'cancelled', 'interrupted'}
CHUNK = 1024 * 1024


def safe_path(name):
    """Require canonical relative POSIX paths, also safe on Windows."""
    if not isinstance(name, str):
        raise ValueError('Invalid file name')
    for part in name.split('/'):
        if (not part or not part.isprintable() or part.endswith((' ', '.'))
                or any(c in part for c in '\\:*?"<>|%')
                or re.fullmatch(r'CON|PRN|AUX|NUL|CONIN\$|CONOUT\$|(?:COM|LPT)[0-9¹²³]',
                                part.split('.')[0].rstrip(), re.I)):
            raise ValueError(f'Unsafe file name: {name!r}')
    return name


def job_id(value):
    if not isinstance(value, str) or not re.fullmatch(r'[A-Za-z0-9_-][A-Za-z0-9_.-]{0,127}', value):
        raise ValueError('Invalid job ID')
    return safe_path(value)


def validate_job(job, expected=None):
    if not isinstance(job, dict):
        raise ValueError('Invalid job response')
    identifier = job_id(job.get('id'))
    safe_path(job.get('blend_file'))
    progress = job.get('progress')
    if (expected is not None and expected != identifier
            or job.get('status') not in STATUSES
            or type(progress) not in (int, float) or not math.isfinite(progress) or not 0 <= progress <= 1
            or type(job.get('animation')) is not bool or type(job.get('frame')) is not int
            or not isinstance(job.get('error'), (str, type(None)))):
        raise ValueError('Invalid job response')
    return job


class Client:
    def __init__(self, url, token):
        base = urlsplit(url.strip())
        if (base.scheme not in ('http', 'https') or not base.hostname or base.username is not None
                or base.query or base.fragment or '\\' in url):
            raise ValueError('Enter an HTTP(S) base URL without credentials, query or fragment')
        if not token or not token.isascii() or not token.isprintable() or ' ' in token:
            raise ValueError('Enter a valid bearer token')
        self.connection = http.client.HTTPSConnection if base.scheme == 'https' else http.client.HTTPConnection
        self.host, self.port = base.hostname, base.port
        self.prefix = quote(base.path.rstrip('/'), safe='/%') + '/api/v1'
        self.headers = {'Authorization': 'Bearer ' + token}

    def request(self, method, path, data=None, *, upload=None, output=None, size=None):
        # Use a fresh connection and never follow redirects carrying credentials.
        conn = self.connection(self.host, self.port, timeout=60)
        headers = self.headers.copy()
        body = None
        if upload is not None:
            body = upload
            headers['Content-Type'] = 'application/octet-stream'
            headers['Content-Length'] = str(os.fstat(upload.fileno()).st_size)
        elif data is not None:
            body = json.dumps(data).encode()
            headers['Content-Type'] = 'application/json'
        try:
            conn.request(method, self.prefix + path, body, headers)
            with conn.getresponse() as response:
                if not 200 <= response.status < 300:
                    message = response.reason
                    try:
                        error = json.loads(response.read(65536))
                        if isinstance(error, dict) and isinstance(error.get('error'), str):
                            message = error['error']
                    except ValueError:
                        pass
                    raise RuntimeError(f'HTTP {response.status}: {message}')
                if upload is not None:
                    return
                if output is not None:
                    remaining = size
                    while chunk := response.read(min(CHUNK, remaining + 1)):
                        remaining -= len(chunk)
                        if remaining < 0:
                            raise ValueError('Oversized output')
                        output.write(chunk)
                    if remaining:
                        raise ValueError('Incomplete output')
                    return
                return json.load(response)
        finally:
            conn.close()

    def connect(self):
        if self.request('GET', '/info').get('version') != '1':
            raise ValueError('Unsupported render API version')
        jobs = self.request('GET', '/jobs')
        if not isinstance(jobs, list):
            raise ValueError('Invalid jobs list')
        return [validate_job(job) for job in jobs]

    def status(self, identifier, cancel=False):
        path = '/jobs/' + job_id(identifier)
        job = self.request('POST', path + '/cancel') if cancel else self.request('GET', path)
        return validate_job(job, identifier)

    def preview(self, identifier, etag):
        headers = self.headers.copy()
        if etag:
            headers['If-None-Match'] = etag
        conn = self.connection(self.host, self.port, timeout=5)
        try:
            conn.request('GET', self.prefix + '/jobs/' + job_id(identifier) + '/preview', headers=headers)
            with conn.getresponse() as response:
                if response.status in (204, 304):
                    return etag, None
                if response.status != 200:
                    raise RuntimeError(f'Preview HTTP {response.status}')
                if not response.length or response.length > 8 * CHUNK:
                    raise ValueError('Invalid preview length')
                return response.getheader('ETag'), response.read()
        finally:
            conn.close()

    def submit(self, files, blend, animation, frame, notify, *, engine='', scene='', result_exr=False, bake=None):
        manifest, sources = {}, {}
        for index, (name, source) in enumerate(files.items(), 1):
            notify(f'Hashing {index}/{len(files)}')
            with source.open('rb') as stream:
                digest = hashlib.file_digest(stream, 'sha256').hexdigest()
            manifest[safe_path(name)] = digest
            sources[digest] = source
        if blend not in manifest:
            raise ValueError('Saved blend file not found')
        missing = self.request('POST', '/missing', {'hashes': list(sources)})['missing']
        if not isinstance(missing, list) or any(h not in sources for h in missing):
            raise ValueError('Invalid missing blob list')
        for index, digest in enumerate(dict.fromkeys(missing), 1):
            notify(f'Uploading {index}/{len(missing)}')
            with sources[digest].open('rb') as stream:
                self.request('PUT', '/blobs/' + digest, upload=stream)
        notify('Submitting bake' if bake else 'Submitting render')
        payload = {'files': manifest, 'blend_file': blend, 'animation': animation, 'frame': frame}
        if engine:
            payload['engine'] = engine
        if scene:
            payload['scene'] = scene
        if result_exr:
            payload['result_exr'] = True
        if bake is not None:
            payload['bake'] = bake
        return validate_job(self.request('POST', '/jobs', payload))

    def download(self, identifier, directory, notify, *, only=None):
        endpoint = '/jobs/' + job_id(identifier) + '/outputs'
        outputs = self.request('GET', endpoint)
        if not isinstance(outputs, list) or not outputs:
            raise ValueError('No outputs available')
        files = {}
        for item in outputs:
            name = safe_path(item['path'])
            size = item['size']
            if name in files or type(size) is not int or size < 0:
                raise ValueError('Invalid output listing')
            files[name] = size
        if only is not None:
            if only not in files:
                raise ValueError(f'Remote job did not produce {only}')
            files = {only: files[only]}
        parent = Path(directory).resolve()
        parent.mkdir(parents=True, exist_ok=True)
        # A fresh private tree avoids existing symlinks and never replaces earlier downloads.
        root = Path(tempfile.mkdtemp(prefix=f'job-{identifier}-', dir=parent))
        try:
            for index, (name, size) in enumerate(files.items(), 1):
                notify(f'Downloading {index}/{len(files)}')
                target = root / name
                target.parent.mkdir(parents=True, exist_ok=True)
                target.resolve().relative_to(root)
                with target.open('xb') as stream:
                    self.request('GET', endpoint + '/' + quote(name), output=stream, size=size)
        except Exception:
            shutil.rmtree(root, ignore_errors=True)
            raise
        return str(root)
