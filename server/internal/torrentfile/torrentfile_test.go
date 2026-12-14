package torrentfile

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

type goldenFile struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Length int64  `json:"length"`
	Offset int64  `json:"offset"`
}

type goldenEntry struct {
	InfoHash string       `json:"infoHash"`
	Name     string       `json:"name"`
	Files    []goldenFile `json:"files"`
}

func TestParseGolden(t *testing.T) {
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden map[string]goldenEntry
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	if len(golden) != 3 {
		t.Fatalf("expected 3 golden entries, got %d", len(golden))
	}
	for file, want := range golden {
		t.Run(file, func(t *testing.T) {
			b, err := os.ReadFile("testdata/" + file)
			if err != nil {
				t.Fatal(err)
			}
			got, err := Parse(b)
			if err != nil {
				t.Fatal(err)
			}
			if got.InfoHash != want.InfoHash || got.Name != want.Name {
				t.Errorf("got hash=%q name=%q, want hash=%q name=%q", got.InfoHash, got.Name, want.InfoHash, want.Name)
			}
			files := make([]goldenFile, len(got.Files))
			for i, f := range got.Files {
				files[i] = goldenFile{f.Name, f.Path, f.Length, f.Offset}
			}
			if !reflect.DeepEqual(files, want.Files) {
				t.Errorf("files differ: got %d files, want %d", len(files), len(want.Files))
			}
		})
	}
}

func TestParseSingleFile(t *testing.T) {
	b, err := os.ReadFile("testdata/single-file.torrent")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Files) != 1 || got.Files[0].Path != got.Name || got.Files[0].Offset != 0 {
		t.Fatalf("files = %+v, name %q", got.Files, got.Name)
	}
}

func TestParseInvalid(t *testing.T) {
	if _, err := Parse([]byte("not a torrent")); err == nil {
		t.Fatal("expected error")
	}
}
