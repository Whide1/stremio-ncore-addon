package user_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/db/dbtest"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
)

func TestFixtureUsersDecode(t *testing.T) {
	s := user.Store{DB: dbtest.Fixture(t)}
	u, err := s.ByUsername(context.Background(), "admin")
	if err != nil || u == nil {
		t.Fatalf("ByUsername: %v %v", u, err)
	}
	if u.Role != user.RoleAdmin || u.PreferredLanguage != user.LanguageHU ||
		!reflect.DeepEqual(u.PreferredResolutions, []user.Resolution{user.R720P, user.R1080P}) ||
		u.Token != "adminapitoken0000000000000000000" {
		t.Fatalf("unexpected user %+v", u)
	}
}

func TestAuthenticateBcryptjsHash(t *testing.T) {
	s := user.Store{DB: dbtest.Fixture(t)}
	ctx := context.Background()
	u, err := s.Authenticate(ctx, "alice", "alice-pass")
	if err != nil || u == nil || u.Username != "alice" {
		t.Fatalf("alice: %v %v", u, err)
	}
	if u, err := s.Authenticate(ctx, "alice", "wrong"); u != nil || err != nil {
		t.Fatalf("wrong password: %v %v", u, err)
	}
	if u, err := s.Authenticate(ctx, "nobody", "x"); u != nil || err != nil {
		t.Fatalf("unknown user: %v %v", u, err)
	}
}

func TestByToken(t *testing.T) {
	s := user.Store{DB: dbtest.Fixture(t)}
	ctx := context.Background()
	u, err := s.ByToken(ctx, "aliceapitoken0000000000000000000")
	if err != nil || u == nil || u.Username != "alice" {
		t.Fatalf("alice: %v %v", u, err)
	}
	if u, err := s.ByToken(ctx, "nope"); u != nil || err != nil {
		t.Fatalf("nope: %v %v", u, err)
	}
}

func TestCreateRoundTrip(t *testing.T) {
	d := dbtest.Memory(t)
	s := user.Store{DB: d}
	ctx := context.Background()
	in := user.NewUser{
		Profile: user.Profile{
			Username:             "bob",
			PreferredLanguage:    user.LanguageEN,
			PreferredResolutions: []user.Resolution{user.R480P, user.R720P},
		},
		Password: "pw",
	}
	created, err := s.Create(ctx, d, in, user.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.ByID(ctx, created.ID)
	if err != nil || got == nil {
		t.Fatalf("ByID: %v %v", got, err)
	}
	if !reflect.DeepEqual(created, got) || got.Role != user.RoleUser || got.Username != "bob" {
		t.Fatalf("mismatch %+v vs %+v", created, got)
	}
	var raw string
	var rotated int64
	if err := d.QueryRow(`SELECT preferred_resolutions, token_rotated_at FROM users WHERE id = ?`, got.ID).Scan(&raw, &rotated); err != nil {
		t.Fatal(err)
	}
	if raw != `["480P","720P"]` {
		t.Fatalf("raw resolutions %q", raw)
	}
	if diff := time.Now().Unix() - rotated; diff < -5 || diff > 5 {
		t.Fatalf("token_rotated_at off by %d", diff)
	}
	if u, _ := s.Authenticate(ctx, "bob", "pw"); u == nil {
		t.Fatal("cannot authenticate created user")
	}
}

func TestStoreMutations(t *testing.T) {
	s := user.Store{DB: dbtest.Fixture(t)}
	ctx := context.Background()
	list, err := s.List(ctx)
	if err != nil || len(list) == 0 {
		t.Fatalf("list: %v %v", list, err)
	}
	if !sort.SliceIsSorted(list, func(i, j int) bool { return list[i].ID < list[j].ID }) {
		t.Fatal("list not ordered by id")
	}
	alice, _ := s.ByUsername(ctx, "alice")
	u, err := s.UpdateProfile(ctx, alice.ID, user.Profile{Username: "alice2", PreferredLanguage: user.LanguageHU, PreferredResolutions: []user.Resolution{user.R2160P}})
	if err != nil || u == nil || u.Username != "alice2" || u.PreferredLanguage != user.LanguageHU {
		t.Fatalf("update: %+v %v", u, err)
	}
	if err := s.UpdatePassword(ctx, alice.ID, "new"); err != nil {
		t.Fatal(err)
	}
	if u, _ := s.Authenticate(ctx, "alice2", "new"); u == nil {
		t.Fatal("new password rejected")
	}
	tok, err := s.RotateToken(ctx, alice.ID)
	if err != nil || tok == alice.Token || len(tok) != 32 {
		t.Fatalf("rotate: %q %v", tok, err)
	}
	if u, _ := s.ByToken(ctx, tok); u == nil {
		t.Fatal("rotated token not found")
	}
	if err := s.Delete(ctx, alice.ID); err != nil {
		t.Fatal(err)
	}
	if u, err := s.ByID(ctx, alice.ID); u != nil || err != nil {
		t.Fatalf("after delete: %v %v", u, err)
	}
}

func TestNewTokenFormat(t *testing.T) {
	a, b := user.NewToken(), user.NewToken()
	if !regexp.MustCompile(`^[a-z2-7]{32}$`).MatchString(a) || a == b {
		t.Fatalf("bad tokens %q %q", a, b)
	}
}

func TestUserJSON(t *testing.T) {
	b, err := json.Marshal(user.User{})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := []string{"id", "preferredLanguage", "preferredResolutions", "role", "token", "username"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("keys %v", keys)
	}
}

func TestProfileValidate(t *testing.T) {
	ok := user.Profile{Username: "a", PreferredLanguage: user.LanguageEN, PreferredResolutions: []user.Resolution{user.R720P}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		mod  func(p *user.Profile)
		msg  string
	}{
		{"username", func(p *user.Profile) { p.Username = "" }, "Username is required"},
		{"language", func(p *user.Profile) { p.PreferredLanguage = "de" }, "Preferred language is required"},
		{"empty res", func(p *user.Profile) { p.PreferredResolutions = nil }, "At least one resolution is required"},
		{"bad res", func(p *user.Profile) { p.PreferredResolutions = []user.Resolution{"999P"} }, `Invalid resolution "999P"`},
	}
	for _, c := range cases {
		p := ok
		c.mod(&p)
		var he *httpx.Error
		if err := p.Validate(); !errors.As(err, &he) || he.Status != 400 || he.Message != c.msg {
			t.Errorf("%s: got %v", c.name, err)
		}
	}
	nu := user.NewUser{Profile: ok}
	var he *httpx.Error
	if err := nu.Validate(); !errors.As(err, &he) || he.Status != 400 || he.Message != "Password is required" {
		t.Errorf("password: %v", err)
	}
}

func TestLongPasswordTruncated(t *testing.T) {
	pw := strings.Repeat("a", 100)
	h, err := user.HashPassword(pw)
	if err != nil {
		t.Fatal(err)
	}
	if !user.CheckPassword(h, pw) {
		t.Fatal("long password does not verify")
	}
}
