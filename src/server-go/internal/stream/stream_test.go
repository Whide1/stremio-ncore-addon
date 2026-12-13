package stream

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/media"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/ncore"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/torrentfile"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
)

func TestFormatBytes(t *testing.T) {
	tests := map[int64]string{
		0:             "0 Bytes",
		1:             "1 B",
		1023:          "1023 B",
		1024:          "1 KiB",
		1536:          "1.5 KiB",
		1152:          "1.13 KiB", // 1.125 ties round up like toFixed
		1234567890:    "1.15 GiB",
		1 << 40:       "1 TiB",
		1 << 50:       "1 PiB",
		1048576 + 512: "1 MiB",
	}
	for n, want := range tests {
		if got := FormatBytes(n); got != want {
			t.Errorf("FormatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestDescription(t *testing.T) {
	flag := map[user.Language]string{user.LanguageEN: "🇬🇧", user.LanguageHU: "🇭🇺"}
	for _, disp := range []user.Language{user.LanguageEN, user.LanguageHU} {
		for _, tl := range []user.Language{user.LanguageEN, user.LanguageHU} {
			for _, rec := range []bool{false, true} {
				for _, spec := range []bool{false, true} {
					want := ""
					if spec {
						if disp == user.LanguageHU {
							want += "⚠️ Bizonytalan forrás ⚠️\nEz lehet egy másik torrent!\n"
						} else {
							want += "⚠️ Speculated source ⚠️\nThis might be a different torrent!\n"
						}
					} else if rec {
						if disp == user.LanguageHU {
							want += "⭐️ Ajánlott\n"
						} else {
							want += "⭐️ Recommended\n"
						}
					}
					want += flag[tl] + " | HD (720p) | 1.15 GiB\nExample.Movie.mkv\n⬆️ 150"
					got := Description(DescriptionInput{
						DisplayLanguage: disp, TorrentLanguage: tl, IsRecommended: rec, IsSpeculated: spec,
						FileName: "Example.Movie.mkv", FileSize: 1234567890, Resolution: "HD (720p)", Seeders: 150,
					})
					if got != want {
						t.Errorf("disp=%s tl=%s rec=%v spec=%v:\n got %q\nwant %q", disp, tl, rec, spec, got, want)
					}
				}
			}
		}
	}
}

func TestDescriptionSnapshotsVerbatim(t *testing.T) {
	// Spot checks copied from the TS snapshot file.
	got := Description(DescriptionInput{DisplayLanguage: user.LanguageHU, TorrentLanguage: user.LanguageEN, IsRecommended: true,
		FileName: "Example.Movie.mkv", FileSize: 1234567890, Resolution: "HD (720p)", Seeders: 150})
	if got != "⭐️ Ajánlott\n🇬🇧 | HD (720p) | 1.15 GiB\nExample.Movie.mkv\n⬆️ 150" {
		t.Errorf("got %q", got)
	}
}

func TestDescriptionTorbox(t *testing.T) {
	base := DescriptionInput{DisplayLanguage: user.LanguageEN, TorrentLanguage: user.LanguageEN, IsRecommended: true,
		FileName: "f.mkv", FileSize: 1024, Resolution: "HD (720p)", Seeders: 1}
	base.TorboxStatus = "cached"
	if got := Description(base); got != "⚡ TorBox\n⭐️ Recommended\n🇬🇧 | HD (720p) | 1 KiB\nf.mkv\n⬆️ 1" {
		t.Errorf("cached: %q", got)
	}
	base.TorboxStatus = "uncached"
	if got := Description(base); !strings.HasPrefix(got, "⏳ Downloads on TorBox first\n") {
		t.Errorf("uncached: %q", got)
	}
	base.DisplayLanguage = user.LanguageHU
	if got := Description(base); !strings.HasPrefix(got, "⏳ Először letöltődik a TorBoxra\n") {
		t.Errorf("uncached hu: %q", got)
	}
}

func tor(cat ncore.Category, name string, length int64) *ncore.Torrent {
	return &ncore.Torrent{
		SourceID: "1234567", Name: name, InfoHash: "abcdef1234567890abcdef1234567890abcdef12", Category: cat, Seeders: 100,
		Files: []torrentfile.File{{Name: name + ".mkv", Path: name + "/" + name + ".mkv", Length: length}},
	}
}

func TestOrder(t *testing.T) {
	hu720 := tor("hd_hun", "A.720p", 1)
	en1080 := tor("hd", "B.1080p", 1)
	hu1080 := tor("hd_hun", "C.1080p", 1)
	en720 := tor("hd", "D.720p", 1)
	got := Order([]*ncore.Torrent{en720, hu720, en1080, hu1080}, user.LanguageHU, []user.Resolution{user.R1080P}, media.Movie, "", "")
	want := []*ncore.Torrent{hu1080, hu720, en1080, en720}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("pos %d: got %s want %s", i, got[i].Name, want[i].Name)
		}
	}
}

func TestOrderIsStable(t *testing.T) {
	var in []*ncore.Torrent
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		in = append(in, tor("hd", n+".1080p", 1))
	}
	got := Order(in, user.LanguageHU, nil, media.Movie, "", "")
	for i := range in {
		if got[i] != in[i] {
			t.Fatalf("order changed at %d", i)
		}
	}
	if in[0].Name != "a.1080p" {
		t.Fatal("input mutated")
	}
}

func TestFromTorrentLocal(t *testing.T) {
	tr := tor("hd_hun", "The.Movie.2026.1080p.BluRay.x264", 1234567890)
	tr.Files = append([]torrentfile.File{{Name: "x.nfo", Path: "x.nfo", Length: 1}}, tr.Files...)
	s := FromTorrent(FromTorrentInput{Torrent: tr, FileIndex: 1, Token: "tok123", AddonURL: "https://addon.example",
		IMDbID: "tt1234567", Type: media.Movie, IsRecommended: true, PreferredLanguage: user.LanguageHU})
	re := regexp.MustCompile(`^https://addon\.example/api/auth/tok123/stream\?type=movie&imdbId=tt1234567&torrentSourceId=1234567&infoHash=abcdef1234567890abcdef1234567890abcdef12&filePath=The\.Movie\.2026\.1080p\.BluRay\.x264%2FThe\.Movie\.2026\.1080p\.BluRay\.x264\.mkv$`)
	if !re.MatchString(s.URL) {
		t.Errorf("url %s", s.URL)
	}
	if s.InfoHash != tr.InfoHash || s.FileIdx == nil || *s.FileIdx != 1 || s.Name != "stremio-ncore-addon" {
		t.Errorf("%+v", s)
	}
	if s.BehaviorHints != (BehaviorHints{Filename: "The.Movie.2026.1080p.BluRay.x264.mkv", BingeGroup: "stremio-ncore-addon/ncore/1234567", VideoSize: 1234567890, NotWebReady: true}) {
		t.Errorf("%+v", s.BehaviorHints)
	}
	if s.Description != "⭐️ Ajánlott\n🇭🇺 | HD (1080P) | 1.15 GiB\nThe.Movie.2026.1080p.BluRay.x264.mkv\n⬆️ 100" {
		t.Errorf("%q", s.Description)
	}
}

func TestFromTorrentFileIdxZeroIsEmitted(t *testing.T) {
	tr := tor("hd", "M.720p", 5)
	s := FromTorrent(FromTorrentInput{Torrent: tr, FileIndex: 0, Token: "t", AddonURL: "http://a", IMDbID: "tt1", Type: media.Movie, PreferredLanguage: user.LanguageEN})
	b, _ := json.Marshal(s)
	if !strings.Contains(string(b), `"fileIdx":0`) || !strings.Contains(string(b), `"infoHash"`) {
		t.Errorf("%s", b)
	}
}

func TestFromTorrentTorbox(t *testing.T) {
	tr := tor("hd", "M.720p", 5)
	yes, no := true, false
	c := FromTorrent(FromTorrentInput{Torrent: tr, Token: "t", AddonURL: "http://a", IMDbID: "tt1", Type: media.Movie, PreferredLanguage: user.LanguageEN, Torbox: &yes})
	if c.InfoHash != "" || c.FileIdx != nil || c.Name != "stremio-ncore-addon ⚡" || !strings.HasPrefix(c.Description, "⚡ TorBox\n") || !strings.Contains(c.URL, "infoHash=abcdef") {
		t.Errorf("%+v", c)
	}
	b, _ := json.Marshal(c)
	if strings.Contains(string(b), "infoHash\"") && strings.Contains(string(b), `"fileIdx"`) {
		t.Errorf("%s", b)
	}
	u := FromTorrent(FromTorrentInput{Torrent: tr, Token: "t", AddonURL: "http://a", IMDbID: "tt1", Type: media.Movie, PreferredLanguage: user.LanguageHU, Torbox: &no})
	if u.Name != "stremio-ncore-addon" || !strings.HasPrefix(u.Description, "⏳ Először letöltődik a TorBoxra\n") {
		t.Errorf("%+v", u)
	}
}

func TestQueryEscape(t *testing.T) {
	if got := formEscape("a b/c~d*e-_.ö&=+"); got != "a+b%2Fc%7Ed*e-_.%C3%B6%26%3D%2B" {
		t.Errorf("%s", got)
	}
}

func cinemeta(t *testing.T, status int, body string) *Cinemeta {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/meta/series/tt1234567.json" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &Cinemeta{BaseURL: srv.URL}
}

func TestCinemeta(t *testing.T) {
	name, err := cinemeta(t, 200, `{"meta":{"type":"series","imdb_id":"tt1234567","name":"Example show"}}`).Name(context.Background(), media.Series, "tt1234567")
	if err != nil || name != "Example show" {
		t.Fatalf("%q %v", name, err)
	}
	for _, c := range []struct {
		status int
		body   string
	}{{500, "Internal Server Error"}, {404, `{}`}, {200, `{"invalid":"data"}`}, {200, `not json`}, {200, `{"meta":{"imdb_id":"tt1","name":"x"}}`}} {
		if _, err := cinemeta(t, c.status, c.body).Name(context.Background(), media.Series, "tt1234567"); err == nil {
			t.Errorf("%d %s: want error", c.status, c.body)
		}
	}
}
