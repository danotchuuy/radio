package media

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"flag"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

var updateVector = flag.Bool("update-vector", false, "rewrite edge/test/token-vector.json from the Go signer")

const vectorPath = "../../edge/test/token-vector.json"

// tokenVector is the file the edge Worker's tests read: a token signed by this
// package with the test-only key, which the Worker must accept.
type tokenVector struct {
	Comment         string `json:"comment"`
	SeedBase64      string `json:"seedBase64"`
	PublicKeyBase64 string `json:"publicKeyBase64"`
	Issuer          string `json:"issuer"`
	Claims          Claims `json:"claims"`
	Token           string `json:"token"`
}

func buildVector(t *testing.T) tokenVector {
	t.Helper()
	s, err := newSigner(base64.StdEncoding.EncodeToString(testSeed), testIssuer, 20*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	claims := Claims{
		Issuer:    testIssuer,
		Subject:   "11111111-1111-4111-8111-111111111111",
		SessionID: "22222222-2222-4222-8222-222222222222",
		TrackID:   "33333333-3333-4333-8333-333333333333",
		ExpiresAt: 4102444800, // 2100-01-01T00:00:00Z
		IssuedAt:  1767225600, // 2026-01-01T00:00:00Z
	}
	return tokenVector{
		Comment:         "TEST ONLY. Fixed Ed25519 keypair (seed bytes 0x00..0x1f) and a token signed by internal/media. Regenerate: go test ./internal/media -run TestTokenVector -update-vector",
		SeedBase64:      base64.StdEncoding.EncodeToString(testSeed),
		PublicKeyBase64: base64.StdEncoding.EncodeToString(s.publicKey()),
		Issuer:          testIssuer,
		Claims:          claims,
		Token:           s.sign(claims),
	}
}

// Ed25519 signatures are deterministic, so the committed vector must equal
// what the signer produces today. If this fails, the token format changed and
// the Worker has to change with it.
func TestTokenVector(t *testing.T) {
	want := buildVector(t)
	if *updateVector {
		b, _ := json.MarshalIndent(want, "", "  ")
		if err := os.WriteFile(vectorPath, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(vectorPath)
	if err != nil {
		t.Fatalf("read vector (run with -update-vector to create it): %v", err)
	}
	var got tokenVector
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("edge/test/token-vector.json is out of date:\n got %+v\nwant %+v", got, want)
	}

	// Known answers, so a change to both sides at once is still noticed.
	if got.PublicKeyBase64 != "A6EHv/POEL4dcN0Y50vAmWfk1jCbpQ1fHdyGZBJVMbg=" {
		t.Errorf("public key = %s", got.PublicKeyBase64)
	}
	if !strings.HasPrefix(got.Token, "eyJhbGciOiJFZERTQSIsInR5cCI6IkpXVCJ9.") {
		t.Errorf("unexpected header in %s", got.Token)
	}
	pub, _ := base64.StdEncoding.DecodeString(got.PublicKeyBase64)
	c, err := VerifyToken(got.Token, pub, testIssuer, time.Unix(1800000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if c != want.Claims {
		t.Errorf("claims = %+v", c)
	}
}

func TestTokenRoundTrip(t *testing.T) {
	s, err := newSigner(base64.StdEncoding.EncodeToString(testSeed), testIssuer, 20*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	user, sess, track := uuid.New(), uuid.New(), uuid.New()
	now := time.Date(2026, 5, 1, 10, 0, 0, 500, time.UTC)
	tok, exp := s.issue(user, sess, track, now)
	if want := now.Add(20 * time.Minute).Truncate(time.Second); !exp.Equal(want) {
		t.Errorf("expires = %v, want %v", exp, want)
	}

	c, err := VerifyToken(tok, s.publicKey(), testIssuer, now.Add(19*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	want := Claims{Issuer: testIssuer, Subject: user.String(), SessionID: sess.String(), TrackID: track.String(),
		ExpiresAt: exp.Unix(), IssuedAt: now.Unix()}
	if c != want {
		t.Errorf("claims = %+v, want %+v", c, want)
	}

	// The payload carries exactly the documented claims.
	payload, _ := base64.RawURLEncoding.DecodeString(strings.Split(tok, ".")[1])
	var raw map[string]any
	if err := json.Unmarshal(payload, &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"iss", "sub", "sid", "trk", "exp", "iat"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("claim %s missing", k)
		}
	}
	if len(raw) != 6 {
		t.Errorf("unexpected claims: %v", raw)
	}

	t.Run("expired", func(t *testing.T) {
		if _, err := VerifyToken(tok, s.publicKey(), testIssuer, exp); err == nil {
			t.Error("accepted at its expiry time")
		}
	})
	t.Run("wrong issuer", func(t *testing.T) {
		if _, err := VerifyToken(tok, s.publicKey(), "https://elsewhere.test", now); err == nil {
			t.Error("accepted for another issuer")
		}
	})
	t.Run("wrong key", func(t *testing.T) {
		other, _, _ := ed25519.GenerateKey(nil)
		if _, err := VerifyToken(tok, other, testIssuer, now); err == nil {
			t.Error("accepted under another key")
		}
	})
	t.Run("tampered payload", func(t *testing.T) {
		parts := strings.Split(tok, ".")
		forged := want
		forged.TrackID = uuid.NewString()
		b, _ := json.Marshal(forged)
		parts[1] = base64.RawURLEncoding.EncodeToString(b)
		if _, err := VerifyToken(strings.Join(parts, "."), s.publicKey(), testIssuer, now); err == nil {
			t.Error("accepted a changed payload")
		}
	})
	t.Run("alg none", func(t *testing.T) {
		parts := strings.Split(tok, ".")
		parts[0] = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
		if _, err := VerifyToken(strings.Join(parts, "."), s.publicKey(), testIssuer, now); err == nil {
			t.Error("accepted alg none")
		}
	})
}

func TestSignerRejectsBadKeys(t *testing.T) {
	for _, k := range []string{"", "not base64!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		if _, err := newSigner(k, testIssuer, time.Minute); err == nil {
			t.Errorf("accepted key %q", k)
		}
	}
	// URL-safe and unpadded encodings of a valid seed are accepted.
	if _, err := newSigner(base64.RawURLEncoding.EncodeToString(testSeed), testIssuer, time.Minute); err != nil {
		t.Error(err)
	}
}

func TestPublicKeyBase64(t *testing.T) {
	e := newEnv(t)
	if got := e.m.PublicKeyBase64(); got != "A6EHv/POEL4dcN0Y50vAmWfk1jCbpQ1fHdyGZBJVMbg=" {
		t.Errorf("PublicKeyBase64 = %s", got)
	}
}
