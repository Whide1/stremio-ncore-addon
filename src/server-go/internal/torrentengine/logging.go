package torrentengine

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
)

// urlPattern matches http(s), udp and ws(s) URLs in log text: scheme, an
// optional userinfo, the host (bracketed IPv6 or name), an optional port, then
// the rest up to whitespace, a quote or '<>', not counting trailing
// punctuation such as "]", ")", ",", "." or ":" that only follows the URL.
var urlPattern = regexp.MustCompile(
	`(?i)\b(https?|udp|wss?)://` +
		`(?:[^\s/?#@"'<>]*@)?` +
		`(\[[0-9a-f:.%]+\]|[^\s/?#@"'<>\[\](),:]*)` +
		`(:[0-9]+)?` +
		`(?:[^\s"'<>]*[^\s"'<>\[\](),.;:!?])?`)

// redactURLs reduces every URL in s to its scheme and host. nCore puts the
// passkey in the announce path (http://t.ncore.sh:2710/<passkey>/announce),
// so the path goes too, along with the query and any userinfo. This is
// stricter than fetch.RedactURL, which keeps the path.
func redactURLs(s string) string {
	return urlPattern.ReplaceAllString(s, "$1://$2$3")
}

// redactingHandler passes Warn and above to next with every tracker URL in the
// message and attributes reduced to scheme and host (see redactURLs), so
// tracker announce URLs never leak their passkey.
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
