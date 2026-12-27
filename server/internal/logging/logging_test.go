package logging

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestWarnLevelDropsInfo(t *testing.T) {
	var buf bytes.Buffer
	l := New("warn", &buf)
	l.Info("quiet")
	l.Warn("loud")
	out := buf.String()
	if strings.Contains(out, "quiet") {
		t.Errorf("info was logged: %s", out)
	}
	if !strings.Contains(out, "loud") {
		t.Errorf("warn was dropped: %s", out)
	}
}

func TestFatalLevelDropsError(t *testing.T) {
	var buf bytes.Buffer
	New("fatal", &buf).Error("boom")
	if buf.Len() != 0 {
		t.Errorf("error logged at fatal level: %s", buf.String())
	}
}

func TestExtraHandlerGetsTheSameLevel(t *testing.T) {
	var text, extra bytes.Buffer
	l := NewWith("warn", &text, slog.NewTextHandler(&extra, &slog.HandlerOptions{Level: slog.LevelDebug}))
	l.With("k", "v").Info("quiet")
	l.With("k", "v").Warn("loud")
	if strings.Contains(extra.String(), "quiet") || !strings.Contains(extra.String(), "loud") || !strings.Contains(extra.String(), "k=v") {
		t.Errorf("extra handler got: %s", extra.String())
	}
	if strings.Contains(text.String(), "quiet") || !strings.Contains(text.String(), "loud") {
		t.Errorf("stderr handler got: %s", text.String())
	}
}
