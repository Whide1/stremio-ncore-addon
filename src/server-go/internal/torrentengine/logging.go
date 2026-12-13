package torrentengine

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/fetch"
)

// urlPattern matches http(s) URLs as they appear in log text, stopping at
// whitespace and the quotes Go uses around URLs in errors.
var urlPattern = regexp.MustCompile(`https?://[^\s"'<>]+`)

func redactURLs(s string) string {
	return urlPattern.ReplaceAllStringFunc(s, fetch.RedactURL)
}

// redactingHandler passes Warn and above to next with every http(s) URL in the
// message and attributes reduced by fetch.RedactURL, so tracker announce URLs
// never leak their passkey.
type redactingHandler struct {
	next slog.Handler
}

func newRedactingHandler(next slog.Handler) slog.Handler {
	return redactingHandler{next: next}
}

func (h redactingHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelWarn && h.next.Enabled(ctx, l)
}

func (h redactingHandler) Handle(ctx context.Context, r slog.Record) error {
	nr := slog.NewRecord(r.Time, r.Level, redactURLs(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		nr.AddAttrs(redactAttr(a))
		return true
	})
	return h.next.Handle(ctx, nr)
}

func (h redactingHandler) WithAttrs(as []slog.Attr) slog.Handler {
	out := make([]slog.Attr, len(as))
	for i, a := range as {
		out[i] = redactAttr(a)
	}
	return redactingHandler{next: h.next.WithAttrs(out)}
}

func (h redactingHandler) WithGroup(name string) slog.Handler {
	return redactingHandler{next: h.next.WithGroup(name)}
}

func redactAttr(a slog.Attr) slog.Attr {
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return slog.String(a.Key, redactURLs(v.String()))
	case slog.KindGroup:
		group := v.Group()
		out := make([]slog.Attr, len(group))
		for i, ga := range group {
			out[i] = redactAttr(ga)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(out...)}
	case slog.KindAny:
		// Errors and other values are formatted; any URL in them is redacted.
		if s := fmt.Sprint(v.Any()); urlPattern.MatchString(s) {
			return slog.String(a.Key, redactURLs(s))
		}
	}
	return slog.Attr{Key: a.Key, Value: v}
}
