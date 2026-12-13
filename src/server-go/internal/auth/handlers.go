package auth

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
)

// Routes registers POST /login and POST /logout on r.
func (a *Auth) Routes(r chi.Router) {
	r.Post("/login", httpx.Handle(a.login))
	r.With(a.RequireSession(AnyUser)).Post("/logout", httpx.Handle(a.logout))
}

type loginRequest struct {
	Username *string `json:"username"`
	Password *string `json:"password"`
}

func (a *Auth) login(w http.ResponseWriter, r *http.Request) error {
	var body loginRequest
	if err := httpx.DecodeJSON(r, &body); err != nil {
		return err
	}
	if body.Username == nil || body.Password == nil {
		return httpx.Errorf(http.StatusBadRequest, "Username and password are required")
	}
	u, err := a.Users.Authenticate(r.Context(), *body.Username, *body.Password)
	if err != nil {
		return err
	}
	if u == nil {
		return httpx.Errorf(http.StatusUnauthorized, "Incorrect credentials")
	}
	token := user.NewToken()
	sess, err := a.Sessions.Create(r.Context(), token, u.ID)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		Expires:  sess.ExpiresAt,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	w.WriteHeader(http.StatusOK)
	return nil
}

func (a *Auth) logout(w http.ResponseWriter, r *http.Request) error {
	if err := a.Sessions.Invalidate(r.Context(), SessionFrom(r.Context()).ID); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", MaxAge: -1})
	w.WriteHeader(http.StatusNoContent)
	return nil
}
