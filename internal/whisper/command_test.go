package whisper

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Command runs any separation program as model, music, vocals, in a scratch
// directory, with RADIO_SEPARATION_THREADS set.
func TestCommandSeparator(t *testing.T) {
	dir := t.TempDir()
	prog := filepath.Join(dir, "separate")
	log := filepath.Join(dir, "args")
	script := "#!/bin/sh\necho \"$# $1 $RADIO_SEPARATION_THREADS $(basename \"$(pwd)\")\" > " + log +
		"\nprintf leftover > stems.tmp\ncp \"$2\" \"$3\"\n"
	if err := os.WriteFile(prog, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(dir, "vocals.onnx")
	_ = os.WriteFile(model, []byte("m"), 0o600)
	c := Command{Path: prog, Model: model, Threads: 4}
	if err := c.Check(); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	out := filepath.Join(work, "vocals.wav")
	if err := c.Separate(context.Background(), testWAV(t, 1000), out, work); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(out); err != nil || st.Size() < 44 {
		t.Errorf("vocals: %v", err)
	}
	b, _ := os.ReadFile(log)
	if f := strings.Fields(string(b)); len(f) != 4 || f[0] != "3" || f[1] != model || f[2] != "4" || !strings.HasPrefix(f[3], "separate-") {
		t.Errorf("ran with %q", b)
	}
	if left, _ := filepath.Glob(filepath.Join(work, "separate-*")); len(left) != 0 {
		t.Errorf("scratch left behind: %v", left)
	}

	// A program that fails says why; one that writes nothing has failed.
	_ = os.WriteFile(prog, []byte("#!/bin/sh\necho 'MPS backend out of memory' >&2\nexit 3\n"), 0o755)
	if err := c.Separate(context.Background(), testWAV(t, 100), out, t.TempDir()); err == nil || !strings.Contains(err.Error(), "MPS backend out of memory") {
		t.Errorf("failing program: %v", err)
	}
	_ = os.Remove(out)
	_ = os.WriteFile(prog, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	if err := c.Separate(context.Background(), testWAV(t, 100), out, t.TempDir()); err == nil {
		t.Error("no vocals accepted")
	}
	if err := (Command{Path: filepath.Join(dir, "missing"), Model: model}).Check(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("missing program: %v", err)
	}
	if err := (Command{Path: prog, Model: filepath.Join(dir, "missing.onnx")}).Check(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("missing model: %v", err)
	}
}

// A separation program that fails makes the recognition fall back to the
// full mix, through the service, and says so.
func TestCommandFallbackThroughService(t *testing.T) {
	dir := t.TempDir()
	prog := filepath.Join(dir, "separate")
	_ = os.WriteFile(prog, []byte("#!/bin/sh\necho 'Metal device lost' >&2\nexit 1\n"), 0o755)
	model := filepath.Join(dir, "m.bin")
	_ = os.WriteFile(model, []byte("m"), 0o600)
	h := &recordingHearer{units: []Unit{{Text: "rain", Ms: 12_000}}}
	url := serveRecognizer(t, Local{FFmpeg: fakeFFmpeg(t), Hearer: h, Separator: Command{Path: prog, Model: model}})
	got, err := client(t, url, testToken).Recognize(context.Background(), testWAV(t, 1000), t.TempDir(), "")
	if err != nil || got.Separation != FullMix || !strings.Contains(got.SeparationError, "Metal device lost") || len(got.Units) != 1 {
		t.Errorf("heard %+v, %v", got, err)
	}
}

func TestBackend(t *testing.T) {
	for log, want := range map[string]string{
		"whisper_init_with_params_no_state: use gpu    = 1\nggml_metal_init: allocating\nggml_metal_init: found device: Apple M6\nggml_metal_init: picking default device: Apple M6\nwhisper_backend_init_gpu: using MTL0 backend\n": "MTL0 (Apple M6)",
		"whisper_backend_init_gpu: found GPU device 0: CUDA0 (type: 1, cnt: 0)\nwhisper_backend_init_gpu: using CUDA0 backend\n":                                                                                                     "CUDA0",
		"whisper_backend_init_gpu: no GPU found\n": CPU,
		"whisper_backend_init_gpu: using MTL0 backend\nwhisper_backend_init_gpu: failed to initialize MTL0 backend\n": CPU,
		"whisper_init_from_file_with_params_no_state: loading model\n":                                                "",
	} {
		if got := Backend(log); got != want {
			t.Errorf("Backend(%q) = %q, want %q", log, got, want)
		}
	}
}

// Warm runs whisper-cli once on a second of silence, without -np (which
// would hide the log), and reads the backend from its log.
func TestWarm(t *testing.T) {
	dir := t.TempDir()
	prog := filepath.Join(dir, "whisper-cli")
	args := filepath.Join(dir, "args")
	script := "#!/bin/sh\necho \"$@\" > " + args + "\necho 'whisper_backend_init_gpu: using MTL0 backend' >&2\n"
	if err := os.WriteFile(prog, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(dir, "ggml-large-v3-turbo.bin")
	_ = os.WriteFile(model, []byte("m"), 0o600)
	r := Runner{Path: prog, Model: model, DTW: "large.v3.turbo", Threads: 4}
	got, err := r.Warm(context.Background())
	if err != nil || got != "MTL0" {
		t.Errorf("Warm = %q, %v", got, err)
	}
	b, _ := os.ReadFile(args)
	if s := string(b); strings.Contains(s, "-np") || !strings.Contains(s, "--dtw large.v3.turbo") || !strings.Contains(s, "-nfa") {
		t.Errorf("ran with %q", s)
	}
	if _, err := (Runner{Path: prog, Model: filepath.Join(dir, "missing.bin")}).Warm(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Errorf("missing model: %v", err)
	}
}

// WarmUp runs before any request, and /healthz then says what whisper
// computes on.
func TestServiceWarmUp(t *testing.T) {
	s := &Server{Hearer: &fakeHearer{}, Token: testToken}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	health := func() map[string]any {
		resp, err := http.Get(srv.URL + "/healthz")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out
	}
	if got := health(); got["backend"] != nil {
		t.Errorf("backend before warm-up: %v", got)
	}
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		s.WarmUp(context.Background(), func(context.Context) (string, error) {
			<-release
			return "MTL0 (Apple M6)", nil
		})
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for health()["busy"] != true {
		if time.Now().After(deadline) {
			t.Fatal("the warm-up did not take its turn")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(release)
	<-done
	if got := health(); got["backend"] != "MTL0 (Apple M6)" || got["busy"] != false {
		t.Errorf("after warm-up: %v", got)
	}

	// A failed warm-up still reports what it learnt, and the service stays up.
	s.WarmUp(context.Background(), func(context.Context) (string, error) { return CPU, errors.New("model unreadable") })
	if got := health(); got["backend"] != CPU || got["ok"] != true {
		t.Errorf("after a failed warm-up: %v", got)
	}
}

func TestParseAllowFrom(t *testing.T) {
	got, err := ParseAllowFrom(" 10.20.0.0/16, 192.168.1.7 ,,fd00::/8")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"10.20.0.0/16", "192.168.1.7/32", "fd00::/8"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Errorf("%d: %v, want %s", i, got[i], want[i])
		}
	}
	if p, _ := ParseAllowFrom("10.20.30.40/16"); p[0].String() != "10.20.0.0/16" {
		t.Errorf("not masked: %v", p)
	}
	for _, bad := range []string{"lan", "10.0.0.0/33", "10.0.0"} {
		if _, err := ParseAllowFrom(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if p, err := ParseAllowFrom(""); err != nil || p != nil {
		t.Errorf("empty: %v %v", p, err)
	}
}

// With AllowFrom set, requests from elsewhere are refused before the token
// is even looked at. The machine itself (loopback) is always let in, so a
// health check on it works.
func TestServiceAllowFrom(t *testing.T) {
	p, _ := ParseAllowFrom("10.20.0.0/16")
	srv := httptest.NewServer((&Server{Hearer: &fakeHearer{}, Token: testToken, AllowFrom: p}).Handler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("loopback: %d", resp.StatusCode)
	}

	// Addresses with a port, IPv6 and IPv4-mapped IPv6 are understood.
	s := &Server{AllowFrom: p}
	for addr, want := range map[string]bool{
		"10.20.3.4:5555": true, "[::ffff:10.20.3.4]:5555": true, "127.0.0.1:9": true, "[::1]:9": true,
		"10.21.0.1:80": false, "192.168.1.5:80": false, "[fd00::1]:80": false, "nonsense": false,
	} {
		r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		r.RemoteAddr = addr
		if got := s.allowed(r); got != want {
			t.Errorf("%s: allowed %v", addr, got)
		}
	}
	if !(&Server{}).allowed(httptest.NewRequest(http.MethodGet, "/healthz", nil)) {
		t.Error("no list refused a request")
	}

	// A refused caller gets 403 with the usual error body.
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v2/hear", nil)
	r.RemoteAddr = "192.168.1.5:80"
	r.Header.Set("Authorization", "Bearer "+testToken)
	s.Hearer = &fakeHearer{}
	s.Handler().ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"forbidden"`) {
		t.Errorf("outside: %d %s", rec.Code, rec.Body)
	}
}
