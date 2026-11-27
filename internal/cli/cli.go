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

	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/logging"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"go.uber.org/zap"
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
	// cfgFlags collects the flags whose names are config keys (e.g. --log.level); viper lets them
	// override files and environment variables.
	cfgFlags *pflag.FlagSet
	rt       runtime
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
	c := &cli{version: version, cfgFlags: pflag.NewFlagSet("config", pflag.ContinueOnError)}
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
			cfg, err := config.Load(config.WithFile(c.configFile), config.WithFlags(c.cfgFlags))
			if err != nil {
				return err
			}
			log, err := logging.New(logging.WithLevel(cfg.Log.Level), logging.WithFormat(cfg.Log.Format))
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
	root.PersistentFlags().StringVar(&c.configFile, "config", "", "config file (yaml, json or toml); environment variables and flags take precedence")
	c.configFlag(root, "log.level", "info", "log level: debug, info, warn, error")
	c.configFlag(root, "log.format", "json", "log format: json or console")
	root.AddCommand(c.serveCmd(), c.workerCmd(), c.importCmd(), c.migrateCmd(), c.userCmd(), c.versionCmd())
	return root
}

// configFlag registers a flag named like a config key, so `--log.level=debug` overrides LOG_LEVEL and
// the config file. The default shown in --help is informational: viper only applies flags the user set.
func (c *cli) configFlag(cmd *cobra.Command, key, def, usage string) {
	persistent := cmd.Parent() == nil
	fs := cmd.Flags()
	if persistent {
		fs = cmd.PersistentFlags()
	}
	fs.String(key, def, usage)
	c.cfgFlags.AddFlag(fs.Lookup(key))
}

func (c *cli) versionCmd() *cobra.Command {
	return &cobra.Command{
		Use: "version", Short: "Print the version", Args: cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) { fmt.Fprintln(cmd.OutOrStdout(), c.version) },
	}
}
