package service

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"gosync/internal/api/apperror"
	"gosync/internal/api/middleware"
	"gosync/internal/mail"
)

// How long emailed links and codes work (PROTOCOL.md §18.5, §18.6).
const (
	SignUpLinkTTL       = 24 * time.Hour
	ConfirmLinkTTL      = 24 * time.Hour
	SignInCodeTTL       = 10 * time.Minute
	SignInCodeAttempts  = 5
	signInCodeDigits    = 6
	emailSendTimeout    = 20 * time.Second
	strangerEmailBurst  = 3   // emails anyone can have sent to an address…
	strangerEmailPerMin = 0.1 // …then one every 10 minutes
	accountEmailBurst   = 10  // emails sent after a right password, per address…
	accountEmailPerMin  = 1   // …then one a minute
)

// Email writes and sends the server's emails (PROTOCOL.md §18.5). A nil
// *Email is a server without email.
type Email struct {
	sender    mail.Sender
	publicURL string // the web UI, without a trailing slash
	site      string // its host, naming the server in messages
	// strangers limits what anyone can have sent to an address: sign-up
	// links. accounts limits what is sent once the password is right:
	// sign-in codes and links to confirm an address.
	strangers middleware.Limiter
	accounts  middleware.Limiter
}

// NewEmail sends through sender, with links to the web UI at publicURL.
// limits keeps the per-address limits, shared by all instances.
func NewEmail(sender mail.Sender, publicURL string, limits middleware.Limits) *Email {
	publicURL = strings.TrimRight(publicURL, "/")
	site := publicURL
	if u, err := url.Parse(publicURL); err == nil && u.Host != "" {
		site = u.Host
	}
	return &Email{
		sender: sender, publicURL: publicURL, site: site,
		strangers: limits.Limiter("email-stranger", strangerEmailBurst, strangerEmailPerMin),
		accounts:  limits.Limiter("email-account", accountEmailBurst, accountEmailPerMin),
	}
}

// Enabled reports whether the server sends email.
func (e *Email) Enabled() bool { return e != nil }

// InviteLink is the web UI's page that accepts an invitation.
func (e *Email) InviteLink(token string) string { return e.publicURL + "/#/invite/" + token }

func (e *Email) confirmLink(token string) string { return e.publicURL + "/#/verify/" + token }

func (e *Email) send(ctx context.Context, m mail.Message) error {
	ctx, cancel := context.WithTimeout(ctx, emailSendTimeout)
	defer cancel()
	if err := e.sender.Send(ctx, m); err != nil {
		return apperror.Unavailable("couldn't send the email; try again later", err)
	}
	return nil
}

// allowStranger reports whether an address may get another email that
// anyone could have asked for. Over the limit, nothing is sent and the
// caller answers as if it had been, so the limit reveals nothing.
func (e *Email) allowStranger(ctx context.Context, address string) (bool, error) {
	ok, _, err := e.strangers.Allow(ctx, normalizeEmail(address))
	if err != nil {
		return false, apperror.Internal("failed to check the email limit", err)
	}
	if !ok {
		slog.WarnContext(ctx, "not sending: too many emails to this address", "kind", "stranger")
	}
	return ok, nil
}

// allowAccount is allowStranger for email sent after a right password:
// over the limit, the answer is 429.
func (e *Email) allowAccount(ctx context.Context, address string) error {
	ok, wait, err := e.accounts.Allow(ctx, normalizeEmail(address))
	if err != nil {
		return apperror.Internal("failed to check the email limit", err)
	}
	if !ok {
		return apperror.RateLimited(wait).WithDetail("scope", "email")
	}
	return nil
}

// days says how long d is in words: "7 days", "24 hours", "10 minutes".
func days(d time.Duration) string {
	plural := func(n int, unit string) string {
		if n == 1 {
			return "1 " + unit
		}
		return fmt.Sprintf("%d %ss", n, unit)
	}
	switch {
	case d >= 48*time.Hour && d%(24*time.Hour) == 0:
		return plural(int(d/(24*time.Hour)), "day")
	case d >= time.Hour:
		return plural(int(d/time.Hour), "hour")
	default:
		return plural(int(d/time.Minute), "minute")
	}
}

// SendInvitation emails an invitation an admin made. inviter is their
// name; empty when made with gosync-admin.
func (e *Email) SendInvitation(ctx context.Context, to, inviter, token string, valid time.Duration) error {
	intro := "You've been invited"
	if inviter != "" {
		intro = inviter + " invited you"
	}
	return e.send(ctx, mail.Message{
		To:      to,
		Subject: "You're invited to gosync",
		Body: fmt.Sprintf("%s to make an account on gosync at %s.\n\n"+
			"To choose your name and password, open this link within %s:\n%s\n\n"+
			"If you weren't expecting this, you can ignore this email.\n",
			intro, e.site, days(valid), e.InviteLink(token)),
	})
}

func (e *Email) sendSignUp(ctx context.Context, to, token string) error {
	return e.send(ctx, mail.Message{
		To:      to,
		Subject: "Finish signing up for gosync",
		Body: fmt.Sprintf("Someone, hopefully you, asked to sign up for gosync at %s with this address.\n\n"+
			"To choose your name and password, open this link within %s:\n%s\n\n"+
			"If it wasn't you, ignore this email: no account is made without the link.\n",
			e.site, days(SignUpLinkTTL), e.InviteLink(token)),
	})
}

func (e *Email) sendAlreadySignedUp(ctx context.Context, to string) error {
	return e.send(ctx, mail.Message{
		To:      to,
		Subject: "Signing up for gosync",
		Body: fmt.Sprintf("Someone, hopefully you, asked to sign up for gosync at %s with this address, "+
			"but it already has an account.\n\nSign in at %s\n\n"+
			"If it wasn't you, you can ignore this email.\n",
			e.site, e.publicURL),
	})
}

// sendConfirm emails a link that confirms an address: the account's own,
// or with changed set, a new one an admin gave the account.
func (e *Email) sendConfirm(ctx context.Context, to, token string, changed bool) error {
	body := fmt.Sprintf("To confirm this address for your gosync account at %s, open this link within %s:\n%s\n\n"+
		"You can sign in once it's confirmed. If you didn't try to sign in, you can ignore this email.\n",
		e.site, days(ConfirmLinkTTL), e.confirmLink(token))
	if changed {
		body = fmt.Sprintf("An admin changed the email address of your gosync account at %s to this one.\n\n"+
			"To start using it, open this link within %s:\n%s\n\n"+
			"Until then, sign in with your previous address. If you don't know about this, you can ignore this email.\n",
			e.site, days(ConfirmLinkTTL), e.confirmLink(token))
	}
	return e.send(ctx, mail.Message{To: to, Subject: "Confirm your email address for gosync", Body: body})
}

func (e *Email) sendCode(ctx context.Context, to, code string) error {
	return e.send(ctx, mail.Message{
		To:      to,
		Subject: "Your gosync sign-in code: " + code,
		Body: fmt.Sprintf("Your code for signing in to gosync at %s is:\n\n    %s\n\n"+
			"It works for %s. If you didn't just sign in, someone knows your password: "+
			"ask an admin to change it.\n",
			e.site, code, days(SignInCodeTTL)),
	})
}
