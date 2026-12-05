package mfa_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/mfa"
)

func TestPendingValidate(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.November, 1, 9, 0, 0, 0, time.UTC)
	valid := mfa.Pending{
		ID:          "psi-1",
		PersonID:    "prn-1",
		Method:      mfa.FirstPassword,
		SourceIP:    "192.0.2.1",
		UserAgent:   "mfatest",
		CreatedAt:   now,
		FirstAt:     now,
		ExpiresAt:   now.Add(mfa.PendingLifetime),
		Failures:    0,
		EnrollsOnly: false,
	}

	cases := []struct {
		name string
		pend mfa.Pending
	}{
		{name: "no ID prefix", pend: pendingWith(valid, func(p *mfa.Pending) { p.ID = "no-prefix-1" })},
		{name: "ID with a slash", pend: pendingWith(valid, func(p *mfa.Pending) { p.ID = "psi-1/evil" })},
		{
			name: "ID too long",
			pend: pendingWith(valid, func(p *mfa.Pending) {
				p.ID = "psi-" + strings.Repeat("a", mfa.MaxPendingIDLength+1)
			}),
		},
		{name: "ID with a control character", pend: pendingWith(valid, func(p *mfa.Pending) { p.ID = "psi-1\x07" })},
		{name: "no person", pend: pendingWith(valid, func(p *mfa.Pending) { p.PersonID = "" })},
		{name: "person with a quote", pend: pendingWith(valid, func(p *mfa.Pending) { p.PersonID = "prn-1';--" })},
		{name: "unknown method", pend: pendingWith(valid, func(p *mfa.Pending) { p.Method = "magic" })},
		{name: "empty method", pend: pendingWith(valid, func(p *mfa.Pending) { p.Method = "" })},
		{
			name: "source too long",
			pend: pendingWith(valid, func(p *mfa.Pending) {
				p.SourceIP = strings.Repeat("a", mfa.MaxPendingSourceIPBytes+1)
			}),
		},
		{
			name: "source with a newline",
			pend: pendingWith(valid, func(p *mfa.Pending) { p.SourceIP = "192.0.2.1\nX: 1" }),
		},
		{
			name: "user agent too long",
			pend: pendingWith(valid, func(p *mfa.Pending) {
				p.UserAgent = strings.Repeat("a", mfa.MaxPendingUserAgentBytes+1)
			}),
		},
		{name: "source with U+202E", pend: pendingWith(valid, func(p *mfa.Pending) { p.SourceIP = "192.0.2.1\u202e" })},
		{name: "source with U+2028", pend: pendingWith(valid, func(p *mfa.Pending) { p.SourceIP = "192.0.2.1\u2028" })},
		{name: "source with U+0085", pend: pendingWith(valid, func(p *mfa.Pending) { p.SourceIP = "192.0.2.1\u0085" })},
		{name: "source with DEL", pend: pendingWith(valid, func(p *mfa.Pending) { p.SourceIP = "192.0.2.1\x7f" })},
		{name: "user agent with U+202E", pend: pendingWith(valid, func(p *mfa.Pending) { p.UserAgent = "ua\u202e" })},
		{name: "user agent with U+2028", pend: pendingWith(valid, func(p *mfa.Pending) { p.UserAgent = "ua\u2028" })},
		{name: "user agent with U+0085", pend: pendingWith(valid, func(p *mfa.Pending) { p.UserAgent = "ua\u0085" })},
		{name: "user agent with DEL", pend: pendingWith(valid, func(p *mfa.Pending) { p.UserAgent = "ua\x7f" })},
		{name: "user agent not UTF-8", pend: pendingWith(valid, func(p *mfa.Pending) { p.UserAgent = "ua\xff" })},
		{name: "failures set", pend: pendingWith(valid, func(p *mfa.Pending) { p.Failures = 1 })},
		{
			name: "no creation time",
			pend: pendingWith(valid, func(p *mfa.Pending) {
				p.CreatedAt = time.Time{}
				p.ExpiresAt = time.Time{}.Add(mfa.PendingLifetime)
			}),
		},
		{name: "no first-method time", pend: pendingWith(valid, func(p *mfa.Pending) { p.FirstAt = time.Time{} })},
		{
			name: "expiry not after creation",
			pend: pendingWith(valid, func(p *mfa.Pending) { p.ExpiresAt = p.CreatedAt }),
		},
		{
			name: "lifetime above the limit",
			pend: pendingWith(valid, func(p *mfa.Pending) {
				p.ExpiresAt = p.CreatedAt.Add(mfa.PendingLifetime + time.Millisecond)
			}),
		},
	}

	for i := range cases {
		c := cases[i]

		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			if err := c.pend.Validate(); !errors.Is(err, mfa.ErrInvalid) {
				t.Fatalf("%s: err = %v, want ErrInvalid", c.name, err)
			}
		})
	}

	t.Run("valid pending passes", func(t *testing.T) {
		t.Parallel()

		if err := valid.Validate(); err != nil {
			t.Fatalf("valid pending: err = %v, want nil", err)
		}
	})
}

func pendingWith(p mfa.Pending, change func(*mfa.Pending)) mfa.Pending {
	change(&p)

	return p
}
