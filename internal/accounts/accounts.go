// Package accounts owns users, passwordless sign-in (emailed links, Google,
// Discord), sessions, the identity middleware, the artist profile, the site
// settings endpoint and the audit log listing.
package accounts

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/accounts/store"
	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/mail"
	"github.com/danotchuuy/radio/internal/web"
)

// PriceLookup returns the membership price. ok is false when it is unknown.
type PriceLookup func(ctx context.Context) (cents int64, currency string, ok bool)

// DeletionHook runs before an account is deleted (for example to cancel the
// member's subscription). A non-nil error aborts the deletion.
type DeletionHook func(ctx context.Context, userID uuid.UUID) error

const (
	sessionCookie = "radio_session"
	csrfHeader    = "X-Requested-With"
	csrfValue     = "radio"

	// MinimumAge is the age the terms require, reported by GET /api/site.
	MinimumAge = 13
)

// linkLimits bound how many emailed links may be created inside window. They
// are counted in the sign_in_links table, so they hold across both sites and
// across restarts.
type linkLimits struct {
	perAddress int64
	perIP      int64
	window     time.Duration
}

type Module struct {
	d     *app.Deps
	q     *store.Queries
	log   *slog.Logger
	icons iconCache // generated app icons

	sender       mail.Sender
	priceLookup  PriceLookup
	deletionHook DeletionHook
	clientIP     func(*http.Request) string

	limits     linkLimits
	touchEvery time.Duration // how often a session in use has its expiry pushed out
	now        func() time.Time

	httpClient *http.Client // talks to the sign-in providers
	google     providerEndpoints
	discord    providerEndpoints
	twitch     providerEndpoints
	patreon    providerEndpoints
	apple      providerEndpoints
	appleKeys  *appleKeySet
	stateKey   []byte // signs the short-lived OAuth state cookie
	tokenKey   []byte // seals stored Twitch tokens

	// skipConfirmation: a development instance (DEV_MODE) treats every
	// session as freshly confirmed and applies email changes at once.
	skipConfirmation bool
}

var _ app.Module = (*Module)(nil)

// New builds the module. Call SetSender before serving: without it no
// sign-in link can be emailed.
func New(d *app.Deps) *Module {
	log := d.Log
	if log == nil {
		log = slog.Default()
	}
	return &Module{
		d:          d,
		q:          store.New(d.Pool),
		log:        log,
		sender:     noSender{},
		clientIP:   remoteIP,
		limits:     linkLimits{perAddress: 5, perIP: 30, window: time.Hour},
		touchEvery: 5 * time.Minute,
		now:        time.Now,
		httpClient: &http.Client{Timeout: 10 * time.Second},
		google:     googleEndpoints,
		discord:    discordEndpoints,
		twitch:     twitchEndpoints,
		patreon:    patreonEndpoints,
		apple:      appleEndpoints,
		appleKeys:  &appleKeySet{},
		stateKey:   deriveStateKey(d),
		tokenKey:   deriveTokenKey(d),

		skipConfirmation: d.Cfg.DevMode,
	}
}

type noSender struct{}

func (noSender) Send(context.Context, mail.Message) error {
	return errors.New("accounts: no mail sender set (call SetSender)")
}

// deriveStateKey makes the OAuth state cookie key from the deployment's
// existing secrets, so both sites accept each other's cookie. With no secret
// configured the key is random and lasts for this process only.
func deriveStateKey(d *app.Deps) []byte {
	if d.Cfg.TokenSigningKey == "" && d.Cfg.IPHashSalt == "" {
		k := make([]byte, 32)
		if _, err := rand.Read(k); err != nil {
			panic(err)
		}
		return k
	}
	sum := sha256.Sum256([]byte("radio oauth state cookie v1\x00" + d.Cfg.TokenSigningKey + "\x00" + d.Cfg.IPHashSalt))
	return sum[:]
}

// SetSender supplies the mail sender (mail.Module.Sender()). Call before
// serving requests.
func (m *Module) SetSender(s mail.Sender) {
	if s != nil {
		m.sender = s
	}
}

// SetPriceLookup supplies the membership price shown by GET /api/site.
// Call before serving requests.
func (m *Module) SetPriceLookup(f PriceLookup) { m.priceLookup = f }

// SetDeletionHook supplies a function called before an account is deleted.
// Call before serving requests.
func (m *Module) SetDeletionHook(f DeletionHook) { m.deletionHook = f }

// SetClientIP overrides how the caller's address is found (the default is the
// connection's remote address). Set it when the server runs behind a proxy
// whose forwarding header can be trusted. Call before serving requests.
func (m *Module) SetClientIP(f func(*http.Request) string) {
	if f != nil {
		m.clientIP = f
	}
}

func (m *Module) Routes(mux *http.ServeMux) {
	mux.Handle("GET /api/site", m.h(m.getSite))
	mux.Handle("GET /manifest.webmanifest", m.h(m.getManifest))
	mux.Handle("GET /app-icon-192.png", m.h(m.getAppIcon(192, "icon-192.png")))
	mux.Handle("GET /app-icon-512.png", m.h(m.getAppIcon(512, "icon-512.png")))
	mux.Handle("GET /apple-touch-icon.png", m.h(m.getAppIcon(180, "apple-touch-icon.png")))
	mux.Handle("GET /api/site/brand/{file}", m.h(m.getBrandFile))

	mux.Handle("POST /api/auth/email/start", m.h(m.emailStart))
	mux.Handle("POST /api/auth/email/finish", m.h(m.emailFinish))
	mux.HandleFunc("GET /api/auth/oauth/{provider}/start", m.oauthStart)
	mux.HandleFunc("GET /api/auth/oauth/{provider}/callback", m.oauthCallback)
	mux.HandleFunc("POST /api/auth/oauth/{provider}/callback", m.oauthCallback) // Apple's form_post only
	mux.Handle("GET /api/auth/signup", m.h(m.getSignup))
	mux.Handle("POST /api/auth/signup", m.h(m.finishSignup))
	mux.Handle("POST /api/auth/signup/code", m.h(m.finishSignupCode))
	mux.Handle("POST /api/auth/app/exchange", m.h(m.appExchange))
	mux.Handle("POST /api/auth/apple/native", m.h(m.appleNative))
	mux.Handle("POST /api/auth/logout", web.RequireUser(m.h(m.logout)))
	mux.Handle("POST /api/auth/confirm/start", web.RequireUser(m.h(m.confirmStart)))

	mux.Handle("GET /api/me", m.h(m.getMe))
	mux.Handle("PATCH /api/me", web.RequireUser(m.h(m.patchMe)))
	mux.Handle("DELETE /api/me", web.RequireFresh(m.h(m.deleteMe)))
	mux.Handle("POST /api/me/email", web.RequireFresh(m.h(m.changeEmail)))
	mux.Handle("GET /api/me/identities", web.RequireUser(m.h(m.listIdentities)))
	mux.Handle("DELETE /api/me/identities/{provider}", web.RequireUser(m.h(m.deleteIdentity)))
	mux.Handle("GET /api/me/sessions", web.RequireUser(m.h(m.listSessions)))
	mux.Handle("GET /api/artist/twitch/channel", web.RequireArtist(m.h(m.getTwitchChannel)))
	mux.Handle("GET /api/me/twitch/subscriptions", web.RequireUser(m.h(m.getTwitchSubscriptions)))
	mux.Handle("GET /api/me/patreon/memberships", web.RequireUser(m.h(m.getPatreonMemberships)))
	mux.Handle("POST /api/me/patreon/memberships/refresh", web.RequireUser(m.h(m.refreshPatreonMemberships)))
	mux.Handle("GET /api/artist/patreon/tiers", web.RequireArtist(m.h(m.getPatreonTiers)))
	mux.Handle("POST /api/me/twitch/subscriptions/refresh", web.RequireUser(m.h(m.refreshTwitchSubscriptions)))
	mux.Handle("DELETE /api/me/sessions/{id}", web.RequireUser(m.h(m.deleteSession)))

	mux.Handle("POST /api/artist", web.RequireUser(m.h(m.createArtist)))
	mux.Handle("GET /api/artist", web.RequireArtist(m.h(m.getArtist)))
	mux.Handle("PATCH /api/artist", web.RequireArtist(m.h(m.patchArtist)))

	mux.Handle("GET /api/admin/audit", web.RequireAdmin(m.h(m.listAudit)))
}

func (m *Module) Workers(w *river.Workers) {
	river.AddWorker(w, &cleanupWorker{m: m})
	river.AddWorker(w, &twitchCheckWorker{m: m})
	river.AddWorker(w, &patreonCheckWorker{m: m})
	river.AddWorker(w, &appleRevokeWorker{m: m})
}

func (m *Module) Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{
		river.NewPeriodicJob(
			river.PeriodicInterval(time.Hour),
			func() (river.JobArgs, *river.InsertOpts) { return CleanupArgs{}, nil },
			&river.PeriodicJobOpts{RunOnStart: true},
		),
	}
}

// h adapts a handler and logs errors that will reach the client as a 500.
func (m *Module) h(f web.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := f(w, r)
		if err == nil {
			return
		}
		var we *web.Error
		if !errors.As(err, &we) {
			m.log.ErrorContext(r.Context(), "accounts: request failed",
				"method", r.Method, "path", r.URL.Path, "err", err)
		}
		web.WriteError(w, err)
	})
}

func (m *Module) sessionTTL() time.Duration {
	if t := m.d.Cfg.SessionTTL; t > 0 {
		return t
	}
	return 30 * 24 * time.Hour
}

func (m *Module) linkTTL() time.Duration {
	if t := m.d.Cfg.SignInLinkTTL; t > 0 {
		return t
	}
	return 15 * time.Minute
}

func (m *Module) freshWindow() time.Duration {
	if t := m.d.Cfg.FreshConfirmWindow; t > 0 {
		return t
	}
	return 10 * time.Minute
}

func (m *Module) ipHash(r *http.Request) []byte {
	sum := sha256.Sum256([]byte(m.d.Cfg.IPHashSalt + m.clientIP(r)))
	return sum[:]
}

func invalid(message string) *web.Error {
	return web.Err(http.StatusUnprocessableEntity, "invalid", message)
}

func conflict(message string) *web.Error {
	return web.Err(http.StatusConflict, "conflict", message)
}

var errRateLimited = web.Err(http.StatusTooManyRequests, "rate_limited", "Too many requests. Try again later.")

// uniqueViolation reports the constraint name when err is a unique violation.
func uniqueViolation(err error) (string, bool) {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return pe.ConstraintName, true
	}
	return "", false
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
