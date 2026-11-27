// Command import registers existing S3 objects in Postgres and enqueues them for indexing
// (initial indexing of an existing image stock). Idempotent: re-running skips already indexed
// images and re-enqueues the rest.
//
//	import -prefix photos/
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"path"
	"strings"
	"syscall"

	"github.com/google/uuid"
	"github.com/perryprojects/qdrant-prototype/internal/app"
	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/db"
	"github.com/perryprojects/qdrant-prototype/internal/queue"
	"github.com/perryprojects/qdrant-prototype/internal/storage"
)

var imageExt = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".webp": "image/webp", ".gif": "image/gif",
}

func main() {
	app.InitLogging()
	prefix := flag.String("prefix", "", "only import objects whose key starts with this prefix")
	flag.Parse()
	if err := run(*prefix); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(prefix string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	deps, err := app.Connect(ctx, cfg)
	if err != nil {
		return err
	}
	defer deps.DB.Close()
	defer deps.Embedder.Close()
	pub, err := queue.NewPublisher(cfg.AMQPURL)
	if err != nil {
		return err
	}
	defer pub.Close()

	var seen, registered, enqueued, skipped int
	err = deps.Store.List(ctx, prefix, func(o storage.Object) error {
		seen++
		ctype := imageExt[strings.ToLower(path.Ext(o.Key))]
		if ctype == "" {
			skipped++ // not a supported image type
			return nil
		}
		img, err := deps.DB.UpsertByKey(ctx, db.Image{
			ID: uuid.New(), S3Key: o.Key, Filename: path.Base(o.Key),
			ContentType: ctype, SizeBytes: o.Size,
		})
		if err != nil {
			return err
		}
		registered++
		if img.Status == db.StatusIndexed && img.Model == deps.Model {
			return nil
		}
		if err := pub.Enqueue(ctx, queue.Job{ImageID: img.ID.String()}); err != nil {
			return err
		}
		enqueued++
		return nil
	})
	slog.Info("import finished", "objects_seen", seen, "registered", registered, "enqueued", enqueued, "skipped_non_image", skipped)
	return err
}
