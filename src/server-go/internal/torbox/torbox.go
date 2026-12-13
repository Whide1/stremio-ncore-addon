// Package torbox is the TorBox API client. Phase 1 only validates API keys.
package torbox

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
)

const defaultTimeout = 10 * time.Second

// KeyValidator checks a TorBox API key.
type KeyValidator interface {
	ValidateKey(ctx context.Context, key string) (bool, error)
}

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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/v1/api/user/me", nil)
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
