package tfe_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func selectOutputs(t *testing.T, plain, secret []string) *outputshare.Selection {
	t.Helper()

	s, err := outputshare.OnlyNamed(plain, secret)
	if err != nil {
		t.Fatalf("OnlyNamed: %v", err)
	}

	return &s
}

// TestJobReadsNamedOutputs reads each outputs route as a job of another unit.
// The answer holds only what the rule shares, and an output that no rule shares
// answers as an output that does not exist, also when it is secret.
func TestJobReadsNamedOutputs(t *testing.T) {
	t.Parallel()

	greeting := selectOutputs(t, []string{"greeting"}, nil)
	secret := selectOutputs(t, nil, []string{"secret"})

	for _, tt := range []struct {
		name    string
		shares  *outputshare.Selection
		target  string
		has     string
		hasNot  string
		status  int
		outcome audit.Outcome
	}{
		{"list, each plain", nil, outputsList, `"greeting"`, `"secret"`, http.StatusOK, audit.OutcomeSuccess},
		{"list, a named plain", greeting, outputsList, `"greeting"`, `"secret"`, http.StatusOK, audit.OutcomeSuccess},
		{"list, a named secret", secret, outputsList, `"secret"`, `"greeting"`, http.StatusOK, audit.OutcomeSuccess},
		{"one named plain", greeting, outputsCurrent + "greeting", `"greeting"`, `"secret"`, http.StatusOK, audit.OutcomeSuccess},
		{"one plain that is not shared", secret, outputsCurrent + "greeting", "", "hello", http.StatusNotFound, audit.OutcomeSuccess},
		{"one secret that is not shared", greeting, outputsCurrent + "secret", "", "s3cr3t", http.StatusNotFound, audit.OutcomeSuccess},
		{"one unknown name", greeting, outputsCurrent + "missing", "", "s3cr3t", http.StatusNotFound, audit.OutcomeSuccess},
		{"one named secret", secret, outputsCurrent + "secret", "", "s3cr3t", http.StatusForbidden, audit.OutcomeDenied},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			auth := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitRead: true}}
			checker, entries := sharedJobCheckerOver(
				t, auth, "acme", outputRules{Store: nil, shares: tt.shares, missing: false}, nil,
			)
			handler := outputHandlerWithAuth(t, auth, checker, jobTokenAuthenticator{})

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, stateRequest(t, tt.target))

			body := rec.Body.String()
			if rec.Code != tt.status || !strings.Contains(body, tt.has) || strings.Contains(body, tt.hasNot) ||
				strings.Contains(body, "s3cr3t") {
				t.Fatalf(
					"status = %d, want %d, with %q and without %q: %s",
					rec.Code,
					tt.status,
					tt.has,
					tt.hasNot,
					body,
				)
			}

			// A list gives one output here, and its counts do not tell of another one.
			if tt.target == outputsList &&
				(!strings.Contains(body, `"total-count":1`) || !strings.Contains(body, `"page-size":1`)) {
				t.Errorf("list = %s, want the counts of one output", body)
			}

			entries.mu.Lock()
			defer entries.mu.Unlock()

			if len(entries.entries) != 1 || entries.entries[0].Outcome != tt.outcome {
				t.Fatalf("entries = %+v, want one with the outcome %s", entries.entries, tt.outcome)
			}
		})
	}
}

// TestJobCannotProbeForAnOutputName proves that the answer and the entry for a
// secret output that no rule shares differ from those of an unknown output only
// in the name that the job sent.
func TestJobCannotProbeForAnOutputName(t *testing.T) {
	t.Parallel()

	probe := func(name string) (string, http.Header, audit.Entry) {
		auth := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitRead: true}}
		checker, entries := sharedJobCheckerOver(
			t, auth, "acme", outputRules{Store: nil, shares: nil, missing: false}, nil,
		)
		rec := httptest.NewRecorder()
		outputHandlerWithAuth(t, auth, checker, jobTokenAuthenticator{}).
			ServeHTTP(rec, stateRequest(t, outputsCurrent+name))

		if rec.Code != http.StatusNotFound || len(entries.entries) != 1 {
			t.Fatalf("%s: status = %d, entries = %+v", name, rec.Code, entries.entries)
		}

		return strings.ReplaceAll(rec.Body.String(), name, "NAME"), rec.Header(), entries.entries[0]
	}

	body, header, entry := probe("secret")
	unknownBody, unknownHeader, unknownEntry := probe("nosuch")

	if body != unknownBody || len(header) != len(unknownHeader) ||
		entry.Reason != unknownEntry.Reason || audit.EncodeChanges(entry.Changes) != audit.EncodeChanges(unknownEntry.Changes) {
		t.Errorf("secret: %s %v %+v\nunknown: %s %v %+v", body, header, entry, unknownBody, unknownHeader, unknownEntry)
	}
}

// secretDecisionChecker allows each read and shares the secret output, as a
// checker with a defect would.
type secretDecisionChecker struct{ *outputsharesvc.Checker }

func (secretDecisionChecker) CheckRead(
	_ context.Context, _ *outputshare.ReadRequest,
) (outputshare.Decision, error) {
	s, err := outputshare.OnlyNamed(nil, []string{"secret"})
	if err != nil {
		return outputshare.Decision{}, fmt.Errorf("name the secret: %w", err)
	}

	var rule outputshare.Rule
	rule.ID, rule.Shares = "rule-1", s

	loaded := []outputshare.OutputName{{Name: "secret", Secret: true}}

	return outputshare.SharedBy(outputshare.ReadByJob, []outputshare.Rule{rule}, loaded), nil
}

// TestSharedSecretNeedsNoChecker proves the check of the handler alone: a job
// gets no secret value when the checker allows the read.
func TestSharedSecretNeedsNoChecker(t *testing.T) {
	t.Parallel()

	auth := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitRead: true}}
	checker, _ := sharedJobCheckerOver(t, auth, "acme", outputRules{Store: nil, shares: nil, missing: false}, nil)

	rec := httptest.NewRecorder()
	outputHandlerWithAuth(t, auth, secretDecisionChecker{checker}, jobTokenAuthenticator{}).
		ServeHTTP(rec, stateRequest(t, outputsCurrent+"secret"))

	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "s3cr3t") {
		t.Fatalf("status = %d, want 403 with no value", rec.Code)
	}
}

// movedWorkspaces answers an older state version to the first read of the
// current one, so a new state comes in during the load.
type movedWorkspaces struct {
	olderStateWorkspaces

	reads *atomic.Int32
}

func (m movedWorkspaces) Current(ctx context.Context, id workspace.ID) (workspace.StateVersion, error) {
	sv, err := m.olderStateWorkspaces.Current(ctx, id)
	if m.reads.Add(1) == 1 {
		sv.ID = "sv-second123"
	}

	return sv, err
}

// brokenWorkspaces holds a state whose outputs do not decode.
type brokenWorkspaces struct{ sensitiveOutputsWorkspaces }

func (b brokenWorkspaces) Current(ctx context.Context, id workspace.ID) (workspace.StateVersion, error) {
	sv, err := b.sensitiveOutputsWorkspaces.Current(ctx, id)
	sv.Outputs = []byte(`{"greeting":`)

	return sv, err
}

// readOver reads target as a job of another unit, with an authorizer that allows
// each action. So only the checker and the handler can refuse.
func readOver(
	t *testing.T, ws tfe.WorkspaceService, rules outputRules, target string,
) (*httptest.ResponseRecorder, *memAuditStore) {
	t.Helper()

	auth := selectiveAuthorizer{deny: nil}
	checker, entries := sharedJobCheckerOver(t, auth, "acme", rules, nil)
	handler := outputHandlerOver(t, outputPorts{
		authz: auth, checker: checker, auth: jobTokenAuthenticator{}, ws: ws, entries: newTestAudit(),
	})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, stateRequest(t, target))

	return rec, entries
}

// wantNoOutput requires a 403 with no value and one denied entry.
func wantNoOutput(t *testing.T, rec *httptest.ResponseRecorder, entries *memAuditStore) {
	t.Helper()

	body := rec.Body.String()
	if rec.Code != http.StatusForbidden || strings.Contains(body, "hello") || strings.Contains(body, "s3cr3t") {
		t.Errorf("status = %d: %s, want 403 with no value", rec.Code, body)
	}

	if len(entries.entries) != 1 || entries.entries[0].Outcome != audit.OutcomeDenied {
		t.Errorf("entries = %+v, want one denial", entries.entries)
	}
}

// TestJobReadsNoOlderVersion proves that a job of another unit gets no output of
// an older state version when the authorizer allows each action.
func TestJobReadsNoOlderVersion(t *testing.T) {
	t.Parallel()

	older := olderStateWorkspaces{sensitiveOutputsWorkspaces{stubWorkspaces: stubWorkspaces{}}}

	for _, missing := range []bool{false, true} {
		for _, name := range []string{"greeting", "secret", "nosuch"} {
			rec, entries := readOver(
				t, older, outputRules{Store: nil, shares: nil, missing: missing}, outputsOlder+name,
			)
			wantNoOutput(t, rec, entries)
		}
	}
}

// TestJobReadStateMoved proves that a job gets no value when a new state comes in
// during the load.
func TestJobReadStateMoved(t *testing.T) {
	t.Parallel()

	for _, target := range []string{outputsList, outputsOlder + "greeting", outputsOlder + "secret"} {
		ws := movedWorkspaces{
			olderStateWorkspaces: olderStateWorkspaces{sensitiveOutputsWorkspaces{stubWorkspaces: stubWorkspaces{}}},
			reads:                new(atomic.Int32),
		}
		rec, entries := readOver(t, ws, outputRules{Store: nil, shares: nil, missing: false}, target)
		wantNoOutput(t, rec, entries)
	}
}

// TestJobReadBrokenOutputs proves that a list of outputs that do not decode is an
// error and not an empty list, and that a job with no rule does not learn it.
func TestJobReadBrokenOutputs(t *testing.T) {
	t.Parallel()

	ws := brokenWorkspaces{sensitiveOutputsWorkspaces{stubWorkspaces: stubWorkspaces{}}}

	rec, entries := readOver(t, ws, outputRules{Store: nil, shares: nil, missing: true}, outputsList)
	wantNoOutput(t, rec, entries)

	rec, _ = readOver(t, ws, outputRules{Store: nil, shares: nil, missing: false}, outputsList)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d: %s, want 500", rec.Code, rec.Body)
	}
}

// TestNamedSecretHasNoType proves that the list gives a job only the name and the
// mark of a secret output.
func TestNamedSecretHasNoType(t *testing.T) {
	t.Parallel()

	ws := sensitiveOutputsWorkspaces{stubWorkspaces: stubWorkspaces{}}
	rules := outputRules{Store: nil, shares: selectOutputs(t, nil, []string{"secret"}), missing: false}

	rec, _ := readOver(t, ws, rules, outputsList)
	if body := rec.Body.String(); !strings.Contains(body, `"name":"secret"`) || strings.Contains(body, `"string"`) {
		t.Errorf("body = %s, want the secret output with no type", body)
	}
}
