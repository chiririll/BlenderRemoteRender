# Blender Render Remote

`BRR_Client` is a Blender 5.2+ extension. `BRR_Server` is a standalone Linux or Windows server that starts one background Blender process per job and none while idle. The previous Target mode, UDP discovery and custom TCP protocol are gone. Upgrade both ends together; the old extension cannot connect to this API.

## Download builds

From **GitHub → Releases**, download `BRR_Client.zip` and the server archive for your machine: `brr-server-linux-x64.tar.gz`, `brr-server-linux-arm64.tar.gz`, or `brr-server-windows-x64.zip`. Extract the server archive but leave the add-on zipped. The workflow runs only when a Git tag is pushed. After all builds and tests pass, it publishes a GitHub Release for that tag with all four packages.

## Run the server

Install Blender (preferably the same version as the client). If building from source, install Go 1.25+ and a C compiler for SQLite, then run `go build -o brr-server .` from `BRR_Server/` (`-o brr-server.exe` on Windows).

Generate a random token:

```sh
openssl rand -hex 32
```

Keep the generated token private. In Bash, paste it at the prompt, then start the service in the foreground:

```bash
read -rs -p 'BRR token: ' BRR_TOKEN
export BRR_TOKEN
./brr-server -blender /usr/bin/blender
```

On Windows with PowerShell 7, use `$env:BRR_TOKEN = Read-Host 'BRR token' -MaskInput`, then run `.\brr-server.exe -blender 'C:\Program Files\Blender Foundation\Blender 5.2\blender.exe'`. Adjust the executable path if necessary. The default listener is **HTTP on 127.0.0.1:8080**; use a TLS reverse proxy or private tunnel for other machines. The server never requires a desktop Blender session. `-listen`, `-data` (default `./brr-data`), `-timeout` (48h per job) and `-max-gib` (50 GiB per upload and per input snapshot) are configurable. Only one daemon may own a local data directory.

### Optional: start at boot

The example `BRR_Server/brr.service` assumes `/usr/bin/blender` and a dedicated `brr` account. Adjust paths first. From `BRR_Server/` on a systemd host:

```sh
sudo useradd --system --user-group --home-dir /var/lib/brr --shell /usr/sbin/nologin brr
sudo install -m 755 brr-server /usr/local/bin/brr-server
sudo install -m 644 brr.service /etc/systemd/system/brr.service
sudo install -m 600 /dev/null /etc/brr.env
sudoedit /etc/brr.env
```

Set one line `BRR_TOKEN=` followed by the generated token. Grant the service account any required GPU device permissions. Stop any foreground instance, then run:

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now brr
sudo journalctl -u brr -f
```

The unit stores state in `/var/lib/brr`. Blender starts with factory preferences and auto-execution disabled; do not assume desktop add-ons, GPU settings, or Python drivers are available. Verify your render engine and device on the host.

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

## Storage and recovery

SQLite stores job history and the FIFO queue. Immutable SHA-256 blobs in `blobs/` supply private input copies for each render. Job directories contain `render.log` and `output/`. Cancellation stops the process; partial files are not offered for download. Queued jobs survive restarts. Interrupted renders are marked `interrupted` and must be resubmitted.

There is **no automatic eviction or total disk quota**. Monitor free space for cached inputs, working copies, logs and outputs. Do not delete blobs needed by queued jobs. To reset everything, stop the daemon and move the entire data directory to a backup before restarting.

## Development

From `BRR_Server/` run `go test -race ./...`, `go vet ./...` and `python3 integration_test.py` (Python 3.11+). Tests use stand-in Blender processes, not a real GPU or Blender installation.

The authenticated HTTP API starts at `/api/v1`: `GET /info`, `POST /missing`, `PUT /blobs/{sha256}`, `POST /jobs`, `GET /jobs`, `GET /jobs/{id}`, `POST /jobs/{id}/cancel`, `GET /jobs/{id}/outputs` and `GET /jobs/{id}/outputs/{path}`. See `BRR_Client/client.py` for request formats. The embedded `BRR_Server/worker.py` script requires rebuilding the Go binary after changes.

Based on John Einselen's Launch Render Remote, originally part of [Launch Render Kit](https://github.com/jeinselen/Blender-RenderKit). GPL-3.0-or-later; see `BRR_Client/LICENSE`.
