# SPDX-License-Identifier: GPL-3.0-or-later


def register():
    from . import engine, ui
    ui.register()
    engine.register()


def unregister():
    from . import engine, ui
    engine.unregister()
    ui.unregister()
