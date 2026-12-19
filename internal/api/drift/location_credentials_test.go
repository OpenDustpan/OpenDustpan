package drift_test

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	driftapi "opendustpan.org/opendustpan/internal/api/drift"
	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestStartCheckRefusesRepositoryCredentials proves that a drift check start
// with a repository that holds credentials or names another scheme is refused
// at the boundary, never reaches the checker, and is not echoed.
func TestStartCheckRefusesRepositoryCredentials(t *testing.T) {
	t.Parallel()

	for _, repo := range []string{
		fakecred.URL("https", "user", "hunter2", "example.com", "/r.git"), "https://user@example.com/r.git", "file:///etc",
		"ssh://git@example.com/r.git", "git@example.com:r.git",
	} {
		t.Run(repo, func(t *testing.T) {
			t.Parallel()

			entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
			r := newRig(t, newAuthorizer(holdsAll()...), func(cfg *driftapi.Config) { cfg.Audit = entries })

			rec := r.serve(t, startRequest(`{"location":{"repository":"`+repo+`","ref":"main"}}`))
			if rec.Code != http.StatusBadRequest || r.checker.calls() != 0 {
				t.Fatalf("POST = %d %s with %d checks, want 400 and none", rec.Code, rec.Body.String(),
					r.checker.calls())
			}

			if strings.Contains(rec.Body.String(), "hunter2") || strings.Contains(rec.Body.String(), "example.com") {
				t.Fatalf("the answer echoes the repository: %s", rec.Body.String())
			}

			checkLocationDenial(t, entries.entries, repo)
		})
	}
}

// TestStartCheckRefusesRepositoryAddressHost proves that a drift check start
// with an https repository URL whose host is an IP address, a number or
// localhost is refused at the boundary, never reaches the checker, and is
// not echoed.
func TestStartCheckRefusesRepositoryAddressHost(t *testing.T) {
	t.Parallel()

	for _, host := range []string{
		"10.0.0.5", "169.254.169.254", "[fd00::1]", "[fe80::1%25eth0]", "[::ffff:127.0.0.1]", "2130706433",
		"0x7f000001", "0177.0.0.1", "localhost", "git.localhost",
	} {
		t.Run(host, func(t *testing.T) {
			t.Parallel()

			entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
			r := newRig(t, newAuthorizer(holdsAll()...), func(cfg *driftapi.Config) { cfg.Audit = entries })

			repo := "https://" + host + "/acme/infra.git"

			rec := r.serve(t, startRequest(`{"location":{"repository":"`+repo+`","ref":"main"}}`))
			if rec.Code != http.StatusBadRequest || r.checker.calls() != 0 {
				t.Fatalf("POST = %d %s with %d checks, want 400 and none", rec.Code, rec.Body.String(),
					r.checker.calls())
			}

			if strings.Contains(rec.Body.String(), host+"/acme") {
				t.Fatalf("the answer echoes the repository: %s", rec.Body.String())
			}

			checkLocationDenial(t, entries.entries, repo)
		})
	}
}

// checkLocationDenial checks that the refusal of the location wrote one
// denied audit entry of unit:run-plan on the unit, with a fixed reason that
// never holds the repository.
func checkLocationDenial(t *testing.T, entries []audit.Entry, repo string) {
	t.Helper()

	if len(entries) != 1 {
		t.Fatalf("audit entries = %d, want 1 denial of the location", len(entries))
	}

	e := entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Action != string(identity.ActionUnitRunPlan) ||
		e.Object != "opentofu:acme/net" || !strings.HasPrefix(e.Reason, "the repository of the code location is not valid") {
		t.Errorf("entry = %+v, want a denial of unit:run-plan on the unit for the location", e)
	}

	if strings.Contains(e.Reason, repo) || strings.Contains(e.Reason, "hunter2") {
		t.Errorf("reason %q holds the repository", e.Reason)
	}
}
