package config

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
)

func requireConfigured(t *testing.T, s *Store, status int) (*httptest.ResponseRecorder, *Config) {
	t.Helper()
	var got *Config
	h := s.RequireConfigured(status)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = From(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	return w, got
}

func TestRequireConfiguredMissing(t *testing.T) {
	d := dbtest.Memory(t)
	s := &Store{DB: d, Users: &user.Store{DB: d}}
	for _, status := range []int{500, 404} {
		w, got := requireConfigured(t, s, status)
		expect(t, w, status, "Addon configuration is missing.")
		if got != nil {
			t.Fatal("next handler ran")
		}
	}
}

func TestRequireConfiguredSetsConfig(t *testing.T) {
	d := dbtest.Fixture(t)
	s := &Store{DB: d, Users: &user.Store{DB: d}, HTTPSPort: 3443, LocalIPHostname: "local-ip.medicmobile.org"}
	w, got := requireConfigured(t, s, 500)
	expect(t, w, http.StatusNoContent, "")
	if got == nil || got.LocalURL != "https://192-168-1-10.local-ip.medicmobile.org:3443" || got.DownloadTarget != TargetLocal {
		t.Fatalf("config %+v", got)
	}
}

func TestFromWithoutMiddleware(t *testing.T) {
	if From(httptest.NewRequest("GET", "/", nil).Context()) != nil {
		t.Fatal("want nil")
	}
}
