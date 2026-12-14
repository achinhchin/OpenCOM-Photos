#!/bin/sh
# Start the face worker from its venv. Env: OCP_FACE_SOCK, OCP_MODELS (optional).
set -eu
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/.venv/bin/activate"
exec python -I "$HERE/worker.py"
