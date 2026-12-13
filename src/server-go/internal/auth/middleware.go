package auth

import (
	"context"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
)

// Allow says which users a session-protected route admits.
type Allow int

const (
	AnyUser Allow = iota
	AdminOnly
	AdminOrSelf
)

// Auth bundles the stores the middleware and handlers need.
type Auth struct {
	Users    *user.Store
	Sessions *Sessions
}

type ctxKey int

const (
	userKey ctxKey = iota
	sessionKey
)

// UserFrom returns the authenticated user, or nil.
func UserFrom(ctx context.Context) *user.User {
	u, _ := ctx.Value(userKey).(*user.User)
	return u
}

// SessionFrom returns the current session, or nil.
func SessionFrom(ctx context.Context) *Session {
	s, _ := ctx.Value(sessionKey).(*Session)
	return s
}

// fail writes an empty-body response with the status, like a status-only HTTPException.
func fail(w http.ResponseWriter, r *http.Request, err error) {
	httpx.Handle(func(http.ResponseWriter, *http.Request) error { return err })(w, r)
}

func status(code int) error { return &httpx.Error{Status: code} }

// RequireSession authenticates by the session cookie. Missing or invalid
// sessions get 401, disallowed users 403, both with empty bodies.
func (a *Auth) RequireSession(allow Allow) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := r.Cookie(CookieName)
			if err != nil || c.Value == "" {
				fail(w, r, status(http.StatusUnauthorized))
				return
			}
			sess, u, err := a.Sessions.Validate(r.Context(), c.Value)
			if err != nil {
				fail(w, r, err)
				return
			}
			if sess == nil || u == nil {
				fail(w, r, status(http.StatusUnauthorized))
				return
			}
			allowed := allow == AnyUser ||
				(allow == AdminOnly && u.Role == user.RoleAdmin) ||
				(allow == AdminOrSelf && (u.Role == user.RoleAdmin || isSelf(r, u)))
			if !allowed {
				fail(w, r, status(http.StatusForbidden))
				return
			}
			ctx := context.WithValue(r.Context(), userKey, u)
			ctx = context.WithValue(ctx, sessionKey, sess)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func isSelf(r *http.Request, u *user.User) bool {
	id, err := strconv.ParseInt(chi.URLParam(r, "userId"), 10, 64)
	return err == nil && id == u.ID
}

// RequireURLToken authenticates by the user API token in the {token} URL param.
func (a *Auth) RequireURLToken(adminOnly bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u, err := a.Users.ByToken(r.Context(), httpx.PathParam(r, "token"))
			if err != nil {
				fail(w, r, err)
				return
			}
			if u == nil {
				fail(w, r, status(http.StatusUnauthorized))
				return
			}
			if adminOnly && u.Role != user.RoleAdmin {
				fail(w, r, status(http.StatusForbidden))
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey, u)))
		})
	}
}
