package telemetry

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Attribute values come from small fixed sets: a media type, a download
// target, an operation name, a details source. Never an ID or a name.
var secondsBuckets = metric.WithExplicitBucketBoundaries(0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30)

type instruments struct {
	streamList, ncore, torbox, play metric.Float64Histogram
	details, skipped                metric.Int64Counter
}

func newInstruments(m metric.Meter) (*instruments, error) {
	var i instruments
	var err error
	hist := func(dst *metric.Float64Histogram, name, desc string) {
		if err == nil {
			*dst, err = m.Float64Histogram(name, metric.WithUnit("s"), metric.WithDescription(desc), secondsBuckets)
		}
	}
	hist(&i.streamList, "addon.stream_list.duration", "Time to answer a stream list request.")
	hist(&i.ncore, "addon.ncore.duration", "Time of one nCore operation: login, page or torrent.")
	hist(&i.torbox, "addon.torbox.duration", "Time of one TorBox operation.")
	hist(&i.play, "addon.play.duration", "Time until a play request is ready to answer.")
	if err != nil {
		return nil, err
	}
	if i.details, err = m.Int64Counter("addon.torrent_details",
		metric.WithDescription("Torrent details by where they came from: disk, network or failed.")); err != nil {
		return nil, err
	}
	i.skipped, err = m.Int64Counter("addon.torrent_skipped",
		metric.WithDescription("Search results not downloaded because they name another episode."))
	return &i, err
}

func inst() *instruments {
	if s := current.Load(); s != nil {
		return s.inst
	}
	return nil
}

func record(h func(*instruments) metric.Float64Histogram, d time.Duration, kv ...attribute.KeyValue) {
	if i := inst(); i != nil {
		h(i).Record(context.Background(), d.Seconds(), metric.WithAttributes(kv...))
	}
}

// StreamList records a stream list request. typ is the media type, target
// "local" or "torbox".
func StreamList(d time.Duration, typ, target string) {
	record(func(i *instruments) metric.Float64Histogram { return i.streamList }, d,
		attribute.String("media_type", typ), attribute.String("target", target))
}

// Ncore records an nCore operation: "login", "page" or "torrent".
func Ncore(d time.Duration, operation string) {
	record(func(i *instruments) metric.Float64Histogram { return i.ncore }, d, attribute.String("operation", operation))
}

// Torbox records a TorBox operation, such as "checkcached" or "link".
func Torbox(d time.Duration, operation string) {
	record(func(i *instruments) metric.Float64Histogram { return i.torbox }, d, attribute.String("operation", operation))
}

// Play records a play request; target is "local" or "torbox".
func Play(d time.Duration, target string) {
	record(func(i *instruments) metric.Float64Histogram { return i.play }, d, attribute.String("target", target))
}

// TorrentDetails counts n torrents' details by source: "disk", "network" or
// "failed".
func TorrentDetails(source string, n int) {
	if i := inst(); i != nil && n > 0 {
		i.details.Add(context.Background(), int64(n), metric.WithAttributes(attribute.String("source", source)))
	}
}

// TorrentSkipped counts n results that were not downloaded.
func TorrentSkipped(n int) {
	if i := inst(); i != nil && n > 0 {
		i.skipped.Add(context.Background(), int64(n))
	}
}
