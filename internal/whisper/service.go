package whisper

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// The service: `radio -mode=lyrics` runs a Server on a machine with a fast
// CPU; the worker sets LYRICS_SYNC_URL and calls it with a Client.
// The worker keeps the database, the bucket and the job queue; the service
// only ever sees a speech file and a prompt, and needs no other secret than
// the shared token.
//
//	POST /v1/hear?prompt=...   Authorization: Bearer <token>
//	     body: 16 kHz mono WAV (SpeechWAV)  -> 200 {"units": [{"text", "ms"}]}
//	     401 bad token, 413 too large, 422 unreadable audio, 503 not set up
//	GET  /healthz                           -> 200 {"ok": true, "busy": bool} or 503

// MaxSpeechBytes bounds an upload: 30 minutes of 16 kHz mono 16-bit audio
// is 57.6 MB.
const MaxSpeechBytes = 64 << 20

const maxPromptBytes = 2000

// Server serves Hear over HTTP, one request at a time: a recognition takes
// every core it is given, so others wait their turn.
type Server struct {
	Hearer Hearer
	Token  string
	Check  func() error // nil: always ready
	Log    *slog.Logger

	turn chan struct{}
	busy atomic.Bool
}

func (s *Server) Handler() http.Handler {
	s.turn = make(chan struct{}, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("POST /v1/hear", s.hear)
	return mux
}

type errorJSON struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	if s.Check != nil {
		if err := s.Check(); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "busy": s.busy.Load()})
}

func (s *Server) authorized(r *http.Request) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && s.Token != "" && subtle.ConstantTimeCompare([]byte(got), []byte(s.Token)) == 1
}

func (s *Server) hear(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		writeJSON(w, http.StatusUnauthorized, errorJSON{"unauthorized", "Wrong or missing token."})
		return
	}
	prompt := r.URL.Query().Get("prompt")
	if len(prompt) > maxPromptBytes {
		prompt = prompt[:maxPromptBytes]
	}
	dir, err := os.MkdirTemp("", "radio-hear-")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorJSON{"internal", err.Error()})
		return
	}
	defer os.RemoveAll(dir)
	wav := filepath.Join(dir, "speech.wav")
	if status, err := saveWAV(w, r, wav); err != nil {
		writeJSON(w, status, errorJSON{"invalid", err.Error()})
		return
	}

	// Wait for our turn, unless the caller gives up first.
	select {
	case s.turn <- struct{}{}:
	case <-r.Context().Done():
		return
	}
	s.busy.Store(true)
	start := time.Now()
	units, err := s.Hearer.Hear(r.Context(), wav, dir, prompt)
	s.busy.Store(false)
	<-s.turn

	if s.Log != nil {
		s.Log.Info("lyrics: heard", "units", len(units), "seconds", time.Since(start).Seconds(), "err", err)
	}
	switch {
	case err == nil:
		if units == nil {
			units = []Unit{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"units": units})
	case errors.Is(err, ErrUnavailable):
		writeJSON(w, http.StatusServiceUnavailable, errorJSON{"unavailable", err.Error()})
	case errors.Is(err, ErrBadAudio):
		writeJSON(w, http.StatusUnprocessableEntity, errorJSON{"invalid", err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, errorJSON{"internal", err.Error()})
	}
}

// saveWAV stores the request body, which must be a WAV file of at most
// MaxSpeechBytes.
func saveWAV(w http.ResponseWriter, r *http.Request, dst string) (int, error) {
	body := http.MaxBytesReader(w, r.Body, MaxSpeechBytes)
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	n, err := io.Copy(f, body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		return http.StatusRequestEntityTooLarge, fmt.Errorf("the audio is larger than %d bytes", MaxSpeechBytes)
	case err != nil:
		return http.StatusBadRequest, err
	case n < 44:
		return http.StatusUnprocessableEntity, errors.New("the body is not a WAV file")
	}
	head := make([]byte, 12)
	g, err := os.Open(dst)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	defer g.Close()
	if _, err := io.ReadFull(g, head); err != nil || !bytes.Equal(head[:4], []byte("RIFF")) || !bytes.Equal(head[8:12], []byte("WAVE")) {
		return http.StatusUnprocessableEntity, errors.New("the body is not a WAV file")
	}
	return 0, nil
}

// Client calls a Server. It is a Hearer.
type Client struct {
	URL   string // the service's base address, such as http://lyrics-node:8090
	Token string
	HTTP  *http.Client // nil: a client with no overall timeout (the job's context bounds it)
}

func (c Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{}
}

func (c Client) base() string { return strings.TrimRight(c.URL, "/") }

func (c Client) Hear(ctx context.Context, wav, _ string, prompt string) ([]Unit, error) {
	f, err := os.Open(wav)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base()+"/v1/hear?prompt="+url.QueryEscape(prompt), f)
	if err != nil {
		return nil, fmt.Errorf("%w: LYRICS_SYNC_URL: %v", ErrUnavailable, err)
	}
	req.ContentLength = st.Size()
	req.Header.Set("Content-Type", "audio/wav")
	req.Header.Set("Authorization", "Bearer "+c.Token)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("lyrics service: %w", err) // down or unreachable: worth a retry
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode == http.StatusOK {
		var out struct {
			Units []Unit `json:"units"`
		}
		if err := json.Unmarshal(b, &out); err != nil {
			return nil, fmt.Errorf("lyrics service: bad answer: %w", err)
		}
		return out.Units, nil
	}
	var e errorJSON
	_ = json.Unmarshal(b, &e)
	msg := e.Message
	if msg == "" {
		msg = strings.TrimSpace(string(b))
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusServiceUnavailable:
		return nil, fmt.Errorf("%w: lyrics service answered %d: %s", ErrUnavailable, resp.StatusCode, msg)
	case http.StatusUnprocessableEntity, http.StatusRequestEntityTooLarge:
		return nil, fmt.Errorf("%w: lyrics service: %s", ErrBadAudio, msg)
	default:
		return nil, fmt.Errorf("lyrics service answered %d: %s", resp.StatusCode, msg)
	}
}

// Check asks the service whether it is ready.
func (c Client) Check(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base()+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("answered %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}
