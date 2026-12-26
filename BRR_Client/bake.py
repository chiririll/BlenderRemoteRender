# SPDX-License-Identifier: GPL-3.0-or-later

import hashlib
import json
from pathlib import Path
from tempfile import TemporaryDirectory

import bpy
import numpy as np


OUTPUT = 'brr_bake.bin'


def fingerprint(image):
    if (image.library or not image.is_editable or image.source not in {'FILE', 'GENERATED'}
            or image.type not in {'IMAGE', 'UV_TEST'} or image.is_multiview or image.use_multiview
            or not all(image.size) or image.channels != 4):
        raise ValueError(f'{image.name}: expected a local, single RGBA image (no UDIM or multiview)')
    if image.is_dirty:
        raise ValueError(f'{image.name} has unsaved pixel changes')
    pixels = np.empty(len(image.pixels), dtype='<f4')
    image.pixels.foreach_get(pixels)
    return (image.session_uid, image.source, image.filepath, list(image.size), image.is_float,
            image.colorspace_settings.name, image.alpha_mode, hashlib.sha256(pixels).hexdigest())


def prepare(context):
    scene = context.scene
    settings = scene.render.bake
    if scene.render.engine not in {'CYCLES', 'BRR_CYCLES'}:
        raise ValueError('Select Cycles or Cycles (Remote) for texture baking')
    if settings.use_multires or settings.target != 'IMAGE_TEXTURES' or settings.save_mode != 'INTERNAL':
        raise ValueError('Only internal image texture baking without multires is supported')
    active = context.active_object
    selected = sorted(context.selected_objects, key=lambda obj: obj.name)
    if context.mode != 'OBJECT' or active is None or active not in selected:
        raise ValueError('Select the active mesh in Object Mode')
    if any(obj.type != 'MESH' or obj.library or obj.hide_render or obj.mode != 'OBJECT' for obj in selected):
        raise ValueError('Select only local, renderable meshes')
    if settings.use_selected_to_active and len(selected) < 2:
        raise ValueError('Selected to Active requires a source mesh')

    images = {}
    for obj in [active] if settings.use_selected_to_active else selected:
        if not obj.data.uv_layers or not obj.material_slots:
            raise ValueError(f'{obj.name}: texture baking requires UVs and materials')
        for slot in obj.material_slots:
            tree = slot.material and slot.material.node_tree
            node = tree and tree.nodes.active
            if not node or node.type != 'TEX_IMAGE' or not node.image:
                raise ValueError(f'{obj.name}: activate an Image Texture with an image in each material')
            image = node.image
            if image.name not in images:
                images[image.name] = fingerprint(image)
            elif image.session_uid != images[image.name][0]:
                raise ValueError(f'Ambiguous bake target: {image.name}')
    request = dict(active=active.name, selected=[obj.name for obj in selected],
                   view_layer=context.view_layer.name, type=scene.cycles.bake_type,
                   targets=list(images))
    return request, (bpy.data.filepath, images)


def download(client, identifier, snapshot, notify):
    # Read only the expected buffers, never allocate from server-provided dimensions.
    buffers = []
    with TemporaryDirectory() as directory:
        path = Path(client.download(identifier, directory, notify, only=OUTPUT)) / OUTPUT
        with path.open('rb') as stream:
            for name, (_, _, _, size, floating, space, alpha, digest) in snapshot[1].items():
                header = json.loads(stream.readline(4096))
                if header != [name, size, floating, space, alpha, digest]:
                    raise ValueError(f'Remote bake target differs from local image: {name}')
                count = size[0] * size[1] * 4
                pixels = np.fromfile(stream, dtype='<f4', count=count)
                if pixels.size != count or not np.isfinite(pixels).all():
                    raise ValueError(f'Invalid baked pixels for {name}')
                buffers.append(pixels)
            if stream.read(1):
                raise ValueError('Unexpected extra bake data')
    return buffers


def apply(snapshot, buffers):
    filepath, targets = snapshot
    if bpy.data.filepath != filepath or len(buffers) != len(targets):
        raise ValueError('Bake no longer matches the current project')
    # Validate the entire set on the main thread before changing any image.
    images = []
    for name, expected in targets.items():
        image = bpy.data.images.get((name, None))
        if not image or fingerprint(image) != expected:
            raise ValueError(f'Bake target changed or removed: {name}')
        images.append(image)
    for image, pixels in zip(images, buffers):
        image.pixels.foreach_set(pixels)
        image.update()
