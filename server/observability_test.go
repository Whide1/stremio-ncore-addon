package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/server/internal/ncore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/stream"
	"github.com/Whide1/stremio-ncore-addon/server/internal/telemetry/telemetrytest"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torbox"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torboxstore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentstore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
)

// Recognisable secrets: none may reach a span, a metric or a log record.
const (
	secretPasskey  = "PASSKEY-SECRET-0123abcd"
	secretCookie   = "COOKIE-SECRET-4567efgh"
	secretNcoreUsr = "ncore-user-SECRET"
	secretNcorePwd = "ncore-pass-SECRET"
	secretTorbox   = "TORBOX-KEY-SECRET"
	secretCDN      = "CDN-LINK-SECRET-89ij"
	secretIP       = "203.0.113.77"
	secretUser     = "aliceapitoken0000000000000000000"
	// Names the search results and the title carry; kept out of spans and
	// metrics (the nCore ID is what identifies a torrent there).
	torrentTitle = "Secret Movie Title"
	torrentName  = "Secret.Movie.Title.2026.1080p.BluRay.mkv"
)

// observed runs the addon against local fakes of nCore, Cinemeta and TorBox
// and records every request they received.
type observed struct {
	router   http.Handler
	infoHash string

	// failTorbox makes TorBox's requestdl answer with a redirect whose
	// Location is unparsable and echoes the query (which holds the key).
	failTorbox atomic.Bool

	mu   sync.Mutex
	reqs []http.Header
}

func (o *observed) record(r *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.reqs = append(o.reqs, r.Header.Clone())
}

// startRecording turns telemetry on and sends all logs, debug included, to it.
func startRecording(t *testing.T) *telemetrytest.Recorder {
	t.Helper()
	rec := telemetrytest.Start(t)
	prev := slog.Default()
	slog.SetDefault(rec.Logger())
	t.Cleanup(func() { slog.SetDefault(prev) })
	return rec
}

func newObserved(t *testing.T) *observed { return newObservedWith(t, false) }

// newObservedWith is newObserved; hostile adds two nCore results whose
// .torrent cannot be fetched: one refuses the connection, one answers with a
// redirect whose Location is unparsable and echoes the query (the passkey).
func newObservedWith(t *testing.T, hostile bool) *observed {
	t.Helper()
	o := &observed{}
	file, infoHash := buildTorrent(t, t.TempDir(), torrentName, 32<<10)
	o.infoHash = infoHash

	var ncoreURL string
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close() // connection refused from now on
	result := func(id string) string {
		base := ncoreURL
		if id == "3" {
			base = deadURL
		}
		return fmt.Sprintf(`{"torrent_id":%q,"category":"hd_hun","release_name":%q,"details_url":"torrents.php?action=details&id=%s",`+
			`"download_url":%q,"freeleech":false,"imdb_id":"tt0000001","imdb_rating":"7.0","size":"1 GB","type":"movie","leechers":"0","seeders":"10"}`,
			id, "Secret.Movie.Title.2026", id, base+"/torrents.php?action=download&id="+id+"&key="+secretPasskey)
	}
	results := func() string {
		r := result("1") + "," + result("2")
		if hostile {
			r += "," + result("3") + "," + result("4")
		}
		return r
	}
	nc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.record(r)
		q := r.URL.Query()
		switch {
		case r.URL.Path == "/login.php":
			exp := time.Now().Add(24 * time.Hour).UTC().Format(http.TimeFormat)
			w.Header().Add("Set-Cookie", "pass="+secretCookie+"; expires="+exp+"; path=/")
			w.WriteHeader(http.StatusFound)
		case q.Get("jsons") == "true":
			if q.Get("miben") == "imdb" && q.Get("mire") == "tt0000001" {
				_, _ = w.Write([]byte("<html>No results</html>"))
				return
			}
			_, _ = w.Write([]byte(`{"results":[` + results() + `],"total_results":"2"}`))
		case q.Get("action") == "details":
			fmt.Fprintf(w, `<div class="download"><a href="torrents.php?action=download&id=%s&key=%s">x</a></div>`, q.Get("id"), secretPasskey)
		case q.Get("action") == "download" && q.Get("id") == "1":
			_, _ = w.Write(file)
		case q.Get("action") == "download" && q.Get("id") == "4":
			w.Header().Set("Location", "http://%zz/"+r.URL.RawQuery)
			w.WriteHeader(http.StatusFound)
		default:
			http.Error(w, "boom", http.StatusInternalServerError)
		}
	}))
	t.Cleanup(nc.Close)
	ncoreURL = nc.URL

	cm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.record(r)
		fmt.Fprintf(w, `{"meta":{"imdb_id":"tt0000001","name":%q,"type":"movie"}}`, torrentTitle)
	}))
	t.Cleanup(cm.Close)

	tb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.record(r)
		q := r.URL.Query()
		switch r.URL.Path {
		case "/v1/api/torrents/checkcached":
			fmt.Fprintf(w, `{"success":true,"data":[{"hash":%q}]}`, infoHash)
		case "/v1/api/torrents/mylist":
			if q.Get("id") == "" {
				_, _ = w.Write([]byte(`{"success":true,"data":[]}`))
				return
			}
			fmt.Fprintf(w, `{"success":true,"data":{"id":42,"hash":%q,"name":%q,"download_finished":true,"progress":1,"download_state":"cached",`+
				`"files":[{"id":3,"name":%q,"short_name":%q,"size":32768}]}}`, infoHash, torrentName, torrentName, torrentName)
		case "/v1/api/queued/getqueued":
			_, _ = w.Write([]byte(`{"success":true,"data":[]}`))
		case "/v1/api/torrents/createtorrent":
			fmt.Fprintf(w, `{"success":true,"data":{"torrent_id":42,"hash":%q}}`, infoHash)
		case "/v1/api/torrents/requestdl":
			if o.failTorbox.Load() {
				w.Header().Set("Location", "http://%zz/"+r.URL.RawQuery)
				w.WriteHeader(http.StatusFound)
				return
			}
			fmt.Fprintf(w, `{"success":true,"data":"https://cdn.torbox.test/%s/movie.mkv"}`, secretCDN)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(tb.Close)

	d := dbtest.Fixture(t)
	if _, err := d.Exec(`UPDATE configuration SET download_target = 'torbox', torbox_api_key = ?`, secretTorbox); err != nil {
		t.Fatal(err)
	}
	users := &user.Store{DB: d}
	cfg := &config.Store{DB: d, Users: users, HTTPSPort: 3443, LocalIPHostname: "local-ip.medicmobile.org"}
	client := ncore.New(nc.URL, secretNcoreUsr, secretNcorePwd)
	client.UseDetailsDir(t.TempDir())
	store := &torrentstore.Store{DB: d, Ncore: torrentstore.NewNcoreSource(client)}
	torboxClient := &torbox.Client{BaseURL: tb.URL}
	o.router = newRouter(Deps{
		Auth:        &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: d}},
		Users:       users,
		Config:      cfg,
		Torbox:      torboxClient,
		Ncore:       client,
		Cinemeta:    &stream.Cinemeta{BaseURL: cm.URL},
		Torrents:    store,
		TorboxStore: &torboxstore.Store{DB: d, Torbox: torboxClient, Config: cfg, Ncore: store.Ncore},
		Web:         testWeb,
	})
	return o
}

func (o *observed) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Forwarded-For", secretIP)
	// An incoming trace must be ignored, and never passed on.
	req.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	req.Header.Set("tracestate", "a=b")
	req.Header.Set("baggage", "k=v")
	rec := httptest.NewRecorder()
	o.router.ServeHTTP(rec, req)
	return rec
}

// run is a stream list by title (IMDb finds nothing), a stream list by IMDb
// (one torrent from disk, one failing download) and a TorBox play.
func (o *observed) run(t *testing.T) {
	t.Helper()
	for _, id := range []string{"tt0000001", "tt0000002"} {
		if rec := o.get(t, "/api/auth/"+secretUser+"/stream/movie/"+id); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"streams"`) {
			t.Fatalf("stream list %s = %d %s", id, rec.Code, rec.Body)
		}
	}
	q := url.Values{"type": {"movie"}, "imdbId": {"tt0000001"}, "torrentSourceId": {"1"}, "infoHash": {o.infoHash}, "filePath": {torrentName}}
	rec := o.get(t, "/api/auth/"+secretUser+"/stream?"+q.Encode())
	if rec.Code != http.StatusFound || !strings.Contains(rec.Header().Get("Location"), secretCDN) {
		t.Fatalf("play = %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
}

func TestTelemetryHoldsNoSecrets(t *testing.T) {
	rec := startRecording(t)
	o := newObservedWith(t, true)
	o.run(t)
	// A failing TorBox call: the redirect's Location echoes the key.
	o.failTorbox.Store(true)
	q := url.Values{"type": {"movie"}, "imdbId": {"tt0000001"}, "torrentSourceId": {"1"}, "infoHash": {o.infoHash}, "filePath": {torrentName}}
	failed := o.get(t, "/api/auth/"+secretUser+"/stream?"+q.Encode())
	if failed.Code < 400 {
		t.Fatalf("play with a failing TorBox = %d, want an error", failed.Code)
	}
	for _, secret := range []string{secretTorbox, secretPasskey} {
		if strings.Contains(failed.Body.String(), secret) || strings.Contains(fmt.Sprint(failed.Header()), secret) {
			t.Errorf("the failed play's response holds %q", secret)
		}
	}
	// The refused connection and the redirect failed their torrent spans.
	var failedTorrents int
	for _, s := range rec.Spans() {
		if s.Name == "ncore.torrent" && s.Failed {
			failedTorrents++
		}
	}
	if failedTorrents < 3 {
		t.Errorf("%d failed torrent downloads, want the 500, the refusal and the bad redirect", failedTorrents)
	}

	all := rec.Dump()
	for _, secret := range []string{secretPasskey, secretCookie, secretNcoreUsr, secretNcorePwd, secretTorbox, secretCDN, secretIP, secretUser} {
		if strings.Contains(all, secret) {
			t.Errorf("telemetry holds %q", secret)
		}
	}
	signals := rec.DumpSignals()
	for _, name := range []string{torrentTitle, torrentName, "Secret.Movie", "http://", "https://", "tt0000001"} {
		if strings.Contains(signals, name) {
			t.Errorf("a span or metric holds %q", name)
		}
	}
	if len(rec.LogBodies()) == 0 {
		t.Error("no log record was exported: the test would prove nothing about logs")
	}
}

func TestNoTraceHeadersAreSentOrTrusted(t *testing.T) {
	rec := startRecording(t)
	o := newObserved(t)
	o.run(t)

	if len(o.reqs) == 0 {
		t.Fatal("the fakes got no request")
	}
	for _, h := range o.reqs {
		for _, name := range []string{"Traceparent", "Tracestate", "Baggage"} {
			if h.Get(name) != "" {
				t.Errorf("a request to a fake carried %s", name)
			}
		}
	}
	if strings.Contains(rec.Dump(), "0af7651916cd43dd8448eb211c80319c") {
		t.Error("the incoming trace ID was adopted")
	}
}

func TestSpanTree(t *testing.T) {
	rec := startRecording(t)
	o := newObserved(t)
	o.run(t)

	parents := map[string]map[string]bool{} // span name → parent names seen
	byName := map[string][]telemetrytest.Span{}
	for _, s := range rec.Spans() {
		if parents[s.Name] == nil {
			parents[s.Name] = map[string]bool{}
		}
		parents[s.Name][s.Parent] = true
		byName[s.Name] = append(byName[s.Name], s)
	}
	for name, parent := range map[string]string{
		"stream.list":         "",
		"ncore.search":        "stream.list",
		"ncore.login":         "ncore.search",
		"ncore.page":          "ncore.search",
		"ncore.torrent":       "ncore.search",
		"cinemeta.lookup":     "stream.list",
		"torbox.availability": "stream.list",
		"torbox.checkcached":  "torbox.availability",
		"torbox.mylist":       "torbox.availability",
		"torbox.play":         "",
		"torbox.ensure":       "torbox.play",
		"torbox.link":         "torbox.play",
	} {
		if len(parents[name]) != 1 || !parents[name][parent] {
			t.Errorf("span %s has parents %v, want only %q", name, parents[name], parent)
		}
	}
	if len(parents) != 12 {
		t.Errorf("spans = %v", parents)
	}

	lists := byName["stream.list"]
	if len(lists) != 2 {
		t.Fatalf("%d stream lists", len(lists))
	}
	speculated := 0
	for _, s := range lists {
		if s.Attrs["media_type"].AsString() != "movie" || s.Attrs["target"].AsString() != "torbox" || s.Attrs["streams"].AsInt64() != 1 {
			t.Errorf("stream.list attributes = %v", s.Attrs)
		}
		if s.Attrs["speculated"].AsBool() {
			speculated++
		}
	}
	if speculated != 1 {
		t.Errorf("%d speculated lists, want 1", speculated)
	}
	var ok, failed int
	for _, s := range byName["ncore.torrent"] {
		if s.Attrs["queue_ms"].Type().String() != "INT64" || s.Attrs["attempts"].AsInt64() < 1 || s.Attrs["ncore_id"].AsString() == "" {
			t.Errorf("ncore.torrent attributes = %v", s.Attrs)
		}
		if s.Failed {
			failed++
			if s.Attrs["status"].AsInt64() != 500 {
				t.Errorf("failed torrent status = %v", s.Attrs["status"])
			}
		} else {
			ok++
		}
	}
	// The first list downloads both, the second finds the good one on disk.
	if ok != 1 || failed != 2 {
		t.Errorf("torrents: %d fine, %d failed", ok, failed)
	}
	for _, s := range byName["ncore.search"] {
		if s.Attrs["by"].AsString() == "" || s.Attrs["results"].AsInt64() > 2 {
			t.Errorf("ncore.search attributes = %v", s.Attrs)
		}
	}
	for _, s := range byName["torbox.checkcached"] {
		if s.Attrs["hashes"].AsInt64() != 1 || s.Attrs["cached"].AsInt64() != 1 {
			t.Errorf("torbox.checkcached attributes = %v", s.Attrs)
		}
	}
	if s := byName["torbox.play"][0]; !s.Attrs["finished"].AsBool() || s.Attrs["range"].AsBool() {
		t.Errorf("torbox.play attributes = %v", s.Attrs)
	}
	if s := byName["torbox.ensure"][0]; !s.Attrs["uploaded"].AsBool() {
		t.Errorf("torbox.ensure attributes = %v", s.Attrs)
	}
}

func TestMetricNames(t *testing.T) {
	rec := startRecording(t)
	o := newObserved(t)
	o.run(t)

	got := map[string]bool{}
	for _, sm := range rec.Metrics().ScopeMetrics {
		for _, m := range sm.Metrics {
			got[m.Name] = true
		}
	}
	for _, name := range []string{
		"addon.stream_list.duration", "addon.ncore.duration", "addon.torbox.duration", "addon.play.duration", "addon.torrent_details",
	} {
		if !got[name] {
			t.Errorf("metric %s was not recorded; got %v", name, got)
		}
	}
}
