package ncore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/media"
)

// Category filters from ncore.constants.ts.
const (
	movieCategories  = "xvid_hun,xvid,dvd_hun,dvd,dvd9_hun,dvd9,hd_hun,hd"
	seriesCategories = "xvidser_hun,xvidser,dvdser_hun,dvdser,hdser_hun,hdser"
)

// searchPage is one page of nCore's JSON search response.
type searchPage struct {
	Results []SearchResult
	Total   int
}

// parsePage decodes a search page. ok is false when body is not a JSON
// object with a results array (nCore sends HTML when there are no results,
// when logged out or during maintenance); the page is then empty.
//
// Like TS's JSON.parse, it does not reject a page for a field of an
// unexpected type: string fields also accept numbers and booleans (as
// their JSON text), and freeleech accepts numbers and strings by JS
// truthiness. A results entry that is not an object is skipped.
func parsePage(body []byte) (p searchPage, ok bool) {
	var raw struct {
		Results *[]json.RawMessage `json:"results"`
		Total   json.RawMessage    `json:"total_results"`
	}
	if err := json.Unmarshal(body, &raw); err != nil || raw.Results == nil {
		return searchPage{}, false
	}
	// total_results is a string in practice; accept a number too, like
	// JS parseInt. Not a number → 0, so no further pages are fetched.
	total, _ := jsParseInt(looseString(raw.Total))
	results := make([]SearchResult, 0, len(*raw.Results))
	for _, item := range *raw.Results {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(item, &m); err != nil || m == nil {
			continue
		}
		results = append(results, SearchResult{
			TorrentID:   looseString(m["torrent_id"]),
			Category:    Category(looseString(m["category"])),
			ReleaseName: looseString(m["release_name"]),
			DetailsURL:  looseString(m["details_url"]),
			DownloadURL: looseString(m["download_url"]),
			Freeleech:   looseBool(m["freeleech"]),
			IMDBID:      looseString(m["imdb_id"]),
			IMDBRating:  looseString(m["imdb_rating"]),
			Size:        looseString(m["size"]),
			Type:        looseString(m["type"]),
			Leechers:    looseString(m["leechers"]),
			Seeders:     looseString(m["seeders"]),
		})
	}
	return searchPage{Results: results, Total: total}, true
}

// looseString returns a JSON string's value, or the JSON text of a number
// or boolean; null, missing, arrays and objects give "".
func looseString(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(v, &n) == nil {
		return n.String()
	}
	var b bool
	if json.Unmarshal(v, &b) == nil {
		return strconv.FormatBool(b)
	}
	return ""
}

// looseBool applies JS truthiness to a JSON boolean, number or string.
func looseBool(v json.RawMessage) bool {
	var b bool
	if json.Unmarshal(v, &b) == nil {
		return b
	}
	var n float64
	if json.Unmarshal(v, &n) == nil {
		return n != 0
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s != ""
	}
	// Objects and arrays are truthy; null and missing are not.
	t := strings.TrimSpace(string(v))
	return strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")
}

// keepSearchPage is the search cache predicate: it keeps exactly the
// pages parsePage accepts.
func keepSearchPage(_ *http.Response, body []byte) bool {
	_, ok := parsePage(body)
	return ok
}

// allPages mirrors getAllPages in ncore.utils.ts: page 1, then pages
// 2..ceil(total/len(page 1)) concurrently. A failed later page is logged
// and skipped; a failed first page is returned as the error. Results keep
// page order.
func allPages(ctx context.Context, get func(context.Context, int) (searchPage, error)) ([]SearchResult, error) {
	first, err := get(ctx, 1)
	if err != nil {
		return nil, err
	}
	results := first.Results
	n := len(first.Results)
	// n == 0 would make JS compute an infinite page count; stop instead.
	if n == 0 || first.Total <= n {
		return results, nil
	}
	last := (first.Total + n - 1) / n
	pages := make([][]SearchResult, last+1)
	errs := make([]error, last+1)
	var wg sync.WaitGroup
	for p := 2; p <= last; p++ {
		wg.Go(func() {
			pg, err := get(ctx, p)
			if err != nil {
				errs[p] = fmt.Errorf("page %d: %w", p, err)
				return
			}
			pages[p] = pg.Results
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		slog.Error("some pages failed to fetch when getting all nCore pages", "error", err)
	}
	for _, pg := range pages[2:] {
		results = append(results, pg...)
	}
	return results, nil
}

// SearchByIMDb returns the torrents nCore lists for an IMDb ID.
func (c *Client) SearchByIMDb(ctx context.Context, imdbID string, t media.Type) ([]*Torrent, error) {
	return c.search(ctx, imdbID, "imdb", t)
}

// SearchByTitle returns the torrents nCore lists for a release-name search.
func (c *Client) SearchByTitle(ctx context.Context, title string, t media.Type) ([]*Torrent, error) {
	return c.search(ctx, title, "name", t)
}

func (c *Client) search(ctx context.Context, what, by string, t media.Type) ([]*Torrent, error) {
	categories := movieCategories
	if t == media.Series {
		categories = seriesCategories
	}
	// Same parameter order as the TS server, so cache keys stay stable.
	base := c.BaseURL + "/torrents.php?" + strings.Join([]string{
		"mire=" + url.QueryEscape(what),
		"miben=" + by,
		"miszerint=seeders",
		"kivalasztott_tipus=" + url.QueryEscape(categories),
		"tipus=kivalasztottak_kozott",
		"jsons=true",
	}, "&") + "&oldal="

	cookies, err := c.Cookies(ctx)
	if err != nil {
		return nil, err
	}
	results, err := allPages(ctx, func(ctx context.Context, page int) (searchPage, error) {
		status, body, err := c.get(ctx, c.SearchPages, base+strconv.Itoa(page), cookies, pageTimeout)
		if err != nil {
			return searchPage{}, err
		}
		// Like TS, the body is parsed whatever the status.
		p, ok := parsePage(body)
		if !ok {
			slog.Debug("nCore search page is not JSON, treating it as empty", "page", page, "status", status)
		}
		return p, nil
	})
	if err != nil {
		return nil, fmt.Errorf("nCore search: %w", err)
	}
	return c.download(ctx, results), nil
}

// download fetches every result's .torrent concurrently (the fetcher
// batches them). Failures are logged and skipped; order is kept.
func (c *Client) download(ctx context.Context, results []SearchResult) []*Torrent {
	torrents := make([]*Torrent, len(results))
	errs := make([]error, len(results))
	var wg sync.WaitGroup
	for i, r := range results {
		wg.Go(func() {
			_, d, err := c.Torrents.Download(ctx, r.DownloadURL)
			if err != nil {
				errs[i] = fmt.Errorf("nCore ID %s: %w", r.TorrentID, err)
				return
			}
			torrents[i] = NewTorrent(r, d)
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		slog.Error("encountered errors while fetching torrent details", "error", err)
	}
	out := make([]*Torrent, 0, len(torrents))
	for _, t := range torrents {
		if t != nil {
			out = append(out, t)
		}
	}
	return out
}
