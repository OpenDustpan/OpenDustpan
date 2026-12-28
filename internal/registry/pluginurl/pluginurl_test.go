package pluginurl_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/registry/pluginurl"
	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// clock is a clock that a test moves.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

// fixture is a signer over a new session key ring.
type fixture struct {
	h      sessionkeytest.RingHarness
	clock  *clock
	signer *pluginurl.Signer
}

func newFixture(t *testing.T) fixture {
	t.Helper()

	h := sessionkeytest.NewRingHarness(t)
	c := &clock{mu: sync.Mutex{}, now: time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)}

	s, err := pluginurl.NewSigner(h.Ring.PurposeKeys(), c.Now)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	return fixture{h: h, clock: c, signer: s}
}

const nsID = namespace.ID("ns-abcdefghij0123456789")

func claims(t *testing.T, plugin, version string) pluginurl.Claims {
	t.Helper()

	c, err := pluginurl.NewClaims(nsID, "acme", plugin, version,
		pluginurl.Issuer{PrincipalID: "prn-alice", Subject: "alice", Kind: identity.KindPerson, Admin: false})
	if err != nil {
		t.Fatalf("NewClaims: %v", err)
	}

	return c
}

func (f fixture) sign(t *testing.T) pluginurl.URL {
	t.Helper()

	u, err := f.signer.Sign(t.Context(), claims(t, "payments", "1.0.0"))
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	return u
}

const archive = "pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz"

func TestPluginURL_RoundTrip(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	u := f.sign(t)

	if !strings.HasPrefix(u.Token, "pu1.") || len(u.Token) > pluginurl.MaxTokenBytes {
		t.Fatalf("token %q has the wrong form", u.Token)
	}

	if !u.ExpiresAt.Equal(f.clock.Now().Add(pluginurl.Validity)) {
		t.Fatalf("expiry = %s", u.ExpiresAt)
	}

	for _, p := range [][2]string{{"linux", "amd64"}, {"darwin", "arm64"}, {"windows", "amd64"}} {
		v, err := f.signer.Verify(t.Context(), u.Token, "pulumi-resource-payments-v1.0.0-"+p[0]+"-"+p[1]+".tar.gz")
		if err != nil {
			t.Fatalf("Verify %v: %v", p, err)
		}

		requireVerified(t, v, u, pluginurl.Platform{OS: p[0], Arch: p[1]})
	}
}

// requireVerified checks each field of v against the URL u and platform p.
func requireVerified(t *testing.T, v pluginurl.Verified, u pluginurl.URL, p pluginurl.Platform) {
	t.Helper()

	got := []any{
		v.Platform(), v.NamespaceID(), v.Namespace(), v.Plugin(), v.Version(), v.Issuer().Subject,
		v.IssuanceID(), v.KeyID(),
	}
	want := []any{p, nsID, namespace.Name("acme"), "payments", "1.0.0", "alice", u.IssuanceID, u.KeyID}

	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("field %d = %v, want %v", i, got[i], want[i])
		}
	}
}

func TestPluginURL_ScopeAndExpiry(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		file    string
		advance time.Duration
		want    error
	}{
		{"another version", "pulumi-resource-payments-v1.0.1-linux-amd64.tar.gz", 0, pluginurl.ErrURLFileMismatch},
		{"another plugin", "pulumi-resource-ledger-v1.0.0-linux-amd64.tar.gz", 0, pluginurl.ErrURLFileMismatch},
		{"a longer plugin name", "pulumi-resource-payments-x-v1.0.0-linux-amd64.tar.gz", 0, pluginurl.ErrURLFileMismatch},
		{"no platform", "pulumi-resource-payments-v1.0.0.tar.gz", 0, pluginurl.ErrURLFileMismatch},
		{"a platform with a slash", "pulumi-resource-payments-v1.0.0-linux-a/b.tar.gz", 0, pluginurl.ErrURLFileMismatch},
		{"another suffix", "pulumi-resource-payments-v1.0.0-linux-amd64.zip", 0, pluginurl.ErrURLFileMismatch},
		{"at the expiry", archive, pluginurl.Validity, pluginurl.ErrURLExpired},
		{"after the expiry", archive, pluginurl.Validity + time.Second, pluginurl.ErrURLExpired},
		{"one hour before the issue", archive, -time.Hour, pluginurl.ErrURLExpired},
		{"61 seconds before the issue", archive, -pluginurl.ClockSkew - time.Second, pluginurl.ErrURLExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			u := f.sign(t)
			f.clock.add(tc.advance)

			_, err := f.signer.Verify(t.Context(), u.Token, tc.file)
			if !errors.Is(err, tc.want) || !errors.Is(err, pluginurl.ErrSignatureInvalid) {
				t.Fatalf("Verify = %v, want %v", err, tc.want)
			}
		})
	}

	// A verifying clock 60 seconds behind the issuing clock accepts the URL.
	f := newFixture(t)
	u := f.sign(t)
	f.clock.add(-pluginurl.ClockSkew)

	if _, err := f.signer.Verify(t.Context(), u.Token, archive); err != nil {
		t.Fatalf("Verify with a clock 60 seconds behind = %v", err)
	}
}

// tamper returns token with part i replaced by repl.
func tamper(token string, i int, repl string) string {
	parts := strings.Split(token, ".")
	parts[i] = repl

	return strings.Join(parts, ".")
}

func TestPluginURL_TokenAllowlist(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	u := f.sign(t)
	parts := strings.Split(u.Token, ".")

	for name, token := range map[string]string{
		"over the bound":    tamper(u.Token, 2, parts[2]+strings.Repeat("AAAA", (pluginurl.MaxTokenBytes+4-len(u.Token))/4+1)),
		"padding":           tamper(u.Token, 3, parts[3]+"="),
		"three parts":       strings.Join(parts[:3], "."),
		"five parts":        u.Token + ".x",
		"an empty MAC":      tamper(u.Token, 3, ""),
		"an empty payload":  tamper(u.Token, 2, ""),
		"a NUL":             tamper(u.Token, 2, parts[2]+"\x00"),
		"a percent":         tamper(u.Token, 2, parts[2]+"%00"),
		"a short MAC":       tamper(u.Token, 3, parts[3][:42]),
		"an empty token":    "",
		"a standard base64": tamper(u.Token, 3, strings.Repeat("+", 43)),
	} {
		_, err := f.signer.Verify(t.Context(), token, archive)
		if !errors.Is(err, pluginurl.ErrURLMalformed) {
			t.Errorf("%s: Verify = %v, want ErrURLMalformed", name, err)
		}
	}
}

func TestPluginURL_PrefixAndKeyID(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	u := f.sign(t)

	for name, token := range map[string]string{
		"the prefix of a session value": tamper(u.Token, 0, "v1"),
		"another format":                tamper(u.Token, 0, "pu2"),
		"a short key ID":                tamper(u.Token, 1, "sk-AAAA"),
		"a key ID of the wrong length":  tamper(u.Token, 1, u.KeyID+"a"),
		"a key ID with capitals":        tamper(u.Token, 1, strings.ToUpper(u.KeyID)),
	} {
		_, err := f.signer.Verify(t.Context(), token, archive)
		if !errors.Is(err, pluginurl.ErrURLMalformed) {
			t.Errorf("%s: Verify = %v, want ErrURLMalformed", name, err)
		}
	}
}

func TestPluginURL_MAC(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	u := f.sign(t)
	parts := strings.Split(u.Token, ".")

	payload, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}

	// Another version in the payload, with the MAC of the first one.
	moved := strings.Replace(string(payload), "5:1.0.0,", "5:1.0.1,", 1)
	if moved == string(payload) {
		t.Fatal("the payload holds no version field")
	}

	mac := []byte(parts[3])
	mac[0] ^= 1

	for name, token := range map[string]string{
		"another version": tamper(u.Token, 2, base64.RawURLEncoding.EncodeToString([]byte(moved))),
		"another MAC":     tamper(u.Token, 3, string(mac)),
	} {
		_, verifyErr := f.signer.Verify(t.Context(), token, "pulumi-resource-payments-v1.0.1-linux-amd64.tar.gz")
		if !errors.Is(verifyErr, pluginurl.ErrURLMAC) && !errors.Is(verifyErr, pluginurl.ErrURLMalformed) {
			t.Errorf("%s: Verify = %v, want ErrURLMAC", name, verifyErr)
		}
	}
}

func TestPluginURL_KeyUnknownOrRetired(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	u := f.sign(t)

	// A token of another installation names a key ID that this ring does not
	// hold.
	other := newFixture(t)
	if _, err := other.signer.Verify(t.Context(), u.Token, archive); !errors.Is(err, pluginurl.ErrURLKeyUnknown) {
		t.Fatalf("Verify on another ring = %v, want ErrURLKeyUnknown", err)
	}

	// A new version does not end the URL.
	f.h.Rotate(t, false)
	f.h.Advance(t, session.KeySealDelay)

	if _, err := f.signer.Verify(t.Context(), u.Token, archive); err != nil {
		t.Fatalf("Verify after a new version = %v", err)
	}

	// A retire of each version ends it.
	g := newFixture(t)
	w := g.sign(t)
	g.h.Rotate(t, true)

	if _, err := g.signer.Verify(t.Context(), w.Token, archive); !errors.Is(err, pluginurl.ErrURLKeyUnknown) {
		t.Fatalf("Verify after a retire = %v, want ErrURLKeyUnknown", err)
	}
}

// TestPluginURL_SessionValueIsNotAToken sends a sealed session value of the
// same ring to Verify.
func TestPluginURL_SessionValueIsNotAToken(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	now := f.h.Clock.Now().Truncate(time.Millisecond)

	var key [32]byte

	v, err := f.h.Ring.Sealer().SealRefresh(t.Context(), session.RefreshClaims{
		SignInAt: now.Add(-time.Hour), AuthTime: now.Add(-time.Hour), MFAAt: now.Add(-time.Hour),
		FreshAt: now.Add(-time.Minute), IdleDeadline: now.Add(time.Hour), AbsoluteDeadline: now.Add(2 * time.Hour),
		PrincipalID: "prn-alice", SignInID: "sin-abcdefghij0123456789", Provider: "oidc-main",
		FreshKind: session.FreshPasskey, Restriction: session.RestrictionNone, Generation: 1,
		RefreshKey: key, CSRF: session.CSRF(key), KeyID: "",
	})
	if err != nil {
		t.Fatalf("SealRefresh: %v", err)
	}

	if _, err := f.signer.Verify(t.Context(), v, archive); !errors.Is(err, pluginurl.ErrSignatureInvalid) {
		t.Fatalf("Verify of a session value = %v, want ErrSignatureInvalid", err)
	}

	// A token never opens as a session value.
	u := f.sign(t)
	if _, err := f.h.Ring.Sealer().OpenRefresh(t.Context(), u.Token); err == nil {
		t.Fatal("a plugin URL token opened as a session value")
	}
}

// staleKeys answers ErrRingStale, as a ring whose reload fails.
type staleKeys struct {
	sessionkeysvc.PurposeKeys
}

func (staleKeys) SigningKey(context.Context, sessionkeysvc.Purpose) (sessionkeysvc.PurposeKey, error) {
	return sessionkeysvc.PurposeKey{}, session.ErrRingStale
}

func (staleKeys) VerifyingKey(context.Context, sessionkeysvc.Purpose, string) (sessionkeysvc.PurposeKey, error) {
	return sessionkeysvc.PurposeKey{}, session.ErrRingStale
}

func TestPluginURL_RingStale(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	u := f.sign(t)

	stale, err := pluginurl.NewSigner(staleKeys{f.h.Ring.PurposeKeys()}, f.clock.Now)
	if err != nil {
		t.Fatal(err)
	}

	_, err = stale.Sign(t.Context(), claims(t, "payments", "1.0.0"))
	if !errors.Is(err, pluginurl.ErrUnavailable) {
		t.Fatalf("Sign = %v, want ErrUnavailable", err)
	}

	_, err = stale.Verify(t.Context(), u.Token, archive)
	if !errors.Is(err, pluginurl.ErrUnavailable) || errors.Is(err, pluginurl.ErrSignatureInvalid) {
		t.Fatalf("Verify = %v, want ErrUnavailable and not ErrSignatureInvalid", err)
	}
}

// shortKeys retire their versions after d.
type shortKeys struct {
	sessionkeysvc.PurposeKeys

	d time.Duration
}

func (k shortKeys) SealToRetire() time.Duration { return k.d }

func TestNewSigner_SealToRetire(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)

	short := shortKeys{PurposeKeys: h.Ring.PurposeKeys(), d: 360 * time.Second}
	if _, err := pluginurl.NewSigner(short, time.Now); !errors.Is(err, pluginurl.ErrInvalid) {
		t.Fatalf("NewSigner with 360 seconds = %v, want ErrInvalid", err)
	}

	short.d = 361 * time.Second
	if _, err := pluginurl.NewSigner(short, time.Now); err != nil {
		t.Fatalf("NewSigner with 361 seconds = %v", err)
	}

	if _, err := pluginurl.NewSigner(nil, time.Now); !errors.Is(err, pluginurl.ErrInvalid) {
		t.Fatalf("NewSigner with no keys = %v, want ErrInvalid", err)
	}
}

func TestNewClaims_Allowlists(t *testing.T) {
	t.Parallel()

	person := pluginurl.Issuer{PrincipalID: "prn-alice", Subject: "alice", Kind: identity.KindPerson, Admin: false}

	for name, tc := range map[string]struct {
		id      namespace.ID
		ns      namespace.Name
		plugin  string
		version string
		issuer  pluginurl.Issuer
	}{
		"a namespace ID outside its form": {"x", "acme", "payments", "1.0.0", person},
		"a namespace with capitals":       {nsID, "ACME", "payments", "1.0.0", person},
		"a plugin with a slash":           {nsID, "acme", "pay/ments", "1.0.0", person},
		"a plugin of 65 bytes":            {nsID, "acme", strings.Repeat("a", 65), "1.0.0", person},
		"a version with build metadata":   {nsID, "acme", "payments", "1.0.0+build", person},
		"latest":                          {nsID, "acme", "payments", "latest", person},
		"an issuer with a comma": {nsID, "acme", "payments", "1.0.0", pluginurl.Issuer{
			PrincipalID: "prn-alice", Subject: "a,b", Kind: identity.KindPerson, Admin: false,
		}},
		"an issuer that starts with a slash": {nsID, "acme", "payments", "1.0.0", pluginurl.Issuer{
			PrincipalID: "prn-alice", Subject: "/a", Kind: identity.KindPerson, Admin: false,
		}},
		"an issuer of 256 bytes": {nsID, "acme", "payments", "1.0.0", pluginurl.Issuer{
			PrincipalID: "prn-alice", Subject: strings.Repeat("a", 256), Kind: identity.KindPerson, Admin: false,
		}},
		"an issuer with a line break": {nsID, "acme", "payments", "1.0.0", pluginurl.Issuer{
			PrincipalID: "prn-alice", Subject: "a\nb", Kind: identity.KindPerson, Admin: false,
		}},
		"no issuer": {nsID, "acme", "payments", "1.0.0", pluginurl.Issuer{
			PrincipalID: "prn-alice", Subject: "", Kind: "", Admin: false,
		}},
		"no principal ID and no administrator": {nsID, "acme", "payments", "1.0.0", pluginurl.Issuer{
			PrincipalID: "", Subject: "alice", Kind: identity.KindPerson, Admin: false,
		}},
		"a principal ID of 65 bytes": {nsID, "acme", "payments", "1.0.0", pluginurl.Issuer{
			PrincipalID: strings.Repeat("a", 65), Subject: "alice", Kind: identity.KindPerson, Admin: false,
		}},
		"a principal ID with a line break": {nsID, "acme", "payments", "1.0.0", pluginurl.Issuer{
			PrincipalID: "prn-a\n", Subject: "alice", Kind: identity.KindPerson, Admin: false,
		}},
	} {
		if _, err := pluginurl.NewClaims(tc.id, tc.ns, tc.plugin, tc.version, tc.issuer); !errors.Is(err,
			pluginurl.ErrInvalid) {
			t.Errorf("%s: NewClaims = %v, want ErrInvalid", name, err)
		}
	}

	// Defense in depth: Sign refuses the zero Claims.
	f := newFixture(t)
	if _, err := f.signer.Sign(t.Context(), pluginurl.Claims{}); !errors.Is(err, pluginurl.ErrInvalid) {
		t.Fatalf("Sign of the zero claims = %v, want ErrInvalid", err)
	}
}

// TestPluginURL_PrincipalSubjects signs and verifies a URL for each form of
// subject that a principal record can have, and for the longest claims. Each
// principal that holds the read action gets a URL.
func TestPluginURL_PrincipalSubjects(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", 64)

	for name, tc := range map[string]struct{ subject, ns, plugin, version string }{
		"a SPIFFE ID":  {"spiffe://example.org/ns/ci/sa/deployer", "acme", "payments", "1.0.0"},
		"an email":     {"alice+ci@example.com", "acme", "payments", "1.0.0"},
		"a provider":   {"oidc-main:sub_1", "acme", "payments", "1.0.0"},
		"the longest":  {strings.Repeat("s", 255), long, long, "1.0.0-" + strings.Repeat("b", 58)},
		"one byte":     {"a", "acme", "payments", "1.0.0"},
		"a bootstrap":  {"admin-2", "acme", "payments", "1.0.0"},
		"housekeeping": {"housekeeping:sweeps", "acme", "payments", "1.0.0"},
	} {
		f := newFixture(t)

		c, err := pluginurl.NewClaims(nsID, namespace.Name(tc.ns), tc.plugin, tc.version,
			pluginurl.Issuer{PrincipalID: long, Subject: tc.subject, Kind: identity.KindWorkload, Admin: false})
		if err != nil {
			t.Errorf("%s: NewClaims: %v", name, err)

			continue
		}

		u, err := f.signer.Sign(t.Context(), c)
		if err != nil {
			t.Errorf("%s: Sign: %v", name, err)

			continue
		}

		file := "pulumi-resource-" + tc.plugin + "-v" + tc.version + "-linux-amd64.tar.gz"

		v, err := f.signer.Verify(t.Context(), u.Token, file)
		if err != nil || v.Issuer().Subject != tc.subject || v.Issuer().PrincipalID != long {
			t.Errorf("%s: Verify = %+v, %v", name, v.Issuer(), err)
		}
	}
}

// TestPluginURL_NoKeyBytes checks that no exported type of the package holds
// a slice that could carry a key, and that no exported method takes a purpose
// or returns a slice.
func TestPluginURL_NoKeyBytes(t *testing.T) {
	t.Parallel()

	for _, typ := range []reflect.Type{
		reflect.TypeFor[pluginurl.Signer](), reflect.TypeFor[pluginurl.URL](),
		reflect.TypeFor[pluginurl.Verified](), reflect.TypeFor[pluginurl.Claims](),
	} {
		for f := range typ.Fields() {
			if f.IsExported() && f.Type.Kind() == reflect.Slice {
				t.Errorf("%s.%s is an exported slice", typ, f.Name)
			}
		}

		checkMethods(t, typ)
		checkMethods(t, reflect.PointerTo(typ))
	}
}

// checkMethods fails t for a method of typ that takes a purpose or returns a
// slice.
func checkMethods(t *testing.T, typ reflect.Type) {
	t.Helper()

	for m := range typ.Methods() {
		for in := range m.Type.Ins() {
			if in == reflect.TypeFor[sessionkeysvc.Purpose]() {
				t.Errorf("%s.%s takes a purpose", typ, m.Name)
			}
		}

		for out := range m.Type.Outs() {
			if out.Kind() == reflect.Slice {
				t.Errorf("%s.%s returns a slice", typ, m.Name)
			}
		}
	}
}

// otherPurposeKeys signs with the registry file purpose key of the same
// session key version, as a signer of another purpose would.
type otherPurposeKeys struct {
	sessionkeysvc.PurposeKeys
}

func (k otherPurposeKeys) SigningKey(ctx context.Context, _ sessionkeysvc.Purpose) (sessionkeysvc.PurposeKey, error) {
	key, err := k.PurposeKeys.SigningKey(ctx, sessionkeysvc.PurposeRegistryFileURL())
	if err != nil {
		return key, fmt.Errorf("signing key: %w", err)
	}

	return key, nil
}

// TestPluginURL_AnotherPurposeDoesNotVerify signs a token with the key of
// another purpose of the same session key version. Verify refuses it: a key
// for one purpose never verifies a URL of another purpose.
func TestPluginURL_AnotherPurposeDoesNotVerify(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	other, err := pluginurl.NewSigner(otherPurposeKeys{f.h.Ring.PurposeKeys()}, f.clock.Now)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	u, err := other.Sign(t.Context(), claims(t, "payments", "1.0.0"))
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	if _, err := f.signer.Verify(t.Context(), u.Token, archive); !errors.Is(err, pluginurl.ErrURLMAC) {
		t.Fatalf("Verify of a token of another purpose = %v, want ErrURLMAC", err)
	}
}

// TestNewClaims_SubjectIsAPrincipalSubject proves that a claim takes the
// form of the subjects of a principal record, and no other form: the two
// packages each hold the pattern, and they must not drift apart.
// ValidateSubject also refuses reserved subjects, which a claim accepts. This
// test sends none.
func TestNewClaims_SubjectIsAPrincipalSubject(t *testing.T) {
	t.Parallel()

	check := func(subject string) {
		_, err := pluginurl.NewClaims("ns-abcdefghij0123456789", "acme", "payments", "1.0.0",
			pluginurl.Issuer{PrincipalID: "prn-alice", Subject: subject, Kind: identity.KindPerson, Admin: false})
		if want := principal.ValidateSubject(subject); (err == nil) != (want == nil) {
			t.Errorf("subject %q: claims = %v, principal record = %v", subject, err, want)
		}
	}

	for _, subject := range []string{
		"", "a", "9", strings.Repeat("s", 255), strings.Repeat("s", 256), "spiffe://example.org/ns/ci",
		"corp:alice@example.com", "a+b", "a\n", "\na", "a b", "a\x00", "é", "a%2f", "a\\b",
	} {
		check(subject)
	}

	// Each ASCII character at the start and inside.
	for c := range 128 {
		check(string(rune(c)) + "x")
		check("x" + string(rune(c)))
	}
}

// TestPluginURL_OldPayload proves that a payload with a good MAC and no field
// for the principal ID is refused: its URL is bound to no principal record.
func TestPluginURL_OldPayload(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	key, err := f.h.Ring.PurposeKeys().SigningKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL())
	if err != nil {
		t.Fatalf("SigningKey: %v", err)
	}

	fields := []string{
		nsID.String(), "acme", "payments", "1.0.0", strconv.FormatInt(f.clock.Now().Add(time.Minute).Unix(), 10),
		"alice", "person", "0", strings.Repeat("a", 32), "prn-alice",
	}

	for _, count := range []int{9, 10} {
		var payload strings.Builder
		for _, field := range fields[:count] {
			payload.WriteString(strconv.Itoa(len(field)) + ":" + field + ",")
		}

		token := "pu1." + key.KeyID() + "." + base64.RawURLEncoding.EncodeToString([]byte(payload.String())) + "." +
			base64.RawURLEncoding.EncodeToString(key.MAC([]byte("pu1\x00"+payload.String())))

		_, err := f.signer.Verify(t.Context(), token, archive)
		if old := count == 9; errors.Is(err, pluginurl.ErrURLMalformed) != old || (err == nil) == old {
			t.Errorf("Verify of a payload with %d fields = %v", count, err)
		}
	}
}
