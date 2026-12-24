package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/config"
	"github.com/danotchuuy/radio/internal/testdb"
	"github.com/danotchuuy/radio/internal/web"
)

// TEST-ONLY signing seed: the bytes 0x00..0x1f. Also the key of the token
// vector shared with the edge Worker's tests. Never use it anywhere real.
var testSeed = func() []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(i)
	}
	return b
}()

const (
	testIssuer   = "https://radio.test"
	testMediaURL = "https://media.radio.test"
)

// --- clock -------------------------------------------------------------------

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)}
}
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// --- in-memory storage -------------------------------------------------------

type memObject struct {
	data []byte
	info ObjectInfo
}

type memStorage struct {
	mu       sync.Mutex
	objects  map[string]memObject
	presigns map[string]PutSpec // key -> what the last link for it allows
	failPut  error              // returned by Put when set
	onPut    func(key string)   // called before each Put
}

func newMemStorage() *memStorage {
	return &memStorage{objects: map[string]memObject{}, presigns: map[string]PutSpec{}}
}

func (s *memStorage) PresignPut(_ context.Context, key string, spec PutSpec, _ time.Duration) (string, map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.presigns[key] = spec
	headers := map[string]string{"Content-Type": spec.ContentType}
	for k, v := range spec.Metadata {
		headers["X-Amz-Meta-"+strings.ToUpper(k[:1])+k[1:]] = v
	}
	return "https://bucket.test/" + key + "?sig=1", headers, nil
}

// clientUpload plays the browser: it PUTs data using the last link for key,
// and like the real bucket refuses a body the link was not signed for.
func (s *memStorage) clientUpload(t *testing.T, key string, data []byte) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	spec, ok := s.presigns[key]
	if !ok {
		t.Fatalf("no upload link was issued for %s", key)
	}
	if int64(len(data)) != spec.Size {
		t.Fatalf("upload of %d bytes does not match the signed size %d", len(data), spec.Size)
	}
	s.objects[key] = memObject{data: data, info: ObjectInfo{
		Size: spec.Size, ContentType: spec.ContentType, ETag: fmt.Sprintf(`"%x"`, len(data)), Metadata: spec.Metadata,
	}}
}

func (s *memStorage) Head(_ context.Context, key string) (ObjectInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[key]
	if !ok {
		return ObjectInfo{}, ErrObjectNotFound
	}
	return o.info, nil
}

func (s *memStorage) Get(_ context.Context, key string) (io.ReadCloser, ObjectInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[key]
	if !ok {
		return nil, ObjectInfo{}, ErrObjectNotFound
	}
	return io.NopCloser(bytes.NewReader(o.data)), o.info, nil
}

func (s *memStorage) Put(_ context.Context, key string, body io.Reader, size int64, contentType string) error {
	if s.onPut != nil {
		s.onPut(key)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failPut != nil {
		return s.failPut
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if int64(len(data)) != size {
		return fmt.Errorf("put %s: body is %d bytes, size says %d", key, len(data), size)
	}
	s.objects[key] = memObject{data: data, info: ObjectInfo{Size: size, ContentType: contentType, ETag: fmt.Sprintf(`"%x"`, len(data))}}
	return nil
}

func (s *memStorage) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.objects, key)
	return nil
}

func (s *memStorage) DeletePrefix(_ context.Context, prefix string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.objects {
		if strings.HasPrefix(k, prefix) {
			delete(s.objects, k)
		}
	}
	return nil
}

func (s *memStorage) keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for k := range s.objects {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (s *memStorage) get(key string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[key]
	return o.data, ok
}

// --- environment -------------------------------------------------------------

type env struct {
	t       *testing.T
	pool    *pgxpool.Pool
	m       *Module
	mux     *http.ServeMux
	clock   *fakeClock
	storage *memStorage
	cfg     *config.Config
}

type envOpt func(*config.Config, *Options)

func withRules(r AbuseRules) envOpt { return func(_ *config.Config, o *Options) { o.Rules = &r } }
func withTranscoder(tr Transcoder) envOpt {
	return func(_ *config.Config, o *Options) { o.Transcoder = tr }
}

func newEnv(t *testing.T, opts ...envOpt) *env {
	t.Helper()
	pool := testdb.New(t)
	clock := newClock()
	storage := newMemStorage()
	cfg := &config.Config{
		UploadMaxMB: 500, UploadMaxMinutes: 20, UploadsPerDay: 10,
		StorageBaseMB: 2048, StorageMBPer1000Plays: 1024, StorageMaxMB: 51200,
		SiteActive:      true,
		PublicBaseURL:   testIssuer,
		MediaBaseURL:    testMediaURL,
		TokenSigningKey: base64.StdEncoding.EncodeToString(testSeed),
		TokenTTL:        20 * time.Minute,
		IPHashSalt:      "test-salt",
		FFmpegPath:      "ffmpeg",
	}
	// No test reads tags with ffmpeg unless it asks to (withTags).
	o := Options{Storage: storage, Now: clock.Now, TagReader: &fakeTagReader{}, Rules: &AbuseRules{MaxSimultaneousSessions: 2, MaxCreditedPlaysPerTrackPerDay: 3}}
	for _, f := range opts {
		f(cfg, &o)
	}
	// An insert-only River client: jobs are enqueued but nothing works them.
	rc, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	d := &app.Deps{Cfg: cfg, Pool: pool, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), River: rc}
	m, err := NewWithOptions(d, o)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	m.Routes(mux)
	return &env{t: t, pool: pool, m: m, mux: mux, clock: clock, storage: storage, cfg: cfg}
}

// do sends a request as who and returns the status and decoded JSON body.
func (e *env) do(who web.Identity, method, path string, body any) (int, map[string]any) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	req.RemoteAddr = "203.0.113.9:4000"
	req = req.WithContext(web.WithIdentity(req.Context(), who))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			e.t.Fatalf("%s %s: body is not JSON: %s", method, path, rec.Body.String())
		}
	}
	return rec.Code, out
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) scan(sql string, args []any, dest ...any) {
	e.t.Helper()
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(dest...); err != nil && err != pgx.ErrNoRows {
		e.t.Fatal(err)
	}
}

// --- fixtures ----------------------------------------------------------------

func (e *env) user() uuid.UUID {
	id := uuid.New()
	e.exec(`INSERT INTO users (id, email) VALUES ($1, $2)`, id, id.String()+"@example.test")
	return id
}

// member returns the identity of a new user with an active membership.
func (e *env) member() web.Identity {
	return web.Identity{UserID: e.user(), MemberActive: true}
}

// artist returns the identity of a new user with an artist profile.
func (e *env) artist() web.Identity {
	uid, aid := e.user(), uuid.New()
	e.exec(`INSERT INTO artists (id, user_id, slug, name) VALUES ($1, $2, $3, 'Test Artist')`, aid, uid, "a-"+aid.String())
	return web.Identity{UserID: uid, ArtistID: aid}
}

func (e *env) release(artist web.Identity) uuid.UUID {
	id := uuid.New()
	e.exec(`INSERT INTO releases (id, artist_id, title) VALUES ($1, $2, 'Test Release')`, id, artist.ArtistID)
	return id
}

func (e *env) track(artist web.Identity, status string) uuid.UUID {
	id := uuid.New()
	e.exec(`INSERT INTO tracks (id, artist_id, title, status) VALUES ($1, $2, 'Test Track', $3)`, id, artist.ArtistID, status)
	return id
}

// liveTrack is a converted track of the given length.
func (e *env) liveTrack(artist web.Identity, length time.Duration) uuid.UUID {
	id := e.track(artist, "live")
	e.exec(`UPDATE tracks SET hls_prefix = $2, preview_key = $3, enc_key = $4, duration_ms = $5, published_at = now() WHERE id = $1`,
		id, hlsPrefix(id), previewKey(id), make([]byte, 16), length.Milliseconds())
	return id
}

func (e *env) trackStatus(id uuid.UUID) string {
	var s string
	e.scan(`SELECT status FROM tracks WHERE id = $1`, []any{id}, &s)
	return s
}

type sessionRow struct {
	Listened, Credited int
	ArtistID           uuid.UUID
	IPHash             []byte
	Device             string
}

func (e *env) session(id string) sessionRow {
	var s sessionRow
	e.scan(`SELECT seconds_listened, credited_seconds, artist_id, ip_hash, device FROM play_sessions WHERE id = $1`,
		[]any{id}, &s.Listened, &s.Credited, &s.ArtistID, &s.IPHash, &s.Device)
	return s
}

func errCode(body map[string]any) string {
	e, _ := body["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}
