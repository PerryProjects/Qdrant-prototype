// Command bench measures the embedding sidecar through its gRPC API: image throughput for several numbers of
// concurrent requests, single-text latency, and optionally dumps vectors so two runs (CPU and GPU) can be compared.
//
//	go run ./scripts/bench -addr 127.0.0.1:8083 -images /path/to/jpegs [-n 128] [-batch 8] [-conc 1,4] [-reps 3] [-out vectors.json]
//
// The CPU sidecar of the Compose stack listens on 127.0.0.1:8083, the GPU one (profile gpu) on 127.0.0.1:8084.
// Image decoding and resizing happen inside the sidecar on the CPU in both cases, so they are part of the numbers.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/infra/embedding"
)

const (
	warmupImages = 16  // images in the warm-up request
	textRequests = 200 // sequential single-text requests for the latency figure
	dumpImages   = 32  // images whose vectors -out writes
	kilobyte     = 1024
	percent      = 100
	median       = 50
	p95          = 95
	resolution   = 100 * time.Microsecond
)

func queryTexts() []string {
	return []string{
		"ein Hund am Strand", "red sport car", "Werkzeug", "a bowl of fresh strawberries", "Berge im Schnee",
		"a cat sleeping on a sofa", "ein altes Segelschiff", "sunset over the sea", "Blumen auf einer Wiese",
		"a person riding a bicycle", "eine Kirche mit hohem Turm", "something sweet to eat",
	}
}

type options struct {
	addr, dir, out string
	n, batch, reps int
	concs          []int
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
}

func parseOptions() (options, error) {
	var o options
	concs := flag.String("conc", "1,4", "comma-separated numbers of concurrent requests")
	flag.StringVar(&o.addr, "addr", "127.0.0.1:8083", "sidecar gRPC address")
	flag.StringVar(&o.dir, "images", "", "directory with JPEG files (searched recursively)")
	flag.StringVar(&o.out, "out", "", "write vectors of the first images and of the test texts to this JSON file")
	flag.IntVar(&o.n, "n", 128, "images per measurement")
	flag.IntVar(&o.batch, "batch", 8, "images per request")
	flag.IntVar(&o.reps, "reps", 3, "measurements per setting (the median is reported)")
	flag.Parse()
	if o.dir == "" {
		return o, fmt.Errorf("-images is required")
	}
	for field := range strings.SplitSeq(*concs, ",") {
		c, err := strconv.Atoi(strings.TrimSpace(field))
		if err != nil || c < 1 {
			return o, fmt.Errorf("bad -conc value %q", field)
		}
		o.concs = append(o.concs, c)
	}
	return o, nil
}

func run() error {
	o, err := parseOptions()
	if err != nil {
		return err
	}
	blobs, names, err := load(o.dir)
	if err != nil {
		return err
	}
	client, err := embedding.New(o.addr)
	if err != nil {
		return err
	}
	defer client.Close()
	ctx := context.Background()
	info, err := client.Info(ctx)
	if err != nil {
		return fmt.Errorf("sidecar %s: %w", o.addr, err)
	}
	var total int
	for _, b := range blobs {
		total += len(b)
	}
	fmt.Fprintf(os.Stdout, "sidecar %s: model=%s dim=%d device=%s | %d images, %.0f KB on average\n",
		o.addr, info.Model, info.Dim, info.Device, len(blobs), float64(total)/float64(len(blobs))/kilobyte)

	// Warm-up: first calls allocate buffers and (GPU) select kernels.
	if _, err = embedImages(ctx, client, blobs, 0, warmupImages); err != nil {
		return err
	}
	if _, err = client.EmbedTexts(ctx, queryTexts()); err != nil {
		return err
	}
	if err = measureImages(ctx, client, blobs, o); err != nil {
		return err
	}
	if err = measureText(ctx, client); err != nil {
		return err
	}
	if o.out != "" {
		return dump(ctx, client, blobs, names, o.out)
	}
	return nil
}

func measureImages(ctx context.Context, c *embedding.Client, blobs [][]byte, o options) error {
	for _, conc := range o.concs {
		var rates []float64
		var lat []time.Duration
		for range o.reps {
			rate, l, err := imageRun(ctx, c, blobs, o.n, o.batch, conc)
			if err != nil {
				return err
			}
			rates, lat = append(rates, rate), append(lat, l...)
		}
		slices.Sort(rates)
		fmt.Fprintf(os.Stdout,
			"images  batch=%-2d conc=%-2d  %7.1f img/s (median of %d; min %.1f, max %.1f)  request p50 %v p95 %v\n",
			o.batch, conc, rates[len(rates)/2], o.reps, rates[0], rates[len(rates)-1], pct(lat, median), pct(lat, p95))
	}
	return nil
}

func measureText(ctx context.Context, c *embedding.Client) error {
	texts := queryTexts()
	var lat []time.Duration
	for i := range textRequests {
		start := time.Now()
		if _, err := c.EmbedText(ctx, texts[i%len(texts)]); err != nil {
			return err
		}
		lat = append(lat, time.Since(start))
	}
	fmt.Fprintf(os.Stdout, "text    single request, %d sequential                 p50 %v p95 %v\n",
		textRequests, pct(lat, median), pct(lat, p95))
	return nil
}

func load(dir string) ([][]byte, []string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, werr error) error {
		if werr == nil && !d.IsDir() && strings.HasSuffix(strings.ToLower(p), ".jpg") {
			files = append(files, p)
		}
		return werr
	})
	if err != nil {
		return nil, nil, err
	}
	if len(files) == 0 {
		return nil, nil, fmt.Errorf("no JPEG files in %s", dir)
	}
	sort.Strings(files)
	blobs := make([][]byte, 0, len(files))
	names := make([]string, 0, len(files))
	for _, f := range files {
		b, rerr := os.ReadFile(f)
		if rerr != nil {
			return nil, nil, rerr
		}
		blobs, names = append(blobs, b), append(names, filepath.Base(f))
	}
	return blobs, names, nil
}

// embedImages sends count images starting at index start (cycling through blobs) as one request.
func embedImages(
	ctx context.Context,
	c *embedding.Client,
	blobs [][]byte,
	start, count int,
) (domain.EmbeddingBatch, error) {
	chunk := make([][]byte, count)
	for i := range chunk {
		chunk[i] = blobs[(start+i)%len(blobs)]
	}
	b, err := c.EmbedImages(ctx, chunk)
	if err != nil {
		return b, err
	}
	for i, it := range b.Items {
		if it.Err != nil {
			return b, fmt.Errorf("image %d: %w", (start+i)%len(blobs), it.Err)
		}
	}
	return b, nil
}

func imageRun(
	ctx context.Context, c *embedding.Client, blobs [][]byte, n, batch, conc int,
) (float64, []time.Duration, error) {
	requests := (n + batch - 1) / batch
	jobs := make(chan int, requests)
	for i := range requests {
		jobs <- i
	}
	close(jobs)
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		lat      []time.Duration
		firstErr error
	)
	start := time.Now()
	for range conc {
		wg.Go(func() {
			for i := range jobs {
				t := time.Now()
				_, err := embedImages(ctx, c, blobs, i*batch, batch)
				mu.Lock()
				if err != nil && firstErr == nil {
					firstErr = err
				}
				lat = append(lat, time.Since(t))
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return float64(requests*batch) / time.Since(start).Seconds(), lat, firstErr
}

// pct returns the p-th percentile of the durations.
func pct(d []time.Duration, p int) time.Duration {
	s := slices.Clone(d)
	slices.Sort(s)
	return s[(len(s)-1)*p/percent].Round(resolution)
}

func dump(ctx context.Context, c *embedding.Client, blobs [][]byte, names []string, path string) error {
	k := min(dumpImages, len(blobs))
	imgs, err := embedImages(ctx, c, blobs, 0, k)
	if err != nil {
		return err
	}
	texts := queryTexts()
	txts, err := c.EmbedTexts(ctx, texts)
	if err != nil {
		return err
	}
	res := struct {
		Images map[string][]float32 `json:"images"`
		Texts  map[string][]float32 `json:"texts"`
	}{map[string][]float32{}, map[string][]float32{}}
	for i, it := range imgs.Items {
		res.Images[names[i]] = it.Vector
	}
	for i, it := range txts.Items {
		res.Texts[texts[i]] = it.Vector
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}
