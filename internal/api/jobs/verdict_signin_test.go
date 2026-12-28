package jobs_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// signInStore is the part of a store that a sign-in of a person needs.
type signInStore interface {
	session.Store
	session.PrincipalStateStore
	principal.Store
}

// TestVerdictAfterSignIn signs a person in as the sign-in service does, with a
// real store, and sends the access cookie of that sign-in to each route that
// reads the proof of a fresh step. An identity provider gives the sign-in no
// session generation, so the store sets it. The cookie must carry the generation
// that the store set, also after a change of the generation.
func TestVerdictAfterSignIn(t *testing.T) {
	t.Parallel()

	t.Run("SQLite", func(t *testing.T) {
		t.Parallel()

		st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { must(t, st.Close()) })
		checkVerdictsAfterSignIn(t, st)
	})
	t.Run("PostgreSQL", func(t *testing.T) {
		t.Parallel()

		base := os.Getenv("DUSTPAN_TEST_POSTGRES_URL")
		if base == "" {
			t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run")
		}

		// No migrated template in this package. Open migrates a fresh clone.
		u, err := url.Parse(pgtest.MigratedURLWithTimeout(t, base, "template0", time.Minute))
		if err != nil {
			t.Fatal("the URL of the clone is not valid")
		}

		q := u.Query()
		q.Set("search_path", "public")
		u.RawQuery = q.Encode()

		st, err := postgres.Open(t.Context(), u.String())
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(st.Close)
		checkVerdictsAfterSignIn(t, st)
	})
}

func checkVerdictsAfterSignIn(t *testing.T, st signInStore) {
	t.Helper()

	at := time.Unix(1, 0)

	var person principal.Principal

	person.ID, person.Subject, person.CreatedAt, person.UpdatedAt = "prn-1", "ada", at, at
	person.Kind, person.Source = principal.KindPerson, principal.SourceOIDC
	must(t, st.CreatePrincipal(t.Context(), person, storetest.ServerChange(at, principal.Ref(person.ID))))

	for want := uint64(1); want <= 2; want++ {
		for _, path := range []string{approvalsURL(testJob), confirmURL(testJob), revealURL} {
			checkVerdictAfterSignIn(t, st, path)
		}

		if want == 2 {
			break
		}

		e := storetest.ServerChange(at, principal.Ref(person.ID))

		g, err := st.BumpGeneration(t.Context(), person.ID, session.BumpDirectory, 0, e)
		if err != nil || g != want+1 {
			t.Fatalf("bump = %d, %v; want %d", g, err, want+1)
		}
	}
}

// checkVerdictAfterSignIn signs the person prn-1 in with SSO and sends one request
// to path.
func checkVerdictAfterSignIn(t *testing.T, st signInStore, path string) {
	t.Helper()

	sessions, err := session.NewSessions(session.SessionsConfig{Store: st, Providers: nil, Inactivity: nil, Now: nil})
	if err != nil {
		t.Fatal(err)
	}

	ring := sessionkeytest.NewRingHarness(t)

	checker, err := sessionauth.New(sessions, nil, sessionauth.WithSealer(ring.Ring.Sealer()))
	if err != nil {
		t.Fatal(err)
	}

	req := signedInRequest(t, sessions, ring.Ring.Sealer(), path)
	policy := freshstep.PolicyFunc(func(context.Context) bool { return true })
	configure := func(cfg *jobsapi.Config) { cfg.Sessions, cfg.Now = checker, sessions.Now }

	rec := httptest.NewRecorder()

	var step job.ConfirmAuth

	switch path {
	case revealURL:
		checkRevealed(t, req, configure)
	case confirmURL(testJob):
		svc := newActionsRig(t).svc
		r := proofRig(t, policy, identity.KindPerson, func(cfg *jobsapi.Config) {
			configure(cfg)

			cfg.Starter = svc
		})
		r.h.ServeHTTP(rec, req)

		if calls := svc.confirmed(); len(calls) == 1 {
			step = calls[0].actor.ConfirmAuth
		}

		checkSSOStep(t, path, rec, step)
	default:
		// The approval of a destroy needs a second factor, so the job is an apply.
		r := proofRig(t, policy, identity.KindPerson, func(cfg *jobsapi.Config) {
			configure(cfg)

			j := runningJob(t, testJob)
			j.State = job.StateAwaitingApproval
			cfg.Jobs = newFakeJobs(j)
		})
		r.h.ServeHTTP(rec, req)

		if calls := r.svc.called(); len(calls) == 1 {
			step = calls[0].actor.ConfirmAuth
		}

		checkSSOStep(t, path, rec, step)
	}
}

// checkRevealed sends req to the plan reveal and fails unless the answer holds the
// plain values.
func checkRevealed(t *testing.T, req *http.Request, configure func(*jobsapi.Config)) {
	t.Helper()

	rec := httptest.NewRecorder()
	newRevealRig(t, true, configure).h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), planSecret) {
		t.Errorf("reveal = %d %s, want the plain values", rec.Code, rec.Body.String())
	}
}

// checkSSOStep fails unless the answer rec of path stored one verdict, with the
// proof step of an SSO sign-in.
func checkSSOStep(t *testing.T, path string, rec *httptest.ResponseRecorder, step job.ConfirmAuth) {
	t.Helper()

	if rec.Code != http.StatusCreated || step != job.ConfirmAuthSSO {
		t.Errorf("%s = %d with the step %q, want 201 with the SSO step", path, rec.Code, step)
	}
}

// signedInRequest starts a session as a sign-in with SSO does, and returns a
// request to path with both cookies of the session.
func signedInRequest(t *testing.T, sessions *session.Sessions, sealer session.Sealer, path string) *http.Request {
	t.Helper()

	now := sessions.Now()

	e := storetest.ServerChange(now, "")
	e.Channel = audit.ChannelConsole

	sess, secret, err := sessions.Start(t.Context(), e, session.Start{
		AuthTime: now, PrincipalID: "prn-1", Provider: "corp", SourceIP: "192.0.2.1", UserAgent: "test",
		Generation: 0, Stored: false, Alert: nil, Reason: "",
	})
	if err != nil {
		t.Fatalf("start the session: %v", err)
	}

	access, err := sealer.SealAccess(t.Context(), session.AccessClaims{
		Claims: sessionauth.ClaimsOf(sess, sessionauth.SignInSSO, now), IssuedAt: now,
		ExpiresAt: now.Add(session.AccessLifetime), KeyID: "",
	})
	if err != nil {
		t.Fatalf("seal the access cookie: %v", err)
	}

	body := map[string]string{
		approvalsURL(testJob): goodApprove,
		confirmURL(testJob):   goodConfirm,
		revealURL:             revealBody,
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body[path]))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set(sessionauth.CSRFHeader, session.CSRFValue(secret))

	for name, value := range map[string]string{sessionauth.Cookie: secret.Reveal(), sessionauth.AccessCookie: access} {
		req.AddCookie(&http.Cookie{
			Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, Name: name, Value: value,
		})
	}

	return req
}
