// Package httpx holds the HTTP helpers shared by the handler packages: an
// error type that maps to a status code and plain-text body, a handler adapter
// that renders those errors, and JSON read and write helpers.
package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
)

// maxBodyBytes caps the size of a JSON request body read by DecodeJSON.
const maxBodyBytes = 1 << 20

// Error is an error that carries the HTTP status and the message to send back.
// An empty Message sends an empty body.
type Error struct {
	Status  int
	Message string
	Cause   error
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return http.StatusText(e.Status)
}

func (e *Error) Unwrap() error { return e.Cause }

// Errorf returns an *Error with the given status and a formatted message.
func Errorf(status int, format string, args ...any) *Error {
	return &Error{Status: status, Message: fmt.Sprintf(format, args...)}
}

// Internal returns a 500 *Error that sends message and keeps cause for logs.
func Internal(message string, cause error) *Error {
	return &Error{Status: http.StatusInternalServerError, Message: message, Cause: cause}
}

// HandlerFunc is a handler that reports failure by returning an error.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error

// Handle adapts a HandlerFunc to an http.HandlerFunc. An *Error (possibly
// wrapped) is sent with its status and message as text. Any other error is
// logged and sent as a 500 with its message as text.
func Handle(h HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := h(w, r)
		if err == nil {
			return
		}
		var he *Error
		if errors.As(err, &he) {
			if he.Status >= 500 {
				var cause error = he
				if he.Cause != nil {
					cause = he.Cause
				}
				slog.Error(he.Message, "error", cause)
			}
			writeText(w, he.Status, he.Message)
			return
		}
		slog.Error(err.Error(), "error", err)
		writeText(w, http.StatusInternalServerError, err.Error())
	}
}

func writeText(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(msg))
}

// WriteJSON writes v as a JSON response with the given status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// DecodeJSON decodes the request body into dst. A body that is malformed,
// has the wrong types, or is too large returns a *Error with status 400.
func DecodeJSON(r *http.Request, dst any) error {
	body := http.MaxBytesReader(nil, r.Body, maxBodyBytes)
	if err := json.NewDecoder(body).Decode(dst); err != nil {
		return &Error{
			Status:  http.StatusBadRequest,
			Message: "Invalid request body: " + err.Error(),
			Cause:   err,
		}
	}
	return nil
}

// BareCause returns the error under a *url.Error, so the message carries no
// URL (it can hold a key or passkey). For a redirect with an unparsable
// Location, the cause quotes that header, which can echo the query too, so it
// becomes a fixed text.
func BareCause(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	if strings.HasPrefix(ue.Err.Error(), "failed to parse Location header") {
		return errors.New("redirect with an invalid Location header")
	}
	return ue.Err
}
