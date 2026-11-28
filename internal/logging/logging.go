// Package logging builds the application's zap SugaredLogger. The logger is passed explicitly to
// every component (no globals).
package logging

import (
	"cmp"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"go.uber.org/zap"
	"go.uber.org/zap/exp/zapslog"
	"go.uber.org/zap/zapcore"
)

// Options configure New. The zero value logs JSON at info level to stderr.
type Options struct {
	Level  string    // minimum level: debug, info, warn or error
	Format string    // "json" (for production) or "console" (human readable)
	Output io.Writer // mainly for tests
}

// New creates a sugared logger.
func New(o Options) (*zap.SugaredLogger, error) {
	o.Level, o.Format = cmp.Or(o.Level, "info"), cmp.Or(o.Format, "json")
	if o.Output == nil {
		o.Output = os.Stderr
	}
	var lvl zapcore.Level
	if err := lvl.UnmarshalText([]byte(strings.ToLower(o.Level))); err != nil {
		return nil, fmt.Errorf("logging: invalid level %q (want debug, info, warn or error)", o.Level)
	}
	enc := zap.NewProductionEncoderConfig()
	enc.TimeKey = "time"
	enc.EncodeTime = zapcore.RFC3339NanoTimeEncoder
	var encoder zapcore.Encoder
	switch strings.ToLower(o.Format) {
	case "json":
		encoder = zapcore.NewJSONEncoder(enc)
	case "console":
		enc.EncodeLevel = zapcore.CapitalColorLevelEncoder
		encoder = zapcore.NewConsoleEncoder(enc)
	default:
		return nil, fmt.Errorf("logging: invalid format %q (want json or console)", o.Format)
	}
	core := zapcore.NewCore(encoder, zapcore.AddSync(o.Output), lvl)
	return zap.New(core, zap.AddCaller(), zap.AddStacktrace(zapcore.DPanicLevel)).Sugar(), nil
}

// Nop returns a logger that discards everything (for tests).
func Nop() *zap.SugaredLogger { return zap.NewNop().Sugar() }

// Slog adapts the logger for libraries that log through log/slog (Echo v5 does), so all output
// ends up in the same zap pipeline.
func Slog(l *zap.SugaredLogger) *slog.Logger {
	return slog.New(zapslog.NewHandler(l.Desugar().Core()))
}
