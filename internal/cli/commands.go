package cli

import (
	"bufio"
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"net"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/perryprojects/qdrant-prototype/internal/app"
	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/rabbitmq"
	"github.com/perryprojects/qdrant-prototype/internal/infra/s3"
	"github.com/perryprojects/qdrant-prototype/web"
	"github.com/spf13/cobra"
)

const (
	needWorker = config.NeedPostgres | config.NeedS3 | config.NeedQdrant | config.NeedEmbedder | config.NeedRabbitMQ
	needServe  = needWorker | config.NeedAuth | config.NeedHTTP
	needImport = config.NeedPostgres | config.NeedS3 | config.NeedRabbitMQ
)

func (c *cli) serveCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "serve", Short: "Run the HTTP API and the web frontend", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, log := c.rt.cfg, c.rt.log
			if err := cfg.Validate(needServe); err != nil {
				return err
			}
			ctx := cmd.Context()
			ct, err := app.New(ctx, cfg, log, app.WithPostgres(), app.WithBlobStore(), app.WithEmbedder(), app.WithPublisher())
			if err != nil {
				return err
			}
			defer ct.Close()

			if cfg.Auth.BootstrapEmail != "" {
				authSvc, err := ct.Auth()
				if err != nil {
					return err
				}
				created, err := authSvc.Bootstrap(ctx, cfg.Auth.BootstrapEmail, cfg.Auth.BootstrapPassword)
				if err != nil {
					return fmt.Errorf("bootstrapping the admin user: %w", err)
				}
				if created {
					log.Infow("created the initial admin user", "email", domain.NormalizeEmail(cfg.Auth.BootstrapEmail))
				}
			}

			srv, err := ct.RESTServer(web.Dist())
			if err != nil {
				return err
			}
			var wg sync.WaitGroup
			wg.Go(func() { c.purgeExpiredTokens(ctx, ct) })
			defer wg.Wait()

			return srv.Serve(ctx, cfg.HTTP.Addr, func(a net.Addr) { log.Infow("api listening", "addr", a.String(), "model", ct.Model) })
		},
	}
	c.configFlag(cmd, "http.addr", "127.0.0.1:8080", "listen address of the HTTP server")
	return cmd
}

// purgeExpiredTokens removes expired refresh tokens once an hour.
func (c *cli) purgeExpiredTokens(ctx context.Context, ct *app.Container) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n, err := ct.Store.RefreshTokens().DeleteExpired(ctx, time.Now())
			if err != nil {
				c.rt.log.Warnw("purging expired refresh tokens failed", "err", err)
			} else if n > 0 {
				c.rt.log.Infow("purged expired refresh tokens", "count", n)
			}
		}
	}
}

func (c *cli) workerCmd() *cobra.Command {
	return &cobra.Command{
		Use: "worker", Short: "Run the indexing worker (consumes RabbitMQ jobs)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, log := c.rt.cfg, c.rt.log
			if err := cfg.Validate(needWorker); err != nil {
				return err
			}
			ctx := cmd.Context()
			ct, err := app.New(ctx, cfg, log, app.WithPostgres(), app.WithBlobStore(), app.WithEmbedder())
			if err != nil {
				return err
			}
			defer ct.Close()
			w := cfg.Worker
			log.Infow("worker started", "batch_size", w.BatchSize, "batch_wait", w.BatchWait.String(), "concurrency", w.Concurrency, "max_attempts", w.MaxAttempts)
			return rabbitmq.Consume(ctx, cfg.RabbitMQ.URL, rabbitmq.Deps{Log: log}, ct.Indexer().HandleBatch,
				rabbitmq.WithBatchSize(w.BatchSize), rabbitmq.WithBatchWait(w.BatchWait),
				rabbitmq.WithConcurrency(w.Concurrency), rabbitmq.WithRetryDelay(w.RetryDelay))
		},
	}
}

var imageExt = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".webp": "image/webp", ".gif": "image/gif",
}

func (c *cli) importCmd() *cobra.Command {
	var prefix string
	cmd := &cobra.Command{
		Use:   "import",
		Short: "Register existing S3 objects and enqueue them for indexing (idempotent)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, log := c.rt.cfg, c.rt.log
			if err := cfg.Validate(needImport); err != nil {
				return err
			}
			ctx := cmd.Context()
			ct, err := app.New(ctx, cfg, log, app.WithPostgres(), app.WithBlobStore(), app.WithPublisher())
			if err != nil {
				return err
			}
			defer ct.Close()

			repo := ct.Store.Images()
			var seen, registered, enqueued, skipped int
			err = ct.Blobs.List(ctx, prefix, func(o s3.Object) error {
				seen++
				ctype := imageExt[strings.ToLower(path.Ext(o.Key))]
				if ctype == "" {
					skipped++ // not a supported image type
					return nil
				}
				img, err := repo.UpsertByKey(ctx, domain.Image{
					ID: uuid.New(), S3Key: o.Key, Filename: path.Base(o.Key), ContentType: ctype, SizeBytes: o.Size,
				})
				if err != nil {
					return err
				}
				registered++
				if img.Status == domain.StatusIndexed {
					return nil
				}
				if err := ct.Publisher.EnqueueImage(ctx, img.ID, false); err != nil {
					return err
				}
				enqueued++
				return nil
			})
			log.Infow("import finished", "objects_seen", seen, "registered", registered, "enqueued", enqueued, "skipped_non_image", skipped)
			return err
		},
	}
	cmd.Flags().StringVar(&prefix, "prefix", "", "only import objects whose key starts with this prefix")
	return cmd
}

func (c *cli) migrateCmd() *cobra.Command {
	return &cobra.Command{
		Use: "migrate", Short: "Apply pending database migrations and exit", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := c.rt.cfg.Validate(config.NeedPostgres); err != nil {
				return err
			}
			ct, err := app.New(cmd.Context(), c.rt.cfg, c.rt.log, app.WithPostgres()) // opening applies the migrations
			if err != nil {
				return err
			}
			ct.Close()
			c.rt.log.Infow("database is up to date")
			return nil
		},
	}
}

func (c *cli) userCmd() *cobra.Command {
	user := &cobra.Command{Use: "user", Short: "Manage user accounts"}
	var email, role string
	var passwordStdin bool
	create := &cobra.Command{
		Use: "create", Short: "Create a user (prints a generated password unless --password-stdin is used)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := c.rt.cfg.Validate(config.NeedPostgres | config.NeedAuth); err != nil {
				return err
			}
			password := ""
			generated := false
			if passwordStdin {
				line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
				if err != nil && line == "" {
					return fmt.Errorf("reading the password from stdin: %w", err)
				}
				password = strings.TrimRight(line, "\r\n")
			} else {
				var err error
				if password, err = randomPassword(20); err != nil {
					return err
				}
				generated = true
			}
			ct, err := app.New(cmd.Context(), c.rt.cfg, c.rt.log, app.WithPostgres())
			if err != nil {
				return err
			}
			defer ct.Close()
			authSvc, err := ct.Auth()
			if err != nil {
				return err
			}
			u, err := authSvc.CreateUser(cmd.Context(), email, password, domain.Role(role))
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "created %s (%s)\n", u.Email, u.Role)
			if generated {
				fmt.Fprintf(cmd.OutOrStdout(), "password: %s\n", password)
			}
			return nil
		},
	}
	create.Flags().StringVar(&email, "email", "", "e-mail address (required)")
	create.Flags().StringVar(&role, "role", string(domain.RoleUser), "role: user or admin")
	create.Flags().BoolVar(&passwordStdin, "password-stdin", false, "read the password from the first line of stdin")
	_ = create.MarkFlagRequired("email")
	user.AddCommand(create)
	return user
}

func randomPassword(n int) (string, error) {
	const alphabet = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, n)
	for i := range b {
		idx, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", err
		}
		b[i] = alphabet[idx.Int64()]
	}
	return string(b), nil
}
