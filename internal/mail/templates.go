package mail

import (
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/danotchuuy/radio/internal/config"
)

// Content is the body of a message in the site's standard layout. Compose
// renders it to plain text and simple HTML; use it for any new kind of email
// (receipts, payout notices) so they all share one look and footer.
type Content struct {
	To          string
	Subject     string
	Heading     string   // defaults to Subject
	Paragraphs  []string // plain text; escaped for HTML
	ActionLabel string   // optional button
	ActionURL   string
	Closing     []string // paragraphs after the button
}

// Compose renders c. The footer names the site, its legal entity and its
// support address, all from config.
func Compose(cfg *config.Config, c Content) Message {
	heading := c.Heading
	if heading == "" {
		heading = c.Subject
	}
	var footer []string
	if cfg.SupportEmail != "" {
		footer = append(footer, "Questions? Write to "+cfg.SupportEmail+".")
	}
	owner := cfg.SiteName
	if cfg.LegalEntityName != "" {
		owner += " · " + cfg.LegalEntityName
	}
	footer = append(footer, owner+" · "+cfg.PublicBaseURL)

	var t strings.Builder
	t.WriteString(heading + "\n\n")
	for _, p := range c.Paragraphs {
		t.WriteString(p + "\n\n")
	}
	if c.ActionURL != "" {
		if c.ActionLabel != "" {
			t.WriteString(c.ActionLabel + ":\n")
		}
		t.WriteString(c.ActionURL + "\n\n")
	}
	for _, p := range c.Closing {
		t.WriteString(p + "\n\n")
	}
	t.WriteString("--\n" + strings.Join(footer, "\n") + "\n")

	esc := html.EscapeString
	const pStyle = `style="margin:0 0 16px;line-height:1.5"`
	var h strings.Builder
	h.WriteString(`<!doctype html><html><body style="margin:0;padding:24px;font-family:-apple-system,Segoe UI,Helvetica,Arial,sans-serif;color:#1a1a1a;background:#ffffff">`)
	h.WriteString(`<div style="max-width:520px;margin:0 auto">`)
	fmt.Fprintf(&h, `<p style="margin:0 0 24px;font-weight:600">%s</p>`, esc(cfg.SiteName))
	fmt.Fprintf(&h, `<h1 style="margin:0 0 16px;font-size:20px">%s</h1>`, esc(heading))
	for _, p := range c.Paragraphs {
		fmt.Fprintf(&h, `<p %s>%s</p>`, pStyle, esc(p))
	}
	if c.ActionURL != "" {
		label := c.ActionLabel
		if label == "" {
			label = c.ActionURL
		}
		accent := cfg.BrandAccentColor
		if !isHexColor(accent) {
			accent = "#333333"
		}
		fmt.Fprintf(&h, `<p style="margin:24px 0"><a href="%s" style="display:inline-block;padding:12px 20px;border-radius:6px;background:%s;color:#ffffff;text-decoration:none;font-weight:600">%s</a></p>`,
			esc(c.ActionURL), accent, esc(label))
		fmt.Fprintf(&h, `<p style="margin:0 0 16px;line-height:1.5;font-size:13px;color:#555555">Or paste this address into your browser:<br>%s</p>`, esc(c.ActionURL))
	}
	for _, p := range c.Closing {
		fmt.Fprintf(&h, `<p %s>%s</p>`, pStyle, esc(p))
	}
	h.WriteString(`<hr style="border:none;border-top:1px solid #dddddd;margin:24px 0">`)
	for _, p := range footer {
		fmt.Fprintf(&h, `<p style="margin:0 0 4px;font-size:12px;color:#777777">%s</p>`, esc(p))
	}
	h.WriteString(`</div></body></html>`)

	return Message{To: c.To, Subject: c.Subject, Text: t.String(), HTML: h.String()}
}

func isHexColor(s string) bool {
	if len(s) != 4 && len(s) != 7 || s[0] != '#' {
		return false
	}
	for _, r := range s[1:] {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}

func minutes(d time.Duration) string {
	n := int(d.Round(time.Minute) / time.Minute)
	if n == 1 {
		return "1 minute"
	}
	return fmt.Sprintf("%d minutes", n)
}

const notYou = "If you did not ask for this, you can ignore this email. Nothing changes unless the link is opened."

// SignInLink is the one-time sign-in link email.
func SignInLink(cfg *config.Config, to, linkURL string, ttl time.Duration) Message {
	return Compose(cfg, Content{
		To:          to,
		Subject:     "Your sign-in link for " + cfg.SiteName,
		Heading:     "Sign in to " + cfg.SiteName,
		Paragraphs:  []string{"Use this link to sign in. It works once and expires in " + minutes(ttl) + "."},
		ActionLabel: "Sign in",
		ActionURL:   linkURL,
		Closing:     []string{notYou},
	})
}

// SignInCode is the sign-in email asked for from an app: a code to type into
// the app, and the usual link for signing in on the website instead.
func SignInCode(cfg *config.Config, to, code string, codeTTL time.Duration, linkURL string, linkTTL time.Duration) Message {
	return Compose(cfg, Content{
		To:      to,
		Subject: code + " is your sign-in code for " + cfg.SiteName,
		Heading: "Sign in to " + cfg.SiteName,
		Paragraphs: []string{
			"Enter this code in the app to sign in: " + code + ". It works once and expires in " + minutes(codeTTL) + ".",
			"Or use this link to sign in on the website. It expires in " + minutes(linkTTL) + ".",
		},
		ActionLabel: "Sign in on the website",
		ActionURL:   linkURL,
		Closing:     []string{notYou},
	})
}

// SignUpLink confirms the address someone chose for a new account that
// signs in with a provider (Google, Discord, Apple).
func SignUpLink(cfg *config.Config, to, providerName, linkURL string, ttl time.Duration) Message {
	return Compose(cfg, Content{
		To:      to,
		Subject: "Confirm your email address for " + cfg.SiteName,
		Heading: "Confirm your email address",
		Paragraphs: []string{
			"You are creating an account on " + cfg.SiteName + " that signs in with " + providerName + ", and you chose this address for it.",
			"Open this link in the same browser to finish. It works once and expires in " + minutes(ttl) + ".",
		},
		ActionLabel: "Confirm and create my account",
		ActionURL:   linkURL,
		Closing:     []string{"If you did not ask for this, ignore this email: no account is created."},
	})
}

// SignUpCode is SignUpLink for a sign-up started in an app: the app asks
// for the code, since a link would open outside it.
func SignUpCode(cfg *config.Config, to, providerName, code string, ttl time.Duration) Message {
	return Compose(cfg, Content{
		To:      to,
		Subject: code + " is your code to create your " + cfg.SiteName + " account",
		Heading: "Confirm your email address",
		Paragraphs: []string{
			"You are creating an account on " + cfg.SiteName + " that signs in with " + providerName + ", and you chose this address for it.",
			"Enter this code in the app to finish: " + code + ". It works once and expires in " + minutes(ttl) + ".",
		},
		Closing: []string{"If you did not ask for this, ignore this email: no account is created."},
	})
}

// EmailSignInOff tells someone who asked for a sign-in link that their
// account has email-link sign-in turned off.
func EmailSignInOff(cfg *config.Config, to, signInURL string) Message {
	return Compose(cfg, Content{
		To:      to,
		Subject: "Signing in to " + cfg.SiteName,
		Paragraphs: []string{
			"Someone asked for a sign-in link for this address, but sign-in by email link is turned off for your account.",
			"Sign in with one of the other methods linked to your account. You can turn email links back on from your account settings.",
		},
		ActionLabel: "Go to sign-in",
		ActionURL:   signInURL,
		Closing:     []string{"If this was not you, you can ignore this email."},
	})
}

// ConfirmAction is the link that marks a session freshly confirmed before a
// destructive action.
func ConfirmAction(cfg *config.Config, to, linkURL string, ttl time.Duration) Message {
	return Compose(cfg, Content{
		To:      to,
		Subject: "Confirm it's you on " + cfg.SiteName,
		Heading: "Confirm it's you",
		Paragraphs: []string{
			"You started an action on " + cfg.SiteName + " that needs a fresh confirmation, such as deleting something or changing your account email.",
			"Open this link to confirm. It works once and expires in " + minutes(ttl) + ".",
		},
		ActionLabel: "Confirm",
		ActionURL:   linkURL,
		Closing:     []string{"If you did not start this, do not open the link, and review the active sessions in your account settings."},
	})
}

// EmailChangeOld goes to the current address when an email change is asked for.
func EmailChangeOld(cfg *config.Config, to, newEmail, linkURL string, ttl time.Duration) Message {
	return Compose(cfg, Content{
		To:      to,
		Subject: "Approve your new email address on " + cfg.SiteName,
		Heading: "Approve the change of email address",
		Paragraphs: []string{
			"A request was made to change the email address of your " + cfg.SiteName + " account to " + newEmail + ".",
			"The change happens only after this link and the one sent to the new address have both been opened. This link expires in " + minutes(ttl) + ".",
		},
		ActionLabel: "Approve the change",
		ActionURL:   linkURL,
		Closing:     []string{"If you did not ask for this, do not open the link, and review the active sessions in your account settings."},
	})
}

// EmailChangeNew goes to the new address when an email change is asked for.
func EmailChangeNew(cfg *config.Config, to, linkURL string, ttl time.Duration) Message {
	return Compose(cfg, Content{
		To:      to,
		Subject: "Confirm your new email address on " + cfg.SiteName,
		Heading: "Confirm this email address",
		Paragraphs: []string{
			"A " + cfg.SiteName + " account asked to use this address from now on.",
			"The change happens only after this link and the one sent to the current address have both been opened. This link expires in " + minutes(ttl) + ".",
		},
		ActionLabel: "Confirm this address",
		ActionURL:   linkURL,
		Closing:     []string{notYou},
	})
}
