package profile_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apiprofile "opendustpan.org/opendustpan/internal/api/profile"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// errAuditDetail is an internal fault that no answer shows.
var errAuditDetail = errors.New("audit driver detail 10.0.0.7")

// downAudit is an audit store that fails each Append.
type downAudit struct{ audit.Store }

func (downAudit) Append(context.Context, namespace.Fence, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errAuditDetail
}

// flagDoc is a document that sets a flag.
const flagDoc = "schemaVersion: 1\nvalues:\n  a: { $secret: x, $access: read, $allowUntrustedPreviews: true }\n"

// TestRefusedCreateHidesTheAuditFault refuses a create: a flag with no
// profile:manage, an import of a profile that does not exist and an import that asks
// for no merge. The answer is the same with a working audit store and with one that
// is down.
func TestRefusedCreateHidesTheAuditFault(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		document, names string
		code            int
	}{
		"flag":   {document: flagDoc, names: "values.a", code: http.StatusForbidden},
		"import": {document: "schemaVersion: 1\nimports: [gone]\n", names: "gone", code: http.StatusBadRequest},
		"no merge": {
			document: "schemaVersion: 1\nimports: [{ profile: gone, merge: false }]\n", names: "merge",
			code: http.StatusBadRequest,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			want := createWithAudit(t, tc.document, tc.code, func(s audit.Store) audit.Store { return s })
			got := createWithAudit(
				t,
				tc.document,
				tc.code,
				func(s audit.Store) audit.Store { return downAudit{Store: s} },
			)

			if got != want || !strings.Contains(got, tc.names) {
				t.Errorf("body = %s, want %s", got, want)
			}
		})
	}
}

// createWithAudit creates a profile from document as a caller without profile:manage,
// checks the status code and returns the body. The function wrap gives the audit store.
func createWithAudit(t *testing.T, document string, code int, wrap func(audit.Store) audit.Store) string {
	t.Helper()

	parts := newFixtureParts(t)
	parts.denied = map[identity.Action]bool{}
	parts.authz = testAuthz{deny: parts.denied}

	parts.audit = wrap(parts.store)

	got := buildFixtureOn(t, parts, noMiddleware, nil).do(t, send("writer", http.MethodPost, base,
		jsonString(t, map[string]string{"name": "flag", "document": document})))
	wantCode(t, "create", got, code)

	return got.body
}

// TestKeptDenialShowsItsOwnTextOnly gives the handler a refusal that a caller of
// the service joined to a fault. The answer holds the text of the refusal only.
func TestKeptDenialShowsItsOwnTextOnly(t *testing.T) {
	t.Parallel()

	refusals := map[string]error{
		"flag":    &profile.FlagError{Changes: []string{"values.a"}},
		"routing": &profile.RoutingError{Changes: []string{"backend"}, MissingIDs: nil},
	}

	for name, refusal := range refusals {
		for how, err := range map[string]error{
			"joined":  errors.Join(refusal, errAuditDetail),
			"wrapped": fmt.Errorf("record: %w: %w", errAuditDetail, refusal),
		} {
			t.Run(name+" "+how, func(t *testing.T) {
				t.Parallel()

				rec := httptest.NewRecorder()
				apiprofile.WriteError(t.Context(), rec, err)

				var body struct {
					Message string `json:"message"`
				}

				if decodeErr := json.Unmarshal(rec.Body.Bytes(), &body); decodeErr != nil {
					t.Fatalf("decode: %v", decodeErr)
				}

				if rec.Code != http.StatusForbidden || body.Message != refusal.Error() {
					t.Errorf("answer = %d %q, want 403 %q", rec.Code, body.Message, refusal.Error())
				}
			})
		}
	}
}
