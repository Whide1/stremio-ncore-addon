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
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/Whide1/stremio-ncore-addon/server/internal/httpx"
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

// hitnrunTitle is the <title> of nCore's real hit-and-run page. A login,
// maintenance or error page has another one.
const hitnrunTitle = "nCore | Seed kötelezett torrentek"

var numericIDRe = regexp.MustCompile(`^[0-9]+$`)

// hnrEntry is one row of hitnrun.php. ID is empty when the row has no
// numeric torrent id.
type hnrEntry struct {
	ID   string
	Owes bool
}

// hitnrunEntries fetches hitnrun.php and returns its rows in page order. The
// page has two views with the same title: only the torrents that must be
// seeded, or with all set every torrent, also the finished ones ("-"). It
// fails on a non-2xx answer or on a page that is not the hit'n'run page, so
// that a login or maintenance page never reads as "nothing to seed". The
// errors carry no page contents, cookies or URLs. A row owes seeding unless
// its time-spent cell exists and is exactly "-".
func (c *Client) hitnrunEntries(ctx context.Context, all bool) ([]hnrEntry, error) {
	cookies, err := c.Cookies(ctx)
	if err != nil {
		return nil, err
	}
	fail := func(cause error) error { return httpx.Internal("Failed to get seed-required nCore IDs", cause) }
	status, body, err := c.get(ctx, c.following(), c.BaseURL+"/hitnrun.php?showall="+strconv.FormatBool(all), cookies, pageTimeout)
	if err != nil {
		return nil, fail(err)
	}
	if status < 200 || status > 299 {
		return nil, fail(fmt.Errorf("request for the hit'n'run page failed with status %d", status))
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fail(err)
	}
	if strings.TrimSpace(doc.Find("title").First().Text()) != hitnrunTitle {
		return nil, fail(errors.New("the response is not nCore's hit'n'run page"))
	}
	entries := []hnrEntry{}
	doc.Find(".hnr_all, .hnr_all2").Each(func(_ int, row *goquery.Selection) {
		cell := row.Find(".hnr_ttimespent").First()
		owes := cell.Length() == 0 || strings.TrimSpace(cell.Text()) != "-"
		href, _ := row.Find(".hnr_tname a").First().Attr("href")
		var query string
		if parts := strings.Split(href, "?"); len(parts) > 1 {
			query = parts[1]
		}
		values, _ := url.ParseQuery(query) // keeps what parses, like URLSearchParams
		id := values.Get("id")
		if !numericIDRe.MatchString(id) {
			id = ""
		}
		entries = append(entries, hnrEntry{ID: id, Owes: owes})
	})
	return entries, nil
}

// errOwesWithoutID: some torrent owes seeding and nobody can tell which, so
// nothing on the page can be relied on to allow a delete.
func errOwesWithoutID() error {
	return httpx.Internal("Failed to get seed-required nCore IDs",
		errors.New("a row that owes seeding has no usable nCore ID"))
}

// SeedStatus maps each nCore ID on hitnrun.php to whether it still owes
// seeding: false only when the time-spent cell is exactly "-". A missing or
// empty cell owes. A row that owes seeding but has no numeric ID is an error;
// one that owes nothing is skipped. It reads both
// views of the page, because only the "all" view lists finished torrents; when
// an ID occurs more than once, owing wins. It fails when either view cannot be
// read or is not the hit'n'run page.
func (c *Client) SeedStatus(ctx context.Context) (map[string]bool, error) {
	slog.Debug("getting nCore seed status")
	status := map[string]bool{}
	for _, all := range []bool{false, true} {
		entries, err := c.hitnrunEntries(ctx, all)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.ID == "" {
				if e.Owes {
					return nil, errOwesWithoutID()
				}
				continue
			}
			status[e.ID] = status[e.ID] || e.Owes
		}
	}
	return status, nil
}

// SeedRequiredIDs returns the nCore IDs on hitnrun.php that still need
// seeding, in page order: rows whose time-spent cell is not "-". A row that
// owes seeding but has no numeric ID is an error.
func (c *Client) SeedRequiredIDs(ctx context.Context) ([]string, error) {
	slog.Debug("getting seed-required nCore IDs")
	entries, err := c.hitnrunEntries(ctx, false)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, e := range entries {
		if !e.Owes {
			continue
		}
		if e.ID == "" {
			return nil, errOwesWithoutID()
		}
		ids = append(ids, e.ID)
	}
	return ids, nil
}

var infoHashRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// InfoHashByID returns the info hash of nCore torrent id. Unless the details
// store has it, it fetches the details page and the .torrent file, and stores
// what it read, so call it sparingly. A torrent nCore no longer has is a
// *TorrentNotFoundError.
func (c *Client) InfoHashByID(ctx context.Context, id string) (string, error) {
	if d, ok := c.details.get(id); ok && infoHashRe.MatchString(d.InfoHash) {
		return d.InfoHash, nil
	}
	u, err := c.TorrentURLByID(ctx, id)
	if err != nil {
		return "", err
	}
	_, d, err := c.Torrents.Download(ctx, u)
	if err != nil {
		return "", httpx.Internal("Failed to get torrent info hash for nCore ID "+id, err)
	}
	if err := c.details.put(id, d); err != nil {
		slog.WarnContext(ctx, "Failed to store torrent details", "ncore_id", id, "error", err)
	}
	return d.InfoHash, nil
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
