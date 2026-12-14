# OpenCOM-Photos

Photo gallery for **OpenCom CU 2026**, the Chula Computer Engineering open house (12 Dec 2026).

- Browse every photo of the day on a timeline; filter by time, floor, event and photographer.
- Find yourself: upload a selfie, see the photos you are in (the selfie is not stored).
- Ask for a photo of you to be removed; an admin reviews each request.

## Stack
- Go (standard library + `modernc.org/sqlite`), pages rendered with `html/template`.
- Python face worker (InsightFace `buffalo_l`, CPU) on a Unix socket: see `docs/WORKER_PROTOCOL.md`.

## Run
```sh
cp .env.example .env && chmod 600 .env   # set OCP_ADMIN_HASH (go run ./cmd/hashpw)
set -a; . ./.env; set +a
go run .
```
Photos, the database and models live in `data/` and are never committed.

InsightFace pretrained models are licensed for non-commercial use only.
