// Package config loads every runtime setting from the environment.
//
// The site's name and branding are configuration, not code: nothing outside
// this package may contain the site name as a literal.
package config

import (
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/danotchuuy/radio/internal/whisper"
)

type Config struct {
	// Process
	Mode       string // web, worker or all (overridden by the -mode flag)
	ListenAddr string
	SiteActive bool // only the active site runs payouts and upload conversion
	DevMode    bool // relaxes cookie Secure flag, enables fakes when keys are absent

	DatabaseURL string

	// ClientIPHeader names the header a trusted proxy sets with the visitor's
	// address (CF-Connecting-IP behind a Cloudflare tunnel). Empty: use the
	// connection's remote address. Set it only when every request arrives
	// through that proxy, since a direct client could otherwise forge it.
	ClientIPHeader string

	// Branding (served to the front end at load time, never baked into the build)
	SiteName         string
	SiteTagline      string
	PublicBaseURL    string
	SupportEmail     string
	CopyrightEmail   string
	LegalEntityName  string
	BrandAssetsDir   string
	BrandAccentColor string

	// Stripe
	StripeSecretKey     string
	StripeWebhookSecret string
	StripePriceID       string // the monthly membership price

	// Economics (open questions in the design, so all are settings)
	SiteShareBPS     int64 // site's share of the post-processing amount, basis points
	PayoutMinCents   int64
	PayoutDayOfMonth int
	GracePeriod      time.Duration
	TermsVersion     string
	UploadsPerDay    int
	// Upload limits; an admin can override each one for an artist.
	UploadMaxMB           int64  // largest audio file accepted
	UploadMaxMinutes      int    // longest track accepted
	StorageBaseMB         int64  // what every artist may store
	StorageMBPer1000Plays int64  // more for every 1,000 counted plays by paying members
	StorageMaxMB          int64  // the most the plays can raise it to
	AbuseRulesFile        string // private thresholds, kept outside the repository

	// Storage (Cloudflare R2 through the S3 protocol)
	R2Endpoint        string
	R2AccessKeyID     string
	R2SecretAccessKey string
	R2Bucket          string // one bucket; prefixes: originals/, hls/, previews/, art/
	MediaBaseURL      string // public URL of the edge Worker in front of the bucket
	FFmpegPath        string
	FpcalcPath        string // Chromaprint's fpcalc, for the duplicate check; empty turns it off

	// Automatic lyric sync: the worker runs whisper.cpp on the track to
	// suggest line times. Off unless a model file is set. LyricsSyncModel must
	// be readable by the worker; the web process only reads it to know the
	// feature is on.
	LyricsSyncModel    string // path of a ggml whisper model, such as /models/ggml-small.bin
	LyricsSyncDTW      string // whisper-cli --dtw preset; empty: worked out from the model's file name
	LyricsSyncLanguage string // a language code, or "auto" to detect it per track
	LyricsSyncThreads  int
	WhisperPath        string
	// Vocal separation before recognition: off unless a separation model is
	// set. Runs where whisper runs (here, or in the lyrics service). If it
	// fails or times out, the full mix is heard instead.
	LyricsSyncSeparationModel   string // a demucs.cpp model, such as /models/ggml-model-htdemucs-4s-f16.bin
	LyricsSyncSeparationThreads int
	LyricsSyncSeparationTimeout time.Duration
	DemucsPath                  string // demucs.cpp's demucs_mt.cpp.main
	LyricsSyncSeparator         string // another separation program (whisper.Command); empty: demucs.cpp
	LyricsSyncAllowFrom         string // lyrics service: networks it takes requests from
	// The lyrics service (radio -mode=lyrics) on another machine. When set,
	// the worker sends speech there instead of running whisper itself, and
	// LyricsSyncModel is not needed here.
	LyricsSyncURL   string
	LyricsSyncToken string // shared with the service

	// Playback tokens: Ed25519, signed here, verified by the edge Worker
	TokenSigningKey string // base64 Ed25519 seed (32 bytes)
	TokenTTL        time.Duration
	IPHashSalt      string

	// Sign-in: emailed one-time links always; Google and Discord only when
	// both their client id and secret are set. No passwords are stored.
	SessionTTL          time.Duration // how long a session lasts without use
	SignInLinkTTL       time.Duration
	FreshConfirmWindow  time.Duration // how long an email-link confirmation unlocks destructive actions
	GoogleClientID      string
	GoogleClientSecret  string
	DiscordClientID     string
	DiscordClientSecret string
	// Twitch can be linked to an existing account and then used to sign in;
	// it never creates an account.
	TwitchClientID     string
	TwitchClientSecret string
	// Patreon can be linked to an account so its patrons can play the
	// artists they support; it is never used to sign in.
	PatreonClientID     string
	PatreonClientSecret string
	// Sign in with Apple: on the website (and in an app's auth sheet) through
	// the Services ID, and natively in the apps through their bundle IDs.
	// AppleTeamID, AppleKeyID and ApplePrivateKey sign the client secret.
	AppleTeamID     string
	AppleKeyID      string
	ApplePrivateKey string   // the .p8 key's PEM (APPLE_PRIVATE_KEY, or a file path)
	AppleServicesID string   // web client_id
	AppleBundleIDs  []string // allowed audiences of native identity tokens

	// Native apps sign in through the system's auth sheet, which is handed
	// back to the app at AppAuthCallbackScheme://auth/callback. Empty: app
	// sign-in is off.
	AppAuthCallbackScheme string

	// Email through Amazon SES. With no SES credentials, DevMode logs the
	// message instead of sending it; outside DevMode sending fails.
	SESRegion          string
	SESAccessKeyID     string
	SESSecretAccessKey string
	EmailFrom          string
	SESTopicARN        string // SNS topic allowed to post bounce/complaint notifications
}

func (c *Config) GoogleEnabled() bool  { return c.GoogleClientID != "" && c.GoogleClientSecret != "" }
func (c *Config) DiscordEnabled() bool { return c.DiscordClientID != "" && c.DiscordClientSecret != "" }
func (c *Config) TwitchEnabled() bool  { return c.TwitchClientID != "" && c.TwitchClientSecret != "" }

// AppleEnabled: Sign in with Apple on the website. AppleNativeEnabled: also
// from the apps' native sheet.
func (c *Config) AppleEnabled() bool {
	return c.AppleTeamID != "" && c.AppleKeyID != "" && c.ApplePrivateKey != "" && c.AppleServicesID != ""
}
func (c *Config) AppleNativeEnabled() bool {
	return c.AppleTeamID != "" && c.AppleKeyID != "" && c.ApplePrivateKey != "" && len(c.AppleBundleIDs) > 0
}

// AppAuthEnabled: the sign-in routes accept app=1 and hand the session to an app.
func (c *Config) AppAuthEnabled() bool { return c.AppAuthCallbackScheme != "" }

func (c *Config) PatreonEnabled() bool {
	return c.PatreonClientID != "" && c.PatreonClientSecret != ""
}

// LyricsAutoSyncEnabled: artists may ask the worker to sync lyrics for them,
// with whisper on the worker or with the lyrics service.
func (c *Config) LyricsAutoSyncEnabled() bool {
	return c.LyricsSyncModel != "" || c.LyricsSyncURL != ""
}

// WhisperRunner runs whisper-cli on this machine with these settings.
func (c *Config) WhisperRunner() whisper.Runner {
	dtw := c.LyricsSyncDTW
	if dtw == "" {
		dtw = whisper.DTWPreset(c.LyricsSyncModel)
	}
	return whisper.Runner{Path: c.WhisperPath, Model: c.LyricsSyncModel, DTW: dtw, Language: c.LyricsSyncLanguage, Threads: c.LyricsSyncThreads}
}

func (c *Config) loadSeparation() {
	c.LyricsSyncSeparationModel = env("LYRICS_SYNC_SEPARATION_MODEL", "")
	c.LyricsSyncSeparationThreads = int(envInt("LYRICS_SYNC_SEPARATION_THREADS", int64(c.LyricsSyncThreads)))
	c.LyricsSyncSeparationTimeout = envDur("LYRICS_SYNC_SEPARATION_TIMEOUT", whisper.DefaultSeparateTimeout)
	c.DemucsPath = env("DEMUCS_PATH", "demucs_mt.cpp.main")
	c.LyricsSyncSeparator = env("LYRICS_SYNC_SEPARATOR", "")
}

// Separator separates vocals before recognition on this machine, or nil
// when separation is off.
func (c *Config) Separator() whisper.Separator {
	if c.LyricsSyncSeparationModel == "" {
		return nil
	}
	if c.LyricsSyncSeparator != "" {
		return whisper.Command{Path: c.LyricsSyncSeparator, Model: c.LyricsSyncSeparationModel, Threads: c.LyricsSyncSeparationThreads}
	}
	return whisper.Demucs{Path: c.DemucsPath, Model: c.LyricsSyncSeparationModel, Threads: c.LyricsSyncSeparationThreads}
}

// LocalRecognizer recognizes on this machine with these settings:
// separation when it is on, then whisper-cli.
func (c *Config) LocalRecognizer(log *slog.Logger) whisper.Local {
	return whisper.Local{FFmpeg: c.FFmpegPath, Hearer: c.WhisperRunner(), Separator: c.Separator(), SeparateTimeout: c.LyricsSyncSeparationTimeout, Log: log}
}

// LoadLyrics reads the settings of the lyrics service (radio -mode=lyrics):
// only whisper's, the listening address and the shared token. It needs no
// database, site or storage settings.
func LoadLyrics() (*Config, error) {
	c := &Config{
		Mode:                "lyrics",
		ListenAddr:          env("LISTEN_ADDR", ":8090"),
		LyricsSyncModel:     env("LYRICS_SYNC_MODEL", ""),
		LyricsSyncDTW:       env("LYRICS_SYNC_DTW", ""),
		LyricsSyncLanguage:  env("LYRICS_SYNC_LANGUAGE", "auto"),
		LyricsSyncThreads:   int(envInt("LYRICS_SYNC_THREADS", 4)),
		WhisperPath:         env("WHISPER_PATH", "whisper-cli"),
		LyricsSyncToken:     env("LYRICS_SYNC_TOKEN", ""),
		FFmpegPath:          env("FFMPEG_PATH", "ffmpeg"),
		LyricsSyncAllowFrom: env("LYRICS_SYNC_ALLOW_FROM", ""),
	}
	c.loadSeparation()
	if _, err := whisper.ParseAllowFrom(c.LyricsSyncAllowFrom); err != nil {
		return nil, fmt.Errorf("LYRICS_SYNC_ALLOW_FROM: %w", err)
	}
	if c.LyricsSyncModel == "" {
		return nil, fmt.Errorf("LYRICS_SYNC_MODEL is required in lyrics mode")
	}
	if len(c.LyricsSyncToken) < 16 {
		return nil, fmt.Errorf("LYRICS_SYNC_TOKEN of at least 16 characters is required in lyrics mode (openssl rand -hex 32)")
	}
	return c, nil
}

// SignInMethods lists the configured methods, email first.
func (c *Config) SignInMethods() []string {
	m := []string{"email"}
	if c.GoogleEnabled() {
		m = append(m, "google")
	}
	if c.DiscordEnabled() {
		m = append(m, "discord")
	}
	if c.AppleEnabled() || c.AppleNativeEnabled() {
		m = append(m, "apple")
	}
	if c.TwitchEnabled() {
		m = append(m, "twitch")
	}
	return m
}

func Load() (*Config, error) {
	c := &Config{
		Mode:        env("MODE", "all"),
		ListenAddr:  env("LISTEN_ADDR", ":8080"),
		SiteActive:  envBool("SITE_ACTIVE", true),
		DevMode:     envBool("DEV_MODE", false),
		DatabaseURL: env("DATABASE_URL", ""),

		ClientIPHeader: env("CLIENT_IP_HEADER", ""),

		SiteName:         env("SITE_NAME", ""),
		SiteTagline:      env("SITE_TAGLINE", ""),
		PublicBaseURL:    strings.TrimRight(env("PUBLIC_BASE_URL", "http://localhost:8080"), "/"),
		SupportEmail:     env("SUPPORT_EMAIL", ""),
		CopyrightEmail:   env("COPYRIGHT_EMAIL", ""),
		LegalEntityName:  env("LEGAL_ENTITY_NAME", ""),
		BrandAssetsDir:   env("BRAND_ASSETS_DIR", ""),
		BrandAccentColor: env("BRAND_ACCENT_COLOR", "#3b6fd4"),

		StripeSecretKey:     env("STRIPE_SECRET_KEY", ""),
		StripeWebhookSecret: env("STRIPE_WEBHOOK_SECRET", ""),
		StripePriceID:       env("STRIPE_PRICE_ID", ""),

		SiteShareBPS:          envInt("SITE_SHARE_BPS", 1500),
		PayoutMinCents:        envInt("PAYOUT_MIN_CENTS", 1000),
		PayoutDayOfMonth:      int(envInt("PAYOUT_DAY_OF_MONTH", 5)),
		GracePeriod:           envDur("GRACE_PERIOD", 72*time.Hour),
		TermsVersion:          env("TERMS_VERSION", "1"),
		UploadsPerDay:         int(envInt("UPLOADS_PER_DAY", 10)),
		UploadMaxMB:           envInt("UPLOAD_MAX_MB", 500),
		UploadMaxMinutes:      int(envInt("UPLOAD_MAX_MINUTES", 20)),
		StorageBaseMB:         envInt("STORAGE_BASE_MB", 2048),
		StorageMBPer1000Plays: envInt("STORAGE_MB_PER_1000_PLAYS", 1024),
		StorageMaxMB:          envInt("STORAGE_MAX_MB", 51200),
		AbuseRulesFile:        env("ABUSE_RULES_FILE", ""),

		R2Endpoint:        env("R2_ENDPOINT", ""),
		R2AccessKeyID:     env("R2_ACCESS_KEY_ID", ""),
		R2SecretAccessKey: env("R2_SECRET_ACCESS_KEY", ""),
		R2Bucket:          env("R2_BUCKET", ""),
		MediaBaseURL:      strings.TrimRight(env("MEDIA_BASE_URL", ""), "/"),
		FFmpegPath:        env("FFMPEG_PATH", "ffmpeg"),
		FpcalcPath:        fpcalcPath(),

		LyricsSyncModel:    env("LYRICS_SYNC_MODEL", ""),
		LyricsSyncDTW:      env("LYRICS_SYNC_DTW", ""),
		LyricsSyncLanguage: env("LYRICS_SYNC_LANGUAGE", "auto"),
		LyricsSyncThreads:  int(envInt("LYRICS_SYNC_THREADS", 4)),
		WhisperPath:        env("WHISPER_PATH", "whisper-cli"),
		LyricsSyncURL:      env("LYRICS_SYNC_URL", ""),
		LyricsSyncToken:    env("LYRICS_SYNC_TOKEN", ""),

		TokenSigningKey: env("TOKEN_SIGNING_KEY", ""),
		TokenTTL:        envDur("TOKEN_TTL", 20*time.Minute),
		IPHashSalt:      env("IP_HASH_SALT", ""),

		SessionTTL:          envDur("SESSION_TTL", 30*24*time.Hour),
		SignInLinkTTL:       envDur("SIGN_IN_LINK_TTL", 15*time.Minute),
		FreshConfirmWindow:  envDur("FRESH_CONFIRM_WINDOW", 10*time.Minute),
		GoogleClientID:      env("GOOGLE_CLIENT_ID", ""),
		GoogleClientSecret:  env("GOOGLE_CLIENT_SECRET", ""),
		DiscordClientID:     env("DISCORD_CLIENT_ID", ""),
		DiscordClientSecret: env("DISCORD_CLIENT_SECRET", ""),
		TwitchClientID:      env("TWITCH_CLIENT_ID", ""),
		TwitchClientSecret:  env("TWITCH_CLIENT_SECRET", ""),
		PatreonClientID:     env("PATREON_CLIENT_ID", ""),
		PatreonClientSecret: env("PATREON_CLIENT_SECRET", ""),
		AppleTeamID:         env("APPLE_TEAM_ID", ""),
		AppleKeyID:          env("APPLE_KEY_ID", ""),
		AppleServicesID:     env("APPLE_SERVICES_ID", ""),
		AppleBundleIDs:      envList("APPLE_BUNDLE_IDS"),

		AppAuthCallbackScheme: strings.ToLower(env("APP_AUTH_CALLBACK_SCHEME", "")),

		SESRegion:          env("SES_REGION", ""),
		SESAccessKeyID:     env("SES_ACCESS_KEY_ID", ""),
		SESSecretAccessKey: env("SES_SECRET_ACCESS_KEY", ""),
		EmailFrom:          env("EMAIL_FROM", ""),
		SESTopicARN:        env("SES_TOPIC_ARN", ""),
	}
	c.loadSeparation()
	pk, err := pemOrFile(env("APPLE_PRIVATE_KEY", ""))
	if err != nil {
		return nil, fmt.Errorf("APPLE_PRIVATE_KEY: %w", err)
	}
	c.ApplePrivateKey = pk
	if s := c.AppAuthCallbackScheme; s != "" && !callbackSchemeRE.MatchString(s) {
		return nil, fmt.Errorf("APP_AUTH_CALLBACK_SCHEME must be a URL scheme such as com.example.app, got %q", s)
	}
	switch s := c.AppAuthCallbackScheme; s {
	case "http", "https", "javascript", "data", "file", "blob", "about":
		return nil, fmt.Errorf("APP_AUTH_CALLBACK_SCHEME cannot be %q: use the app's own scheme", s)
	}
	if c.DatabaseURL == "" {
		return nil, fmt.Errorf("DATABASE_URL is required")
	}
	if c.SiteName == "" {
		return nil, fmt.Errorf("SITE_NAME is required")
	}
	if c.UploadMaxMB < 1 || c.UploadMaxMB > 2000 {
		return nil, fmt.Errorf("UPLOAD_MAX_MB must be between 1 and 2000, got %d", c.UploadMaxMB)
	}
	if c.UploadMaxMinutes < 1 || c.UploadMaxMinutes > 600 {
		return nil, fmt.Errorf("UPLOAD_MAX_MINUTES must be between 1 and 600, got %d", c.UploadMaxMinutes)
	}
	if c.StorageBaseMB < 1 || c.StorageMBPer1000Plays < 0 || c.StorageMaxMB < c.StorageBaseMB {
		return nil, fmt.Errorf("STORAGE_BASE_MB must be at least 1, STORAGE_MB_PER_1000_PLAYS at least 0 and STORAGE_MAX_MB at least STORAGE_BASE_MB")
	}
	switch c.Mode {
	case "web", "worker", "all":
	default:
		return nil, fmt.Errorf("MODE must be web, worker or all, got %q", c.Mode)
	}
	return c, nil
}

func (c *Config) RunsWeb() bool    { return c.Mode == "web" || c.Mode == "all" }
func (c *Config) RunsWorker() bool { return c.Mode == "worker" || c.Mode == "all" }

// fpcalcPath is FPCALC_PATH, "fpcalc" when unset, and empty (no duplicate
// check) when it is "off".
func fpcalcPath() string {
	v := env("FPCALC_PATH", "fpcalc")
	if v == "off" {
		return ""
	}
	return v
}

// callbackSchemeRE is RFC 3986's scheme syntax (lower case only).
var callbackSchemeRE = regexp.MustCompile(`^[a-z][a-z0-9+.-]{1,63}$`)

// pemOrFile takes a PEM block as is, or reads it from a file path.
func pemOrFile(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" || strings.HasPrefix(v, "-----BEGIN") {
		return strings.ReplaceAll(v, `\n`, "\n"), nil
	}
	b, err := os.ReadFile(v)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// envList splits a comma-separated setting, dropping blanks.
func envList(k string) []string {
	var out []string
	for _, p := range strings.Split(os.Getenv(k), ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func env(k, def string) string {
	if v, ok := os.LookupEnv(k); ok && v != "" {
		return v
	}
	return def
}

func envBool(k string, def bool) bool {
	v, err := strconv.ParseBool(os.Getenv(k))
	if err != nil {
		return def
	}
	return v
}

func envInt(k string, def int64) int64 {
	v, err := strconv.ParseInt(os.Getenv(k), 10, 64)
	if err != nil {
		return def
	}
	return v
}

func envDur(k string, def time.Duration) time.Duration {
	v, err := time.ParseDuration(os.Getenv(k))
	if err != nil {
		return def
	}
	return v
}
