// Package userapi serves the /api/users routes.
package userapi

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/httpx"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
)

type message struct {
	Message string `json:"message"`
}

// failure is the duplicate-username body. A struct, not a map, so the fields
// keep the TS server's order: the UI shows the body text verbatim.
type failure struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

type handlers struct {
	users *user.Store
}

// Routes returns the router setup for /api/users.
func Routes(a *auth.Auth, users *user.Store) func(chi.Router) {
	h := &handlers{users: users}
	return func(r chi.Router) {
		admin := a.RequireSession(auth.AdminOnly)
		self := a.RequireSession(auth.AdminOrSelf)
		r.With(admin).Get("/", httpx.Handle(h.list))
		r.With(a.RequireSession(auth.AnyUser)).Get("/me", httpx.Handle(h.me))
		r.With(admin).Post("/", httpx.Handle(h.create))
		r.With(self).Put("/{userId}", httpx.Handle(h.update))
		r.With(self).Put("/{userId}/password", httpx.Handle(h.password))
		r.With(self).Put("/{userId}/token", httpx.Handle(h.token))
		r.With(admin).Delete("/{userId}", httpx.Handle(h.delete))
	}
}

func (h *handlers) list(w http.ResponseWriter, r *http.Request) error {
	us, err := h.users.List(r.Context())
	if err != nil {
		return err
	}
	if us == nil {
		us = []user.User{}
	}
	httpx.WriteJSON(w, http.StatusOK, us)
	return nil
}

func (h *handlers) me(w http.ResponseWriter, r *http.Request) error {
	httpx.WriteJSON(w, http.StatusOK, auth.UserFrom(r.Context()))
	return nil
}

func (h *handlers) create(w http.ResponseWriter, r *http.Request) error {
	var nu user.NewUser
	if err := httpx.DecodeJSON(r, &nu); err != nil {
		return err
	}
	if err := nu.Validate(); err != nil {
		return err
	}
	existing, err := h.users.ByUsername(r.Context(), nu.Username)
	if err != nil {
		return err
	}
	if existing != nil {
		httpx.WriteJSON(w, http.StatusBadRequest, failure{Message: "Username is already taken."})
		return nil
	}
	u, err := h.users.Create(r.Context(), h.users.DB, nu, user.RoleUser)
	if err != nil {
		return httpx.Internal("Failed to create user", err)
	}
	httpx.WriteJSON(w, http.StatusCreated, u)
	return nil
}

// target loads the user named by {userId}. A missing or non-numeric id writes
// the 404 JSON body and returns nil.
func (h *handlers) target(w http.ResponseWriter, r *http.Request) (*user.User, error) {
	id, err := strconv.ParseInt(chi.URLParam(r, "userId"), 10, 64)
	if err == nil {
		var u *user.User
		if u, err = h.users.ByID(r.Context(), id); err != nil {
			return nil, err
		}
		if u != nil {
			return u, nil
		}
	}
	httpx.WriteJSON(w, http.StatusNotFound, message{"User not found"})
	return nil, nil
}

func (h *handlers) update(w http.ResponseWriter, r *http.Request) error {
	var p user.Profile
	if err := httpx.DecodeJSON(r, &p); err != nil {
		return err
	}
	if err := p.Validate(); err != nil {
		return err
	}
	t, err := h.target(w, r)
	if t == nil {
		return err
	}
	u, err := h.users.UpdateProfile(r.Context(), t.ID, p)
	if err != nil {
		return httpx.Internal("Failed to update user", err)
	}
	if u == nil {
		httpx.WriteJSON(w, http.StatusNotFound, message{"User not found"})
		return nil
	}
	httpx.WriteJSON(w, http.StatusOK, u)
	return nil
}

func (h *handlers) password(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Password string `json:"password"`
	}
	if err := httpx.DecodeJSON(r, &body); err != nil {
		return err
	}
	if body.Password == "" {
		return httpx.Errorf(http.StatusBadRequest, "Password is required")
	}
	t, err := h.target(w, r)
	if t == nil {
		return err
	}
	if err := h.users.UpdatePassword(r.Context(), t.ID, body.Password); err != nil {
		return httpx.Internal("Failed to update password", err)
	}
	httpx.WriteJSON(w, http.StatusOK, message{"Password updated successfully"})
	return nil
}

func (h *handlers) token(w http.ResponseWriter, r *http.Request) error {
	t, err := h.target(w, r)
	if t == nil {
		return err
	}
	tok, err := h.users.RotateToken(r.Context(), t.ID)
	if err != nil {
		return httpx.Internal("Failed to rotate user token", err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"apiToken": tok})
	return nil
}

func (h *handlers) delete(w http.ResponseWriter, r *http.Request) error {
	t, err := h.target(w, r)
	if t == nil {
		return err
	}
	if t.Role == user.RoleAdmin {
		httpx.WriteJSON(w, http.StatusBadRequest, message{"Cannot delete an admin user."})
		return nil
	}
	if err := h.users.Delete(r.Context(), t.ID); err != nil {
		return httpx.Internal("Failed to delete user", err)
	}
	httpx.WriteJSON(w, http.StatusOK, message{"User deleted successfully"})
	return nil
}
