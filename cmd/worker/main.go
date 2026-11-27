// Command worker consumes indexing jobs from RabbitMQ.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/perryprojects/qdrant-prototype/internal/app"
	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/indexer"
	"github.com/perryprojects/qdrant-prototype/internal/queue"
)

func main() {
	app.InitLogging()
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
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

	ix := &indexer.Indexer{
		Repo: deps.DB, Blobs: deps.Store, Embedder: deps.Embedder, Vectors: deps.Qdrant,
		Model: deps.Model, MaxAttempts: cfg.MaxAttempts,
	}
	slog.Info("worker started", "concurrency", cfg.WorkerConcurrency, "max_attempts", cfg.MaxAttempts)
	return queue.Consume(ctx, cfg.AMQPURL, cfg.WorkerConcurrency, cfg.RetryDelay, ix.Handle)
}
