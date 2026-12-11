package cli

import (
	"errors"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/spf13/cobra"

	"github.com/perryprojects/qdrant-prototype/internal/app"
	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/crawl"
	"github.com/perryprojects/qdrant-prototype/internal/transport/mcp"
)

const (
	needTemplateIndex = config.NeedPostgres | config.NeedS3 | config.NeedQdrant | config.NeedEmbedder
	importBatch       = 500
	// Measured on the 18,742 crawled e-mails (README, "E-mail templates"): from 0.95 on, pairs are the same e-mail or
	// a variant of it; 30 groups give recognisable topics.
	defaultGroups       = 30
	defaultDuplicateMin = 0.95
)

func (c *cli) templatesCmd() *cobra.Command {
	root := &cobra.Command{Use: "templates", Short: "Manage the e-mail template library"}

	var from string
	var names []string
	importCmd := &cobra.Command{
		Use:   "import",
		Short: "Copy the e-mail templates of a crawl database (idempotent; personal data stays behind)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := c.rt.cfg.Validate(config.NeedPostgres); err != nil {
				return err
			}
			ctx := cmd.Context()
			src, err := crawl.Open(from, names)
			if err != nil {
				return err
			}
			defer src.Close()
			ct, err := app.New(ctx, c.rt.cfg, c.rt.log, config.NeedPostgres)
			if err != nil {
				return err
			}
			defer ct.Close()
			repo, total := ct.Store.Templates(), 0
			err = src.Each(ctx, importBatch, func(batch []domain.EmailTemplate) error {
				total += len(batch)
				return repo.Upsert(ctx, batch)
			})
			c.rt.log.Infow("template import finished", "templates", total)
			return err
		},
	}
	importCmd.Flags().StringVar(&from, "from", "", "connection URL of the crawl database (required)")
	_ = importCmd.MarkFlagRequired("from")
	importCmd.Flags().StringSliceVar(&names, "mask-name", nil,
		"a name to replace by [name] everywhere, e.g. a recipient of the crawled e-mails (repeatable)")

	var all bool
	indexCmd := &cobra.Command{
		Use:   "index",
		Short: "Compute the vectors of the templates (copies their screenshots into the object store)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := c.rt.cfg.Validate(needTemplateIndex); err != nil {
				return err
			}
			ctx := cmd.Context()
			ct, err := app.New(ctx, c.rt.cfg, c.rt.log, config.NeedPostgres|config.NeedS3|config.NeedEmbedder)
			if err != nil {
				return err
			}
			defer ct.Close()
			if ct.DocModel == "" {
				return errors.New("the embedding sidecar has no document model (set DOC_MODEL_DIR there)")
			}
			indexed, failed, err := ct.TemplateIndexer().Index(ctx, all)
			fmt.Fprintf(cmd.OutOrStdout(), "indexed %d, failed %d\n", indexed, failed)
			return err
		},
	}
	indexCmd.Flags().BoolVar(&all, "all", false, "index every template again, not only new and failed ones")

	var groups int
	var duplicateMin float32
	analyseCmd := &cobra.Command{
		Use:   "analyse",
		Short: "Find near-duplicate templates and group similar ones (replaces the last analysis)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := c.rt.cfg.Validate(config.NeedPostgres | config.NeedQdrant | config.NeedEmbedder); err != nil {
				return err
			}
			ctx := cmd.Context()
			ct, err := app.New(ctx, c.rt.cfg, c.rt.log, config.NeedPostgres|config.NeedEmbedder)
			if err != nil {
				return err
			}
			defer ct.Close()
			if ct.DocModel == "" {
				return errors.New("the embedding sidecar has no document model (set DOC_MODEL_DIR there)")
			}
			sum, err := ct.TemplateAnalyser().Analyse(ctx, groups, duplicateMin)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%d templates: %d groups, %d near-duplicates in %d groups\n",
				sum.Templates, sum.Groups, sum.Duplicates, sum.DuplicateGroups)
			return nil
		},
	}
	analyseCmd.Flags().IntVar(&groups, "groups", defaultGroups, "number of groups")
	analyseCmd.Flags().Float32Var(&duplicateMin, "duplicate-min", defaultDuplicateMin,
		"similarity (mean of the text and the screenshot cosine) from which two templates count as near-duplicates")

	root.AddCommand(importCmd, indexCmd, analyseCmd)
	return root
}

// mcpCmd serves the template library to AI assistants over stdio (the client starts this command).
func (c *cli) mcpCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "mcp",
		Short: "Offer the e-mail template library to AI assistants (Model Context Protocol over stdin/stdout)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := c.rt.cfg.Validate(needTemplateIndex); err != nil {
				return err
			}
			ctx := cmd.Context()
			ct, err := app.New(ctx, c.rt.cfg, c.rt.log, needTemplateIndex)
			if err != nil {
				return err
			}
			defer ct.Close()
			t := ct.Templates()
			if t == nil {
				return errors.New("the embedding sidecar has no document model (set DOC_MODEL_DIR there)")
			}
			return mcp.NewServer(t, ct.Blobs, c.version).Run(ctx, &mcpsdk.StdioTransport{})
		},
	}
}
