package pulumi_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errStoreLost is an outage of the store, as the store adapters report it.
var errStoreLost = fmt.Errorf("begin: %w", namespace.ErrUnavailable)

// TestDecryptWithALostAuditStore proves that each decrypt route answers 503 and
// no value when the audit entry met an outage, and counts the failure.
func TestDecryptWithALostAuditStore(t *testing.T) {
	t.Parallel()

	for name, call := range map[string]func(f secretFixture, ciphertext string) (int, string){
		"decrypt": func(f secretFixture, ciphertext string) (int, string) {
			return f.decryptOne(t, "/api/stacks/acme/web/prod/decrypt", ciphertext)
		},
		"batch decrypt": func(f secretFixture, ciphertext string) (int, string) {
			return f.decryptBatch(t, "/api/stacks/acme/web/prod/batch-decrypt", ciphertext)
		},
	} {
		var failures int

		entries := &memAuditStore{entries: nil, err: errStoreLost, mu: sync.Mutex{}}
		f := buildSecretFixture(t, allowAll(), 0, fixtureAudit{
			store: entries, onFail: func() { failures++ }, logger: slog.New(slog.DiscardHandler),
		})

		status, body := call(f, f.encryptOne(t, "s3cr3t"))
		if status != http.StatusServiceUnavailable || strings.Contains(body, "s3cr3t") || failures != 1 {
			t.Fatalf("%s: status %d, %d failures, want 503, no value and 1 failure: %s", name, status, failures, body)
		}
	}
}

// TestRevealWithALostStore proves that a reveal answers 503 with Retry-After and
// no value when the store does not answer: at the audit entry of a success, of a
// refused provider and of a path that is too deep, and at the read of the data
// key.
func TestRevealWithALostStore(t *testing.T) {
	t.Parallel()

	deep := "/resources/0/outputs" + strings.Repeat("/a", 500)

	for _, tc := range []struct {
		name     string
		provider string
		path     string
		auditErr error
		keyErr   error
	}{
		{"audit entry", "service", "", errStoreLost, nil},
		{"audit entry of another provider", "passphrase", "", errStoreLost, nil},
		{"audit entry of a deep path", "service", deep, errStoreLost, nil},
		{"audit entry of a failed decrypt", "service", "", errStoreLost, errAuditBoom},
		{"data key", "service", "", nil, errStoreLost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			entries := &memAuditStore{entries: nil, err: tc.auditErr, mu: sync.Mutex{}}
			f := newRevealFixture(t, allowAll(), fixtureAudit{
				store: entries, onFail: nil, logger: slog.New(slog.DiscardHandler),
			})

			_, path := seedRevealVersion(t, f, tc.provider)
			if tc.path != "" {
				path = tc.path
			}

			f.keys.mu.Lock()
			f.keys.getErr = tc.keyErr
			f.keys.mu.Unlock()

			checkLostReveal(t, f, path)

			// A read of the data key that failed still leaves its entry.
			if tc.auditErr == nil && (len(entries.entries) != 1 || entries.entries[0].Outcome != audit.OutcomeFailure) {
				t.Fatalf("audit entries = %+v, want one failure", entries.entries)
			}
		})
	}
}

// checkLostReveal sends one reveal of path, and checks that the answer is a 503
// with Retry-After and no value.
func checkLostReveal(t *testing.T, f revealFixture, path string) {
	t.Helper()

	status, header, body := reveal(t, f, revealBody(t, path))
	if status != http.StatusServiceUnavailable || header.Get("Retry-After") == "" ||
		header.Get("Cache-Control") != "no-store" || strings.Contains(body, revealSecretValue) {
		t.Fatalf("status %d, headers %v, want 503 with a time, no-store and no value: %s", status, header, body)
	}

	if !json.Valid([]byte(body)) {
		t.Fatalf("body %q is not JSON", body)
	}
}
