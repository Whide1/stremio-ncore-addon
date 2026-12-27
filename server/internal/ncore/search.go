package ncore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/fetch"
	"github.com/Whide1/stremio-ncore-addon/server/internal/media"
	"github.com/Whide1/stremio-ncore-addon/server/internal/telemetry"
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
		slog.ErrorContext(ctx, "some pages failed to fetch when getting all nCore pages", "error", err)
	}
	for _, pg := range pages[2:] {
		results = append(results, pg...)
	}
	return results, nil
}

// SearchByIMDb returns the torrents nCore lists for an IMDb ID.
// With a season and an episode, torrents whose release name clearly names
// another episode are not downloaded.
func (c *Client) SearchByIMDb(ctx context.Context, imdbID string, t media.Type, season, episode string) ([]*Torrent, error) {
	return c.search(ctx, imdbID, "imdb", t, season, episode)
}

// SearchByTitle returns the torrents nCore lists for a release-name search.
// A name can match a different film or show, so they are all speculated.
func (c *Client) SearchByTitle(ctx context.Context, title string, t media.Type, season, episode string) ([]*Torrent, error) {
	ts, err := c.search(ctx, title, "name", t, season, episode)
	for _, tr := range ts {
		tr.IsSpeculated = true
	}
	return ts, err
}

func (c *Client) search(ctx context.Context, what, by string, t media.Type, season, episode string) ([]*Torrent, error) {
	start := time.Now()
	ctx, span := telemetry.Start(ctx, "ncore.search", telemetry.Str("by", by))
	defer span.End()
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
		span.Fail()
		return nil, err
	}
	loginDur := time.Since(start)
	pagesStart := time.Now()
	results, err := allPages(ctx, func(ctx context.Context, page int) (searchPage, error) {
		pageStart := time.Now()
		pctx, pspan := telemetry.Start(ctx, "ncore.page", telemetry.Int("page", page))
		status, body, err := c.get(pctx, c.SearchPages, base+strconv.Itoa(page), cookies, pageTimeout)
		pspan.Set(telemetry.Int("status", status))
		if err != nil {
			pspan.Fail()
		}
		pspan.End()
		telemetry.Ncore(time.Since(pageStart), "page")
		if err != nil {
			return searchPage{}, err
		}
		// Like TS, the body is parsed whatever the status.
		p, ok := parsePage(body)
		if !ok {
			slog.DebugContext(ctx, "nCore search page is not JSON, treating it as empty", "page", page, "status", status)
		}
		return p, nil
	})
	if err != nil {
		span.Fail()
		return nil, fmt.Errorf("nCore search: %w", err)
	}
	pagesDur := time.Since(pagesStart)

	wanted := make([]SearchResult, 0, len(results))
	for _, r := range results {
		if !otherEpisode(r.ReleaseName, season, episode) {
			wanted = append(wanted, r)
		}
	}
	torrentsStart := time.Now()
	torrents, st := c.download(ctx, wanted)
	span.Set(telemetry.Int("results", len(results)), telemetry.Int("skipped", len(results)-len(wanted)),
		telemetry.Int("from_disk", st.fromDisk), telemetry.Int("downloaded", st.downloaded), telemetry.Int("failed", st.failed))
	telemetry.TorrentSkipped(len(results) - len(wanted))
	telemetry.TorrentDetails("disk", st.fromDisk)
	telemetry.TorrentDetails("network", st.downloaded)
	telemetry.TorrentDetails("failed", st.failed)
	slog.InfoContext(ctx, "nCore search", "login_ms", loginDur.Milliseconds(), "pages_ms", pagesDur.Milliseconds(),
		"torrents_ms", time.Since(torrentsStart).Milliseconds(), "results", len(results),
		"skipped", len(results)-len(wanted), "from_disk", st.fromDisk, "downloaded", st.downloaded,
		"failed", st.failed, "slowest_ms", st.slowest.Milliseconds())
	return torrents, nil
}

// seasonEpisodeRe finds an explicit season marker (S01) or season and
// episode marker (S01E02) in a release name.
var seasonEpisodeRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s(\d{1,3})(?:e(\d{1,4}))?`)

// moreRe matches what follows a marker that names more seasons or episodes: a
// range or a list (S01-S05, S01E01-10, S01E01.E02, S01E01+02).
var moreRe = regexp.MustCompile(`(?i)^(?:[\s._]*[-\x{2013}+&,~][\s._]*[se]?|[\s._]+[se])\d`)

// listRe matches a list or range that moreRe does not cover (S01E01_02,
// S01E01/02, S01E01.02.03, "S01E01 to 08", "S01 es 02 evad"): separators,
// an optional word for "to"/"and", then another number that ends there. A
// resolution (1080p) or a year (2026) is not a number that ends there.
var listRe = regexp.MustCompile(`(?i)^[^a-z0-9]+(?:(?:to|és|es|tól|től|tol)[^a-z0-9]+)?[se]?\d{1,3}(?:[^a-z0-9]|$)`)

// otherEpisode reports whether a release name clearly names another season
// or episode than the requested one, so its .torrent need not be downloaded.
// It skips only a name with exactly one marker that is a single episode
// (SxxEyy) or a whole season (Sxx) and differs from the request. Everything
// else is kept: no marker, several markers, ranges and anything ambiguous,
// because a wrongly skipped torrent is a missing stream and a wrongly kept
// one only costs a download. videoname.ParseSeason is not used: it reads a
// year such as 2026 as S20E26.
func otherEpisode(releaseName, season, episode string) bool {
	if season == "" || episode == "" {
		return false
	}
	s, okS := jsParseInt(season)
	e, okE := jsParseInt(episode)
	if !okS || !okE {
		return false
	}
	ms := seasonEpisodeRe.FindAllStringSubmatchIndex(releaseName, -1)
	if len(ms) != 1 {
		return false
	}
	m := ms[0]
	rest := releaseName[m[1]:]
	// A letter or digit right after the marker (S01E02E03, S01E02Proper)
	// is something this matcher does not understand.
	if rest != "" && (rest[0] >= '0' && rest[0] <= '9' || rest[0]|0x20 >= 'a' && rest[0]|0x20 <= 'z') {
		return false
	}
	if moreRe.MatchString(rest) || listRe.MatchString(rest) {
		return false
	}
	gotS, _ := strconv.Atoi(releaseName[m[2]:m[3]])
	if gotS != s {
		// Season packs often include the specials (season 0).
		return m[4] >= 0 || s != 0
	}
	if m[4] < 0 {
		return false
	}
	gotE, _ := strconv.Atoi(releaseName[m[4]:m[5]])
	return gotE != e
}

// downloadStats counts how download got the details of a search's results.
type downloadStats struct {
	fromDisk, downloaded, failed int
	// slowest is the longest single .torrent fetch, queue time included.
	slowest time.Duration
}

// download returns the details of every result: from the disk store when it
// has them, else by fetching the .torrent concurrently (the fetcher batches
// them) and storing the details. Failures are logged and skipped; order is
// kept.
func (c *Client) download(ctx context.Context, results []SearchResult) ([]*Torrent, downloadStats) {
	var st downloadStats
	torrents := make([]*Torrent, len(results))
	errs := make([]error, len(results))
	saveErrs := make([]error, len(results))
	took := make([]time.Duration, len(results))
	var wg sync.WaitGroup
	for i, r := range results {
		if d, ok := c.details.get(r.TorrentID); ok {
			torrents[i] = NewTorrent(r, d)
			st.fromDisk++
			continue
		}
		wg.Go(func() {
			// Starts at the request, so the time in the batch queue shows.
			begin := time.Now()
			tctx, span := telemetry.Start(ctx, "ncore.torrent")
			tctx, tr := fetch.WithTrace(tctx)
			_, d, err := c.Torrents.Download(tctx, r.DownloadURL)
			took[i] = time.Since(begin)
			span.Set(telemetry.Int("status", tr.Status()), telemetry.Millis("queue_ms", tr.Queue()),
				telemetry.Int("attempts", tr.Attempts()))
			if validID(r.TorrentID) {
				span.Set(telemetry.Str("ncore_id", r.TorrentID))
			}
			if err != nil {
				span.Fail()
			}
			span.End()
			telemetry.Ncore(took[i], "torrent")
			if err != nil {
				errs[i] = fmt.Errorf("nCore ID %s: %w", r.TorrentID, err)
				return
			}
			torrents[i] = NewTorrent(r, d)
			saveErrs[i] = c.details.put(r.TorrentID, d)
		})
	}
	wg.Wait()
	for _, d := range took {
		st.slowest = max(st.slowest, d)
	}
	if err := errors.Join(errs...); err != nil {
		slog.ErrorContext(ctx, "encountered errors while fetching torrent details", "error", err)
	}
	if err := errors.Join(saveErrs...); err != nil {
		slog.WarnContext(ctx, "Failed to store torrent details on disk", "error", err)
	}
	out := make([]*Torrent, 0, len(torrents))
	for _, t := range torrents {
		if t != nil {
			out = append(out, t)
		}
	}
	st.downloaded = len(out) - st.fromDisk
	st.failed = len(results) - len(out)
	return out, st
}
