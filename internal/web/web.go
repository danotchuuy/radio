// Package web is the small HTTP toolkit every domain package shares: the
// request identity, role guards and JSON helpers. It has no database access.
// The accounts package provides the middleware that fills in the Identity.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// Identity describes the signed-in caller. The zero value is an anonymous visitor.
type Identity struct {
	UserID       uuid.UUID
	Email        string
	IsAdmin      bool
	ArtistID     uuid.UUID // uuid.Nil unless the user has an artist profile
	MemberActive bool      // membership is active, or past_due inside the grace period
	SessionID    uuid.UUID
	// ConfirmedAt is when this session last passed a fresh email-link
	// confirmation; zero if never. See RequireFresh.
	ConfirmedAt time.Time
}

// FreshWindow is how long a confirmation unlocks destructive actions.
// cmd/radio sets it from config at start-up.
var FreshWindow = 10 * time.Minute

func (i Identity) Fresh() bool {
	return !i.ConfirmedAt.IsZero() && time.Since(i.ConfirmedAt) < FreshWindow
}

func (i Identity) SignedIn() bool { return i.UserID != uuid.Nil }
func (i Identity) IsArtist() bool { return i.ArtistID != uuid.Nil }

type ctxKey struct{}

func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

func IdentityFrom(ctx context.Context) Identity {
	id, _ := ctx.Value(ctxKey{}).(Identity)
	return id
}

// Error is the JSON error body: {"error":{"code":"...","message":"..."}}.
type Error struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

func Err(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

var (
	ErrUnauthenticated = Err(http.StatusUnauthorized, "unauthenticated", "Sign in to continue.")
	ErrForbidden       = Err(http.StatusForbidden, "forbidden", "You do not have access to this.")
	ErrNotFound        = Err(http.StatusNotFound, "not_found", "Not found.")
	ErrConfirmation    = Err(http.StatusForbidden, "confirmation_required", "Confirm this action through the link we email you.")
	ErrMembership      = Err(http.StatusPaymentRequired, "membership_required", "An active membership is required.")
)

func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

// WriteError writes err as JSON. Errors that are not *Error become a 500 with
// a generic message; log the original before calling this.
func WriteError(w http.ResponseWriter, err error) {
	var e *Error
	if !errors.As(err, &e) {
		e = Err(http.StatusInternalServerError, "internal", "Something went wrong.")
	}
	WriteJSON(w, e.Status, map[string]any{"error": e})
}

// DecodeJSON reads a JSON body of at most 1 MiB, rejecting unknown fields.
func DecodeJSON(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return Err(http.StatusBadRequest, "bad_request", "The request body is not valid.")
	}
	return nil
}

// HandlerFunc lets handlers return an error instead of writing it.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error

func (f HandlerFunc) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := f(w, r); err != nil {
		WriteError(w, err)
	}
}

func guard(ok func(Identity) error, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := ok(IdentityFrom(r.Context())); err != nil {
			WriteError(w, err)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func RequireUser(h http.Handler) http.Handler {
	return guard(func(i Identity) error {
		if !i.SignedIn() {
			return ErrUnauthenticated
		}
		return nil
	}, h)
}

func RequireArtist(h http.Handler) http.Handler {
	return guard(func(i Identity) error {
		switch {
		case !i.SignedIn():
			return ErrUnauthenticated
		case !i.IsArtist():
			return ErrForbidden
		}
		return nil
	}, h)
}

func RequireAdmin(h http.Handler) http.Handler {
	return guard(func(i Identity) error {
		switch {
		case !i.SignedIn():
			return ErrUnauthenticated
		case !i.IsAdmin:
			return ErrForbidden
		}
		return nil
	}, h)
}

func RequireMember(h http.Handler) http.Handler {
	return guard(func(i Identity) error {
		switch {
		case !i.SignedIn():
			return ErrUnauthenticated
		case !i.MemberActive:
			return ErrMembership
		}
		return nil
	}, h)
}

// RequireFresh guards destructive actions (deleting a release, changing the
// account email, deleting the account): the caller must have confirmed
// through a fresh emailed link within FreshWindow. The front end reacts to
// the confirmation_required error by calling POST /api/auth/confirm/start.
func RequireFresh(h http.Handler) http.Handler {
	return guard(func(i Identity) error {
		switch {
		case !i.SignedIn():
			return ErrUnauthenticated
		case !i.Fresh():
			return ErrConfirmation
		}
		return nil
	}, h)
}
