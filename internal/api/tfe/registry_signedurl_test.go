package tfe_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// newURLKeys returns the purpose keys of a new session key ring whose clock
// stays at one time, so the ring never goes stale during a long test run.
func newURLKeys(t *testing.T) sessionkeysvc.RingPurposeKeys {
	t.Helper()

	return sessionkeytest.NewRingHarness(t).Ring.PurposeKeys()
}

// withKeys returns a fixture of f that verifies the URLs of f.
func withKeys(t *testing.T, f registryFixture) registryFixture {
	t.Helper()

	return buildRegistryFixtureKeys(t, registryParts{
		host: registryHost, authn: tokenAuthenticator{}, noGrants: false, authz: allowAll(), svc: nil, keys: f.keys,
		namespaces: nil,
	})
}

// fileURLOf returns the archive URL of the download document of f.
func fileURLOf(t *testing.T, f registryFixture) *url.URL {
	t.Helper()

	rec := f.get(t, downloadPath)
	if rec.Code != http.StatusOK {
		t.Fatalf("download document = %d %s", rec.Code, rec.Body.String())
	}

	var dl downloadURLWire
	if err := json.Unmarshal(rec.Body.Bytes(), &dl); err != nil {
		t.Fatalf("download: %v", err)
	}

	u, err := url.Parse(dl.DownloadURL)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	return u
}

// TestCrossInstanceURLVerifies signs a file URL on one instance and fetches
// the file on another instance: two rings over one key store, as two
// instances of one installation read one database.
func TestCrossInstanceURLVerifies(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	replica := h.NewReplica(t, h.Clock, 0)

	signer := buildRegistryFixtureKeys(t, registryParts{
		host:       registryHost,
		authn:      tokenAuthenticator{},
		noGrants:   false,
		authz:      allowAll(),
		svc:        nil,
		keys:       h.Ring.PurposeKeys(),
		namespaces: nil,
	})
	other := buildRegistryFixtureKeys(t, registryParts{
		host:       registryHost,
		authn:      tokenAuthenticator{},
		noGrants:   false,
		authz:      allowAll(),
		svc:        nil,
		keys:       replica.PurposeKeys(),
		namespaces: nil,
	})

	u := fileURLOf(t, signer)
	for _, member := range []string{"v", "kid", "expires", "sig"} {
		if !u.Query().Has(member) {
			t.Fatalf("the URL has no member %s", member)
		}
	}

	if !strings.HasPrefix(u.Query().Get("sig"), "rf1.") {
		t.Fatal("the signature has no purpose prefix")
	}

	got := other.serve(t, regReq{host: registryHost, target: u.RequestURI(), token: "", headers: nil})
	if got.Code != http.StatusOK || got.Body.String() != "zip" {
		t.Fatalf("fetch on the other instance = %d %s, want 200", got.Code, got.Body.String())
	}

	// A new version does not end a URL that an earlier version signed.
	h.Rotate(t, false)
	h.Advance(t, session.KeySealDelay)

	if err := replica.Reload(t.Context()); err != nil {
		t.Fatalf("Reload: %v", err)
	}

	got = other.serve(t, regReq{host: registryHost, target: u.RequestURI(), token: "", headers: nil})
	if got.Code != http.StatusOK {
		t.Fatalf("fetch after a new version = %d, want 200", got.Code)
	}
}

// TestRegistrySignedURLKeyRefusals sends URLs that the ring cannot verify to
// the verify step, as if every other layer had failed: a URL of another
// installation, a URL of a retired version, and a URL that names a key ID
// outside the form.
func TestRegistrySignedURLKeyRefusals(t *testing.T) {
	t.Parallel()

	t.Run("another installation", func(t *testing.T) {
		t.Parallel()

		foreign := buildRegistryFixtureKeys(t, registryParts{
			host: registryHost, authn: tokenAuthenticator{}, noGrants: false, authz: allowAll(), svc: nil,
			keys:       sessionkeytest.NewRingHarness(t).Ring.PurposeKeys(),
			namespaces: nil,
		})
		local := newRegistryFixture(t, registryHost, allowAll())

		requireSignatureRefused(t, local, fileURLOf(t, foreign).RequestURI())
	})

	t.Run("a retired version", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)
		f := buildRegistryFixtureKeys(t, registryParts{
			host:       registryHost,
			authn:      tokenAuthenticator{},
			noGrants:   false,
			authz:      allowAll(),
			svc:        nil,
			keys:       h.Ring.PurposeKeys(),
			namespaces: nil,
		})
		u := fileURLOf(t, f)

		h.Rotate(t, true)
		requireSignatureRefused(t, f, u.RequestURI())
	})

	t.Run("a key ID outside the form", func(t *testing.T) {
		t.Parallel()

		f := newRegistryFixture(t, registryHost, allowAll())
		u := fileURLOf(t, f)
		q := u.Query()
		q.Set("kid", "../sk-x")

		requireSignatureRefused(t, f, u.Path+"?"+q.Encode())
	})
}

// requireSignatureRefused fetches target from f and wants 403 with the code
// registry.signature-invalid, no file bytes, and one denied audit entry that
// holds no part of the query.
func requireSignatureRefused(t *testing.T, f registryFixture, target string) {
	t.Helper()

	before := len(auditEntries(f))

	got := f.serve(t, regReq{host: registryHost, target: target, token: "", headers: nil})
	if got.Code != http.StatusForbidden || !strings.Contains(got.Body.String(), "registry.signature-invalid") ||
		strings.Contains(got.Body.String(), "zip") {
		t.Fatalf("%s = %d %s, want 403 registry.signature-invalid", target, got.Code, got.Body.String())
	}

	entries := auditEntries(f)[before:]
	requireOneSignedURLDenial(t, entries, target)
}

// requireOneSignedURLDenial wants one denied entry of the signed URL check
// in entries, with no part of the signature of target. No credential names the
// caller, so the entry is in the installation scope.
func requireOneSignedURLDenial(t *testing.T, entries []audit.Entry, target string) {
	t.Helper()

	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied ||
		entries[0].Subject != "registry-signed-url" || entries[0].Namespace != audit.ServerScope {
		t.Fatalf("audit = %+v, want one denied entry of the signed URL check in the installation scope", entries)
	}

	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}

	if sig := u.Query().Get("sig"); sig != "" && strings.Contains(fmt.Sprintf("%+v", entries), sig) {
		t.Fatal("the audit entry holds the signature")
	}
}

// auditEntries returns a copy of the audit entries of f, oldest first.
func auditEntries(f registryFixture) []audit.Entry {
	f.audits.mu.Lock()
	defer f.audits.mu.Unlock()

	return append([]audit.Entry(nil), f.audits.entries...)
}

// TestRegistrySignedURLClockSkew signs on an instance whose clock is ahead
// and verifies on an instance with the fixture clock. A skew of 60 seconds is
// accepted. A URL whose expiry is further than the validity and the skew is
// refused, also with a valid MAC.
func TestRegistrySignedURLClockSkew(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		ahead time.Duration
		want  int
	}{
		{"a clock 60 seconds ahead", tfe.RegistryURLSkew, http.StatusOK},
		{"a clock 61 seconds ahead", tfe.RegistryURLSkew + time.Second, http.StatusForbidden},
		{"a clock one hour ahead", time.Hour, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			signer := newRegistryFixture(t, registryHost, allowAll())
			*signer.clock = signer.clock.Add(tc.ahead)
			verifier := withKeys(t, signer)

			target := fileURLOf(t, signer).RequestURI()
			if tc.want == http.StatusForbidden {
				requireSignatureRefused(t, verifier, target)

				return
			}

			got := verifier.serve(t, regReq{host: registryHost, target: target, token: "", headers: nil})
			if got.Code != tc.want {
				t.Fatalf("fetch = %d %s, want %d", got.Code, got.Body.String(), tc.want)
			}
		})
	}
}

// staleURLKeys answers ErrRingStale, as a ring whose reload from the
// database fails.
type staleURLKeys struct {
	tfe.URLKeys
}

func (staleURLKeys) SigningKey(context.Context, sessionkeysvc.Purpose) (sessionkeysvc.PurposeKey, error) {
	return sessionkeysvc.PurposeKey{}, session.ErrRingStale
}

func (staleURLKeys) VerifyingKey(context.Context, sessionkeysvc.Purpose, string) (sessionkeysvc.PurposeKey, error) {
	return sessionkeysvc.PurposeKey{}, session.ErrRingStale
}

// TestRegistrySignedURLRingStale answers 503 with Retry-After and makes no
// URL when the ring cannot give a key, on the download document, the mirror
// version document, the module download and the file route.
func TestRegistrySignedURLRingStale(t *testing.T) {
	t.Parallel()

	good := fileURLOf(t, newRegistryFixture(t, registryHost, allowAll())).RequestURI()
	stale := buildRegistryFixtureKeys(t, registryParts{
		host: registryHost, authn: tokenAuthenticator{}, noGrants: false, authz: allowAll(), svc: nil,
		keys:       staleURLKeys{URLKeys: newURLKeys(t)},
		namespaces: nil,
	})

	for _, target := range []string{
		downloadPath,
		"/v1/mirror/" + registryHost + "/acme/payments/1.0.0.json",
		moduleDownloadPath,
		good,
	} {
		got := stale.get(t, target)
		if got.Code != http.StatusServiceUnavailable || got.Header().Get("Retry-After") != "5" ||
			got.Header().Get("X-Terraform-Get") != "" || strings.Contains(got.Body.String(), "sig=") {
			t.Fatalf("%s = %d %v %s, want 503 with Retry-After 5", target, got.Code, got.Header(), got.Body.String())
		}
	}
}

// otherPurposeKeys signs with the plugin download purpose key of the same
// session key version, as a signer of another purpose would.
type otherPurposeKeys struct {
	tfe.URLKeys
}

func (k otherPurposeKeys) SigningKey(ctx context.Context, _ sessionkeysvc.Purpose) (sessionkeysvc.PurposeKey, error) {
	key, err := k.URLKeys.SigningKey(ctx, sessionkeysvc.PurposePluginDownloadURL())
	if err != nil {
		return key, fmt.Errorf("signing key: %w", err)
	}

	return key, nil
}

// TestRegistrySignedURLRefusesAnotherPurpose signs a file URL with the key of
// another purpose of the same session key version. The file route refuses
// it: a key for one purpose never verifies a URL of another purpose.
func TestRegistrySignedURLRefusesAnotherPurpose(t *testing.T) {
	t.Parallel()

	keys := newURLKeys(t)
	signer := buildRegistryFixtureKeys(t, registryParts{
		host: registryHost, authn: tokenAuthenticator{}, noGrants: false, authz: allowAll(), svc: nil,
		keys:       otherPurposeKeys{URLKeys: keys},
		namespaces: nil,
	})
	verifier := buildRegistryFixtureKeys(t, registryParts{
		host: registryHost, authn: tokenAuthenticator{}, noGrants: false, authz: allowAll(), svc: nil, keys: keys,
		namespaces: nil,
	})

	requireSignatureRefused(t, verifier, fileURLOf(t, signer).RequestURI())
}

// TestRegistrySignedURLRefusesAnUnreadableQuery proves that a valid signed URL
// with an added part that does not parse is refused, with an audit entry. The
// query check of the server leaves the file routes out and relies on this.
//
// Mutation: ignore the parse error in parseSigned. The file is then served, and
// the test fails.
func TestRegistrySignedURLRefusesAnUnreadableQuery(t *testing.T) {
	t.Parallel()

	for _, part := range []string{"x=a;b", "x=%zz"} {
		t.Run(part, func(t *testing.T) {
			t.Parallel()

			f := newRegistryFixture(t, registryHost, allowAll())
			requireSignatureRefused(t, f, fileURLOf(t, f).RequestURI()+"&"+part)
		})
	}
}
