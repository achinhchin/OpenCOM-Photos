# Face worker protocol

The Go app talks to the Python face worker (`worker/worker.py`) over HTTP on a **Unix socket** (`OCP_FACE_SOCK`, default `data/face.sock`, mode 600). Nothing else can reach it.

## `GET /health`
`200` with `{"ok": true, "model": "buffalo_l"}` once the models are loaded.

## `POST /embed`
- Request body: the raw bytes of one JPEG (Go has already checked the magic bytes and size). Header `Content-Type: image/jpeg`. Max 60 MB.
- Optional query `?max_side=N`: the worker downscales so the longest side is ≤ N before detection (default 1920). Face search sends selfies with `max_side=1280`.
- The worker applies the **EXIF orientation** (Pillow `ImageOps.exif_transpose`) before detection, so boxes are in the same orientation as the thumbnails Go makes.
- Response `200`:
```json
{
  "width": 4000, "height": 6000,
  "faces": [
    {"box": [0.41, 0.22, 0.08, 0.11], "score": 0.83, "emb": "<base64>"}
  ]
}
```
  - `width`/`height`: the oriented image size in pixels.
  - `box`: `[x, y, w, h]` as fractions 0–1 of the oriented image.
  - `score`: detection confidence. The worker drops faces below 0.5 and faces smaller than 24 px on the short side (after downscaling).
  - `emb`: 512 × float32, **little-endian**, **L2-normalized** (InsightFace `normed_embedding`), base64 (std, padded). Cosine similarity = dot product.
- Errors: `400` for undecodable images and `413` for too-large ones, as `{"error": "<short reason>"}`. The worker never logs image bytes or embeddings.

## Concurrency
The worker handles one request at a time (the CPU is small). The Go client serializes calls with one mutex, so a selfie search waits at most one indexing job (a few seconds).
