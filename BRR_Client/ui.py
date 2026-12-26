# SPDX-License-Identifier: GPL-3.0-or-later

from queue import Empty, SimpleQueue
from threading import Thread
from time import monotonic

import bpy
from bpy.props import StringProperty

from . import bake
from .client import ACTIVE, Client, REMOTE_ENGINES
from .file_sync import project_files, snapshot


class State:
    def __init__(self):
        self.events = SimpleQueue()
        self.jobs = {}
        self.bakes = {}
        self.pending_bake = None
        self.selected = ''
        self.page = 0
        self.busy = False
        self.message = ''
        self.error = ''
        self.poll_at = None
        self.downloaded = ''

    @property
    def job(self):
        return self.jobs.get(self.selected)


state = State()
PAGE_SIZE = 5


def preferences(context):
    return context.preferences.addons[__package__].preferences


def reset_connection(self, context):
    global state
    # Detach any results still in flight for the previous server or credentials.
    state = State()


@bpy.app.handlers.persistent
def clear_bakes(_):
    state.bakes.clear()
    state.pending_bake = None


class BRR_Preferences(bpy.types.AddonPreferences):
    bl_idname = __package__

    url: StringProperty(name='Server URL', description='Base URL including any proxy prefix, without /api/v1',
                        update=reset_connection)
    token: StringProperty(name='Bearer Token', subtype='PASSWORD', update=reset_connection)
    downloads: StringProperty(name='Downloads', subtype='DIR_PATH')

    def draw(self, context):
        self.layout.prop(self, 'url')
        self.layout.prop(self, 'token')
        self.layout.label(text='Token stored in Blender preferences. Use HTTPS.')
        self.layout.prop(self, 'downloads')


def worker(events, client, action, identifier, payload):
    """No bpy calls or references to RNA objects on this thread."""
    def notify(message):
        events.put(('message', message))

    try:
        if action == 'CONNECT':
            events.put(('jobs', client.connect()))
        elif action in {'STILL', 'ANIMATION', 'BAKE'}:
            project, frame, options = payload
            files, blend = project_files(*project)
            events.put(('job', client.submit(files, blend, action == 'ANIMATION', frame, notify, **options)))
        elif action == 'APPLY_BAKE':
            events.put(('pixels', (identifier, bake.download(client, identifier, payload, notify))))
        elif action == 'DOWNLOAD':
            events.put(('download', client.download(identifier, payload, notify)))
        else:
            events.put(('job', client.status(identifier, cancel=action == 'CANCEL')))
    except Exception as exc:
        events.put(('error', str(exc) or type(exc).__name__))


def start(context, action):
    if state.busy:
        return
    state.poll_at = None
    state.error = ''
    try:
        if not bpy.app.online_access:
            raise ValueError('Enable Allow Online Access in Blender preferences')
        prefs = preferences(context)
        client = Client(prefs.url, prefs.token)
        payload = None
        if action in {'STILL', 'ANIMATION', 'BAKE'}:
            scene = context.scene
            project = snapshot(bpy, context.window_manager.brr_project)
            engine = REMOTE_ENGINES.get(scene.render.engine, '')
            options = dict(engine=engine, scene=scene.name if engine else '')
            if action == 'BAKE':
                request, state.pending_bake = bake.prepare(context)
                options = dict(engine='CYCLES', scene=scene.name, bake=request)
            payload = project, scene.frame_current, options
        elif action == 'APPLY_BAKE':
            if state.selected not in state.bakes or state.job['status'] != 'completed':
                raise ValueError('Choose a completed bake submitted from this open project')
            payload = state.bakes[state.selected]
        elif action == 'DOWNLOAD':
            if not prefs.downloads:
                raise ValueError('Choose a download folder first')
            if prefs.downloads.startswith('//') and not bpy.data.is_saved:
                raise ValueError('Choose an absolute download folder')
            payload = bpy.path.abspath(prefs.downloads)
        thread = Thread(target=worker, args=(state.events, client, action, state.selected, payload),
                        name='BRR HTTP', daemon=True)
        thread.start()
        state.busy = True
        state.message = 'Scanning project' if action in {'STILL', 'ANIMATION', 'BAKE'} else 'Contacting server'
    except Exception as exc:
        state.pending_bake = None
        state.error = str(exc)


def select(identifier):
    if state.selected != identifier:
        state.downloaded = ''
    state.selected = identifier
    state.error = ''
    state.poll_at = monotonic() + 3 if state.job and state.job['status'] in ACTIVE else None


def tick():
    redraw = False
    while True:
        try:
            kind, value = state.events.get_nowait()
        except Empty:
            break
        redraw = True
        if kind == 'message':
            state.message = value
            continue
        state.busy = False
        state.message = ''
        if kind == 'error':
            state.pending_bake = None
            state.error = value
        elif kind == 'pixels':
            identifier, buffers = value
            try:
                if identifier not in state.bakes:
                    raise ValueError('Project changed during bake download')
                bake.apply(state.bakes[identifier], buffers)
                del state.bakes[identifier]
                state.message = 'Bake applied · Save or pack the images'
            except Exception as exc:
                state.error = str(exc)
        elif kind == 'jobs':
            state.jobs = {job['id']: job for job in value}
            state.page = 0
            select(state.selected if state.selected in state.jobs else next(iter(state.jobs), ''))
            if not state.jobs:
                state.message = 'Connected · No jobs'
        elif kind == 'job':
            identifier = value['id']
            if state.pending_bake is not None:
                state.bakes[identifier] = state.pending_bake
                state.pending_bake = None
            if identifier not in state.jobs:
                state.jobs = {identifier: value, **state.jobs}
                state.page = 0
            else:
                state.jobs[identifier] = value
            select(identifier)
        elif kind == 'download':
            state.downloaded = value
            select(state.selected)
    if state.poll_at is not None and monotonic() >= state.poll_at:
        start(bpy.context, 'STATUS')
        redraw = True
    if redraw:
        for window in bpy.context.window_manager.windows:
            for area in window.screen.areas:
                if area.type == 'VIEW_3D':
                    area.tag_redraw()
    return 0.25


class BRR_OT_action(bpy.types.Operator):
    bl_idname = 'brr.action'
    bl_label = 'Remote Render'
    bl_options = {'INTERNAL'}

    action: StringProperty()
    identifier: StringProperty()

    def execute(self, context):
        if state.busy:
            return {'CANCELLED'}
        if self.action == 'SELECT':
            select(self.identifier)
            start(context, 'STATUS')
        elif self.action == 'NEXT':
            state.page += 1
        elif self.action == 'PREV':
            state.page = max(0, state.page - 1)
        else:
            start(context, self.action)
        return {'FINISHED'}


def button(layout, action, text, identifier=''):
    op = layout.operator('brr.action', text=text, depress=bool(identifier and state.selected == identifier))
    op.action = action
    op.identifier = identifier


class VIEW3D_PT_render_remote(bpy.types.Panel):
    bl_label = 'Remote Render'
    bl_space_type = 'VIEW_3D'
    bl_region_type = 'UI'
    bl_category = 'Launch'
    bl_options = {'DEFAULT_CLOSED'}

    def draw(self, context):
        prefs = preferences(context)
        layout = self.layout
        col = layout.column(align=True)
        col.enabled = not state.busy
        col.prop(prefs, 'url')
        col.prop(prefs, 'token')
        button(col, 'CONNECT', 'Connect / Refresh Jobs')
        col.separator()
        col.prop(context.window_manager, 'brr_project')
        if not bpy.data.is_saved or bpy.data.is_dirty:
            col.label(text='Save the blend before submitting', icon='INFO')
        row = col.row(align=True)
        row.enabled = bpy.data.is_saved and not bpy.data.is_dirty
        button(row, 'STILL', f'Still · {context.scene.frame_current}')
        button(row, 'ANIMATION', 'Animation')
        if context.scene.render.engine in {'CYCLES', 'BRR_CYCLES'}:
            row = col.row()
            row.enabled = bpy.data.is_saved and not bpy.data.is_dirty
            button(row, 'BAKE', f'Bake Textures · {context.scene.cycles.bake_type}')
        if state.jobs:
            col.separator()
            offset = PAGE_SIZE * state.page
            for key in list(state.jobs)[offset:offset + PAGE_SIZE]:
                job = state.jobs[key]
                button(col, 'SELECT', f"{job['status']} · {job['blend_file']} · {key}", key)
            if len(state.jobs) > PAGE_SIZE:
                row = col.row(align=True)
                if offset:
                    button(row, 'PREV', 'Newer')
                if offset + PAGE_SIZE < len(state.jobs):
                    button(row, 'NEXT', 'Older')
        job = state.job
        if job:
            box = col.box()
            box.label(text=f"Job: {job['id']}")
            box.label(text=job['blend_file'])
            mode = 'Animation' if job['animation'] else f"Frame {job['frame']}"
            if job.get('bake') or job['id'] in state.bakes:
                mode = f'Bake · {mode}'
            box.progress(factor=job['progress'], text=f"{mode} · {job['status']} · {job['progress']:.0%}")
            if job.get('error'):
                box.label(text=job['error'], icon='ERROR')
            row = box.row(align=True)
            button(row, 'STATUS', 'Refresh Status')
            if job['status'] in ACTIVE:
                button(row, 'CANCEL', 'Cancel Job')
            if job['status'] == 'completed' and job['id'] in state.bakes:
                button(box, 'APPLY_BAKE', 'Apply Bake to Images')
            box.prop(prefs, 'downloads')
            button(box, 'DOWNLOAD', 'Download Outputs')
        if state.message:
            layout.label(text=state.message)
        if state.error:
            layout.label(text=state.error, icon='ERROR')
        if state.downloaded:
            layout.operator('wm.path_open', text='Open Download Folder', icon='FILE_FOLDER').filepath = state.downloaded


CLASSES = (BRR_Preferences, BRR_OT_action, VIEW3D_PT_render_remote)


def register():
    for cls in CLASSES:
        bpy.utils.register_class(cls)
    bpy.types.WindowManager.brr_project = StringProperty(
        name='Project Root', subtype='DIR_PATH', options={'SKIP_SAVE'},
        description='Upload referenced files under this folder only. Blank uses the blend folder')
    bpy.app.handlers.load_pre.append(clear_bakes)
    bpy.app.timers.register(tick, persistent=True)


def unregister():
    bpy.app.handlers.load_pre.remove(clear_bakes)
    if bpy.app.timers.is_registered(tick):
        bpy.app.timers.unregister(tick)
    reset_connection(None, None)
    del bpy.types.WindowManager.brr_project
    for cls in reversed(CLASSES):
        bpy.utils.unregister_class(cls)
