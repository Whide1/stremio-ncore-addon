package stream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/media"
)

// Cinemeta fetches titles from the Cinemeta metadata service.
type Cinemeta struct {
	BaseURL string
	HTTP    *http.Client
}

// Name returns the title of the movie or show.
func (c *Cinemeta) Name(ctx context.Context, t media.Type, imdbID string) (string, error) {
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	u := strings.TrimRight(c.BaseURL, "/") + "/meta/" + string(t) + "/" + imdbID + ".json"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", fmt.Errorf("error fetching metadata from Cinemeta: %w", err)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("error fetching metadata from Cinemeta: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", fmt.Errorf("error fetching metadata from Cinemeta: status %d", resp.StatusCode)
	}
	var body struct {
		Meta *struct {
			IMDBID *string    `json:"imdb_id"`
			Name   *string    `json:"name"`
			Type   media.Type `json:"type"`
		} `json:"meta"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", fmt.Errorf("error fetching metadata from Cinemeta: invalid response: %w", err)
	}
	m := body.Meta
	if m == nil || m.IMDBID == nil || m.Name == nil || !m.Type.Valid() {
		return "", errors.New("error fetching metadata from Cinemeta: invalid response")
	}
	return *m.Name, nil
}
