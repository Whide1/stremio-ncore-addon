// Package telemetrytest runs telemetry against in-memory exporters, so tests
// can look at what would have been sent.
package telemetrytest

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/Whide1/stremio-ncore-addon/server/internal/telemetry"
)

// Recorder holds what a telemetry setup exported.
type Recorder struct {
	t       testing.TB
	tel     *telemetry.Telemetry
	reader  *sdkmetric.ManualReader
	spans   *spanStore
	logs    *logStore
	metrics metricdata.ResourceMetrics
	done    bool
}

// Start turns telemetry on with in-memory exporters until the test ends.
func Start(t testing.TB) *Recorder {
	t.Helper()
	r := &Recorder{t: t, reader: sdkmetric.NewManualReader(), spans: &spanStore{}, logs: &logStore{}}
	tel, err := telemetry.Setup(telemetry.Config{
		Version:   "test",
		Exporters: &telemetry.Exporters{Spans: r.spans, Metrics: r.reader, Logs: r.logs},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.tel = tel
	t.Cleanup(r.Finish)
	return r
}

// Logger returns a logger that only sends to the recorder.
func (r *Recorder) Logger() *slog.Logger { return slog.New(r.tel.LogHandler()) }

// Finish collects the metrics, flushes and stops the exporters. Call it before
// reading; it is safe to call more than once.
func (r *Recorder) Finish() {
	if r.done {
		return
	}
	r.done = true
	if err := r.reader.Collect(context.Background(), &r.metrics); err != nil {
		r.t.Errorf("collecting metrics: %v", err)
	}
	if err := r.tel.Shutdown(); err != nil {
		r.t.Errorf("shutting telemetry down: %v", err)
	}
}

// Span is an exported span.
type Span struct {
	Name   string
	Parent string // name of the parent span, "" for a root
	Attrs  map[string]attribute.Value
	Failed bool
}

// Spans returns the exported spans, after Finish.
func (r *Recorder) Spans() []Span {
	r.Finish()
	r.spans.mu.Lock()
	defer r.spans.mu.Unlock()
	names := map[string]string{}
	for _, s := range r.spans.all {
		names[s.SpanContext().SpanID().String()] = s.Name()
	}
	var out []Span
	for _, s := range r.spans.all {
		sp := Span{Name: s.Name(), Parent: names[s.Parent().SpanID().String()], Attrs: map[string]attribute.Value{}}
		for _, kv := range s.Attributes() {
			sp.Attrs[string(kv.Key)] = kv.Value
		}
		sp.Failed = s.Status().Code == 1
		out = append(out, sp)
	}
	return out
}

// Metrics returns the metrics collected by Finish.
func (r *Recorder) Metrics() metricdata.ResourceMetrics {
	r.Finish()
	return r.metrics
}

// Dump serialises every span, metric and log record, with their resources and
// scopes, to one string.
func (r *Recorder) Dump() string {
	r.Finish()
	var b strings.Builder
	r.spans.mu.Lock()
	stubs := tracetest.SpanStubsFromReadOnlySpans(r.spans.all)
	r.spans.mu.Unlock()
	js, err := json.Marshal(stubs)
	if err != nil {
		r.t.Fatal(err)
	}
	b.Write(js)
	js, err = json.Marshal(r.metrics)
	if err != nil {
		r.t.Fatal(err)
	}
	b.Write(js)
	r.logs.mu.Lock()
	defer r.logs.mu.Unlock()
	for _, rec := range r.logs.all {
		fmt.Fprintf(&b, "\nlog %s %s trace=%s resource=%v scope=%s", rec.Severity(), rec.Body().String(),
			rec.TraceID(), rec.Resource().Attributes(), rec.InstrumentationScope().Name)
		rec.WalkAttributes(func(kv attribute.KeyValue) bool {
			fmt.Fprintf(&b, " %s=%s", kv.Key, kv.Value.Emit())
			return true
		})
	}
	return b.String()
}

// DumpSignals is Dump without the log records: the spans and metrics only.
func (r *Recorder) DumpSignals() string {
	r.Finish()
	r.spans.mu.Lock()
	stubs := tracetest.SpanStubsFromReadOnlySpans(r.spans.all)
	r.spans.mu.Unlock()
	spans, err := json.Marshal(stubs)
	if err != nil {
		r.t.Fatal(err)
	}
	metrics, err := json.Marshal(r.metrics)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(spans) + string(metrics)
}

// LogBodies returns the message of every exported log record.
func (r *Recorder) LogBodies() []string {
	r.Finish()
	r.logs.mu.Lock()
	defer r.logs.mu.Unlock()
	var out []string
	for _, rec := range r.logs.all {
		out = append(out, rec.Body().String())
	}
	return out
}

type spanStore struct {
	mu  sync.Mutex
	all []sdktrace.ReadOnlySpan
}

func (s *spanStore) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.all = append(s.all, spans...)
	return nil
}

func (s *spanStore) Shutdown(context.Context) error { return nil }

type logStore struct {
	mu  sync.Mutex
	all []sdklog.Record
}

func (s *logStore) Export(_ context.Context, recs []sdklog.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range recs {
		s.all = append(s.all, r.Clone())
	}
	return nil
}

func (s *logStore) Shutdown(context.Context) error   { return nil }
func (s *logStore) ForceFlush(context.Context) error { return nil }
