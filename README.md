# Bildsuche mit Go, Qdrant und Embedding-Sidecar (Prototyp)

Textsuche (Deutsch/Englisch) über Bilder: Bilder liegen auf S3, ihre Vektoren in Qdrant, Metadaten in Postgres.
Ein Rust-Sidecar berechnet Bild- und Text-Embeddings mit ONNX Runtime (Standard-Modell: SigLIP 2 Base).

```
 Upload ──► API (Go) ──► S3 (Original)         Suche: Text ──► API ──► Sidecar (Text → Vektor)
              │  └─────► Postgres (pending)                              │
              └────────► RabbitMQ ──► Worker (Go) ──► Sidecar (Bild → Vektor)
                                         │                  Qdrant ◄─────┘ (Top-N IDs + Scores)
                                         └─► Qdrant (Vektor, image_id, model) + Postgres (indexed)
                                                           API: Zeilen aus Postgres + Presigned URLs
```

| Pfad | Inhalt |
|---|---|
| `cmd/api` | HTTP-API: Upload, Suche, Detail, Admin, kleine Test-Oberfläche unter `/` |
| `cmd/worker` | Konsumiert Indexierungs-Jobs (S3 → Sidecar → Qdrant → Status) |
| `cmd/import` | Erst-Indexierung eines bestehenden S3-Bestands |
| `internal/` | `qdrant`, `storage` (S3), `db` (Postgres + Migrationen), `queue` (RabbitMQ), `embedding` (Sidecar-Client), `indexer`, `api`, `config` |
| `embedder/` | Rust-Sidecar (`axum`, `ort`, `tokenizers`) |
| `deploy/` | Dockerfiles und `compose.yaml` |
| `scripts/download-model.sh` | lädt die ONNX-Modelldateien nach `models/` |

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

## Sidecar (Rust)

| Endpunkt | |
|---|---|
| `GET /info` | `{model, dim, device, image_size, text_max_len}` |
| `POST /embed/image` | Body = Bildbytes → `{model, dim, embedding}` (L2-normalisiert); `422` bei nicht dekodierbarem Bild |
| `POST /embed/text` | `{"text": "…"}` → wie oben |

Beim Start werden beide Modelle geladen und je einmal durchgerechnet. Der Sidecar bricht mit klarer Meldung ab, wenn Ein-/Ausgänge nicht passen oder Bild- und Text-Dimension verschieden sind.
Die Embedding-Ausgabe wird automatisch gewählt (`image_embeds`/`text_embeds`, sonst `pooler_output`, sonst erster Output); sie muss die Form `[1, D]` haben. Mit `IMAGE_OUTPUT`/`TEXT_OUTPUT` kannst du sie festlegen.

Wichtige Variablen: `MODEL_DIR`, `MODEL_NAME`, `VISION_MODEL_FILE`, `TEXT_MODEL_FILE`, `TOKENIZER_FILE`, `IMAGE_SIZE`, `IMAGE_MEAN`/`IMAGE_STD`, `TEXT_MAX_LEN`, `TEXT_LOWERCASE`, `PAD_TOKEN_ID`, `DEVICE` (`cpu`|`cuda`), `ORT_DYLIB_PATH` (Pfad zu `libonnxruntime.so`).

## Konfiguration Go-Services

| Variable | Default | |
|---|---|---|
| `DATABASE_URL`, `AMQP_URL`, `S3_ENDPOINT`, `S3_ACCESS_KEY`, `S3_SECRET_KEY` | – (Pflicht) | |
| `S3_BUCKET` / `S3_REGION` / `S3_USE_SSL` | `images` / `us-east-1` / `false` | |
| `S3_PUBLIC_ENDPOINT` | `S3_ENDPOINT` | Host, der in Presigned URLs steht, also der, den der **Client** erreicht |
| `QDRANT_URL` / `QDRANT_COLLECTION` / `QDRANT_API_KEY` | `http://localhost:6333` / `images` / – | |
| `EMBEDDER_URL` | `http://localhost:8081` | |
| `HTTP_ADDR` / `ADMIN_TOKEN` | `:8080` / leer (Admin aus) | |
| `PRESIGN_TTL` / `MAX_UPLOAD_BYTES` | `15m` / 25 MiB | |
| `WORKER_CONCURRENCY` / `MAX_ATTEMPTS` / `RETRY_DELAY` | `4` / `5` / `30s` | nur der Worker nutzt die beiden letzten |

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
ORT_DYLIB_PATH=/pfad/zu/libonnxruntime.so cargo test --test engine   # echte ONNX-Inferenz mit Mini-Modellen
```

`embedder/tests/fixtures/make_fixtures.py` erzeugt die Mini-ONNX-Modelle (nur Schnittstellen-Attrappen, keine echten Embeddings).
Die Bibliothek `libonnxruntime.so` bekommst du z. B. aus dem PyPI-Paket `onnxruntime` (`…/onnxruntime/capi/`).

## Was geprüft wurde, und was nicht

**Geprüft (lokal, ohne Docker):**
* Go: Unit-Tests für alle Pakete; Integrationstests gegen echtes Postgres 16 (Migrationen auch parallel, Paging, Status) und echtes RabbitMQ (Retry mit Verzögerung, Dead-Letter, Attempt-Zählung, kaputte Nachrichten).
* Rust: Preprocessing, Tokenizer-Padding/Truncation, ONNX-Inferenz mit synthetischen Mini-Modellen (inkl. `attention_mask`-Variante und Output-Auswahl).
* Ende-zu-Ende mit echten Prozessen: Rust-Sidecar (Mini-Modelle) + Go-API + Worker + Import + Postgres + RabbitMQ + MinIO. Upload, Indexierung, Suche (Ranking und Scores gegen eine unabhängige Cosinus-Rechnung bestätigt), Presigned URL (Original identisch, manipulierte URL → 403), defektes Bild → `failed` + Dead-Letter, Sidecar-Ausfall → Retry und späterer Erfolg, Import (idempotent), Modellwechsel mit Reindex.

**Nicht geprüft:**
* **Echtes SigLIP-2-Modell.** Hugging Face war aus der Entwicklungsumgebung nicht erreichbar. Weder Dateinamen in `download-model.sh` noch die Ausgabenamen der echten ONNX-Exporte noch die Retrieval-Qualität sind getestet. Die Mini-Modelle beweisen die Mechanik, nicht die Qualität.
* **Preprocessing-Parität.** Bild-Resize (Bilinear über die `image`-Crate) und Tokenisierung folgen meiner Kenntnis des SigLIP-Preprocessings (Resize auf Zielgröße ohne Crop, Mittelwert/Std 0,5, Kleinschreibung, Länge 64). Abweichungen zu PIL/Transformers sind möglich und senken die Qualität unbemerkt. Vergleiche vor dem Produktiveinsatz einige Embeddings mit der Python-Referenz (Kosinus-Ähnlichkeit sollte nahe 1 liegen).
* **Echtes Qdrant.** Qdrant war nicht startbar (kein Docker-Daemon, Download gesperrt). Die REST-Aufrufe (Query-API `POST /points/query`, Collection-Anlage, Payload-Index, Upsert) sind aus meinem Kenntnisstand geschrieben und nur gegen einen eigenen In-Memory-Fake (`internal/qdrant/qdranttest`) getestet. Das ist der wahrscheinlichste Ort für kleine Abweichungen. Bei einem Fehler im ersten Lauf ist die Fehlermeldung des Servers im Log.
* **Docker-Builds und `compose up`.** Nur `docker compose config` (statische Validierung) und Existenz der verwendeten Image-Tags wurden geprüft. Die Dockerfiles wurden nicht gebaut. Der GPU-Pfad (`--features cuda`, `onnxruntime-gpu`) ist komplett ungetestet.
* Last- und Dauerverhalten, Reconnects bei RabbitMQ-Verlust im Worker (der Worker beendet sich, Compose startet ihn neu).

## Bekannte Grenzen des Prototyps

* **Keine Authentifizierung** auf Upload und Suche (nur `/admin/*` hat ein Bearer-Token). Vor der Veröffentlichung nachrüsten.
* Kein Löschen von Bildern. Ein gelöschter Postgres-Eintrag wird in der Suche zwar übersprungen, der Vektor bleibt aber in Qdrant.
* Pro Modell eine ONNX-Session hinter einem Mutex, also Inferenz seriell, ohne Batching. Reicht für den Start; bei hohem Durchsatz Batching oder mehrere Sidecars.
* Bilder werden für Upload und Indexierung komplett im Speicher gehalten (Limit 25 MiB bzw. 50 MiB im Worker).
* Qdrant wird über REST angesprochen (kein gRPC). Für sehr große Bestände ist der gRPC-Client mit Batch-Upserts effizienter.
* `RETRY_DELAY` gilt pro Nachricht; die Verzögerung ist konstant (kein Backoff).
* Alpha-Kanäle werden beim Dekodieren verworfen (wie `convert("RGB")` in PIL): Es zählen die gespeicherten Farbwerte transparenter Pixel, nicht ein Hintergrund. Bei PNGs mit viel Transparenz kann das die Embeddings verfälschen (nicht untersucht).
* `go.mod` verlangt Go ≥ 1.26 (durch neue `golang.org/x/*`-Versionen).
