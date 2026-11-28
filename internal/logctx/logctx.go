// Package logctx carries a logger through work that shares a context.
package logctx

import (
	"context"
	"log/slog"
)

type loggerKey struct{}

var discard = slog.New(slog.DiscardHandler)

// With binds logger to ctx.
func With(ctx context.Context, logger *slog.Logger) context.Context {
	return context.WithValue(ctx, loggerKey{}, logger)
}

// From returns the context logger, then fallback, then a discard logger.
func From(ctx context.Context, fallback *slog.Logger) *slog.Logger {
	if logger, _ := ctx.Value(loggerKey{}).(*slog.Logger); logger != nil {
		return logger
	}
	if fallback != nil {
		return fallback
	}
	return discard
}
