package manifest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/server/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
)

const (
	aliceAPIToken = "aliceapitoken0000000000000000000"
	fixtureLocal  = "https://192-168-1-10.local-ip.medicmobile.org:3443"
)

func rig(t *testing.T, configured bool) http.Handler {
	t.Helper()
	d := dbtest.Fixture(t)
	if !configured {
		if _, err := d.Exec(`DELETE FROM configuration`); err != nil {
			t.Fatal(err)
		}
	}
	users := &user.Store{DB: d}
	a := &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: d, Now: time.Now}}
	store := &config.Store{DB: d, Users: users, HTTPSPort: 3443, LocalIPHostname: "local-ip.medicmobile.org"}
	r := chi.NewRouter()
	Routes(a, store)(r)
	return r
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w
}

func TestGenericManifestWithoutConfig(t *testing.T) {
	w := get(rig(t, false), "/manifest.json")
	if w.Code != 500 || strings.TrimSpace(w.Body.String()) != "Server configuration missing" {
		t.Fatalf("got %d %q", w.Code, w.Body)
	}
}

func TestGenericManifest(t *testing.T) {
	w := get(rig(t, true), "/manifest.json")
	want := `{"id":"detarkende/stremio-ncore-addon","behaviorHints":{"adult":false,"configurable":true,"configurationRequired":true},` +
		`"baseUrl":"` + fixtureLocal + `","version":"` + Version + `","name":"nCore",` +
		`"description":"Provides streams from a personal nCore account.","catalogs":[],"resources":["stream"],` +
		`"types":["movie","series"],"idPrefixes":["tt"],"logo":"` + fixtureLocal + `/stremio-ncore-addon-logo-rounded.png"}`
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("got %d %s\nwant %s", w.Code, w.Body, want)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content-type %q", ct)
	}
}

func TestAuthenticatedManifest(t *testing.T) {
	w := get(rig(t, true), "/api/auth/"+aliceAPIToken+"/manifest.json")
	want := `{"id":"detarkende/stremio-ncore-addon","behaviorHints":{"adult":false,"configurable":false,"configurationRequired":false},` +
		`"baseUrl":"` + fixtureLocal + `","version":"` + Version + `","name":"nCore",` +
		`"description":"Provides streams from a personal nCore account.\nLogged in as alice.","catalogs":[],"resources":["stream"],` +
		`"types":["movie","series"],"idPrefixes":["tt"],"logo":"` + fixtureLocal + `/stremio-ncore-addon-logo-rounded.png"}`
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("got %d %s\nwant %s", w.Code, w.Body, want)
	}
}

// Version must follow the release version in client/package.json. Go does not
// track that file for test caching: use -count=1 after changing only the file.
func TestVersionMatchesClientPackage(t *testing.T) {
	b, err := os.ReadFile("../../../client/package.json")
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &pkg); err != nil {
		t.Fatal(err)
	}
	if Version != pkg.Version {
		t.Fatalf("Version = %q, client/package.json version = %q: bump both together", Version, pkg.Version)
	}
}

func TestAuthenticatedManifestErrors(t *testing.T) {
	if w := get(rig(t, true), "/api/auth/nope/manifest.json"); w.Code != 401 {
		t.Fatalf("bad token: %d", w.Code)
	}
	w := get(rig(t, false), "/api/auth/"+aliceAPIToken+"/manifest.json")
	if w.Code != 500 || strings.TrimSpace(w.Body.String()) != "Addon configuration is missing." {
		t.Fatalf("no config: %d %q", w.Code, w.Body)
	}
}
