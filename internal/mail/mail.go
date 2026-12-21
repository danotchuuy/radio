// Package mail sends the site's email (sign-in links, confirmations, and
// later receipts and payout notices) and records bounces and complaints.
//
// Every name, address and URL in a message comes from config.
package mail

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/config"
	"github.com/danotchuuy/radio/internal/mail/store"
)

// Message is one email to one recipient.
type Message struct {
	To      string
	Subject string
	Text    string
	HTML    string
}

// Sender delivers a message.
type Sender interface {
	Send(ctx context.Context, m Message) error
}

// ErrSuppressed is returned by the module's Sender when the address has hard
// bounced or complained and so was not mailed. Callers can usually ignore it.
var ErrSuppressed = errors.New("mail: address is suppressed")

// ErrNotConfigured is returned when no way of sending is configured.
var ErrNotConfigured = errors.New("mail: sending is not configured: set SES_REGION, SES_ACCESS_KEY_ID, SES_SECRET_ACCESS_KEY and EMAIL_FROM")

// Module owns the suppression list and the SES notification endpoint.
type Module struct {
	d         *app.Deps
	q         *store.Queries
	log       *slog.Logger
	transport Sender

	fetch     FetchFunc
	certMu    sync.Mutex
	certCache map[string]cachedCert
	now       func() time.Time
}

var _ app.Module = (*Module)(nil)

// New picks the transport from config: SES when its settings are present,
// otherwise a logging sender in DevMode, otherwise one whose Send fails with
// ErrNotConfigured.
func New(d *app.Deps) (*Module, error) {
	var t Sender
	switch {
	case sesConfigured(d.Cfg):
		s, err := newSES(d.Cfg)
		if err != nil {
			return nil, err
		}
		t = s
	case d.Cfg.DevMode:
		t = logSender{log: logger(d)}
	default:
		t = unconfigured{}
	}
	return NewWithTransport(d, t), nil
}

// NewWithTransport is New with the delivery step supplied, for tests and
// other transports. Suppression checks still apply in front of it.
func NewWithTransport(d *app.Deps, transport Sender) *Module {
	return &Module{
		d:         d,
		q:         store.New(d.Pool),
		log:       logger(d),
		transport: transport,
		fetch:     httpFetch,
		certCache: make(map[string]cachedCert),
		now:       time.Now,
	}
}

func logger(d *app.Deps) *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	return slog.Default()
}

func sesConfigured(c *config.Config) bool {
	return c.SESRegion != "" && c.SESAccessKeyID != "" && c.SESSecretAccessKey != "" && c.EmailFrom != ""
}

// Sender returns the sender every package should use: it skips suppressed
// addresses (returning ErrSuppressed) and otherwise hands on to the transport.
func (m *Module) Sender() Sender { return suppressing{m} }

// SetFetch replaces how the SNS signing certificate and subscription
// confirmation URL are fetched. Call before serving requests.
func (m *Module) SetFetch(f FetchFunc) {
	if f != nil {
		m.fetch = f
	}
}

func (m *Module) Routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/ses/notifications", m.handleSNS)
}

func (m *Module) Workers(*river.Workers) {}

func (m *Module) Periodic() []*river.PeriodicJob { return nil }

type suppressing struct{ m *Module }

func (s suppressing) Send(ctx context.Context, msg Message) error {
	to := strings.TrimSpace(msg.To)
	if to == "" {
		return errors.New("mail: message has no recipient")
	}
	suppressed, err := s.m.q.IsSuppressed(ctx, to)
	if err != nil {
		return fmt.Errorf("mail: check suppression: %w", err)
	}
	if suppressed {
		return ErrSuppressed
	}
	return s.m.transport.Send(ctx, msg)
}

type unconfigured struct{}

func (unconfigured) Send(context.Context, Message) error { return ErrNotConfigured }

// logSender writes the message to the log instead of sending it (DevMode).
type logSender struct{ log *slog.Logger }

func (l logSender) Send(ctx context.Context, m Message) error {
	l.log.InfoContext(ctx, "mail: not sent (dev mode)", "to", m.To, "subject", m.Subject, "text", m.Text)
	return nil
}

// Recorder is a Sender that keeps messages in memory, for tests.
type Recorder struct {
	mu   sync.Mutex
	sent []Message
	// Err, when set, is returned by Send instead of recording.
	Err error
}

func (r *Recorder) Send(_ context.Context, m Message) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Err != nil {
		return r.Err
	}
	r.sent = append(r.sent, m)
	return nil
}

// Messages returns a copy of everything sent so far, oldest first.
func (r *Recorder) Messages() []Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Message(nil), r.sent...)
}

// To returns the messages sent to an address (case-insensitive), oldest first.
func (r *Recorder) To(address string) []Message {
	var out []Message
	for _, m := range r.Messages() {
		if strings.EqualFold(m.To, address) {
			out = append(out, m)
		}
	}
	return out
}

// Last returns the newest message sent to an address.
func (r *Recorder) Last(address string) (Message, bool) {
	ms := r.To(address)
	if len(ms) == 0 {
		return Message{}, false
	}
	return ms[len(ms)-1], true
}

// Reset forgets every recorded message.
func (r *Recorder) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = nil
}
