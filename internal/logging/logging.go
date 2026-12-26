package logging

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"inferyard/internal/redaction"
)

const (
	EnvLogLevel  = "INFERYARD_LOG_LEVEL"
	EnvLogFormat = "INFERYARD_LOG_FORMAT"
	EnvLogFile   = "INFERYARD_LOG_FILE"

	FormatJSON = "json"
	FormatText = "text"
)

type Config struct {
	Component    string
	Level        slog.Level
	Format       string
	Writer       io.Writer
	FilePath     string
	MaxFileBytes int64
}

type (
	ctxKey    struct{}
	nopCloser struct{}
)

func (nopCloser) Close() error { return nil }

var (
	nopLogger     = slog.New(slog.DiscardHandler)
	defaultLogger atomic.Pointer[slog.Logger]
)

func init() {
	defaultLogger.Store(nopLogger)
}

func ParseLevel(raw string) (slog.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn", "warning":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	default:
		return slog.LevelInfo, false
	}
}

func EnvConfigured() bool {
	return strings.TrimSpace(os.Getenv(EnvLogLevel)) != "" ||
		strings.TrimSpace(os.Getenv(EnvLogFile)) != ""
}

func FromEnv(component string) Config {
	level := slog.LevelInfo
	if parsed, ok := ParseLevel(os.Getenv(EnvLogLevel)); ok {
		level = parsed
	}
	format := FormatJSON
	if strings.EqualFold(strings.TrimSpace(os.Getenv(EnvLogFormat)), FormatText) {
		format = FormatText
	}
	return Config{
		Component:    strings.TrimSpace(component),
		Level:        level,
		Format:       format,
		Writer:       os.Stderr,
		FilePath:     strings.TrimSpace(os.Getenv(EnvLogFile)),
		MaxFileBytes: DefaultMaxFileBytes,
	}
}

func New(cfg Config) (*slog.Logger, io.Closer, error) {
	var closer io.Closer = nopCloser{}
	var sinks []io.Writer
	if cfg.Writer != nil {
		sinks = append(sinks, cfg.Writer)
	}
	if fp := strings.TrimSpace(cfg.FilePath); fp != "" {
		fw, err := newRotatingFileWriter(fp, cfg.MaxFileBytes)
		if err != nil {
			return nil, nopCloser{}, err
		}
		closer = fw
		sinks = append(sinks, fw)
	}
	if len(sinks) == 0 {
		sinks = append(sinks, os.Stderr)
	}
	out := newFanoutWriter(sinks...)
	handlerOpts := &slog.HandlerOptions{Level: cfg.Level}
	var base slog.Handler
	if strings.EqualFold(strings.TrimSpace(cfg.Format), FormatText) {
		base = slog.NewTextHandler(out, handlerOpts)
	} else {
		base = slog.NewJSONHandler(out, handlerOpts)
	}
	logger := slog.New(newRedactingHandler(base))
	if comp := strings.TrimSpace(cfg.Component); comp != "" {
		logger = logger.With(slog.String("component", comp))
	}
	return logger, closer, nil
}

func Nop() *slog.Logger {
	return nopLogger
}

func Default() *slog.Logger {
	if l := defaultLogger.Load(); l != nil {
		return l
	}
	return nopLogger
}

func SetDefault(l *slog.Logger) {
	if l == nil {
		l = nopLogger
	}
	defaultLogger.Store(l)
}

func Component(name string) *slog.Logger {
	l := Default()
	if trimmed := strings.TrimSpace(name); trimmed != "" {
		return l.With(slog.String("component", trimmed))
	}
	return l
}

func WithLogger(ctx context.Context, l *slog.Logger) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if l == nil {
		l = Default()
	}
	return context.WithValue(ctx, ctxKey{}, l)
}

func FromContext(ctx context.Context) *slog.Logger {
	if ctx != nil {
		if l, ok := ctx.Value(ctxKey{}).(*slog.Logger); ok && l != nil {
			return l
		}
	}
	return Default()
}

func WithFields(ctx context.Context, args ...any) context.Context {
	if len(args) == 0 {
		if ctx == nil {
			return context.Background()
		}
		return ctx
	}
	return WithLogger(ctx, FromContext(ctx).With(args...))
}

func NewID(prefix string) string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return normalizeIDPrefix(prefix) + fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return normalizeIDPrefix(prefix) + hex.EncodeToString(b[:])
}

func normalizeIDPrefix(prefix string) string {
	p := strings.TrimSpace(prefix)
	if p == "" {
		return ""
	}
	if strings.HasSuffix(p, "_") || strings.HasSuffix(p, "-") {
		return p
	}
	return p + "_"
}

func LogDuration(ctx context.Context, l *slog.Logger, event string, attrs ...any) func(error) {
	start := time.Now()
	return func(err error) {
		logger := l
		if logger == nil {
			logger = FromContext(ctx)
		}
		fields := make([]any, 0, len(attrs)+4)
		fields = append(fields, attrs...)
		fields = append(fields, slog.Int64("elapsed_ms", time.Since(start).Milliseconds()))
		if err != nil {
			fields = append(fields, slog.String("error", redaction.RedactSensitiveText(err.Error())))
			if errors.Is(err, context.Canceled) {
				logger.WarnContext(ctxOrBg(ctx), event, fields...)
				return
			}
			logger.ErrorContext(ctxOrBg(ctx), event, fields...)
			return
		}
		logger.InfoContext(ctxOrBg(ctx), event, fields...)
	}
}

func ctxOrBg(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
