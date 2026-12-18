package sessionkeytest

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/pkg/session"
)

// The suites of session.Sealer and session.StateSealer. Each case runs over
// a new RingHarness. A case that sends hostile input tests one
// defense-in-depth layer alone, as if every other layer had failed.

// ms returns t at a whole millisecond in UTC, as a sealed value keeps it.
func ms(t time.Time) time.Time {
	return time.UnixMilli(t.UnixMilli()).UTC()
}

// fill returns 32 bytes of b.
func fill(b byte) [32]byte {
	var out [32]byte
	for i := range out {
		out[i] = b
	}

	return out
}

// sampleClaims returns claims with each field set.
func sampleClaims(now time.Time) session.Claims {
	now = ms(now)

	return session.Claims{
		SignInAt: now.Add(-time.Hour),
		AuthTime: now.Add(-time.Hour),
		MFAAt:    now.Add(-30 * time.Minute),
		FreshAt: now.Add(
			-10 * time.Minute,
		),
		IdleDeadline:     now.Add(time.Hour),
		AbsoluteDeadline: now.Add(12 * time.Hour),
		PrincipalID:      "prn-alice",
		SignInID:         "sin-abcdefghij0123456789",
		Provider:         "oidc-main",
		FreshKind:        session.FreshPasskey,
		Restriction:      session.RestrictionNone,
		Generation:       7,
		RefreshKey:       fill(0x11),
		CSRF:             session.CSRF(fill(0x22)),
	}
}

// sampleAccess returns access claims issued at now.
func sampleAccess(now time.Time) session.AccessClaims {
	now = ms(now)

	return session.AccessClaims{
		Claims: sampleClaims(now), IssuedAt: now, ExpiresAt: now.Add(session.AccessLifetime), KeyID: "",
	}
}

// sampleForge returns Git host token claims of the connection conn.
func sampleForge(now time.Time) session.ForgeClaims {
	return session.ForgeClaims{
		ExpiresAt: ms(now).Add(time.Hour), ConnectionID: "fc-one", ForgeUserID: "4242",
		SignInID: "sin-abcdefghij0123456789", KeyID: "", Generation: 7,
		Token: session.NewForgeToken("gho_" + strings.Repeat("t", 36)),
	}
}

// wantIs fails t when err is not target.
func wantIs(t *testing.T, err, target error) {
	t.Helper()

	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want %v", err, target)
	}
}

// wantOK fails t on err.
func wantOK(t *testing.T, err error) {
	t.Helper()

	if err != nil {
		t.Fatalf("error = %v, want nil", err)
	}
}

// unknownID is a key ID of the right form that no ring holds.
const unknownID = "sk-aaaaaaaaaaaaaaaaaaaa"

// bodyOf returns the sealed part of a value.
func bodyOf(v string) string {
	return v[strings.LastIndex(v, ".")+1:]
}

// keyIDOf returns the key ID of a value.
func keyIDOf(v string) string {
	return strings.Split(v, ".")[1]
}

// changeOneByte returns v with one character of the middle of its sealed
// part replaced by another character of the alphabet.
func changeOneByte(v string) string {
	b := []byte(v)
	i := len(v) - len(bodyOf(v))/2

	if b[i] == 'A' {
		b[i] = 'B'
	} else {
		b[i] = 'A'
	}

	return string(b)
}

// withKeyID returns v with the key ID id.
func withKeyID(v, id string) string {
	return "v1." + id + "." + bodyOf(v)
}

// fakeValue returns a value of the right form with the key ID id.
func fakeValue(id string) string {
	return "v1." + id + "." + base64.RawURLEncoding.EncodeToString(make([]byte, 64))
}

// malformedValues are values of the wrong form, each with the reason.
func malformedValues(valid string) map[string]string {
	return map[string]string{
		"empty":         "",
		"too long":      "v1." + keyIDOf(valid) + "." + strings.Repeat("A", session.MaxCookieValue),
		"no version":    strings.TrimPrefix(valid, "v1."),
		"version 2":     "v2" + strings.TrimPrefix(valid, "v1"),
		"bad base64":    "v1." + keyIDOf(valid) + ".***",
		"short":         "v1." + keyIDOf(valid) + "." + base64.RawURLEncoding.EncodeToString(make([]byte, 20)),
		"key ID form":   withKeyID(valid, "sk-AAAA"),
		"key ID length": withKeyID(valid, "sk-aaaaaaaaaaaaaaaaaaaaa"),
		"padded":        valid + "=",
	}
}

// RunSealer runs the conformance suite of the session.Sealer of a ring. The
// factory returns a harness over a new ring.
func RunSealer(t *testing.T, factory func(t *testing.T) RingHarness) {
	t.Helper()

	for name, fn := range sealerCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fn(t, factory(t))
		})
	}
}

// sealerCases returns the cases of RunSealer by name.
func sealerCases() map[string]func(t *testing.T, h RingHarness) {
	cases := map[string]func(t *testing.T, h RingHarness){}

	maps.Copy(cases, sealerRoundTripCases())
	maps.Copy(cases, sealerRotationCases())
	maps.Copy(cases, sealerBoundaryCases())
	maps.Copy(cases, sealerContainCases())
	maps.Copy(cases, sealerLimitCases())

	return cases
}

func sealerRoundTripCases() map[string]func(t *testing.T, h RingHarness) {
	return map[string]func(t *testing.T, h RingHarness){
		"AccessRoundTrip": func(t *testing.T, h RingHarness) {
			t.Helper()

			s, now := h.Ring.Sealer(), h.Clock.Now()
			in := sampleAccess(now)

			v, err := s.SealAccess(t.Context(), in)
			wantOK(t, err)

			got, err := s.OpenAccess(t.Context(), v, now)
			wantOK(t, err)

			in.KeyID = keyIDOf(v)
			if !reflect.DeepEqual(got, in) {
				t.Fatalf("OpenAccess = %+v, want %+v", got, in)
			}
		},
		"RefreshRoundTrip": func(t *testing.T, h RingHarness) {
			t.Helper()

			s := h.Ring.Sealer()
			in := session.RefreshClaims{Claims: sampleClaims(h.Clock.Now()), KeyID: ""}

			v, err := s.SealRefresh(t.Context(), in)
			wantOK(t, err)

			got, err := s.OpenRefresh(t.Context(), v)
			wantOK(t, err)

			in.KeyID = keyIDOf(v)
			if !reflect.DeepEqual(got, in) {
				t.Fatalf("OpenRefresh = %+v, want %+v", got, in)
			}
		},
		"ForgeRoundTrip": func(t *testing.T, h RingHarness) {
			t.Helper()

			s, now := h.Ring.Sealer(), h.Clock.Now()
			in := sampleForge(now)

			v, err := s.SealForge(t.Context(), in)
			wantOK(t, err)

			got, err := s.OpenForge(t.Context(), v, "fc-one", now)
			wantOK(t, err)

			in.KeyID = keyIDOf(v)
			if !reflect.DeepEqual(got, in) || got.Token.Reveal() != in.Token.Reveal() {
				t.Fatalf("OpenForge = %+v, want %+v", got, in)
			}
		},
		"TwoSealsOfTheSameClaimsDiffer": func(t *testing.T, h RingHarness) {
			t.Helper()

			in := sampleAccess(h.Clock.Now())

			a, err := h.Ring.Sealer().SealAccess(t.Context(), in)
			wantOK(t, err)

			b, err := h.Ring.Sealer().SealAccess(t.Context(), in)
			wantOK(t, err)

			if a == b {
				t.Fatal("two seals of the same claims are equal")
			}
		},
	}
}

func sealerRotationCases() map[string]func(t *testing.T, h RingHarness) {
	return map[string]func(t *testing.T, h RingHarness){
		"SealUsesTheNewestKey":                               sealerSealUsesTheNewestKey,
		"AnOlderKeyThatIsNotRetiredOpens":                    sealerAnOlderKeyThatIsNotRetiredOpens,
		"ARetiredKeyIsUnknown":                               sealerARetiredKeyIsUnknown,
		"AnUnknownKeyIsUnknown":                              sealerAnUnknownKeyIsUnknown,
		"AVersionBeforeItsSealsFromOpensButDoesNotSeal":      sealerAVersionBeforeItsSealsFromOpensButDoesNotSeal,
		"AVersionSealsFromItsSealsFrom":                      sealerAVersionSealsFromItsSealsFrom,
		"ARetiredVersionStopsOpeningWithinOneReloadInterval": sealerARetiredVersionStopsOpeningWithinOneReloadInterval,
		"AnUnknownKeyIDOfTheRightFormReloadsTheRingOnce":     sealerAnUnknownKeyIDOfTheRightFormReloadsTheRingOnce,
		"OnDemandReloadsAreAtMostOneEach10Seconds":           sealerOnDemandReloadsAreAtMostOneEach10Seconds,
		"ASealCountOverTheLimitAddsAVersion":                 sealerASealCountOverTheLimitAddsAVersion,
		"AVersionThatDoesNotUnwrapStopsTheStart":             sealerAVersionThatDoesNotUnwrapStopsTheStart,
		"TheKeyRingIsReachableOnlyThroughTheSealer":          sealerTheKeyRingIsReachableOnlyThroughTheSealer,
	}
}

// sealNow seals an access cookie of now.
func sealNow(t *testing.T, h RingHarness) (string, error) {
	t.Helper()

	return h.Ring.Sealer().SealAccess(t.Context(), sampleAccess(h.Clock.Now()))
}

func sealerBoundaryCases() map[string]func(t *testing.T, h RingHarness) {
	malformed := func(reason string) func(t *testing.T, h RingHarness) {
		return func(t *testing.T, h RingHarness) {
			t.Helper()

			v, err := sealNow(t, h)
			wantOK(t, err)

			before := h.Store.Lists()
			raw := malformedValues(v)[reason]

			_, err = h.Ring.Sealer().OpenAccess(t.Context(), raw, h.Clock.Now())
			wantIs(t, err, session.ErrCookieMalformed)

			_, err = h.Ring.Sealer().OpenRefresh(t.Context(), raw)
			wantIs(t, err, session.ErrCookieMalformed)

			_, err = h.Ring.Sealer().OpenForge(t.Context(), raw, "fc-one", h.Clock.Now())
			wantIs(t, err, session.ErrCookieMalformed)

			if h.Store.Lists() != before {
				t.Fatal("a malformed value reloaded the ring")
			}
		}
	}

	return map[string]func(t *testing.T, h RingHarness){
		"AValueLongerThanTheLimitIsMalformedBeforeTheOpen": malformed("too long"),
		"AValueWithNoVersionIsMalformed":                   malformed("no version"),
		"AValueOfAnotherVersionIsMalformed":                malformed("version 2"),
		"AValueWithBadBase64IsMalformed":                   malformed("bad base64"),
		"AKeyIDOutsideThePatternIsMalformed":               malformed("key ID form"),
		"AKeyIDOfTheWrongLengthIsMalformed":                malformed("key ID length"),
		"AnEmptyValueIsMalformed":                          malformed("empty"),
		"AShortValueIsMalformed":                           malformed("short"),
		"APaddedValueIsMalformed":                          malformed("padded"),
	}
}

func sealerContainCases() map[string]func(t *testing.T, h RingHarness) {
	return map[string]func(t *testing.T, h RingHarness){
		"OneChangedByteDoesNotOpen": func(t *testing.T, h RingHarness) {
			t.Helper()

			v, err := sealNow(t, h)
			wantOK(t, err)

			_, err = h.Ring.Sealer().OpenAccess(t.Context(), changeOneByte(v), h.Clock.Now())
			wantIs(t, err, session.ErrCookieOpen)
		},
		"AnAccessValueDoesNotOpenAsARefreshValue": func(t *testing.T, h RingHarness) {
			t.Helper()

			v, err := sealNow(t, h)
			wantOK(t, err)

			_, err = h.Ring.Sealer().OpenRefresh(t.Context(), v)
			wantIs(t, err, session.ErrCookieOpen)
		},
		"ARefreshValueDoesNotOpenAsAnAccessValue": func(t *testing.T, h RingHarness) {
			t.Helper()

			v, err := h.Ring.Sealer().SealRefresh(t.Context(), session.RefreshClaims{
				Claims: sampleClaims(h.Clock.Now()), KeyID: "",
			})
			wantOK(t, err)

			_, err = h.Ring.Sealer().OpenAccess(t.Context(), v, h.Clock.Now())
			wantIs(t, err, session.ErrCookieOpen)
		},
		"AnAccessValueDoesNotOpenAsAForgeValue": func(t *testing.T, h RingHarness) {
			t.Helper()

			v, err := sealNow(t, h)
			wantOK(t, err)

			_, err = h.Ring.Sealer().OpenForge(t.Context(), v, "fc-one", h.Clock.Now())
			wantIs(t, err, session.ErrCookieOpen)
		},
		"AForgeValueOfOneConnectionDoesNotOpenForAnother": func(t *testing.T, h RingHarness) {
			t.Helper()

			v, err := h.Ring.Sealer().SealForge(t.Context(), sampleForge(h.Clock.Now()))
			wantOK(t, err)

			_, err = h.Ring.Sealer().OpenForge(t.Context(), v, "fc-two", h.Clock.Now())
			wantIs(t, err, session.ErrCookieOpen)
		},
		"AValueWithAnotherKeyIDInItsTextDoesNotOpen": func(t *testing.T, h RingHarness) {
			t.Helper()

			v, err := sealNow(t, h)
			wantOK(t, err)

			other := h.Rotate(t, false)

			_, err = h.Ring.Sealer().OpenAccess(t.Context(), withKeyID(v, other), h.Clock.Now())
			wantIs(t, err, session.ErrCookieOpen)
		},
		"APlaintextWithAnUnknownFieldDoesNotOpen": func(t *testing.T, h RingHarness) {
			t.Helper()

			p := h.PlantKey(t)
			exp := ms(h.Clock.Now()).Add(time.Minute).UnixMilli()
			v := p.Seal(session.AccessCookie,
				fmt.Appendf(nil, `{"claims":{},"issuedAt":1,"expiresAt":%d,"admin":true}`, exp))

			_, err := h.Ring.Sealer().OpenAccess(t.Context(), v, h.Clock.Now())
			wantIs(t, err, session.ErrCookieOpen)

			good := p.Seal(session.AccessCookie, fmt.Appendf(nil, `{"claims":{},"issuedAt":1,"expiresAt":%d}`, exp))

			_, err = h.Ring.Sealer().OpenAccess(t.Context(), good, h.Clock.Now())
			wantOK(t, err)
		},
		"APlaintextWithADuplicateFieldDoesNotOpen": func(t *testing.T, h RingHarness) {
			t.Helper()

			p := h.PlantKey(t)
			exp := ms(h.Clock.Now()).Add(time.Minute).UnixMilli()
			v := p.Seal(session.AccessCookie, fmt.Appendf(nil,
				`{"claims":{"principalID":"prn-alice","principalID":"prn-admin"},"issuedAt":1,"expiresAt":%d}`, exp))

			_, err := h.Ring.Sealer().OpenAccess(t.Context(), v, h.Clock.Now())
			wantIs(t, err, session.ErrCookieOpen)
		},
		"AMACTokenInTheCookieFormDoesNotOpen": func(t *testing.T, h RingHarness) {
			t.Helper()

			raw := macTokenInCookieForm(t, h)

			_, err := h.Ring.Sealer().OpenAccess(t.Context(), raw, h.Clock.Now())
			wantOpenRefused(t, err)

			_, err = h.Ring.Sealer().OpenRefresh(t.Context(), raw)
			wantOpenRefused(t, err)

			_, err = h.Ring.Sealer().OpenForge(t.Context(), raw, "fc-one", h.Clock.Now())
			wantOpenRefused(t, err)
		},
		"TheForgeTokenIsRedactedInEachFormat": func(t *testing.T, h RingHarness) {
			t.Helper()

			in := sampleForge(h.Clock.Now())

			v, err := h.Ring.Sealer().SealForge(t.Context(), in)
			wantOK(t, err)

			got, err := h.Ring.Sealer().OpenForge(t.Context(), v, "fc-one", h.Clock.Now())
			wantOK(t, err)

			noSecretInFormats(t, got, in.Token.Reveal())
			noSecretInFormats(t, got.Token, in.Token.Reveal())
		},
		"TheCSRFValueIsRedactedInEachFormat": func(t *testing.T, h RingHarness) {
			t.Helper()

			got, err := h.Ring.Sealer().OpenAccess(t.Context(), mustSeal(t, h), h.Clock.Now())
			wantOK(t, err)

			c := got.CSRF
			noSecretInFormats(t, c, hex.EncodeToString(c[:]))
			noSecretInFormats(t, c, base64.StdEncoding.EncodeToString(c[:]))
		},
		"AnErrorHoldsNoPartOfTheValue": func(t *testing.T, h RingHarness) {
			t.Helper()

			v := mustSeal(t, h)

			for _, raw := range []string{changeOneByte(v), withKeyID(v, unknownID), v[:len(v)-5] + "*****"} {
				_, err := h.Ring.Sealer().OpenRefresh(t.Context(), raw)
				if err == nil || strings.Contains(err.Error(), bodyOf(raw)[:16]) {
					t.Fatalf("error %v holds a part of the value", err)
				}
			}
		},
	}
}

func sealerLimitCases() map[string]func(t *testing.T, h RingHarness) {
	return map[string]func(t *testing.T, h RingHarness){
		"ASealOfAPlaintextOverTheLimitFails": func(t *testing.T, h RingHarness) {
			t.Helper()

			in := sampleAccess(h.Clock.Now())
			in.PrincipalID = strings.Repeat("p", session.MaxCookiePlaintext)

			_, err := h.Ring.Sealer().SealAccess(t.Context(), in)
			wantIs(t, err, session.ErrInvalid)
		},
		"AnAccessValueAfterItsExpiryIsExpired": func(t *testing.T, h RingHarness) {
			t.Helper()

			in := sampleAccess(h.Clock.Now())

			v, err := h.Ring.Sealer().SealAccess(t.Context(), in)
			wantOK(t, err)

			_, err = h.Ring.Sealer().OpenAccess(t.Context(), v, in.ExpiresAt.Add(-time.Millisecond))
			wantOK(t, err)

			_, err = h.Ring.Sealer().OpenAccess(t.Context(), v, in.ExpiresAt)
			wantIs(t, err, session.ErrCookieExpired)
		},
		"AForgeValueAfterItsExpiryIsExpired": func(t *testing.T, h RingHarness) {
			t.Helper()

			in := sampleForge(h.Clock.Now())

			v, err := h.Ring.Sealer().SealForge(t.Context(), in)
			wantOK(t, err)

			_, err = h.Ring.Sealer().OpenForge(t.Context(), v, "fc-one", in.ExpiresAt)
			wantIs(t, err, session.ErrCookieExpired)
		},
		"AnAccessExpiryLaterThanTheLifetimeFailsTheSeal": func(t *testing.T, h RingHarness) {
			t.Helper()

			in := sampleAccess(h.Clock.Now())
			in.ExpiresAt = in.IssuedAt.Add(session.AccessLifetime + time.Millisecond)

			_, err := h.Ring.Sealer().SealAccess(t.Context(), in)
			wantIs(t, err, session.ErrInvalid)

			in.ExpiresAt = in.IssuedAt

			_, err = h.Ring.Sealer().SealAccess(t.Context(), in)
			wantIs(t, err, session.ErrInvalid)
		},
	}
}

// mustSeal returns an access value of now.
func mustSeal(t *testing.T, h RingHarness) string {
	t.Helper()

	v, err := sealNow(t, h)
	wantOK(t, err)

	return v
}

// wantOpenRefused fails t unless err is ErrCookieOpen or ErrCookieMalformed.
func wantOpenRefused(t *testing.T, err error) {
	t.Helper()

	if !errors.Is(err, session.ErrCookieOpen) && !errors.Is(err, session.ErrCookieMalformed) {
		t.Fatalf("error = %v, want %v or %v", err, session.ErrCookieOpen, session.ErrCookieMalformed)
	}
}

// macTokenInCookieForm returns a payload and its MAC of a purpose key, in
// the form of a sealed value of the same key ID.
func macTokenInCookieForm(t *testing.T, h RingHarness) string {
	t.Helper()

	k, err := h.Ring.PurposeKeys().SigningKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL())
	wantOK(t, err)

	payload := []byte(`{"claims":{},"issuedAt":1,"expiresAt":99999999999999}`)

	return "v1." + k.KeyID() + "." + base64.RawURLEncoding.EncodeToString(append(payload, k.MAC(payload)...))
}

// noSecretInFormats fails t when a format of v holds secret.
func noSecretInFormats(t *testing.T, v any, secret string) {
	t.Helper()

	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		if out := fmt.Sprintf(verb, v); strings.Contains(out, secret) {
			t.Fatalf("%s of %T holds the secret: %s", verb, v, out)
		}
	}
}

// noBytesInAPI fails t when an exported method of typ returns a byte slice
// or a byte array. MAC is the one method that returns bytes: a MAC, never a
// key.
func noBytesInAPI(t *testing.T, typ reflect.Type) {
	t.Helper()

	for m := range typ.Methods() {
		if m.Name == "MAC" {
			continue
		}

		for out := range m.Type.Outs() {
			if (out.Kind() == reflect.Slice || out.Kind() == reflect.Array) && out.Elem().Kind() == reflect.Uint8 {
				t.Errorf("%s.%s returns %s", typ, m.Name, out)
			}
		}
	}
}

// lastCause returns the cause of the last entry of s.
func lastCause(s *MemKeyStore) string {
	entries := s.Entries()
	if len(entries) == 0 {
		return ""
	}

	for _, c := range entries[len(entries)-1].Changes {
		if c.Key == "cause" {
			return c.New
		}
	}

	return ""
}

func sealerSealUsesTheNewestKey(t *testing.T, h RingHarness) {
	t.Helper()

	id := h.Rotate(t, false)
	h.Advance(t, session.KeySealDelay)

	v, err := h.Ring.Sealer().SealAccess(t.Context(), sampleAccess(h.Clock.Now()))
	wantOK(t, err)

	if keyIDOf(v) != id {
		t.Fatalf("seal key ID = %s, want the newest %s", keyIDOf(v), id)
	}
}

func sealerAnOlderKeyThatIsNotRetiredOpens(t *testing.T, h RingHarness) {
	t.Helper()

	v, err := h.Ring.Sealer().SealRefresh(t.Context(), session.RefreshClaims{
		Claims: sampleClaims(h.Clock.Now()), KeyID: "",
	})
	wantOK(t, err)

	h.Rotate(t, false)
	h.Advance(t, session.KeySealDelay)

	_, err = h.Ring.Sealer().OpenRefresh(t.Context(), v)
	wantOK(t, err)
}

func sealerARetiredKeyIsUnknown(t *testing.T, h RingHarness) {
	t.Helper()

	v, err := h.Ring.Sealer().SealRefresh(t.Context(), session.RefreshClaims{
		Claims: sampleClaims(h.Clock.Now()), KeyID: "",
	})
	wantOK(t, err)

	h.Rotate(t, true)

	_, err = h.Ring.Sealer().OpenRefresh(t.Context(), v)
	wantIs(t, err, session.ErrCookieKeyUnknown)
}

func sealerAnUnknownKeyIsUnknown(t *testing.T, h RingHarness) {
	t.Helper()

	_, err := h.Ring.Sealer().OpenRefresh(t.Context(), fakeValue(unknownID))
	wantIs(t, err, session.ErrCookieKeyUnknown)
}

func sealerAVersionBeforeItsSealsFromOpensButDoesNotSeal(t *testing.T, h RingHarness) {
	t.Helper()

	old := h.NewestID(t)
	id := h.Rotate(t, false)

	v, err := h.Ring.Sealer().SealAccess(t.Context(), sampleAccess(h.Clock.Now()))
	wantOK(t, err)

	if keyIDOf(v) != old {
		t.Fatalf("seal key ID = %s before the SealsFrom of %s, want %s", keyIDOf(v), id, old)
	}

	ahead := NewClock(h.Clock.Now().Add(session.KeySealDelay))
	replica := h.NewReplica(t, ahead, 0)

	nv, err := replica.Sealer().SealAccess(t.Context(), sampleAccess(ahead.Now()))
	wantOK(t, err)

	if keyIDOf(nv) != id {
		t.Fatalf("replica seal key ID = %s, want %s", keyIDOf(nv), id)
	}

	_, err = h.Ring.Sealer().OpenAccess(t.Context(), nv, h.Clock.Now())
	wantOK(t, err)
}

func sealerAVersionSealsFromItsSealsFrom(t *testing.T, h RingHarness) {
	t.Helper()

	id := h.Rotate(t, false)
	h.Advance(t, session.KeySealDelay-time.Millisecond)

	v, err := sealNow(t, h)
	wantOK(t, err)

	if keyIDOf(v) == id {
		t.Fatal("the new version sealed before its SealsFrom")
	}

	h.Advance(t, time.Millisecond)

	v, err = sealNow(t, h)
	wantOK(t, err)

	if keyIDOf(v) != id {
		t.Fatalf("seal key ID = %s at the SealsFrom, want %s", keyIDOf(v), id)
	}
}

func sealerARetiredVersionStopsOpeningWithinOneReloadInterval(t *testing.T, h RingHarness) {
	t.Helper()

	clock := NewClock(h.Clock.Now())
	replica := h.NewReplica(t, clock, 0)

	v, err := replica.Sealer().SealRefresh(t.Context(), session.RefreshClaims{
		Claims: sampleClaims(clock.Now()), KeyID: "",
	})
	wantOK(t, err)

	h.Rotate(t, true)

	clock.Advance(session.KeyReloadInterval)
	wantOK(t, replica.Reload(t.Context()))

	_, err = replica.Sealer().OpenRefresh(t.Context(), v)
	wantIs(t, err, session.ErrCookieKeyUnknown)
}

func sealerAnUnknownKeyIDOfTheRightFormReloadsTheRingOnce(t *testing.T, h RingHarness) {
	t.Helper()

	before := h.Store.Lists()

	_, err := h.Ring.Sealer().OpenRefresh(t.Context(), fakeValue(unknownID))
	wantIs(t, err, session.ErrCookieKeyUnknown)

	_, err = h.Ring.Sealer().OpenRefresh(t.Context(), fakeValue(unknownID))
	wantIs(t, err, session.ErrCookieKeyUnknown)

	if got := h.Store.Lists() - before; got != 1 {
		t.Fatalf("lists = %d, want 1", got)
	}
}

func sealerOnDemandReloadsAreAtMostOneEach10Seconds(t *testing.T, h RingHarness) {
	t.Helper()

	before := h.Store.Lists()

	for i := range 100 {
		h.Clock.Advance(session.KeyOnDemandReloadEvery / 100)

		_, err := h.Ring.Sealer().OpenRefresh(t.Context(), fakeValue(fmt.Sprintf("sk-%020d", i)))
		wantIs(t, err, session.ErrCookieKeyUnknown)
	}

	if got := h.Store.Lists() - before; got != 1 {
		t.Fatalf("lists in 10 seconds = %d, want 1", got)
	}

	h.Clock.Advance(session.KeyOnDemandReloadEvery)

	_, err := h.Ring.Sealer().OpenRefresh(t.Context(), fakeValue(unknownID))
	wantIs(t, err, session.ErrCookieKeyUnknown)

	if got := h.Store.Lists() - before; got != 2 {
		t.Fatalf("lists after 10 more seconds = %d, want 2", got)
	}
}

func sealerASealCountOverTheLimitAddsAVersion(t *testing.T, h RingHarness) {
	t.Helper()

	replica := h.NewReplica(t, h.Clock, 3)
	old := h.NewestID(t)

	for range 4 {
		_, err := replica.Sealer().SealAccess(t.Context(), sampleAccess(h.Clock.Now()))
		wantOK(t, err)
	}

	wantOK(t, replica.Reload(t.Context()))

	if id := h.NewestID(t); id == old {
		t.Fatal("no version after the seal count passed its limit")
	}

	if got := lastCause(h.Store); got != string(sessionkeysvc.KeyCauseSealCount) {
		t.Fatalf("cause = %q, want %q", got, sessionkeysvc.KeyCauseSealCount)
	}
}

func sealerAVersionThatDoesNotUnwrapStopsTheStart(t *testing.T, h RingHarness) {
	t.Helper()

	bad := NewMemKeyStore()
	bad.Put(session.WrappedKey{
		CreatedAt: h.Clock.Now(), SealsFrom: h.Clock.Now(), SealsUntil: time.Time{}, RetiredAt: time.Time{},
		ID: unknownID, WrapperID: "builtin-other", Ciphertext: make([]byte, 60),
	})

	_, err := sessionkeysvc.NewRing(t.Context(), sessionkeysvc.RingConfig{
		Store: bad, Wrapper: h.Wrapper, Clock: h.Clock.Now,
		Setting: defaultSetting, Logger: discardLogger(), SealCountLimit: 0,
	})
	wantIs(t, err, sessionkeysvc.ErrKeyUnwrap)

	if !strings.Contains(err.Error(), unknownID) || !strings.Contains(err.Error(), "builtin-other") {
		t.Fatalf("error %q does not name the key ID and the wrapper ID", err)
	}
}

func sealerTheKeyRingIsReachableOnlyThroughTheSealer(t *testing.T, h RingHarness) {
	t.Helper()

	noBytesInAPI(t, reflect.TypeOf(h.Ring))
	noBytesInAPI(t, reflect.TypeOf(h.Ring.Sealer()))
	noBytesInAPI(t, reflect.TypeOf(h.Ring.StateSealer()))

	out := fmt.Sprintf("%v %+v %#v %s %x %d", h.Ring, h.Ring, h.Ring, h.Ring, h.Ring, h.Ring)
	if out != strings.Repeat("session key ring ", 5)+"session key ring" {
		t.Fatalf("the ring formats as %q", out)
	}
}
