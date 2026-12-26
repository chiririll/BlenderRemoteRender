# Blender Render Remote

`BRR_Client` is a Blender 5.2+ extension. `BRR_Server` is a standalone server for Linux and Windows that starts Blender on demand and reuses its background process for nearby jobs. The previous Target mode, UDP discovery and custom TCP protocol are gone. Upgrade both ends together; the old extension cannot connect to this API.

## Download builds

From **GitHub → Releases**, download `BRR_Client.zip` and the server archive for your machine: `brr-server-linux-x64.tar.gz`, `brr-server-linux-arm64.tar.gz`, or `brr-server-windows-x64.zip`. Extract the server archive but leave the add-on zipped. Push a tag like `v1.2.3` (or `1.2.3`) to build a release. The workflow writes `1.2.3` into the packaged `blender_manifest.toml` and embeds the same version in each server binary. Check the server with `brr-server --version`; an unversioned local build reports `dev`.

## Run the server

Install Blender (preferably the same version as the client). If building from source, install Go 1.25+ and a C compiler for SQLite, then run `go build -o brr-server .` from `BRR_Server/`.

Generate a random token:

```sh
openssl rand -hex 32
```

Keep the generated token private. In Bash, paste it at the prompt, then start the service in the foreground:

```bash
read -rs -p 'BRR token: ' BRR_TOKEN
export BRR_TOKEN
cp brr.example.toml brr.toml
./brr-server --config brr.toml
```

On Windows, set `BRR_TOKEN` in your PowerShell session, copy `brr.example.toml` to `brr.toml`, and run `.\brr-server.exe --config brr.toml`. Set `[blender].executable` to the full path to `blender.exe` if Blender is not on `PATH`.

Settings are read in this order: built-in defaults, the file passed with `--config` (`-c`), then explicitly set CLI flags. Without `--config`, no file is read. Run `brr-server --help` for flags such as `--blender` (`-b`), `--listen` (`-l`) and `--data` (`-d`). Keep `BRR_TOKEN` in the environment, not in TOML.

### Configure Blender on the host

Edit the `[blender]` section of [`brr.example.toml`](BRR_Server/brr.example.toml) after copying it:

```toml
[blender]
executable = "/usr/bin/blender"
device = "OPTIX"
args = ["--threads", "8"]
post_args = ["--cycles-print-stats"]
```

- For Cycles, set `device` to `CPU`, `CUDA` or `OPTIX` (NVIDIA), `HIP` (AMD), `ONEAPI` (Intel), or `METAL` (on a compatible macOS host). Append `+CPU` to a GPU backend for hybrid rendering. Use `project` (the default) for no BRR device override. The CLI equivalent is `--cycles-device OPTIX` (`-g OPTIX`). This does **not** turn an Eevee or Workbench project into Cycles. Install compatible drivers and ensure the account running Blender can access the GPU; submit a small Cycles job and check its `render.log` for device or driver errors.
- `args` goes before the worker opens the `.blend`; use it for process-wide flags like `--threads`. Scene-specific startup flags can be overwritten when the worker loads the project. The worker controls the output path, frame selection and render action.
- `post_args` goes after Blender’s `--` and is only for options consumed by Blender add-ons such as Cycles. To pass `--cycles-device` yourself, leave `device = "project"`. Do not include the `--` separator in either array. Relative Blender argument paths are interpreted from each job’s working directory; use absolute host paths when needed.
- For a one-off override, repeat `--blender-arg` or `--blender-post-arg` once per argument; each replaces its corresponding array. For example: `--blender-arg=--threads --blender-arg=8 --blender-post-arg=--cycles-print-stats`. The older shell-quoted `--flags` and `--postflags` forms also work with two dashes.

### Optional: start at boot

The example [`brr.service`](BRR_Server/brr.service) uses a dedicated `brr` account and `/etc/brr.toml`. From `BRR_Server/` on a systemd host (or from the extracted release archive):

```sh
sudo useradd --system --user-group --home-dir /var/lib/brr --shell /usr/sbin/nologin brr
sudo install -m 755 brr-server /usr/local/bin/brr-server
sudo install -m 644 brr.service /etc/systemd/system/brr.service
sudo install -m 644 brr.example.toml /etc/brr.toml
sudo install -m 600 /dev/null /etc/brr.env
sudoedit /etc/brr.toml /etc/brr.env
```

In `/etc/brr.toml`, set `data_dir = "/var/lib/brr"` (or keep your existing data path when upgrading) and set `executable` to your Blender path, e.g. `/usr/bin/blender`. In `/etc/brr.env`, set one line `BRR_TOKEN=` followed by the generated token. Grant the service account any required GPU device permissions. Stop any foreground instance, then run:

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now brr
sudo journalctl -u brr -f
```

Blender starts with factory preferences and auto-execution disabled; do not assume desktop add-ons, GPU preferences, or Python drivers are available.

### HTTPS reverse proxy

For `https://render.example.com/brr` use this Caddy configuration, replacing the domain with yours:

```caddyfile
render.example.com {
    handle_path /brr/* {
        reverse_proxy 127.0.0.1:8080
    }
}
```

`handle_path` strips `/brr` before forwarding. For a dedicated domain without a prefix, put `reverse_proxy 127.0.0.1:8080` directly inside the site block. Keep the Authorization header, allow PUT and large request bodies, and avoid buffering large uploads. The client verifies HTTPS certificates and does not follow redirects. Never send the token over an untrusted plaintext network.

**Trusted users only.** One shared bearer token grants access to all jobs, files and cancellation. Blender stores the client token in preferences, not a secure vault. Disabling auto-execution is not a sandbox: render only trusted projects, run as an unprivileged account, and restrict network access. Do not expose this as a public upload service.

## Submit a render

1. Install `BRR_Client.zip` via Blender **Preferences → Add-ons → Install from Disk**. To rebuild it from `BRR_Client/`, run `zip ../BRR_Client.zip *.py LICENSE blender_manifest.toml`.
2. Enable **Allow Online Access**. In the 3D Viewport press **N → Launch → Remote Render**.
3. Enter the base URL (e.g. `https://render.example.com/brr`, **without** `/api/v1`) and the token without the word `Bearer`. Click **Connect / Refresh Jobs**.
4. Keep dependencies under a common project folder. Pack assets or use **File → External Data → Make All Paths Relative** before saving. Uploading a dependency does not rewrite absolute paths in the blend. Set **Project Root** to the common folder if the blend is in a subdirectory; otherwise leave it blank. Only detected dependencies are uploaded, not the whole folder. Check specialized caches and third-party assets separately.
5. Save the file. Try **Still** with a simple scene first. **Animation** uses the saved scene's frame range. The client hashes project files and only uploads missing content.
6. Once submitted you can close Blender. Reconnect, select the job, choose **Downloads**, and click **Download Outputs** after completion. Each download creates a new subfolder. Output names are normalized by the worker; progress is frame-based, not per sample.

### Render from Blender’s Render menu

Choose **Cycles (Remote)** or **EEVEE (Remote)** in Blender’s Render Engine dropdown after configuring the BRR connection. Set native engine options (and any panels not shown for remote engines) before switching, then save the file. The server renders the saved scene using the corresponding native engine; it does not need the BRR extension installed in Blender.

- **F12 / Render Image** submits the current frame, waits for completion, and loads a Combined EXR into Blender’s Render Result. Esc requests cancellation once a job has been submitted; it cannot interrupt an individual HTTP request already in progress. Render passes, render borders, and multiview results are not supported by this path. Use the panel to render and download those outputs instead.
- **Ctrl+F12 / Render → Render Animation Remotely** submits one detached job using the saved frame range and output settings. Follow it and download the files from the BRR panel. The normal animation shortcut is unchanged when a native engine is selected.

### Progressive Cycles previews

With **Cycles (Remote)**, F12 updates Render Result during a single render. The server keeps only the latest preview (scene-linear half-float RGBA EXR, lossy DWAA level 100, at most 960 pixels on the longest side). Blender displays it at render size until the full-resolution 32-bit EXR with lossless ZIP compression replaces it. Only the intermediate images use lossy compression; detached jobs still follow the scene’s output settings. Previews show the first layer’s Combined pass before compositing, so the final appearance may differ. Timing depends on Cycles and the network; short jobs may finish before a preview arrives. EEVEE, animations and detached panel renders do not stream previews.

This uses private Cycles hooks tested on Blender 5.3.1 CPU. Test your worker version and GPU on a representative scene before relying on it. Upgrade the server and client together.

### Bake textures remotely

1. Configure **Cycles → Bake** in Blender, including the bake type and any Selected to Active settings. Use internal image textures. Each receiving mesh needs UVs and an active Image Texture node with a local RGBA image in every material.
2. In Object Mode select visible local meshes, making the destination active for Selected to Active. Save or pack any image edits, then save the blend. Click **Bake Textures** in **N → Launch → Remote Render** with Cycles or Cycles (Remote) selected.
3. Keep the project open. When the job completes, select **Apply Bake to Images**. BRR checks all targets against the submitted images before applying the pixels. It does not write source files. **Save or pack the baked images** to keep the changes.

Applying requires the same open project session and connection. **Download Outputs** alone retrieves a raw `brr_bake.bin` bundle, not standalone texture files. Allow roughly 16 bytes per pixel for the transfer plus temporary memory for validation. UDIM, multiview, linked targets, multires and external baking are unsupported.

## Storage and recovery

SQLite stores job history and the FIFO queue. Immutable SHA-256 blobs in `blobs/` supply private input copies for each render. Job directories contain `render.log` and `output/`. After a successful job, Blender stays alive for up to 60 seconds to avoid another startup. Every job still opens its own staged `.blend` file. Set `--blender-idle-timeout 0` (or `blender_idle_timeout = "0s"` in the TOML `[server]` section) to launch a fresh process per job, or use a duration like `2m` to change the timeout. A warm process may retain RAM and VRAM until it exits. Cancellation or failure discards the worker; partial files are not offered for download. Queued jobs survive restarts. Interrupted renders are marked `interrupted` and must be resubmitted.

There is **no automatic eviction or total disk quota**. Monitor free space for cached inputs, working copies, logs and outputs. Do not delete blobs needed by queued jobs. To reset everything, stop the daemon and move the entire data directory to a backup before restarting.

## Development

From `BRR_Server/` run `go test -race ./...`, `go vet ./...` and `python3 integration_test.py` (Python 3.11+). Tests use stand-in Blender processes, not a real GPU or Blender installation.

For a real CPU smoke test, run `blender -b --factory-startup --online-mode --python-exit-code 1 -P scripts/test_remote.py` from the repository root. It builds a temporary server on loopback, renders the factory scene and applies a remote normal map.

The authenticated HTTP API starts at `/api/v1`: `GET /info`, `POST /missing`, `PUT /blobs/{sha256}`, `POST /jobs`, `GET /jobs`, `GET /jobs/{id}`, `POST /jobs/{id}/cancel`, `GET /jobs/{id}/preview` (ETag, 204 if unavailable), `GET /jobs/{id}/outputs` and `GET /jobs/{id}/outputs/{path}`. See `BRR_Client/client.py` for request formats. The entry point is `BRR_Server/main.go`; configuration, HTTP/job handling, Blender execution, and OS-specific helpers live in `BRR_Server/internal/{config,server,blender,platform}`. Rebuild the server after changing the embedded [`worker.py`](BRR_Server/internal/blender/worker.py).

Based on John Einselen's Launch Render Remote, originally part of [Launch Render Kit](https://github.com/jeinselen/Blender-RenderKit). GPL-3.0-or-later; see `BRR_Client/LICENSE`.
