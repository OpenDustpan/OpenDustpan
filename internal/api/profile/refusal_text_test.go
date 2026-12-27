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

// TestRefusedFlagHidesTheAuditFault creates a flag as a caller without
// profile:manage. The answer is the same with a working audit store and with
// one that is down.
func TestRefusedFlagHidesTheAuditFault(t *testing.T) {
	t.Parallel()

	answer := func(down bool) string {
		parts := newFixtureParts(t)
		parts.denied = map[identity.Action]bool{}
		parts.authz = testAuthz{deny: parts.denied}

		if down {
			parts.audit = downAudit{Store: parts.store}
		}

		f := buildFixtureOn(t, parts, noMiddleware, nil)
		got := f.do(t, send("writer", http.MethodPost, base,
			jsonString(t, map[string]string{"name": "flag", "document": flagDoc})))
		wantCode(t, "create", got, http.StatusForbidden)

		return got.body
	}

	want, got := answer(false), answer(true)
	if got != want || !strings.Contains(got, "values.a") {
		t.Errorf("body = %s, want %s", got, want)
	}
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
