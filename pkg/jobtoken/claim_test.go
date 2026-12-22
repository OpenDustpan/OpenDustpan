package jobtoken_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/jobclaim"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
)

func consumerJob(m *jobtoken.Match) job.Job {
	var j job.Job
	j.ID = m.Token.JobID
	j.Spec.Unit = m.Token.Unit
	j.State = m.Claim.JobState
	j.StartedBy = m.Claim.Starter.Subject
	j.StartedByID = m.Token.StarterID
	j.Phases = make([]job.Phase, 1)
	j.Phases[0].Operation = string(m.Token.ClaimOperation)
	return j
}

func TestClaimThroughMiddleware(t *testing.T) {
	t.Parallel()
	secret, err := jobtoken.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	now := testNow()
	var store fakeStore
	store.match = liveMatch(t, jobtoken.DigestOf(secret), now)
	store.match.Token.ClaimToken = 73958126
	store.match.Claim.OperationClaimToken = store.match.Token.ClaimToken
	j := consumerJob(&store.match)
	var g route.Guard
	g.Tokens = identity.Chain{jobtoken.NewService(&store, func() time.Time { return now })}

	var steps route.Steps[int]
	steps.Scope = route.ScopeAuthorized
	steps.Actions = []identity.Action{identity.ActionUnitReadOutputs}
	steps.Resolve = func(http.ResponseWriter, *http.Request) (int, error) { return 1, nil }
	steps.Authorize = func(*http.Request, identity.Principal, int) error { return nil }
	steps.Serve = func(w http.ResponseWriter, r *http.Request, p identity.Principal, _ int) {
		ctx := r.Context()
		detached := context.WithoutCancel(ctx)
		t.Cleanup(func() {
			if jobclaim.Recheck(detached, p, &j) == nil {
				t.Error("claim escaped request")
			}
		})
		checkPrivate(ctx, t, p, secret, store.match.Token)
		checkConsumer(ctx, t, p, &store)
		checkConsumerUnit(ctx, t, p, &store)
		now = store.match.Claim.LeaseEndsAt
		if jobclaim.Recheck(ctx, p, &j) == nil {
			t.Fatal("expired lease accepted")
		}
		store.match.Claim.LeaseEndsAt = now.Add(time.Minute)
		if jobclaim.Recheck(ctx, p, &j) != nil {
			t.Fatal("same claim renewal denied")
		}
		checkAuthority(ctx, t, p, &store)
		w.WriteHeader(http.StatusNoContent)
	}
	handler := route.Enforce(
		g,
		func(context.Context, http.ResponseWriter, error) { t.Fatal("authentication failed") },
		steps,
	)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+secret.Reveal())
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent || store.issues != 0 {
		t.Fatal("wrong response, unexpected issue")
	}
}

func checkPrivate(
	ctx context.Context,
	t *testing.T,
	p identity.Principal,
	secret jobtoken.Secret,
	token jobtoken.Token,
) {
	t.Helper()
	data, err := json.Marshal([]any{p, ctx})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := json.Marshal(token.Digest)
	if err != nil {
		t.Fatal(err)
	}
	surface := string(data) + fmt.Sprintf("%+v %+v", p, ctx)
	for _, value := range []string{secret.Reveal(), token.Digest.String(), string(digest), fmt.Sprintf("%v", token.Digest[:]), string(token.ClaimOperation), "73958126"} {
		if strings.Contains(surface, value) {
			t.Fatal("claim material escaped")
		}
	}
}

func checkConsumer(ctx context.Context, t *testing.T, p identity.Principal, store *fakeStore) {
	t.Helper()
	store.got = jobtoken.Digest{}
	j := consumerJob(&store.match)
	other := p
	other.Subject = "other"
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if jobclaim.Recheck(ctx, other, &j) == nil || jobclaim.Recheck(ctx, p, nil) == nil ||
		jobclaim.Recheck(canceled, p, &j) == nil {
		t.Fatal("unbound check passed")
	}
	unit, err := identity.UnitObject("pulumi", "other", "web/prod")
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*job.Job){
		"job":           func(v *job.Job) { v.ID = "job-2" },
		"state":         func(v *job.Job) { v.State = job.StateFailed },
		"subject":       func(v *job.Job) { v.StartedBy = "bob" },
		"owner":         func(v *job.Job) { v.StartedByID = "prn-other" },
		"namespace":     func(v *job.Job) { v.Spec.Unit = unit.WithUnitID("unt-1") },
		"unit":          func(v *job.Job) { v.Spec.Unit = v.Spec.Unit.WithUnitID("unt-2") },
		"operation":     func(v *job.Job) { v.Phases[0].Operation = "op-2" },
		"missing phase": func(v *job.Job) { v.Current = -1 },
	} {
		v := consumerJob(&store.match)
		edit(&v)
		if jobclaim.Recheck(ctx, p, &v) == nil {
			t.Errorf("accepted changed %s", name)
		}
	}
	if !store.got.IsZero() {
		t.Fatal("invalid consumer reached store")
	}
}

func checkConsumerUnit(ctx context.Context, t *testing.T, p identity.Principal, store *fakeStore) {
	t.Helper()
	j := consumerJob(&store.match)
	unit := j.Spec.Unit
	other, err := identity.UnitObject("opentofu", unit.Namespace(), unit.UnitName())
	if err != nil {
		t.Fatal(err)
	}
	j.Spec.Unit = other.WithUnitID(unit.UnitID())
	store.got = jobtoken.Digest{}
	if jobclaim.Recheck(ctx, p, &j) == nil {
		t.Error("accepted a different tool for the same unit ID")
	}
	if !store.got.IsZero() {
		t.Error("different tool reached the token store")
	}

	renamed, err := identity.UnitObject(unit.Tool(), unit.Namespace(), "web/renamed")
	if err != nil {
		t.Fatal(err)
	}
	j.Spec.Unit = renamed.WithUnitID(unit.UnitID())
	if jobclaim.Recheck(ctx, p, &j) != nil {
		t.Error("denied a renamed unit with the same tool and ID")
	}
}

func checkAuthority(ctx context.Context, t *testing.T, p identity.Principal, store *fakeStore) {
	t.Helper()
	original := store.match
	j := consumerJob(&original)
	unit, err := identity.UnitObject("pulumi", "other", "web/prod")
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*jobtoken.Match){
		"takeover":       func(m *jobtoken.Match) { m.Claim.OperationClaimToken++ },
		"restored fence": func(m *jobtoken.Match) { m.Token.ClaimToken++; m.Claim.OperationClaimToken++ },
		"operation":      func(m *jobtoken.Match) { m.Token.ClaimOperation = "op-2"; m.Claim.JobOperation = "op-2" },
		"job":            func(m *jobtoken.Match) { m.Token.JobID = "job-2"; m.Claim.JobID = "job-2" },
		"namespace":      func(m *jobtoken.Match) { m.Token.Namespace = "other"; m.Token.Unit = unit.WithUnitID("unt-1") },
		"unit":           func(m *jobtoken.Match) { m.Token.Unit = m.Token.Unit.WithUnitID("unt-2"); m.Claim.JobUnitID = "unt-2" },
		"starter": func(m *jobtoken.Match) {
			m.Token.StarterID = "prn-bob"
			m.Claim.StarterRecordID = "prn-bob"
			m.Claim.JobStarterID = "prn-bob"
		},
		"subject":  func(m *jobtoken.Match) { m.Claim.Starter.Subject = "bob" },
		"kind":     func(m *jobtoken.Match) { m.Claim.Starter.Kind = identity.KindService },
		"disabled": func(m *jobtoken.Match) { m.Claim.StarterEnabled = false },
		"ended":    func(m *jobtoken.Match) { m.Claim.JobState = job.StateFailed },
		"digest":   func(m *jobtoken.Match) { m.Token.Digest[0] ^= 1 },
		"expiry":   func(m *jobtoken.Match) { m.Token.ExpiresAt = m.Token.ExpiresAt.Add(time.Minute) },
	} {
		store.match = original
		edit(&store.match)
		if jobclaim.Recheck(ctx, p, &j) == nil {
			t.Errorf("accepted changed %s", name)
		}
	}
	store.match = original
	for failure, want := range map[error]error{
		jobtoken.ErrNotFound: jobclaim.ErrChanged, io.ErrUnexpectedEOF: jobclaim.ErrUnavailable,
	} {
		store.err = failure
		// The text must be the fixed one, so no text of the store leaves the check.
		if got := jobclaim.Recheck(ctx, p, &j); got == nil || !errors.Is(got, want) || got.Error() != want.Error() {
			t.Errorf("Recheck after the lookup error %v = %v, want %v", failure, got, want)
		}
	}
	store.err = nil
}

// TestRefusedTokenBindsNoClaim refuses the first token of a request. The
// request keeps the one place for the claim of a later token that passes.
func TestRefusedTokenBindsNoClaim(t *testing.T) {
	t.Parallel()
	secret, err := jobtoken.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	now := testNow()
	var store fakeStore
	store.match = liveMatch(t, jobtoken.DigestOf(secret), now)
	svc := jobtoken.NewService(&store, func() time.Time { return now })
	ctx, release := jobclaim.Capture(
		jobclaim.WithRequest(t.Context()), []identity.Action{identity.ActionUnitReadOutputs},
	)
	if release == nil {
		t.Fatal("no output scope")
	}
	defer release()

	j := consumerJob(&store.match)
	store.err = jobtoken.ErrNotFound
	if p, authErr := svc.AuthenticateToken(ctx, secret.Reveal()); authErr == nil ||
		!errors.Is(jobclaim.Recheck(ctx, p, &j), jobclaim.ErrNotBound) {
		t.Fatalf("the refused token = %v, or it bound a claim", authErr)
	}

	store.err = nil
	p, err := svc.AuthenticateToken(ctx, secret.Reveal())
	if err != nil {
		t.Fatal(err)
	}
	if err = jobclaim.Recheck(ctx, p, &j); err != nil {
		t.Fatalf("Recheck of the good token = %v", err)
	}
}
