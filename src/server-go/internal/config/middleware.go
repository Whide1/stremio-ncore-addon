package config

import (
	"context"
	"net/http"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
)

type ctxKey struct{}

// RequireConfigured loads the configuration into the request context, or
// answers status with "Addon configuration is missing." when there is none.
func (s *Store) RequireConfigured(status int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := s.Get(r.Context())
			if err == nil && c == nil {
				err = httpx.Errorf(status, "Addon configuration is missing.")
			}
			if err != nil {
				httpx.Handle(func(http.ResponseWriter, *http.Request) error { return err })(w, r)
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, c)))
		})
	}
}

// From returns the configuration RequireConfigured stored, or nil.
func From(ctx context.Context) *Config {
	c, _ := ctx.Value(ctxKey{}).(*Config)
	return c
}
