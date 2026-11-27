# Bildsuche mit Go, Qdrant und Embedding-Sidecar (Prototyp)

Textsuche (Deutsch/Englisch) über Bilder. Bilder liegen auf S3, Vektoren in Qdrant, Metadaten und Benutzer in
Postgres. Ein Rust-Sidecar berechnet Bild- und Text-Embeddings mit ONNX Runtime (Standard-Modell: SigLIP 2 Base).
Ein kleines Vue-Frontend zeigt den Prototyp, die API ist per JWT geschützt.

```
 Browser (Vue) ──HTTP(S)──► imgsearch serve (Go, Echo v5) ──► S3 (Original, Presigned URLs)
                              │   │  └────────────────────► Postgres (gorm: Bilder, Benutzer, Refresh-Tokens)
                              │   └───gRPC (Text → Vektor)──► Sidecar (Rust, ONNX Runtime) ◄─┐
                              │                                                             │ gRPC, Batches
                              └─► RabbitMQ ──► imgsearch worker (Go) ───────────────────────┘
                                                   └─► Qdrant (1 Upsert/Batch) + Postgres (Status)
```

Ein einziges Go-Binary `imgsearch` enthält API, Frontend (eingebettet), Worker und Werkzeuge als Unterbefehle.

## Paketlayout (`internal/`)

Abhängigkeiten zeigen nach unten: `cli` → `app` → `transport`/`service`/`worker` → `domain`. `infra/*` wird nur in `app`
verdrahtet, alle anderen Pakete deklarieren die Interfaces, die sie brauchen.

| Paket | Aufgabe |
|---|---|
| `cmd/imgsearch` | `main`, nur Version und Aufruf von `cli.Execute` |
| `cli` | cobra-Befehle: `serve`, `worker`, `import`, `migrate`, `user create`, `version` |
| `app` | **Composition Root**: öffnet nur die Backends, die ein Befehl braucht, und verdrahtet die Services |
| `config` | viper: Defaults → Datei → Umgebungsvariablen → Flags, Validierung je Befehl |
| `logging` | zap `SugaredLogger` (+ Brücke zu `log/slog` für Echo) |
| `domain` | Entitäten, typisierter `domain.Error` (Kind + stabiler Code), keine Infrastruktur |
| `auth` | Argon2id-Hashing, JWT-Issuer (HS256, strikt validiert), Login/Refresh/Logout-Service |
| `service` | Use Cases: Upload, Listing, Suche (mit Query-Cache), Reindex |
| `worker` | Batch-Indexer: S3 → Sidecar → Qdrant → Status |
| `cache` | generischer LRU/TTL-Cache mit Singleflight |
| `transport/rest` | Echo v5: Routen, Middleware, Fehlerabbildung, SPA-Auslieferung |
| `infra/postgres` | gorm-Repositories, versionierte SQL-Migrationen |
| `infra/s3` · `qdrant` · `embedding` · `rabbitmq` | Adapter für S3, Qdrant (REST), Sidecar (gRPC), RabbitMQ |

Konventionen: **Struct-basierte DI** (jede Komponente bekommt ein `Deps`-Struct mit ihren Collaborators; keine Globals,
kein DI-Framework) und **Options-API** (`New(deps, opts ...Option)` mit `WithXxx`-Funktionen für alles Optionale).

## Schnellstart (Docker Compose)

```bash
cp deploy/.env.example deploy/.env      # AUTH_JWT_SECRET (openssl rand -base64 48), Passwörter, Bootstrap-Admin setzen
scripts/download-model.sh               # Modell nach ./models (siehe Hinweis unten)
docker compose -f deploy/compose.yaml --env-file deploy/.env up --build
```

Danach: <http://localhost:8080> (Login mit `AUTH_BOOTSTRAP_EMAIL`/`AUTH_BOOTSTRAP_PASSWORD`; der Admin wird beim ersten
Start angelegt), RabbitMQ-UI auf <http://localhost:15672>. Weitere Werkzeuge über den Container `tools`:

```bash
docker compose -f deploy/compose.yaml --env-file deploy/.env run --rm tools import --prefix photos/
docker compose -f deploy/compose.yaml --env-file deploy/.env run --rm tools user create --email me@example.com --role user
```

## Entwicklung ohne Docker

```bash
cd web && npm ci && npm run build && cd ..   # Frontend nach web/dist (wird per go:embed eingebettet)
go build -o imgsearch ./cmd/imgsearch        # Go >= 1.27
POSTGRES_URL=… RABBITMQ_URL=… S3_ENDPOINT=… S3_ACCESS_KEY=… S3_SECRET_KEY=… AUTH_JWT_SECRET=… \
  ./imgsearch serve                          # in einem zweiten Terminal: ./imgsearch worker
cd web && npm run dev                        # Vite-Devserver (:5173), leitet /api an :8080 weiter
cd web && npm run dev:mock                   # alternativ: Mock-Backend auf :8080 ohne Go-Dienste
```

Ohne gebautes Frontend läuft die API trotzdem; `/` antwortet dann mit einem Hinweis.

## CLI

```
imgsearch serve                      HTTP-API + Frontend            (--http.addr)
imgsearch worker                     Indexierungs-Worker (RabbitMQ)
imgsearch import --prefix photos/    vorhandene S3-Objekte registrieren und einreihen (idempotent)
imgsearch migrate                    Datenbank-Migrationen anwenden und beenden
imgsearch user create --email … [--role user|admin] [--password-stdin]
imgsearch version
globale Flags: --config datei.yaml  --log.level debug  --log.format console
```

`serve`, `worker`, `import`, `migrate` und `user create` wenden Migrationen beim Verbinden selbst an (per Advisory Lock auch bei
parallelem Start sicher). `user create` erzeugt ohne `--password-stdin` ein Zufallspasswort und gibt es einmalig aus.
`import` reiht alle noch nicht indexierten Objekte ein; Bilder, die mit einem älteren Modell indexiert wurden, holt
`reindex?scope=all` nach.

## Konfiguration

Jeder Schlüssel ist als Umgebungsvariable setzbar: Schlüsselpfad in Großbuchstaben, Punkte → Unterstriche
(`s3.public_endpoint` → `S3_PUBLIC_ENDPOINT`). Alternativ per YAML-Datei (`--config`). Unbekannte Schlüssel in der Datei
werden abgelehnt (Tippfehler fallen auf). Jeder Befehl prüft nur, was er braucht.

| Schlüssel (Env) | Default | |
|---|---|---|
| `postgres.url` (`POSTGRES_URL`) | – | Pflicht |
| `postgres.max_open_conns` / `max_idle_conns` / `conn_max_lifetime` / `slow_query_threshold` | 25 / 5 / 30m / 200ms | Pool; langsame Queries werden als Warnung geloggt |
| `rabbitmq.url` (`RABBITMQ_URL`) | – | Pflicht |
| `s3.endpoint`, `s3.access_key`, `s3.secret_key` | – | Pflicht |
| `s3.bucket` / `region` / `use_ssl` / `presign_ttl` | `images` / `us-east-1` / `false` / `15m` | |
| `s3.public_endpoint` / `public_use_ssl` | = `s3.endpoint` | Host in Presigned URLs, also der, den der **Browser** erreicht; er landet auch in der CSP (`img-src`) |
| `qdrant.url` / `collection` / `api_key` | `http://localhost:6333` / `images` / – | |
| `embedder.addr` | `localhost:8082` | gRPC-Adresse des Sidecars |
| `http.addr` | `127.0.0.1:8080` | im Container `0.0.0.0:8080` |
| `http.max_upload_bytes` | 25 MiB | |
| `http.read_header_timeout` / `read_timeout` / `write_timeout` / `idle_timeout` / `shutdown_timeout` | 10s / 2m / 2m / 2m / 20s | |
| `http.cors_origins` | leer | kommagetrennte Origins; leer = kein CORS |
| `http.trusted_proxies` | leer | CIDRs von Reverse-Proxys, deren `X-Forwarded-For` vertraut wird. **Ohne diese Angabe sieht die API hinter einem Proxy nur dessen IP, und das Login-Rate-Limit gilt dann für alle Nutzer gemeinsam** |
| `auth.jwt_secret` | – | Pflicht für `serve` und `user create`, mindestens 32 Bytes |
| `auth.issuer` / `audience` | `imgsearch` / `imgsearch-web` | werden geschrieben und beim Prüfen verlangt |
| `auth.access_ttl` / `refresh_ttl` | `15m` / `168h` | |
| `auth.cookie_secure` | `true` | auf `false` nur für HTTP ohne TLS (lokal); sonst Secure-Cookie + HSTS |
| `auth.login_rate_per_min` | `10` | pro Client-IP für Login und Refresh; 0 = aus; Speicher je Instanz |
| `auth.bootstrap_email` / `bootstrap_password` | leer | legt beim Start von `serve` einen Admin an, falls noch kein Benutzer existiert |
| `worker.batch_size` / `batch_wait` / `concurrency` | `8` / `100ms` / `2` | Bilder pro Batch; Wartezeit auf weitere Jobs; parallele Batches |
| `worker.max_attempts` / `retry_delay` | `5` / `30s` | das Produkt ist die Ausfalltoleranz: Ist der Sidecar länger weg, wird der Job `failed` (`reindex` holt ihn nach) |
| `search.cache_size` / `cache_ttl` | `1024` / `10m` | Cache für Query-Embeddings; 0 = aus |
| `log.level` / `log.format` | `info` / `json` | auch `--log.level`, `--log.format` |

**Umbenannt gegenüber der ersten Version:** `DATABASE_URL`→`POSTGRES_URL`, `AMQP_URL`→`RABBITMQ_URL`,
`MAX_ATTEMPTS`→`WORKER_MAX_ATTEMPTS`, `RETRY_DELAY`→`WORKER_RETRY_DELAY`, `PRESIGN_TTL`→`S3_PRESIGN_TTL`,
`MAX_UPLOAD_BYTES`→`HTTP_MAX_UPLOAD_BYTES`; `ADMIN_TOKEN` entfällt (Rollen im JWT). Die Pfade `/images`, `/search` und
`/admin/*` heißen jetzt `/api/v1/…`.

## API (`/api/v1`)

Fehler haben immer die Form `{"error":{"code":"…","message":"…"}}` mit passendem Status. Das Frontend lokalisiert die
stabilen `code`-Werte. Geschützte Routen brauchen `Authorization: Bearer <access_token>`; anonyme Aufrufe unbekannter
Pfade unter `/api/v1` bekommen ebenfalls 401 (die Auth-Middleware greift für den ganzen Präfix).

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
| `GET /healthz` · `GET /readyz` | – | Liveness / Readiness (Datenbank) |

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
  des Benutzers beendet. Innerhalb von 10 s (zwei Tabs, die gleichzeitig refreshen) bekommt der Aufrufer nur ein
  Access-Token ohne neues Cookie.
* **Passwörter:** Argon2id (64 MiB, t=2, p=2; die Parameter stehen im Hash). Unbekannte E-Mails kosten dieselbe Zeit wie
  falsche Passwörter und liefern dieselbe Antwort.
* **Weitere Härtung:** Login-/Refresh-Rate-Limit pro IP, CSP ohne `unsafe-inline`/`unsafe-eval`, HSTS bei TLS, `nosniff`,
  `frame-ancestors 'none'`, Token-Antworten `no-store` und nie gzip-komprimiert, strenges JSON (unbekannte Felder werden
  abgelehnt), Upload-Typ wird am Inhalt erkannt (nicht am Client-Header).

## Frontend (`web/`)

Vue 3 + TypeScript + Vite, ohne UI-Framework, deutsch, hell/dunkel. Seiten: Anmeldung, Suche, Hochladen (mit
Statusverfolgung bis „indexiert“ oder „fehlgeschlagen“), Bibliothek (Paginierung), Administration. `npm run build`
schreibt nach `web/dist`; `web/embed.go` bettet das Ergebnis ein. `npm run dev:mock` startet ein Mock-Backend, das den
API-Vertrag nachbildet (nur für die Frontend-Entwicklung).

## Sidecar (Rust): gRPC und Batching

**gRPC** (Port 8082, `proto/embedder/v1/embedder.proto`): `GetInfo`, `EmbedImages(images[])`, `EmbedTexts(texts[])`.
Ergebnisse in Request-Reihenfolge, Vektoren L2-normalisiert. Pro Element gibt es entweder einen Vektor oder
`invalid_input` (nicht dekodierbares Bild, leerer Text), ein kaputtes Bild kippt also nicht das Batch.
Infrastrukturfehler schlagen den Aufruf mit Statuscode fehl (`INVALID_ARGUMENT`, `RESOURCE_EXHAUSTED`, `INTERNAL`).
Der Go-Client teilt große Batches nach Elementzahl und Byte-Budget auf. Der Go-Code in
`internal/infra/embedding/embedderpb` ist generiert und eingecheckt (`scripts/gen-proto.sh`); die Rust-Seite generiert
beim Build (`protoc` kommt über das Crate `protoc-bin-vendored`).

**Batching auf zwei Ebenen:**
1. *Worker:* bis zu `worker.batch_size` Jobs, parallele S3-Downloads, **ein** `EmbedImages`-Aufruf, **ein** Qdrant-Upsert,
   **ein** Status-`UPDATE`. Ack, Retry und Dead-Letter bleiben pro Job: Ein defektes Bild landet in der
   Dead-Letter-Queue, der Rest des Batches wird normal indexiert.
2. *Sidecar:* pro Modell ein Inferenz-Thread, der gleichzeitige Anfragen (mehrere Worker, Suchanfragen) zu **einem**
   ONNX-Lauf zusammenfasst (`MAX_BATCH_SIZE`, `BATCH_MAX_WAIT_MS`). Beim Start muss ein Zwei-Elemente-Batch dasselbe
   Ergebnis liefern wie der Einzelaufruf (Kosinus ≥ 0,999); sonst (z. B. Export mit fester Batch-Dimension) fällt der
   Sidecar auf Batch-Größe 1 zurück. `GET :8081/stats` zeigt, wie stark gebündelt wird.

HTTP-Port 8081: `/healthz`, `/info`, `/stats` und Einzel-Endpunkte zum Debuggen mit curl. Wichtige Variablen:
`MODEL_DIR`, `MODEL_NAME`, `VISION_MODEL_FILE`, `TEXT_MODEL_FILE`, `TOKENIZER_FILE`, `IMAGE_SIZE`, `IMAGE_MEAN`/`IMAGE_STD`,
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

## Tests

```bash
go vet ./... && go test -race ./...            # Unit-Tests; DB-/Queue-Tests werden ohne die Variablen übersprungen
# Integrationstests gegen echte Dienste (Entwicklungs-DB/-Broker! Die Queue-Tests löschen die Queues image.index*):
TEST_DATABASE_URL=postgres://app:app@127.0.0.1:5432/images TEST_AMQP_URL=amqp://guest:guest@127.0.0.1:5672/ go test -race ./...
cd embedder && ORT_DYLIB_PATH=/pfad/zu/libonnxruntime.so cargo test    # echte ONNX-Inferenz mit Mini-Modellen
cd web && npm run typecheck && npm run build
```

## Moderne Go-Features, die tatsächlich genutzt werden

Auf Go 1.27.1 geprüft: `errors.AsType` (Fehlerklassifizierung), `sync.WaitGroup.Go` (Worker, Tests, CLI),
`encoding/json/v2` (Echo-Serializer: strenge Dekodierung, `[]` statt `null`), `testing/synctest` (Cache-Tests mit
virtueller Zeit), Range-over-func-Iteratoren (`ImageRepo.IDs`, seitenweiser Reindex), `strings.SplitSeq`, `min`/`max`,
`for range n`. `go.mod` verlangt Go ≥ 1.27.

Performance-relevante Entscheidungen (**nicht gemessen**): gorm mit `SkipDefaultTransaction` und Prepared Statements,
Batch-Updates statt Einzelstatements, Keyset- statt Offset-Paginierung, Query-Embedding-Cache mit Singleflight,
Upload ohne `ReadAll` (der Multipart-Teil wird gesniffed, zurückgespult und gestreamt), Echo v5 mit vorkompilierter
Middleware-Kette, gRPC-Batching. gorm ist langsamer als rohes pgx; hier dominiert die Inferenz, und die Hot Paths sind
Einzelstatements.

## Was geprüft wurde, und was nicht

**Geprüft (lokal, ohne Docker):**
* Go: Unit-Tests aller Pakete mit `-race`; Integrationstests gegen echtes Postgres 16 (parallele Migration,
  Keyset-Paginierung mit Zeitstempel-Gleichstand, atomare Token-Rotation unter Nebenläufigkeit) und echtes RabbitMQ
  (Retry, Dead-Letter, Batches). Die Auth-Tests decken `alg=none`, falschen Algorithmus, Fremd-Secret, falschen
  Issuer/Audience, manipulierte Payload, Ablauf mit Toleranz, Reuse-Erkennung und das Grace-Fenster ab.
* Rust: Preprocessing, Tokenizer, ONNX-Inferenz mit synthetischen Modellen, Batching, gRPC.
* **Ende-zu-Ende mit dem echten Binary** gegen Postgres, RabbitMQ, MinIO und den Rust-Sidecar (synthetische Modelle):
  Login, Cookie-Attribute, Rotation, Wiederverwendung nach dem Grace-Fenster beendet alle Sitzungen, Rollenprüfung,
  `user create`, Upload, Indexierung, Suche, Logout.
* **Browser (Playwright/Chromium) gegen das echte Backend:** Weiterleitung nach `/login`, Fehlermeldung, Login, Upload mit
  Statusverfolgung inkl. defektem Bild, Suche, Bilder laden von der fremden S3-Origin unter strikter CSP, Bibliothek,
  Admin, Reload stellt die Sitzung wieder her, Logout; keine CSP-Verstöße, keine Konsolenfehler, keine fehlgeschlagenen
  Requests. Dabei zeigte das UI englische Server-Meldungen; es lokalisiert jetzt nach `code`.

**Nicht geprüft:**
* **Echtes SigLIP-2-Modell** (Hugging Face war nicht erreichbar): Dateinamen in `download-model.sh`, Ausgabenamen der
  Exporte und die Suchqualität sind ungetestet; die Mini-Modelle beweisen die Mechanik, nicht die Qualität. Auch das
  Preprocessing (Resize, Normalisierung, Tokenisierung) ist nicht gegen die Python-Referenz verglichen.
* **Echtes Qdrant:** nur gegen einen eigenen In-Memory-Fake (`internal/infra/qdrant/qdranttest`) getestet; die REST-Aufrufe
  stammen aus meinem Kenntnisstand.
* **Docker-Builds und `compose up`:** nur `docker compose config` sowie nachgestellte Teilschritte (Rust-Build,
  `npm ci && npm run build`, `go build`). Die Dockerfiles wurden nicht gebaut. GPU-Pfad ungetestet.
* **HTTPS** (Secure-Cookie, HSTS), Betrieb hinter einem Reverse-Proxy, mehrere API-Instanzen (das Rate-Limit ist pro
  Instanz), Last- und Dauerverhalten, **Durchsatz** (keine Benchmarks).
* Frontend nur in Chromium getestet (nicht Firefox/Safari); Drag-and-drop ist verdrahtet, aber nicht automatisiert getestet.

## Bekannte Grenzen

* **Alle angemeldeten Benutzer sehen alle Bilder** (der Besitzer wird gespeichert, aber nicht zur Filterung genutzt).
* **Access-Tokens sind bis zum Ablauf (15 min) nicht widerrufbar.** Ein deaktivierter Benutzer kann sofort nicht mehr
  refreshen und `/auth/me` nicht mehr nutzen, andere Routen akzeptieren sein Token aber noch bis zum Ablauf.
* Kein Passwort-Reset, keine E-Mail-Bestätigung, keine Benutzerverwaltung über API/UI (nur `imgsearch user create`), keine
  Kontosperre, nur das IP-Rate-Limit. HS256 mit einem Secret ohne Schlüsselrotation (`kid`); ein Secret-Wechsel macht alle
  Tokens ungültig.
* Der CSRF-Schutz des Refresh-Cookies beruht auf `SameSite=Strict`.
* Der gespeicherte Fehlergrund fehlgeschlagener Bilder ist technisch und englisch und für jeden Angemeldeten sichtbar.
* Kein Löschen von Bildern (der Vektor bleibt in Qdrant, wird in der Suche aber übersprungen); keine Thumbnails (das
  Raster lädt die Originale).
* Pro Modell eine ONNX-Session auf einem Inferenz-Thread; Bilder werden im Worker komplett im Speicher gehalten
  (Worst Case Batch-Größe × Concurrency × 50 MiB).
* gRPC zum Sidecar ist unverschlüsselt (internes Netz); Qdrant wird über REST angesprochen.
