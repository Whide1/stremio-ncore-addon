// Package torbox is the TorBox API client.
package torbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/server/internal/telemetry"
)

const defaultTimeout = 10 * time.Second

// Client talks to the TorBox API at BaseURL. A nil HTTP uses a client with a
// 10 second timeout.
type Client struct {
	BaseURL string
	HTTP    *http.Client
}

const uploadTimeout = 30 * time.Second

func (c *Client) http() *http.Client { return c.httpWith(defaultTimeout) }

// httpWith returns HTTP, or a client with the given timeout when HTTP is nil.
func (c *Client) httpWith(timeout time.Duration) *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: timeout}
}

func unreachable(cause error) error {
	return &httpx.Error{
		Status:  http.StatusBadGateway,
		Message: "Could not reach TorBox to verify the API key.",
		Cause:   cause,
	}
}

// ValidateKey reports whether TorBox accepts the key. Failures to get a clear
// answer return a 502 *httpx.Error.
func (c *Client) ValidateKey(ctx context.Context, key string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.BaseURL, "/")+"/v1/api/user/me", nil)
	if err != nil {
		return false, unreachable(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := c.http().Do(req)
	if err != nil {
		return false, unreachable(err)
	}
	defer resp.Body.Close()

	var body struct {
		Success bool    `json:"success"`
		Error   *string `json:"error"`
	}
	// A body that is not JSON is treated as an empty one; the status decides.
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if body.Success {
		return true, nil
	}
	if resp.StatusCode == http.StatusUnauthorized ||
		(body.Error != nil && (*body.Error == "BAD_TOKEN" || *body.Error == "NO_AUTH")) {
		return false, nil
	}
	return false, unreachable(nil)
}

// endOp ends the span of a TorBox operation and records its duration.
func endOp(span telemetry.Span, operation string, start time.Time, err error) {
	if err != nil {
		span.Fail()
	}
	span.End()
	telemetry.Torbox(time.Since(start), operation)
}

const checkCachedChunkSize = 100

// envelope is the JSON wrapper around every TorBox response.
type envelope struct {
	Success bool            `json:"success"`
	Error   *string         `json:"error"`
	Detail  *string         `json:"detail"`
	Data    json.RawMessage `json:"data"`
}

// apiError is a failed TorBox call; code is TorBox's `error` field, empty when
// the answer was not TorBox's (a gateway's page, for one).
type apiError struct {
	status       int
	code, detail string
}

func (e *apiError) Error() string { return e.code + ": " + e.detail }

func failure(action string, cause error) error {
	var ae *apiError
	if errors.As(cause, &ae) {
		var parts []string
		for _, p := range []string{ae.code, ae.detail} {
			if p != "" {
				parts = append(parts, p)
			}
		}
		reason := strings.Join(parts, ": ")
		if reason == "" {
			reason = "unknown error"
		}
		return &httpx.Error{Status: http.StatusBadGateway, Message: "TorBox failed to " + action + ": " + reason, Cause: cause}
	}
	// Transport errors from net/http embed the URL; the key is only in a
	// header, but keep the cause out of the message regardless.
	return &httpx.Error{Status: http.StatusBadGateway, Message: "TorBox request failed while trying to " + action, Cause: cause}
}

// get performs an authenticated GET and returns the envelope's data. A
// failed call returns *apiError (TorBox answered) or a transport error.
func (c *Client) get(ctx context.Context, key, path string, query url.Values) (json.RawMessage, error) {
	req, err := c.newRequest(ctx, http.MethodGet, path, query, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	return c.send(req, c.http())
}

func (c *Client) newRequest(ctx context.Context, method, path string, query url.Values, body io.Reader) (*http.Request, error) {
	u := strings.TrimRight(c.BaseURL, "/") + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		// Drop *url.Error so the message carries no URL.
		return nil, httpx.BareCause(err)
	}
	return req, nil
}

func (c *Client) send(req *http.Request, hc *http.Client) (json.RawMessage, error) {
	resp, err := hc.Do(req)
	if err != nil {
		// Drop *url.Error so the message carries no URL (requestdl's holds the key).
		return nil, httpx.BareCause(err)
	}
	defer resp.Body.Close()
	var env envelope
	decodeErr := json.NewDecoder(resp.Body).Decode(&env)
	if resp.StatusCode < 200 || resp.StatusCode > 299 || decodeErr != nil || !env.Success {
		ae := &apiError{status: resp.StatusCode}
		if env.Error != nil {
			ae.code = *env.Error
		}
		if env.Detail != nil {
			ae.detail = *env.Detail
		}
		return nil, ae
	}
	return env.Data, nil
}

// CheckCached returns the lowercased hashes TorBox has cached. Hashes are
// sent in chunks of 100.
func (c *Client) CheckCached(ctx context.Context, key string, hashes []string) (_ map[string]bool, err error) {
	start := time.Now()
	ctx, span := telemetry.Start(ctx, "torbox.checkcached", telemetry.Int("hashes", len(hashes)))
	defer func() { endOp(span, "checkcached", start, err) }()
	cached := map[string]bool{}
	for i := 0; i < len(hashes); i += checkCachedChunkSize {
		chunk := hashes[i:min(i+checkCachedChunkSize, len(hashes))]
		data, err := c.get(ctx, key, "/v1/api/torrents/checkcached", url.Values{
			"hash":   {strings.Join(chunk, ",")},
			"format": {"list"},
		})
		if err != nil {
			return nil, failure("check cached torrents", err)
		}
		var items []struct {
			Hash string `json:"hash"`
		}
		// null, false or any non-list data means nothing is cached.
		if json.Unmarshal(data, &items) == nil {
			for _, it := range items {
				cached[strings.ToLower(it.Hash)] = true
			}
		}
	}
	span.Set(telemetry.Int("cached", len(cached)))
	return cached, nil
}

// FinishedHashes returns the lowercased hashes of the user's finished
// TorBox downloads. A missing item list is an empty result.
func (c *Client) FinishedHashes(ctx context.Context, key string) (_ map[string]bool, err error) {
	start := time.Now()
	ctx, span := telemetry.Start(ctx, "torbox.mylist")
	defer func() { endOp(span, "mylist", start, err) }()
	finished := map[string]bool{}
	data, err := c.get(ctx, key, "/v1/api/torrents/mylist", url.Values{"bypass_cache": {"true"}})
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && (ae.code == "ITEM_NOT_FOUND" || ae.code == "NOT_OWNER") {
			return finished, nil
		}
		return nil, failure("list torrents", err)
	}
	var items []struct {
		Hash             string `json:"hash"`
		DownloadFinished bool   `json:"download_finished"`
	}
	if json.Unmarshal(data, &items) == nil {
		for _, it := range items {
			if it.DownloadFinished {
				finished[strings.ToLower(it.Hash)] = true
			}
		}
	}
	return finished, nil
}

// File is one file of a TorBox torrent.
type File struct {
	ID        int64
	Name      string
	ShortName string
	Size      int64
}

// Torrent is a TorBox torrent as the addon uses it.
type Torrent struct {
	ID               int64
	Hash, Name       string
	DownloadFinished bool
	Progress         float64
	DownloadState    string
	// Active is TorBox's own flag: the torrent holds a slot (it downloads or
	// seeds). A missing field reads as false.
	Active bool
	// CreatedAt is TorBox's created_at, zero when it is missing or unreadable.
	CreatedAt time.Time
	// AddedAt is the later of TorBox's created_at and cached_at, zero when it
	// gave neither. AddedUnreadable: one of them is there but no readable time,
	// so the torrent may be younger than it looks.
	AddedAt         time.Time
	AddedUnreadable bool
	// SeedLeft is TorBox's eta, for a finished torrent the seeding time left. 0
	// when it is missing or makes no sense.
	SeedLeft time.Duration
	Files    []File
}

type apiTorrent struct {
	ID               int64    `json:"id"`
	Hash             string   `json:"hash"`
	Name             string   `json:"name"`
	DownloadFinished *bool    `json:"download_finished"`
	Progress         *float64 `json:"progress"`
	DownloadState    *string  `json:"download_state"`
	Active           *bool    `json:"active"`
	CreatedAt        any      `json:"created_at"`
	CachedAt         any      `json:"cached_at"`
	// Raw, so that an odd value does not fail the whole list.
	Eta   json.RawMessage `json:"eta"`
	Files []struct {
		ID        int64  `json:"id"`
		Name      string `json:"name"`
		ShortName string `json:"short_name"`
		Size      int64  `json:"size"`
	} `json:"files"`
}

func (t apiTorrent) toTorrent() Torrent {
	out := Torrent{
		ID:            t.ID,
		Hash:          strings.ToLower(t.Hash),
		Name:          t.Name,
		DownloadState: "unknown",
		Files:         []File{},
	}
	if t.DownloadFinished != nil {
		out.DownloadFinished = *t.DownloadFinished
	}
	if t.Progress != nil {
		out.Progress = *t.Progress
	}
	if t.DownloadState != nil {
		out.DownloadState = *t.DownloadState
	}
	if t.Active != nil {
		out.Active = *t.Active
	}
	created, _ := t.CreatedAt.(string)
	out.CreatedAt = parseTime(created)
	for _, v := range []any{t.CreatedAt, t.CachedAt} {
		if v == nil {
			continue
		}
		s, _ := v.(string)
		at := parseTime(s)
		if at.IsZero() {
			out.AddedUnreadable = true
		} else if at.After(out.AddedAt) {
			out.AddedAt = at
		}
	}
	out.SeedLeft = parseSeconds(t.Eta)
	for _, f := range t.Files {
		out.Files = append(out.Files, File{ID: f.ID, Name: f.Name, ShortName: f.ShortName, Size: f.Size})
	}
	return out
}

// Refused reports whether err is TorBox's own refusal of a call, which is then
// known not to have changed anything. A transport failure, an answer without an
// error code (a gateway's) or an error of TorBox's own proves nothing: TorBox may
// have done the work.
func Refused(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.code != "" && ae.status < 500 && !ownError.MatchString(ae.code)
}

// ownError matches the codes of TorBox's own errors. They can come with a status
// below 500.
var ownError = regexp.MustCompile(`(?i)database|server|unknown`)

// general matches the codes of refusals that would meet every item alike.
var general = regexp.MustCompile(`(?i)auth|token|limit|cooldown|plan|admin`)

// RefusedItem reports whether TorBox refused a call (see Refused) for a reason
// that can lie in the one item it was about, so that the same call for another
// item is worth a try. The key or a limit is none.
func RefusedItem(err error) bool {
	var ae *apiError
	if !Refused(err) || !errors.As(err, &ae) || general.MatchString(ae.code) {
		return false
	}
	return ae.status != http.StatusUnauthorized && ae.status != http.StatusForbidden && ae.status != http.StatusTooManyRequests
}

// duplicate matches TorBox's ways of saying the torrent is already on the
// account, active or queued.
var duplicate = regexp.MustCompile(`(?i)exist|duplicate|already queued`)

// IsDuplicate reports whether TorBox refused an upload because the torrent is
// on the account already. It reads TorBox's own words only: the error message
// also has the torrent's name.
func IsDuplicate(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && (duplicate.MatchString(ae.code) || duplicate.MatchString(ae.detail))
}

// IsActiveLimit reports whether TorBox refused because every slot is taken.
func IsActiveLimit(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.code == "ACTIVE_LIMIT"
}

func isNotFound(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && (ae.code == "ITEM_NOT_FOUND" || ae.code == "NOT_OWNER")
}

func isNull(data json.RawMessage) bool {
	d := bytes.TrimSpace(data)
	return len(d) == 0 || string(d) == "null"
}

// Created is what TorBox made of an uploaded torrent.
type Created struct {
	// TorrentID is the active torrent, or 0 when TorBox queued the upload
	// because every slot is taken.
	TorrentID int64
	// QueuedID is the queue entry of a queued upload, or 0 when TorBox did
	// not name it (ListQueued then has it).
	QueuedID int64
	// Hash is the lowercased info hash.
	Hash string
}

// CreateTorrent uploads a .torrent file. TorBox starts it or queues it.
func (c *Client) CreateTorrent(ctx context.Context, key string, torrentFile []byte, name string) (Created, error) {
	action := `add torrent "` + name + `"`
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", name+".torrent")
	if err == nil {
		_, err = fw.Write(torrentFile)
	}
	if err == nil {
		err = mw.WriteField("name", name)
	}
	if err == nil {
		err = mw.WriteField("seed", "2")
	}
	if err == nil {
		err = mw.WriteField("allow_zip", "false")
	}
	if err == nil {
		err = mw.Close()
	}
	if err != nil {
		return Created{}, failure(action, err)
	}
	req, err := c.newRequest(ctx, http.MethodPost, "/v1/api/torrents/createtorrent", nil, &buf)
	if err != nil {
		return Created{}, failure(action, err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	data, err := c.send(req, c.httpWith(uploadTimeout))
	if err != nil {
		return Created{}, failure(action, err)
	}
	var created struct {
		TorrentID int64  `json:"torrent_id"`
		QueuedID  int64  `json:"queued_id"`
		Hash      string `json:"hash"`
	}
	if isNull(data) || json.Unmarshal(data, &created) != nil {
		return Created{}, &httpx.Error{Status: http.StatusBadGateway, Message: "TorBox failed to " + action}
	}
	out := Created{Hash: strings.ToLower(created.Hash)}
	switch {
	case created.TorrentID > 0:
		out.TorrentID = created.TorrentID
	case created.QueuedID > 0:
		out.QueuedID = created.QueuedID
	}
	return out, nil
}

// GetTorrent returns the torrent, or nil when TorBox does not know it.
func (c *Client) GetTorrent(ctx context.Context, key string, id int64) (*Torrent, error) {
	data, err := c.get(ctx, key, "/v1/api/torrents/mylist", url.Values{
		"id":           {strconv.FormatInt(id, 10)},
		"bypass_cache": {"true"},
	})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, failure("get torrent "+strconv.FormatInt(id, 10), err)
	}
	if isNull(data) {
		return nil, nil
	}
	var at apiTorrent
	if json.Unmarshal(data, &at) != nil {
		return nil, nil
	}
	t := at.toTorrent()
	return &t, nil
}

func (c *Client) listAPI(ctx context.Context, key string) ([]apiTorrent, error) {
	data, err := c.get(ctx, key, "/v1/api/torrents/mylist", url.Values{"bypass_cache": {"true"}})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, failure("list torrents", err)
	}
	var items []apiTorrent
	if json.Unmarshal(data, &items) != nil {
		return nil, nil
	}
	return items, nil
}

// ListTorrents returns all the user's torrents, bypassing TorBox's cache.
func (c *Client) ListTorrents(ctx context.Context, key string) ([]Torrent, error) {
	items, err := c.listAPI(ctx, key)
	if err != nil {
		return nil, err
	}
	out := make([]Torrent, 0, len(items))
	for _, it := range items {
		out = append(out, it.toTorrent())
	}
	return out, nil
}

// ListAll returns all the user's torrents, bypassing TorBox's cache. Unlike
// ListTorrents, an answer that is not a list of torrents is an error: the
// cleanup must not take it for an account without torrents.
func (c *Client) ListAll(ctx context.Context, key string) ([]Torrent, error) {
	const action = "list torrents"
	data, err := c.get(ctx, key, "/v1/api/torrents/mylist", url.Values{"bypass_cache": {"true"}})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, failure(action, err)
	}
	if isNull(data) {
		return nil, nil
	}
	var items []apiTorrent
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, &httpx.Error{Status: http.StatusBadGateway, Message: "TorBox failed to " + action, Cause: err}
	}
	out := make([]Torrent, 0, len(items))
	for _, it := range items {
		out = append(out, it.toTorrent())
	}
	return out, nil
}

// FindTorrentByHash returns the user's torrent with the info hash (any case),
// or nil.
func (c *Client) FindTorrentByHash(ctx context.Context, key, hash string) (*Torrent, error) {
	items, err := c.listAPI(ctx, key)
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		if strings.EqualFold(it.Hash, hash) {
			t := it.toTorrent()
			return &t, nil
		}
	}
	return nil, nil
}

// Queued is a torrent waiting for a free slot. It is not in ListTorrents, and
// its ID is a queue id, not a torrent id.
type Queued struct {
	ID         int64
	Hash, Name string    // Hash is lowercased
	CreatedAt  time.Time // zero when TorBox gave no readable time
}

// ListQueued returns the user's queued torrents, bypassing TorBox's cache.
func (c *Client) ListQueued(ctx context.Context, key string) ([]Queued, error) {
	const action = "list queued torrents"
	data, err := c.get(ctx, key, "/v1/api/queued/getqueued", url.Values{
		"type":         {"torrent"},
		"bypass_cache": {"true"},
	})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, failure(action, err)
	}
	if isNull(data) {
		return nil, nil
	}
	var items []struct {
		ID        int64  `json:"id"`
		Hash      string `json:"hash"`
		Name      string `json:"name"`
		CreatedAt any    `json:"created_at"`
	}
	// Unlike the other lists, an odd answer is an error: read as an empty
	// queue, it would make a queued torrent look missing.
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, &httpx.Error{Status: http.StatusBadGateway, Message: "TorBox failed to " + action, Cause: err}
	}
	out := make([]Queued, 0, len(items))
	for _, it := range items {
		if it.ID <= 0 {
			continue // cannot be controlled
		}
		at, _ := it.CreatedAt.(string)
		out = append(out, Queued{ID: it.ID, Hash: strings.ToLower(it.Hash), Name: it.Name, CreatedAt: parseTime(at)})
	}
	return out, nil
}

// parseTime reads a TorBox timestamp, with or without a zone (then UTC).
func parseTime(s string) time.Time {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// parseSeconds reads a number of seconds. Anything else, or a number that is
// negative or too large for a duration, is 0.
func parseSeconds(raw json.RawMessage) time.Duration {
	var s float64
	if json.Unmarshal(raw, &s) != nil || s <= 0 || s >= math.MaxInt64/float64(time.Second) {
		return 0
	}
	return time.Duration(s * float64(time.Second))
}

// QueueOp is an operation of ControlQueued.
type QueueOp string

const (
	QueueStart  QueueOp = "start"
	QueueDelete QueueOp = "delete"
)

// ControlQueued starts or deletes one queued torrent.
func (c *Client) ControlQueued(ctx context.Context, key string, queuedID int64, op QueueOp) error {
	action := string(op) + " queued torrent " + strconv.FormatInt(queuedID, 10)
	if queuedID <= 0 || (op != QueueStart && op != QueueDelete) {
		return errors.New("refusing to " + action)
	}
	return c.control(ctx, key, "/v1/api/queued/controlqueued", action, struct {
		QueuedID  int64   `json:"queued_id"`
		Operation QueueOp `json:"operation"`
	}{queuedID, op})
}

// StopSeeding stops seeding one torrent, which frees its slot and keeps its
// files.
func (c *Client) StopSeeding(ctx context.Context, key string, torrentID int64) error {
	action := "stop seeding torrent " + strconv.FormatInt(torrentID, 10)
	if torrentID <= 0 {
		return errors.New("refusing to " + action)
	}
	return c.control(ctx, key, "/v1/api/torrents/controltorrent", action, struct {
		TorrentID int64  `json:"torrent_id"`
		Operation string `json:"operation"`
	}{torrentID, "stop_seeding"})
}

// ResumeTorrent starts one stopped torrent again, which takes a slot: TorBox may
// refuse with IsActiveLimit.
func (c *Client) ResumeTorrent(ctx context.Context, key string, torrentID int64) error {
	action := "resume torrent " + strconv.FormatInt(torrentID, 10)
	if torrentID <= 0 {
		return errors.New("refusing to " + action)
	}
	return c.control(ctx, key, "/v1/api/torrents/controltorrent", action, struct {
		TorrentID int64  `json:"torrent_id"`
		Operation string `json:"operation"`
	}{torrentID, "resume"})
}

// DeleteTorrent deletes one active torrent and its files from the account.
func (c *Client) DeleteTorrent(ctx context.Context, key string, torrentID int64) error {
	action := "delete torrent " + strconv.FormatInt(torrentID, 10)
	if torrentID <= 0 {
		return errors.New("refusing to " + action)
	}
	return c.control(ctx, key, "/v1/api/torrents/controltorrent", action, struct {
		TorrentID int64  `json:"torrent_id"`
		Operation string `json:"operation"`
	}{torrentID, "delete"})
}

// control POSTs an operation on one item. The bodies never have TorBox's
// "all" field, which applies the operation to the whole account.
func (c *Client) control(ctx context.Context, key, path, action string, body any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return failure(action, err)
	}
	req, err := c.newRequest(ctx, http.MethodPost, path, nil, bytes.NewReader(b))
	if err != nil {
		return failure(action, err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	if _, err := c.send(req, c.http()); err != nil {
		return failure(action, err)
	}
	return nil
}

// DownloadLink returns a CDN link for one file. The request URL carries the
// key in the query string, so it never appears in errors or logs; TorBox
// authenticates this endpoint by that token alone.
func (c *Client) DownloadLink(ctx context.Context, key string, torrentID, fileID int64, userIP string) (_ string, err error) {
	const action = "create a download link"
	start := time.Now()
	ctx, span := telemetry.Start(ctx, "torbox.link")
	defer func() { endOp(span, "link", start, err) }()
	q := url.Values{
		"token":      {key},
		"torrent_id": {strconv.FormatInt(torrentID, 10)},
		"file_id":    {strconv.FormatInt(fileID, 10)},
	}
	if userIP != "" {
		q.Set("user_ip", userIP)
	}
	req, err := c.newRequest(ctx, http.MethodGet, "/v1/api/torrents/requestdl", q, nil)
	if err != nil {
		return "", failure(action, err)
	}
	data, err := c.send(req, c.http())
	if err != nil {
		return "", failure(action, err)
	}
	var link string
	if json.Unmarshal(data, &link) != nil || link == "" {
		return "", &httpx.Error{Status: http.StatusBadGateway, Message: "TorBox failed to " + action}
	}
	return link, nil
}
