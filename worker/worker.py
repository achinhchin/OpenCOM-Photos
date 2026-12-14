"""OpenCOM-Photos face worker.

HTTP over a Unix socket (see docs/WORKER_PROTOCOL.md):
  GET  /health             -> {"ok": true, "model": "buffalo_l"}
  POST /embed[?max_side=N] -> {"width", "height", "faces": [{"box", "score", "emb"}]}

Single-threaded: one request at a time. Never logs image bytes or embeddings.
Models are verified against MODELS.sha256 before loading and never downloaded.
"""

import base64
import hashlib
import io
import json
import os
import signal
import socketserver
import stat
import sys
import time
from http.server import BaseHTTPRequestHandler
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

PROJECT = Path(__file__).resolve().parent.parent
HERE = Path(__file__).resolve().parent
SOCK_PATH = os.environ.get("OCP_FACE_SOCK", str(PROJECT / "data" / "face.sock"))
MODELS_ROOT = os.environ.get("OCP_MODELS", str(PROJECT / "data" / "models"))
# Detector input size. SCRFD resizes every image to this square; 1024 finds
# small faces in crowd shots that 640 misses, at more CPU per photo.
DET_SIZE = int(os.environ.get("OCP_DET_SIZE", "1024"))
if DET_SIZE % 32 or not 320 <= DET_SIZE <= 1920:
    raise SystemExit("OCP_DET_SIZE must be a multiple of 32 between 320 and 1920")
MODEL_NAME = "buffalo_l"
MANIFEST = HERE / "MODELS.sha256"

MAX_BODY = 60 * 1024 * 1024
MAX_PIXELS = 60_000_000
DEFAULT_MAX_SIDE = 1920
MIN_MAX_SIDE, MAX_MAX_SIDE = 64, 8192
MIN_SCORE = 0.5
MIN_FACE_PX = 24
REQUEST_TIMEOUT = 30  # seconds per socket read/write

app = None  # FaceAnalysis, set in main()


def log(msg):
    print(msg, file=sys.stderr, flush=True)


class ClientError(Exception):
    def __init__(self, status, reason):
        super().__init__(reason)
        self.status = status
        self.reason = reason


# ---------------------------------------------------------------- models

def verify_models(model_dir):
    """Check every .onnx file against MODELS.sha256. Exit on any mismatch."""
    expected = {}
    for line in MANIFEST.read_text().splitlines():
        line = line.strip()
        if not line:
            continue
        digest, name = line.split(None, 1)
        expected[name.lstrip("*")] = digest.lower()
    if not model_dir.is_dir():
        sys.exit(f"model dir missing: {model_dir}")
    present = {p.name for p in model_dir.glob("*.onnx")}
    if present != set(expected):
        sys.exit(f"model files differ from manifest: missing={sorted(set(expected) - present)} "
                 f"unexpected={sorted(present - set(expected))}")
    for name, digest in sorted(expected.items()):
        h = hashlib.sha256()
        with open(model_dir / name, "rb") as f:
            for chunk in iter(lambda: f.read(1 << 20), b""):
                h.update(chunk)
        if h.hexdigest() != digest:
            sys.exit(f"checksum mismatch: {name}")


def load_models(model_dir):
    import warnings
    warnings.filterwarnings("ignore", category=FutureWarning)  # skimage deprecation noise
    from insightface.app import FaceAnalysis
    from PIL import Image

    # Pillow warns above this and raises DecompressionBombError above 2x;
    # embed() also rejects anything above MAX_PIXELS itself.
    Image.MAX_IMAGE_PIXELS = MAX_PIXELS
    warnings.simplefilter("error", Image.DecompressionBombWarning)

    # An absolute directory as `name` makes FaceAnalysis load from it directly;
    # it never reaches the download code path.
    fa = FaceAnalysis(name=str(model_dir), providers=["CPUExecutionProvider"],
                      allowed_modules=["detection", "recognition"])
    fa.prepare(ctx_id=-1, det_thresh=MIN_SCORE, det_size=(DET_SIZE, DET_SIZE))
    if "recognition" not in fa.models:
        sys.exit("recognition model not loaded")
    return fa


# ---------------------------------------------------------------- detection

# Second pass size. SCRFD at DET_SIZE (1024) finds small faces in crowd shots
# but misses faces larger than its biggest anchors (close-ups, selfies), which
# a 640 pass finds. Both passes run and are merged.
SMALL_DET = 640


def _iou(a, b):
    ix = max(0.0, min(a[2], b[2]) - max(a[0], b[0]))
    iy = max(0.0, min(a[3], b[3]) - max(a[1], b[1]))
    inter = ix * iy
    union = (a[2] - a[0]) * (a[3] - a[1]) + (b[2] - b[0]) * (b[3] - b[1]) - inter
    return inter / union if union > 0 else 0.0


def detect_faces(bgr):
    """Detect at DET_SIZE and SMALL_DET, merge, then embed each face once."""
    from insightface.app.common import Face

    det = app.det_model
    found = []  # (bbox[0:5], kps)
    sizes = [DET_SIZE] + ([SMALL_DET] if DET_SIZE > SMALL_DET else [])
    for size in sizes:
        bboxes, kpss = det.detect(bgr, input_size=(size, size), max_num=0, metric="default")
        for i in range(bboxes.shape[0]):
            b = bboxes[i]
            if any(_iou(b, o[0]) > 0.4 for o in found):
                continue
            found.append((b, None if kpss is None else kpss[i]))
    out = []
    for b, kps in found:
        face = Face(bbox=b[0:4], kps=kps, det_score=b[4])
        for name, model in app.models.items():
            if name != "detection":
                model.get(bgr, face)
        out.append(face)
    return out


# ---------------------------------------------------------------- embedding

def embed(data, max_side):
    import numpy as np
    from PIL import Image, ImageOps

    try:
        img = Image.open(io.BytesIO(data), formats=["JPEG"])
    except (Image.DecompressionBombError, Image.DecompressionBombWarning):
        raise ClientError(413, "image too large")
    except Exception:
        raise ClientError(400, "not a decodable jpeg")
    # Camera multi-picture JPEGs report as MPO; the first frame is the photo.
    if img.format not in ("JPEG", "MPO"):
        raise ClientError(400, "not a jpeg")
    if img.width * img.height > MAX_PIXELS:
        raise ClientError(413, "image too large")
    try:
        img = ImageOps.exif_transpose(img)
        img = img.convert("RGB")
    except (Image.DecompressionBombError, Image.DecompressionBombWarning):
        raise ClientError(413, "image too large")
    except Exception:
        raise ClientError(400, "not a decodable jpeg")

    width, height = img.size  # oriented, before downscaling
    scale = min(1.0, max_side / max(width, height))
    if scale < 1.0:
        size = (max(1, round(width * scale)), max(1, round(height * scale)))
        img = img.resize(size, Image.Resampling.LANCZOS)
    dw, dh = img.size
    bgr = np.ascontiguousarray(np.asarray(img)[:, :, ::-1])
    del img

    faces = []
    for f in detect_faces(bgr):
        score = float(f.det_score)
        if score < MIN_SCORE:
            continue
        x1, y1, x2, y2 = (float(v) for v in f.bbox)
        x1, x2 = max(0.0, x1), min(float(dw), x2)
        y1, y2 = max(0.0, y1), min(float(dh), y2)
        w, h = x2 - x1, y2 - y1
        if min(w, h) < MIN_FACE_PX:
            continue
        emb = f.normed_embedding
        if emb is None:
            continue
        faces.append({
            "box": [round(x1 / dw, 5), round(y1 / dh, 5), round(w / dw, 5), round(h / dh, 5)],
            "score": round(score, 4),
            "emb": base64.b64encode(np.asarray(emb, dtype="<f4").tobytes()).decode("ascii"),
        })
    return {"width": width, "height": height, "faces": faces}


# ---------------------------------------------------------------- HTTP

class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.0"  # one request per connection
    timeout = REQUEST_TIMEOUT
    server_version = "ocp-face"
    sys_version = ""

    def log_message(self, *args):  # default logging uses client_address[0]
        pass

    def log_request(self, *args):
        pass

    def log_error(self, *args):
        pass

    def _send(self, status, obj):
        body = json.dumps(obj, separators=(",", ":")).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _done(self, t0, status, nfaces="-"):
        ms = (time.monotonic() - t0) * 1000
        path = urlsplit(self.path).path
        log(f"{self.command} {path} {status} faces={nfaces} {ms:.0f}ms")

    def do_GET(self):
        t0 = time.monotonic()
        if urlsplit(self.path).path == "/health":
            self._send(200, {"ok": True, "model": MODEL_NAME})
            self._done(t0, 200)
        else:
            self._send(404, {"error": "not found"})
            self._done(t0, 404)

    def do_POST(self):
        t0 = time.monotonic()
        status, nfaces = 500, "-"
        try:
            # Size checks first, then read the body, so later errors don't
            # close the socket while the client is still sending.
            if self.headers.get("Transfer-Encoding"):
                raise ClientError(411, "content-length required")
            cl = self.headers.get("Content-Length")
            if cl is None:
                raise ClientError(411, "content-length required")
            try:
                n = int(cl)
            except ValueError:
                raise ClientError(400, "bad content-length")
            if n < 0:
                raise ClientError(400, "bad content-length")
            if n > MAX_BODY:
                raise ClientError(413, "body too large")
            data = self.rfile.read(n)
            if len(data) != n:
                raise ClientError(400, "short body")
            url = urlsplit(self.path)
            if url.path != "/embed":
                raise ClientError(404, "not found")
            q = parse_qs(url.query)
            max_side = DEFAULT_MAX_SIDE
            if "max_side" in q:
                try:
                    max_side = int(q["max_side"][0])
                except ValueError:
                    raise ClientError(400, "bad max_side")
                if not MIN_MAX_SIDE <= max_side <= MAX_MAX_SIDE:
                    raise ClientError(400, "bad max_side")
            result = embed(data, max_side)
            del data
            status, nfaces = 200, len(result["faces"])
            self._send(200, result)
        except ClientError as e:
            status = e.status
            self._send(e.status, {"error": e.reason})
        except Exception as e:  # never echo request data
            status = 500
            log(f"internal error: {type(e).__name__}")
            self._send(500, {"error": "internal error"})
        finally:
            self._done(t0, status, nfaces)


class Server(socketserver.UnixStreamServer):
    def handle_error(self, request, client_address):
        log(f"connection error: {type(sys.exc_info()[1]).__name__}")


def _on_term(signum, frame):
    raise SystemExit(0)


def remove_stale_socket(path):
    try:
        st = os.lstat(path)
    except FileNotFoundError:
        return
    if not stat.S_ISSOCK(st.st_mode):
        sys.exit(f"refusing to remove non-socket at {path}")
    import socket
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    try:
        s.connect(path)
        sys.exit(f"another worker is listening on {path}")
    except (ConnectionRefusedError, FileNotFoundError):
        pass
    finally:
        s.close()
    os.unlink(path)


def main():
    global app
    signal.signal(signal.SIGTERM, _on_term)
    signal.signal(signal.SIGINT, _on_term)
    model_dir = Path(MODELS_ROOT).resolve() / "models" / MODEL_NAME

    t0 = time.monotonic()
    verify_models(model_dir)
    log(f"models verified in {time.monotonic() - t0:.1f}s")
    t0 = time.monotonic()
    app = load_models(model_dir)
    log(f"models loaded in {time.monotonic() - t0:.1f}s")

    remove_stale_socket(SOCK_PATH)
    old = os.umask(0o177)
    try:
        server = Server(SOCK_PATH, Handler)
    finally:
        os.umask(old)
    os.chmod(SOCK_PATH, 0o600)
    log(f"listening on {SOCK_PATH}")
    try:
        server.serve_forever()
    finally:
        server.server_close()
        try:
            os.unlink(SOCK_PATH)
        except FileNotFoundError:
            pass
        log("stopped")


if __name__ == "__main__":
    main()
