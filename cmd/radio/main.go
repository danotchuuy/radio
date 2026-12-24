// Command radio is the whole application: one binary that serves the web
// application, runs background jobs, or both, selected by -mode.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/danotchuuy/radio/internal/access"
	"github.com/danotchuuy/radio/internal/accounts"
	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/billing"
	"github.com/danotchuuy/radio/internal/catalog"
	"github.com/danotchuuy/radio/internal/config"
	"github.com/danotchuuy/radio/internal/db"
	"github.com/danotchuuy/radio/internal/library"
	"github.com/danotchuuy/radio/internal/mail"
	"github.com/danotchuuy/radio/internal/media"
	"github.com/danotchuuy/radio/internal/moderation"
	"github.com/danotchuuy/radio/internal/payouts"
	"github.com/danotchuuy/radio/internal/stations"
	"github.com/danotchuuy/radio/internal/web"
	"github.com/danotchuuy/radio/internal/whisper"
)

var version = "dev"

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("exit", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	mode := flag.String("mode", "", "web, worker, all or lyrics (default: MODE, then all)")
	reconcile := flag.Bool("reconcile", false, "re-sync memberships and charges from Stripe, then exit (failover step)")
	storageCORS := flag.Bool("storage-cors", false, "set the bucket CORS policy that browser uploads need, then exit")
	tokenKey := flag.Bool("token-public-key", false, "print the playback token public key for the edge Worker (TOKEN_PUBLIC_KEY), then exit")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return nil
	}

	// The lyrics service stands alone: no database, site or storage.
	if *mode == "lyrics" || (*mode == "" && os.Getenv("MODE") == "lyrics") {
		return runLyrics(log)
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if *mode != "" {
		cfg.Mode = *mode
		if !cfg.RunsWeb() && !cfg.RunsWorker() {
			return fmt.Errorf("-mode must be web, worker or all, got %q", *mode)
		}
	}
	web.FreshWindow = cfg.FreshConfirmWindow
	if cfg.DevMode {
		log.Warn("DEV_MODE is on: destructive actions and email changes skip the emailed confirmation. Never use it on a site with real accounts.")
	}
	if cfg.RunsWorker() && cfg.LyricsAutoSyncEnabled() {
		// The web process offers automatic lyric sync when it is configured;
		// say so here if this worker cannot do it, rather than when an artist asks.
		if cfg.LyricsSyncURL != "" {
			c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := (whisper.Client{URL: cfg.LyricsSyncURL}).Check(c); err != nil {
				log.Warn("lyric sync: the lyrics service is not ready", "LYRICS_SYNC_URL", cfg.LyricsSyncURL, "err", err)
			}
			cancel()
		} else {
			if err := cfg.WhisperRunner().Check(); err != nil {
				log.Warn("lyric sync: whisper cannot run here", "LYRICS_SYNC_MODEL", cfg.LyricsSyncModel, "WHISPER_PATH", cfg.WhisperPath, "err", err)
			}
			if sep := cfg.Separator(); sep != nil {
				if err := sep.Check(); err != nil {
					log.Warn("lyric sync: vocal separation cannot run here; the full mix will be heard", "LYRICS_SYNC_SEPARATION_MODEL", cfg.LyricsSyncSeparationModel, "DEMUCS_PATH", cfg.DemucsPath, "err", err)
				}
			}
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}

	deps := &app.Deps{Cfg: cfg, Pool: pool, Log: log}

	mailMod, err := mail.New(deps)
	if err != nil {
		return fmt.Errorf("mail: %w", err)
	}
	accountsMod := accounts.New(deps)
	catalogMod := catalog.New(deps)
	moderationMod := moderation.New(deps)
	mediaMod, err := media.New(deps)
	if err != nil {
		return fmt.Errorf("media: %w", err)
	}
	if *tokenKey {
		fmt.Println(mediaMod.PublicKeyBase64())
		return nil
	}
	if *storageCORS {
		origin, err := mediaMod.SetUploadCORS(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("bucket %s now accepts uploads from %s\n", cfg.R2Bucket, origin)
		return nil
	}
	billingMod := billing.New(deps)
	payoutsMod := payouts.New(deps, billingMod)
	libraryMod := library.New(deps)
	accessMod := access.New(deps)
	stationsMod := stations.New(deps)

	// Cross-module wiring. Each package defines the small interface it needs;
	// this is the only place that knows who implements it.
	notices := &notifier{cfg: cfg, pool: pool, send: mailMod.Sender(), log: log, currency: billingMod.MembershipPrice}
	accountsMod.SetSender(mailMod.Sender())
	accountsMod.SetPriceLookup(billingMod.MembershipPrice)
	accountsMod.SetDeletionHook(func(ctx context.Context, userID uuid.UUID) error {
		if err := billingMod.CancelMembershipForUser(ctx, userID); err != nil {
			return err
		}
		if err := libraryMod.ForgetUser(ctx, userID); err != nil {
			return err
		}
		if err := accessMod.ForgetUser(ctx, userID); err != nil {
			return err
		}
		return stationsMod.ForgetUser(ctx, userID)
	})
	mediaMod.SetSubscriberChecker(accountsMod)
	mediaMod.SetAccessChecker(accessMod)
	mediaMod.SetDuplicateRejecter(moderationMod)
	catalogMod.SetLyricsSavedHook(mediaMod.ConfirmTagLyrics)
	moderationMod.SetReviewSources(moderation.ReviewSources{Payouts: payoutsMod.ReviewCounts, HeldUploads: mediaMod.HeldUploads})
	billingMod.SetNotifier(notices)
	payoutsMod.SetNotifier(notices)
	payoutsMod.SetFeeBackfiller(billingMod)

	modules := []app.Module{mailMod, accountsMod, catalogMod, moderationMod, mediaMod, billingMod, payoutsMod, libraryMod, accessMod, stationsMod}

	workers := river.NewWorkers()
	var periodic []*river.PeriodicJob
	for _, m := range modules {
		m.Workers(workers)
		periodic = append(periodic, m.Periodic()...)
	}

	// A web-only process still needs a client to enqueue jobs; it just
	// declares no queues, so it never works them.
	rcfg := &river.Config{Workers: workers, Logger: log}
	if cfg.RunsWorker() {
		rcfg.Queues = map[string]river.QueueConfig{
			river.QueueDefault: {MaxWorkers: 4},
			// Speech recognition takes every core it is given: one at a time.
			media.AutosyncQueue: {MaxWorkers: 1},
		}
		rcfg.PeriodicJobs = periodic
	}
	client, err := river.NewClient[pgx.Tx](riverpgxv5.New(pool), rcfg)
	if err != nil {
		return fmt.Errorf("river: %w", err)
	}
	deps.River = client

	if *reconcile {
		res, err := billingMod.Reconcile(ctx, 0)
		if err != nil {
			return fmt.Errorf("reconcile: %w", err)
		}
		log.Info("reconcile finished", "result", res)
		return nil
	}

	if cfg.RunsWorker() {
		if err := client.Start(ctx); err != nil {
			return fmt.Errorf("river start: %w", err)
		}
	}

	var srv *http.Server
	errc := make(chan error, 1)
	if cfg.RunsWeb() {
		handler, err := newHandler(deps, accountsMod, catalogMod.ShareFor, modules)
		if err != nil {
			return err
		}
		srv = &http.Server{
			Addr:              cfg.ListenAddr,
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       2 * time.Minute,
		}
		go func() {
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
	}
	log.Info("started", "version", version, "mode", cfg.Mode, "active", cfg.SiteActive, "addr", cfg.ListenAddr)

	select {
	case <-ctx.Done():
	case err := <-errc:
		return err
	}

	shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if srv != nil {
		_ = srv.Shutdown(shutdown)
	}
	if cfg.RunsWorker() {
		_ = client.Stop(shutdown)
	}
	return nil
}

func newHandler(d *app.Deps, acc *accounts.Module, share sharer, modules []app.Module) (http.Handler, error) {
	mux := http.NewServeMux()
	for _, m := range modules {
		m.Routes(mux)
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := d.Pool.Ping(ctx); err != nil {
			web.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "active": d.Cfg.SiteActive})
			return
		}
		web.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "active": d.Cfg.SiteActive})
	})
	// Unknown API paths are JSON 404s, never the single-page app.
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { web.WriteError(w, web.ErrNotFound) })

	spa, err := newSPA(share, d.Cfg.SiteName, d.Cfg.PublicBaseURL)
	if err != nil {
		return nil, err
	}
	mux.Handle("/", spa)

	return clientIP(d.Cfg.ClientIPHeader, securityHeaders(acc.Middleware(mux))), nil
}

// clientIP replaces RemoteAddr with the address in a trusted proxy header, so
// every per-IP rate limit sees the visitor and not the tunnel.
func clientIP(header string, next http.Handler) http.Handler {
	if header == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ip := net.ParseIP(r.Header.Get(header)); ip != nil {
			r.RemoteAddr = net.JoinHostPort(ip.String(), "0")
		}
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		next.ServeHTTP(w, r)
	})
}

// runLyrics serves whisper over HTTP for workers on other machines
// (LYRICS_SYNC_URL there). See internal/whisper.
func runLyrics(log *slog.Logger) error {
	cfg, err := config.LoadLyrics()
	if err != nil {
		return err
	}
	runner := cfg.WhisperRunner()
	if runner.DTW == "" {
		log.Warn("lyrics: LYRICS_SYNC_DTW is not set and the model's file name does not say which it is; times will be rough", "model", cfg.LyricsSyncModel)
	}
	if err := runner.Check(); err != nil {
		log.Warn("lyrics: whisper cannot run yet", "err", err)
	}
	local := cfg.LocalRecognizer(log)
	var sepCheck func() error
	if local.Separator != nil {
		sepCheck = local.SeparationCheck
		if err := sepCheck(); err != nil {
			log.Warn("lyrics: vocal separation cannot run yet; the full mix will be heard", "err", err)
		}
	}
	allow, _ := whisper.ParseAllowFrom(cfg.LyricsSyncAllowFrom) // checked by LoadLyrics
	service := &whisper.Server{Hearer: runner, Recognizer: local, Token: cfg.LyricsSyncToken, Check: runner.Check,
		SeparationCheck: sepCheck, AllowFrom: allow, Log: log}
	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           service.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// No write timeout: hearing a long track takes minutes.
		IdleTimeout: 2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()
	log.Info("started", "version", version, "mode", "lyrics", "addr", cfg.ListenAddr, "model", cfg.LyricsSyncModel, "dtw", runner.DTW, "threads", runner.Threads,
		"separation_model", cfg.LyricsSyncSeparationModel, "separator", cfg.LyricsSyncSeparator, "separation_threads", cfg.LyricsSyncSeparationThreads,
		"allow_from", cfg.LyricsSyncAllowFrom)
	// The first run after boot is the slow one; take it before any artist
	// waits on it, and learn whether whisper uses the GPU.
	go service.WarmUp(ctx, runner.Warm)
	select {
	case <-ctx.Done():
	case err := <-errc:
		return err
	}
	// Let a recognition in progress finish, within reason.
	shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return srv.Shutdown(shutdown)
}
