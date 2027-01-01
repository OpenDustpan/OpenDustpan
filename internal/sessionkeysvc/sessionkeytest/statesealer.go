package sessionkeytest

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/pkg/session"
)

// stateKind is one kind of a session.StateSealer value, with a seal of a
// good value at now and an open.
type stateKind struct {
	seal func(t *testing.T, h RingHarness) string
	open func(ctx context.Context, h RingHarness, raw string) error
}

// sampleRequest returns sign-in request claims of now.
func sampleRequest(now time.Time) session.RequestClaims {
	now = ms(now)

	return session.RequestClaims{
		Request: session.Request{
			CreatedAt: now, ExpiresAt: now.Add(session.RequestLifetime), Provider: "oidc-main",
			Nonce: "nonce-" + strings.Repeat("n", 26), Verifier: "verifier-" + strings.Repeat("v", 40),
			ReturnPath: "/namespaces", MaxAge: 5 * time.Minute, HasMaxAge: true,
		},
		StateDigest: session.Digest(fill(0x33)), RefreshKey: fill(0x44),
	}
}

// samplePending returns pending sign-in claims of now.
func samplePending(now time.Time) session.PendingClaims {
	now = ms(now)

	return session.PendingClaims{
		CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute), AuthTime: now, PrincipalID: "prn-alice",
		Provider: "corp", Restriction: session.RestrictionEnrollOnly, Generation: 3, RefreshKey: fill(0x55),
		DirectoryURL: "ldaps://dir.example.org", DirectorySubject: "objectGUID", DirectoryVersion: 4,
		Counts: [][2]string{{"digest-of-alice", "192.0.2.0/24"}},
	}
}

// sampleChallenge returns the claims of a passkey sign-in of now.
func sampleChallenge(now time.Time) signinchallenge.Claims {
	now = ms(now)

	return signinchallenge.Claims{
		CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute), Kind: "sign-in", Challenge: fill(0x66),
	}
}

// stateKinds returns the kinds of the state sealer and of the cookie sealer
// by name, so a case can seal one kind and open it as another.
func stateKinds() map[string]stateKind {
	return map[string]stateKind{
		"request": {
			seal: func(t *testing.T, h RingHarness) string {
				t.Helper()
				v, err := h.Ring.StateSealer().SealRequest(t.Context(), sampleRequest(h.Clock.Now()))
				wantOK(t, err)

				return v
			},
			open: func(ctx context.Context, h RingHarness, raw string) error {
				_, err := h.Ring.StateSealer().OpenRequest(ctx, raw, h.Clock.Now())

				return err
			},
		},
		"pending": {
			seal: func(t *testing.T, h RingHarness) string {
				t.Helper()
				v, err := h.Ring.StateSealer().SealPending(t.Context(), samplePending(h.Clock.Now()))
				wantOK(t, err)

				return v
			},
			open: func(ctx context.Context, h RingHarness, raw string) error {
				_, err := h.Ring.StateSealer().OpenPending(ctx, raw, h.Clock.Now())

				return err
			},
		},
		"challenge": {
			seal: func(t *testing.T, h RingHarness) string {
				t.Helper()
				v, err := h.Ring.StateSealer().SealChallenge(t.Context(), sampleChallenge(h.Clock.Now()))
				wantOK(t, err)

				return v
			},
			open: func(ctx context.Context, h RingHarness, raw string) error {
				_, err := h.Ring.StateSealer().OpenChallenge(ctx, raw, h.Clock.Now())

				return err
			},
		},
		"nonce": {
			seal: func(t *testing.T, h RingHarness) string {
				t.Helper()
				v, err := h.Ring.StateSealer().SealNonce(t.Context(), h.Clock.Now())
				wantOK(t, err)

				return v
			},
			open: func(ctx context.Context, h RingHarness, raw string) error {
				_, err := h.Ring.StateSealer().OpenNonce(ctx, raw, h.Clock.Now())

				return err
			},
		},
		"access": {
			seal: mustSeal,
			open: func(ctx context.Context, h RingHarness, raw string) error {
				_, err := h.Ring.Sealer().OpenAccess(ctx, raw, h.Clock.Now())

				return err
			},
		},
		"refresh": {
			seal: func(t *testing.T, h RingHarness) string {
				t.Helper()
				v, err := h.Ring.Sealer().SealRefresh(t.Context(), session.RefreshClaims{
					Claims: sampleClaims(h.Clock.Now()), KeyID: "",
				})
				wantOK(t, err)

				return v
			},
			open: func(ctx context.Context, h RingHarness, raw string) error {
				_, err := h.Ring.Sealer().OpenRefresh(ctx, raw)

				return err
			},
		},
		"forge": {
			seal: func(t *testing.T, h RingHarness) string {
				t.Helper()
				v, err := h.Ring.Sealer().SealForge(t.Context(), sampleForge(h.Clock.Now()))
				wantOK(t, err)

				return v
			},
			open: func(ctx context.Context, h RingHarness, raw string) error {
				_, err := h.Ring.Sealer().OpenForge(ctx, raw, "fc-one", h.Clock.Now())

				return err
			},
		},
	}
}

// RunStateSealer runs the conformance suite of the session.StateSealer of a
// ring. The factory returns a harness over a new ring.
func RunStateSealer(t *testing.T, factory func(t *testing.T) RingHarness) {
	t.Helper()

	cases := stateSealerCases()
	maps.Copy(cases, stateBoundaryCases())
	maps.Copy(cases, crossKindCases())
	maps.Copy(cases, challengeCases())

	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fn(t, factory(t))
		})
	}
}

func stateSealerCases() map[string]func(t *testing.T, h RingHarness) {
	return map[string]func(t *testing.T, h RingHarness){
		"NonceRoundTrip":                                      stateNonceRoundTrip,
		"ANonceOlderThanTheWindowIsStale":                     stateANonceOlderThanTheWindowIsStale,
		"ANonceUpTo5SecondsAheadOpens":                        stateANonceUpTo5SecondsAheadOpens,
		"ANonceMoreThan5SecondsAheadIsStale":                  stateANonceMoreThan5SecondsAheadIsStale,
		"SignInAcrossRestore":                                 stateSignInAcrossRestore,
		"SignInRequestRoundTrip":                              stateSignInRequestRoundTrip,
		"PendingRoundTrip":                                    statePendingRoundTrip,
		"ASignInRequestAfterItsExpiryIsExpired":               stateASignInRequestAfterItsExpiryIsExpired,
		"APendingSignInAfterItsExpiryIsExpired":               stateAPendingSignInAfterItsExpiryIsExpired,
		"TheSealedRequestHoldsTheStateDigestNotThePlainState": stateTheSealedRequestHoldsTheStateDigestNotThePlainState,
		"TheSealedRequestHoldsNoPlainNonceOrVerifier":         stateTheSealedRequestHoldsNoPlainNonceOrVerifier,
		"AnErrorHoldsNoPartOfTheValue":                        stateAnErrorHoldsNoPartOfTheValue,
		"AMACTokenInTheCookieFormDoesNotOpenAsStateOrNonce":   stateAMACTokenInTheCookieFormDoesNotOpenAsStateOrNonce,
	}
}

// stateBoundaryCases returns the boundary and changed-value cases of each of
// OpenRequest, OpenPending, OpenChallenge and OpenNonce.
func stateBoundaryCases() map[string]func(t *testing.T, h RingHarness) {
	out := map[string]func(t *testing.T, h RingHarness){}

	for _, kind := range []struct{ op, name string }{
		{op: "OpenRequest", name: "request"},
		{op: "OpenPending", name: "pending"},
		{op: "OpenNonce", name: "nonce"},
		{op: "OpenChallenge", name: "challenge"},
	} {
		k := stateKinds()[kind.name]

		check := func(change func(v string) string, want error) func(t *testing.T, h RingHarness) {
			return func(t *testing.T, h RingHarness) {
				t.Helper()

				v := k.seal(t, h)
				wantIs(t, k.open(t.Context(), h, change(v)), want)
			}
		}

		out[kind.op+"RefusesAValueLongerThanTheLimit"] = check(func(v string) string {
			return malformedValues(v)["too long"]
		}, session.ErrCookieMalformed)
		out[kind.op+"RefusesAValueOfTheWrongForm"] = check(func(v string) string {
			return malformedValues(v)["version 2"]
		}, session.ErrCookieMalformed)
		out[kind.op+"RefusesAKeyIDOutsideThePattern"] = check(func(v string) string {
			return malformedValues(v)["key ID form"]
		}, session.ErrCookieMalformed)
		out[kind.op+"RefusesAnUnknownKeyID"] = check(func(v string) string {
			return withKeyID(v, unknownID)
		}, session.ErrCookieKeyUnknown)
		out[kind.op+"RefusesOneChangedByte"] = check(changeOneByte, session.ErrCookieOpen)
		out[kind.op+"RefusesAnotherKeyIDInTheText"] = func(t *testing.T, h RingHarness) {
			t.Helper()

			v := k.seal(t, h)
			other := h.Rotate(t, false)
			wantIs(t, k.open(t.Context(), h, withKeyID(v, other)), session.ErrCookieOpen)
		}
	}

	out["OpenRequestRefusesAPlaintextWithAnUnknownField"] = func(t *testing.T, h RingHarness) {
		t.Helper()

		p := h.PlantKey(t)
		exp := ms(h.Clock.Now()).Add(time.Minute).UnixMilli()
		raw := p.Seal(session.SignInRequestCookie, []byte(`{"expiresAt":`+itoa(exp)+`,"admin":true}`))
		wantIs(t, stateKinds()["request"].open(t.Context(), h, raw), session.ErrCookieOpen)
	}
	out["OpenPendingRefusesAPlaintextWithAnUnknownField"] = func(t *testing.T, h RingHarness) {
		t.Helper()

		p := h.PlantKey(t)
		exp := ms(h.Clock.Now()).Add(time.Minute).UnixMilli()
		raw := p.Seal(session.PendingCookie, []byte(`{"expiresAt":`+itoa(exp)+`,"admin":true}`))
		wantIs(t, stateKinds()["pending"].open(t.Context(), h, raw), session.ErrCookieOpen)
	}

	return out
}

// crossKindCases returns the cases that seal one kind and open it as
// another.
func crossKindCases() map[string]func(t *testing.T, h RingHarness) {
	pairs := map[string][][2]string{
		"ARequestDoesNotOpenAsAPending":                 {{"request", "pending"}},
		"APendingDoesNotOpenAsARequest":                 {{"pending", "request"}},
		"ARequestDoesNotOpenAsANonce":                   {{"request", "nonce"}},
		"APendingDoesNotOpenAsANonce":                   {{"pending", "nonce"}},
		"ANonceDoesNotOpenAsARequest":                   {{"nonce", "request"}},
		"ANonceDoesNotOpenAsAPending":                   {{"nonce", "pending"}},
		"ARefreshCookieDoesNotOpenAsARequestOrAPending": {{"refresh", "request"}, {"refresh", "pending"}},
		"AForgeCookieDoesNotOpenAsARequestOrAPending":   {{"forge", "request"}, {"forge", "pending"}},
		"APendingDoesNotOpenAsAnAccessCookie":           {{"pending", "access"}},
		"ARequestDoesNotOpenAsAnAccessCookie":           {{"request", "access"}},
		"AnAccessCookieDoesNotOpenAsARequest":           {{"access", "request"}},
		"AnAccessCookieDoesNotOpenAsAPending":           {{"access", "pending"}},
		"ANonceDoesNotOpenAsAnAccessRefreshOrForgeCookie": {
			{"nonce", "access"},
			{"nonce", "refresh"},
			{"nonce", "forge"},
		},
		"AnAccessRefreshOrForgeCookieDoesNotOpenAsANonce": {
			{"access", "nonce"},
			{"refresh", "nonce"},
			{"forge", "nonce"},
		},
		"ARefreshCookieDoesNotOpenAsAForgeOrAnAccessCookie": {{"refresh", "forge"}, {"refresh", "access"}},
		"NoOtherKindOpensAsAChallenge": {
			{"request", "challenge"},
			{"pending", "challenge"},
			{"nonce", "challenge"},
			{"access", "challenge"},
			{"refresh", "challenge"},
			{"forge", "challenge"},
		},
		"AChallengeOpensAsNoOtherKind": {
			{"challenge", "request"},
			{"challenge", "pending"},
			{"challenge", "nonce"},
			{"challenge", "access"},
			{"challenge", "refresh"},
			{"challenge", "forge"},
		},
	}

	out := map[string]func(t *testing.T, h RingHarness){}

	for name, list := range pairs {
		out[name] = func(t *testing.T, h RingHarness) {
			t.Helper()

			kinds := stateKinds()

			for _, p := range list {
				v := kinds[p[0]].seal(t, h)
				wantIs(t, kinds[p[1]].open(t.Context(), h, v), session.ErrCookieOpen)
			}
		}
	}

	return out
}

// challengeCases returns the cases of the challenge cookie alone.
func challengeCases() map[string]func(t *testing.T, h RingHarness) {
	return map[string]func(t *testing.T, h RingHarness){
		"ChallengeRoundTrip":                                  stateChallengeRoundTrip,
		"AChallengeAtItsExpiryIsExpired":                      stateAChallengeAtItsExpiryIsExpired,
		"SealChallengeRefusesClaimsWithAnEmptyField":          stateSealChallengeRefusesEmptyClaims,
		"OpenChallengeRefusesAPlaintextThatNoSealMakes":       stateOpenChallengeRefusesPlantedValues,
		"TheSealedChallengeFitsInACookieAndHoldsNoPlainValue": stateTheSealedChallengeHoldsNoPlainValue,
	}
}

func stateChallengeRoundTrip(t *testing.T, h RingHarness) {
	t.Helper()

	in := sampleChallenge(h.Clock.Now())

	v, err := h.Ring.StateSealer().SealChallenge(t.Context(), in)
	wantOK(t, err)

	got, err := h.Ring.StateSealer().OpenChallenge(t.Context(), v, in.ExpiresAt.Add(-time.Millisecond))
	wantOK(t, err)

	if !reflect.DeepEqual(got, in) {
		t.Fatalf("OpenChallenge = %+v, want %+v", got, in)
	}
}

func stateAChallengeAtItsExpiryIsExpired(t *testing.T, h RingHarness) {
	t.Helper()

	in := sampleChallenge(h.Clock.Now())

	v, err := h.Ring.StateSealer().SealChallenge(t.Context(), in)
	wantOK(t, err)

	_, err = h.Ring.StateSealer().OpenChallenge(t.Context(), v, in.ExpiresAt)
	wantIs(t, err, session.ErrCookieExpired)
}

func stateSealChallengeRefusesEmptyClaims(t *testing.T, h RingHarness) {
	t.Helper()

	noExpiry, noKind, noChallenge := sampleChallenge(h.Clock.Now()), sampleChallenge(h.Clock.Now()),
		sampleChallenge(h.Clock.Now())
	noExpiry.ExpiresAt, noKind.Kind, noChallenge.Challenge = time.Time{}, "", [signinchallenge.Size]byte{}

	for _, c := range []signinchallenge.Claims{noExpiry, noKind, noChallenge} {
		_, err := h.Ring.StateSealer().SealChallenge(t.Context(), c)
		wantIs(t, err, session.ErrInvalid)
	}
}

// stateOpenChallengeRefusesPlantedValues opens values that hold a good key and
// the right purpose, and a plaintext that SealChallenge never makes.
func stateOpenChallengeRefusesPlantedValues(t *testing.T, h RingHarness) {
	t.Helper()

	p := h.PlantKey(t)
	exp := `"expiresAt":` + itoa(ms(h.Clock.Now()).Add(time.Minute).UnixMilli())
	good := `"challenge":"` + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x66}, signinchallenge.Size)) + `"`
	short := `"challenge":"` + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x66}, 16)) + `"`
	zero := `"challenge":"` + base64.StdEncoding.EncodeToString(make([]byte, signinchallenge.Size)) + `"`

	open := func(plain string) error {
		_, err := h.Ring.StateSealer().OpenChallenge(
			t.Context(), p.Seal(signinchallenge.Cookie, []byte(plain)), h.Clock.Now(),
		)

		return err
	}

	wantOK(t, open(`{`+exp+`,"kind":"sign-in",`+good+`}`))
	wantIs(t, open(`{`+exp+`,"kind":"sign-in",`+good+`,"admin":true}`), session.ErrCookieOpen)
	wantIs(t, open(`{`+exp+`,"kind":"sign-in",`+short+`}`), session.ErrCookieOpen)
	wantIs(t, open(`{`+exp+`,"kind":"sign-in",`+zero+`}`), session.ErrCookieOpen)
	wantIs(t, open(`{`+exp+`,"kind":"sign-in"}`), session.ErrCookieOpen)
	wantIs(t, open(`{`+exp+`,`+good+`}`), session.ErrCookieOpen)
	wantIs(t, open(`{"expiresAt":0,"kind":"sign-in",`+good+`}`), session.ErrCookieExpired)
}

func stateTheSealedChallengeHoldsNoPlainValue(t *testing.T, h RingHarness) {
	t.Helper()

	in := sampleChallenge(h.Clock.Now())

	v, err := h.Ring.StateSealer().SealChallenge(t.Context(), in)
	wantOK(t, err)

	if len(v) > session.MaxCookieValue {
		t.Fatalf("the sealed challenge has %d bytes, over %d", len(v), session.MaxCookieValue)
	}

	if strings.Contains(v, base64.StdEncoding.EncodeToString(in.Challenge[:])[:16]) {
		t.Fatal("the sealed challenge holds the plain challenge")
	}
}

func stateNonceRoundTrip(t *testing.T, h RingHarness) {
	t.Helper()

	now := ms(h.Clock.Now())

	v, err := h.Ring.StateSealer().SealNonce(t.Context(), now)
	wantOK(t, err)

	got, err := h.Ring.StateSealer().OpenNonce(t.Context(), v, now)
	wantOK(t, err)

	if !got.Equal(now) {
		t.Fatalf("OpenNonce = %v, want %v", got, now)
	}
}

func stateANonceOlderThanTheWindowIsStale(t *testing.T, h RingHarness) {
	t.Helper()

	now := ms(h.Clock.Now())

	v, err := h.Ring.StateSealer().SealNonce(t.Context(), now)
	wantOK(t, err)

	_, err = h.Ring.StateSealer().OpenNonce(t.Context(), v, now.Add(session.NonceWindow))
	wantOK(t, err)

	_, err = h.Ring.StateSealer().OpenNonce(t.Context(), v, now.Add(session.NonceWindow+time.Millisecond))
	wantIs(t, err, session.ErrNonceStale)
}

func stateANonceUpTo5SecondsAheadOpens(t *testing.T, h RingHarness) {
	t.Helper()

	now := ms(h.Clock.Now())

	v, err := h.Ring.StateSealer().SealNonce(t.Context(), now.Add(session.NonceFutureTolerance))
	wantOK(t, err)

	_, err = h.Ring.StateSealer().OpenNonce(t.Context(), v, now)
	wantOK(t, err)
}

func stateANonceMoreThan5SecondsAheadIsStale(t *testing.T, h RingHarness) {
	t.Helper()

	now := ms(h.Clock.Now())

	v, err := h.Ring.StateSealer().SealNonce(t.Context(),
		now.Add(session.NonceFutureTolerance+time.Millisecond))
	wantOK(t, err)

	_, err = h.Ring.StateSealer().OpenNonce(t.Context(), v, now)
	wantIs(t, err, session.ErrNonceStale)
}

// stateSignInAcrossRestore leaves two replicas with the old ring. Neither
// waits for the scheduled reload. A normal rotation preserves the request.
func stateSignInAcrossRestore(t *testing.T, h RingHarness) {
	t.Helper()
	ctx := t.Context()
	other := h.NewReplica(t, h.Clock, 0)
	claims := sampleRequest(h.Clock.Now())
	raw, err := h.Ring.StateSealer().SealRequest(ctx, claims)
	if err != nil {
		t.Fatalf("seal request: %v", err)
	}
	id := h.NewestID(t)
	h.Rotate(t, false)
	_, got, err := other.StateSealer().OpenBoundRequest(ctx, raw, h.Clock.Now())
	if err != nil || got != id {
		t.Fatalf("request after rotation: correct version %t, error %v", got == id, err)
	}
	h.Store.Empty()
	next, err := h.Ring.StateSealer().SealRequest(ctx, claims)
	if err != nil {
		t.Fatalf("first request after restore: %v", err)
	}
	_, err = other.StateSealer().OpenRequest(ctx, raw, h.Clock.Now())
	if !errors.Is(err, session.ErrCookieKeyUnknown) {
		t.Fatalf("old request: %v, want unknown key", err)
	}
	if _, err = other.StateSealer().OpenRequest(ctx, next, h.Clock.Now()); err != nil {
		t.Fatalf("new request: %v", err)
	}
}

func stateSignInRequestRoundTrip(t *testing.T, h RingHarness) {
	t.Helper()

	in := sampleRequest(h.Clock.Now())

	v, err := h.Ring.StateSealer().SealRequest(t.Context(), in)
	wantOK(t, err)

	got, err := h.Ring.StateSealer().OpenRequest(t.Context(), v, h.Clock.Now())
	wantOK(t, err)

	if !reflect.DeepEqual(got, in) {
		t.Fatalf("OpenRequest = %+v, want %+v", got, in)
	}
}

func statePendingRoundTrip(t *testing.T, h RingHarness) {
	t.Helper()

	in := samplePending(h.Clock.Now())

	v, err := h.Ring.StateSealer().SealPending(t.Context(), in)
	wantOK(t, err)

	got, err := h.Ring.StateSealer().OpenPending(t.Context(), v, h.Clock.Now())
	wantOK(t, err)

	if !reflect.DeepEqual(got, in) {
		t.Fatalf("OpenPending = %+v, want %+v", got, in)
	}
}

func stateASignInRequestAfterItsExpiryIsExpired(t *testing.T, h RingHarness) {
	t.Helper()

	in := sampleRequest(h.Clock.Now())

	v, err := h.Ring.StateSealer().SealRequest(t.Context(), in)
	wantOK(t, err)

	_, err = h.Ring.StateSealer().OpenRequest(t.Context(), v, in.Request.ExpiresAt)
	wantIs(t, err, session.ErrCookieExpired)
}

func stateAPendingSignInAfterItsExpiryIsExpired(t *testing.T, h RingHarness) {
	t.Helper()

	in := samplePending(h.Clock.Now())

	v, err := h.Ring.StateSealer().SealPending(t.Context(), in)
	wantOK(t, err)

	_, err = h.Ring.StateSealer().OpenPending(t.Context(), v, in.ExpiresAt)
	wantIs(t, err, session.ErrCookieExpired)
}

func stateTheSealedRequestHoldsTheStateDigestNotThePlainState(t *testing.T, _ RingHarness) {
	t.Helper()

	got := reflect.TypeFor[session.RequestClaims]()
	if _, ok := got.FieldByName("State"); ok {
		t.Fatal("RequestClaims has a field State")
	}

	if f, _ := got.FieldByName("StateDigest"); f.Type != reflect.TypeFor[session.Digest]() {
		t.Fatalf("StateDigest is %v, want session.Digest", f.Type)
	}
}

func stateTheSealedRequestHoldsNoPlainNonceOrVerifier(t *testing.T, h RingHarness) {
	t.Helper()

	in := sampleRequest(h.Clock.Now())

	v, err := h.Ring.StateSealer().SealRequest(t.Context(), in)
	wantOK(t, err)

	if strings.Contains(v, in.Request.Nonce) || strings.Contains(v, in.Request.Verifier) ||
		strings.Contains(v, "nnnnnnnn") || strings.Contains(v, "vvvvvvvv") {
		t.Fatal("the sealed request holds the plain nonce or verifier")
	}
}

func stateAnErrorHoldsNoPartOfTheValue(t *testing.T, h RingHarness) {
	t.Helper()

	for name, k := range stateKinds() {
		v := k.seal(t, h)

		for _, raw := range []string{changeOneByte(v), withKeyID(v, unknownID)} {
			err := k.open(t.Context(), h, raw)
			if err == nil || strings.Contains(err.Error(), bodyOf(raw)[:16]) {
				t.Fatalf("%s: error %v holds a part of the value", name, err)
			}
		}
	}
}

func stateAMACTokenInTheCookieFormDoesNotOpenAsStateOrNonce(t *testing.T, h RingHarness) {
	t.Helper()

	raw := macTokenInCookieForm(t, h)

	for _, name := range []string{"request", "pending", "challenge", "nonce"} {
		wantOpenRefused(t, stateKinds()[name].open(t.Context(), h, raw))
	}
}
