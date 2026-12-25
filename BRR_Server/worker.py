import os
import sys

import bpy


def configure_gpu():
    prefs = bpy.context.preferences.addons["cycles"].preferences
    prefs.compute_device_type = "OPTIX"
    prefs.refresh_devices()

    gpu_found = False

    for device in prefs.devices:
        device.use = device.type == "OPTIX"
        gpu_found |= device.use

        print(
            f"Device: {device.name}, "
            f"type: {device.type}, "
            f"enabled: {device.use}",
            flush=True,
        )

    if not gpu_found:
        raise RuntimeError("No compatible GPU found")

    for scene in bpy.data.scenes:
        if scene.render.engine == "CYCLES":
            scene.cycles.device = "GPU"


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


def main():
    blend, output, animation, frame = sys.argv[sys.argv.index("--") + 1:][:4]
    result = bpy.ops.wm.open_mainfile(filepath=blend, load_ui=False, use_scripts=False)
    if "FINISHED" not in result:
        raise RuntimeError("Could not open blend file")

    scene = bpy.context.scene
    render = scene.render
    animation = animation == "true"
    if animation:
        total = len(range(scene.frame_start, scene.frame_end + 1, scene.frame_step))
        render.filepath = os.path.join(output, "render_")
    else:
        total = 1
        scene.frame_set(int(frame))
        if scene.frame_current != int(frame):
            raise ValueError("Frame outside Blender's supported range")
        if render.is_movie_format:
            render.image_settings.file_format = "PNG"
        render.filepath = os.path.join(output, f"render_{scene.frame_current:04d}")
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
    result = bpy.ops.render.render(animation=animation, write_still=not animation)
    if "FINISHED" not in result:
        raise RuntimeError("Render cancelled or failed")

    print("\nBRR_DONE", flush=True)


main()
