# SPDX-License-Identifier: GPL-3.0-or-later

from pathlib import Path
from tempfile import TemporaryDirectory
from time import sleep


import bpy
import numpy as np

from . import ui
from .client import ACTIVE, Client, REMOTE_ENGINES
from .file_sync import project_files, snapshot

_keymaps = []


class RenderCancelled(Exception):
    pass


def preview_pixels(data, width, height):
    # The worker samples every stride-th pixel, starting at Blender's bottom left.
    stride = (max(width, height) + 959) // 960
    rows, cols = ((n + stride - 1) // stride for n in (height, width))
    import OpenImageIO as oiio
    with TemporaryDirectory(prefix='brr-preview-') as directory:
        path = Path(directory) / 'frame.exr'
        path.write_bytes(data)
        image = oiio.ImageInput.open(str(path))
        if not image:
            raise ValueError('Invalid preview EXR')
        try:
            spec = image.spec()
            if (image.format_name() != 'openexr' or spec.deep or spec.depth != 1
                    or (spec.width, spec.height) != (cols, rows)
                    or tuple(spec.channelnames) != ('R', 'G', 'B', 'A')):
                raise ValueError('Unexpected preview format or dimensions')
            pixels = image.read_image(oiio.FLOAT)
            if pixels is None:
                raise ValueError(image.geterror())
        finally:
            image.close()
    pixels = pixels[::-1]  # EXR scanlines are top-down, Blender passes bottom-up.
    if stride > 1:
        pixels = pixels.repeat(stride, axis=0).repeat(stride, axis=1)[:height, :width]
    return pixels.ravel()


def render_still(engine, depsgraph):
    client = job_id = result = None
    loaded = False

    def check_cancel(message=None):
        if engine.test_break():
            raise RenderCancelled
        if message:
            engine.update_stats('BRR', message)

    try:
        if engine.is_animation:
            raise ValueError('Use Render > Render Animation Remotely or the BRR panel')
        if not bpy.app.online_access:
            raise ValueError('Enable Allow Online Access in Blender preferences')
        context = bpy.context
        scene = depsgraph.scene_eval
        settings = scene.render
        if settings.use_border or settings.use_multiview:
            raise ValueError('Remote Render Result does not support render borders or multiview')
        prefs = ui.preferences(context)
        client = Client(prefs.url, prefs.token)
        files, blend = project_files(*snapshot(bpy, context.window_manager.brr_project))
        job = client.submit(files, blend, False, scene.frame_current, check_cancel,
                            engine=REMOTE_ENGINES[engine.bl_idname], scene=scene.name, result_exr=True)
        job_id = job['id']
        scale = settings.resolution_percentage
        width = max(1, settings.resolution_x * scale // 100)
        height = max(1, settings.resolution_y * scale // 100)
        result = engine.begin_result(0, 0, width, height)
        if result is None or not result.layers:
            raise RuntimeError('Could not create a Blender render layer')
        previews = engine.bl_idname == 'BRR_CYCLES'
        etag = None
        while job['status'] in ACTIVE:
            check_cancel(job['status'].capitalize())
            engine.update_progress(job['progress'])
            if previews and job['status'] == 'rendering':
                try:
                    etag, data = client.preview(job_id, etag)
                    if data:
                        pixels = preview_pixels(data, width, height)
                        result.layers[0].passes['Combined'].rect.foreach_set(pixels)
                        engine.update_result(result)
                        del pixels
                except Exception as exc:
                    previews = False
                    engine.report({'WARNING'}, f'Live preview disabled: {exc}')
            sleep(0.35)
            job = client.status(job_id)
        job_id = None
        check_cancel()
        if job['status'] != 'completed':
            raise RuntimeError(job['error'] or f"Remote render {job['status']}")

        with TemporaryDirectory(prefix='brr-') as directory:
            filename = 'brr_result.exr'
            output = Path(client.download(job['id'], directory, check_cancel, only=filename)) / filename
            check_cancel()
            result.layers[0].load_from_file(str(output))
            loaded = True
        engine.update_progress(1.0)
    except RenderCancelled:
        if job_id is not None:
            try:
                client.status(job_id, cancel=True)
            except Exception as exc:
                engine.report({'WARNING'}, f'Could not cancel remote job {job_id}: {exc}')
    except Exception as exc:
        message = f'BRR: {exc}'
        if job_id is not None:
            message += f' (check remote job {job_id} in the BRR panel)'
        engine.report({'ERROR'}, message)
    finally:
        if result is not None:
            engine.end_result(result, cancel=not loaded)


class BRR_Cycles(bpy.types.RenderEngine):
    bl_idname = 'BRR_CYCLES'
    bl_label = 'Cycles (Remote)'
    bl_use_preview = False
    bl_use_postprocess = False  # Return the final image; the server runs post-processing.
    render = render_still


class BRR_Eevee(bpy.types.RenderEngine):
    bl_idname = 'BRR_EEVEE'
    bl_label = 'EEVEE (Remote)'
    bl_use_preview = False
    bl_use_postprocess = False
    render = render_still


class BRR_OT_render_animation(bpy.types.Operator):
    bl_idname = 'brr.render_animation'
    bl_label = 'Render Animation Remotely'

    @classmethod
    def poll(cls, context):
        return context.scene is not None and context.scene.render.engine in REMOTE_ENGINES

    def execute(self, context):
        if ui.state.busy:
            self.report({'WARNING'}, 'BRR is already performing an operation')
            return {'CANCELLED'}
        ui.start(context, 'ANIMATION')
        if ui.state.error:
            self.report({'ERROR'}, ui.state.error)
            return {'CANCELLED'}
        self.report({'INFO'}, 'Submitting animation; see the BRR panel for progress')
        return {'FINISHED'}


def draw_render_menu(self, context):
    if BRR_OT_render_animation.poll(context):
        self.layout.operator(BRR_OT_render_animation.bl_idname)


CLASSES = (BRR_Cycles, BRR_Eevee, BRR_OT_render_animation)


def register():
    for cls in CLASSES:
        bpy.utils.register_class(cls)
    bpy.types.TOPBAR_MT_render.append(draw_render_menu)
    keyconfig = bpy.context.window_manager.keyconfigs.addon
    if keyconfig:
        keymap = keyconfig.keymaps.new(name='Screen', space_type='EMPTY')
        item = keymap.keymap_items.new('brr.render_animation', 'F12', 'PRESS', ctrl=True, head=True)
        _keymaps.append((keymap, item))


def unregister():
    for keymap, item in _keymaps:
        keymap.keymap_items.remove(item)
    _keymaps.clear()
    bpy.types.TOPBAR_MT_render.remove(draw_render_menu)
    for cls in reversed(CLASSES):
        bpy.utils.unregister_class(cls)
