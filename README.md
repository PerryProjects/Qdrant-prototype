# Bildsuche mit Go, Qdrant und Embedding-Sidecar (Prototyp)

Textsuche (Deutsch/Englisch) über Bilder. Bilder liegen auf S3, Vektoren in Qdrant, Metadaten und Benutzer in
Postgres. Ein Rust-Sidecar berechnet Bild- und Text-Embeddings mit ONNX Runtime (Standard-Modell: SigLIP 2 Base).
Ein kleines Vue-Frontend zeigt den Prototyp, die API ist per JWT geschützt und per OpenAPI dokumentiert. Der Dienst ist
**horizontal skalierbar** (mehrere Pods, siehe [Skalierung](#horizontale-skalierung-pods)).

```
 Browser (Vue) ──HTTP(S)──► imgsearch serve ×N (Go, Echo v5) ──► S3 (Original, Presigned URLs)
                              │   │  └──────────────────────────► Postgres (Bilder, Benutzer, Tokens, Rate-Limit)
                              │   └───gRPC (Text → Vektor)──────► Sidecar (Rust, ONNX Runtime) ◄─┐
                              │                                                                 │ gRPC, Batches
                              └─► RabbitMQ ──► imgsearch worker ×M (Go) ────────────────────────┘
                                                   └─► Qdrant (1 Upsert/Batch) + Postgres (Status)
 Atlas (einmal pro Deployment, vor den Pods):  db/migrations ──► Postgres
```

Ein einziges Go-Binary `imgsearch` enthält API, Frontend (eingebettet), Worker und Werkzeuge. Aufgaben laufen über
[Task](https://taskfile.dev) (`task --list`).

## Paketlayout

Abhängigkeiten zeigen nach unten: `cli` → `app` → `transport`/`service`/`worker` → `domain`. `infra/*` wird nur in `app`
verdrahtet, alle anderen Pakete deklarieren die Interfaces, die sie brauchen.

| Pfad | Aufgabe |
|---|---|
| `cmd/imgsearch` | `main`, nur Version und Aufruf von `cli.Execute` |
| `internal/cli` | cobra-Befehle: `serve`, `worker`, `import`, `user create`, `version` |
| `internal/app` | **Composition Root**: öffnet nur die Backends, die ein Befehl braucht, und verdrahtet die Services |
| `internal/config` | viper: Defaults → Datei → Umgebungsvariablen, Validierung je Befehl |
| `internal/logging` | zap `SugaredLogger` (+ Brücke zu `log/slog` für Echo) |
| `internal/domain` | Entitäten, typisierter `domain.Error` (Kind + stabiler Code), keine Infrastruktur |
| `internal/auth` | Argon2id-Hashing, JWT-Issuer (HS256, strikt validiert), Login/Refresh/Logout-Service |
| `internal/service` | Use Cases: Upload, Listing, Suche, Reindex |
| `internal/worker` | Batch-Indexer: S3 → Sidecar → Qdrant → Status |
| `internal/transport/rest` | Echo v5: Routen, Middleware, Fehlerabbildung, SPA, OpenAPI (`openapi.go`, `openapi/swagger.json`) |
| `internal/infra/postgres` | gorm-Repositories; `model/` und `query/` sind **gorm gen**-Code (generiert, eingecheckt) |
| `internal/infra/{s3,qdrant,embedding,rabbitmq}` | Adapter für S3, Qdrant (REST), Sidecar (gRPC), RabbitMQ |
| `db/` | `schema.sql` (Soll-Zustand) und `migrations/` (Atlas, versioniert, mit `atlas.sum`); `atlas.hcl` im Wurzelverzeichnis |
| `web/` | Vue-3-Frontend, wird nach `web/dist` gebaut und per `go:embed` eingebettet |
| `embedder/` · `proto/` | Rust-Sidecar · gRPC-Schnittstelle Go ↔ Sidecar |
| `deploy/` · `Taskfile.yml` | Dockerfiles, Compose · Aufgaben |

Konventionen: **Struct-basierte DI** (jede Komponente bekommt ein `Deps`-Struct mit ihren Collaborators; keine Globals,
kein DI-Framework) und **Options-API** (`New(deps, opts ...Option)` mit `WithXxx`-Funktionen, nur wo es etwas zu
konfigurieren gibt).

## Schnellstart (Docker Compose)

```bash
cp deploy/.env.example deploy/.env      # AUTH_JWT_SECRET (openssl rand -base64 48), Passwörter, Bootstrap-Admin setzen
task model:download                     # Modell nach ./models (siehe Hinweis unten)
task up                                 # = docker compose -f deploy/compose.yaml --env-file deploy/.env up --build
```

Compose startet zuerst Postgres, dann den einmaligen Dienst `migrate` (Atlas) und erst danach API und Worker. Danach:
<http://localhost:8080> (Login mit `AUTH_BOOTSTRAP_EMAIL`/`AUTH_BOOTSTRAP_PASSWORD`; der Admin wird beim ersten Start
angelegt), RabbitMQ-UI auf <http://localhost:15672>. Weitere Werkzeuge über den Container `tools`:

```bash
docker compose -f deploy/compose.yaml --env-file deploy/.env run --rm tools import --prefix photos/
docker compose -f deploy/compose.yaml --env-file deploy/.env run --rm tools user create --email me@example.com --role user
```

## Entwicklung ohne Docker

```bash
task build                                   # Frontend bauen, dann bin/imgsearch (Go >= 1.27)
POSTGRES_URL='postgres://…?sslmode=disable' task db:apply   # Migrationen anwenden (Atlas-CLI nötig)
POSTGRES_URL=… RABBITMQ_URL=… S3_ENDPOINT=… S3_ACCESS_KEY=… S3_SECRET_KEY=… AUTH_JWT_SECRET=… bin/imgsearch serve
bin/imgsearch worker                         # in einem zweiten Terminal
task web:dev                                 # Vite-Devserver (:5173), leitet /api an :8080 weiter
```

Ohne gebautes Frontend läuft die API trotzdem; `/` antwortet dann mit einem Hinweis.

## Aufgaben (`task`)

| Aufgabe | |
|---|---|
| `task build` · `task web:build` · `task web:dev` | Binary mit eingebettetem Frontend · Frontend · Vite-Devserver |
| `task test` · `task test:integration` · `task test:rust` | Unit-Tests (`-race`) · mit echtem Postgres/RabbitMQ · Sidecar |
| `task lint` · `task lint:go` | alles (Go, clippy, vue-tsc) · nur golangci-lint mit der [maratori-Config](https://github.com/maratori/golangci-lint-config) |
| `task gen` | alles Generierte: `gen:proto`, `gen:db` (gorm gen), `docs` (OpenAPI) |
| `task db:diff -- name` · `db:apply` · `db:status` · `db:validate` | Atlas |
| `task docs` · `docs:check` · `docs:validate` | OpenAPI mit [swag](https://github.com/swaggo/swag) erzeugen · auf Drift prüfen (CI) · gegen Swagger 2.0 validieren |
| `task up` · `task down` · `task model:download` | Compose · Modell laden |

## Datenbank: Atlas und gorm gen

`db/schema.sql` beschreibt den **Soll-Zustand** als reines SQL und ist die einzige Quelle der Wahrheit.

```bash
$EDITOR db/schema.sql
task db:diff -- add_something      # Atlas leitet db/migrations/<zeit>_add_something.sql + atlas.sum ab
POSTGRES_URL=postgres://…?sslmode=disable task db:apply   # auf eine Entwicklungs-Datenbank anwenden
GEN_DSN=postgres://… task gen:db                          # gorm gen: Modelle und typsichere Queries aus der migrierten Datenbank
```

* Die Anwendung migriert **nie selbst**. Migrationen laufen einmal pro Deployment vor den Pods (Compose: Dienst
  `migrate` mit dem Image `arigaio/atlas:…-community-alpine`; Kubernetes: Job oder Init-Container). Dadurch gibt es kein
  Wettrennen zwischen parallel startenden Replikas.
* `atlas.sum` schützt vor nachträglich geänderten Migrationen (`task db:validate`).
* `task db:diff` braucht eine leere Wegwerf-Datenbank („dev“): Standard ist ein Docker-Container, alternativ
  `DEV_URL='postgres://…/atlas_dev?sslmode=disable&search_path=public' task db:diff -- name` (Variablen werden als Umgebungsvariablen übergeben, nicht als Task-Argumente).
* Die Integrationstests bauen ihr Schema aus denselben `db/migrations/*.sql`, die auch in Produktion laufen.

## API und Dokumentation

Fehler haben immer die Form `{"error":{"code":"…","message":"…"}}`; das Frontend lokalisiert die stabilen `code`-Werte.
Geschützte Routen brauchen `Authorization: Bearer <access_token>`. Anonyme Aufrufe unbekannter Pfade unter `/api/v1`
bekommen ebenfalls 401 (die Auth-Middleware greift für den ganzen Präfix).

Die Beschreibung (OpenAPI 2.0) wird mit **[swag](https://github.com/swaggo/swag)** (v1.16.6) aus den Annotationen
erzeugt: allgemeine Angaben in `internal/transport/rest/openapi.go`, je Endpunkt ein Kommentarblock direkt am Handler
(`handlers.go`), die Typen sind die DTOs in `dto.go`/`errors.go`. Die Spec ist eingebettet und liegt unter
**`GET /api/v1/openapi.json`**. `task docs` formatiert die Annotationen (`swag fmt`) und erzeugt `openapi/swagger.json`,
`task docs:check` schlägt fehl, wenn die eingecheckte Datei veraltet ist, `task docs:validate` prüft sie gegen
Swagger 2.0 (dafür wird go-swagger v0.36.8 nur als Validator genutzt). Zusätzlich vergleicht ein Test die registrierten Routen mit
der ausgelieferten Spec und schlägt fehl, wenn beide auseinanderlaufen. (swag erzeugt OpenAPI 2.0, nicht 3.x.)

| Methode, Pfad | Rolle | |
|---|---|---|
| `POST /auth/login` `{email,password}` | – | → `{access_token, token_type, expires_in, user}`; setzt das Refresh-Cookie. Rate-Limit |
| `POST /auth/refresh` | – (Cookie) | rotiert das Refresh-Token, liefert ein neues Access-Token. Rate-Limit |
| `POST /auth/logout` | – (Cookie) | widerruft das Refresh-Token, löscht das Cookie (204) |
| `GET /auth/me` | user | `{id,email,role}` |
| `POST /images` (multipart `file`) | user | → 202 `{id,status:"pending",queued}`; 413 / 415 bei Größe / Typ |
| `GET /images?limit=&cursor=` | user | Keyset-Paginierung, neueste zuerst → `{items, next_cursor}` |
| `GET /images/{id}` | user | Status, Fehlergrund, Presigned URL |
| `GET /search?q=&limit=` | user | → `{query, model, results:[{id,filename,content_type,score,url}]}` |
| `GET /admin/stats` · `POST /admin/reindex?scope=unindexed\|all` | admin | |
| `GET /openapi.json` | – | diese Beschreibung |
| `GET /healthz` · `GET /readyz` (außerhalb von `/api/v1`) | – | Liveness / Readiness (Datenbank; 503 beim Herunterfahren) |

`queued:false` beim Upload heißt: Bild und Zeile sind gespeichert, RabbitMQ war aber nicht erreichbar;
`reindex?scope=unindexed` holt das nach.

### Auth-Modell

* **Access-Token:** JWT (HS256), 15 Minuten, Claims `iss`, `aud`, `sub` (Benutzer-ID), `role`, `iat`, `nbf`, `exp`, `jti`.
  Geprüft werden Signatur, **ausschließlich HS256** (`none` und andere Algorithmen werden abgelehnt), Issuer, Audience und
  Ablauf (5 s Toleranz). Es wird nur im Authorization-Header akzeptiert, nie in der URL.
* **Refresh-Token:** undurchsichtig (32 Zufallsbytes), nur als SHA-256-Hash in Postgres, **rotierend**, 7 Tage. Es reist
  ausschließlich als `HttpOnly; SameSite=Strict`-Cookie (Pfad `/api/v1/auth`, `Secure` per Konfiguration), nie im Body.
  Das Frontend hält das Access-Token nur im Speicher und stellt die Sitzung per stillem Refresh wieder her.
* **Diebstahlerkennung:** Wird ein bereits rotiertes Token nach mehr als 10 s erneut vorgelegt, werden **alle** Sitzungen
  des Benutzers beendet. Innerhalb von 10 s (zwei Tabs oder zwei Replikas, die gleichzeitig refreshen) bekommt der
  Aufrufer nur ein Access-Token ohne neues Cookie.
* **Passwörter:** Argon2id (64 MiB, t=2, p=2; die Parameter stehen im Hash). Unbekannte E-Mails kosten dieselbe Zeit wie
  falsche Passwörter und liefern dieselbe Antwort.
* **Weitere Härtung:** Login-/Refresh-Rate-Limit pro IP (in Postgres gezählt, daher für alle Pods gemeinsam), CSP ohne
  `unsafe-inline`/`unsafe-eval`, HSTS bei TLS, `nosniff`, `frame-ancestors 'none'`, Token-Antworten `no-store` und nie
  komprimiert, strenges JSON (unbekannte Felder werden abgelehnt), Upload-Typ wird am Inhalt erkannt.

## Horizontale Skalierung (Pods)

Der Dienst hält **keinen Zustand im Prozess**: Sitzungen (Refresh-Tokens), Rate-Limit-Zähler, Jobs und Daten liegen in
Postgres, RabbitMQ, Qdrant und S3. Jede Replika kann jede Anfrage beantworten.

| Thema | Verhalten |
|---|---|
| Schema | Atlas läuft einmal vorab (Job/Init-Container), die Pods migrieren nie. Pods vor der Migration zu starten, führt zu Fehlern, nicht zu Schäden. |
| JWT | Alle Replikas teilen `AUTH_JWT_SECRET`; ein Wechsel erfordert einen Rolling Restart und beendet alle Access-Tokens. |
| Refresh-Rotation | atomar in Postgres (`UPDATE … WHERE revoked_at IS NULL`); gleichzeitige Refreshs auf mehreren Pods kollidieren sauber. |
| Rate-Limit | fester Ein-Minuten-Zähler in Postgres, ein Statement pro Login-/Refresh-Versuch; Fenster nach Datenbank-Uhr. Burst an der Fenstergrenze bis zu 2× möglich. **Hinter einem Ingress `http.trusted_proxies` setzen**, sonst zählt alles auf die Proxy-IP. |
| Bootstrap-Admin | idempotent (eindeutige E-Mail); gleichzeitig startende Pods legen genau einen Admin an. |
| Worker | konkurrierende Konsumenten derselben Queue; Jobs sind idempotent (Punkt-ID = Bild-ID). Bei SIGTERM beendet der Worker laufende Batches, nicht bestätigte Nachrichten gehen zurück in die Queue. Verliert er RabbitMQ, beendet er sich (der Orchestrator startet ihn neu). |
| Herunterfahren | Bei SIGTERM meldet `/readyz` sofort 503, der Pod bedient noch `http.shutdown_delay` lang Anfragen (Zeit für den Load Balancer), dann folgt der Graceful Shutdown (`http.shutdown_timeout`). `shutdown_delay + shutdown_timeout` muss unter `terminationGracePeriodSeconds` bleiben. |
| Probes | `/healthz` (Liveness), `/readyz` (Readiness). `serve` öffnet den Port erst, wenn alle Backends erreichbar sind (Wartezeit bis 90 s, Sidecar bis 5 min): **`startupProbe` mit großzügigem `failureThreshold` verwenden**, sonst tötet die Liveness-Probe den noch wartenden Pod. |
| Datenbank-Verbindungen | jede Replika hat einen eigenen Pool (`postgres.max_open_conns`, Default 25): Replikas × Wert muss unter `max_connections` bleiben. |
| Temporäre Dateien | Uploads über 8 MiB werden von Go in `os.TempDir()` zwischengespeichert: bei `readOnlyRootFilesystem` ein beschreibbares `emptyDir` unter `/tmp` einhängen. |
| Housekeeping | jede Replika räumt stündlich abgelaufene Tokens und alte Zähler auf; die Statements sind idempotent. |

Kubernetes-Manifeste sind nicht Teil des Repositories (nicht getestet, daher nicht geliefert).

## Konfiguration

Jeder Schlüssel ist als Umgebungsvariable setzbar: Schlüsselpfad in Großbuchstaben, Punkte → Unterstriche
(`s3.public_endpoint` → `S3_PUBLIC_ENDPOINT`). Alternativ per YAML-Datei (`--config`). Unbekannte Schlüssel in der Datei
werden abgelehnt (Tippfehler fallen auf). Jeder Befehl prüft nur, was er braucht.

| Schlüssel (Env) | Default | |
|---|---|---|
| `postgres.url` (`POSTGRES_URL`) | – | Pflicht |
| `postgres.max_open_conns` / `max_idle_conns` / `conn_max_lifetime` / `slow_query_threshold` | 25 / 5 / 30m / 200ms | Pool pro Replika; langsame Queries werden als Warnung geloggt |
| `rabbitmq.url` (`RABBITMQ_URL`) | – | Pflicht |
| `s3.endpoint`, `s3.access_key`, `s3.secret_key` | – | Pflicht |
| `s3.bucket` / `region` / `use_ssl` / `presign_ttl` | `images` / `us-east-1` / `false` / `15m` | |
| `s3.public_endpoint` / `public_use_ssl` | = `s3.endpoint` | Host in Presigned URLs, also der, den der **Browser** erreicht; er landet auch in der CSP (`img-src`) |
| `qdrant.url` / `collection` / `api_key` | `http://localhost:6333` / `images` / – | |
| `embedder.addr` | `localhost:8082` | gRPC-Adresse des Sidecars |
| `http.addr` | `127.0.0.1:8080` | im Container `0.0.0.0:8080` |
| `http.max_upload_bytes` | 25 MiB | |
| `http.read_header_timeout` / `read_timeout` / `write_timeout` / `idle_timeout` | 10s / 2m / 2m / 2m | |
| `http.shutdown_delay` / `shutdown_timeout` | 0s / 20s | siehe Skalierung; in Kubernetes z. B. 5s / 20s |
| `http.trusted_proxies` | leer | kommagetrennte CIDRs von Reverse-Proxys, deren `X-Forwarded-For` vertraut wird |
| `auth.jwt_secret` | – | Pflicht für `serve` und `user create`, mindestens 32 Bytes |
| `auth.issuer` / `audience` | `imgsearch` / `imgsearch-web` | werden geschrieben und beim Prüfen verlangt |
| `auth.access_ttl` / `refresh_ttl` | `15m` / `168h` | |
| `auth.cookie_secure` | `true` | auf `false` nur für HTTP ohne TLS (lokal); sonst Secure-Cookie + HSTS |
| `auth.login_rate_per_min` | `10` | pro Client-IP für Login und Refresh, gemeinsam für alle Pods; 0 = aus |
| `auth.bootstrap_email` / `bootstrap_password` | leer | legt beim Start von `serve` einen Admin an, falls noch kein Benutzer existiert |
| `worker.batch_size` / `batch_wait` / `concurrency` | `8` / `100ms` / `2` | Bilder pro Batch; Wartezeit auf weitere Jobs; parallele Batches |
| `worker.max_attempts` / `retry_delay` | `5` / `30s` | das Produkt ist die Ausfalltoleranz: Ist der Sidecar länger weg, wird der Job `failed` (`reindex` holt ihn nach) |
| `log.level` / `log.format` | `info` / `json` | |

**Umbenannt gegenüber den frühen Versionen:** `DATABASE_URL`→`POSTGRES_URL`, `AMQP_URL`→`RABBITMQ_URL`,
`MAX_ATTEMPTS`→`WORKER_MAX_ATTEMPTS`, `RETRY_DELAY`→`WORKER_RETRY_DELAY`, `PRESIGN_TTL`→`S3_PRESIGN_TTL`,
`MAX_UPLOAD_BYTES`→`HTTP_MAX_UPLOAD_BYTES`; `ADMIN_TOKEN` entfällt (Rollen im JWT). Entfernt: `imgsearch migrate` (Atlas
übernimmt), die Flags `--log.level`/`--http.addr` (nur noch `--config`), CORS und der Query-Cache. Pfade `/images`,
`/search`, `/admin/*` heißen `/api/v1/…`.

## CLI

```
imgsearch serve                      HTTP-API + Frontend
imgsearch worker                     Indexierungs-Worker (RabbitMQ)
imgsearch import --prefix photos/    vorhandene S3-Objekte registrieren und einreihen (idempotent)
imgsearch user create --email … [--role user|admin] [--password-stdin]
imgsearch version                    globales Flag: --config datei.yaml
```

`user create` erzeugt ohne `--password-stdin` ein Zufallspasswort und gibt es einmalig aus. `import` reiht alle noch nicht
indexierten Objekte ein; Bilder, die mit einem älteren Modell indexiert wurden, holt `reindex?scope=all` nach.

## Frontend (`web/`)

Vue 3 + TypeScript + Vite, ohne UI-Framework, deutsch, hell/dunkel. Seiten: Anmeldung, Suche, Hochladen (mit
Statusverfolgung bis „indexiert“ oder „fehlgeschlagen“), Bibliothek (Paginierung), Administration. `task web:build`
schreibt nach `web/dist`; `web/embed.go` bettet das Ergebnis ein.

## Sidecar (Rust): gRPC und Batching

**gRPC** (Port 8082, `proto/embedder/v1/embedder.proto`): `GetInfo`, `EmbedImages(images[])`, `EmbedTexts(texts[])`.
Ergebnisse in Request-Reihenfolge, Vektoren L2-normalisiert. Pro Element gibt es entweder einen Vektor oder
`invalid_input` (nicht dekodierbares Bild, leerer Text), ein kaputtes Bild kippt also nicht das Batch.
Infrastrukturfehler schlagen den Aufruf mit Statuscode fehl (`INVALID_ARGUMENT`, `RESOURCE_EXHAUSTED`, `INTERNAL`).
Der Go-Client teilt große Batches nach Elementzahl und Byte-Budget auf. Der Go-Code in
`internal/infra/embedding/embedderpb` ist generiert und eingecheckt (`task gen:proto`); die Rust-Seite generiert beim Build
(`protoc` kommt über das Crate `protoc-bin-vendored`).

**Batching auf zwei Ebenen:**
1. *Worker:* bis zu `worker.batch_size` Jobs, parallele S3-Downloads, **ein** `EmbedImages`-Aufruf, **ein** Qdrant-Upsert,
   **ein** Status-`UPDATE`. Ack, Retry und Dead-Letter bleiben pro Job: Ein defektes Bild landet in der
   Dead-Letter-Queue, der Rest des Batches wird normal indexiert.
2. *Sidecar:* pro Modell ein Inferenz-Thread, der gleichzeitige Anfragen (mehrere Worker, Suchanfragen) zu **einem**
   ONNX-Lauf zusammenfasst (`MAX_BATCH_SIZE`, `BATCH_MAX_WAIT_MS`). Beim Start muss ein Zwei-Elemente-Batch dasselbe
   Ergebnis liefern wie der Einzelaufruf (Kosinus ≥ 0,999); sonst (z. B. Export mit fester Batch-Dimension) fällt der
   Sidecar auf Batch-Größe 1 zurück.

HTTP-Port 8081: `/healthz`, `/info`, `/stats` (zeigt, wie stark gebündelt wird). Wichtige Variablen: `MODEL_DIR`,
`MODEL_NAME`, `VISION_MODEL_FILE`, `TEXT_MODEL_FILE`, `TOKENIZER_FILE`, `IMAGE_SIZE`, `IMAGE_MEAN`/`IMAGE_STD`,
`TEXT_MAX_LEN`, `TEXT_LOWERCASE`, `PAD_TOKEN_ID`, `IMAGE_OUTPUT`/`TEXT_OUTPUT`, `DEVICE` (`cpu`|`cuda`), `ORT_DYLIB_PATH`,
`GRPC_ADDR`, `LISTEN_ADDR`, `MAX_BATCH_SIZE` (16; 1 = aus), `BATCH_MAX_WAIT_MS` (5), `MAX_REQUEST_ITEMS` (64),
`MAX_REQUEST_BYTES` (128 MiB). Beim Start werden beide Modelle geladen und durchgerechnet; passen Ein-/Ausgänge oder
Dimensionen nicht, bricht der Sidecar mit klarer Meldung ab.

## Modellwechsel

Vektoren verschiedener Modelle sind nicht vergleichbar. Jeder Qdrant-Punkt trägt `model`; die Suche filtert immer auf
das aktuelle Modell. API und Worker lernen das Modell beim Start vom Sidecar. Liefert er später ein anderes, antwortet
die Suche mit 503 `model_changed` und der Worker schreibt nichts. Bei anderer Vektorgröße verweigert der Start
(Collection-Prüfung), setze dann einen neuen `QDRANT_COLLECTION`. Ablauf: neuen Sidecar starten → `serve` und `worker`
neu starten → `POST /api/v1/admin/reindex?scope=all`. Bis dahin liefert die Suche keine Treffer.

## Moderne Go-Features, die tatsächlich genutzt werden

Auf Go 1.27.1 geprüft: `errors.AsType` (Fehlerklassifizierung), `sync.WaitGroup.Go` (Worker, Tests, CLI),
`encoding/json/v2` (Echo-Serializer: strenge Dekodierung, `[]` statt `null`), Range-over-func-Iteratoren
(`ImageRepo.IDs`, seitenweiser Reindex), `strings.SplitSeq`, `min`/`max`, `for range n`. `go.mod` verlangt Go ≥ 1.27.

Performance-relevante Entscheidungen (**nicht gemessen**): gorm mit `SkipDefaultTransaction` und Prepared Statements,
Batch-Updates statt Einzelstatements, Keyset- statt Offset-Paginierung, Upload ohne `ReadAll` (der Multipart-Teil wird
gesniffed, zurückgespult und gestreamt), Echo v5 mit vorkompilierter Middleware-Kette, gRPC-Batching, ein einziges
Statement pro Rate-Limit-Prüfung. gorm ist langsamer als rohes pgx; hier dominiert die Inferenz.

Bewusst **weggelassen** (YAGNI): Query-Embedding-Cache, CORS, gzip (macht der Ingress), Flag-Bindung neben Umgebungsvariablen,
eingebetteter Migrationsläufer, ungenutzte Optionen, Frontend-Mock, Debug-Endpunkte im Sidecar.

## Tests

```bash
task test                 # Unit-Tests mit -race; DB-/Queue-Tests werden ohne die Variablen übersprungen
TEST_DATABASE_URL=postgres://app:app@127.0.0.1:5432/images TEST_AMQP_URL=amqp://guest:guest@127.0.0.1:5672/ task test:integration
ORT_DYLIB_PATH=/pfad/zu/libonnxruntime.so task test:rust     # echte ONNX-Inferenz mit Mini-Modellen
task lint && task docs:check
```

Vorsicht: Die Queue-Tests löschen die Queues `image.index*`, nutze nur Entwicklungs-Broker.

## Was geprüft wurde, und was nicht

**Geprüft (lokal, ohne Docker):**
* 98 Go-Testfunktionen (103 bestandene Tests inkl. Untertests) mit `-race`, davon Integrationstests gegen echtes Postgres 16
  (Atlas-Migrationsdateien, Keyset-Paginierung mit Zeitstempel-Gleichstand, atomare Token-Rotation, atomarer Rate-Limit-Zähler
  unter Nebenläufigkeit) und echtes RabbitMQ. Die Tests laufen parallel (`t.Parallel()`); Ausnahmen mit Begründung: Tests mit
  `t.Setenv` und die RabbitMQ-Tests (feste Queue-Namen). Die Postgres-Tests nutzen je Test ein eigenes Schema.
* **Keine Geheimnisse in Logs:** Der gorm-Logger gibt SQL nur mit Platzhaltern aus (`$1`, `$2`, …), nie mit gebundenen Werten wie
  E-Mail-Adressen oder Passwort-Hashes, und Unique-Verletzungen (werden zu `409`) werden nicht als Fehler geloggt. Das ist durch einen
  Test abgesichert, der ohne den Fix fehlschlägt. (Beim Smoke-Test des CLI fiel auf, dass vorher der Hash im Fehlerlog stand.)
* **golangci-lint** v2.15.0 mit der Config von [maratori](https://github.com/maratori/golangci-lint-config) (`.golangci.yml`):
  `golangci-lint run` und `golangci-lint fmt --diff` melden 0 Befunde, `go vet`, `staticcheck` und `gosec` sind darin enthalten.
  Die Config weicht vom Upstream (Stand `main` zum Zeitpunkt der Übernahme) nur in zwei Zeilen ab: Modulpfad für `goimports`
  und der aktivierte `swaggo`-Formatter. Es gibt genau sechs `//nolint`, jeweils mit Begründung: Defaults-Tabelle (`mnd`), die
  Argon2-Konvertierung nach Bereichsprüfung und die konfigurierbare `Secure`-Cookie-Flagge (`gosec`), zwei Testgruppen
  (`paralleltest`). Außerdem sind `clippy -D warnings` und `vue-tsc` sauber.
* **Atlas (offizielles Binary, community v1.4.1):** Das Binary stammt aus dem offiziellen Image `arigaio/atlas:latest-community`
  (extrahiert, weil `release.ariga.io` hier gesperrt ist; es meldet `v1.4.1-d1a2358-canary`). Damit geprüft: `task db:validate`,
  `task db:apply` auf einer leeren Postgres-16-Datenbank (1 Migration, 10 Statements), ein zweites `apply` ist ein No-op,
  `task db:status` meldet „OK“, `task db:diff` meldet „synced with the desired state“. Das Anwendungsschema ist (`pg_dump`, ohne Atlas'
  eigene Revisionstabelle) identisch zu `schema.sql`; eine nachträglich geänderte Migration wird über `atlas.sum` erkannt
  (`task db:validate` schlägt fehl).
* **gorm gen:** der Generator läuft gegen die migrierte Datenbank, ein zweiter Lauf ist byte-identisch (`task gen:db`).
* **swag:** `task docs` erzeugt die Spec reproduzierbar (`docs:check` ohne Abweichung), alle 11 Endpunkte haben eine `operationId`; der Drift-Test vergleicht Router und ausgelieferte Spec.
* **Pod-Sicherheit mit zwei API-Replikas und mehreren Workern auf einer Maschine** gegen dieselben Backends: gleichzeitiger Start
  gegen leere Benutzertabelle (genau ein Admin), Login auf A / Refresh auf B (Cookie-Rotation und JWTs gelten auf beiden),
  Wiederverwendung eines gestohlenen Tokens auf A beendet die Sitzung auf B, Uploads über A und B (40 Bilder, alle indexiert, beide
  Worker je 20 Jobs, 40 Punkte in Qdrant), Rate-Limit gemeinsam (14 Versuche abwechselnd auf beide Replikas: genau 10 × 401,
  dann 429), SIGTERM an eine Replika (`/readyz` 503 sofort, `/healthz` 200 für die Delay-Zeit, danach Listener zu, B unberührt),
  SIGTERM an einen Worker mitten in einem 120-Bilder-Import (Exit-Code 0, Ersatz-Worker beendet den Rest: 160 indexiert =
  160 Punkte, Dead-Letter-Queue leer).
* **Ende-zu-Ende mit dem echten Binary** und **Browser (Playwright/Chromium)** gegen das echte Backend: Login, Upload mit
  Statusverfolgung inkl. defektem Bild, Suche, Bibliothek, Admin, Sitzungswiederherstellung, Logout; Bilder laden unter strikter
  CSP von der fremden S3-Origin, keine CSP-Verstöße, keine Konsolenfehler.

**Nicht geprüft:**
* **Atlas im Container:** Der Lauf von `arigaio/atlas` in Docker/Kubernetes (`deploy/Dockerfile.migrate`, `migrate`-Dienst) ist
  **ungetestet**; geprüft wurde das Binary aus dem Image direkt auf dem Host, nicht das Image selbst. `task db:diff` lief mit einer
  lokalen Wegwerf-Datenbank (`DEV_URL`), nicht mit der Standardeinstellung `docker://postgres/17/dev`.
* **golangci-lint-Binary:** `task lint:go` baut golangci-lint aus dem Quelltext (`go run …@v2.15.0`) mit der Go-Version des Projekts
  (1.27.1) und prüft daher nur, was das Projekt von Go 1.27 verlangt; ein vorgebautes älteres Binary (v2.5.0, Go 1.25) verweigert
  das Laden des Projekts. Ob es vorgebaute Release-Binaries mit Go 1.27 gibt, habe ich nicht geprüft.
* **Kubernetes selbst:** keine Manifeste, kein Cluster; „Pod-sicher“ ist an mehreren Prozessen auf einer Maschine belegt, nicht an echten Pods
  (Probes, `terminationGracePeriodSeconds`, Ingress/`X-Forwarded-For`, `emptyDir` sind nicht erprobt).
* **Echtes SigLIP-2-Modell**, **echtes Qdrant** (nur ein eigener In-Memory-Fake), Preprocessing-Parität zur Python-Referenz,
  **Docker-Builds und `compose up`** (nur `docker compose config` und nachgestellte Teilschritte), GPU-Pfad, **HTTPS** (Secure-Cookie, HSTS),
  Last- und Dauerverhalten, **Durchsatz** (keine Benchmarks), Firefox/Safari.

## Bekannte Grenzen

* **Alle angemeldeten Benutzer sehen alle Bilder** (der Besitzer wird gespeichert, aber nicht zur Filterung genutzt).
* **Access-Tokens sind bis zum Ablauf (15 min) nicht widerrufbar.** Ein deaktivierter Benutzer kann sofort nicht mehr
  refreshen und `/auth/me` nicht mehr nutzen, andere Routen akzeptieren sein Token aber noch bis zum Ablauf.
* Kein Passwort-Reset, keine E-Mail-Bestätigung, keine Benutzerverwaltung über API/UI (nur `imgsearch user create`), keine
  Kontosperre, nur das IP-Rate-Limit (fixes Fenster). HS256 mit einem Secret ohne Schlüsselrotation (`kid`).
* Der CSRF-Schutz des Refresh-Cookies beruht auf `SameSite=Strict`.
* Jeder Login-/Refresh-Versuch kostet ein Datenbank-Statement; das Rate-Limit fällt aus, wenn Postgres ausfällt (dann geht
  allerdings auch kein Login).
* Der gespeicherte Fehlergrund fehlgeschlagener Bilder ist technisch und englisch und für jeden Angemeldeten sichtbar.
* Kein Löschen von Bildern (der Vektor bleibt in Qdrant, wird in der Suche aber übersprungen); keine Thumbnails.
* Pro Modell eine ONNX-Session auf einem Inferenz-Thread; Bilder werden im Worker komplett im Speicher gehalten
  (Worst Case Batch-Größe × Concurrency × 50 MiB).
* gRPC zum Sidecar ist unverschlüsselt (internes Netz); Qdrant wird über REST angesprochen.
