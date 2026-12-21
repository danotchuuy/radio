// Package app holds the dependencies shared by every domain package and the
// shape each domain package exposes to cmd/radio.
//
// Each domain package (accounts, catalog, media, billing, payouts, moderation)
// exports a constructor returning something that satisfies Module. cmd/radio
// builds one Deps, constructs every module, then calls Routes and Workers.
package app

import (
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/config"
)

// Deps is passed by pointer. River is nil while modules are constructed and
// workers registered, and is set before any request or job runs, so read
// d.River at call time, never at construction time.
//
// Enqueue jobs with d.River.InsertTx inside the same transaction as the data
// they act on.
type Deps struct {
	Cfg   *config.Config
	Pool  *pgxpool.Pool
	Log   *slog.Logger
	River *river.Client[pgx.Tx]
}

// Module is what a domain package gives cmd/radio.
type Module interface {
	// Routes registers HTTP handlers. Patterns use Go 1.22 method+path syntax
	// and live under /api/. Wrap handlers with the web.Require* helpers.
	Routes(mux *http.ServeMux)
	// Workers registers River workers with river.AddWorker.
	Workers(w *river.Workers)
	// Periodic returns scheduled jobs, or nil.
	Periodic() []*river.PeriodicJob
}
