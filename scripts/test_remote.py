"""Run: blender -b --factory-startup --online-mode --python-exit-code 1 -P scripts/test_remote.py"""

import os
from pathlib import Path
import secrets
import subprocess
import sys
import tempfile
import time
from types import SimpleNamespace
from unittest.mock import patch

import bpy
import OpenImageIO as oiio

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
import BRR_Client
from BRR_Client import engine, ui


def exercise(root):
    scene = bpy.context.scene
    scene.render.engine = 'BRR_CYCLES'
    scene.render.resolution_percentage = 100
    # Exercise downsampling and a partial final column on the preview path.
    scene.render.resolution_x = 961
    scene.render.resolution_y = 270
    # A lossy scene setting must never leak into the final F12 result.
    scene.render.image_settings.file_format = 'OPEN_EXR'
    scene.render.image_settings.exr_codec = 'DWAA'
    scene.cycles.samples = 160
    scene.cycles.use_adaptive_sampling = False
    scene.cycles.bake_type = 'NORMAL'
    nodes = bpy.context.object.active_material.node_tree.nodes
    target = nodes.new('ShaderNodeTexImage')
    nodes.active = target
    image = target.image = bpy.data.images.new('Bake', 64, 64, float_buffer=True)
    bpy.ops.wm.save_as_mainfile(filepath=str(root / 'probe.blend'))

    frames = []
    decode = engine.preview_pixels

    def capture(*args):
        pixels = decode(*args)
        assert pixels.size == 961 * 270 * 4
        frames.append(pixels.tobytes())
        return pixels

    with patch.object(engine, 'preview_pixels', capture):
        assert 'FINISHED' in bpy.ops.render.render()
    client = engine.Client(ui.preferences(bpy.context).url, ui.preferences(bpy.context).token)
    job = client.connect()[0]
    directory = client.download(job['id'], root, print, only='brr_result.exr')
    final = oiio.ImageInput.open(str(Path(directory) / 'brr_result.exr'))
    try:
        spec = final.spec()
        assert spec.get_string_attribute('compression') == 'zip'
        assert spec.format == oiio.FLOAT and (spec.width, spec.height) == (961, 270)
    finally:
        final.close()
    print('Distinct remote previews:', len(set(frames)))
    assert len(set(frames)) >= 2

    def wait():
        deadline = time.monotonic() + 30
        while time.monotonic() < deadline:
            ui.tick()
            assert not ui.state.error, ui.state.error
            if not ui.state.busy and ui.state.job and ui.state.job['status'] not in ui.ACTIVE:
                assert ui.state.job['status'] == 'completed', ui.state.job
                return
            time.sleep(0.05)
        raise TimeoutError(ui.state.message)

    ui.start(bpy.context, 'BAKE')
    wait()
    ui.start(bpy.context, 'APPLY_BAKE')
    wait()
    assert image.is_dirty and image.pixels[8322] > 0.99
    print('Applied remote normal map')


def main():
    if not bpy.app.background or bpy.data.filepath:
        raise RuntimeError('Use background factory startup with no input file')
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        binary = root / 'server'
        subprocess.run(['go', 'build', '-o', binary, '.'], cwd=ROOT / 'BRR_Server', check=True)
        token = secrets.token_hex(32)
        args = [binary, '-l', '127.0.0.1:0', '-d', root / 'data', '-b', bpy.app.binary_path,
                '--blender-arg=--threads', '--blender-arg=4', '--cycles-device', 'CPU']
        with subprocess.Popen(args, env=dict(os.environ, BRR_TOKEN=token), stderr=subprocess.PIPE, text=True) as proc:
            try:
                line = proc.stderr.readline()
                assert 'Listening on ' in line, line
                prefs = SimpleNamespace(url='http://' + line.split()[-1], token=token)
                BRR_Client.register()
                try:
                    with patch.object(ui, 'preferences', return_value=prefs):
                        exercise(root)
                finally:
                    BRR_Client.unregister()
            except Exception:
                for log in root.rglob('render.log'):
                    print(log.read_text(errors='replace')[-1500:])
                raise
            finally:
                proc.terminate()
                proc.wait(10)


if __name__ == '__main__':
    main()
