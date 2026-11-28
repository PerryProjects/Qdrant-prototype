// Command embed writes the sidecar's embeddings of a directory of JPEG images and a list of texts to a JSON
// file, for scripts/eval/evaluate.py:
//
//	go run ./scripts/eval/embed IMAGE_DIR TEXTS.json OUT.json
//
// The sidecar's gRPC address comes from EMBEDDER_ADDR (default 127.0.0.1:8082).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/perryprojects/qdrant-prototype/internal/infra/embedding"
)

const usageArgs = 4

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "embed:", err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) != usageArgs {
		return fmt.Errorf("usage: embed IMAGE_DIR TEXTS.json OUT.json")
	}
	imageDir, textsFile, outFile := os.Args[1], os.Args[2], os.Args[3]
	addr := os.Getenv("EMBEDDER_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8082"
	}
	client, err := embedding.New(addr)
	if err != nil {
		return err
	}
	defer client.Close()
	ctx := context.Background()

	files, err := filepath.Glob(filepath.Join(imageDir, "*.jpg"))
	if err != nil {
		return err
	}
	names := make([]string, 0, len(files))
	blobs := make([][]byte, 0, len(files))
	for _, f := range files {
		b, rerr := os.ReadFile(f) //nolint:gosec // G703: a developer tool; the paths are its command-line arguments
		if rerr != nil {
			return rerr
		}
		names, blobs = append(names, filepath.Base(f)), append(blobs, b)
	}
	start := time.Now()
	images, err := client.EmbedImages(ctx, blobs)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%d images in %v\n", len(blobs), time.Since(start).Round(time.Millisecond))

	//nolint:gosec // G703: a developer tool; the paths are its command-line arguments
	raw, err := os.ReadFile(textsFile)
	if err != nil {
		return err
	}
	var texts []string
	if err = json.Unmarshal(raw, &texts); err != nil {
		return fmt.Errorf("%s: %w", textsFile, err)
	}
	embedded, err := client.EmbedTexts(ctx, texts)
	if err != nil {
		return err
	}

	out := struct {
		Images map[string][]float32 `json:"images"`
		Texts  map[string][]float32 `json:"texts"`
	}{Images: map[string][]float32{}, Texts: map[string][]float32{}}
	for i, it := range images.Items {
		if it.Err != nil {
			fmt.Fprintln(os.Stderr, "skipped", names[i], it.Err)
			continue
		}
		out.Images[names[i]] = it.Embedding
	}
	for i, it := range embedded.Items {
		if it.Err == nil {
			out.Texts[texts[i]] = it.Embedding
		}
	}
	data, err := json.Marshal(out)
	if err != nil {
		return err
	}
	//nolint:gosec // G703: a developer tool; the paths are its command-line arguments
	return os.WriteFile(outFile, data, 0o600)
}
