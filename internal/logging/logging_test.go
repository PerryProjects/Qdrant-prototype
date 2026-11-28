package logging_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/perryprojects/qdrant-prototype/internal/logging"
)

func TestJSONOutputAndLevelFilter(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	log, err := logging.New(logging.Options{Level: "warn", Output: &buf})
	if err != nil {
		t.Fatal(err)
	}
	log.Infow("hidden", "k", 1)
	log.Warnw("shown", "image_id", "abc")
	var line map[string]any
	if err = json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &line); err != nil {
		t.Fatalf("expected exactly one JSON line, got %q: %v", buf.String(), err)
	}
	if line["msg"] != "shown" || line["image_id"] != "abc" || line["level"] != "warn" || line["time"] == nil {
		t.Fatalf("unexpected line %v", line)
	}
}

func TestSlogBridgeEndsUpInZap(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	log, _ := logging.New(logging.Options{Output: &buf})
	logging.Slog(log).Error("from echo", "path", "/x")
	if out := buf.String(); !strings.Contains(out, `"msg":"from echo"`) || !strings.Contains(out, `"path":"/x"`) {
		t.Fatalf("slog record not forwarded: %q", out)
	}
}

func TestInvalidSettingsAreRejected(t *testing.T) {
	t.Parallel()
	if _, err := logging.New(logging.Options{Level: "loud"}); err == nil {
		t.Error("invalid level must be rejected")
	}
	if _, err := logging.New(logging.Options{Format: "xml"}); err == nil {
		t.Error("invalid format must be rejected")
	}
	if _, err := logging.New(logging.Options{Format: "console", Output: &bytes.Buffer{}}); err != nil {
		t.Errorf("console format: %v", err)
	}
}
