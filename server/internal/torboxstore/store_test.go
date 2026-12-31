package torboxstore

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torbox"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentfile"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
)

const (
	infoHash  = "abcdef1234567890abcdef1234567890abcdef12"
	sourceID  = "1234567"
	movieName = "The.Movie.2026"
	apiKey    = "TORBOX-SECRET-KEY"
)

var torrentBytes = []byte("torrent-file")

// --- fake nCore --------------------------------------------------------------

type fakeNcore struct {
	urls, downloads atomic.Int32
	panics          atomic.Bool // Download panics while set
	name            string      // torrent name; default movieName
}

func (f *fakeNcore) TorrentURLByID(_ context.Context, id string) (string, error) {
	f.urls.Add(1)
	return "https://ncore.test/" + id, nil
}

func (f *fakeNcore) SeedRequiredInfoHashes(context.Context) ([]string, error) { return nil, nil }

func (f *fakeNcore) Download(_ context.Context, url string) ([]byte, *torrentfile.Details, error) {
	f.downloads.Add(1)
	if f.panics.Load() {
		panic("nCore parser exploded")
	}
	if url != "https://ncore.test/"+sourceID {
		return nil, nil, errors.New("unexpected url " + url)
	}
	return torrentBytes, &torrentfile.Details{InfoHash: infoHash, Name: cmp.Or(f.name, movieName)}, nil
}

// --- fake TorBox -------------------------------------------------------------

type apiFile struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	ShortName string `json:"short_name"`
	Size      int64  `json:"size"`
}

type apiTorrent struct {
	ID               int64     `json:"id"`
	Hash             string    `json:"hash"`
	Name             string    `json:"name"`
	DownloadFinished bool      `json:"download_finished"`
	Progress         float64   `json:"progress"`
	DownloadState    string    `json:"download_state"`
	Active           bool      `json:"active"`
	CreatedAt        any       `json:"created_at,omitempty"`
	CachedAt         any       `json:"cached_at"`
	Eta              any       `json:"eta,omitempty"`
	Files            []apiFile `json:"files"`
}

type apiQueued struct {
	ID        int64  `json:"id"`
	Hash      string `json:"hash"`
	Name      string `json:"name"`
	CreatedAt string `json:"created_at,omitempty"`
}

type upload struct {
	key, name string
	file      []byte
}

type fakeTorbox struct {
	mu        sync.Mutex
	torrents  map[int64]apiTorrent
	nextID    int64
	queue     []apiQueued
	full      bool   // createtorrent queues the upload
	noQueueID bool   // and does not name the queue entry
	loseQueue bool   // and the entry never shows up
	createErr string // TorBox error code returned by createtorrent
	getErr    string // TorBox error code returned by mylist?id=
	listErr   string // TorBox error code returned by mylist
	queueErr  string // TorBox error code returned by getqueued
	uploads   []upload
	gets      []int64
	lists     int
	gate      chan struct{} // when set, createtorrent waits for it to close
	// appearOnCreate is a torrent somebody else adds while createtorrent runs:
	// the upload is then refused as a duplicate.
	appearOnCreate *apiTorrent
	dropCreate     bool // createtorrent never answers: the connection breaks
	// createAnswer replaces the answer of createtorrent after the upload was
	// carried out, like a gateway in front of TorBox can.
	createAnswer func(w http.ResponseWriter)

	controls   []string          // "delete:7", "stop_seeding:7", "resume:7", "queue-start:900", "queue-delete:900", in order
	controlErr map[string]string // operation -> TorBox error code, e.g. "stop_seeding"
	badBody    []string          // control bodies that were not exactly the two expected fields
	// slots, when set, refuses to start a queue entry or to resume a torrent
	// while that many torrents are active.
	slots *int
	// lateSlots is how many more times that is refused although a slot is free:
	// TorBox has not released it yet.
	lateSlots int
	// lostAnswer: TorBox carries out these operations, but a gateway answers.
	lostAnswer map[string]bool
	// idleResume: an accepted resume does not make the torrent active.
	idleResume bool
	// beforeControl runs before a control is carried out.
	beforeControl func(name string)
	// afterControl runs once a control was carried out, before its answer.
	afterControl func()
	requests     int
	// blockList makes mylist (the list) wait until the request is canceled.
	blockList   bool
	listStarted chan struct{} // receives one value per blocked list
	keys        map[string]bool
}

func newFakeTorbox(t *testing.T) (*fakeTorbox, *torbox.Client) {
	f := &fakeTorbox{torrents: map[int64]apiTorrent{}, nextID: 5, keys: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, &torbox.Client{BaseURL: srv.URL}
}

func fail(w http.ResponseWriter, code string) {
	_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": code, "detail": "failed with " + code})
}

func ok(w http.ResponseWriter, data any) {
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": data})
}

func gatewayTimeout(w http.ResponseWriter) {
	w.WriteHeader(http.StatusGatewayTimeout)
	_, _ = io.WriteString(w, "<html>gateway time-out</html>")
}

func (f *fakeTorbox) serve(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	f.requests++
	f.mu.Unlock()
	switch {
	case r.Method == "POST" && (r.URL.Path == "/v1/api/torrents/controltorrent" || r.URL.Path == "/v1/api/queued/controlqueued"):
		f.control(w, r)
	case r.Method == "POST" && r.URL.Path == "/v1/api/torrents/createtorrent":
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			fail(w, "BAD_FORM")
			return
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			fail(w, "NO_FILE")
			return
		}
		b, _ := io.ReadAll(file)
		f.mu.Lock()
		f.keys[key] = true
		f.uploads = append(f.uploads, upload{key: key, name: r.FormValue("name"), file: b})
		gate := f.gate
		f.mu.Unlock()
		if gate != nil {
			<-gate
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.dropCreate {
			panic(http.ErrAbortHandler)
		}
		if f.appearOnCreate != nil {
			f.torrents[f.appearOnCreate.ID] = *f.appearOnCreate
			fail(w, "DOWNLOAD_EXISTS")
			return
		}
		if f.createErr != "" {
			fail(w, f.createErr)
			return
		}
		if slices.ContainsFunc(f.queue, func(q apiQueued) bool { return strings.EqualFold(q.Hash, infoHash) }) {
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": "DIFF_ISSUE", "detail": "Download already queued."})
			return
		}
		if f.full {
			q := apiQueued{ID: 900 + int64(len(f.uploads)), Hash: strings.ToUpper(infoHash), Name: r.FormValue("name")}
			if !f.loseQueue {
				f.queue = append(f.queue, q)
			}
			data := map[string]any{"hash": q.Hash, "queued_id": q.ID}
			if f.noQueueID {
				delete(data, "queued_id")
			}
			ok(w, data)
			return
		}
		id := f.nextID
		f.nextID++
		f.torrents[id] = apiTorrent{ID: id, Hash: strings.ToUpper(infoHash), Name: r.FormValue("name"), DownloadState: "downloading", Files: []apiFile{}}
		if f.createAnswer != nil {
			f.createAnswer(w)
			return
		}
		ok(w, map[string]any{"torrent_id": id, "hash": strings.ToUpper(infoHash)})
	case r.Method == "GET" && r.URL.Path == "/v1/api/torrents/mylist":
		f.mu.Lock()
		defer f.mu.Unlock()
		f.keys[key] = true
		if s := r.URL.Query().Get("id"); s != "" {
			id, _ := strconv.ParseInt(s, 10, 64)
			f.gets = append(f.gets, id)
			if f.getErr != "" {
				fail(w, f.getErr)
				return
			}
			tor, found := f.torrents[id]
			if !found {
				fail(w, "ITEM_NOT_FOUND")
				return
			}
			ok(w, tor)
			return
		}
		f.lists++
		if f.blockList {
			started := f.listStarted
			f.mu.Unlock()
			if started != nil {
				started <- struct{}{}
			}
			<-r.Context().Done()
			f.mu.Lock()
			return
		}
		if f.listErr != "" {
			fail(w, f.listErr)
			return
		}
		list := []apiTorrent{}
		for _, tor := range f.torrents {
			list = append(list, tor)
		}
		ok(w, list)
	case r.Method == "GET" && r.URL.Path == "/v1/api/queued/getqueued":
		f.mu.Lock()
		defer f.mu.Unlock()
		f.keys[key] = true
		if f.queueErr != "" {
			fail(w, f.queueErr)
			return
		}
		ok(w, append([]apiQueued{}, f.queue...))
	default:
		http.NotFound(w, r)
	}
}

// control serves controltorrent and controlqueued. Like TorBox, a stopped
// torrent is no longer active and a started queue entry becomes an active
// torrent.
func (f *fakeTorbox) control(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	op, _ := body["operation"].(string)
	f.mu.Lock()
	before := f.beforeControl
	f.mu.Unlock()
	if before != nil {
		before(op)
	}
	f.mu.Lock()
	code := f.controlLocked(r.URL.Path, string(raw), body)
	after, lost := f.afterControl, f.lostAnswer[op]
	f.mu.Unlock()
	if code != "" {
		fail(w, code)
		return
	}
	if after != nil {
		after()
	}
	if lost {
		gatewayTimeout(w)
		return
	}
	ok(w, nil)
}

// slotLocked reports whether another torrent can become active.
func (f *fakeTorbox) slotLocked() bool {
	if f.lateSlots > 0 {
		f.lateSlots--
		return false
	}
	active := 0
	for _, t := range f.torrents {
		if t.Active {
			active++
		}
	}
	return f.slots == nil || active < *f.slots
}

// controlLocked carries out one control and returns TorBox's error code or "".
func (f *fakeTorbox) controlLocked(path, raw string, body map[string]any) string {
	idField := "torrent_id"
	if path == "/v1/api/queued/controlqueued" {
		idField = "queued_id"
	}
	op, _ := body["operation"].(string)
	idf, _ := body[idField].(float64)
	id := int64(idf)
	if len(body) != 2 || id <= 0 || op == "" {
		f.badBody = append(f.badBody, raw)
	}
	name := op
	if idField == "queued_id" {
		name = "queue-" + op
	}
	f.controls = append(f.controls, fmt.Sprintf("%s:%d", name, id))
	if code := f.controlErr[name]; code != "" {
		return code
	}
	switch name {
	case "delete":
		delete(f.torrents, id)
	case "stop_seeding":
		t, found := f.torrents[id]
		if !found {
			return "ITEM_NOT_FOUND"
		}
		t.Active = false
		f.torrents[id] = t
	case "resume":
		t, found := f.torrents[id]
		if !found {
			return "ITEM_NOT_FOUND"
		}
		if !f.slotLocked() {
			return "ACTIVE_LIMIT"
		}
		t.Active = !f.idleResume
		f.torrents[id] = t
	case "queue-delete":
		f.queue = slices.DeleteFunc(f.queue, func(q apiQueued) bool { return q.ID == id })
	case "queue-start":
		if !f.slotLocked() {
			return "ACTIVE_LIMIT"
		}
		for i, q := range f.queue {
			if q.ID == id {
				f.queue = slices.Delete(f.queue, i, i+1)
				nid := f.nextID
				f.nextID++
				f.torrents[nid] = apiTorrent{ID: nid, Hash: q.Hash, Name: q.Name, Active: true, DownloadState: "downloading", Files: []apiFile{}}
			}
		}
	}
	return ""
}

func (f *fakeTorbox) controlsDone() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.controls)
}

func (f *fakeTorbox) put(tor apiTorrent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if tor.Files == nil {
		tor.Files = []apiFile{}
	}
	f.torrents[tor.ID] = tor
}

func (f *fakeTorbox) set(fn func(*fakeTorbox)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeTorbox) listCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lists
}

func (f *fakeTorbox) uploadCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.uploads)
}

// --- env ---------------------------------------------------------------------

type env struct {
	store *Store
	db    *sql.DB
	tb    *fakeTorbox
	nc    *fakeNcore
}

func newEnv(t *testing.T) env {
	t.Helper()
	d := dbtest.Fixture(t)
	if _, err := d.Exec(`UPDATE configuration SET download_target = 'torbox', torbox_api_key = ?`, apiKey); err != nil {
		t.Fatal(err)
	}
	tb, client := newFakeTorbox(t)
	nc := &fakeNcore{}
	s := &Store{
		DB:     d,
		Torbox: client,
		Config: &config.Store{DB: d, Users: &user.Store{DB: d}},
		Ncore:  nc,
	}
	return env{store: s, db: d, tb: tb, nc: nc}
}

// ensure is Ensure with uploads allowed, for a torrent expected to be active.
func (e env) ensure(ctx context.Context, infoHash, sourceID string) (*torbox.Torrent, error) {
	res, err := e.store.Ensure(ctx, infoHash, sourceID, true)
	if err == nil && res.Torrent == nil {
		return nil, fmt.Errorf("not active: %+v", res)
	}
	return res.Torrent, err
}

func (e env) mapping(t *testing.T) (int64, bool) {
	t.Helper()
	var id int64
	err := e.db.QueryRow(`SELECT torbox_id FROM torbox_torrents WHERE info_hash = ?`, infoHash).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return id, true
}

func (e env) neverAskedForTorrentZero(t *testing.T) {
	t.Helper()
	e.tb.mu.Lock()
	defer e.tb.mu.Unlock()
	if slices.Contains(e.tb.gets, 0) {
		t.Error("asked TorBox for torrent 0")
	}
}

func (e env) insertMapping(t *testing.T, hash string, id, createdAt int64) {
	t.Helper()
	if _, err := e.db.Exec(`INSERT INTO torbox_torrents (info_hash, torbox_id, created_at) VALUES (?, ?, ?)`, hash, id, createdAt); err != nil {
		t.Fatal(err)
	}
}

// --- Ensure ------------------------------------------------------------------

func TestEnsureUploadsAndStoresMapping(t *testing.T) {
	e := newEnv(t)
	tor, err := e.ensure(context.Background(), infoHash, sourceID)
	if err != nil {
		t.Fatal(err)
	}
	if tor.ID != 5 || tor.Name != movieName {
		t.Fatalf("got %+v", tor)
	}
	e.tb.mu.Lock()
	uploads := e.tb.uploads
	e.tb.mu.Unlock()
	if len(uploads) != 1 {
		t.Fatalf("uploads = %d", len(uploads))
	}
	u := uploads[0]
	if u.key != apiKey || u.name != movieName || !bytes.Equal(u.file, torrentBytes) {
		t.Fatalf("upload = %+v", u)
	}
	if id, ok := e.mapping(t); !ok || id != 5 {
		t.Fatalf("mapping = %d, %v", id, ok)
	}
}

func TestEnsureRefusesAReplacedTorrent(t *testing.T) {
	e := newEnv(t)
	other := strings.Repeat("ab", 20)
	_, err := e.ensure(context.Background(), other, sourceID)
	if err == nil || !strings.Contains(err.Error(), "has info hash "+infoHash+", expected "+other) {
		t.Fatalf("err = %v", err)
	}
	if e.tb.uploadCount() != 0 {
		t.Fatal("a torrent with another info hash was uploaded")
	}
	if _, ok := e.mapping(t); ok {
		t.Fatal("mapping stored")
	}
	if _, err := e.ensure(context.Background(), strings.ToUpper(infoHash), sourceID); err != nil {
		t.Fatalf("upper-case hash: %v", err)
	}
}

func TestEnsureUsesMappingWithoutReuploading(t *testing.T) {
	e := newEnv(t)
	e.insertMapping(t, infoHash, 5, 1)
	e.tb.put(apiTorrent{ID: 5, Hash: infoHash, Name: movieName, DownloadState: "downloading"})
	tor, err := e.ensure(context.Background(), infoHash, sourceID)
	if err != nil || tor.ID != 5 {
		t.Fatalf("got %+v, %v", tor, err)
	}
	if e.tb.uploadCount() != 0 || e.nc.downloads.Load() != 0 || e.nc.urls.Load() != 0 {
		t.Fatalf("re-uploaded: uploads %d, downloads %d", e.tb.uploadCount(), e.nc.downloads.Load())
	}
}

func TestEnsureReuploadsWhenMappedTorrentIsGone(t *testing.T) {
	e := newEnv(t)
	e.insertMapping(t, infoHash, 5, 1)
	e.tb.set(func(f *fakeTorbox) { f.nextID = 9 })
	tor, err := e.ensure(context.Background(), infoHash, sourceID)
	if err != nil || tor.ID != 9 {
		t.Fatalf("got %+v, %v", tor, err)
	}
	if id, _ := e.mapping(t); id != 9 {
		t.Fatalf("mapping = %d", id)
	}
}

func TestEnsureDoesNotReuploadWhenLookupFails(t *testing.T) {
	e := newEnv(t)
	e.insertMapping(t, infoHash, 5, 1)
	e.tb.set(func(f *fakeTorbox) { f.getErr = "RATE_LIMIT_EXCEEDED" })
	_, err := e.ensure(context.Background(), infoHash, sourceID)
	if err == nil || !strings.Contains(err.Error(), "RATE_LIMIT_EXCEEDED") {
		t.Fatalf("err = %v", err)
	}
	if e.tb.uploadCount() != 0 {
		t.Fatal("uploaded")
	}
	if id, _ := e.mapping(t); id != 5 {
		t.Fatalf("mapping = %d", id)
	}
}

func TestEnsureReusesExistingTorrentOnDuplicate(t *testing.T) {
	for _, code := range []string{"DOWNLOAD_EXISTS", "DUPLICATE_ITEM"} {
		t.Run(code, func(t *testing.T) {
			e := newEnv(t)
			e.tb.set(func(f *fakeTorbox) { f.createErr = code })
			e.tb.put(apiTorrent{ID: 11, Hash: strings.ToUpper(infoHash), Name: movieName, DownloadState: "downloading"})
			tor, err := e.ensure(context.Background(), infoHash, sourceID)
			if err != nil || tor.ID != 11 {
				t.Fatalf("got %+v, %v", tor, err)
			}
			if id, _ := e.mapping(t); id != 11 {
				t.Fatalf("mapping = %d", id)
			}
		})
	}
}

func TestEnsureDuplicateWithoutMatchRethrows(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.createErr = "DOWNLOAD_EXISTS" })
	_, err := e.ensure(context.Background(), infoHash, sourceID)
	if err == nil || !strings.Contains(err.Error(), "DOWNLOAD_EXISTS") {
		t.Fatalf("err = %v", err)
	}
	if _, ok := e.mapping(t); ok {
		t.Fatal("mapping stored")
	}
}

func TestEnsureRethrowsOtherCreateErrors(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.createErr = "ACTIVE_LIMIT" })
	_, err := e.ensure(context.Background(), infoHash, sourceID)
	if err == nil || !strings.Contains(err.Error(), "ACTIVE_LIMIT") {
		t.Fatalf("err = %v", err)
	}
	// Only the lookup before the upload: a refusal is not followed by another.
	if n := e.tb.listCount(); n != 1 {
		t.Fatalf("mylist was read %d times, want 1", n)
	}
	if _, ok := e.mapping(t); ok {
		t.Fatal("mapping stored")
	}
}

func TestEnsureNotFoundAfterUpload(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.createErr = "" })
	// The upload succeeds but the torrent vanishes before the re-read.
	e.tb.set(func(f *fakeTorbox) { f.getErr = "ITEM_NOT_FOUND" })
	_, err := e.ensure(context.Background(), infoHash, sourceID)
	var he *httpx.Error
	if !errors.As(err, &he) || he.Status != 502 || he.Message != "TorBox torrent 5 for "+infoHash+" could not be found" {
		t.Fatalf("err = %#v", err)
	}
}

func TestEnsureQueued(t *testing.T) {
	for name, noID := range map[string]bool{"named entry": false, "unnamed entry": true} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.tb.set(func(f *fakeTorbox) { f.full, f.noQueueID = true, noID })
			// The second call finds the row and the queue entry.
			for range 2 {
				res, err := e.store.Ensure(context.Background(), infoHash, sourceID, true)
				if err != nil || res != (Result{QueuedID: 901}) || res.Missing() {
					t.Fatalf("got %+v, %v", res, err)
				}
			}
			if id, ok := e.mapping(t); !ok || id != 0 {
				t.Fatalf("mapping = %d, %v; want 0", id, ok)
			}
			if n := e.tb.uploadCount(); n != 1 {
				t.Fatalf("uploads = %d", n)
			}
			e.neverAskedForTorrentZero(t)
		})
	}
}

// An upload TorBox accepted but shows nowhere is an error, not "queued". The
// row stays: the addon did add the torrent.
func TestEnsureAcceptedButNowhere(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.full, f.noQueueID, f.loseQueue = true, true, true })
	_, err := e.store.Ensure(context.Background(), infoHash, sourceID, true)
	var he *httpx.Error
	if !errors.As(err, &he) || he.Status != 502 {
		t.Fatalf("err = %#v", err)
	}
	if id, ok := e.mapping(t); !ok || id != 0 {
		t.Fatalf("mapping = %d, %v; want 0", id, ok)
	}
}

// The addon's rows from before queued uploads were understood hold a 0, and
// uploading again would fail with "Download already queued.": the lookup
// before the upload finds the entry, so nothing is uploaded.
func TestEnsureAlreadyQueued(t *testing.T) {
	for name, row := range map[string]bool{"with a row": true, "without a row": false} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			if row {
				e.insertMapping(t, infoHash, 0, 1)
			}
			e.tb.set(func(f *fakeTorbox) {
				f.full = true
				f.queue = []apiQueued{{ID: 1, Hash: "ffff"}, {ID: 33, Hash: strings.ToUpper(infoHash), Name: movieName}}
			})
			res, err := e.store.Ensure(context.Background(), infoHash, sourceID, true)
			if err != nil || res != (Result{QueuedID: 33}) {
				t.Fatalf("got %+v, %v", res, err)
			}
			if id, ok := e.mapping(t); !ok || id != 0 {
				t.Fatalf("mapping = %d, %v; want 0", id, ok)
			}
			if e.tb.uploadCount() != 0 {
				t.Fatalf("uploads = %d, want 0", e.tb.uploadCount())
			}
			e.neverAskedForTorrentZero(t)
		})
	}
}

func TestEnsureZeroRowGetsItsRealID(t *testing.T) {
	for name, allowUpload := range map[string]bool{"upload": true, "lookup": false} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.insertMapping(t, infoHash, 0, 1)
			e.tb.put(apiTorrent{ID: 21, Hash: strings.ToUpper(infoHash), Name: movieName, DownloadState: "downloading"})
			res, err := e.store.Ensure(context.Background(), infoHash, sourceID, allowUpload)
			if err != nil || res.Torrent == nil || res.Torrent.ID != 21 {
				t.Fatalf("got %+v, %v", res, err)
			}
			if id, _ := e.mapping(t); id != 21 {
				t.Fatalf("mapping = %d", id)
			}
			if e.tb.uploadCount() != 0 || e.nc.downloads.Load() != 0 {
				t.Fatal("re-uploaded")
			}
			e.neverAskedForTorrentZero(t)
		})
	}
}

// The owner emptied the queue: the row is stale, so a click uploads again.
func TestEnsureZeroRowOfRemovedEntryUploads(t *testing.T) {
	e := newEnv(t)
	e.insertMapping(t, infoHash, 0, 1)
	if res, err := e.store.Ensure(context.Background(), infoHash, sourceID, false); err != nil || !res.Missing() {
		t.Fatalf("lookup: got %+v, %v", res, err)
	}
	if tor, err := e.ensure(context.Background(), infoHash, sourceID); err != nil || tor.ID != 5 {
		t.Fatalf("got %+v, %v", tor, err)
	}
	if id, _ := e.mapping(t); id != 5 {
		t.Fatalf("mapping = %d", id)
	}
	e.neverAskedForTorrentZero(t)
}

// A failing lookup must not pass for "not on the account".
func TestEnsureZeroRowLookupErrors(t *testing.T) {
	for name, set := range map[string]func(*fakeTorbox){
		"mylist": func(f *fakeTorbox) { f.listErr = "RATE_LIMIT_EXCEEDED" },
		"queue":  func(f *fakeTorbox) { f.queueErr = "RATE_LIMIT_EXCEEDED" },
	} {
		for _, allowUpload := range []bool{true, false} {
			e := newEnv(t)
			e.insertMapping(t, infoHash, 0, 1)
			e.tb.set(set)
			_, err := e.store.Ensure(context.Background(), infoHash, sourceID, allowUpload)
			if err == nil || !strings.Contains(err.Error(), "RATE_LIMIT_EXCEEDED") {
				t.Errorf("%s, upload %v: err = %v", name, allowUpload, err)
			}
			if e.tb.uploadCount() != 0 {
				t.Errorf("%s, upload %v: uploaded", name, allowUpload)
			}
		}
	}
}

func TestEnsureLookupOnly(t *testing.T) {
	lookup := func(t *testing.T, e env) Result {
		t.Helper()
		res, err := e.store.Ensure(context.Background(), strings.ToUpper(infoHash), sourceID, false)
		if err != nil {
			t.Fatal(err)
		}
		if e.tb.uploadCount() != 0 || e.nc.urls.Load() != 0 || e.nc.downloads.Load() != 0 {
			t.Fatal("a lookup uploaded or asked nCore")
		}
		return res
	}
	t.Run("missing", func(t *testing.T) {
		e := newEnv(t)
		if res := lookup(t, e); !res.Missing() {
			t.Fatalf("got %+v", res)
		}
		if _, ok := e.mapping(t); ok {
			t.Fatal("mapping stored")
		}
	})
	t.Run("mapped", func(t *testing.T) {
		e := newEnv(t)
		e.insertMapping(t, infoHash, 5, 1)
		e.tb.put(apiTorrent{ID: 5, Hash: infoHash, Name: movieName})
		if res := lookup(t, e); res.Torrent == nil || res.Torrent.ID != 5 {
			t.Fatalf("got %+v", res)
		}
	})
	t.Run("mapped torrent is gone", func(t *testing.T) {
		e := newEnv(t)
		e.insertMapping(t, infoHash, 5, 1)
		if res := lookup(t, e); !res.Missing() {
			t.Fatalf("got %+v", res)
		}
	})
	// A row means "the addon added it", and lets the cleanup delete it: a
	// torrent that is merely found must not get one.
	t.Run("someone else's torrent", func(t *testing.T) {
		e := newEnv(t)
		e.tb.put(apiTorrent{ID: 8, Hash: infoHash, Name: movieName})
		if res := lookup(t, e); res.Torrent == nil || res.Torrent.ID != 8 {
			t.Fatalf("got %+v", res)
		}
		if _, ok := e.mapping(t); ok {
			t.Fatal("mapping stored")
		}
	})
	t.Run("someone else's queue entry", func(t *testing.T) {
		e := newEnv(t)
		e.tb.set(func(f *fakeTorbox) { f.queue = []apiQueued{{ID: 33, Hash: infoHash}} })
		if res := lookup(t, e); res != (Result{QueuedID: 33}) {
			t.Fatalf("got %+v", res)
		}
		if _, ok := e.mapping(t); ok {
			t.Fatal("mapping stored")
		}
	})
}

// An upload must neither be skipped by joining a lookup, nor doubled by one.
func TestEnsureConcurrentLookupsAndUploads(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.gate = make(chan struct{}) })
	var wg sync.WaitGroup
	run := func(allowUpload bool) {
		wg.Go(func() {
			res, err := e.store.Ensure(context.Background(), infoHash, sourceID, allowUpload)
			if err != nil {
				t.Errorf("upload %v: %v", allowUpload, err)
			} else if allowUpload && (res.Torrent == nil || res.Torrent.ID != 5) {
				t.Errorf("upload got %+v", res)
			}
		})
	}
	for range 10 {
		run(false)
		run(true)
	}
	for e.tb.uploadCount() == 0 {
		runtime.Gosched()
	}
	// A lookup started now does not wait for the upload.
	if res, err := e.store.Ensure(context.Background(), infoHash, sourceID, false); err != nil || !res.Missing() {
		t.Errorf("lookup during the upload = %+v, %v", res, err)
	}
	close(e.tb.gate)
	wg.Wait()
	if got := e.tb.uploadCount(); got != 1 {
		t.Fatalf("uploads = %d, want 1", got)
	}
	if id, _ := e.mapping(t); id != 5 {
		t.Fatalf("mapping = %d", id)
	}
}

func TestEnsureConcurrent(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.gate = make(chan struct{}) })
	const n = 10
	var wg sync.WaitGroup
	ids := make(chan int64, n)
	errs := make(chan error, n)
	for range n {
		wg.Go(func() {
			tor, err := e.ensure(context.Background(), infoHash, sourceID)
			if err != nil {
				errs <- err
				return
			}
			ids <- tor.ID
		})
	}
	// Let the first upload start, then let it finish.
	for e.tb.uploadCount() == 0 {
		runtime.Gosched()
	}
	e.tb.mu.Lock()
	close(e.tb.gate)
	e.tb.mu.Unlock()
	wg.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	for id := range ids {
		if id != 5 {
			t.Fatalf("id = %d", id)
		}
	}
	if got := e.tb.uploadCount(); got != 1 {
		t.Fatalf("uploads = %d, want 1", got)
	}
	if got := e.nc.downloads.Load(); got != 1 {
		t.Fatalf("downloads = %d, want 1", got)
	}
}

func TestEnsureCallerCancelDoesNotFailOthers(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.gate = make(chan struct{}) })
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		_, err := e.ensure(ctx, infoHash, sourceID)
		first <- err
	}()
	for e.tb.uploadCount() == 0 {
		runtime.Gosched()
	}
	second := make(chan error, 1)
	go func() {
		_, err := e.ensure(context.Background(), infoHash, sourceID)
		second <- err
	}()
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("first err = %v", err)
	}
	e.tb.mu.Lock()
	close(e.tb.gate)
	e.tb.mu.Unlock()
	if err := <-second; err != nil {
		t.Fatalf("second err = %v", err)
	}
	if got := e.tb.uploadCount(); got != 1 {
		t.Fatalf("uploads = %d", got)
	}
}

func TestEnsureFailureIsNotCached(t *testing.T) {
	e := newEnv(t)
	e.tb.set(func(f *fakeTorbox) { f.createErr = "ACTIVE_LIMIT" })
	if _, err := e.ensure(context.Background(), infoHash, sourceID); err == nil {
		t.Fatal("want error")
	}
	e.tb.set(func(f *fakeTorbox) { f.createErr = "" })
	if _, err := e.ensure(context.Background(), infoHash, sourceID); err != nil {
		t.Fatal(err)
	}
}

// A panic in the detached Ensure must reach the callers as an error, not
// crash the process or leave them waiting, and must not be cached.
func TestEnsurePanicBecomesError(t *testing.T) {
	e := newEnv(t)
	var buf bytes.Buffer
	var mu sync.Mutex
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lockedWriter{&mu, &buf}, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	e.nc.panics.Store(true)

	_, err := e.ensure(context.Background(), infoHash, sourceID)
	if err == nil || !strings.Contains(err.Error(), "internal error: nCore parser exploded") {
		t.Fatalf("err = %v", err)
	}
	mu.Lock()
	logs := buf.String()
	mu.Unlock()
	if !strings.Contains(logs, "level=ERROR") || !strings.Contains(logs, "nCore parser exploded") || strings.Contains(logs, apiKey) {
		t.Fatalf("logs = %q", logs)
	}

	e.nc.panics.Store(false)
	if _, err := e.ensure(context.Background(), infoHash, sourceID); err != nil {
		t.Fatalf("later Ensure: %v", err)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func TestAPIKeyMissing(t *testing.T) {
	e := newEnv(t)
	if _, err := e.db.Exec(`DELETE FROM torbox_torrents`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE configuration SET torbox_api_key = NULL`); err != nil {
		t.Fatal(err)
	}
	const msg = "TorBox is selected but no API key is configured."
	_, err := e.store.APIKey(context.Background())
	var he *httpx.Error
	if !errors.As(err, &he) || he.Status != 500 || he.Message != msg {
		t.Fatalf("APIKey err = %#v", err)
	}
	_, err = e.ensure(context.Background(), infoHash, sourceID)
	if !errors.As(err, &he) || he.Status != 500 || he.Message != msg {
		t.Fatalf("Ensure err = %#v", err)
	}
	if k, err := newEnv(t).store.APIKey(context.Background()); err != nil || k != apiKey {
		t.Fatalf("APIKey = %q, %v", k, err)
	}
}

func TestEnsureNeverLogsKey(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	e := newEnv(t)
	e.insertMapping(t, infoHash, 4, 1) // gone: logs a re-upload
	if _, err := e.ensure(context.Background(), infoHash, sourceID); err != nil {
		t.Fatal(err)
	}
	e.tb.set(func(f *fakeTorbox) { f.createErr = "ACTIVE_LIMIT" })
	if _, err := e.db.Exec(`DELETE FROM torbox_torrents`); err != nil {
		t.Fatal(err)
	}
	_, err := e.ensure(context.Background(), "ffffffffffffffffffffffffffffffffffffffff", sourceID)
	if err == nil || strings.Contains(err.Error(), apiKey) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(buf.String(), apiKey) {
		t.Fatalf("log contains the key: %s", buf.String())
	}
}

// --- Stats -------------------------------------------------------------------

func TestStatsEmptyDoesNotCallTorbox(t *testing.T) {
	e := newEnv(t)
	got, err := e.store.Stats(context.Background())
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("got %#v, %v", got, err)
	}
	if e.tb.listCount() != 0 {
		t.Fatal("listed TorBox torrents")
	}
}

func TestStatsShape(t *testing.T) {
	e := newEnv(t)
	const (
		older = "1111111111111111111111111111111111111111"
		newer = "2222222222222222222222222222222222222222"
	)
	e.insertMapping(t, older, 1, 1000)
	e.insertMapping(t, strings.ToUpper(newer), 2, 2000)
	e.tb.put(apiTorrent{ID: 1, Hash: strings.ToUpper(older), Name: "Older", DownloadFinished: true, Progress: 0.5, DownloadState: "uploading",
		Files: []apiFile{{ID: 0, Name: "Older/a.mkv", ShortName: "a.mkv", Size: 100}, {ID: 1, Name: "Older/b.srt", ShortName: "b.srt", Size: 3}}})
	e.tb.put(apiTorrent{ID: 2, Hash: newer, Name: "Newer", Progress: 0.333, DownloadState: "downloading",
		Files: []apiFile{{ID: 0, Name: "Newer/n.mkv", ShortName: "n.mkv", Size: 1001}}})
	e.tb.put(apiTorrent{ID: 3, Hash: "3333333333333333333333333333333333333333", Name: "Not ours"})

	got, err := e.store.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	want := `[` +
		`{"infoHash":"2222222222222222222222222222222222222222","name":"Newer","progress":0.333,"size":1001,"downloaded":333,"path":"",` +
		`"files":[{"name":"n.mkv","path":"Newer/n.mkv","size":1001,"progress":0.333}],"viewers":[],"source":"torbox","state":"downloading"},` +
		`{"infoHash":"1111111111111111111111111111111111111111","name":"Older","progress":1,"size":103,"downloaded":103,"path":"",` +
		`"files":[{"name":"a.mkv","path":"Older/a.mkv","size":100,"progress":1},{"name":"b.srt","path":"Older/b.srt","size":3,"progress":1}],"viewers":[],"source":"torbox","state":"finished"}` +
		`]`
	if string(b) != want {
		t.Fatalf("got  %s\nwant %s", b, want)
	}
}

func TestStatsError(t *testing.T) {
	e := newEnv(t)
	e.insertMapping(t, infoHash, 1, 1000)
	e.tb.set(func(f *fakeTorbox) { f.listErr = "RATE_LIMIT_EXCEEDED" })
	if _, err := e.store.Stats(context.Background()); err == nil || !strings.Contains(err.Error(), "RATE_LIMIT_EXCEEDED") {
		t.Fatalf("err = %v", err)
	}
}
