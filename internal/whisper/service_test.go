package whisper

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func serve(t *testing.T, h Hearer, check func() error) string {
	t.Helper()
	srv := httptest.NewServer((&Server{Hearer: h, Token: testToken, Check: check}).Handler())
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestServiceRoundTrip(t *testing.T) {
	h := &fakeHearer{units: []Unit{{Text: "rain", Ms: 2090}, {Text: "雨", Ms: 3000}}}
	url := serve(t, h, nil)
	wav := testWAV(t, 32000)

	got, err := Client{URL: url + "/", Token: testToken}.Hear(context.Background(), wav, "", "Rain on the window — 雨の窓 & more")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != (Unit{Text: "rain", Ms: 2090}) || got[1].Text != "雨" {
		t.Errorf("units %+v", got)
	}
	if h.prompt != "Rain on the window — 雨の窓 & more" || h.size != 44+32000 {
		t.Errorf("service got prompt %q and %d bytes", h.prompt, h.size)
	}

	if _, err := (Client{URL: url, Token: "wrong-token-wrong-token"}).Hear(context.Background(), wav, "", ""); !errors.Is(err, ErrUnavailable) {
		t.Errorf("wrong token: %v", err)
	}
	if _, err := (Client{URL: url}).Hear(context.Background(), wav, "", ""); !errors.Is(err, ErrUnavailable) {
		t.Errorf("no token: %v", err)
	}
	notWAV := filepath.Join(t.TempDir(), "x.wav")
	_ = os.WriteFile(notWAV, make([]byte, 100), 0o600)
	if _, err := (Client{URL: url, Token: testToken}).Hear(context.Background(), notWAV, "", ""); !errors.Is(err, ErrBadAudio) {
		t.Errorf("not a WAV file: %v", err)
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
		_, err := Client{URL: url, Token: testToken}.Hear(context.Background(), wav, "", "")
		if err == nil || errors.Is(err, ErrUnavailable) != c.unavailable || errors.Is(err, ErrBadAudio) != c.badAudio {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Down or unreachable: worth a retry, so neither kind.
	_, err := Client{URL: "http://127.0.0.1:1", Token: testToken}.Hear(context.Background(), wav, "", "")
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
			if _, err := (Client{URL: url, Token: testToken}).Hear(context.Background(), wav, "", ""); err != nil {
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
}
