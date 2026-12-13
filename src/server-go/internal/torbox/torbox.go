// Package torbox is the TorBox API client. Phase 1 only validates API keys.
package torbox

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
)

const defaultTimeout = 10 * time.Second

// Client talks to the TorBox API at BaseURL. A nil HTTP uses a client with a
// 10 second timeout.
type Client struct {
	BaseURL string
	HTTP    *http.Client
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: defaultTimeout}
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

const checkCachedChunkSize = 100

// envelope is the JSON wrapper around every TorBox response.
type envelope struct {
	Success bool            `json:"success"`
	Error   *string         `json:"error"`
	Detail  *string         `json:"detail"`
	Data    json.RawMessage `json:"data"`
}

// apiError is a failed TorBox call; code is TorBox's `error` field.
type apiError struct {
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
	u := strings.TrimRight(c.BaseURL, "/") + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := c.http().Do(req)
	if err != nil {
		// Drop *url.Error so the message carries no URL.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, err
	}
	defer resp.Body.Close()
	var env envelope
	decodeErr := json.NewDecoder(resp.Body).Decode(&env)
	if resp.StatusCode < 200 || resp.StatusCode > 299 || decodeErr != nil || !env.Success {
		ae := &apiError{}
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
func (c *Client) CheckCached(ctx context.Context, key string, hashes []string) (map[string]bool, error) {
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
	return cached, nil
}

// FinishedHashes returns the lowercased hashes of the user's finished
// TorBox downloads. A missing item list is an empty result.
func (c *Client) FinishedHashes(ctx context.Context, key string) (map[string]bool, error) {
	finished := map[string]bool{}
	data, err := c.get(ctx, key, "/v1/api/torrents/mylist", nil)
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
