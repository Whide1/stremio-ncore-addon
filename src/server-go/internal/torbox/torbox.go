// Package torbox is the TorBox API client, built on the official TorBox Go
// SDK. Phase 1 only validates API keys.
package torbox

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"torbox-sdk-go/pkg/shared"
	"torbox-sdk-go/pkg/torboxapi"
	"torbox-sdk-go/pkg/torboxapiconfig"
	"torbox-sdk-go/pkg/user"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
)

const (
	timeout      = 10 * time.Second
	maxBodyBytes = 64 << 10
)

// Client talks to the TorBox API at BaseURL.
type Client struct {
	BaseURL string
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
	cfg := torboxapiconfig.NewConfig()
	cfg.SetBaseUrl(strings.TrimRight(c.BaseURL, "/"))
	cfg.SetTimeout(timeout)
	cfg.SetAccessToken(key)

	resp, apiErr := torboxapi.NewTorboxApi(cfg).User.GetUserData(ctx, "v1", user.GetUserDataRequestParams{})
	if apiErr != nil {
		if rejectsKey(apiErr) {
			return false, nil
		}
		return false, unreachable(apiErr)
	}
	if resp != nil && resp.Data.Success != nil && *resp.Data.Success {
		return true, nil
	}
	// A 2xx can still carry TorBox's own error code.
	if resp != nil && resp.Data.Error != nil {
		if code, ok := resp.Data.Error.Value.(string); ok && badKeyCode(code) {
			return false, nil
		}
	}
	return false, unreachable(nil)
}

// rejectsKey reports whether the SDK error is TorBox saying the key is bad.
func rejectsKey(e *shared.TorboxApiError) bool {
	if e.Metadata.StatusCode == http.StatusUnauthorized {
		return true
	}
	var body struct {
		Error *string `json:"error"`
	}
	dec := json.NewDecoder(io.LimitReader(bytes.NewReader(e.Body), maxBodyBytes))
	if dec.Decode(&body) != nil || body.Error == nil {
		return false
	}
	return badKeyCode(*body.Error)
}

func badKeyCode(code string) bool {
	return code == "BAD_TOKEN" || code == "NO_AUTH"
}
