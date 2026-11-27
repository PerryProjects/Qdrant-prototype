# imgsearch

Prototype of a text-to-image search service (German and English queries). Images live in S3, vectors in Qdrant,
metadata and users in Postgres. A Rust sidecar computes image and text embeddings with ONNX Runtime (default model:
SigLIP 2 Base). One Go binary serves the API and an embedded Vue frontend, and runs the indexing worker.

```
Browser ──► imgsearch serve ×N ──► Postgres (images, users, tokens, rate limits)
                │      │
                │      └─ S3 (originals, presigned URLs)
                │  gRPC (query text → vector)
                ▼
            sidecar (Rust, ONNX) ◄── gRPC, batches ── imgsearch worker ×M ◄── RabbitMQ
                                                          └─► Qdrant, Postgres (status)
```

Go 1.27, Echo v5, gorm (+ gorm gen), zap, viper, cobra, JWT. Migrations: [Atlas](https://atlasgo.io). OpenAPI:
[swag](https://github.com/swaggo/swag). Lint: [golangci-lint](https://golangci-lint.run) with the
[maratori config](https://github.com/maratori/golangci-lint-config). Tasks: [Task](https://taskfile.dev) (`task --list`).

## Quick start

```bash
cp deploy/.env.example deploy/.env   # set AUTH_JWT_SECRET (openssl rand -base64 48), passwords, bootstrap admin
task model:download                  # SigLIP 2 ONNX files into ./models
task up                              # docker compose up --build
```

Compose starts Postgres, runs the one-shot `migrate` service (Atlas), then the API, worker and sidecar. The app is on
<http://localhost:8080>; log in with `AUTH_BOOTSTRAP_EMAIL` / `AUTH_BOOTSTRAP_PASSWORD`.

Without Docker:

```bash
task build                                                   # frontend, then bin/imgsearch
POSTGRES_URL='postgres://…?sslmode=disable' task db:apply    # needs the Atlas CLI
bin/imgsearch serve                                          # plus: bin/imgsearch worker
task web:dev                                                 # Vite on :5173, proxies /api to :8080
```

```
imgsearch serve                       API + frontend
imgsearch worker                      indexing worker
imgsearch import --prefix photos/     register existing S3 objects and queue them (idempotent)
imgsearch user create --email … [--role user|admin] [--password-stdin]
```

## Layout

Dependencies point down: `cli` → `app` → `transport` / `service` / `worker` → `domain`. Only `app` wires the `infra/*`
adapters; every other package declares the interfaces it needs. Components take a `Deps` struct and, where useful,
`...Option` functions. There are no globals and no DI framework.

| Path | |
|---|---|
| `internal/{cli,app,config,logging}` | cobra commands, composition root, viper config, zap |
| `internal/{domain,auth,service,worker}` | entities and errors, JWT/Argon2id auth, use cases, batch indexer |
| `internal/transport/rest` | Echo routes, middleware, error mapping, SPA, OpenAPI |
| `internal/infra/*` | Postgres (gorm), S3, Qdrant (REST), sidecar (gRPC), RabbitMQ |
| `db/` | `schema.sql` (desired state), `migrations/` (Atlas) |
| `web/`, `embedder/`, `proto/` | Vue frontend, Rust sidecar, gRPC contract |

## Development

| Task | |
|---|---|
| `task test` · `test:integration` · `test:rust` | unit tests (`-race`) · with real Postgres/RabbitMQ · sidecar |
| `task lint` · `lint:go` | everything (Go, clippy, vue-tsc) · golangci-lint only |
| `task gen` | protobuf, gorm gen, OpenAPI |
| `task docs` · `docs:check` · `docs:validate` | generate the spec · fail if stale (CI) · validate against Swagger 2.0 |
| `task db:diff -- name` · `db:apply` · `db:status` · `db:validate` | Atlas |

Integration tests need `TEST_DATABASE_URL` and `TEST_AMQP_URL`. Use a development broker: the queue tests delete the
`image.index*` queues. Each Postgres test builds its own schema from `db/migrations`.

**Migrations.** Edit `db/schema.sql`, then `task db:diff -- add_something`. The app never migrates itself; Atlas runs
once per deployment before the pods start. `db:diff` needs a scratch database: the default starts one in Docker, or
set `DEV_URL=postgres://…/atlas_dev?sslmode=disable&search_path=public`. Settings are read from the environment
(`POSTGRES_URL=… task db:apply`), not passed as task arguments.

**OpenAPI.** swag builds an OpenAPI 2.0 spec from annotations at the handlers (`handlers.go`, general info in
`openapi.go`). It is embedded and served at `GET /api/v1/openapi.json`. A test compares the router with the served spec.

**Lint.** `task lint:go` builds golangci-lint with the project's Go version, because a binary built with an older Go
refuses to load a Go 1.27 module. `.golangci.yml` is the maratori config with two changes (goimports module prefix,
swaggo formatter enabled). There are six `//nolint` directives, each with a reason.

## API

Errors always look like `{"error":{"code":"…","message":"…"}}`. Protected routes need `Authorization: Bearer <token>`.

| Route | Role | |
|---|---|---|
| `POST /api/v1/auth/login` · `refresh` · `logout` | – | JWT plus rotating refresh cookie; login and refresh are rate-limited |
| `GET /api/v1/auth/me` | user | |
| `POST /api/v1/images` (multipart `file`) | user | 202 with `queued`; 413/415 on size/type |
| `GET /api/v1/images?limit=&cursor=` · `/images/{id}` | user | keyset pagination, newest first |
| `GET /api/v1/search?q=&limit=` | user | |
| `GET /api/v1/admin/stats` · `POST /api/v1/admin/reindex?scope=unindexed\|all` | admin | |
| `GET /healthz` · `/readyz` | – | liveness · readiness (503 while shutting down) |

`queued:false` on upload means the image is stored but RabbitMQ was unreachable; `reindex?scope=unindexed` catches up.

**Auth.** Access token: HS256 JWT, 15 min, only HS256 accepted, `iss`/`aud`/`exp` checked. Refresh token: 32 random
bytes, stored as SHA-256, rotated on every use, delivered only as an `HttpOnly; SameSite=Strict` cookie. Presenting an
already-rotated token after more than 10 s revokes all sessions of that user. Passwords use Argon2id; unknown e-mails
cost the same time as wrong passwords. SQL logs show placeholders, never bound values.

## Running several replicas

No state lives in the process: tokens, rate-limit counters, jobs and data are in Postgres, RabbitMQ, Qdrant and S3.

- All replicas share `AUTH_JWT_SECRET`. Refresh rotation and the rate limiter are atomic in Postgres.
- Behind an ingress, set `http.trusted_proxies`, otherwise every client counts as the proxy's IP.
- On SIGTERM `/readyz` returns 503 at once and requests are still served for `http.shutdown_delay`, then the server
  shuts down gracefully. Keep `shutdown_delay + shutdown_timeout` below `terminationGracePeriodSeconds`.
- `serve` opens its port only after all backends respond (up to 90 s, sidecar up to 5 min). Use a `startupProbe`.
- Every replica has its own DB pool (`postgres.max_open_conns`, default 25); replicas × pool must stay below
  `max_connections`.
- Workers are competing consumers and jobs are idempotent. A worker that loses RabbitMQ exits and must be restarted.
- Uploads above 8 MiB spill to `os.TempDir()`; with a read-only root filesystem mount a writable `/tmp`.

There are no Kubernetes manifests in this repository.

## Configuration

Every key can be set as an environment variable: upper-case, dots become underscores (`s3.public_endpoint` →
`S3_PUBLIC_ENDPOINT`). Alternatively pass `--config file.yaml`; unknown keys in the file are rejected. Each command
validates only what it needs. The defaults live in `internal/config/load.go`.

| Key | Default | |
|---|---|---|
| `postgres.url`, `rabbitmq.url` | – | required |
| `s3.endpoint`, `s3.access_key`, `s3.secret_key` | – | required; `s3.bucket` defaults to `images` |
| `s3.public_endpoint` | = `s3.endpoint` | host in presigned URLs, i.e. reachable by the browser; also added to the CSP |
| `qdrant.url`, `qdrant.collection` | `http://localhost:6333`, `images` | |
| `embedder.addr` | `localhost:8082` | sidecar gRPC address |
| `http.addr` | `127.0.0.1:8080` | `0.0.0.0:8080` in the container |
| `auth.jwt_secret` | – | required, at least 32 bytes |
| `auth.cookie_secure` | `true` | set `false` only for plain-HTTP local use |
| `auth.bootstrap_email` / `bootstrap_password` | – | creates an admin on start if no user exists |
| `auth.login_rate_per_min` | `10` | per client IP, shared by all replicas; `0` disables |
| `worker.batch_size`, `batch_wait`, `concurrency` | `8`, `100ms`, `2` | |
| `worker.max_attempts`, `retry_delay` | `5`, `30s` | after the last attempt a job is `failed` |

## Sidecar

gRPC on `:8082` (`proto/embedder/v1/embedder.proto`): `GetInfo`, `EmbedImages`, `EmbedTexts`. Vectors are L2-normalized
and returned in request order. A bad item (undecodable image, empty text) is reported per item and does not fail the
batch. The Go client splits large batches by item count and bytes.

Batching happens twice: the worker sends up to `worker.batch_size` images in one call, and the sidecar merges
concurrent requests into one ONNX run (`MAX_BATCH_SIZE`, `BATCH_MAX_WAIT_MS`). At startup it checks that a two-item
batch matches the single-item result (cosine ≥ 0.999) and falls back to batch size 1 otherwise. Model files and
preprocessing are configured through environment variables (`MODEL_DIR`, `IMAGE_SIZE`, `DEVICE`, …; see
`embedder/src/config.rs`).

**Changing the model.** Vectors of different models are not comparable. Every Qdrant point carries its `model`, and
searches filter on it. If the sidecar later reports a different model, search returns 503 `model_changed` and the worker
writes nothing. Start the new sidecar, restart `serve` and `worker`, then `POST /api/v1/admin/reindex?scope=all`. If the
vector size changes, use a new `QDRANT_COLLECTION`.

## Verified, and not

Run locally without Docker:

- 100+ Go tests with `-race`, including integration tests against Postgres 16, RabbitMQ and MinIO; golangci-lint
  (0 findings), clippy and vue-tsc.
- Atlas with the official community binary (v1.4.1, extracted from `arigaio/atlas:latest-community`): validate, apply,
  repeat apply, status, diff, and detection of an edited migration.
- Two API replicas and several workers on one machine against the same backends: concurrent bootstrap, token rotation
  across replicas, shared rate limit, graceful shutdown, worker shutdown during an import.
- End to end with the real binary and Playwright/Chromium: login, upload, search, library, admin, logout.

The last two were run before the most recent lint refactoring; afterwards only the test suites and a CLI smoke test
(`user create`, `import`) were repeated.

Not verified:

- Docker builds, `docker compose up`, the `arigaio/atlas` image, Kubernetes.
- The real SigLIP 2 model and a real Qdrant (tests use an in-memory fake), preprocessing parity with the Python
  reference, the GPU path.
- HTTPS (secure cookie, HSTS), throughput and load behaviour, Firefox/Safari.

## Known limits

- All signed-in users see all images; the owner is stored but not used for filtering.
- Access tokens cannot be revoked before they expire (15 min). A disabled user can no longer refresh.
- No password reset, e-mail verification, user management API/UI or account lockout. Rate limiting is per IP with a
  fixed window (a burst of up to 2× at the window edge). HS256 with one secret and no key rotation.
- Search is text-to-image only; there is no query cache, no CORS and no compression (the ingress should do that).
