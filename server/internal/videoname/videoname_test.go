package videoname

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
)

type goldenSeason struct {
	Seasons        []int     `json:"seasons"`
	EpisodeNumbers []float64 `json:"episodeNumbers"`
	FullSeason     bool      `json:"fullSeason"`
}

type goldenRecord struct {
	Name       string        `json:"name"`
	Resolution *string       `json:"resolution"`
	Season     *goldenSeason `json:"season"`
}

func loadGolden(t *testing.T) []goldenRecord {
	t.Helper()
	data, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var records []goldenRecord
	if err := json.Unmarshal(data, &records); err != nil {
		t.Fatal(err)
	}
	if len(records) < 300 {
		t.Fatalf("golden corpus too small: %d", len(records))
	}
	return records
}

func TestResolutionGolden(t *testing.T) {
	for _, rec := range loadGolden(t) {
		got, ok := ParseResolution(rec.Name)
		switch {
		case rec.Resolution == nil && ok:
			t.Errorf("%q: got %q, want none", rec.Name, got)
		case rec.Resolution != nil && (!ok || string(got) != *rec.Resolution):
			t.Errorf("%q: got %q (ok=%v), want %q", rec.Name, got, ok, *rec.Resolution)
		}
	}
}

func TestSeasonGolden(t *testing.T) {
	mismatches := 0
	for _, rec := range loadGolden(t) {
		got := ParseSeason(rec.Name)
		if seasonMatches(got, rec.Season) {
			continue
		}
		mismatches++
		t.Errorf("%q: want %s, got %s", rec.Name, formatGoldenSeason(rec.Season), formatSeason(got))
	}
	if mismatches > 0 {
		t.Logf("%d season mismatches", mismatches)
	}
}

func seasonMatches(got *Season, want *goldenSeason) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return slices.Equal(got.Seasons, want.Seasons) &&
		slices.Equal(got.EpisodeNumbers, want.EpisodeNumbers) &&
		got.FullSeason == want.FullSeason
}

func formatGoldenSeason(s *goldenSeason) string {
	if s == nil {
		return "nil"
	}
	return fmt.Sprintf("{seasons:%v episodes:%v full:%v}", s.Seasons, s.EpisodeNumbers, s.FullSeason)
}

func formatSeason(s *Season) string {
	if s == nil {
		return "nil"
	}
	return fmt.Sprintf("{seasons:%v episodes:%v full:%v}", s.Seasons, s.EpisodeNumbers, s.FullSeason)
}
