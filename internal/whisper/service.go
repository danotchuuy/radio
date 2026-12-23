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
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The service: `radio -mode=lyrics` runs a Server on a machine with a fast
// CPU; the worker sets LYRICS_SYNC_URL and calls it with a Client.
// The worker keeps the database, the bucket and the job queue; the service
// only ever sees the track's audio and a prompt, and needs no other secret
// than the shared token.
//
//	POST /v2/hear?prompt=...   Authorization: Bearer <token>
//	     body: the track as 44.1 kHz stereo FLAC (MusicFLAC) or WAV
//	     -> 200 Heard: {"units": [{"text", "ms"}], "separation"?, "separationError"?, "gated"?}
//	     The service separates the vocals first when it is set up to.
//	POST /v1/hear?prompt=...   (workers before v2; no separation)
//	     body: 16 kHz mono WAV (SpeechWAV)  -> 200 {"units": [{"text", "ms"}]}
//	Both: 401 bad token, 413 too large, 422 unreadable audio, 503 not set up
//	GET  /healthz  -> 200 {"ok": true, "busy": bool, "backend"?: "MTL0 (Apple M6)"|"cpu",
//	                       "separation": "off"|"on"|"unavailable", "separationError"?} or 503
//	Any: 403 when AllowFrom is set and the caller's address is neither in it nor loopback
//
// The worker and the service must be the same version: a worker only speaks
// v2, and a v2 worker calling an older service is told so (404).

// MaxSpeechBytes bounds a v1 upload: 30 minutes of 16 kHz mono 16-bit audio
// is 57.6 MB.
const MaxSpeechBytes = 64 << 20

// MaxMusicBytes bounds a v2 upload: 30 minutes of 44.1 kHz stereo 16-bit
// audio is 318 MB as WAV, about half that as FLAC.
const MaxMusicBytes = 320 << 20

const maxPromptBytes = 2000

// Server serves Hear over HTTP, one request at a time: a recognition takes
// every core it is given, so others wait their turn.
type Server struct {
	Hearer     Hearer     // v1: hears a speech file as it is
	Recognizer Recognizer // v2: the whole track, separating first when set up to
	Token      string
	Check      func() error // nil: always ready
	// SeparationCheck reports whether separation can run; nil: it is off.
	// A failure leaves the service ready (the full mix is heard instead).
	SeparationCheck func() error
	// AllowFrom, when not empty, are the only networks requests are taken
	// from, besides this machine itself (the service has no TLS, so on a LAN
	// it answers only the LAN).
	AllowFrom []netip.Prefix
	Log       *slog.Logger

	once    sync.Once
	turn    chan struct{}
	busy    atomic.Bool
	backend atomic.Value // string: what whisper computes on, once warmed up
}

// ParseAllowFrom reads a comma-separated list of networks, such as
// "10.20.0.0/16, 192.168.1.0/24"; a bare address is a network of one.
func ParseAllowFrom(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if !strings.Contains(f, "/") {
			a, err := netip.ParseAddr(f)
			if err != nil {
				return nil, fmt.Errorf("%q is not an address or network", f)
			}
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(f)
		if err != nil {
			return nil, fmt.Errorf("%q is not an address or network", f)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// allowed reports whether the request comes from AllowFrom or from this
// machine itself (always, when AllowFrom is empty).
func (s *Server) allowed(r *http.Request) bool {
	if len(s.AllowFrom) == 0 {
		return true
	}
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	a := ap.Addr().Unmap()
	if a.IsLoopback() {
		return true
	}
	for _, p := range s.AllowFrom {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// WarmUp runs warm (Runner.Warm) in turn, before any request, and keeps what
// it says whisper computes on for /healthz.
func (s *Server) WarmUp(ctx context.Context, warm func(context.Context) (string, error)) {
	start := time.Now()
	err := s.inTurn(ctx, func() error {
		backend, err := warm(ctx)
		if backend != "" {
			s.backend.Store(backend)
		}
		if s.Log != nil {
			if err != nil {
				s.Log.Warn("lyrics: whisper warm-up failed", "backend", backend, "seconds", time.Since(start).Seconds(), "err", err)
			} else {
				s.Log.Info("lyrics: whisper warmed up", "backend", backend, "seconds", time.Since(start).Seconds())
			}
		}
		return err
	})
	if err != nil && s.Log != nil && errors.Is(err, context.Canceled) {
		s.Log.Info("lyrics: warm-up stopped")
	}
}

func (s *Server) Handler() http.Handler {
	s.init()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("POST /v1/hear", s.hear)
	mux.HandleFunc("POST /v2/hear", s.hearTrack)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.allowed(r) {
			writeJSON(w, http.StatusForbidden, errorJSON{"forbidden", "This service does not take requests from your network."})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) init() {
	s.once.Do(func() { s.turn = make(chan struct{}, 1) })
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
	out := map[string]any{"ok": true, "busy": s.busy.Load(), "separation": "off"}
	if b, _ := s.backend.Load().(string); b != "" {
		out["backend"] = b
	}
	if s.SeparationCheck != nil {
		if err := s.SeparationCheck(); err != nil {
			out["separation"], out["separationError"] = "unavailable", err.Error()
		} else {
			out["separation"] = "on"
		}
	}
	writeJSON(w, http.StatusOK, out)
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
	if status, err := saveAudio(w, r, wav, MaxSpeechBytes, false); err != nil {
		writeJSON(w, status, errorJSON{"invalid", err.Error()})
		return
	}
	var units []Unit
	err = s.inTurn(r.Context(), func() error {
		start := time.Now()
		var err error
		units, err = s.Hearer.Hear(r.Context(), wav, dir, prompt)
		if s.Log != nil {
			s.Log.Info("lyrics: heard", "api", "v1", "units", len(units), "seconds", time.Since(start).Seconds(), "err", err)
		}
		return err
	})
	if err == nil && units == nil {
		units = []Unit{}
	}
	s.answer(w, map[string]any{"units": units}, err)
}

// hearTrack is POST /v2/hear: the whole track, at full rate.
func (s *Server) hearTrack(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		writeJSON(w, http.StatusUnauthorized, errorJSON{"unauthorized", "Wrong or missing token."})
		return
	}
	if s.Recognizer == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorJSON{"unavailable", "This service does not take whole tracks."})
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
	src := filepath.Join(dir, "track")
	if status, err := saveAudio(w, r, src, MaxMusicBytes, true); err != nil {
		writeJSON(w, status, errorJSON{"invalid", err.Error()})
		return
	}
	var heard Heard
	err = s.inTurn(r.Context(), func() error {
		start := time.Now()
		var err error
		heard, err = s.Recognizer.Recognize(r.Context(), src, dir, prompt)
		if s.Log != nil {
			s.Log.Info("lyrics: heard", "api", "v2", "units", len(heard.Units), "separation", heard.Separation, "gated", heard.Gated,
				"seconds", time.Since(start).Seconds(), "err", err)
		}
		return err
	})
	if err == nil && heard.Units == nil {
		heard.Units = []Unit{}
	}
	s.answer(w, heard, err)
}

// inTurn runs f once no other recognition is running, unless the caller
// gives up first.
func (s *Server) inTurn(ctx context.Context, f func() error) error {
	s.init()
	select {
	case s.turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	s.busy.Store(true)
	defer func() {
		s.busy.Store(false)
		<-s.turn
	}()
	return f()
}

func (s *Server) answer(w http.ResponseWriter, ok any, err error) {
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, ok)
	case errors.Is(err, context.Canceled):
		// The caller went away; nobody reads the answer.
	case errors.Is(err, ErrUnavailable):
		writeJSON(w, http.StatusServiceUnavailable, errorJSON{"unavailable", err.Error()})
	case errors.Is(err, ErrBadAudio):
		writeJSON(w, http.StatusUnprocessableEntity, errorJSON{"invalid", err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, errorJSON{"internal", err.Error()})
	}
}

// saveAudio stores the request body, which must be a WAV file (or, with
// flac, a WAV or FLAC file) of at most limit bytes.
func saveAudio(w http.ResponseWriter, r *http.Request, dst string, limit int64, flac bool) (int, error) {
	body := http.MaxBytesReader(w, r.Body, limit)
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
		return http.StatusRequestEntityTooLarge, fmt.Errorf("the audio is larger than %d bytes", limit)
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
	if _, err := io.ReadFull(g, head); err != nil {
		return http.StatusUnprocessableEntity, errors.New("the body is not a WAV file")
	}
	isWAV := bytes.Equal(head[:4], []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WAVE"))
	isFLAC := flac && bytes.Equal(head[:4], []byte("fLaC"))
	if !isWAV && !isFLAC {
		if flac {
			return http.StatusUnprocessableEntity, errors.New("the body is not a FLAC or WAV file")
		}
		return http.StatusUnprocessableEntity, errors.New("the body is not a WAV file")
	}
	return 0, nil
}

// Client calls a Server. It is a Recognizer: it converts the track to
// MusicFLAC here and sends it to /v2/hear.
type Client struct {
	URL    string // the service's base address, such as http://lyrics-node:8090
	Token  string
	FFmpeg string
	HTTP   *http.Client // nil: a client with no overall timeout (the job's context bounds it)
}

func (c Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{}
}

func (c Client) base() string { return strings.TrimRight(c.URL, "/") }

func (c Client) Recognize(ctx context.Context, src, workDir, prompt string) (Heard, error) {
	music := filepath.Join(workDir, "music.flac")
	if err := MusicFLAC(ctx, c.FFmpeg, src, music); err != nil {
		return Heard{}, err
	}
	defer os.Remove(music)
	f, err := os.Open(music)
	if err != nil {
		return Heard{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Heard{}, err
	}
	if st.Size() > MaxMusicBytes {
		return Heard{}, fmt.Errorf("%w: the track is too long to send to the lyrics service", ErrBadAudio)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base()+"/v2/hear?prompt="+url.QueryEscape(prompt), f)
	if err != nil {
		return Heard{}, fmt.Errorf("%w: LYRICS_SYNC_URL: %v", ErrUnavailable, err)
	}
	req.ContentLength = st.Size()
	req.Header.Set("Content-Type", "audio/flac")
	req.Header.Set("Authorization", "Bearer "+c.Token)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return Heard{}, fmt.Errorf("lyrics service: %w", err) // down or unreachable: worth a retry
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode == http.StatusOK {
		var out Heard
		if err := json.Unmarshal(b, &out); err != nil {
			return Heard{}, fmt.Errorf("lyrics service: bad answer: %w", err)
		}
		return out, nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return Heard{}, fmt.Errorf("%w: the lyrics service is older than this worker (it has no /v2/hear); run the same version on both", ErrUnavailable)
	}
	var e errorJSON
	_ = json.Unmarshal(b, &e)
	msg := e.Message
	if msg == "" {
		msg = strings.TrimSpace(string(b))
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable:
		return Heard{}, fmt.Errorf("%w: lyrics service answered %d: %s", ErrUnavailable, resp.StatusCode, msg)
	case http.StatusUnprocessableEntity, http.StatusRequestEntityTooLarge:
		return Heard{}, fmt.Errorf("%w: lyrics service: %s", ErrBadAudio, msg)
	default:
		return Heard{}, fmt.Errorf("lyrics service answered %d: %s", resp.StatusCode, msg)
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
