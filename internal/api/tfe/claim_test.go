package tfe_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/internal/jobclaim"
	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// claimAuth stands in for the token service to test the separate TFE stack.
type claimAuth struct{}

func (claimAuth) AuthenticateToken(ctx context.Context, raw string) (identity.Principal, error) {
	p, err := (jobTokenAuthenticator{}).AuthenticateToken(ctx, raw)
	if err != nil {
		return identity.Principal{}, err
	}
	jobclaim.Bind(ctx, func(_ context.Context, caller identity.Principal, _ *job.Job) error {
		if caller != p {
			return jobclaim.ErrChanged
		}
		return nil
	})
	return p, nil
}

type claimReader struct {
	*outputsharesvc.Checker

	checked bool
	// again rechecks the claim with a context that outlives the request.
	again func() error
}

func (c *claimReader) SharedJobRead(ctx context.Context, p identity.Principal, u identity.Object) (bool, error) {
	var j job.Job
	detached := context.WithoutCancel(ctx)
	c.again = func() error { return jobclaim.Recheck(detached, p, &j) }
	c.checked = jobclaim.Recheck(ctx, p, &j) == nil
	return c.Checker.SharedJobRead(ctx, p, u)
}

func TestOutputRequestCarriesClaim(t *testing.T) {
	t.Parallel()
	var checker claimReader
	auth := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitRead: true}}
	checker.Checker = sharedJobChecker(t, auth, "acme", nil)
	handler := outputHandlerWithAuth(t, auth, &checker, claimAuth{})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, stateRequest(t, outputsCurrent+"greeting"))
	if !checker.checked || rec.Code != http.StatusOK {
		t.Fatalf("claim checked = %t, status = %d", checker.checked, rec.Code)
	}
	if checker.again == nil {
		t.Fatal("the route did not ask the checker")
	}
	if err := checker.again(); !errors.Is(err, jobclaim.ErrNotBound) {
		t.Fatalf("Recheck after the response = %v, want ErrNotBound", err)
	}
}
