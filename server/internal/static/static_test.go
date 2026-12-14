package static

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestStaticFilesMatchClient(t *testing.T) {
	for _, name := range []string{PlaceholderFile, LogoFile} {
		want, err := os.ReadFile(filepath.Join("..", "..", "..", "src", "client", "public", name))
		if err != nil {
			t.Fatal(err)
		}
		got, err := files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: embedded copy differs from src/client/public", name)
		}
	}
}

func serve(method, path string, hdr map[string]string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	Routes()(r)
	req := httptest.NewRequest(method, path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestRoutes(t *testing.T) {
	for _, tc := range []struct{ name, typ string }{
		{PlaceholderFile, "video/mp4"},
		{LogoFile, "image/png"},
	} {
		want, _ := files.ReadFile(tc.name)
		w := serve("GET", "/"+tc.name, nil)
		if w.Code != 200 || w.Header().Get("Content-Type") != tc.typ || !bytes.Equal(w.Body.Bytes(), want) {
			t.Errorf("%s: got %d %q, %d bytes", tc.name, w.Code, w.Header().Get("Content-Type"), w.Body.Len())
		}
	}

	want, _ := files.ReadFile(PlaceholderFile)
	w := serve("GET", "/"+PlaceholderFile, map[string]string{"Range": "bytes=10-19"})
	if w.Code != 206 || w.Header().Get("Content-Range") != "bytes 10-19/"+strconv.Itoa(len(want)) ||
		w.Header().Get("Content-Type") != "video/mp4" || !bytes.Equal(w.Body.Bytes(), want[10:20]) {
		t.Fatalf("range: got %d %v %d bytes", w.Code, w.Header(), w.Body.Len())
	}

	if w := serve("GET", "/other.png", nil); w.Code != 404 {
		t.Fatalf("unknown file: got %d", w.Code)
	}
}
