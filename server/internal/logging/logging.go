// Package logging builds the server's slog logger.
package logging

import (
	"context"
	"io"
	"log/slog"
)

// LevelFatal is above error; slog has no fatal level.
const LevelFatal = slog.LevelError + 4

// New returns a text logger writing to w. level is one of debug, info, warn,
// error or fatal; anything else falls back to info.
func New(level string, w io.Writer) *slog.Logger { return NewWith(level, w, nil) }

// NewWith is New that also sends the records to extra (the OTLP handler), at
// the same minimum level. extra may be nil.
func NewWith(level string, w io.Writer, extra slog.Handler) *slog.Logger {
	var l slog.Level
	switch level {
	case "debug":
		l = slog.LevelDebug
	case "warn":
		l = slog.LevelWarn
	case "error":
		l = slog.LevelError
	case "fatal":
		l = LevelFatal
	default:
		l = slog.LevelInfo
	}
	text := slog.NewTextHandler(w, &slog.HandlerOptions{Level: l})
	if extra == nil {
		return slog.New(text)
	}
	return slog.New(slog.NewMultiHandler(text, atLeast{extra, l}))
}

// atLeast drops the records below level before they reach the handler.
type atLeast struct {
	slog.Handler
	level slog.Level
}

func (h atLeast) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= h.level && h.Handler.Enabled(ctx, l)
}

func (h atLeast) WithAttrs(as []slog.Attr) slog.Handler {
	return atLeast{h.Handler.WithAttrs(as), h.level}
}

func (h atLeast) WithGroup(name string) slog.Handler {
	return atLeast{h.Handler.WithGroup(name), h.level}
}
