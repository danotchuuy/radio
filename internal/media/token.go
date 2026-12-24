package media

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Claims is the payload of a playback token. The edge Worker checks iss, exp
// and that trk matches the track in the request path.
type Claims struct {
	Issuer    string `json:"iss"`
	Subject   string `json:"sub"` // user id
	SessionID string `json:"sid"` // play session id
	TrackID   string `json:"trk"`
	ExpiresAt int64  `json:"exp"` // seconds since the Unix epoch
	IssuedAt  int64  `json:"iat"`
	// Scope is "seg" on a segment token: it opens only segments, and only
	// from the URL (`?st=`), for players that cannot send a header there
	// (AVPlayer). Empty on play tokens.
	Scope string `json:"scp,omitempty"`
}

const segmentScope = "seg"

// The protected header never varies, so it is encoded once.
// {"alg":"EdDSA","typ":"JWT"}
var tokenHeader = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"EdDSA","typ":"JWT"}`))

var errBadToken = errors.New("media: invalid playback token")

// signer issues compact Ed25519 JWS tokens (RFC 7515 with RFC 8037 EdDSA).
type signer struct {
	key ed25519.PrivateKey
	iss string
	ttl time.Duration
}

// newSigner takes the base64 (standard or URL alphabet, padded or not) 32-byte
// Ed25519 seed from TOKEN_SIGNING_KEY.
func newSigner(seedB64, issuer string, ttl time.Duration) (*signer, error) {
	seed, err := decodeBase64Any(strings.TrimSpace(seedB64))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("media: TOKEN_SIGNING_KEY must be a base64 Ed25519 seed of %d bytes", ed25519.SeedSize)
	}
	if ttl <= 0 {
		return nil, errors.New("media: TOKEN_TTL must be positive")
	}
	return &signer{key: ed25519.NewKeyFromSeed(seed), iss: issuer, ttl: ttl}, nil
}

func decodeBase64Any(s string) ([]byte, error) {
	s = strings.TrimRight(s, "=")
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(s)
}

func (s *signer) publicKey() ed25519.PublicKey { return s.key.Public().(ed25519.PublicKey) }

// issue signs a token for one play session, valid from now for the TTL.
func (s *signer) issue(userID, sessionID, trackID uuid.UUID, now time.Time) (token string, expires time.Time) {
	expires = now.Add(s.ttl).Truncate(time.Second)
	return s.sign(Claims{
		Issuer:    s.iss,
		Subject:   userID.String(),
		SessionID: sessionID.String(),
		TrackID:   trackID.String(),
		ExpiresAt: expires.Unix(),
		IssuedAt:  now.Unix(),
	}), expires
}

// issueSegment signs the matching segment token: same session, track and
// expiry, scope "seg".
func (s *signer) issueSegment(userID, sessionID, trackID uuid.UUID, now time.Time) string {
	return s.sign(Claims{
		Issuer:    s.iss,
		Subject:   userID.String(),
		SessionID: sessionID.String(),
		TrackID:   trackID.String(),
		ExpiresAt: now.Add(s.ttl).Truncate(time.Second).Unix(),
		IssuedAt:  now.Unix(),
		Scope:     segmentScope,
	})
}

func (s *signer) sign(c Claims) string {
	payload, err := json.Marshal(c)
	if err != nil { // a struct of strings and integers cannot fail to marshal
		panic(err)
	}
	signingInput := tokenHeader + "." + base64.RawURLEncoding.EncodeToString(payload)
	sig := ed25519.Sign(s.key, []byte(signingInput))
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// VerifyToken checks the signature, algorithm, issuer and expiry of a playback
// token. The application itself never needs to verify tokens (the edge Worker
// does); this exists for tests and tooling and mirrors the Worker's checks.
func VerifyToken(token string, pub ed25519.PublicKey, issuer string, now time.Time) (Claims, error) {
	var c Claims
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return c, errBadToken
	}
	hdr, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return c, errBadToken
	}
	var h struct {
		Alg string `json:"alg"`
	}
	if json.Unmarshal(hdr, &h) != nil || h.Alg != "EdDSA" {
		return c, errBadToken
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !ed25519.Verify(pub, []byte(parts[0]+"."+parts[1]), sig) {
		return c, errBadToken
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(payload, &c) != nil {
		return c, errBadToken
	}
	if c.Issuer != issuer || now.Unix() >= c.ExpiresAt {
		return c, errBadToken
	}
	return c, nil
}
