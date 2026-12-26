"""Run with blender -b -t 4 --factory-startup --python-exit-code 1 -P scripts/probe_cycles.py.

Disposable process only: this changes private, process-wide Cycles state.
"""

import os
import tempfile
import time

import _cycles
import bpy
import cycles
import numpy as np


def run(scene, directory, progressive):
    if progressive:
        # Keep Blender headless but allow the Cycles scheduler to issue display updates.
        config = bpy.utils.user_resource('CONFIG', path='')
        _cycles.init(os.path.dirname(cycles.engine.__file__), os.path.dirname(os.path.abspath(config)), False)

    original = cycles.engine.render
    frames = []
    start = time.monotonic()

    def render(engine, depsgraph):
        def capture(*args):
            result = engine.get_result()
            if not result or not result.layers:
                return
            combined = result.layers[0].passes.get('Combined')
            if not combined or not len(combined.rect):
                return
            # Cheap change detector specific to the opaque factory cube scene.
            center = len(combined.rect) // 2 + 240
            pixel = tuple(combined.rect[center])
            if not pixel[3] or (frames and tuple(frames[-1][center]) == pixel):
                return
            pixels = np.empty(len(combined.rect) * 4, dtype=np.float32)
            combined.rect.foreach_get(pixels)
            frames.append(pixels.reshape(-1, 4))
            print(f'Capture {len(frames)} at {time.monotonic() - start:.3f}s', flush=True)

        # Only during rendering: route tile updates to RenderResult rather than the GPU display.
        previous = engine.is_preview
        engine.is_preview = progressive
        bpy.app.handlers.render_stats.append(capture)
        try:
            original(engine, depsgraph)
            capture()
        finally:
            bpy.app.handlers.render_stats.remove(capture)
            engine.is_preview = previous

    scene.render.filepath = os.path.join(directory, f'{progressive}.exr')
    cycles.engine.render = render
    try:
        if 'FINISHED' not in bpy.ops.render.render(write_still=True):
            raise RuntimeError('Render failed')
    finally:
        cycles.engine.render = original

    image = bpy.data.images.load(scene.render.filepath)
    try:
        saved = np.empty(len(image.pixels), dtype=np.float32)
        image.pixels.foreach_get(saved)
    finally:
        bpy.data.images.remove(image)
    return frames, saved


def main():
    if not bpy.app.background or bpy.data.filepath:
        raise RuntimeError('Use background mode with --factory-startup and no input file')
    scene = bpy.context.scene
    scene.render.engine = 'CYCLES'
    scene.render.resolution_x = 480
    scene.render.resolution_y = 270
    scene.render.resolution_percentage = 100
    scene.cycles.samples = 256
    scene.cycles.use_adaptive_sampling = False
    scene.cycles.use_denoising = True
    settings = scene.render.image_settings
    settings.file_format = 'OPEN_EXR'
    settings.color_depth = '32'
    settings.color_mode = 'RGBA'
    with tempfile.TemporaryDirectory() as directory:
        baseline, reference = run(scene, directory, False)
        frames, saved = run(scene, directory, True)
    print('Baseline and progressive captures:', len(baseline), len(frames))
    print('Combined mean absolute errors:', [float(np.abs(f - baseline[-1]).mean()) for f in frames])
    print('Saved EXR maximum absolute error:', float(np.abs(saved - reference).max()))
    if len(frames) < 2 or not np.array_equal(reference, saved):
        raise RuntimeError('Missing intermediate capture or changed final EXR pixels')


main()
