#!/usr/bin/env bash
set -e

python3 -m py_compile *.py
python3 - <<'PY'
import os
from pathlib import Path
import re
import tomllib

path = Path('blender_manifest.toml')
version = os.environ['VERSION']
manifest, count = re.subn(r'^version[ \t]*=.*$', f'version = "{version}"',
                          path.read_text(encoding='utf-8'), flags=re.MULTILINE)
if count != 1 or tomllib.loads(manifest)['version'] != version:
    raise SystemExit('Could not set the add-on manifest version')
path.write_text(manifest, encoding='utf-8')
PY
zip ../BRR_Client.zip *.py LICENSE blender_manifest.toml
