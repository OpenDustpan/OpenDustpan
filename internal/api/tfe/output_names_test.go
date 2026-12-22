package tfe_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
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
