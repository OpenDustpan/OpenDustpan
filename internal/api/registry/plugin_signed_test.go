package registry_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const signedBase = "/api/dustpan/v1/plugin-downloads/"

// issue returns the token of a signed URL of version providerVersion of the
// plugin of p, for the subject reader.
func issue(t *testing.T, p publishedPlugin) string {
	t.Helper()

	return issueFor(t, p, "reader")
}

// issueFor is issue for the subject.
func issueFor(t *testing.T, p publishedPlugin, subject string) string {
	t.Helper()

	var c service.Caller

	c.Principal.Subject, c.Principal.Kind = subject, identity.KindPerson
	c.By.Channel, c.By.Kind, c.By.Outcome = audit.ChannelAPI, audit.KindToolOperation, audit.OutcomeSuccess

	pkg, err := p.f.service.ResolvePluginPackage(t.Context(), &c, service.PluginPackageRequest{
		Namespace: "acme", Name: pluginName, Version: providerVersion,
	})
	if err != nil {
		t.Fatalf("ResolvePluginPackage: %v", err)
	}

	return pkg.URL.Token
}

// TestSignedPluginDownload_NoAuthHeaderNeeded downloads the archive with the
// token of a reader and no Authorization header.
func TestSignedPluginDownload_NoAuthHeaderNeeded(t *testing.T) {
	t.Parallel()

	p := newPublishedPlugin(t)
	token := issue(t, p)

	got := p.f.call(t, "", http.MethodGet, signedBase+token+"/"+pulumiArchive, nil)
	wantCode(t, "signed download", got, http.StatusOK)

	sum := sha256.Sum256(p.archive)
	if !bytes.Equal([]byte(got.body), p.archive) ||
		got.header.Get("X-Dustpan-Archive-Sha256") != hex.EncodeToString(sum[:]) ||
		got.header.Get("Cache-Control") != "no-store" ||
		got.header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("signed download = %v", got.header)
	}

	// The token route sends the same digest header.
	plain := p.f.call(t, "reader", http.MethodGet, p.target, nil)
	if plain.header.Get("X-Dustpan-Archive-Sha256") != hex.EncodeToString(sum[:]) {
		t.Fatal("the token route sends no archive digest header")
	}

	// No entry of the download holds the token or its MAC.
	mac := token[strings.LastIndexByte(token, '.')+1:]
	for _, scope := range []namespace.Name{"acme", audit.ServerScope} {
		page, err := p.f.store.List(t.Context(), scope, audit.Page{Size: 100, Before: 0})
		if err != nil {
			t.Fatal(err)
		}

		for i := range page.Entries {
			if text := entryText(page.Entries[i]); strings.Contains(text, mac) {
				t.Fatalf("an entry of %s holds the MAC of the token", scope)
			}
		}
	}
}

// workloadAuthz gives each subject that testAuthz does not know the grants of
// reader.
type workloadAuthz struct{ testAuthz }

func (a workloadAuthz) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if len(grantsOf(p.Subject)) == 0 {
		p.Subject = "reader"
	}

	return a.testAuthz.Authorize(ctx, p, action, obj)
}

// TestSignedPluginDownload_WorkloadSubjects downloads with the URL of a
// workload whose subject is a SPIFFE ID, and of the longest subject of a
// principal record. The allowlist of the route lets each token through.
func TestSignedPluginDownload_WorkloadSubjects(t *testing.T) {
	t.Parallel()

	p := publishPluginIn(t, newFixtureWithAuthorizers(t, workloadAuthz{testAuthz{deny: nil}}, nil))

	for _, subject := range []string{"spiffe://example.org/ns/ci/sa/deployer", strings.Repeat("s", 255)} {
		got := p.f.call(t, "", http.MethodGet, signedBase+issueFor(t, p, subject)+"/"+pulumiArchive, nil)
		if got.code != http.StatusOK || !bytes.Equal([]byte(got.body), p.archive) {
			t.Errorf("download for %.40s = %d, want 200", subject, got.code)
		}
	}
}

// pulumiArchive is the archive name that the Pulumi CLI appends for
// linux-amd64.
const pulumiArchive = "pulumi-resource-" + pluginName + "-v" + providerVersion + "-linux-amd64.tar.gz"

// TestSignedPluginDownload_HostileToken sends tokens and names that do not
// verify. Each gets 403 registry.signature-invalid, no byte of the archive
// and a denied entry with no part of the token.
func TestSignedPluginDownload_HostileToken(t *testing.T) {
	t.Parallel()

	p := newPublishedPlugin(t)
	token := issue(t, p)
	parts := strings.Split(token, ".")

	changed := []byte(parts[3])
	changed[0] ^= 1

	for name, target := range map[string]string{
		"another plugin":         signedBase + token + "/pulumi-resource-ledger-v1.0.0-linux-amd64.tar.gz",
		"another version":        signedBase + token + "/pulumi-resource-payments-v9.0.0-linux-amd64.tar.gz",
		"a changed MAC":          signedBase + strings.Join(append(parts[:3:3], string(changed)), ".") + "/" + pulumiArchive,
		"the prefix of a cookie": signedBase + "v1" + strings.TrimPrefix(token, "pu1") + "/" + pulumiArchive,
		"a long token":           signedBase + token + strings.Repeat("A", 1100) + "/" + pulumiArchive,
		"a name that leaves":     signedBase + token + "/%2e%2e%2fsecret",
		"no token":               signedBase + "x/" + pulumiArchive,
	} {
		got := p.f.call(t, "", http.MethodGet, target, nil)
		if got.code != http.StatusForbidden || !strings.Contains(got.body, "registry.signature-invalid") ||
			bytes.Contains([]byte(got.body), p.archive) {
			t.Errorf("%s = %d %s, want 403 registry.signature-invalid", name, got.code, got.body)
		}
	}

	page, err := p.f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatal(err)
	}

	denied := 0

	for i := range page.Entries {
		e := page.Entries[i]
		if e.Subject == "registry-plugin-url" && e.Outcome == audit.OutcomeDenied {
			denied++
		}

		if strings.Contains(entryText(e), parts[3]) || strings.Contains(entryText(e), parts[2]) {
			t.Fatal("an entry holds a part of the token")
		}
	}

	if denied == 0 {
		t.Fatal("no denied entry of the signed URL check")
	}
}

// TestSignedPluginDownload_RevokedAfterIssue revokes the version after the
// issue: the download gets 409 and no byte.
func TestSignedPluginDownload_RevokedAfterIssue(t *testing.T) {
	t.Parallel()

	p := newPublishedPlugin(t)
	token := issue(t, p)

	wantCode(t, "revoke", p.f.call(t, "admin", http.MethodPost, lifecyclePath+"/revoke",
		[]byte(`{"reason":"unsafe"}`)), http.StatusNoContent)

	got := p.f.call(t, "", http.MethodGet, signedBase+token+"/"+pulumiArchive, nil)
	if got.code != http.StatusConflict || bytes.Contains([]byte(got.body), p.archive) {
		t.Fatalf("download of a revoked version = %d %s, want 409", got.code, got.body)
	}
}

// switchAuthz allows the read action of reader until off is set.
type switchAuthz struct {
	off *atomic.Bool
}

func (a switchAuthz) Authorize(
	ctx context.Context,
	p identity.Principal,
	action identity.Action,
	obj identity.Object,
) error {
	if a.off.Load() && p.Subject == "reader" {
		var nobody identity.Principal

		nobody.Subject = "nobody"

		return testAuthz{deny: nil}.Authorize(ctx, nobody, action, obj)
	}

	return testAuthz{deny: nil}.Authorize(ctx, p, action, obj)
}

func (switchAuthz) ListObjects(_ context.Context, p identity.Principal, _ identity.Action) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}

// TestSignedPluginDownload_IssuerReauthorized revokes the read grant of the
// issuer after the issue: the download gets 404 and no byte.
func TestSignedPluginDownload_IssuerReauthorized(t *testing.T) {
	t.Parallel()

	off := &atomic.Bool{}
	p := publishPluginIn(t, newFixtureWithAuthorizers(t, switchAuthz{off: off}, nil))
	token := issue(t, p)

	off.Store(true)

	got := p.f.call(t, "", http.MethodGet, signedBase+token+"/"+pulumiArchive, nil)
	if got.code != http.StatusNotFound || bytes.Contains([]byte(got.body), p.archive) {
		t.Fatalf("download after the grant ended = %d %s, want 404", got.code, got.body)
	}
}

// TestSignedPluginDownload_NoSigner sends a token to a server with no
// signer. A token outside the form gets 403 from the check of the handler,
// as if the signer did not exist. A token in the form gets 503 with
// Retry-After and a denied entry: the server cannot check it.
func TestSignedPluginDownload_NoSigner(t *testing.T) {
	t.Parallel()

	f := newFixtureWithSigner(t, nil, fixtureAuthorizers(nil, nil, nil))

	outside := f.call(t, "", http.MethodGet, signedBase+"x/"+pulumiArchive, nil)
	wantCode(t, "a token outside the form", outside, http.StatusForbidden)

	// The server has no signer, so only the handler can answer 403. The first
	// token passes the allowlist, and only the length check refuses it. The
	// second one is over the bound of the allowlist and over the length.
	head := "pu1.sk-aaaaaaaaaaaaaaaaaaaa."
	tail := "." + strings.Repeat("A", 43) + "/" + pulumiArchive

	for name, payload := range map[string]int{"token length": 1000, "payload length": 1001} {
		got := f.call(t, "", http.MethodGet, signedBase+head+strings.Repeat("A", payload)+tail, nil)
		wantCode(t, "a token over the bound of the "+name, got, http.StatusForbidden)
	}

	inForm := signedBase + "pu1.sk-aaaaaaaaaaaaaaaaaaaa.AAAA." + strings.Repeat("A", 43) + "/" + pulumiArchive

	got := f.call(t, "", http.MethodGet, inForm, nil)
	if got.code != http.StatusServiceUnavailable || got.header.Get("Retry-After") != "60" ||
		!strings.Contains(got.body, "secret.key-not-configured") {
		t.Fatalf("download with no signer = %d %v %s, want 503", got.code, got.header, got.body)
	}

	page, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatal(err)
	}

	denied := 0

	for i := range page.Entries {
		if page.Entries[i].Subject == "registry-plugin-url" {
			denied++
		}
	}

	// The denial limiter writes the first refusal of a client in a window and
	// counts the others.
	if denied == 0 {
		t.Fatal("no denied entry of the signed URL check")
	}
}
