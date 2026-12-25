# SPDX-License-Identifier: GPL-3.0-or-later


def register():
    from . import ui
    ui.register()


def unregister():
    from . import ui
    ui.unregister()
