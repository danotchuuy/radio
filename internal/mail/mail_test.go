package mail

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/config"
	"github.com/danotchuuy/radio/internal/testdb"
)

const (
	testSiteName = "Test Site Name"
	testTopic    = "arn:aws:sns:us-east-1:123456789012:ses-events"
	testCertURL  = "https://sns.us-east-1.amazonaws.com/SimpleNotificationService-abc.pem"
)

func testConfig() *config.Config {
	return &config.Config{
		SiteName:         testSiteName,
		PublicBaseURL:    "https://site.example.test",
		SupportEmail:     "support@example.test",
		LegalEntityName:  "Example Entity",
		BrandAccentColor: "#123456",
		SESTopicARN:      testTopic,
	}
}

type snsEnv struct {
	t       *testing.T
	m       *Module
	rec     *Recorder
	srv     *httptest.Server
	key     *rsa.PrivateKey
	certPEM []byte
	mu      sync.Mutex
	fetched []string
}

func newSNSEnv(t *testing.T) *snsEnv {
	t.Helper()
	pool := testdb.New(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "sns.amazonaws.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	e := &snsEnv{t: t, rec: &Recorder{}, key: key,
		certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
	e.m = NewWithTransport(&app.Deps{Cfg: testConfig(), Pool: pool, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, e.rec)
	e.m.SetFetch(func(_ context.Context, u string) ([]byte, error) {
		e.mu.Lock()
		e.fetched = append(e.fetched, u)
		e.mu.Unlock()
		if u == testCertURL {
			return e.certPEM, nil
		}
		if strings.HasPrefix(u, "https://sns.us-east-1.amazonaws.com/?Action=ConfirmSubscription") {
			return []byte("<ok/>"), nil
		}
		return nil, errors.New("unexpected fetch: " + u)
	})
	mux := http.NewServeMux()
	e.m.Routes(mux)
	e.srv = httptest.NewServer(mux)
	t.Cleanup(e.srv.Close)
	return e
}

func (e *snsEnv) sign(s *snsMessage) {
	e.t.Helper()
	text, ok := s.signedText()
	if !ok {
		e.t.Fatal("unsignable type")
	}
	var sig []byte
	var err error
	if s.SignatureVersion == "2" {
		sum := sha256.Sum256([]byte(text))
		sig, err = rsa.SignPKCS1v15(rand.Reader, e.key, crypto.SHA256, sum[:])
	} else {
		sum := sha1.Sum([]byte(text))
		sig, err = rsa.SignPKCS1v15(rand.Reader, e.key, crypto.SHA1, sum[:])
	}
	if err != nil {
		e.t.Fatal(err)
	}
	s.Signature = base64.StdEncoding.EncodeToString(sig)
}

func (e *snsEnv) notification(id, sesJSON, version string) *snsMessage {
	s := &snsMessage{Type: "Notification", MessageID: id, TopicArn: testTopic, Message: sesJSON,
		Timestamp: "2026-12-21T00:00:00.000Z", SignatureVersion: version, SigningCertURL: testCertURL}
	e.sign(s)
	return s
}

func (e *snsEnv) post(s *snsMessage) int {
	e.t.Helper()
	b, _ := json.Marshal(s)
	resp, err := http.Post(e.srv.URL+"/api/ses/notifications", "text/plain; charset=UTF-8", bytes.NewReader(b))
	if err != nil {
		e.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func (e *snsEnv) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.m.d.Pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

const hardBounce = `{"notificationType":"Bounce","bounce":{"bounceType":"Permanent","bounceSubType":"General",
 "bouncedRecipients":[{"emailAddress":"Gone@Example.test","status":"5.1.1","diagnosticCode":"smtp; 550 user unknown"}]},
 "mail":{"messageId":"ses-1"}}`

func TestHardBounceSuppressesAndSendIsSkipped(t *testing.T) {
	e := newSNSEnv(t)
	ctx := context.Background()
	send := e.m.Sender()

	if err := send.Send(ctx, Message{To: "gone@example.test", Subject: "s", Text: "t"}); err != nil {
		t.Fatal(err)
	}
	if len(e.rec.Messages()) != 1 {
		t.Fatal("message not delivered before the bounce")
	}

	n := e.notification("sns-1", hardBounce, "1")
	if st := e.post(n); st != 200 {
		t.Fatalf("status %d", st)
	}
	if st := e.post(n); st != 200 { // redelivery
		t.Fatalf("redelivery status %d", st)
	}
	if got := e.count(`SELECT count(*) FROM email_events WHERE email = 'gone@example.test' AND kind = 'bounce' AND permanent AND message_id = 'sns-1'`); got != 1 {
		t.Fatalf("email_events rows: %d (not idempotent on MessageId?)", got)
	}
	if got := e.count(`SELECT count(*) FROM email_suppressions WHERE email = 'gone@example.test' AND reason = 'bounce'`); got != 1 {
		t.Fatalf("suppressions: %d", got)
	}

	err := send.Send(ctx, Message{To: "GONE@example.test", Subject: "s", Text: "t"})
	if !errors.Is(err, ErrSuppressed) {
		t.Fatalf("send to suppressed address: %v", err)
	}
	if len(e.rec.Messages()) != 1 {
		t.Fatal("suppressed address was mailed")
	}
	if err := send.Send(ctx, Message{To: "fine@example.test", Subject: "s", Text: "t"}); err != nil {
		t.Fatal(err)
	}
	// The certificate is cached after the first fetch.
	if len(e.fetched) != 1 {
		t.Fatalf("fetches: %v", e.fetched)
	}
}

func TestSoftBounceComplaintAndDelivery(t *testing.T) {
	e := newSNSEnv(t)
	soft := `{"notificationType":"Bounce","bounce":{"bounceType":"Transient","bounceSubType":"MailboxFull",
	 "bouncedRecipients":[{"emailAddress":"full@example.test"}]},"mail":{"messageId":"ses-2"}}`
	if st := e.post(e.notification("sns-2", soft, "2")); st != 200 {
		t.Fatalf("status %d", st)
	}
	if e.count(`SELECT count(*) FROM email_events WHERE email = 'full@example.test' AND NOT permanent`) != 1 ||
		e.count(`SELECT count(*) FROM email_suppressions`) != 0 {
		t.Fatal("a transient bounce must be recorded but not suppressed")
	}

	complaint := `{"eventType":"Complaint","complaint":{"complaintFeedbackType":"abuse",
	 "complainedRecipients":[{"emailAddress":"Angry Person <angry@example.test>"},{"emailAddress":"two@example.test"}]},"mail":{"messageId":"ses-3"}}`
	if st := e.post(e.notification("sns-3", complaint, "1")); st != 200 {
		t.Fatalf("status %d", st)
	}
	if e.count(`SELECT count(*) FROM email_events WHERE kind = 'complaint' AND message_id = 'sns-3'`) != 2 ||
		e.count(`SELECT count(*) FROM email_suppressions WHERE reason = 'complaint' AND email IN ('angry@example.test','two@example.test')`) != 2 {
		t.Fatal("complaint not recorded and suppressed for both recipients")
	}

	delivery := `{"notificationType":"Delivery","delivery":{"recipients":["ok@example.test"]},"mail":{"messageId":"ses-4"}}`
	if st := e.post(e.notification("sns-4", delivery, "1")); st != 200 {
		t.Fatalf("status %d", st)
	}
	if e.count(`SELECT count(*) FROM email_events WHERE kind = 'delivery' AND email = 'ok@example.test'`) != 1 ||
		e.count(`SELECT count(*) FROM email_suppressions WHERE email = 'ok@example.test'`) != 0 {
		t.Fatal("delivery")
	}

	// A signed message that is not an SES event is accepted and ignored.
	if st := e.post(e.notification("sns-5", "hello", "1")); st != 200 {
		t.Fatalf("status %d", st)
	}
}

func TestSNSRejections(t *testing.T) {
	e := newSNSEnv(t)
	check := func(name string, want int, s *snsMessage) {
		t.Helper()
		if st := e.post(s); st != want {
			t.Errorf("%s: status %d, want %d", name, st, want)
		}
	}

	tampered := e.notification("bad-1", hardBounce, "1")
	tampered.Message = strings.Replace(hardBounce, "Gone@", "victim@", 1)
	check("tampered message", 403, tampered)

	noSig := e.notification("bad-2", hardBounce, "1")
	noSig.Signature = ""
	check("missing signature", 403, noSig)

	garbage := e.notification("bad-3", hardBounce, "1")
	garbage.Signature = base64.StdEncoding.EncodeToString([]byte("not a signature"))
	check("garbage signature", 403, garbage)

	wrongVersion := e.notification("bad-4", hardBounce, "1")
	wrongVersion.SignatureVersion = "2" // signed with SHA1, claims SHA256
	check("wrong signature version", 403, wrongVersion)

	// Signed by someone else's key served from a host that is not SNS.
	for i, u := range []string{
		"https://evil.example.test/cert.pem",
		"http://sns.us-east-1.amazonaws.com/cert.pem",
		"https://sns.us-east-1.amazonaws.com.evil.example.test/cert.pem",
		"https://evil.example.test/sns.us-east-1.amazonaws.com/cert.pem",
		"https://user@sns.us-east-1.amazonaws.com/cert.pem",
		"https://sns.us-east-1.amazonaws.com:8443/cert.pem",
		"https://s3.amazonaws.com/bucket/cert.pem",
	} {
		s := e.notification("bad-host-"+string(rune('a'+i)), hardBounce, "1")
		s.SigningCertURL = u
		check("cert url "+u, 403, s)
	}

	otherTopic := &snsMessage{Type: "Notification", MessageID: "bad-5", TopicArn: testTopic + "-other", Message: hardBounce,
		Timestamp: "2026-12-21T00:00:00.000Z", SignatureVersion: "1", SigningCertURL: testCertURL}
	e.sign(otherTopic) // validly signed, but for a topic we do not accept
	check("other topic", 403, otherTopic)

	resp, err := http.Post(e.srv.URL+"/api/ses/notifications", "text/plain", strings.NewReader("not json"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("malformed body: %d", resp.StatusCode)
	}

	if e.count(`SELECT count(*) FROM email_events`) != 0 || e.count(`SELECT count(*) FROM email_suppressions`) != 0 {
		t.Fatal("a rejected message changed the database")
	}
	for _, u := range e.fetched {
		if u != testCertURL {
			t.Errorf("fetched %s", u)
		}
	}

	e.m.d.Cfg.SESTopicARN = ""
	check("endpoint off without a topic", 404, e.notification("bad-6", hardBounce, "1"))
}

func TestSubscriptionConfirmation(t *testing.T) {
	e := newSNSEnv(t)
	mk := func(id, subscribeURL string) *snsMessage {
		s := &snsMessage{Type: "SubscriptionConfirmation", MessageID: id, TopicArn: testTopic, Token: "tok",
			Message: "You have chosen to subscribe", SubscribeURL: subscribeURL,
			Timestamp: "2026-12-21T00:00:00.000Z", SignatureVersion: "1", SigningCertURL: testCertURL}
		e.sign(s)
		return s
	}
	good := "https://sns.us-east-1.amazonaws.com/?Action=ConfirmSubscription&TopicArn=x&Token=tok"
	if st := e.post(mk("sub-1", good)); st != 200 {
		t.Fatalf("status %d", st)
	}
	if e.fetched[len(e.fetched)-1] != good {
		t.Fatalf("SubscribeURL not fetched: %v", e.fetched)
	}
	before := len(e.fetched)
	if st := e.post(mk("sub-2", "https://evil.example.test/?Action=ConfirmSubscription")); st != 403 {
		t.Fatalf("off-host SubscribeURL: status %d", st)
	}
	if len(e.fetched) != before {
		t.Fatal("off-host SubscribeURL was fetched")
	}
}

func TestExpiredSigningCertificateRejected(t *testing.T) {
	e := newSNSEnv(t)
	e.m.now = func() time.Time { return time.Now().Add(48 * time.Hour) }
	if st := e.post(e.notification("exp-1", hardBounce, "1")); st != 403 {
		t.Fatalf("status %d", st)
	}
}

func TestTransportSelection(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	msg := Message{To: "a@example.test", Subject: "s", Text: "t"}

	cfg := testConfig()
	m, err := New(&app.Deps{Cfg: cfg, Pool: pool})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Sender().Send(ctx, msg); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("no SES outside DevMode: %v", err)
	}

	cfg = testConfig()
	cfg.DevMode = true
	var logged bytes.Buffer
	m, err = New(&app.Deps{Cfg: cfg, Pool: pool, Log: slog.New(slog.NewTextHandler(&logged, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Sender().Send(ctx, msg); err != nil || !strings.Contains(logged.String(), "a@example.test") {
		t.Fatalf("dev sender: %v %q", err, logged.String())
	}

	cfg = testConfig()
	cfg.SESRegion, cfg.SESAccessKeyID, cfg.SESSecretAccessKey, cfg.EmailFrom = "us-east-1", "AKIA", "secret", "no-reply@example.test"
	m, err = New(&app.Deps{Cfg: cfg, Pool: pool})
	if err != nil {
		t.Fatal(err)
	}
	s, ok := m.transport.(*sesSender)
	if !ok {
		t.Fatalf("transport %T", m.transport)
	}
	if s.from != `"`+testSiteName+`" <no-reply@example.test>` {
		t.Fatalf("from: %s", s.from)
	}
	cfg.EmailFrom = "not an address"
	if _, err := New(&app.Deps{Cfg: cfg, Pool: pool}); err == nil {
		t.Fatal("bad EMAIL_FROM accepted")
	}
}

func TestTemplates(t *testing.T) {
	cfg := testConfig()
	link := "https://site.example.test/auth/link?token=abc_DEF-123"
	for name, m := range map[string]Message{
		"sign-in":   SignInLink(cfg, "to@example.test", link, 15*time.Minute),
		"confirm":   ConfirmAction(cfg, "to@example.test", link, 15*time.Minute),
		"old":       EmailChangeOld(cfg, "to@example.test", "new@example.test", link, 15*time.Minute),
		"new":       EmailChangeNew(cfg, "to@example.test", link, 15*time.Minute),
		"email-off": EmailSignInOff(cfg, "to@example.test", link),
	} {
		if m.To != "to@example.test" || m.Subject == "" {
			t.Errorf("%s: to/subject %q %q", name, m.To, m.Subject)
		}
		for part, body := range map[string]string{"text": m.Text, "html": m.HTML} {
			for _, want := range []string{link, testSiteName, "Example Entity", "support@example.test"} {
				if !strings.Contains(body, want) {
					t.Errorf("%s %s: missing %q", name, part, want)
				}
			}
		}
		if !strings.Contains(m.Subject, testSiteName) {
			t.Errorf("%s: subject does not name the site: %q", name, m.Subject)
		}
	}
	if m := SignInLink(cfg, "x@example.test", link, 15*time.Minute); !strings.Contains(m.Text, "15 minutes") {
		t.Error("ttl not stated")
	}
	if m := EmailChangeOld(cfg, "x@example.test", "new@example.test", link, time.Minute); !strings.Contains(m.Text, "new@example.test") {
		t.Error("new address not named to the old one")
	}
	m := Compose(cfg, Content{To: "x@example.test", Subject: "<b>S</b>", Paragraphs: []string{`a <script>alert(1)</script> & b`}})
	if strings.Contains(m.HTML, "<script>") || !strings.Contains(m.HTML, "&lt;script&gt;") || !strings.Contains(m.Text, "<script>") {
		t.Error("HTML part is not escaped")
	}
}

func TestRecorder(t *testing.T) {
	r := &Recorder{}
	ctx := context.Background()
	r.Send(ctx, Message{To: "a@example.test", Subject: "1"})
	r.Send(ctx, Message{To: "b@example.test", Subject: "2"})
	r.Send(ctx, Message{To: "A@example.test", Subject: "3"})
	if m, ok := r.Last("a@example.test"); !ok || m.Subject != "3" || len(r.To("a@example.test")) != 2 || len(r.Messages()) != 3 {
		t.Fatal("recorder lookup")
	}
	r.Err = errors.New("down")
	if r.Send(ctx, Message{To: "c@example.test"}) == nil {
		t.Fatal("Err not returned")
	}
	r.Reset()
	if len(r.Messages()) != 0 {
		t.Fatal("reset")
	}
}
