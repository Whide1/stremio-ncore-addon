package ncore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
)

var notFoundRe = regexp.MustCompile(`Nem található az adatbázisunkban \d+ azonosítójú torrent!`)

// parseDetails reads a torrent details page: the download link's href, or
// notFound when nCore says the torrent does not exist.
func parseDetails(body []byte) (href string, notFound bool, err error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return "", false, err
	}
	head := doc.Find(".fobox_fej").First()
	msg := doc.Find(".fobox_tartalom").First()
	if head.Length() > 0 && msg.Length() > 0 &&
		strings.Contains(strings.TrimSpace(head.Text()), "HIBA") &&
		notFoundRe.MatchString(strings.TrimSpace(msg.Text())) {
		return "", true, nil
	}
	href, _ = doc.Find(".download > a").First().Attr("href")
	return href, false, nil
}

// keepDetailsPage is the details cache predicate: only pages with a
// download link or nCore's not-found box.
func keepDetailsPage(_ *http.Response, body []byte) bool {
	href, notFound, err := parseDetails(body)
	return err == nil && (href != "" || notFound)
}

// TorrentURLByID returns the .torrent download URL from the details page of
// nCore torrent id, or *TorrentNotFoundError. The URL carries the user's
// passkey: never log it.
func (c *Client) TorrentURLByID(ctx context.Context, id string) (string, error) {
	slog.Debug("getting torrent URL", "ncore_id", id)
	cookies, err := c.Cookies(ctx)
	if err != nil {
		return "", err
	}
	fail := func(cause error) error {
		return httpx.Internal(`Failed to get torrent URL from nCore for nCore ID "`+id+`"`, cause)
	}
	status, body, err := c.get(ctx, c.DetailPages,
		c.BaseURL+"/torrents.php?action=details&id="+url.QueryEscape(id), cookies, detailsTimeout)
	if err != nil {
		return "", fail(err)
	}
	if status < 200 || status > 299 {
		return "", fail(fmt.Errorf("request for the torrent details page of nCore ID %q failed with status %d", id, status))
	}
	href, notFound, err := parseDetails(body)
	switch {
	case err != nil:
		return "", fail(err)
	case notFound:
		return "", &TorrentNotFoundError{ID: id}
	case href == "":
		return "", fail(errors.New("failed to find download link on torrent details page"))
	}
	slog.Debug("extracted torrent download URL", "ncore_id", id)
	return c.BaseURL + "/" + href, nil
}

// SeedRequiredIDs returns the nCore IDs on hitnrun.php that still need
// seeding: rows whose time-spent cell is not "-".
func (c *Client) SeedRequiredIDs(ctx context.Context) ([]string, error) {
	slog.Debug("getting seed-required nCore IDs")
	cookies, err := c.Cookies(ctx)
	if err != nil {
		return nil, err
	}
	fail := func(cause error) error { return httpx.Internal("Failed to get seed-required nCore IDs", cause) }
	_, body, err := c.get(ctx, c.following(), c.BaseURL+"/hitnrun.php?showall=false", cookies, pageTimeout)
	if err != nil {
		return nil, fail(err)
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fail(err)
	}
	ids := []string{}
	doc.Find(".hnr_all, .hnr_all2").Each(func(_ int, row *goquery.Selection) {
		cell := row.Find(".hnr_ttimespent").First()
		if cell.Length() > 0 && strings.TrimSpace(cell.Text()) == "-" {
			return
		}
		href, _ := row.Find(".hnr_tname a").First().Attr("href")
		var query string
		if parts := strings.Split(href, "?"); len(parts) > 1 {
			query = parts[1]
		}
		values, _ := url.ParseQuery(query) // keeps what parses, like URLSearchParams
		ids = append(ids, values.Get("id"))
	})
	return ids, nil
}

// SeedRequiredInfoHashes returns the info hashes of the seed-required
// torrents. Torrents nCore no longer has are skipped with a warning; any
// other failure aborts.
func (c *Client) SeedRequiredInfoHashes(ctx context.Context) ([]string, error) {
	ids, err := c.SeedRequiredIDs(ctx)
	if err != nil {
		return nil, err
	}
	hashes := []string{}
	for _, id := range ids {
		fail := func(cause error) error {
			return httpx.Internal("Failed to get torrent info hash for nCore ID "+id, cause)
		}
		u, err := c.TorrentURLByID(ctx, id)
		var nf *TorrentNotFoundError
		if errors.As(err, &nf) {
			slog.Warn("torrent not found for nCore ID, marking as not seed-required", "ncore_id", id)
			continue
		}
		if err != nil {
			return nil, fail(err)
		}
		_, d, err := c.Torrents.Download(ctx, u)
		if err != nil {
			return nil, fail(err)
		}
		hashes = append(hashes, d.InfoHash)
	}
	return hashes, nil
}
