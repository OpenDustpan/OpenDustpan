package jobs_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// errReadFailed is the error of a principal reader that fails.
var errReadFailed = errors.New("read failed")

// fixedIDs resolves each subject to one ID, or fails.
type fixedIDs struct {
	id  string
	err error
}

func (f fixedIDs) IDOf(context.Context, string) (string, error) { return f.id, f.err }

// TestRequesterCheckWithIDsAlone sends each hostile requester directly to the
// requester check of the confirmation route, as if the service and the store
// let every verdict through.
func TestRequesterCheckWithIDsAlone(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		ids       job.PrincipalIDs
		starterID string
		wantErr   bool
	}{
		{"no principal reader", nil, "prn-1", true},
		{"reader error", fixedIDs{id: "prn-1", err: errReadFailed}, "prn-1", true},
		{"no ID on either side", fixedIDs{id: "", err: nil}, "", true},
		{"no ID for the caller", fixedIDs{id: "", err: nil}, "prn-1", true},
		{"job with no starter ID", fixedIDs{id: "prn-1", err: nil}, "", true},
		{"same subject, other ID", fixedIDs{id: "prn-2", err: nil}, "prn-1", true},
		{"the starter", fixedIDs{id: "prn-1", err: nil}, "prn-1", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			j := runningJob(t, testJob)
			j.StartedBy, j.StartedByID = "ada", tc.starterID

			var p identity.Principal

			p.Subject = "ada"

			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, confirmURL(testJob), nil)

			err := jobsapi.CheckRequesterWith(r, tc.ids, p, &j)
			if tc.wantErr != errors.Is(err, job.ErrNotRequester) || (!tc.wantErr && err != nil) {
				t.Fatalf("CheckRequesterWith = %v, want refusal %t", err, tc.wantErr)
			}
		})
	}
}

// TestVerdictActorStepAlone sends a fresh session step with each hostile
// credential directly to the step mapping, as if the authentication of the
// request mixed a token with a session.
func TestVerdictActorStepAlone(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	at := now.Add(-time.Minute)

	person := func(edit func(*identity.Principal)) identity.Principal {
		var p identity.Principal

		p.Subject, p.Kind, p.Credential = "ada", identity.KindPerson, identity.CredentialSession
		if edit != nil {
			edit(&p)
		}

		return p
	}

	tests := []struct {
		name string
		p    identity.Principal
		want job.ConfirmAuth
	}{
		{"access token", person(func(p *identity.Principal) { p.Credential = identity.CredentialAccessToken }), ""},
		{"job token", person(func(p *identity.Principal) { p.Credential = identity.CredentialJobToken }), ""},
		{"token ID on a session", person(func(p *identity.Principal) { p.TokenID = "tok-1" }), ""},
		{"service", person(func(p *identity.Principal) { p.Kind = identity.KindService }), ""},
		{"person session", person(nil), job.ConfirmAuthMFA},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a := jobsapi.VerdictActorOf(t.Context(), now, tc.p, "prn-1", at)
			if a.ConfirmAuth != tc.want || (tc.want == "") != a.AuthAt.IsZero() {
				t.Fatalf("actor step = %q at %v, want %q", a.ConfirmAuth, a.AuthAt, tc.want)
			}
		})
	}
}

// TestStepOwnedByAlone sends each hostile pair of session owner and starter ID
// directly to the owner check of a confirmation step.
func TestStepOwnedByAlone(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		owner     string
		starterID string
		want      bool
	}{
		{"no session step", "", "prn-1", false},
		{"another owner", "prn-2", "prn-1", false},
		{"job with no starter ID", "prn-1", "", false},
		{"the starter", "prn-1", "prn-1", true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			j := runningJob(t, testJob)
			j.StartedByID = tc.starterID

			if got := jobsapi.StepOwnedBy(tc.owner, &j); got != tc.want {
				t.Fatalf("StepOwnedBy(%q, %q) = %t, want %t", tc.owner, tc.starterID, got, tc.want)
			}
		})
	}
}
