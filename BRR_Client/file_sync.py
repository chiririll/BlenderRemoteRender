# SPDX-License-Identifier: GPL-3.0-or-later

import os
from pathlib import Path
import re

from .client import safe_path


def snapshot(bpy, project_root):
    """Collect plain strings only. Blender data must not cross into the worker."""
    if not bpy.data.is_saved or not bpy.data.filepath:
        raise ValueError('Save the blend file first')
    if bpy.data.is_dirty:
        raise ValueError('Save changes before submitting')
    blend = bpy.data.filepath
    root = bpy.path.abspath(project_root) if project_root else os.path.dirname(blend)
    references = set()

    def add(owner, attr='filepath', *, sequence=False, directory=False, library=None):
        path = getattr(owner, attr, '')
        if not path or path == '<builtin>' or getattr(owner, 'packed_file', None):
            return
        library = library or getattr(owner, 'library', None)
        references.add((bpy.path.abspath(path, library=library), sequence, directory))

    for collection in ('images', 'sounds', 'movieclips', 'fonts', 'cache_files', 'volumes'):
        for item in getattr(bpy.data, collection, ()):
            if getattr(item, 'source', '') not in {'GENERATED', 'VIEWER'}:
                add(item, sequence=getattr(item, 'source', '') in {'SEQUENCE', 'TILED'}
                    or getattr(item, 'is_sequence', False))
    for lib in bpy.data.libraries:
        add(lib, library=lib.parent)
    for obj in bpy.data.objects:
        for modifier in obj.modifiers:
            add(modifier, sequence=True, library=obj.library)
            add(getattr(modifier, 'domain_settings', None), 'cache_directory',
                directory=True, library=obj.library)
            particle = getattr(modifier, 'particle_system', None)
            add(getattr(particle, 'point_cache', None), directory=True, library=obj.library)
    trees = list(bpy.data.node_groups)
    for item in (*bpy.data.materials, *bpy.data.worlds):
        if item.node_tree:
            trees.append(item.node_tree)
    for tree in trees:
        for node in tree.nodes:
            add(node, library=tree.library)
    for scene in bpy.data.scenes:
        editor = scene.sequence_editor
        if not editor:
            continue
        for strip in editor.strips_all:
            if strip.type == 'IMAGE':
                for element in strip.elements:
                    path = os.path.join(strip.directory, element.filename)
                    references.add((bpy.path.abspath(path, library=scene.library), False, False))
            elif strip.type == 'MOVIE':
                add(strip, library=scene.library)
    return root, blend, references


def sequence_files(path):
    # Match only the sequence token, never interpret literal filename text as a glob.
    token = re.search(r'#+|<UDIM>|<UVTILE>|[0-9]+(?=\.[^.]+$)', path.name)
    if token:
        pattern = {'<UDIM>': r'[0-9]{4}', '<UVTILE>': r'u[0-9]+_v[0-9]+'}.get(
            token.group(), '[0-9]' * len(token.group()))
        match = re.compile(re.escape(path.name[:token.start()]) + pattern
                           + re.escape(path.name[token.end():]))
        matches = [p for p in path.parent.iterdir() if match.fullmatch(p.name) and p.is_file()]
        if matches:
            return matches
    return [path]


def project_files(root, blend, references):
    root = Path(root).resolve(strict=True)
    if root == root.parent:
        raise ValueError('Choose a project folder, not a filesystem root')
    files = {}

    def checked(path):
        path = Path(path).resolve(strict=True)
        if not path.is_relative_to(root):
            raise ValueError(f'Outside project folder: {path}')
        return path

    def include(path):
        path = checked(path)
        if not path.is_file():
            raise ValueError(f'Not a regular file: {path}')
        name = safe_path(path.relative_to(root).as_posix())
        files[name] = path
        return name

    name = include(blend)
    for raw, sequence, directory in references:
        path = Path(raw)
        if directory and path.is_dir():
            folder = checked(path)
            if folder == root or checked(blend).is_relative_to(folder):
                raise ValueError(f'Choose a dedicated cache folder: {folder}')
            for child in folder.rglob('*'):
                if child.is_file() and not any(p.startswith('.') for p in child.relative_to(folder).parts):
                    include(child)
        elif sequence:
            checked(path.parent)
            for child in sequence_files(path):
                include(child)
        else:
            include(path)
    return files, name
