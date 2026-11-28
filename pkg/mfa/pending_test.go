package mfa_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/mfa"
)

func validPending() mfa.Pending {
	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)

	return mfa.Pending{
		CreatedAt:   now,
		ExpiresAt:   now.Add(mfa.PendingLifetime),
		FirstAt:     now,
		ID:          "psi-1",
		PersonID:    "prn-1",
		Method:      mfa.FirstPassword,
		SourceIP:    "192.0.2.1",
		UserAgent:   "agent",
		Failures:    0,
		EnrollsOnly: false,
	}
}

// TestPendingValidate sends hostile values to the allowlist of a pending
// sign-in, as if no store check ran after it.
func TestPendingValidate(t *testing.T) {
	t.Parallel()

	if err := validPending().Validate(); err != nil {
		t.Fatalf("a valid pending sign-in: %v", err)
	}

	cases := []struct {
		change func(p *mfa.Pending)
		name   string
	}{
		{name: "no ID prefix", change: func(p *mfa.Pending) { p.ID = "ses-1" }},
		{name: "ID with a slash", change: func(p *mfa.Pending) { p.ID = "psi-a/b" }},
		{name: "ID too long", change: func(p *mfa.Pending) { p.ID = "psi-" + strings.Repeat("a", mfa.MaxIDLength) }},
		{name: "ID with a control character", change: func(p *mfa.Pending) { p.ID = "psi-a\x00" }},
		{
			name:   "person too long",
			change: func(p *mfa.Pending) { p.PersonID = "prn-" + strings.Repeat("a", mfa.MaxIDLength) },
		},
		{name: "person with a quote", change: func(p *mfa.Pending) { p.PersonID = "prn-1'" }},
		{name: "source not UTF-8", change: func(p *mfa.Pending) { p.SourceIP = "\xff\xfe" }},
		{name: "user agent with a newline", change: func(p *mfa.Pending) { p.UserAgent = "a\r\nX: y" }},
		{name: "no person", change: func(p *mfa.Pending) { p.PersonID = "" }},
		{name: "person with a newline", change: func(p *mfa.Pending) { p.PersonID = "prn-1\n" }},
		{name: "person with a control character", change: func(p *mfa.Pending) { p.PersonID = "prn-1\x00" }},
		{name: "unknown method", change: func(p *mfa.Pending) { p.Method = "saml" }},
		{name: "empty method", change: func(p *mfa.Pending) { p.Method = "" }},
		{name: "source with a newline", change: func(p *mfa.Pending) { p.SourceIP = "192.0.2.1\nX: y" }},
		{name: "source too long", change: func(p *mfa.Pending) { p.SourceIP = strings.Repeat("1", 129) }},
		{name: "user agent with a control character", change: func(p *mfa.Pending) { p.UserAgent = "a\x00b" }},
		{name: "user agent not UTF-8", change: func(p *mfa.Pending) { p.UserAgent = "\xff\xfe" }},
		{name: "user agent too long", change: func(p *mfa.Pending) { p.UserAgent = strings.Repeat("a", 513) }},
		{name: "failures set", change: func(p *mfa.Pending) { p.Failures = 1 }},
		{
			// The expiry is one second after the zero time, so only the zero-time guard refuses it.
			name: "no creation time",
			change: func(p *mfa.Pending) {
				p.CreatedAt = time.Time{}
				p.ExpiresAt = time.Time{}.Add(time.Second)
			},
		},
		{name: "no first-method time", change: func(p *mfa.Pending) { p.FirstAt = time.Time{} }},
		{name: "expiry equals creation", change: func(p *mfa.Pending) { p.ExpiresAt = p.CreatedAt }},
		{name: "expiry before creation", change: func(p *mfa.Pending) { p.ExpiresAt = p.CreatedAt.Add(-time.Second) }},
		{
			name:   "lifetime too long",
			change: func(p *mfa.Pending) { p.ExpiresAt = p.CreatedAt.Add(mfa.PendingLifetime + time.Second) },
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			p := validPending()
			c.change(&p)

			if err := p.Validate(); !errors.Is(err, mfa.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
}
