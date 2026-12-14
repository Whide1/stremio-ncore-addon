// Package logging builds the server's slog logger.
package logging

import (
	"io"
	"log/slog"
)

// LevelFatal is above error; slog has no fatal level.
const LevelFatal = slog.LevelError + 4

// New returns a text logger writing to w. level is one of debug, info, warn,
// error or fatal; anything else falls back to info.
func New(level string, w io.Writer) *slog.Logger {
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
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: l}))
}
