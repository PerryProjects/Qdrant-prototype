# Bildsuche mit Go, Qdrant und Embedding-Sidecar (Prototyp)

Textsuche (Deutsch/Englisch) über Bilder: Bilder liegen auf S3, ihre Vektoren in Qdrant, Metadaten in Postgres.
Ein Rust-Sidecar berechnet Bild- und Text-Embeddings mit ONNX Runtime (Standard-Modell: SigLIP 2 Base).
Go und Sidecar sprechen **gRPC**; gebündelt wird auf zwei Ebenen (Worker-Batches und Micro-Batching im Sidecar, siehe unten).

```
 Upload ──► API (Go) ──► S3 (Original)         Suche: Text ──► API ──► Sidecar (Text → Vektor)
              │  └─────► Postgres (pending)                              │
              └────────► RabbitMQ ──► Worker (Go) ══gRPC, Batch══► Sidecar (Bilder → Vektoren)
                                         │                  Qdrant ◄─────┘ (Top-N IDs + Scores)
                                         └─► Qdrant (1 Upsert pro Batch: Vektor, image_id, model) + Postgres (indexed)
                                                           API: Zeilen aus Postgres + Presigned URLs
```
(`══gRPC══` zwischen Go und Sidecar, auch bei der Textsuche der API.)

| Pfad | Inhalt |
|---|---|
| `cmd/api` | HTTP-API: Upload, Suche, Detail, Admin, kleine Test-Oberfläche unter `/` |
| `cmd/worker` | Konsumiert Indexierungs-Jobs (S3 → Sidecar → Qdrant → Status) |
| `cmd/import` | Erst-Indexierung eines bestehenden S3-Bestands |
| `internal/` | `qdrant`, `storage` (S3), `db` (Postgres + Migrationen), `queue` (RabbitMQ), `embedding` (Sidecar-Client), `indexer`, `api`, `config` |
| `embedder/` | Rust-Sidecar (`tonic` gRPC, `axum` HTTP, `ort`, `tokenizers`) |
| `proto/` | gRPC-Schnittstelle Go ↔ Sidecar (`embedder/v1/embedder.proto`); der Go-Code in `internal/embedding/embedderpb` ist generiert und eingecheckt |
| `deploy/` | Dockerfiles und `compose.yaml` |
| `scripts/download-model.sh` | lädt die ONNX-Modelldateien nach `models/` |
| `scripts/gen-proto.sh` | erzeugt den Go-Code neu (nur nach Änderung der `.proto` nötig) |

## Schnellstart (Docker Compose)

```bash
cp deploy/.env.example deploy/.env      # Passwörter anpassen
scripts/download-model.sh               # Modell nach ./models (siehe Hinweis unten)
docker compose -f deploy/compose.yaml --env-file deploy/.env up --build
```

Danach: Test-Oberfläche auf <http://localhost:8080>, RabbitMQ-UI auf <http://localhost:15672>.
Der erste Start dauert, weil der Sidecar die Modelle lädt und die API darauf wartet.

Bestehenden S3-Bestand indexieren (legt Zeilen in Postgres an und stellt Jobs in die Queue; mehrfach ausführbar):

```bash
docker compose -f deploy/compose.yaml --env-file deploy/.env run --rm import -prefix photos/
```

Für ein echtes S3 setzt du `S3_ENDPOINT`, `S3_ACCESS_KEY`, `S3_SECRET_KEY`, `S3_BUCKET`, `S3_USE_SSL` und lässt den `minio`-Service weg (der ist nur für die lokale Entwicklung).

## API

```bash
# Upload (JPEG/PNG/WebP/GIF, max. 25 MB) -> 202, Indexierung läuft asynchron
curl -F file=@hund.jpg localhost:8080/images
# {"id":"…","queued":true,"status":"pending"}

curl 'localhost:8080/images/<id>'                       # Status (pending|indexed|failed) + Presigned URL
curl 'localhost:8080/search?q=Hund+am+Strand&limit=10'  # Treffer mit Score und Presigned URL

# Admin (benötigt ADMIN_TOKEN; ohne gesetzten Token sind die Endpunkte deaktiviert)
curl -H "Authorization: Bearer $ADMIN_TOKEN" localhost:8080/admin/stats
curl -X POST -H "Authorization: Bearer $ADMIN_TOKEN" 'localhost:8080/admin/reindex?scope=unindexed'  # pending + failed
curl -X POST -H "Authorization: Bearer $ADMIN_TOKEN" 'localhost:8080/admin/reindex?scope=all'        # alles neu (nach Modellwechsel)
```

`queued:false` beim Upload heißt: Bild und Zeile sind gespeichert, aber RabbitMQ war nicht erreichbar. `reindex?scope=unindexed` holt das nach.

## Sidecar (Rust): gRPC und Batching

**gRPC** (Port 8082, `proto/embedder/v1/embedder.proto`):

| RPC | |
|---|---|
| `GetInfo` | Modell, Dimension, Gerät, effektive Batch-Größen, Request-Limits |
| `EmbedImages(images[])` | Ergebnisse in Request-Reihenfolge, Vektoren L2-normalisiert |
| `EmbedTexts(texts[])` | wie oben |

Pro Element gibt es entweder einen Vektor oder `invalid_input` (nicht dekodierbares Bild, leerer Text). Ein kaputtes Bild kippt also nicht das ganze Batch. Infrastrukturfehler schlagen den ganzen Aufruf mit Statuscode fehl: `INVALID_ARGUMENT` (leer/zu viele Elemente), `RESOURCE_EXHAUSTED` (Sidecar überlastet), `INTERNAL`. Der Go-Client teilt große Batches selbst nach Elementzahl und Byte-Budget auf.

**Batching auf zwei Ebenen:**

1. *Worker:* holt bis zu `WORKER_BATCH_SIZE` Jobs aus RabbitMQ (oder weniger, wenn nach `WORKER_BATCH_WAIT` nichts nachkommt), lädt die Bilder parallel von S3, schickt sie in **einem** `EmbedImages`-Aufruf und schreibt die Vektoren in **einem** Qdrant-Upsert. Ack, Retry und Dead-Letter bleiben pro Job: Ein defektes Bild landet in der Dead-Letter-Queue, der Rest des Batches wird normal indexiert.
2. *Sidecar:* pro Modell ein Inferenz-Thread, der gleichzeitig eintreffende Anfragen (mehrere Worker, Suchanfragen der API) zu **einem** ONNX-Lauf zusammenfasst, bis `MAX_BATCH_SIZE` Elemente oder `BATCH_MAX_WAIT_MS` nach dem ersten Element. Die Bild-Decodierung läuft parallel auf mehreren Kernen.

Beim Start prüft der Sidecar je Modell, ob ein Zwei-Elemente-Batch dasselbe Ergebnis liefert wie der Einzelaufruf (Kosinus ≥ 0,999). Exporte mit fester Batch-Dimension 1 oder abweichenden Ergebnissen fallen automatisch auf Batch-Größe 1 zurück (Warnung im Log, sichtbar in `GetInfo` und `/info`).
Ob `MAX_BATCH_SIZE` und `WORKER_BATCH_SIZE` etwas bringen, hängt von Modell und Hardware ab (am meisten auf der GPU). `GET :8081/stats` zeigt `batches` und `items` je Modell (Ø Batch-Größe = items / batches).

**HTTP** (Port 8081): `/healthz`, `/info`, `/stats` sowie Einzel-Endpunkte zum Debuggen mit curl (`POST /embed/image` mit Bildbytes, `POST /embed/text` mit `{"text":"…"}`). Die Go-Services nutzen sie nicht.

Beim Start werden beide Modelle geladen und je einmal durchgerechnet. Der Sidecar bricht mit klarer Meldung ab, wenn Ein-/Ausgänge nicht passen oder Bild- und Text-Dimension verschieden sind.
Die Embedding-Ausgabe wird automatisch gewählt (`image_embeds`/`text_embeds`, sonst `pooler_output`, sonst erster Output); sie muss die Form `[Batch, D]` haben. Mit `IMAGE_OUTPUT`/`TEXT_OUTPUT` kannst du sie festlegen.

Wichtige Variablen: `MODEL_DIR`, `MODEL_NAME`, `VISION_MODEL_FILE`, `TEXT_MODEL_FILE`, `TOKENIZER_FILE`, `IMAGE_SIZE`, `IMAGE_MEAN`/`IMAGE_STD`, `TEXT_MAX_LEN`, `TEXT_LOWERCASE`, `PAD_TOKEN_ID`, `DEVICE` (`cpu`|`cuda`), `ORT_DYLIB_PATH` (Pfad zu `libonnxruntime.so`), `GRPC_ADDR` (`0.0.0.0:8082`), `LISTEN_ADDR` (`0.0.0.0:8081`), `MAX_BATCH_SIZE` (16; 1 = aus), `BATCH_MAX_WAIT_MS` (5), `MAX_REQUEST_ITEMS` (64), `MAX_REQUEST_BYTES` (128 MiB).

## Konfiguration Go-Services

| Variable | Default | |
|---|---|---|
| `DATABASE_URL`, `AMQP_URL`, `S3_ENDPOINT`, `S3_ACCESS_KEY`, `S3_SECRET_KEY` | – (Pflicht) | |
| `S3_BUCKET` / `S3_REGION` / `S3_USE_SSL` | `images` / `us-east-1` / `false` | |
| `S3_PUBLIC_ENDPOINT` | `S3_ENDPOINT` | Host, der in Presigned URLs steht, also der, den der **Client** erreicht |
| `QDRANT_URL` / `QDRANT_COLLECTION` / `QDRANT_API_KEY` | `http://localhost:6333` / `images` / – | |
| `EMBEDDER_ADDR` | `localhost:8082` | gRPC-Adresse des Sidecars (ersetzt das frühere `EMBEDDER_URL`) |
| `HTTP_ADDR` / `ADMIN_TOKEN` | `:8080` / leer (Admin aus) | |
| `PRESIGN_TTL` / `MAX_UPLOAD_BYTES` | `15m` / 25 MiB | |
| `WORKER_BATCH_SIZE` / `WORKER_BATCH_WAIT` | `8` / `100ms` | Bilder pro Batch; Wartezeit auf weitere Jobs nach dem ersten (bei Last füllen sich Batches ohne Wartezeit). Der Worker hält bis zu Batch-Größe × Concurrency Bilder im Speicher |
| `WORKER_CONCURRENCY` | `2` | Batches, die parallel verarbeitet werden (RabbitMQ-Prefetch = Batch-Größe × Concurrency) |
| `MAX_ATTEMPTS` / `RETRY_DELAY` | `5` / `30s` | Versuche pro Job und Pause dazwischen. Das Produkt ist die Ausfalltoleranz: Ist der Sidecar länger weg, wird der Job `failed`. `reindex?scope=unindexed` holt solche Bilder nach |

## Modellwechsel

Vektoren verschiedener Modelle sind nicht vergleichbar. Deshalb:

* Jeder Punkt in Qdrant trägt `model`; die Suche filtert immer auf das aktuelle Modell. Alte Vektoren tauchen nie in Ergebnissen auf.
* API und Worker lernen das Modell beim Start vom Sidecar. Liefert der Sidecar später ein anderes, antwortet die Suche mit 503, und der Worker schreibt nichts.
* Hat das neue Modell eine andere Vektorgröße, weigert sich der Start (Collection-Prüfung). Setze dann einen neuen `QDRANT_COLLECTION`.
* Ablauf: neuen Sidecar starten → API und Worker neu starten → `POST /admin/reindex?scope=all`. Bis dahin liefert die Suche keine Treffer.

## Entwicklung und Tests

```bash
go vet ./... && go test ./...                    # Unit-Tests (Fakes für Qdrant, Sidecar, DB, Queue)

# Integrationstests gegen echte Dienste (Entwicklungs-Broker/-DB verwenden! Die Queue-Tests löschen
# die Queues image.index*, die DB-Tests legen kurzlebige Schemas an):
TEST_DATABASE_URL=postgres://app:app@127.0.0.1:5432/images \
TEST_AMQP_URL=amqp://guest:guest@127.0.0.1:5672/ go test ./internal/db/... ./internal/queue/...

cd embedder
cargo test                                       # Preprocessing/Tokenizer
ORT_DYLIB_PATH=/pfad/zu/libonnxruntime.so cargo test   # zusätzlich: echte ONNX-Inferenz, Batching und gRPC mit Mini-Modellen
```

`embedder/tests/fixtures/make_fixtures.py` erzeugt die Mini-ONNX-Modelle (nur Schnittstellen-Attrappen, keine echten Embeddings).
Die Bibliothek `libonnxruntime.so` bekommst du z. B. aus dem PyPI-Paket `onnxruntime` (`…/onnxruntime/capi/`).
Nach Änderungen an `proto/embedder/v1/embedder.proto`: `scripts/gen-proto.sh` (Go; braucht `protoc`, `protoc-gen-go`, `protoc-gen-go-grpc`). Die Rust-Seite generiert beim Build selbst und bringt ihr `protoc` über das Crate `protoc-bin-vendored` mit.

## Was geprüft wurde, und was nicht

**Geprüft (lokal, ohne Docker):**
* Go: Unit-Tests für alle Pakete; Integrationstests gegen echtes Postgres 16 (Migrationen auch parallel, Paging, Status) und echtes RabbitMQ (Retry mit Verzögerung, Dead-Letter, Attempt-Zählung, kaputte Nachrichten, Batch-Bildung, gemischte Ergebnisse innerhalb eines Batches, Teil-Batch nach `BATCH_WAIT`).
* gRPC: Go-Client gegen einen Go-Fake-Server (Statuscodes, Fehler pro Element, Reihenfolge, Aufteilen großer Batches, Modellwechsel im Batch) und Rust-Server mit generiertem Rust-Client (Batch mit Teilfehlern, Request-Limits).
* Rust: Preprocessing, Tokenizer-Padding/Truncation, ONNX-Inferenz mit synthetischen Mini-Modellen (inkl. `attention_mask`), Batch == Einzelergebnis, nachweisliches Zusammenfassen nebenläufiger Anfragen, Fallback bei fester Batch-Dimension.
* Ende-zu-Ende mit echten Prozessen über gRPC: Rust-Sidecar (Mini-Modelle) + Go-API + Worker + Import + Postgres + RabbitMQ + MinIO. Upload, Suche (Ranking und Scores gegen unabhängige Cosinus-Rechnung bestätigt), Presigned URL, defektes Bild → `failed` + Dead-Letter, Massenimport von 60 Bildern (8 Worker-Batches, 57 Bilder in 8 ONNX-Läufen, 57 + 4 Punkte in Qdrant, 3 defekte korrekt `failed`), Sidecar-Ausfall mit Wiederverbindung und Nachholen per Reindex, Modellwechsel.
* Die Rust-Stufe des Dockerfiles wurde nachgestellt (Verzeichnisstruktur mit `proto/`, Dependency-Layer mit Stub, dann echter Build mit `--locked`).

**Nicht geprüft:**
* **Echtes SigLIP-2-Modell.** Hugging Face war aus der Entwicklungsumgebung nicht erreichbar. Weder Dateinamen in `download-model.sh` noch die Ausgabenamen der echten ONNX-Exporte noch die Retrieval-Qualität sind getestet. Die Mini-Modelle beweisen die Mechanik, nicht die Qualität. Ob die echten Exporte eine dynamische Batch-Dimension haben, zeigt sich beim Start (`max_image_batch`/`max_text_batch` in `/info`); sonst läuft der Sidecar korrekt, aber ohne Batching.
* **Durchsatz.** Es gibt keine Messung mit echten Modellen oder GPU. Dass Batching hilft, ist die übliche Erwartung bei ONNX Runtime, hier aber nicht gemessen. Die Standardwerte (`16`, `8`) sind Schätzungen. Miss mit `/stats` und echten Bildern, bevor du sie anfasst.
* **Preprocessing-Parität.** Bild-Resize (Bilinear über die `image`-Crate) und Tokenisierung folgen meiner Kenntnis des SigLIP-Preprocessings (Resize auf Zielgröße ohne Crop, Mittelwert/Std 0,5, Kleinschreibung, Länge 64). Abweichungen zu PIL/Transformers sind möglich und senken die Qualität unbemerkt. Vergleiche vor dem Produktiveinsatz einige Embeddings mit der Python-Referenz (Kosinus-Ähnlichkeit sollte nahe 1 liegen).
* **Echtes Qdrant.** Qdrant war nicht startbar (kein Docker-Daemon, Download gesperrt). Die REST-Aufrufe (Query-API `POST /points/query`, Collection-Anlage, Payload-Index, Batch-Upsert) sind aus meinem Kenntnisstand geschrieben und nur gegen einen eigenen In-Memory-Fake (`internal/qdrant/qdranttest`) getestet. Das ist der wahrscheinlichste Ort für kleine Abweichungen. Bei einem Fehler im ersten Lauf ist die Fehlermeldung des Servers im Log.
* **Docker-Builds und `compose up`.** Nur `docker compose config` (statische Validierung), Existenz der verwendeten Image-Tags und die nachgestellte Rust-Build-Stufe wurden geprüft. Die Dockerfiles wurden nicht gebaut. Der GPU-Pfad (`--features cuda`, `onnxruntime-gpu`) ist komplett ungetestet.
* gRPC über echte Container-Netze (Namensauflösung, Healthchecks), Last- und Dauerverhalten, Reconnects bei RabbitMQ-Verlust im Worker (der Worker beendet sich, Compose startet ihn neu). gRPC läuft unverschlüsselt (internes Netz); für andere Umgebungen TLS oder ein Service Mesh davorsetzen.

## Bekannte Grenzen des Prototyps

* **Keine Authentifizierung** auf Upload und Suche (nur `/admin/*` hat ein Bearer-Token). Vor der Veröffentlichung nachrüsten.
* Kein Löschen von Bildern. Ein gelöschter Postgres-Eintrag wird in der Suche zwar übersprungen, der Vektor bleibt aber in Qdrant.
* Pro Modell eine ONNX-Session auf einem Inferenz-Thread: Läufe sind seriell, innerhalb eines Laufs wird gebündelt. Mehr Parallelität bräuchte mehrere Sessions oder Sidecars.
* Bilder werden für Upload und Indexierung komplett im Speicher gehalten (Limit 25 MiB beim Upload, 50 MiB pro Bild im Worker; im Worst Case also Batch-Größe × Concurrency × 50 MiB).
* Qdrant wird weiter über REST angesprochen (gRPC gibt es nur zwischen Go und Sidecar). Batch-Upserts sind schon drin; ein Qdrant-gRPC-Client wäre erst bei sehr großen Beständen ein Thema.
* `RETRY_DELAY` gilt pro Nachricht; die Verzögerung ist konstant (kein Backoff).
* Alpha-Kanäle werden beim Dekodieren verworfen (wie `convert("RGB")` in PIL): Es zählen die gespeicherten Farbwerte transparenter Pixel, nicht ein Hintergrund. Bei PNGs mit viel Transparenz kann das die Embeddings verfälschen (nicht untersucht).
* `go.mod` verlangt Go ≥ 1.26 (durch neue `golang.org/x/*`-Versionen).
