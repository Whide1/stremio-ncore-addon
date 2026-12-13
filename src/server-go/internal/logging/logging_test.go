package logging

import (
	"bytes"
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
