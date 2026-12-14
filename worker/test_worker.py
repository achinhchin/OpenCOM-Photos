"""End-to-end test of the face worker over a temp Unix socket.

Run: worker/.venv/bin/python worker/test_worker.py
"""

import base64
import http.client
import io
import json
import os
import shutil
import signal
import socket
import stat
import subprocess
import sys
import tempfile
import time
from pathlib import Path

import numpy as np
from PIL import Image

HERE = Path(__file__).resolve().parent
WORKER = HERE / "worker.py"
STARTUP_TIMEOUT = 180


class UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, path, timeout=120):
        super().__init__("localhost", timeout=timeout)
        self.unix_path = path

    def connect(self):
        s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        s.settimeout(self.timeout)
        s.connect(self.unix_path)
        self.sock = s


def request(sock, method, path, body=None, headers=None):
    c = UnixHTTPConnection(sock)
    c.request(method, path, body=body, headers=headers or {})
    r = c.getresponse()
    data = r.read()
    c.close()
    return r.status, json.loads(data)


def raw_request(sock, raw):
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    s.settimeout(30)
    s.connect(sock)
    s.sendall(raw)
    buf = b""
    while chunk := s.recv(65536):
        buf += chunk
    s.close()
    return int(buf.split(b" ", 2)[1])


def jpeg_bytes(img, **kw):
    b = io.BytesIO()
    img.save(b, format="JPEG", quality=95, **kw)
    return b.getvalue()


def decode_emb(s):
    raw = base64.b64decode(s, validate=True)
    assert len(raw) == 512 * 4, len(raw)
    return np.frombuffer(raw, dtype="<f4")


def match(faces_a, faces_b, tol=0.02):
    """Each face in a has a face in b with every box coordinate within tol."""
    for fa in faces_a:
        best = min(max(abs(x - y) for x, y in zip(fa["box"], fb["box"])) for fb in faces_b)
        assert best < tol, (fa["box"], best)


checks = []


def check(name, cond, detail=""):
    checks.append((name, bool(cond)))
    print(("PASS " if cond else "FAIL ") + name + (f"  {detail}" if detail else ""), flush=True)


def main():
    import insightface
    sample = Path(insightface.__file__).parent / "data" / "images" / "t1.jpg"
    tmp = Path(tempfile.mkdtemp(prefix="ocpw"))
    sock = str(tmp / "f.sock")
    env = dict(os.environ, OCP_FACE_SOCK=sock)

    # Startup refuses an empty model dir, without creating the socket.
    bad = dict(env, OCP_MODELS=str(tmp / "nomodels"))
    (tmp / "nomodels" / "models" / "buffalo_l").mkdir(parents=True)
    r = subprocess.run([sys.executable, "-I", str(WORKER)], env=bad, capture_output=True, timeout=60)
    check("refuses missing/unlisted models", r.returncode != 0 and not os.path.exists(sock),
          r.stderr.decode().strip().splitlines()[-1] if r.stderr else "")

    # Tampered model dirs (symlinks to the real files): an extra .onnx, and a swapped file.
    real = Path(os.environ.get("OCP_MODELS", HERE.parent / "data" / "models")) / "models" / "buffalo_l"
    for case in ("extra", "swapped"):
        d = tmp / case / "models" / "buffalo_l"
        d.mkdir(parents=True)
        for f in real.glob("*.onnx"):
            (d / f.name).symlink_to(f)
        if case == "extra":
            (d / "evil.onnx").write_bytes(b"x")
        else:
            (d / "det_10g.onnx").unlink()
            (d / "det_10g.onnx").symlink_to(real / "genderage.onnx")
        r = subprocess.run([sys.executable, "-I", str(WORKER)], env=dict(env, OCP_MODELS=str(tmp / case)),
                           capture_output=True, timeout=120)
        check(f"refuses {case} model file", r.returncode != 0 and not os.path.exists(sock),
              r.stderr.decode().strip().splitlines()[-1] if r.stderr else "")

    t0 = time.monotonic()
    proc = subprocess.Popen([sys.executable, "-I", str(WORKER)], env=env,
                            stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    try:
        while not os.path.exists(sock):
            if proc.poll() is not None or time.monotonic() - t0 > STARTUP_TIMEOUT:
                raise SystemExit("worker failed to start:\n" + proc.stdout.read().decode())
            time.sleep(0.5)
        check("startup", True, f"{time.monotonic() - t0:.1f}s to socket")
        check("socket mode 0600", stat.S_IMODE(os.stat(sock).st_mode) == 0o600)

        st, body = request(sock, "GET", "/health")
        check("/health", st == 200 and body == {"ok": True, "model": "buffalo_l"}, str(body))

        orig = Image.open(sample).convert("RGB")
        data = jpeg_bytes(orig)
        t = time.monotonic()
        st, res = request(sock, "POST", "/embed", data, {"Content-Type": "image/jpeg"})
        ms = (time.monotonic() - t) * 1000
        n = len(res.get("faces", []))
        check("/embed t1.jpg >= 5 faces", st == 200 and n >= 5, f"{n} faces, {ms:.0f}ms")
        check("width/height", (res["width"], res["height"]) == orig.size, f"{res['width']}x{res['height']}")
        embs = [decode_emb(f["emb"]) for f in res["faces"]]
        norms = [float(np.linalg.norm(e)) for e in embs]
        check("emb 512 float32, norm ~1", all(abs(x - 1) < 1e-3 for x in norms),
              f"norms {min(norms):.4f}..{max(norms):.4f}")
        check("scores >= 0.5, boxes in 0..1",
              all(f["score"] >= 0.5 and all(0 <= v <= 1 for v in f["box"]) for f in res["faces"]))

        # Same image stored rotated, tagged Orientation=6: the worker must see it upright.
        exif = Image.Exif()
        exif[0x0112] = 6
        rot = orig.transpose(Image.Transpose.ROTATE_90)
        t = time.monotonic()
        st, rres = request(sock, "POST", "/embed", jpeg_bytes(rot, exif=exif.tobytes()))
        ms = (time.monotonic() - t) * 1000
        check("EXIF 6: same size and face count",
              st == 200 and (rres["width"], rres["height"]) == orig.size and len(rres["faces"]) == n,
              f"{len(rres['faces'])} faces, {ms:.0f}ms")
        ok = True
        try:
            match(res["faces"], rres["faces"])
            match(rres["faces"], res["faces"])
        except AssertionError as e:
            ok = False
            print("   ", e)
        check("EXIF 6: boxes match upright original (tol 0.02)", ok)
        sims = [max(float(np.dot(a, decode_emb(f["emb"]))) for f in rres["faces"]) for a in embs]
        check("EXIF 6: embeddings match (cos > 0.8)", min(sims) > 0.8, f"min cos {min(sims):.3f}")

        # Without the tag the same pixels are sideways: proves the tag is applied.
        st, nres = request(sock, "POST", "/embed", jpeg_bytes(rot))
        check("no EXIF: size is sideways", (nres["width"], nres["height"]) == rot.size)

        # max_side keeps width/height at full size; boxes stay fractions.
        st, sres = request(sock, "POST", "/embed?max_side=640", data)
        check("max_side=640", st == 200 and (sres["width"], sres["height"]) == orig.size,
              f"{len(sres['faces'])} faces")
        st, body = request(sock, "POST", "/embed?max_side=abc", data)
        check("bad max_side -> 400", st == 400, str(body))

        png = io.BytesIO()
        orig.save(png, format="PNG")
        st, body = request(sock, "POST", "/embed", png.getvalue())
        check("PNG -> 400", st == 400 and "error" in body, str(body))
        st, body = request(sock, "POST", "/embed", os.urandom(4096))
        check("garbage -> 400", st == 400 and "error" in body, str(body))
        st, body = request(sock, "POST", "/embed", data[: len(data) // 3])
        check("truncated jpeg -> 400 or 200 (no crash)", st in (200, 400), str(st))

        code = raw_request(sock, b"POST /embed HTTP/1.0\r\nContent-Length: 70000000\r\n\r\n")
        check("70 MB Content-Length -> 413", code == 413)
        code = raw_request(sock, b"POST /embed HTTP/1.0\r\n\r\n")
        check("no Content-Length -> 411", code == 411)

        big = Image.new("RGB", (10000, 7000))
        st, body = request(sock, "POST", "/embed", jpeg_bytes(big))
        check("70 MP image -> 413", st == 413, str(body))

        st, body = request(sock, "GET", "/health")
        check("still healthy", st == 200)
    finally:
        proc.send_signal(signal.SIGTERM)
        try:
            out = proc.communicate(timeout=30)[0].decode()
        except subprocess.TimeoutExpired:
            proc.kill()
            out = proc.communicate()[0].decode()
        check("SIGTERM: exit 0 and socket removed", proc.returncode == 0 and not os.path.exists(sock),
              f"rc={proc.returncode}")
        print("--- worker log ---\n" + out.rstrip())
        shutil.rmtree(tmp, ignore_errors=True)

    failed = [n for n, ok in checks if not ok]
    print(f"\n{len(checks) - len(failed)}/{len(checks)} passed")
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
