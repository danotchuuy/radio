package mail

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec // SNS SignatureVersion 1 is SHA1 by definition
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/danotchuuy/radio/internal/mail/store"
	"github.com/danotchuuy/radio/internal/web"
)

// FetchFunc GETs an https URL and returns the body.
type FetchFunc func(ctx context.Context, url string) ([]byte, error)

var fetchClient = &http.Client{
	Timeout: 10 * time.Second,
	// A redirect could lead off the checked SNS host.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func httpFetch(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := fetchClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mail: GET %s: status %d", req.URL.Host, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

type snsMessage struct {
	Type             string `json:"Type"`
	MessageID        string `json:"MessageId"`
	TopicArn         string `json:"TopicArn"`
	Subject          string `json:"Subject"`
	Message          string `json:"Message"`
	Timestamp        string `json:"Timestamp"`
	SignatureVersion string `json:"SignatureVersion"`
	Signature        string `json:"Signature"`
	SigningCertURL   string `json:"SigningCertURL"`
	SubscribeURL     string `json:"SubscribeURL"`
	Token            string `json:"Token"`
}

// SNS endpoints: sns.<region>.amazonaws.com (and .com.cn).
var snsHostRE = regexp.MustCompile(`^sns\.[a-z0-9-]+\.amazonaws\.com(\.cn)?$`)

func snsURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || !snsHostRE.MatchString(u.Host) {
		return nil, false
	}
	return u, true
}

// signedText builds the string SNS signs: the listed fields as
// "Name\nValue\n" in this fixed order.
func (s *snsMessage) signedText() (string, bool) {
	var b strings.Builder
	add := func(k, v string) { b.WriteString(k + "\n" + v + "\n") }
	switch s.Type {
	case "Notification":
		add("Message", s.Message)
		add("MessageId", s.MessageID)
		if s.Subject != "" {
			add("Subject", s.Subject)
		}
		add("Timestamp", s.Timestamp)
		add("TopicArn", s.TopicArn)
		add("Type", s.Type)
	case "SubscriptionConfirmation", "UnsubscribeConfirmation":
		add("Message", s.Message)
		add("MessageId", s.MessageID)
		add("SubscribeURL", s.SubscribeURL)
		add("Timestamp", s.Timestamp)
		add("Token", s.Token)
		add("TopicArn", s.TopicArn)
		add("Type", s.Type)
	default:
		return "", false
	}
	return b.String(), true
}

type cachedCert struct {
	key     *rsa.PublicKey
	expires time.Time
}

func (m *Module) signingKey(ctx context.Context, certURL string) (*rsa.PublicKey, error) {
	u, ok := snsURL(certURL)
	if !ok || !strings.HasSuffix(u.Path, ".pem") {
		return nil, errors.New("signing certificate is not on an SNS host")
	}
	now := m.now()
	m.certMu.Lock()
	c, hit := m.certCache[certURL]
	m.certMu.Unlock()
	if hit && now.Before(c.expires) {
		return c.key, nil
	}
	raw, err := m.fetch(ctx, certURL)
	if err != nil {
		return nil, fmt.Errorf("fetch signing certificate: %w", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("signing certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse signing certificate: %w", err)
	}
	if now.Before(cert.NotBefore) || now.After(cert.NotAfter) {
		return nil, errors.New("signing certificate is outside its validity period")
	}
	key, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("signing certificate does not hold an RSA key")
	}
	exp := now.Add(24 * time.Hour)
	if cert.NotAfter.Before(exp) {
		exp = cert.NotAfter
	}
	m.certMu.Lock()
	if len(m.certCache) > 16 {
		clear(m.certCache)
	}
	m.certCache[certURL] = cachedCert{key: key, expires: exp}
	m.certMu.Unlock()
	return key, nil
}

func (m *Module) verifySNS(ctx context.Context, s *snsMessage) error {
	text, ok := s.signedText()
	if !ok {
		return errors.New("unknown message type")
	}
	sig, err := base64.StdEncoding.DecodeString(s.Signature)
	if err != nil || len(sig) == 0 {
		return errors.New("signature is not base64")
	}
	key, err := m.signingKey(ctx, s.SigningCertURL)
	if err != nil {
		return err
	}
	switch s.SignatureVersion {
	case "1":
		sum := sha1.Sum([]byte(text)) //nolint:gosec
		return rsa.VerifyPKCS1v15(key, crypto.SHA1, sum[:], sig)
	case "2":
		sum := sha256.Sum256([]byte(text))
		return rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig)
	}
	return errors.New("unknown signature version")
}

func (m *Module) handleSNS(w http.ResponseWriter, r *http.Request) {
	topic := m.d.Cfg.SESTopicARN
	if topic == "" {
		web.WriteError(w, web.ErrNotFound)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 512<<10))
	var s snsMessage
	if err != nil || json.Unmarshal(body, &s) != nil || s.MessageID == "" {
		web.WriteError(w, web.Err(http.StatusBadRequest, "bad_request", "The request body is not valid."))
		return
	}
	// The topic is part of the signed text, so checking it first is safe and
	// avoids fetching a certificate for a stranger's topic.
	if s.TopicArn != topic {
		web.WriteError(w, web.ErrForbidden)
		return
	}
	if err := m.verifySNS(r.Context(), &s); err != nil {
		m.log.WarnContext(r.Context(), "mail: rejected SNS message", "err", err)
		web.WriteError(w, web.ErrForbidden)
		return
	}
	switch s.Type {
	case "SubscriptionConfirmation":
		u, ok := snsURL(s.SubscribeURL)
		if !ok {
			web.WriteError(w, web.ErrForbidden)
			return
		}
		if _, err := m.fetch(r.Context(), u.String()); err != nil {
			m.log.ErrorContext(r.Context(), "mail: confirm SNS subscription", "err", err)
			web.WriteError(w, err)
			return
		}
		m.log.InfoContext(r.Context(), "mail: SNS subscription confirmed", "topic", s.TopicArn)
	case "Notification":
		if err := m.recordNotification(r.Context(), &s); err != nil {
			m.log.ErrorContext(r.Context(), "mail: record SNS notification", "err", err)
			web.WriteError(w, err)
			return
		}
	}
	web.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// sesEvent covers both SES formats: identity notifications (notificationType)
// and configuration-set event publishing (eventType).
type sesEvent struct {
	NotificationType string `json:"notificationType"`
	EventType        string `json:"eventType"`
	Mail             struct {
		MessageID string `json:"messageId"`
	} `json:"mail"`
	Bounce *struct {
		BounceType        string `json:"bounceType"`
		BounceSubType     string `json:"bounceSubType"`
		BouncedRecipients []struct {
			EmailAddress   string `json:"emailAddress"`
			Status         string `json:"status"`
			DiagnosticCode string `json:"diagnosticCode"`
		} `json:"bouncedRecipients"`
	} `json:"bounce"`
	Complaint *struct {
		ComplaintFeedbackType string `json:"complaintFeedbackType"`
		ComplainedRecipients  []struct {
			EmailAddress string `json:"emailAddress"`
		} `json:"complainedRecipients"`
	} `json:"complaint"`
	Delivery *struct {
		Recipients []string `json:"recipients"`
	} `json:"delivery"`
}

// bareAddress strips a display name ("Name <a@b>") if SES reports one.
func bareAddress(s string) string {
	s = strings.TrimSpace(s)
	if i, j := strings.LastIndexByte(s, '<'), strings.LastIndexByte(s, '>'); i >= 0 && j > i {
		s = s[i+1 : j]
	}
	return strings.ToLower(strings.TrimSpace(s))
}

// recordNotification stores one row per recipient and suppresses addresses
// that hard-bounced or complained. A redelivered SNS message (same MessageId)
// changes nothing.
func (m *Module) recordNotification(ctx context.Context, s *snsMessage) error {
	var ev sesEvent
	if err := json.Unmarshal([]byte(s.Message), &ev); err != nil {
		return nil // not an SES event (e.g. a test message published to the topic)
	}
	kind := strings.ToLower(ev.NotificationType)
	if kind == "" {
		kind = strings.ToLower(ev.EventType)
	}
	type row struct {
		email     string
		permanent bool
		suppress  string
		details   map[string]any
	}
	var rows []row
	switch {
	case kind == "bounce" && ev.Bounce != nil:
		permanent := ev.Bounce.BounceType == "Permanent"
		for _, rc := range ev.Bounce.BouncedRecipients {
			rw := row{email: bareAddress(rc.EmailAddress), permanent: permanent, details: map[string]any{
				"bounceType": ev.Bounce.BounceType, "bounceSubType": ev.Bounce.BounceSubType,
				"status": rc.Status, "diagnosticCode": rc.DiagnosticCode, "sesMessageId": ev.Mail.MessageID,
			}}
			if permanent {
				rw.suppress = "bounce"
			}
			rows = append(rows, rw)
		}
	case kind == "complaint" && ev.Complaint != nil:
		for _, rc := range ev.Complaint.ComplainedRecipients {
			rows = append(rows, row{email: bareAddress(rc.EmailAddress), permanent: true, suppress: "complaint", details: map[string]any{
				"feedbackType": ev.Complaint.ComplaintFeedbackType, "sesMessageId": ev.Mail.MessageID,
			}})
		}
	case kind == "delivery" && ev.Delivery != nil:
		for _, rc := range ev.Delivery.Recipients {
			rows = append(rows, row{email: bareAddress(rc), details: map[string]any{"sesMessageId": ev.Mail.MessageID}})
		}
	}
	if len(rows) == 0 {
		return nil
	}

	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	if err := q.LockNotification(ctx, s.MessageID); err != nil {
		return err
	}
	seen, err := q.NotificationSeen(ctx, s.MessageID)
	if err != nil {
		return err
	}
	if seen {
		return nil
	}
	for _, rw := range rows {
		if rw.email == "" {
			continue
		}
		details, err := json.Marshal(rw.details)
		if err != nil {
			return err
		}
		err = q.InsertEmailEvent(ctx, store.InsertEmailEventParams{
			Email: rw.email, Kind: kind, Permanent: rw.permanent, MessageID: s.MessageID, Details: details,
		})
		if err != nil {
			return err
		}
		if rw.suppress != "" {
			err = q.InsertSuppression(ctx, store.InsertSuppressionParams{Email: rw.email, Reason: rw.suppress, Details: details})
			if err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}
