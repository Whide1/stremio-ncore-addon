package telemetry_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/Whide1/stremio-ncore-addon/server/internal/telemetry"
	"github.com/Whide1/stremio-ncore-addon/server/internal/telemetry/telemetrytest"
)

func TestOffExportsAndRecordsNothing(t *testing.T) {
	before := runtime.NumGoroutine()
	tel, err := telemetry.Setup(telemetry.Config{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, span := telemetry.Start(context.Background(), "x", telemetry.Int("n", 1))
	span.Set(telemetry.Bool("b", true))
	span.Fail()
	span.End()
	telemetry.StreamList(time.Second, "movie", "local")
	telemetry.Ncore(time.Second, "page")
	telemetry.Torbox(time.Second, "link")
	telemetry.Play(time.Second, "local")
	telemetry.TorrentDetails("disk", 3)
	telemetry.TorrentSkipped(2)
	if telemetry.SpanFrom(ctx).Recording() {
		t.Error("a span records while telemetry is off")
	}
	if tel.LogHandler() != nil {
		t.Error("there is a log handler while telemetry is off")
	}
	if err := tel.Shutdown(); err != nil {
		t.Errorf("Shutdown: %v", err)
	}
	if n := runtime.NumGoroutine(); n > before {
		t.Errorf("Setup left %d goroutines running", n-before)
	}
}

func TestGlobalProvidersStayUntouched(t *testing.T) {
	rec := telemetrytest.Start(t)
	ctx, span := telemetry.Start(context.Background(), "ours")
	if !span.Recording() {
		t.Fatal("our span does not record")
	}
	// What anacrolix/torrent does: spans from the global tracer, also under
	// one of our spans, must not record.
	for _, c := range []context.Context{context.Background(), ctx} {
		_, g := otel.Tracer("anacrolix").Start(c, "theirs")
		if g.IsRecording() {
			t.Error("a span from the global tracer records")
		}
		g.End()
	}
	span.End()
	if n := len(otel.GetTextMapPropagator().Fields()); n != 0 {
		t.Errorf("the global propagator has fields %v", otel.GetTextMapPropagator().Fields())
	}
	for _, s := range rec.Spans() {
		if s.Name == "theirs" {
			t.Error("a span of the global tracer was exported")
		}
	}
}

// The global providers can only be kept clean by never setting them; the
// logger provider is in a module we do not depend on, so look at the source.
func TestNoGlobalProviderIsSet(t *testing.T) {
	forbidden := []string{".SetTracerProvider(", ".SetMeterProvider(", ".SetTextMapPropagator(", ".SetLoggerProvider("}
	err := filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, f := range forbidden {
			if strings.Contains(string(src), f) {
				t.Errorf("%s uses %s", path, f)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSpansMetricsAndLogsAreExported(t *testing.T) {
	rec := telemetrytest.Start(t)
	ctx, parent := telemetry.Start(context.Background(), "parent")
	_, child := telemetry.Start(ctx, "child", telemetry.Int("n", 2))
	child.Fail()
	child.End()
	parent.End()
	telemetry.StreamList(1500*time.Millisecond, "movie", "local")
	telemetry.TorrentDetails("disk", 3)
	rec.Logger().InfoContext(ctx, "hello", "k", 1)

	spans := rec.Spans()
	if len(spans) != 2 {
		t.Fatalf("spans = %+v", spans)
	}
	for _, s := range spans {
		switch s.Name {
		case "child":
			if s.Parent != "parent" || !s.Failed || s.Attrs["n"].AsInt64() != 2 {
				t.Errorf("child = %+v", s)
			}
		case "parent":
			if s.Parent != "" || s.Failed {
				t.Errorf("parent = %+v", s)
			}
		}
	}
	dump := rec.Dump()
	for _, want := range []string{"stremio-ncore-addon", `"test"`, "addon.stream_list.duration", "addon.torrent_details", "hello"} {
		if !strings.Contains(dump, want) {
			t.Errorf("dump lacks %q", want)
		}
	}
	for _, unwanted := range []string{"host.name", "process."} {
		if strings.Contains(dump, unwanted) {
			t.Errorf("dump has %q: host and process details must not be sent", unwanted)
		}
	}
	if !strings.Contains(dump, "trace=") || strings.Contains(dump, "trace=00000000000000000000000000000000") {
		t.Errorf("the log record has no trace ID: %s", dump)
	}
}

func TestFailedSpanHasFixedStatus(t *testing.T) {
	rec := telemetrytest.Start(t)
	_, span := telemetry.Start(context.Background(), "x")
	span.Fail()
	span.End()
	if d := rec.Dump(); !strings.Contains(d, `"Description":"failed"`) || strings.Contains(d, "exception") {
		t.Errorf("status or events: %s", d)
	}
}

// A collector that never answers must not slow a request down, and the
// shutdown must give up after its own limit.
func TestHangingCollector(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", srv.URL)

	tel, err := telemetry.Setup(telemetry.Config{Enabled: true, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(tel.LogHandler())

	begin := time.Now()
	for range 200 {
		ctx, span := telemetry.Start(context.Background(), "x")
		telemetry.StreamList(time.Second, "movie", "local")
		log.InfoContext(ctx, "line")
		span.End()
	}
	if d := time.Since(begin); d > 500*time.Millisecond {
		t.Errorf("200 spans, metrics and logs took %v with a hanging collector", d)
	}

	// A literal, so raising the constant fails here: the README and the
	// shutdown time shares rely on 2 s.
	if telemetry.ShutdownTimeout > 2*time.Second {
		t.Errorf("ShutdownTimeout = %v, want at most 2s", telemetry.ShutdownTimeout)
	}
	begin = time.Now()
	err = tel.Shutdown()
	if d := time.Since(begin); d > 2*time.Second+500*time.Millisecond {
		t.Errorf("Shutdown took %v", d)
	}
	if err == nil {
		t.Log("Shutdown reported no error")
	}
}

func TestExportErrorsAreRateLimited(t *testing.T) {
	var buf bytes.Buffer
	h := telemetry.NewErrorHandler(slog.New(slog.NewTextHandler(&buf, nil)))
	for range 5 {
		h(errors.New("collector down"))
	}
	if n := strings.Count(buf.String(), "OpenTelemetry export failed"); n != 1 {
		t.Errorf("%d warnings, want 1:\n%s", n, buf.String())
	}
}
