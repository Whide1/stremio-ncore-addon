package ncore

import (
	"os"
	"testing"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/media"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/torrentfile"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/videoname"
)

func details(t *testing.T, cat Category, files ...torrentfile.File) *Torrent {
	t.Helper()
	return NewTorrent(SearchResult{TorrentID: "1", Category: cat, ReleaseName: "Rel", Seeders: "7"},
		&torrentfile.Details{InfoHash: "abc", Name: "Rel", Files: files})
}

func parseFile(t *testing.T, name string) *torrentfile.Details {
	t.Helper()
	b, err := os.ReadFile("../torrentfile/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	d, err := torrentfile.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDisplayResolution(t *testing.T) {
	cases := map[Category]string{
		"xvid_hun": "SD", "xvid": "SD", "xvidser_hun": "SD", "xvidser": "SD",
		"dvd_hun": "DVD", "dvd": "DVD", "dvdser_hun": "DVD", "dvdser": "DVD",
		"dvd9_hun": "DVD9", "dvd9": "DVD9",
		"hd_hun": "HD", "hd": "HD", "hdser_hun": "HD", "hdser": "HD",
	}
	for c, want := range cases {
		got := details(t, c).DisplayResolution(videoname.R720P)
		if got != want+" (720P)" {
			t.Errorf("%s: got %q", c, got)
		}
	}
}

func TestLanguage(t *testing.T) {
	hu := []Category{"xvid_hun", "dvd_hun", "dvd9_hun", "hd_hun", "xvidser_hun", "dvdser_hun", "hdser_hun"}
	en := []Category{"xvid", "dvd", "dvd9", "hd", "xvidser", "dvdser", "hdser"}
	for _, c := range hu {
		if details(t, c).Language() != user.LanguageHU {
			t.Errorf("%s should be hu", c)
		}
	}
	for _, c := range en {
		if details(t, c).Language() != user.LanguageEN {
			t.Errorf("%s should be en", c)
		}
	}
}

func TestFallbackAndFileResolution(t *testing.T) {
	if details(t, "xvidser_hun").FallbackResolution() != videoname.R480P {
		t.Error("xvidser_hun fallback")
	}
	if details(t, "hd").FallbackResolution() != videoname.R720P {
		t.Error("hd fallback")
	}
	tr := details(t, "xvid")
	if tr.FileResolution("Movie.1080p.mkv") != videoname.R1080P {
		t.Error("parsed resolution")
	}
	if tr.FileResolution("Movie.mkv") != videoname.R480P {
		t.Error("fallback resolution")
	}
}

func TestNewTorrent(t *testing.T) {
	tr := details(t, "hd")
	if tr.Name != "Rel" || tr.ReleaseName != "Rel" || tr.SourceID != "1" || tr.InfoHash != "abc" || tr.Seeders != 7 || tr.IsSpeculated {
		t.Errorf("%+v", tr)
	}
	if NewTorrent(SearchResult{Seeders: "x"}, &torrentfile.Details{}).Seeders != 0 {
		t.Error("bad seeders")
	}
	if SourceName != "ncore" {
		t.Error("source name")
	}
}

func TestSearchedFileMentalist(t *testing.T) {
	d := parseFile(t, "mentalist.torrent")
	tr := NewTorrent(SearchResult{Category: "hdser_hun"}, d)
	name := func(s string) string {
		return "The.Mentalist." + s + ".1080p.AMZN.WEB-DL.DDP5.1.H.264.HUN.ENG-pcroland.mkv"
	}
	for _, c := range []struct{ s, e, want string }{{"1", "1", "S01E01"}, {"3", "10", "S03E10"}, {"5", "20", "S05E20"}} {
		i, ok := tr.SearchedFile(media.Series, c.s, c.e)
		if !ok || tr.Files[i].Name != name(c.want) {
			t.Errorf("%s/%s: %d %v", c.s, c.e, i, ok)
		}
	}
	for _, c := range [][2]string{{"1", "25"}, {"8", "1"}} {
		if _, ok := tr.SearchedFile(media.Series, c[0], c[1]); ok {
			t.Errorf("%v should not match", c)
		}
	}

	sample := torrentfile.File{Name: "The.Mentalist.S01E01.1080p.AMZN.WEB-DL.DDP5.1.H.264.HUN.ENG-A-SAMPLE.mkv", Length: 123456}
	sample.Path = sample.Name
	tr2 := NewTorrent(SearchResult{Category: "hdser"}, &torrentfile.Details{Files: append([]torrentfile.File{sample}, d.Files...)})
	i, ok := tr2.SearchedFile(media.Series, "1", "1")
	if !ok || tr2.Files[i].Name != name("S01E01") {
		t.Errorf("sample: %d %v", i, ok)
	}
}

func TestSearchedFileMovie(t *testing.T) {
	d := parseFile(t, "one-battle.torrent")
	tr := NewTorrent(SearchResult{Category: "hd"}, d)
	i, ok := tr.SearchedFile(media.Movie, "", "")
	if !ok || tr.Files[i].Name != "fulcrum-one.battle.after.another.2025.web.mkv" {
		t.Errorf("%d %v", i, ok)
	}
}

func f(name string, size int64) torrentfile.File {
	return torrentfile.File{Name: name, Path: name, Length: size}
}

func TestSearchedFileSeasonPack(t *testing.T) {
	tr := NewTorrent(SearchResult{Category: "hdser"}, &torrentfile.Details{
		Name: "Show.S02.COMPLETE.1080p",
		Files: []torrentfile.File{
			f("Show.S02E05.1080p.mkv", 10), f("Show.S02E07.1080p.mkv", 10), f("Show.S02E07.sample.mkv", 10),
		}})
	i, ok := tr.SearchedFile(media.Series, "2", "7")
	if !ok || i != 1 {
		t.Errorf("got %d %v", i, ok)
	}
	if _, ok := tr.SearchedFile(media.Series, "2", "9"); ok {
		t.Error("episode 9 should not match")
	}
	if i, ok := tr.SearchedFile(media.Series, "02", "07abc"); !ok || i != 1 {
		t.Errorf("parseInt semantics: %d %v", i, ok)
	}
}

func TestSearchedFileFullSeasonFile(t *testing.T) {
	tr := NewTorrent(SearchResult{Category: "hdser"}, &torrentfile.Details{
		Files: []torrentfile.File{f("Show.S02.Complete.1080p.mkv", 10)}})
	for _, e := range []string{"1", "5", "99"} {
		if i, ok := tr.SearchedFile(media.Series, "2", e); !ok || i != 0 {
			t.Errorf("episode %s: %d %v", e, i, ok)
		}
	}
	if _, ok := tr.SearchedFile(media.Series, "3", "1"); ok {
		t.Error("season 3 should not match")
	}
}

func TestSearchedFileNoSeasonForSeries(t *testing.T) {
	tr := NewTorrent(SearchResult{Category: "hdser"}, &torrentfile.Details{
		Files: []torrentfile.File{f("a.mkv", 5), f("b.mkv", 50), f("c.mkv", 50)}})
	for _, args := range [][2]string{{"", ""}, {"", "1"}, {"1", ""}} {
		if i, ok := tr.SearchedFile(media.Series, args[0], args[1]); !ok || i != 1 {
			t.Errorf("%v: %d %v", args, i, ok)
		}
	}
}

func TestSearchedFileNonNumericEpisode(t *testing.T) {
	tr := NewTorrent(SearchResult{Category: "hdser"}, &torrentfile.Details{
		Files: []torrentfile.File{f("Show.S02.Complete.1080p.mkv", 10), f("Show.S01E01.mkv", 10)}})
	if _, ok := tr.SearchedFile(media.Series, "1", "x"); ok {
		t.Error("non-numeric episode should not match")
	}
	if _, ok := tr.SearchedFile(media.Series, "x", "1"); ok {
		t.Error("non-numeric season should not match")
	}
}

func TestSearchedFileNoFiles(t *testing.T) {
	tr := NewTorrent(SearchResult{Category: "hd"}, &torrentfile.Details{})
	if _, ok := tr.SearchedFile(media.Movie, "", ""); ok {
		t.Error("movie with no files")
	}
	if _, ok := tr.SearchedFile(media.Series, "1", "1"); ok {
		t.Error("series with no files")
	}
}

func TestJSParseInt(t *testing.T) {
	for in, want := range map[string]int{"07": 7, "7abc": 7, " 12": 12, "-3": -3, "+4": 4} {
		got, ok := jsParseInt(in)
		if !ok || got != want {
			t.Errorf("%q: %d %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "x", "-", "."} {
		if _, ok := jsParseInt(in); ok {
			t.Errorf("%q should fail", in)
		}
	}
}
