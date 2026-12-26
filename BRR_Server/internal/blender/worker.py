import hashlib
import json
import os
import sys
import time

from contextlib import contextmanager, nullcontext

import bpy


def redirect_node(node, directory):
    os.makedirs(directory, exist_ok=True)
    if hasattr(node, "base_path"):
        # Before Blender 5, multilayer EXR treats base_path as a file prefix.
        if node.format.file_format == "OPEN_EXR_MULTILAYER":
            node.base_path = os.path.join(directory, "layers_")
        else:
            node.base_path = directory + os.sep
            for index, slot in enumerate(node.file_slots):
                slot.path = f"slot_{index}_"
    else:
        node.directory = directory + os.sep
        node.file_name = "image_"
        for index, item in enumerate(node.file_output_items):
            item.name = f"slot_{index}"



def redirect_compositor(output):
    trees = [getattr(scene, "compositing_node_group", None)
             or getattr(scene, "node_tree", None) for scene in bpy.data.scenes]
    seen = set()
    count = 0
    while trees:
        tree = trees.pop()
        if tree is None or tree.as_pointer() in seen:
            continue
        seen.add(tree.as_pointer())
        for node in tree.nodes:
            if node.bl_idname == "CompositorNodeGroup":
                trees.append(node.node_tree)
            elif node.bl_idname == "CompositorNodeOutputFile":
                count += 1
                redirect_node(node, os.path.join(output, f"compositor_{count}"))


def bake_job(scene, request, output):
    import numpy as np

    settings = scene.render.bake
    if settings.use_multires or settings.target != 'IMAGE_TEXTURES' or settings.save_mode != 'INTERNAL':
        raise ValueError('Only internal image texture baking without multires is supported')
    layer = scene.view_layers.get(request['view_layer'])
    if layer is None:
        raise ValueError('Bake view layer not found')
    window = bpy.context.window
    window.scene = scene
    window.view_layer = layer
    names = request['selected']
    if not isinstance(names, list) or len(set(names)) != len(names) or request['active'] not in names:
        raise ValueError('Invalid bake selection')
    if settings.use_selected_to_active and len(names) < 2:
        raise ValueError('Selected to Active requires a source mesh')
    local_objects = {obj.name: obj for obj in layer.objects if not obj.library}
    selected = []
    for name in names:
        obj = local_objects.get(name)
        if (not obj or obj.type != 'MESH' or obj.mode != 'OBJECT' or obj.hide_render
                or not obj.visible_get(view_layer=layer)):
            raise ValueError(f'Expected a visible local mesh in Object Mode: {name}')
        selected.append(obj)
    active = selected[names.index(request['active'])]
    for obj in layer.objects:
        if obj.select_get(view_layer=layer):
            obj.select_set(False, view_layer=layer)
    for obj in selected:
        obj.select_set(True, view_layer=layer)
    layer.objects.active = active
    if set(bpy.context.selected_objects) != set(selected):
        raise ValueError('Could not restore bake selection')

    images = {}
    for obj in [active] if settings.use_selected_to_active else selected:
        if not obj.data.uv_layers or not obj.material_slots:
            raise ValueError(f'{obj.name}: texture baking requires UVs and materials')
        for slot in obj.material_slots:
            tree = slot.material and slot.material.node_tree
            node = tree and tree.nodes.active
            if not node or node.type != 'TEX_IMAGE' or not node.image:
                raise ValueError(f'{obj.name}: missing active Image Texture')
            image = node.image
            if (image.library or not image.is_editable or image.source not in {'FILE', 'GENERATED'}
                    or image.type not in {'IMAGE', 'UV_TEST'} or image.is_multiview or image.use_multiview
                    or not all(image.size) or image.channels != 4 or image.is_dirty):
                raise ValueError(f'Unsupported bake image: {image.name}')
            images[image.name] = image
    targets = request['targets']
    if not isinstance(targets, list) or len(targets) != len(images) or set(targets) != images.keys():
        raise ValueError('Active bake targets differ from the submitted images')

    # Preserve Blender pixel values directly (including non-color maps and HDR).
    headers = []
    for name in targets:
        image = images[name]
        pixels = np.empty(len(image.pixels), dtype='<f4')
        image.pixels.foreach_get(pixels)
        headers.append([image.name, list(image.size), image.is_float, image.colorspace_settings.name,
                        image.alpha_mode, hashlib.sha256(pixels).hexdigest()])
        del pixels
    result = bpy.ops.object.bake(type=request['type'], save_mode='INTERNAL')
    if 'FINISHED' not in result or not all(image.is_dirty for image in images.values()):
        raise RuntimeError('Bake cancelled or did not update every target')
    with open(os.path.join(output, 'brr_bake.bin'), 'xb') as stream:
        for header in headers:
            image = images[header[0]]
            stream.write((json.dumps(header) + '\n').encode())
            pixels = np.empty(len(image.pixels), dtype='<f4')
            image.pixels.foreach_get(pixels)
            pixels.tofile(stream)
            del pixels


@contextmanager
def progressive_render(path, settings):
    import _cycles
    import cycles
    import numpy as np

    width, height = (max(1, n * settings.resolution_percentage // 100)
                     for n in (settings.resolution_x, settings.resolution_y))
    stride = (max(width, height) + 959) // 960
    original = cycles.engine.render
    config = bpy.utils.user_resource('CONFIG', path='')
    paths = os.path.dirname(cycles.engine.__file__), os.path.dirname(os.path.abspath(config))

    def render(engine, depsgraph):
        next_capture = 0
        pixels = None
        previous = None

        def capture(*args):
            nonlocal next_capture, pixels, previous
            now = time.monotonic()
            if now < next_capture:
                return
            try:
                result = engine.get_result()
                if not result or not result.layers:
                    return
                combined = result.layers[0].passes.get('Combined')
                if not combined or len(combined.rect) != width * height:
                    return
                if pixels is None:
                    pixels = np.empty(width * height * 4, dtype=np.float32)
                combined.rect.foreach_get(pixels)
                small = pixels.reshape(height, width, 4)[::stride, ::stride]
                if previous is None and not small.any():
                    next_capture = now + 0.01
                    return
                next_capture = now + 0.4
                frame = np.clip(small, -65504, 65504).astype('<f2')
                if previous is not None and np.array_equal(frame, previous):
                    return
                # OpenImageIO expects top-down rows; Blender's pass starts at the bottom.
                import OpenImageIO as oiio
                temp = path + '.tmp.exr'
                spec = oiio.ImageSpec(frame.shape[1], frame.shape[0], 4, oiio.HALF)
                spec.attribute('compression', 'dwaa:100')
                output = oiio.ImageOutput.create(temp)
                if not output or not output.open(temp, spec):
                    raise RuntimeError('Cannot open preview EXR')
                try:
                    if not output.write_image(np.ascontiguousarray(frame[::-1])):
                        raise RuntimeError(output.geterror())
                finally:
                    closed = output.close()
                if not closed:
                    raise RuntimeError(output.geterror())
                try:
                    os.replace(temp, path)
                except PermissionError:
                    # Windows may still have the last frame open for download.
                    if os.name == 'nt':
                        return
                    raise
                previous = frame
            except Exception as exc:
                next_capture = float('inf')
                print(f'BRR preview disabled: {exc}', flush=True)

        # Preview mode routes intermediate tiles to RenderResult instead of a GPU display.
        was_preview = engine.is_preview
        engine.is_preview = True
        bpy.app.handlers.render_stats.append(capture)
        try:
            original(engine, depsgraph)
        finally:
            bpy.app.handlers.render_stats.remove(capture)
            engine.is_preview = was_preview

    # Enable display scheduling only for this job, including when reusing a worker.
    _cycles.init(*paths, False)
    try:
        cycles.engine.render = render
        yield
    finally:
        cycles.engine.render = original
        _cycles.init(*paths, bpy.app.background)


def render_job(job):
    output, animation, frame = job["output"], job["animation"], job["frame"]
    result = bpy.ops.wm.open_mainfile(filepath=job["blend"], load_ui=False, use_scripts=False)
    if "FINISHED" not in result:
        raise RuntimeError("Could not open blend file")

    scene_name = job.get("scene")
    scene = bpy.data.scenes.get(scene_name) if scene_name else bpy.context.scene
    if scene is None:
        raise ValueError(f"Scene not found: {scene_name!r}")
    render = scene.render
    if engine := job.get("engine"):
        render.engine = engine

    bake = job.get('bake')
    if bake is not None and (animation or job.get('result_exr') or engine != 'CYCLES' or not scene_name):
        raise ValueError('Texture baking requires a single Cycles frame and scene')

    if animation:
        total = len(range(scene.frame_start, scene.frame_end + 1, scene.frame_step))
        render.filepath = os.path.join(output, "render_")
    else:
        total = 1
        scene.frame_set(frame)
        if scene.frame_current != frame:
            raise ValueError("Frame outside Blender's supported range")
        if bake is not None:
            return bake_job(scene, bake, output)
        if render.is_movie_format:
            render.image_settings.file_format = "PNG"
        render.filepath = os.path.join(output, f"render_{scene.frame_current:04d}")
        if job.get("result_exr"):
            if render.use_border or render.use_multiview:
                raise ValueError("Remote Render Result does not support render borders or multiview")
            render.image_settings.file_format = "OPEN_EXR"
            render.image_settings.color_mode = "RGBA"
            render.image_settings.color_depth = "32"
            render.image_settings.exr_codec = "ZIP"
            render.filepath = os.path.join(output, "brr_result")

    render.use_file_extension = True
    render.use_overwrite = True
    render.use_placeholder = False
    if render.use_multiview:
        for index, view in enumerate(render.views):
            view.file_suffix = f"_view_{index}"
    redirect_compositor(output)

    completed = 0

    def written(*args):
        nonlocal completed
        completed += 1
        if completed < total:
            print(f"\nBRR_PROGRESS {completed / total}", flush=True)

    bpy.app.handlers.render_write.append(written)
    try:
        preview = job.get('preview')
        with progressive_render(preview, render) if preview else nullcontext():
            result = bpy.ops.render.render(animation=animation, write_still=not animation, scene=scene.name)
        if "FINISHED" not in result:
            raise RuntimeError("Render cancelled or failed")
    finally:
        bpy.app.handlers.render_write.remove(written)


def main():
    if os.environ.pop("BRR_RENDER_WORKER", None) != "1":
        render_job(json.loads(os.environ.pop("BRR_RENDER_JOB")))
        print("\nBRR_DONE", flush=True)
        return

    startup_dir = os.getcwd()
    for line in sys.stdin:
        job = json.loads(line)
        os.chdir(os.path.dirname(job["output"]))
        try:
            render_job(job)
        finally:
            os.chdir(startup_dir)
        print("\nBRR_DONE", flush=True)


main()
