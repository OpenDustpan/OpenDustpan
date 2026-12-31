package sessionkeysvc_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestSealer is the hostile table of the sealer: each row sends one input
// straight to the open or the seal, as if every other layer had failed.
func TestSealer(t *testing.T) {
	t.Parallel()

	type row struct {
		// raw makes the hostile value from a good access value v.
		raw  func(t *testing.T, h sessionkeytest.RingHarness, v string) string
		want error
	}

	body := func(v string) string { return v[strings.LastIndex(v, ".")+1:] }

	rows := map[string]row{
		// Boundary.
		"4097 bytes": {raw: func(_ *testing.T, _ sessionkeytest.RingHarness, v string) string {
			return v + strings.Repeat("A", session.MaxCookieValue+1-len(v))
		}, want: session.ErrCookieMalformed},
		"format v2": {raw: func(_ *testing.T, _ sessionkeytest.RingHarness, v string) string {
			return "v2" + strings.TrimPrefix(v, "v1")
		}, want: session.ErrCookieMalformed},
		"key ID sk-AAAA": {raw: func(_ *testing.T, _ sessionkeytest.RingHarness, v string) string {
			return "v1.sk-AAAA." + body(v)
		}, want: session.ErrCookieMalformed},
		"bad base64": {raw: func(_ *testing.T, _ sessionkeytest.RingHarness, v string) string {
			return v[:len(v)-3] + "+/="
		}, want: session.ErrCookieMalformed},
		// Encode or contain.
		"value of another kind": {raw: func(t *testing.T, h sessionkeytest.RingHarness, _ string) string {
			t.Helper()
			v, err := h.Ring.Sealer().SealRefresh(t.Context(), session.RefreshClaims{
				Claims: access(h.Clock.Now()).Claims, KeyID: "",
			})
			ok(t, err)

			return v
		}, want: session.ErrCookieOpen},
		"another key ID in the text": {raw: func(t *testing.T, h sessionkeytest.RingHarness, v string) string {
			t.Helper()

			return "v1." + h.Rotate(t, false) + "." + body(v)
		}, want: session.ErrCookieOpen},
		"unknown field": {raw: func(t *testing.T, h sessionkeytest.RingHarness, _ string) string {
			t.Helper()

			return h.PlantKey(t).Seal(session.AccessCookie, []byte(`{"claims":{},"issuedAt":1,"expiresAt":1,"x":1}`))
		}, want: session.ErrCookieOpen},
		"duplicate field": {raw: func(t *testing.T, h sessionkeytest.RingHarness, _ string) string {
			t.Helper()

			return h.PlantKey(t).
				Seal(session.AccessCookie, []byte(`{"claims":{},"issuedAt":1,"expiresAt":1,"expiresAt":2}`))
		}, want: session.ErrCookieOpen},
		"MAC token in the cookie form": {raw: func(t *testing.T, h sessionkeytest.RingHarness, _ string) string {
			t.Helper()
			k, err := h.Ring.PurposeKeys().SigningKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL())
			ok(t, err)

			p := []byte(`{"claims":{},"issuedAt":1,"expiresAt":99999999999999}`)

			return "v1." + k.KeyID() + "." + base64.RawURLEncoding.EncodeToString(append(p, k.MAC(p)...))
		}, want: session.ErrCookieOpen},
		// Limit.
		"2049-byte plaintext": {raw: func(t *testing.T, h sessionkeytest.RingHarness, _ string) string {
			t.Helper()

			return h.PlantKey(t).Seal(session.AccessCookie, []byte(`{"claims":{"provider":"`+
				strings.Repeat("p", session.MaxCookiePlaintext)+`"},"issuedAt":1,"expiresAt":99999999999999}`))
		}, want: session.ErrCookieOpen},
		"expired access cookie": {raw: func(_ *testing.T, h sessionkeytest.RingHarness, v string) string {
			h.Clock.Advance(session.AccessLifetime)

			return v
		}, want: session.ErrCookieExpired},
		// Authorize at use.
		"a cookie of a retired version": {raw: func(t *testing.T, h sessionkeytest.RingHarness, v string) string {
			t.Helper()
			h.Rotate(t, true)

			return v
		}, want: session.ErrCookieKeyUnknown},
	}

	for name, r := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := sessionkeytest.NewRingHarness(t)
			v := seal(t, h.Ring, h.Clock)
			raw := r.raw(t, h, v)

			_, err := h.Ring.Sealer().OpenAccess(t.Context(), raw, h.Clock.Now())
			is(t, err, r.want)

			// Fail closed: the error is one sentinel, with no part of the value.
			if len(body(raw)) > 12 && strings.Contains(err.Error(), body(raw)[:12]) {
				t.Fatalf("error %q holds a part of the value", err)
			}
		})
	}

	t.Run("a seal over the plaintext limit", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)
		c := access(h.Clock.Now())
		c.Provider = strings.Repeat("p", session.MaxCookiePlaintext)

		_, err := h.Ring.Sealer().SealAccess(t.Context(), c)
		is(t, err, session.ErrInvalid)
	})

	t.Run("a seal with no session generation", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)
		c := access(h.Clock.Now())
		c.Generation = 0

		v, err := h.Ring.Sealer().SealAccess(t.Context(), c)
		is(t, err, session.ErrInvalid)

		if v != "" {
			t.Fatal("the sealer answered a cookie value with the error")
		}
	})

	t.Run("an expiry over the lifetime", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)
		c := access(h.Clock.Now())
		c.ExpiresAt = c.IssuedAt.Add(session.AccessLifetime + time.Millisecond)

		_, err := h.Ring.Sealer().SealAccess(t.Context(), c)
		if !errors.Is(err, session.ErrInvalid) {
			t.Fatalf("SealAccess = %v, want %v", err, session.ErrInvalid)
		}
	})
}
