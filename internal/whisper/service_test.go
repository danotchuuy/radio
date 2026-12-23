package whisper

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeHearer struct {
	units   []Unit
	err     error
	prompt  string
	size    int64
	hold    chan struct{} // when set, Hear waits for it
	running atomic.Int32
	most    atomic.Int32
	mu      sync.Mutex
}

func (f *fakeHearer) Hear(ctx context.Context, wav, _ string, prompt string) ([]Unit, error) {
	n := f.running.Add(1)
	defer f.running.Add(-1)
	for {
		m := f.most.Load()
		if n <= m || f.most.CompareAndSwap(m, n) {
			break
		}
	}
	st, err := os.Stat(wav)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.prompt, f.size = prompt, st.Size()
	f.mu.Unlock()
	if f.hold != nil {
		select {
		case <-f.hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return f.units, f.err
}

// testWAV writes a minimal valid WAV file: a header and n bytes of silence.
func testWAV(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, 44+n)
	copy(b[0:], "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+n))
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], 1)
	binary.LittleEndian.PutUint32(b[24:], 16000)
	binary.LittleEndian.PutUint32(b[28:], 32000)
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(n))
	p := filepath.Join(t.TempDir(), "speech.wav")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const testToken = "0123456789abcdef0123"

// fakeFFmpeg is a stand-in for ffmpeg that copies its input (after -i) to
// its output (the last argument), so tests need no real ffmpeg.
func fakeFFmpeg(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\nin=\"\"; prev=\"\"\nfor a in \"$@\"; do [ \"$prev\" = \"-i\" ] && in=\"$a\"; prev=\"$a\"; last=\"$a\"; done\nexec cp \"$in\" \"$last\"\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// serve runs a service that hears with h, with separation off.
func serve(t *testing.T, h Hearer, check func() error) string {
	t.Helper()
	return serveWith(t, &Server{Hearer: h, Recognizer: Local{FFmpeg: fakeFFmpeg(t), Hearer: h}, Token: testToken, Check: check})
}

func serveWith(t *testing.T, s *Server) string {
	t.Helper()
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv.URL
}

func client(t *testing.T, url, token string) Client {
	return Client{URL: url, Token: token, FFmpeg: fakeFFmpeg(t)}
}

func TestServiceRoundTrip(t *testing.T) {
	h := &fakeHearer{units: []Unit{{Text: "rain", Ms: 2090}, {Text: "雨", Ms: 3000}}}
	url := serve(t, h, nil)
	wav := testWAV(t, 32000)

	got, err := client(t, url+"/", testToken).Recognize(context.Background(), wav, t.TempDir(), "Rain on the window — 雨の窓 & more")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Units) != 2 || got.Units[0] != (Unit{Text: "rain", Ms: 2090}) || got.Units[1].Text != "雨" || got.Separation != "" {
		t.Errorf("heard %+v", got)
	}
	if h.prompt != "Rain on the window — 雨の窓 & more" || h.size != 44+32000 {
		t.Errorf("service got prompt %q and %d bytes", h.prompt, h.size)
	}

	if _, err := client(t, url, "wrong-token-wrong-token").Recognize(context.Background(), wav, t.TempDir(), ""); !errors.Is(err, ErrUnavailable) {
		t.Errorf("wrong token: %v", err)
	}
	if _, err := client(t, url, "").Recognize(context.Background(), wav, t.TempDir(), ""); !errors.Is(err, ErrUnavailable) {
		t.Errorf("no token: %v", err)
	}
	notAudio := filepath.Join(t.TempDir(), "x.flac")
	_ = os.WriteFile(notAudio, make([]byte, 100), 0o600)
	if _, err := client(t, url, testToken).Recognize(context.Background(), notAudio, t.TempDir(), ""); !errors.Is(err, ErrBadAudio) {
		t.Errorf("not a FLAC or WAV file: %v", err)
	}
}

// A worker before v2 still sends 16 kHz speech to /v1/hear.
func TestServiceV1(t *testing.T) {
	h := &fakeHearer{units: []Unit{{Text: "rain", Ms: 2090}}}
	url := serve(t, h, nil)
	b, _ := os.ReadFile(testWAV(t, 3200))
	req, _ := http.NewRequest(http.MethodPost, url+"/v1/hear?prompt=rain", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct{ Units []Unit }
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != 200 || len(out.Units) != 1 || h.prompt != "rain" {
		t.Fatalf("v1: %d %+v %v", resp.StatusCode, out, err)
	}
	// FLAC is only for v2.
	req, _ = http.NewRequest(http.MethodPost, url+"/v1/hear", bytes.NewReader(append([]byte("fLaC"), make([]byte, 100)...)))
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("FLAC to v1: %d", resp.StatusCode)
	}
}

// A worker calling a service of an older version is told to update it.
func TestServiceTooOld(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/hear", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, err := client(t, srv.URL, testToken).Recognize(context.Background(), testWAV(t, 100), t.TempDir(), "")
	if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "older than this worker") {
		t.Errorf("older service: %v", err)
	}
}

func TestServiceErrors(t *testing.T) {
	wav := testWAV(t, 100)
	for name, c := range map[string]struct {
		err         error
		unavailable bool
		badAudio    bool
	}{
		"not set up":       {fmt.Errorf("%w: model missing", ErrUnavailable), true, false},
		"unreadable audio": {fmt.Errorf("%w: whisper-cli: bad file", ErrBadAudio), false, true},
		"anything else":    {errors.New("out of memory"), false, false},
	} {
		url := serve(t, &fakeHearer{err: c.err}, nil)
		_, err := client(t, url, testToken).Recognize(context.Background(), wav, t.TempDir(), "")
		if err == nil || errors.Is(err, ErrUnavailable) != c.unavailable || errors.Is(err, ErrBadAudio) != c.badAudio {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Down or unreachable: worth a retry, so neither kind.
	_, err := client(t, "http://127.0.0.1:1", testToken).Recognize(context.Background(), wav, t.TempDir(), "")
	if err == nil || errors.Is(err, ErrUnavailable) || errors.Is(err, ErrBadAudio) {
		t.Errorf("unreachable: %v", err)
	}
}

func TestServiceOneAtATime(t *testing.T) {
	h := &fakeHearer{hold: make(chan struct{})}
	url := serve(t, h, nil)
	wav := testWAV(t, 100)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if _, err := client(t, url, testToken).Recognize(context.Background(), wav, t.TempDir(), ""); err != nil {
				t.Error(err)
			}
		})
	}
	// Let the requests arrive, then let them through one by one.
	deadline := time.Now().Add(5 * time.Second)
	for h.running.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	resp, err := http.Get(url + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	for range 3 {
		h.hold <- struct{}{}
	}
	wg.Wait()
	if m := h.most.Load(); m != 1 {
		t.Errorf("%d recognitions ran at once", m)
	}
}

func TestServiceHealth(t *testing.T) {
	ready := serve(t, &fakeHearer{}, func() error { return nil })
	if err := (Client{URL: ready}).Check(context.Background()); err != nil {
		t.Errorf("ready: %v", err)
	}
	broken := serve(t, &fakeHearer{}, func() error { return fmt.Errorf("%w: model missing", ErrUnavailable) })
	if err := (Client{URL: broken}).Check(context.Background()); err == nil {
		t.Error("a service without its model reported ready")
	}

	// Separation is reported; a broken separator leaves the service ready.
	health := func(sepCheck func() error) map[string]any {
		srv := httptest.NewServer((&Server{Hearer: &fakeHearer{}, Token: testToken, SeparationCheck: sepCheck}).Handler())
		defer srv.Close()
		resp, err := http.Get(srv.URL + "/healthz")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode != 200 {
			t.Errorf("health %d %v", resp.StatusCode, out)
		}
		return out
	}
	if got := health(nil); got["separation"] != "off" {
		t.Errorf("separation off: %v", got)
	}
	if got := health(func() error { return nil }); got["separation"] != "on" {
		t.Errorf("separation on: %v", got)
	}
	if got := health(func() error { return errors.New("no model") }); got["separation"] != "unavailable" || got["separationError"] != "no model" || got["ok"] != true {
		t.Errorf("separation broken: %v", got)
	}
}
