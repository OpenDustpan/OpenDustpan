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
	"opendustpan.org/opendustpan/internal/store/sqlite"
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

// TestRefusedFlagWithNoEntry creates a flag as a caller without profile:manage. The
// answer is the refusal with a working audit store. With one that is down, it is the
// fault, and it holds no text of the refusal or of the fault.
func TestRefusedFlagWithNoEntry(t *testing.T) {
	t.Parallel()

	create := func(down bool) response {
		parts := newFixtureParts(t)
		parts.denied = map[identity.Action]bool{}
		parts.authz = testAuthz{deny: parts.denied}

		if down {
			parts.audit = downAudit{Store: parts.store}
		}

		return buildFixtureOn(t, parts, noMiddleware, nil).do(t, send("writer", http.MethodPost, base,
			jsonString(t, map[string]string{"name": "flag", "document": flagDoc})))
	}

	refused := create(false)
	wantCode(t, "create", refused, http.StatusForbidden)

	if !strings.Contains(refused.body, "values.a") {
		t.Errorf("body = %s, want the entry with the flag", refused.body)
	}

	fault := create(true)
	wantInternal(t, "create with no audit store", fault)
}

// wantInternal checks that got is the 500 with its fixed text only.
func wantInternal(t *testing.T, what string, got response) {
	t.Helper()

	wantCode(t, what, got, http.StatusInternalServerError)

	if want := `{"message":"internal error","code":500,"errorCode":"server.internal"}`; strings.TrimSpace(
		got.body,
	) != want {
		t.Errorf("%s: body = %s, want %s", what, got.body, want)
	}
}

// faultyEnd is an open service that cannot write the entry of a denied read.
type faultyEnd struct{ apiprofile.OpenService }

func (faultyEnd) EndDeniedSession(context.Context, *profile.Actor, namespace.Name, string) error {
	return errAuditDetail
}

// TestDeniedSessionReadWithNoEntry reads an open session after the end of the grant,
// while the service cannot write the audit entry. The wrapper answers the fault and
// not the denial.
func TestDeniedSessionReadWithNoEntry(t *testing.T) {
	t.Parallel()

	f := buildFixtureWith(t, noMiddleware,
		func(cfg *apiprofile.Config, _ *sqlite.Store, _ *namespace.Service) {
			cfg.Opens = faultyEnd{OpenService: cfg.Profiles}
		})
	f.create(t, "root", secretDoc)

	id := openSession(t, f, openBody(t))

	f.denied[open] = true

	wantInternal(t, "read after revoke", readSession(t, f, id, ""))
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
