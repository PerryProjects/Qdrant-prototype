// Package logging builds the application's zap SugaredLogger. The logger is passed explicitly to
// every component (no globals).
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"go.uber.org/zap"
	"go.uber.org/zap/exp/zapslog"
	"go.uber.org/zap/zapcore"
)

type options struct {
	level  string
	format string
	out    io.Writer
}

// Option configures New.
type Option func(*options)

// WithLevel sets the minimum level: debug, info, warn or error.
func WithLevel(level string) Option { return func(o *options) { o.level = level } }

// WithFormat selects "json" (default, for production) or "console" (human readable).
func WithFormat(format string) Option { return func(o *options) { o.format = format } }

// WithOutput redirects log output (default: stderr). Mainly for tests.
func WithOutput(w io.Writer) Option { return func(o *options) { o.out = w } }

// New creates a sugared logger.
func New(opts ...Option) (*zap.SugaredLogger, error) {
	o := options{level: "info", format: "json", out: os.Stderr}
	for _, opt := range opts {
		opt(&o)
	}
	var lvl zapcore.Level
	if err := lvl.UnmarshalText([]byte(strings.ToLower(o.level))); err != nil {
		return nil, fmt.Errorf("logging: invalid level %q (want debug, info, warn or error)", o.level)
	}
	enc := zap.NewProductionEncoderConfig()
	enc.TimeKey = "time"
	enc.EncodeTime = zapcore.RFC3339NanoTimeEncoder
	var encoder zapcore.Encoder
	switch strings.ToLower(o.format) {
	case "json":
		encoder = zapcore.NewJSONEncoder(enc)
	case "console":
		enc.EncodeLevel = zapcore.CapitalColorLevelEncoder
		encoder = zapcore.NewConsoleEncoder(enc)
	default:
		return nil, fmt.Errorf("logging: invalid format %q (want json or console)", o.format)
	}
	core := zapcore.NewCore(encoder, zapcore.AddSync(o.out), lvl)
	return zap.New(core, zap.AddCaller(), zap.AddStacktrace(zapcore.DPanicLevel)).Sugar(), nil
}

// Nop returns a logger that discards everything (for tests).
func Nop() *zap.SugaredLogger { return zap.NewNop().Sugar() }

// Slog adapts the logger for libraries that log through log/slog (Echo v5 does), so all output
// ends up in the same zap pipeline.
func Slog(l *zap.SugaredLogger) *slog.Logger {
	return slog.New(zapslog.NewHandler(l.Desugar().Core()))
}
