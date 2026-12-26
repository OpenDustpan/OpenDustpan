package tfe_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// TestRegistryRevokedDownloadDocuments sends a request for the download
// document of a revoked version to each protocol route that issues a signed
// file URL: the provider download, the mirror version document and the
// module download. Each answers 409 with the code registry.version-revoked,
// issues no file URL and writes one denied audit entry that names the
// principal. The fake service serves the files of every state, so a case
// fails when the guard of its route is removed.
func TestRegistryRevokedDownloadDocuments(t *testing.T) {
	t.Parallel()

	for _, path := range []string{downloadPath, mirrorVersionPath, moduleDownloadPath} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			f := newRegistryFixture(t, registryHost, allowAll())
			f.reg.setState(registry.Revoked)

			rec := f.get(t, path)
			body := rec.Body.String()

			if rec.Code != http.StatusConflict || !strings.Contains(body, "registry.version-revoked") {
				t.Fatalf("revoked %s = %d %s, want 409 registry.version-revoked", path, rec.Code, body)
			}

			if strings.Contains(body, "/files/") || rec.Header().Get("X-Terraform-Get") != "" {
				t.Fatalf("revoked %s issued a file URL: %s %v", path, body, rec.Header())
			}

			checkRevokedEntry(t, f)
		})
	}
}

// checkRevokedEntry checks that f wrote one denied read entry of the revoked
// version 1.0.0 for the principal of the test token.
func checkRevokedEntry(t *testing.T, f registryFixture) {
	t.Helper()

	f.audits.mu.Lock()
	defer f.audits.mu.Unlock()

	if len(f.audits.entries) != 1 {
		t.Fatalf("%d audit entries, want 1: %+v", len(f.audits.entries), f.audits.entries)
	}

	e := f.audits.entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Action != "registry:read" || e.Namespace != "acme" ||
		e.Subject != "tester" || !strings.Contains(e.Reason, "version 1.0.0 is revoked") {
		t.Fatalf("audit entry = %+v", e)
	}
}

// TestRegistryRetractedDownloadDocuments checks that a pinned download of a
// deprecated or a retracted version still gets its document, with no audit
// entry: only a revoked version is refused.
func TestRegistryRetractedDownloadDocuments(t *testing.T) {
	t.Parallel()

	want := map[string]int{
		downloadPath: http.StatusOK, mirrorVersionPath: http.StatusOK, moduleDownloadPath: http.StatusNoContent,
	}

	for _, state := range []registry.State{registry.Deprecated, registry.Retracted} {
		for path, code := range want {
			t.Run(state.String()+path, func(t *testing.T) {
				t.Parallel()

				f := newRegistryFixture(t, registryHost, allowAll())
				f.reg.setState(state)

				if rec := f.get(t, path); rec.Code != code {
					t.Fatalf("%s %s = %d %s, want %d", state, path, rec.Code, rec.Body.String(), code)
				}

				f.audits.mu.Lock()
				defer f.audits.mu.Unlock()

				if len(f.audits.entries) != 0 {
					t.Fatalf("audit entries = %+v, want none", f.audits.entries)
				}
			})
		}
	}
}

// TestRegistryVersionsDeprecationWarning checks the warnings array of the
// provider version list: a deprecated version gets one warning that names
// it, and a published version gets none and no warnings field.
func TestRegistryVersionsDeprecationWarning(t *testing.T) {
	t.Parallel()

	cases := []struct {
		state registry.State
		want  []string
	}{
		{registry.Published, nil},
		{registry.Deprecated, []string{"Version 1.0.0 is deprecated."}},
	}

	for _, tc := range cases {
		t.Run(tc.state.String(), func(t *testing.T) {
			t.Parallel()

			f := newRegistryFixture(t, registryHost, allowAll())
			f.reg.setState(tc.state)

			rec := f.get(t, versionsPath)
			if rec.Code != http.StatusOK {
				t.Fatalf("versions = %d %s", rec.Code, rec.Body.String())
			}

			var got versionsWire
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Versions) != 1 {
				t.Fatalf("versions = %s, %v", rec.Body.String(), err)
			}

			if !slices.Equal(got.Warnings, tc.want) {
				t.Fatalf("warnings = %q, want %q", got.Warnings, tc.want)
			}

			if tc.want == nil && strings.Contains(rec.Body.String(), "warnings") {
				t.Fatalf("published versions hold a warnings field: %s", rec.Body.String())
			}
		})
	}
}

// TestRegistryFlaggedDownloadDocuments sends a request for the download
// document of a version with a flagged file to each provider route that issues
// a signed file URL: the provider download and the mirror version document.
// Each answers 404, as for a version that the indexes do not list, issues no
// file URL and writes one denied audit entry that names the principal and the
// reason. The fake service still serves the files, so a case fails when the
// check of its route is removed.
func TestRegistryFlaggedDownloadDocuments(t *testing.T) {
	t.Parallel()

	for _, path := range []string{downloadPath, mirrorVersionPath} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			f := newRegistryFixture(t, registryHost, allowAll())
			f.reg.mu.Lock()
			f.reg.flagged = true
			f.reg.mu.Unlock()

			rec := f.get(t, path)
			body := rec.Body.String()

			if rec.Code != http.StatusNotFound {
				t.Fatalf("flagged %s = %d %s, want 404", path, rec.Code, body)
			}

			if strings.Contains(body, "/files/") || strings.Contains(body, "zh:") {
				t.Fatalf("flagged %s issued a file URL: %s", path, body)
			}

			f.audits.mu.Lock()
			defer f.audits.mu.Unlock()

			if len(f.audits.entries) != 1 {
				t.Fatalf("%d audit entries, want 1: %+v", len(f.audits.entries), f.audits.entries)
			}

			e := f.audits.entries[0]
			if e.Outcome != audit.OutcomeDenied || e.Action != "registry:read" || e.Namespace != "acme" ||
				e.Subject != "tester" ||
				!strings.Contains(e.Reason, "version 1.0.0 has a file that failed its integrity check") {
				t.Fatalf("audit entry = %+v", e)
			}
		})
	}
}

// TestRegistryRefusalScopeFollowsTheGrant checks the log of a denied read of a
// registry route: the log of the namespace for a caller that holds a grant
// there, and the installation scope for a caller with none.
func TestRegistryRefusalScopeFollowsTheGrant(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		noGrants bool
		want     namespace.Name
	}{
		"a holder of a grant":    {false, "acme"},
		"a caller with no grant": {true, audit.ServerScope},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := buildRegistryFixtureKeys(t, registryParts{
				host: registryHost, authn: tokenAuthenticator{}, svc: nil, keys: nil, namespaces: nil,
				noGrants: tc.noGrants,
				authz:    selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionRegistryRead: true}},
			})

			if rec := f.get(t, downloadPath); rec.Code == http.StatusOK {
				t.Fatalf("refused read = %d", rec.Code)
			}

			f.audits.mu.Lock()
			defer f.audits.mu.Unlock()

			if len(f.audits.entries) != 1 || f.audits.entries[0].Namespace != tc.want {
				t.Fatalf("entries = %+v, want one in %q", f.audits.entries, tc.want)
			}
		})
	}
}
