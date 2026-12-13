package videoname

import (
	"encoding/json"
	"os"
	"testing"
)

type goldenSeason struct {
	Seasons        []int `json:"seasons"`
	EpisodeNumbers []int `json:"episodeNumbers"`
	FullSeason     bool  `json:"fullSeason"`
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
