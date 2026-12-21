package registry_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// pluginNameRule is the name rule that a refused plugin name answers.
const pluginNameRule = "use lowercase letters, digits and single dashes, with no dash at the start or the end"

// unauthenticatedReason is the reason of the audit entry of a download with no
// valid access token.
const unauthenticatedReason = "plugin download without a valid access token"

// unauthenticatedPublishReason is the reason of the audit entry of a publish
// with no valid access token.
const unauthenticatedPublishReason = "plugin publish without a valid access token"

// readCounter wraps the registry store of a fixture and counts the calls that
// read or write a release, so a test can prove that a refused request never
// reaches the release store.
type readCounter struct {
	registry.Store

	gets, lists, publishes atomic.Int64
}

// Publish counts the call and passes it to the wrapped store.
func (c *readCounter) Publish(
	ctx context.Context, r registry.Release, hold registry.BlobHold, fence namespace.Fence, e audit.Entry,
) error {
	c.publishes.Add(1)

	return c.Store.Publish(ctx, r, hold, fence, e)
}

// Get counts the call and passes it to the wrapped store.
func (c *readCounter) Get(ctx context.Context, addr registry.Address, version string) (registry.Release, error) {
	c.gets.Add(1)

	return c.Store.Get(ctx, addr, version)
}

// List counts the call and passes it to the wrapped store.
func (c *readCounter) List(ctx context.Context, addr registry.Address) ([]registry.Release, error) {
	c.lists.Add(1)

	return c.Store.List(ctx, addr)
}

// countReleaseCalls puts a readCounter in front of the release store of f. Call
// it before the first request that runs in parallel.
func countReleaseCalls(f fixture) *readCounter {
	c := &readCounter{Store: f.registry.Store, gets: atomic.Int64{}, lists: atomic.Int64{}, publishes: atomic.Int64{}}
	f.registry.Store = c

	return c
}

// TestPluginRoutes_PublishRefusesBadName proves that the publish route refuses
// a plugin name with uppercase letters or a leading dash: 400 with the name
// rule, and no release is stored.
func TestPluginRoutes_PublishRefusesBadName(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"AwsExtra", "-aws"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			sg := pgpfixture.NewSigner(t)
			f.trust(t, "acme", sg)

			body := f.publishPluginBody(t, buildPluginSet(t, sg))
			counter := countReleaseCalls(f)

			got := f.call(t, "admin", http.MethodPut, base+"/plugins/"+name+"/versions/"+providerVersion, body)
			wantCode(t, "publish "+name, got, http.StatusBadRequest)

			if !strings.Contains(got.body, pluginNameRule) {
				t.Errorf("body %q lacks the name rule %q", got.body, pluginNameRule)
			}

			if n := counter.publishes.Load(); n != 0 {
				t.Errorf("the release store got %d publish calls, want 0", n)
			}

			addrs, _, err := f.store.Registry().Addresses(t.Context(), "acme", registry.KindPlugin, "", 100)
			if err != nil {
				t.Fatalf("list the plugin addresses: %v", err)
			}

			if len(addrs) != 0 {
				t.Errorf("stored plugin addresses = %v, want none", addrs)
			}

			checkBadNameEntry(t, f, name)
		})
	}
}

// malformedPublishReason is the reason of the audit entry of a plugin publish
// whose body cannot be read or decoded.
const malformedPublishReason = "plugin publish with a body that is not valid"

// TestPluginRoutes_MalformedPublishBodyWritesEntry proves that a plugin publish
// from a caller with the publish action, with a body that is not valid JSON,
// answers 400, stores no release and writes exactly one denied publish entry of
// the caller with the fixed reason, and that the entry holds no text of the body.
func TestPluginRoutes_MalformedPublishBodyWritesEntry(t *testing.T) {
	t.Parallel()

	const bodyText = "files-marker-7f3a"

	for _, tt := range []struct {
		name string
		body string
	}{
		{"not JSON", "{" + bodyText},
		{"JSON of the wrong type", `["` + bodyText + `"]`},
		{"an unknown field", `{"` + bodyText + `": 1}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			counter := countReleaseCalls(f)

			got := f.call(t, "admin", http.MethodPut, pluginVersionTarget, []byte(tt.body))
			wantCode(t, "publish with a malformed body", got, http.StatusBadRequest)

			if n := counter.publishes.Load(); n != 0 {
				t.Errorf("the release store got %d publish calls, want 0", n)
			}

			matched := deniedEntriesIn(t, f, "acme", malformedPublishReason)
			if len(matched) != 1 {
				t.Fatalf("got %d denied entries with the reason %q, want 1: %+v",
					len(matched), malformedPublishReason, matched)
			}

			e := matched[0]
			if e.Subject != "admin" || e.Action != string(pub) {
				t.Errorf("subject, action = %q, %q, want admin, %q", e.Subject, e.Action, pub)
			}

			if text := entryText(e); strings.Contains(text, bodyText) {
				t.Errorf("the audit entry holds text of the body: %s", text)
			}
		})
	}
}

// checkBadNameEntry checks that the refused publish wrote exactly one denied
// entry for the publish action in the namespace acme, with the reason class
// "request", and that the entry holds neither the refused name nor a secret of
// the request body.
func checkBadNameEntry(t *testing.T, f fixture, name string) {
	t.Helper()

	page, err := f.store.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	var matched []audit.Entry

	for i := range page.Entries {
		e := page.Entries[i]
		if e.Outcome == audit.OutcomeDenied && e.Action == string(pub) {
			matched = append(matched, e)
		}
	}

	if len(matched) != 1 {
		t.Fatalf("got %d denied publish entries, want 1: %+v", len(matched), matched)
	}

	e := matched[0]
	if e.Reason != "request" || e.Subject != "admin" {
		t.Errorf("reason, subject = %q, %q, want request, admin", e.Reason, e.Subject)
	}

	if text := entryText(e); strings.Contains(text, name) {
		t.Errorf("the audit entry holds the refused name %q: %s", name, text)
	}
}

// TestPluginRoutes_UnauthenticatedDownloadEntry proves that a download with no
// valid access token answers 401 and writes exactly one denied audit entry of
// the anonymous subject with the registry read action, and that the entry holds
// no byte of the token.
func TestPluginRoutes_UnauthenticatedDownloadEntry(t *testing.T) {
	t.Parallel()

	sum := sha256.Sum256([]byte(t.Name()))
	invalidToken := "odp" + hex.EncodeToString(sum[:])

	tests := []struct {
		name, token string
	}{
		{"no Authorization header", ""},
		{"an invalid token", invalidToken},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p := newPublishedPlugin(t)

			got := p.f.call(t, tt.token, http.MethodGet, p.target, nil)
			wantCode(t, tt.name, got, http.StatusUnauthorized)

			wantNoArchiveBody(t, got, p.archive)

			matched := unauthenticatedEntries(t, p.f)
			if len(matched) != 1 {
				t.Fatalf("got %d denied entries with the reason %q, want 1: %+v",
					len(matched), unauthenticatedReason, matched)
			}

			e := matched[0]
			if e.Subject != "anonymous" || e.Action != string(read) {
				t.Errorf("subject, action = %q, %q, want anonymous, %q", e.Subject, e.Action, read)
			}

			if text := entryText(e); strings.Contains(text, invalidToken) {
				t.Errorf("the audit entry holds the token: %s", text)
			}
		})
	}
}

// wantNoArchiveBody fails the test when the 401 answer holds archive bytes, or
// when it does not name the command that helps (opendustpan status).
func wantNoArchiveBody(t *testing.T, got response, archive []byte) {
	t.Helper()

	if strings.Contains(got.body, string(archive)) {
		t.Error("the refusal holds archive bytes")
	}

	if !strings.Contains(got.body, "opendustpan status") {
		t.Errorf("the 401 body %q does not name the command %q", got.body, "opendustpan status")
	}
}

// unauthenticatedEntries returns the denied audit entries of the installation
// scope for a download with no valid access token.
func unauthenticatedEntries(t *testing.T, f fixture) []audit.Entry {
	t.Helper()

	return unauthenticatedEntriesFor(t, f, unauthenticatedReason)
}

// unauthenticatedEntriesFor returns the denied audit entries of the
// installation scope whose reason starts with reason. An anonymous caller lacks
// every action, so its entry never goes to the audit log of a namespace.
func unauthenticatedEntriesFor(t *testing.T, f fixture, reason string) []audit.Entry {
	t.Helper()

	return deniedEntriesIn(t, f, audit.ServerScope, reason)
}

// deniedEntriesIn returns the denied audit entries of scope whose reason
// starts with reason.
func deniedEntriesIn(t *testing.T, f fixture, scope namespace.Name, reason string) []audit.Entry {
	t.Helper()

	page, err := f.store.List(t.Context(), scope, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	var matched []audit.Entry

	for i := range page.Entries {
		// The recorder appends the route to the reason.
		e := page.Entries[i]
		if e.Outcome == audit.OutcomeDenied && strings.HasPrefix(e.Reason, reason) {
			matched = append(matched, e)
		}
	}

	return matched
}

// entryText returns the text of every field of e, also the fields behind a
// pointer, so a test can search the entry for a credential.
func entryText(e audit.Entry) string {
	var b strings.Builder

	fmt.Fprintf(&b, "%+v", e)

	if e.Origin != nil {
		fmt.Fprintf(&b, " %+v", *e.Origin)
	}

	for _, c := range e.Changes {
		if c.Old != nil {
			fmt.Fprintf(&b, " %s", *c.Old)
		}
	}

	return b.String()
}

// wantNoArchiveNoEcho fails the test when the answer holds archive bytes, or the
// hostile file name as sent or as decoded.
func wantNoArchiveNoEcho(t *testing.T, got response, archive []byte, file string) {
	t.Helper()

	if strings.Contains(got.body, string(archive)) {
		t.Error("the refusal holds archive bytes")
	}

	decoded, err := url.PathUnescape(file)
	if err != nil {
		t.Fatalf("unescape %q: %v", file, err)
	}

	for _, hostile := range []string{file, decoded} {
		if strings.Contains(got.body, hostile) {
			t.Errorf("body %q reflects the hostile text %q", got.body, hostile)
		}
	}
}

// checkInvalidRequestEntry checks that the refused download wrote exactly one
// denied entry for the read action in the installation scope, with the subject
// reader and the fixed reason "invalid-request", and none in the namespace
// acme. The request is refused before any store read, so no namespace record
// names a scope for it. The entry holds no hostile text, as sent or as decoded.
func checkInvalidRequestEntry(t *testing.T, f fixture, file string) {
	t.Helper()

	if got := deniedReadEntries(t, f, "acme"); len(got) != 0 {
		t.Fatalf("got %d denied read entries in the namespace, want 0: %+v", len(got), got)
	}

	matched := deniedReadEntries(t, f, audit.ServerScope)
	if len(matched) != 1 {
		t.Fatalf("got %d denied read entries in the installation scope, want 1: %+v", len(matched), matched)
	}

	e := matched[0]
	if e.Reason != "invalid-request" || e.Subject != "reader" {
		t.Errorf("reason, subject = %q, %q, want invalid-request, reader", e.Reason, e.Subject)
	}

	decoded, err := url.PathUnescape(file)
	if err != nil {
		t.Fatalf("unescape %q: %v", file, err)
	}

	text := entryText(e)
	for _, hostile := range []string{file, decoded} {
		if strings.Contains(text, hostile) {
			t.Errorf("the audit entry holds the hostile text %q: %s", hostile, text)
		}
	}
}

// deniedReadEntries returns the denied entries of the read action in scope.
func deniedReadEntries(t *testing.T, f fixture, scope namespace.Name) []audit.Entry {
	t.Helper()

	page, err := f.store.List(t.Context(), scope, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list audit of %s: %v", scope, err)
	}

	var matched []audit.Entry

	for i := range page.Entries {
		e := page.Entries[i]
		if e.Outcome == audit.OutcomeDenied && e.Action == string(read) {
			matched = append(matched, e)
		}
	}

	return matched
}

// TestPluginRoutes_DownloadRefusesHostileFileName proves that the download
// route refuses a file name that is not a plugin archive name: 404, no archive
// byte, no read of the release store, an answer that does not hold the hostile
// text, and one denied audit entry with the fixed reason and no hostile text.
// Each case has its own fixture, so its audit log holds only its own entries.
func TestPluginRoutes_DownloadRefusesHostileFileName(t *testing.T) {
	t.Parallel()

	// Control: a valid download reads the release store, so the counter is in
	// the path of the route.
	t.Run("control: a valid download reads the release store", func(t *testing.T) {
		t.Parallel()

		p := newPublishedPlugin(t)
		counter := countReleaseCalls(p.f)

		wantCode(t, "valid download", p.f.call(t, "reader", http.MethodGet, p.target, nil), http.StatusOK)

		if n := counter.gets.Load(); n == 0 {
			t.Fatal("a valid download made no Get call: the counter is not in the path of the route")
		}
	})

	tests := []struct {
		name, file string
	}{
		{"path traversal with encoded slashes", "..%2F..%2Fetc%2Fpasswd"},
		{"dot-dot name", "pulumi-resource-..-v1.0.0-linux-amd64.tar.gz"},
		{"uppercase name", "pulumi-resource-AWS-v1.0.0-linux-amd64.tar.gz"},
		{"uppercase published name", "pulumi-resource-PAYMENTS-v1.0.0-linux-amd64.tar.gz"},
		{"wrong prefix", "terraform-provider-payments-v1.0.0-linux-amd64.tar.gz"},
		{"wrong suffix", "pulumi-resource-payments-v1.0.0-linux-amd64.tar"},
		{"zip suffix", "pulumi-resource-payments-v1.0.0-linux-amd64.zip"},
		{"over-length name", "pulumi-resource-" + strings.Repeat("a", 250) + "-v1.0.0-linux-amd64.tar.gz"},
		{"name of 256 bytes", "pulumi-resource-" + strings.Repeat("a", 214) + "-v1.0.0-linux-amd64.tar.gz"},
		{"empty os", "pulumi-resource-payments-v1.0.0--amd64.tar.gz"},
		{"empty arch", "pulumi-resource-payments-v1.0.0-linux-.tar.gz"},
		{"null byte", "pulumi-resource-payments%00-v1.0.0-linux-amd64.tar.gz"},
		{"no version", "pulumi-resource-payments-linux-amd64.tar.gz"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p := newPublishedPlugin(t)
			counter := countReleaseCalls(p.f)

			got := p.f.call(t, "reader", http.MethodGet, base+"/plugins/"+tt.file, nil)
			wantCode(t, tt.name, got, http.StatusNotFound)
			wantNoArchiveNoEcho(t, got, p.archive, tt.file)

			if n := counter.gets.Load() + counter.lists.Load(); n != 0 {
				t.Errorf("the release store got %d reads, want 0", n)
			}

			checkInvalidRequestEntry(t, p.f, tt.file)
		})
	}
}
