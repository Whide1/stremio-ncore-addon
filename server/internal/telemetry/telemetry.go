// Package telemetry is the opt-in OpenTelemetry setup: hand-written spans,
// a few metrics and the slog bridge, exported over OTLP/HTTP.
//
// The providers stay inside this package. Nothing here calls
// otel.SetTracerProvider, otel.SetMeterProvider, otel.SetTextMapPropagator or
// global.SetLoggerProvider: anacrolix/torrent creates spans through the global
// tracer, and they must stay non-recording. Spans and metrics carry only
// counts, durations, booleans, status codes and fixed names, never a URL,
// token, key, name or address, because those hold the nCore passkey, the
// TorBox key and user tokens. Without Setup, or when it is off, every call
// here is a no-op.
package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

const (
	serviceName = "stremio-ncore-addon"
	// ShutdownTimeout bounds the final flush, however slow the collector.
	ShutdownTimeout = 2 * time.Second
	metricInterval  = 15 * time.Second
	// warnEvery is the least time between two warnings about export errors.
	warnEvery = time.Minute
)

// Config says whether telemetry is on. The exporters read the standard
// OTEL_EXPORTER_OTLP_* variables (endpoint, headers, timeout) themselves.
type Config struct {
	// Enabled is true when OTEL_EXPORTER_OTLP_ENDPOINT is set.
	Enabled bool
	// Version is the service.version resource attribute.
	Version string
	// Exporters replaces the OTLP exporters; tests use it. Setting it turns
	// telemetry on.
	Exporters *Exporters
}

// Exporters are the three destinations, in place of OTLP.
type Exporters struct {
	Spans   sdktrace.SpanExporter
	Metrics sdkmetric.Reader
	Logs    sdklog.Exporter
}

// Telemetry is a running setup. The zero value, and nil, are off.
type Telemetry struct {
	tp *sdktrace.TracerProvider
	mp *sdkmetric.MeterProvider
	lp *sdklog.LoggerProvider
}

// Setup builds the providers. It is off, and builds nothing, when cfg is
// neither enabled nor given exporters. It never blocks on the collector.
func Setup(cfg Config) (*Telemetry, error) {
	if !cfg.Enabled && cfg.Exporters == nil {
		return &Telemetry{}, nil
	}
	ex := cfg.Exporters
	ctx := context.Background()
	if ex == nil {
		var err error
		if ex, err = otlpExporters(ctx); err != nil {
			return nil, err
		}
	}
	// No host or process detectors: just what identifies the service.
	res := resource.NewSchemaless(
		attribute.String("service.name", serviceName),
		attribute.String("service.version", cfg.Version),
	)
	t := &Telemetry{
		tp: sdktrace.NewTracerProvider(
			sdktrace.WithSampler(sdktrace.AlwaysSample()),
			sdktrace.WithBatcher(ex.Spans),
			sdktrace.WithResource(res)),
		mp: sdkmetric.NewMeterProvider(sdkmetric.WithReader(ex.Metrics), sdkmetric.WithResource(res)),
		lp: sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewBatchProcessor(ex.Logs)), sdklog.WithResource(res)),
	}
	inst, err := newInstruments(t.mp.Meter(serviceName))
	if err != nil {
		_ = t.shutdown(ctx)
		return nil, err
	}
	// Export errors go to the stderr logger only: the default logger writes to
	// OTLP too, and an export error logged there would be exported again.
	otel.SetErrorHandler(newErrorHandler(slog.New(slog.NewTextHandler(os.Stderr, nil))))
	current.Store(&state{tracer: t.tp.Tracer(serviceName), inst: inst})
	return t, nil
}

func otlpExporters(ctx context.Context) (*Exporters, error) {
	spans, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, err
	}
	metrics, err := otlpmetrichttp.New(ctx)
	if err != nil {
		return nil, err
	}
	logs, err := otlploghttp.New(ctx)
	if err != nil {
		return nil, err
	}
	return &Exporters{
		Spans:   spans,
		Metrics: sdkmetric.NewPeriodicReader(metrics, sdkmetric.WithInterval(metricInterval)),
		Logs:    logs,
	}, nil
}

// LogHandler returns the handler that sends log records to OTLP, or nil when
// telemetry is off. Records carry the trace ID of the context they are
// logged with.
func (t *Telemetry) LogHandler() slog.Handler {
	if t == nil || t.lp == nil {
		return nil
	}
	return otelslog.NewHandler(serviceName, otelslog.WithLoggerProvider(t.lp))
}

// Shutdown flushes and stops the exporters, giving up after ShutdownTimeout.
// Spans and metrics are no-ops afterwards.
func (t *Telemetry) Shutdown() error {
	if t == nil || t.tp == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- t.shutdown(ctx) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return errors.New("telemetry flush timed out")
	}
}

func (t *Telemetry) shutdown(ctx context.Context) error {
	current.Store(nil)
	return errors.Join(t.tp.Shutdown(ctx), t.mp.Shutdown(ctx), t.lp.Shutdown(ctx))
}

// newErrorHandler logs export errors to l, at most one a minute.
func newErrorHandler(l *slog.Logger) otel.ErrorHandlerFunc {
	var mu sync.Mutex
	var last time.Time
	return func(err error) {
		mu.Lock()
		defer mu.Unlock()
		if !last.IsZero() && time.Since(last) < warnEvery {
			return
		}
		last = time.Now()
		l.Warn("OpenTelemetry export failed", "error", err)
	}
}

// state is what Setup installs; nil means off.
type state struct {
	tracer trace.Tracer
	inst   *instruments
}

var current atomic.Pointer[state]

var noopTracer = noop.NewTracerProvider().Tracer(serviceName)

// Attr is a span attribute. Use only the constructors below: they take the
// kinds of value that are safe to record.
type Attr = attribute.KeyValue

func Int(key string, v int) Attr              { return attribute.Int(key, v) }
func Int64(key string, v int64) Attr          { return attribute.Int64(key, v) }
func Bool(key string, v bool) Attr            { return attribute.Bool(key, v) }
func Str(key, fixed string) Attr              { return attribute.String(key, fixed) }
func Millis(key string, d time.Duration) Attr { return attribute.Int64(key, d.Milliseconds()) }

// Span is one operation. Its methods are no-ops when telemetry is off.
type Span struct{ s trace.Span }

// Start begins a span named name as a child of the span in ctx. Attributes
// may also be set later with Set.
func Start(ctx context.Context, name string, attrs ...Attr) (context.Context, Span) {
	tr := noopTracer
	if s := current.Load(); s != nil {
		tr = s.tracer
	}
	ctx, s := tr.Start(ctx, name, trace.WithAttributes(attrs...))
	return ctx, Span{s}
}

// SpanFrom returns the span in ctx, a no-op one when there is none.
func SpanFrom(ctx context.Context) Span { return Span{trace.SpanFromContext(ctx)} }

// Recording reports whether the span is exported.
func (s Span) Recording() bool { return s.s.IsRecording() }

// Set adds attributes.
func (s Span) Set(attrs ...Attr) { s.s.SetAttributes(attrs...) }

// Fail marks the span as failed. The status text is fixed: an error message
// could hold a URL or a name.
func (s Span) Fail() { s.s.SetStatus(codes.Error, "failed") }

// End finishes the span.
func (s Span) End() { s.s.End() }
