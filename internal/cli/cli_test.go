package cli_test

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/perryprojects/qdrant-prototype/internal/cli"
)

// run executes the CLI with a clean configuration environment and returns stdout and the error.
func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return runEnv(t, nil, args...)
}

// runEnv is run with extra environment variables applied after the clean-up.
func runEnv(t *testing.T, env map[string]string, args ...string) (string, error) {
	t.Helper()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		for _, p := range []string{"LOG_", "HTTP_", "AUTH_", "POSTGRES_", "S3_", "QDRANT_", "EMBEDDER_", "RABBITMQ_", "WORKER_"} {
			if strings.HasPrefix(k, p) {
				t.Setenv(k, "")
			}
		}
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
	root := cli.NewRoot("1.2.3")
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := root.ExecuteContext(context.Background())
	return out.String(), err
}

//nolint:paralleltest // run sets environment variables with t.Setenv
func TestVersionNeedsNoConfiguration(t *testing.T) {
	out, err := run(t, "version")
	if err != nil || strings.TrimSpace(out) != "1.2.3" {
		t.Fatalf("%q %v", out, err)
	}
}

//nolint:paralleltest // run sets environment variables with t.Setenv
func TestHelpListsTheCommands(t *testing.T) {
	out, err := run(t, "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"serve", "worker", "import", "user", "version", "--config"} {
		if !strings.Contains(out, want) {
			t.Errorf("help lacks %q:\n%s", want, out)
		}
	}
}

//nolint:paralleltest // run sets environment variables with t.Setenv
func TestCommandsReportAllMissingSettings(t *testing.T) {
	_, err := run(t, "serve")
	if err == nil {
		t.Fatal("serve without configuration must fail")
	}
	for _, key := range []string{"postgres.url", "s3.endpoint", "rabbitmq.url", "auth.jwt_secret"} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error should name %s: %v", key, err)
		}
	}
	// a worker does not need the HTTP/auth settings
	_, err = run(t, "worker")
	if err == nil || strings.Contains(err.Error(), "auth.jwt_secret") {
		t.Fatalf("worker must not require auth settings: %v", err)
	}
	if _, err = run(
		t,
		"user",
		"create",
		"--email",
		"a@b.c",
	); err == nil || !strings.Contains(err.Error(), "postgres.url") ||
		strings.Contains(err.Error(), "s3.endpoint") {
		t.Fatalf("user create only needs the database and the auth settings: %v", err)
	}
}

//nolint:paralleltest // runEnv sets environment variables with t.Setenv
func TestFlagsAndFilesAreValidated(t *testing.T) {
	if _, err := runEnv(
		t,
		map[string]string{"LOG_LEVEL": "loud"},
		"worker",
	); err == nil ||
		!strings.Contains(err.Error(), "invalid level") {
		t.Fatalf("a bad LOG_LEVEL must be rejected: %v", err)
	}
	if _, err := run(
		t,
		"--config",
		"/does/not/exist.yaml",
		"worker",
	); err == nil ||
		!strings.Contains(err.Error(), "exist.yaml") {
		t.Fatalf("a missing config file must be reported: %v", err)
	}
	if _, err := run(t, "user", "create"); err == nil || !strings.Contains(err.Error(), "email") {
		t.Fatalf("--email is required: %v", err)
	}
	if _, err := run(t, "bogus"); err == nil {
		t.Fatal("unknown commands must fail")
	}
}
