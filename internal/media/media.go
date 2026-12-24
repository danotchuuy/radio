// Package media owns everything between an artist's upload and a member's
// ears: one-time upload links into R2, the ffmpeg conversion job, playback
// tokens for the edge Worker, and the play sessions that heartbeats turn into
// the listening log.
package media

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/web"
	"github.com/danotchuuy/radio/internal/whisper"
)

// Module implements app.Module.
type Module struct {
	d             *app.Deps
	storage       Storage
	transcoder    Transcoder
	fingerprinter Fingerprinter // nil: no duplicate check
	rejecter      DuplicateRejecter
	// Hears the words in a track for automatic lyric sync.
	transcriber Transcriber
	// Reads an upload's tags for the lyrics in them.
	tags   TagReader
	signer *signer
	rules  AbuseRules
	now    func() time.Time
	// Answers whether a listener's Twitch subscription unlocks an artist's
	// music; nil turns subscriber access off.
	subscribers SubscriberChecker
	grants      AccessChecker
	// Artwork keys the colour backfill could not read or decode.
	artColorFailures artColorFailures
}

var _ app.Module = (*Module)(nil)

// SubscriberChecker reports a listener's Twitch subscription tier to an
// artist's channel (broadcasterID), 0 for none, and what their active
// Patreon membership of the artist's page (campaignID) covers in cents, 0 for
// none. internal/accounts implements it.
type SubscriberChecker interface {
	TwitchTier(ctx context.Context, userID, artistID uuid.UUID, broadcasterID string) (int, error)
	PatronCents(ctx context.Context, userID, artistID uuid.UUID, campaignID string) (int, error)
}

// AccessChecker says whether an artist has granted a listener access (see
// internal/access).
type AccessChecker interface {
	HasAccess(ctx context.Context, userID, artistID uuid.UUID) (bool, error)
}

// SetAccessChecker turns on artists' access grants and codes. Call before serving.
func (m *Module) SetAccessChecker(c AccessChecker) { m.grants = c }

// SetSubscriberChecker turns on Twitch subscriber access. Call before serving.
func (m *Module) SetSubscriberChecker(c SubscriberChecker) { m.subscribers = c }

// Options replaces the module's outside dependencies. The zero value means
// "build it from the configuration", so cmd/radio calls New and tests call
// NewWithOptions with fakes.
type Options struct {
	Storage     Storage
	Transcoder  Transcoder
	Transcriber Transcriber
	// TagReader reads an upload's tags for lyrics; ffmpeg when nil.
	TagReader TagReader
	// Fingerprinter for the duplicate check; built from FPCALC_PATH when nil.
	Fingerprinter Fingerprinter
	Now           func() time.Time
	Rules         *AbuseRules
}

// New builds the module from d.Cfg.
func New(d *app.Deps) (*Module, error) { return NewWithOptions(d, Options{}) }

func NewWithOptions(d *app.Deps, o Options) (*Module, error) {
	cfg := d.Cfg
	m := &Module{d: d, storage: o.Storage, transcoder: o.Transcoder, transcriber: o.Transcriber, tags: o.TagReader, fingerprinter: o.Fingerprinter, now: o.Now}

	if m.now == nil {
		m.now = time.Now
	}
	if m.storage == nil {
		if cfg.R2Endpoint != "" && cfg.R2Bucket != "" && cfg.R2AccessKeyID != "" && cfg.R2SecretAccessKey != "" {
			m.storage = NewR2Storage(cfg.R2Endpoint, cfg.R2AccessKeyID, cfg.R2SecretAccessKey, cfg.R2Bucket)
		} else {
			d.Log.Warn("media: R2 is not configured; uploads and conversion will fail")
			m.storage = unconfiguredStorage{}
		}
	}
	if m.transcoder == nil {
		m.transcoder = ffmpegTranscoder{Path: cfg.FFmpegPath}
	}
	if m.tags == nil {
		m.tags = ffmpegTagReader{Path: cfg.FFmpegPath}
	}
	if m.fingerprinter == nil && cfg.FpcalcPath != "" {
		m.fingerprinter = fpcalc{path: cfg.FpcalcPath}
	}
	if m.transcriber == nil {
		var r whisper.Recognizer
		if cfg.LyricsSyncURL != "" {
			// The lyrics service on another machine (radio -mode=lyrics),
			// which separates the vocals itself when it is set up to.
			r = whisper.Client{URL: cfg.LyricsSyncURL, Token: cfg.LyricsSyncToken, FFmpeg: cfg.FFmpegPath}
			if cfg.LyricsSyncSeparationModel != "" {
				d.Log.Warn("media: LYRICS_SYNC_SEPARATION_MODEL is ignored with LYRICS_SYNC_URL; set it on the lyrics service")
			}
		} else {
			local := cfg.LocalRecognizer(d.Log)
			if cfg.LyricsSyncModel != "" && cfg.WhisperRunner().DTW == "" {
				d.Log.Warn("media: LYRICS_SYNC_DTW is not set and the model's file name does not say which it is; lyric times will be rough", "model", cfg.LyricsSyncModel)
			}
			r = local
		}
		m.transcriber = recognizerTranscriber{r}
	}

	seed := cfg.TokenSigningKey
	if seed == "" {
		if !cfg.DevMode {
			return nil, errors.New("media: TOKEN_SIGNING_KEY is required")
		}
		// Development only: a key that lasts until the process exits.
		b := make([]byte, ed25519.SeedSize)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		seed = base64.StdEncoding.EncodeToString(b)
		d.Log.Warn("media: TOKEN_SIGNING_KEY is not set; using a temporary key (DEV_MODE)")
	}
	s, err := newSigner(seed, cfg.PublicBaseURL, cfg.TokenTTL)
	if err != nil {
		return nil, err
	}
	m.signer = s

	if o.Rules != nil {
		m.rules = *o.Rules
	} else {
		rules, err := loadAbuseRules(cfg.AbuseRulesFile)
		if err != nil {
			return nil, err
		}
		m.rules = rules
	}
	return m, nil
}

// PublicKeyBase64 is the Ed25519 public key that verifies playback tokens, in
// standard base64: the value of the edge Worker's TOKEN_PUBLIC_KEY variable.
func (m *Module) PublicKeyBase64() string {
	return base64.StdEncoding.EncodeToString(m.signer.publicKey())
}

func (m *Module) Routes(mux *http.ServeMux) {
	artist := func(h web.HandlerFunc) http.Handler { return web.RequireArtist(m.handler(h)) }
	user := func(h web.HandlerFunc) http.Handler { return web.RequireUser(m.handler(h)) }

	mux.Handle("GET /api/artist/limits", artist(m.handleArtistLimits))
	mux.Handle("GET /api/admin/artists/{slug}/limits", web.RequireAdmin(m.handler(m.handleAdminLimitsGet)))
	mux.Handle("PUT /api/admin/artists/{slug}/limits", web.RequireAdmin(m.handler(m.handleAdminLimitsPut)))
	mux.Handle("GET /api/admin/duplicates", web.RequireAdmin(m.handler(m.handleListDuplicates)))
	mux.Handle("POST /api/admin/duplicates/{id}/resolve", web.RequireAdmin(m.handler(m.handleResolveDuplicate)))
	mux.Handle("POST /api/artist/tracks/{id}/upload", artist(m.handleTrackUpload))
	mux.Handle("POST /api/artist/tracks/{id}/upload/complete", artist(m.handleTrackUploadComplete))
	mux.Handle("POST /api/artist/releases/{id}/artwork", artist(m.handleArtworkUpload))
	mux.Handle("POST /api/artist/releases/{id}/artwork/complete", artist(m.handleArtworkComplete))
	mux.Handle("POST /api/artist/tracks/{id}/artwork", artist(m.handleTrackArtworkUpload))
	mux.Handle("POST /api/artist/tracks/{id}/artwork/complete", artist(m.handleTrackArtworkComplete))
	mux.Handle("DELETE /api/artist/tracks/{id}/artwork", artist(m.handleTrackArtworkDelete))
	mux.Handle("POST /api/artist/tracks/{id}/lyrics/autosync", artist(m.handleAutosyncStart))
	mux.Handle("GET /api/artist/tracks/{id}/lyrics/autosync", artist(m.handleAutosyncGet))
	mux.Handle("GET /api/artist/tracks/{id}/lyrics/from-tags", artist(m.handleTagLyricsGet))
	mux.Handle("DELETE /api/artist/tracks/{id}/lyrics/from-tags", artist(m.handleTagLyricsDismiss))
	mux.Handle("GET /api/artist/lyrics/to-confirm", artist(m.handleLyricsToConfirm))
	mux.Handle("POST /api/artist/image", artist(m.handleArtistImageUpload))
	mux.Handle("POST /api/artist/image/complete", artist(m.handleArtistImageComplete))

	// Signed in is enough to reach these: members may play anything, and an
	// artist may play their own music without a membership. The handlers check which.
	mux.Handle("POST /api/play/{trackId}", user(m.handlePlay))
	mux.Handle("POST /api/play/sessions/{id}/heartbeat", user(m.handleHeartbeat))
	mux.Handle("POST /api/play/sessions/{id}/end", user(m.handleEnd))
}

func (m *Module) Workers(w *river.Workers) {
	river.AddWorker(w, &convertWorker{m: m})
	river.AddWorker(w, &purgeWorker{m: m})
	river.AddWorker(w, &sweepWorker{m: m})
	river.AddWorker(w, &autosyncWorker{m: m})
	river.AddWorker(w, &artworkColorsWorker{m: m})
}

// Periodic schedules the stream sweep, so cleanup after a takedown or a
// withdrawal does not depend on another package enqueuing it, and the
// artwork colour backfill.
func (m *Module) Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{
		river.NewPeriodicJob(
			river.PeriodicInterval(sweepInterval),
			func() (river.JobArgs, *river.InsertOpts) { return SweepArgs{}, nil },
			&river.PeriodicJobOpts{RunOnStart: true},
		),
		river.NewPeriodicJob(
			river.PeriodicInterval(artColorInterval),
			func() (river.JobArgs, *river.InsertOpts) { return ArtworkColorsArgs{}, nil },
			&river.PeriodicJobOpts{RunOnStart: true},
		),
	}
}

// handler logs errors that are not *web.Error (they reach the client as a
// bare 500) and maps storage being unconfigured to a 503.
func (m *Module) handler(h web.HandlerFunc) http.Handler {
	return web.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		err := h(w, r)
		if err == nil {
			return nil
		}
		var we *web.Error
		if errors.As(err, &we) {
			return err
		}
		if errors.Is(err, ErrStorageNotConfigured) {
			return web.Err(http.StatusServiceUnavailable, "unavailable", "Uploads are not available right now.")
		}
		m.d.Log.Error("media: request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		return err
	})
}

// Shared small errors.
func errInvalid(msg string) *web.Error {
	return web.Err(http.StatusUnprocessableEntity, "invalid", msg)
}
func errConflict(msg string) *web.Error { return web.Err(http.StatusConflict, "conflict", msg) }
func errRateLimited(msg string) *web.Error {
	return web.Err(http.StatusTooManyRequests, "rate_limited", msg)
}

func pathUUID(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		return uuid.Nil, web.ErrNotFound
	}
	return id, nil
}

// decodeBody reads an optional JSON body. Players send small bodies whose
// fields the server does not rely on, so an empty body is fine and unknown
// fields are ignored.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) error {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		return web.Err(http.StatusBadRequest, "bad_request", "The request body is not valid.")
	}
	if len(b) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, v); err != nil {
		return web.Err(http.StatusBadRequest, "bad_request", "The request body is not valid.")
	}
	return nil
}

func (m *Module) mediaURL(key string) string { return m.d.Cfg.MediaBaseURL + "/" + key }

func (m *Module) mediaURLPtr(key *string) *string {
	if key == nil || *key == "" {
		return nil
	}
	u := m.mediaURL(*key)
	return &u
}
