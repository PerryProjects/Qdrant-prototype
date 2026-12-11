// Package cli defines the command-line interface with cobra. Configuration comes from viper (see
// internal/config); the commands only decide which backends they need.
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	"go.uber.org/zap"

	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/logging"
)

// runtime is what the commands share after the root command resolved configuration and logging.
type runtime struct {
	cfg *config.Config
	log *zap.SugaredLogger
}

// cli is the state of one command tree (no package-level variables).
type cli struct {
	version    string
	configFile string
	rt         runtime
}

// Execute runs the CLI and returns the process exit code. SIGINT/SIGTERM cancel the context the
// commands run with, which triggers their graceful shutdown.
func Execute(version string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	root := NewRoot(version)
	if err := root.ExecuteContext(ctx); err != nil {
		msg := err.Error()
		if de, ok := errors.AsType[*domain.Error](err); ok {
			msg = de.Message // the cause (e.g. SQL details) stays out of the terminal output
		}
		fmt.Fprintln(os.Stderr, "error:", msg)
		return 1
	}
	return 0
}

// NewRoot builds the command tree.
func NewRoot(version string) *cobra.Command {
	c := &cli{version: version}
	root := &cobra.Command{
		Use:           "imgsearch",
		Short:         "Text search over images (Go API, indexing worker, embedding sidecar client)",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			switch cmd.Name() {
			case "version", "help", "completion", "__complete":
				return nil
			}
			cfg, err := config.Load(c.configFile)
			if err != nil {
				return err
			}
			log, err := logging.New(logging.Options{Level: cfg.Log.Level, Format: cfg.Log.Format})
			if err != nil {
				return err
			}
			c.rt = runtime{cfg: cfg, log: log}
			return nil
		},
		PersistentPostRun: func(*cobra.Command, []string) {
			if c.rt.log != nil { // not set for commands that need no configuration (version, help)
				_ = c.rt.log.Sync()
			}
		},
	}
	root.PersistentFlags().
		StringVar(&c.configFile, "config", "", "config file (yaml, json or toml); environment variables take precedence")
	root.AddCommand(
		c.serveCmd(),
		c.workerCmd(),
		c.importCmd(),
		c.templatesCmd(),
		c.mcpCmd(),
		c.userCmd(),
		c.versionCmd(),
	)
	return root
}

func (c *cli) versionCmd() *cobra.Command {
	return &cobra.Command{
		Use: "version", Short: "Print the version", Args: cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) { fmt.Fprintln(cmd.OutOrStdout(), c.version) },
	}
}
