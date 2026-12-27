# Opt-in OpenTelemetry with Grafana LGTM

Branch: `fix/stream-list-quality`. Start only after `2026-12-27-stream-list-speed.md` is done: both touch
the same files. Goal: see why one stream list or play was slow, and compare before and after, locally.

## Rules that must hold

1. **Off by default.** Without `OTEL_EXPORTER_OTLP_ENDPOINT` nothing is exported, no goroutine starts, and
   spans and metrics are no-ops.
2. **Never call `otel.SetTracerProvider`, `otel.SetMeterProvider`, `otel.SetTextMapPropagator` or
   `global.SetLoggerProvider`.** `anacrolix/torrent` creates spans through the global tracer (WebRTC and
   tracker code) and would export data we do not control. The providers stay inside
   `internal/telemetry`. A test checks that the global tracer still gives non-recording spans after setup.
3. **No secrets.** Do not use `otelhttp` or any automatic HTTP instrumentation: it records URLs, and ours
   carry the nCore passkey, the TorBox key and user tokens. Spans are hand-written. Attributes are only
   counts, durations, booleans, HTTP status codes, media type, nCore torrent ID and target (`local` or
   `torbox`). Never a URL, path with a token, token, cookie, key, CDN link, username, IP address, search text
   or torrent name.
4. Do not use `span.RecordError(err)` or put `err.Error()` in a status: set the status to error with a
   fixed text.
5. **No propagation.** Ignore incoming `traceparent` headers, and never add trace headers to requests to
   nCore, TorBox or Cinemeta.
6. A collector that is down or slow must never slow down or fail a request, startup or shutdown.

## 1. `internal/telemetry`

- `Setup(ctx, …)` builds OTLP/HTTP exporters for traces, metrics and logs, with `service.name`
  `stremio-ncore-addon` and `service.version` `manifest.Version` (pass it in to avoid an import cycle). The
  exporters read the other standard `OTEL_EXPORTER_OTLP_*` variables themselves. No host or process
  detectors. Batch span processor, periodic metric reader (15 s), batch log processor. Sample everything.
- A small helper starts a span from a context and is a no-op before `Setup` or when off.
- Export errors go to the stderr logger only (never into the OTLP log handler, which would loop), at most
  one warning a minute.
- `env` gets the endpoint: it must be a valid http(s) URL when set. An invalid one is a startup validation
  error like the others.
- Shutdown flushes with its own 2 s limit, as the last step of the existing 8 s budget in `shutdown.go`.
  Check that the total still fits.

Dependencies: `go.opentelemetry.io/otel`, `sdk`, `sdk/metric`, `sdk/log`, the `otlptracehttp`,
`otlpmetrichttp` and `otlploghttp` exporters, and `contrib/bridges/otelslog`. Current versions: 1.48.0, 0.24.0
for `otlploghttp`, 0.21.1 for `otelslog`. Check that `anacrolix/torrent` still builds and its tests in our
repo pass after the bump. Report the change in binary size.

## 2. Spans

```
stream.list            media type, target, number of streams, speculated yes/no
├─ ncore.search        by (imdb|name), results, skipped, from_disk, downloaded, failed
│  ├─ ncore.login      only when it logs in
│  ├─ ncore.page       page number, status
│  └─ ncore.torrent    one per download: nCore ID, status, queue_ms, attempts
├─ cinemeta.lookup
└─ torbox.availability
   ├─ torbox.checkcached
   └─ torbox.mylist

torbox.play            finished yes/no, whether a Range header came in
├─ torbox.ensure       uploaded yes/no
└─ torbox.link

local.open             until the torrent and file are ready, not the hours of streaming
```

`ncore.torrent` starts when the download is requested, so time in the batch queue is visible.

## 3. Metrics

Histograms in seconds with explicit buckets from 0.05 to 30: `addon.stream_list.duration` (media type,
target), `addon.ncore.duration` (operation: login, page, torrent), `addon.torbox.duration` (operation),
`addon.play.duration` (target). Counters: `addon.torrent_details` (source: disk, network, failed) and
`addon.torrent_skipped`. Attributes only from small fixed sets: never an ID.

## 4. Logs

When telemetry is on, slog writes to stderr as today and also to OTLP through `otelslog`, with the same
minimum level. Calls inside a request should use the `…Context` slog functions where a context is at hand
in the files this plan touches, so log lines carry the trace ID. Do not sweep the whole code base.

## 5. Compose and Grafana

- `compose.yaml`: service `lgtm`, `profiles: [observability]`, image `grafana/otel-lgtm:0.44.0` (pinned),
  ports `127.0.0.1:3001:3000` (Grafana) and `127.0.0.1:4318:4318` (for `go run`), volume `lgtm-data:/data`,
  `PROMETHEUS_EXTRA_ARGS=--storage.tsdb.retention.time=30d`, Grafana analytics and update checks off. Do not make
  `server` depend on it. Plain `docker compose up` must behave exactly as before.
- Folder `observability/`: dashboard provisioning file and one dashboard JSON, mounted read-only as the
  image's README describes (`/otel-lgtm/grafana/conf/provisioning/dashboards/custom.yaml` and
  `…/custom/`), set as the home dashboard.
- Datasource UIDs in the image: `prometheus`, `tempo`, `loki`.
- Dashboard panels: stream list time (median and slowest), time per nCore and TorBox operation, torrent
  details from disk against network, recent `stream.list` traces with the slowest first, recent warnings and
  errors.
- `.env.example`: a commented `OTEL_EXPORTER_OTLP_ENDPOINT=http://lgtm:4318`.

## 6. Tests

- Off: no exporter is built and spans do not record.
- Rule 2, as above.
- **Secret test:** with in-memory exporters, run a stream list (IMDb and title search, a failed
  download, a login) and a TorBox play against the local fakes with recognisable passkey, cookie, password,
  TorBox key, user token, username, CDN link and client IP. Serialise every span, metric and log record and fail when any of
  them appears.
- No outgoing request to a fake carries `traceparent`, `tracestate` or `baggage`.
- A collector that hangs: a request still finishes at once and shutdown stays within its limit.
- Span tree of a stream list: parents and names as in section 2.

## 7. Docs

`server/README.md`: a short "Observability" section: how to turn it on, the Grafana address and default
login (`admin` / `admin`, reachable from this machine only), what is and is not recorded, how to delete the
data. `CLAUDE.md`: one safety bullet with rules 2 and 3.

## Checks

From `server/`: `gofmt -l .` (empty), `go vet ./...`, `go test -race -count=1 ./...`. From the root:
`docker compose config -q`, with and without `--profile observability`.
