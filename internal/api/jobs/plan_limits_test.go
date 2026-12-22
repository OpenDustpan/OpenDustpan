package jobs_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/pkg/identity"
)

// subjectTokens signs in the subject that the token names after testToken.
type subjectTokens struct{}

func (subjectTokens) AuthenticateToken(ctx context.Context, token string) (identity.Principal, error) {
	subject, ok := strings.CutPrefix(token, testToken+"-")
	if !ok {
		return identity.Principal{}, identity.ErrUnauthenticated
	}

	p, err := tokenAuthenticator{}.AuthenticateToken(ctx, testToken)
	p.Subject = subject

	return p, err
}

// revealAs returns a reveal of the subject with the number i.
func revealAs(t *testing.T, i int) *http.Request {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, revealURL, strings.NewReader(revealBody))
	req.Header.Set("Authorization", "token "+testToken+"-person"+strconv.Itoa(i))

	return req
}

// requestHold holds requests: each one sends to entered, and ends after release
// is closed.
type requestHold struct{ entered, release chan struct{} }

// TestPlanLimitsOfTheServer fills the limits of the server with principals that
// are each below their own limit. A principal with no request is then refused.
func TestPlanLimitsOfTheServer(t *testing.T) {
	t.Parallel()

	t.Run("reads", func(t *testing.T) {
		t.Parallel()

		r := newRevealRig(t, false, func(cfg *jobsapi.Config) { cfg.Authenticator = subjectTokens{} })
		r.plans.entered, r.plans.block = make(chan struct{}), make(chan struct{})
		fillPlanLimit(t, r.h, 4, requestHold{r.plans.entered, r.plans.block},
			func() http.ResponseWriter { return httptest.NewRecorder() })
	})

	t.Run("open requests", func(t *testing.T) {
		t.Parallel()

		r := newRevealRig(t, false, func(cfg *jobsapi.Config) { cfg.Authenticator = subjectTokens{} })
		entered, release := make(chan struct{}), make(chan struct{})
		fillPlanLimit(t, r.h, 32, requestHold{entered, release}, func() http.ResponseWriter {
			return &slowWriter{deadlineWriter: newDeadlineWriter(false), entered: entered, release: release}
		})
	})
}

// fillPlanLimit holds a reveal for each of limit principals and wants the next
// one to be refused.
func fillPlanLimit(
	t *testing.T, h http.Handler, limit int, hold requestHold, writer func() http.ResponseWriter,
) {
	t.Helper()

	done := make(chan struct{})

	for i := range limit {
		w, req := writer(), revealAs(t, i)

		go func() {
			h.ServeHTTP(w, req)

			done <- struct{}{}
		}()

		<-hold.entered
	}

	if rec, _ := sendReveal(t, h, revealAs(t, limit)); rec.Code != http.StatusTooManyRequests {
		t.Errorf("reveal above the limit of %d = %d %s, want 429", limit, rec.Code, rec.Body.String())
	}

	close(hold.release)

	for range limit {
		<-done
	}
}

// TestPlanWriteLimit checks the length of the time limit of an answer. The
// time of a synctest bubble starts at the first second of 2000 and stands
// still while the handler runs, so the limit is exact.
func TestPlanWriteLimit(t *testing.T) {
	t.Parallel()

	for method, target := range map[string]string{http.MethodGet: planURL, http.MethodPost: revealURL} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				w := newDeadlineWriter(false)
				req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(revealBody))
				req.Header.Set("Authorization", "token "+testToken)
				newRevealRig(t, false, nil).h.ServeHTTP(w, req)

				want := time.Date(2000, time.January, 1, 0, 0, 30, 0, time.UTC)
				if len(w.deadlines) != 2 || !w.deadlines[0].Equal(want) || !w.deadlines[1].IsZero() {
					t.Errorf("write deadlines = %v, want %v and then none", w.deadlines, want)
				}
			})
		})
	}
}
