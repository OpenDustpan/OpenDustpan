package jobs_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/errcode/errcodetest"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

type verdictSession struct {
	match session.Match
	now   time.Time
}

func (v verdictSession) Now() time.Time { return v.now }
func (v verdictSession) Authenticate(context.Context, session.Secret, audit.Entry) (session.Match, error) {
	return v.match, nil
}

// noGeneration opens each access cookie as one with no session generation, as a
// server that sealed such a cookie before could have made it. The sealer of the
// ring refuses to seal one.
type noGeneration struct {
	session.Sealer
}

func (s noGeneration) OpenAccess(ctx context.Context, raw string, now time.Time) (session.AccessClaims, error) {
	c, err := s.Sealer.OpenAccess(ctx, raw, now)
	c.Generation = 0

	return c, err
}

func (v verdictSession) AuthenticateSignOut(
	ctx context.Context,
	k session.Secret,
	e audit.Entry,
) (session.Match, error) {
	return v.Authenticate(ctx, k, e)
}

func (v verdictSession) AuthenticateAgain(ctx context.Context, k session.Secret) (session.Match, error) {
	var none audit.Entry

	return v.Authenticate(ctx, k, none)
}

type proofCase struct {
	name   string
	method sessionauth.SignInMethod
	age    time.Duration
	want   job.ConfirmAuth
}

func signedVerdict(
	t *testing.T,
	tc proofCase,
	path, body string,
) (*http.Request, verdictSession, *sessionauth.Checker) {
	t.Helper()

	return signedVerdictOf(t, tc, "", path, body)
}

// signedVerdictOf is signedVerdict for a session of the sign-in provider.
func signedVerdictOf(
	t *testing.T,
	tc proofCase,
	provider, path, body string,
) (*http.Request, verdictSession, *sessionauth.Checker) {
	t.Helper()
	ring := sessionkeytest.NewRingHarness(t)
	now := ring.Clock.Now()
	var m session.Match
	m.Session.ID, m.Session.PrincipalID, m.Session.Generation = "ses-1", "prn-1", 2
	m.Session.CreatedAt, m.Session.AuthTime = now.Add(-tc.age), now.Add(-tc.age)
	m.Session.Provider = provider
	m.Owner.ID, m.Owner.Subject, m.Owner.Kind = "prn-1", "ada", principal.KindPerson
	if tc.name == "former owner" {
		m.Session.PrincipalID, m.Owner.ID = "prn-old", "prn-old"
	}
	m.Generation, m.Policy = 2, session.DefaultPolicy()
	claims := sessionauth.ClaimsOf(m.Session, tc.method, m.Session.CreatedAt)
	editProof(tc.name, &claims, &m)
	issued := now
	if tc.name == "expired" {
		issued = now.Add(-session.AccessLifetime)
	}
	access, err := ring.Ring.Sealer().
		SealAccess(t.Context(), session.AccessClaims{Claims: claims, IssuedAt: issued, ExpiresAt: issued.Add(session.AccessLifetime), KeyID: ""})
	if err != nil {
		t.Fatal("seal access")
	}
	v := verdictSession{match: m, now: now}
	sealer := session.Sealer(ring.Ring.Sealer())
	if tc.name == "no generation" {
		sealer = noGeneration{Sealer: sealer}
	}
	checker, err := sessionauth.New(v, nil, sessionauth.WithSealer(sealer),
		sessionauth.WithStepMethods(stepMethodOfTest))
	if err != nil {
		t.Fatal(err)
	}
	secret, err := session.NewSecret()
	if err != nil {
		t.Fatal("new secret")
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set(sessionauth.CSRFHeader, session.CSRFValue(secret))
	req.Header.Set("X-Auth-At", "untrusted")
	req.AddCookie(
		&http.Cookie{
			Secure:   true,
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
			Name:     sessionauth.Cookie,
			Value:    secret.Reveal(),
		},
	)
	if tc.name == "forged" {
		access += "!"
	}
	if tc.name != "missing" {
		req.AddCookie(
			&http.Cookie{
				Secure:   true,
				HttpOnly: true,
				SameSite: http.SameSiteStrictMode,
				Name:     sessionauth.AccessCookie,
				Value:    access,
			},
		)
	}
	if tc.name == "token" {
		req.Header.Set("Authorization", "token "+testToken)
	}
	return req, v, checker
}

func TestApproveFreshProof(t *testing.T) {
	t.Parallel()
	const mfa = sessionauth.SignInPasswordMFA
	for _, tc := range []proofCase{
		{"MFA", mfa, time.Minute, job.ConfirmAuthMFA},
		{"passkey", sessionauth.SignInPasskey, job.ConfirmFreshness, job.ConfirmAuthMFA},
		{"SSO", sessionauth.SignInSSO, time.Minute, ""},
		{"password", sessionauth.SignInPassword, time.Minute, ""},
		{"missing", mfa, time.Minute, ""},
		{"forged", mfa, time.Minute, ""},
		{"stale", mfa, job.ConfirmFreshness + time.Millisecond, ""},
		{"future", mfa, -time.Minute, ""},
		{"expired", mfa, session.AccessLifetime, ""},
		{"old generation", mfa, time.Minute, ""},
		{"no generation", mfa, time.Minute, ""},
		{"bad window", mfa, time.Millisecond, ""},
		{"agent", mfa, time.Minute, ""},
		{"unknown", mfa, time.Minute, ""},
		{"no time", mfa, time.Minute, ""},
		{"other owner", mfa, time.Minute, ""},
		{"other session", mfa, time.Minute, ""},
		{"short window", mfa, time.Minute + time.Millisecond, ""},
		{"zero window", mfa, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkApproveProof(t, tc)
		})
	}
}

func TestConfirmFreshProof(t *testing.T) {
	t.Parallel()
	for _, tc := range []proofCase{
		{"SSO", sessionauth.SignInSSO, time.Minute, job.ConfirmAuthSSO},
		{"passkey", sessionauth.SignInPasskey, time.Minute, job.ConfirmAuthMFA},
		{"token", sessionauth.SignInPasskey, time.Minute, ""},
		{"password", sessionauth.SignInPassword, time.Minute, ""},
		{"stale", sessionauth.SignInPasskey, time.Hour, ""},
		{"short window", sessionauth.SignInPasskey, time.Minute + time.Millisecond, ""},
		{"zero window", sessionauth.SignInPasskey, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkConfirmProof(t, tc, nil)
			checkConfirmProof(t, tc, freshstep.PolicyFunc(func(context.Context) bool { return false }))
		})
	}
}

func TestVerdictNamespaceBeforeLookup(t *testing.T) {
	t.Parallel()
	for _, path := range []string{approvalsURL(testJob), confirmURL(testJob)} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			req, v, checker := signedVerdict(
				t,
				proofCase{"MFA", sessionauth.SignInPasswordMFA, time.Minute, job.ConfirmAuthMFA},
				path,
				goodConfirm,
			)
			j := runningJob(t, testJob)
			j.Spec.Operation, j.State = job.OperationDestroy, job.StateAwaitingApproval
			jobs := newFakeJobs(j)
			r := proofRig(
				t,
				nil,
				identity.KindPerson,
				func(cfg *jobsapi.Config) { cfg.Sessions, cfg.Now, cfg.Jobs = checker, v.Now, jobs },
			)
			r.authz.revoke(string(identity.ActionNamespaceRead) + " acme")
			rec := httptest.NewRecorder()
			r.h.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound || len(jobs.called()) != 0 || len(r.svc.called()) != 0 ||
				rec.Header().Get("ETag") != "" {
				t.Fatal("want concealed job with no lookup or write")
			}
			checkDenialEntries(t, r.entries.entries, 1, "denied by policy", "acme")
		})
	}
}

func editProof(name string, claims *session.Claims, m *session.Match) {
	switch name {
	case "old generation":
		claims.Generation--
	case "other owner":
		m.Owner.ID = "prn-2"
	case "other session":
		claims.SignInID = "ses-2"
	case "short window":
		m.Policy.FreshAuth = time.Minute
	case "zero window":
		m.Policy.FreshAuth = 0
	case "bad window":
		m.Policy.FreshAuth = time.Second
	case "agent":
		m.Owner.Kind = principal.KindAgent
	case "unknown":
		claims.FreshKind = "untrusted"
	case "no time":
		claims.FreshAt = time.Time{}
	default:
		return
	}
}

func checkApproveProof(t *testing.T, tc proofCase) {
	t.Helper()
	req, v, checker := signedVerdict(t, tc, approvalsURL(testJob), goodApprove)
	on := freshstep.PolicyFunc(func(context.Context) bool { return true })
	r := proofRig(t, on, identity.KindPerson, func(cfg *jobsapi.Config) { cfg.Sessions, cfg.Now = checker, v.Now })
	rec := httptest.NewRecorder()
	r.h.ServeHTTP(rec, req)
	calls := r.svc.called()
	if tc.want != "" {
		if rec.Code != http.StatusCreated || len(calls) != 1 || calls[0].actor.ConfirmAuth != tc.want ||
			!calls[0].actor.AuthAt.Equal(v.match.Session.CreatedAt) {
			t.Fatalf("status %d, want one approval with the session step", rec.Code)
		}
		return
	}
	checkProofDenial(t, r, rec)
}

func checkProofDenial(t *testing.T, r *approveRig, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusForbidden || len(r.svc.called()) != 0 || rec.Header().Get("ETag") != "" {
		t.Fatalf("status %d, want refusal before approval", rec.Code)
	}
	errcodetest.CheckAnswer(
		t,
		errcodetest.ShapeCamelCase,
		rec.Code,
		rec.Body.Bytes(),
		errcodetest.Want{Code: errcode.MFAFreshStepRequired, Args: nil, RequestBody: nil},
	)
	checkVerdictCanary(t, r, rec)
	checkDestroyFreshRefusal(t, rec, r.entries)
	e := r.entries.entries[0]
	if e.Namespace != "acme" || e.Object != "opentofu:acme/net" || e.Subject != "ada" ||
		e.Reason != "the approval of a destroy needs a fresh MFA step on POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/approvals" ||
		strings.Contains(rec.Body.String(), "untrusted") {
		t.Fatal("wrong denial scope or reason")
	}
}

func checkConfirmProof(t *testing.T, tc proofCase, policy freshstep.Policy) {
	t.Helper()
	req, v, checker := signedVerdict(t, tc, confirmURL(testJob), goodConfirm)
	svc := newActionsRig(t).svc
	if tc.want == "" {
		svc.err = job.ErrAuthStale
	}
	r := proofRig(
		t,
		policy,
		identity.KindPerson,
		func(cfg *jobsapi.Config) { cfg.Starter, cfg.Sessions, cfg.Now = svc, checker, v.Now },
	)
	rec := httptest.NewRecorder()
	r.h.ServeHTTP(rec, req)
	calls := svc.confirmed()
	if len(calls) != 1 || calls[0].actor.ConfirmAuth != tc.want {
		t.Fatal("wrong confirmation proof")
	}
	if tc.want == "" {
		errcodetest.CheckAnswer(
			t,
			errcodetest.ShapeCamelCase,
			rec.Code,
			rec.Body.Bytes(),
			errcodetest.Want{Code: errcode.MFAFreshStepRequired, Args: nil, RequestBody: nil},
		)
		if !calls[0].actor.AuthAt.IsZero() || rec.Code != http.StatusForbidden || len(r.entries.entries) != 1 {
			t.Fatal("want refusal without a step")
		}
		checkVerdictCanary(t, r, rec)
		checkConfirmationDenial(t, r, rec)
	} else if rec.Code != http.StatusCreated || !calls[0].actor.AuthAt.Equal(v.match.Session.CreatedAt) {
		t.Fatal("wrong time of the step")
	}
}

func checkConfirmationDenial(t *testing.T, r *approveRig, rec *httptest.ResponseRecorder) {
	t.Helper()
	e := r.entries.entries[0]
	const reason = "the confirmation needs a fresh authentication on POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/confirmations"
	if e.Namespace != "acme" || e.Object != "opentofu:acme/net" || e.Subject != "ada" || e.Reason != reason ||
		e.Action != string(identity.ActionUnitRunDestroy) ||
		rec.Header().Get("ETag") != "" {
		t.Fatal("wrong confirmation denial")
	}
}

func TestVerdictRejectsBodyProof(t *testing.T) {
	t.Parallel()
	for _, path := range []string{approvalsURL(testJob), confirmURL(testJob)} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			body := strings.TrimSuffix(goodConfirm, "}") + `,"authAt":"untrusted"}`
			req, v, checker := signedVerdict(
				t,
				proofCase{"MFA", sessionauth.SignInPasswordMFA, time.Minute, job.ConfirmAuthMFA},
				path,
				body,
			)
			r := proofRig(
				t,
				nil,
				identity.KindPerson,
				func(cfg *jobsapi.Config) { cfg.Sessions, cfg.Now = checker, v.Now },
			)
			rec := httptest.NewRecorder()
			r.h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest || len(r.svc.called()) != 0 || len(r.entries.entries) != 0 ||
				rec.Header().Get("ETag") != "" ||
				strings.Contains(rec.Body.String(), "untrusted") {
				t.Fatal("want invalid body with no verdict")
			}
			errcodetest.CheckAnswer(
				t,
				errcodetest.ShapeCamelCase,
				rec.Code,
				rec.Body.Bytes(),
				errcodetest.Want{Code: errcode.RequestBodyInvalid, Args: nil, RequestBody: nil},
			)
		})
	}
}

func TestVerdictAmbiguousAuthorization(t *testing.T) {
	t.Parallel()
	for _, values := range [][]string{{""}, {"", "token " + testToken}, {"token " + testToken, "token " + testToken}} {
		req, v, checker := signedVerdict(
			t,
			proofCase{"MFA", sessionauth.SignInPasswordMFA, time.Minute, job.ConfirmAuthMFA},
			approvalsURL(testJob),
			goodApprove,
		)
		for _, value := range values {
			req.Header.Add("Authorization", value)
		}
		jobs := newFakeJobs(runningJob(t, testJob))
		r := proofRig(
			t,
			nil,
			identity.KindPerson,
			func(cfg *jobsapi.Config) { cfg.Sessions, cfg.Now, cfg.Jobs = checker, v.Now, jobs },
		)
		rec := httptest.NewRecorder()
		r.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || len(jobs.called()) != 0 || len(r.svc.called()) != 0 ||
			len(r.entries.entries) != 0 ||
			rec.Header().Get("ETag") != "" {
			t.Fatal("want unauthenticated before lookup")
		}
	}
}

func TestVerdictMismatchedJob(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"id", "namespace"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			req, v, checker := signedVerdict(
				t,
				proofCase{"MFA", sessionauth.SignInPasswordMFA, time.Minute, job.ConfirmAuthMFA},
				approvalsURL(testJob),
				goodApprove,
			)
			j := runningJob(t, testJob)
			j.Spec.Operation, j.State = job.OperationDestroy, job.StateAwaitingApproval
			if field == "id" {
				j.ID = otherJob
			} else {
				j.Spec.Unit = unitOf(t, "other", testUnit)
			}
			jobs := newFakeJobs()
			jobs.jobs[testJob] = j
			r := proofRig(
				t,
				nil,
				identity.KindPerson,
				func(cfg *jobsapi.Config) { cfg.Sessions, cfg.Now, cfg.Jobs = checker, v.Now, jobs },
			)
			rec := httptest.NewRecorder()
			r.h.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound || len(r.svc.called()) != 0 || len(r.entries.entries) != 0 ||
				rec.Header().Get("ETag") != "" {
				t.Fatal("want hidden job and no approval")
			}
		})
	}
}

func TestApproveProofIgnoredWithSettingOff(t *testing.T) {
	t.Parallel()
	for _, tc := range []proofCase{
		{"password", sessionauth.SignInPassword, time.Minute, ""},
		{"MFA", sessionauth.SignInPasswordMFA, time.Minute, ""},
		{"short window", sessionauth.SignInPasswordMFA, time.Minute + time.Millisecond, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := 0
			off := freshstep.PolicyFunc(func(context.Context) bool {
				reads++
				return false
			})
			req, v, checker := signedVerdict(t, tc, approvalsURL(testJob), goodApprove)
			r := proofRig(
				t,
				off,
				identity.KindPerson,
				func(cfg *jobsapi.Config) { cfg.Sessions, cfg.Now = checker, v.Now },
			)
			rec := httptest.NewRecorder()
			r.h.ServeHTTP(rec, req)
			calls := r.svc.called()
			if reads != 1 || rec.Code != http.StatusCreated || len(calls) != 1 || calls[0].actor.ConfirmAuth != "" ||
				!calls[0].actor.AuthAt.IsZero() || calls[0].actor.Principal.Subject != "ada" ||
				len(r.entries.entries) != 0 {
				t.Fatal("want one setting read and one approval without a step")
			}
			checkVerdictCanary(t, r, rec)
		})
	}
}

func TestApproveSettingReadFailure(t *testing.T) {
	t.Parallel()
	policy := freshstep.NewPolicy(func(context.Context) (bool, error) {
		return false, context.DeadlineExceeded
	})
	tc := proofCase{"short window", sessionauth.SignInPasswordMFA, time.Minute + time.Millisecond, ""}
	req, v, checker := signedVerdict(t, tc, approvalsURL(testJob), goodApprove)
	r := proofRig(t, policy, identity.KindPerson, func(cfg *jobsapi.Config) { cfg.Sessions, cfg.Now = checker, v.Now })
	rec := httptest.NewRecorder()
	r.h.ServeHTTP(rec, req)
	checkProofDenial(t, r, rec)
}

func checkVerdictCanary(t *testing.T, r *approveRig, rec *httptest.ResponseRecorder) {
	t.Helper()
	data, err := json.Marshal([]any{rec.Header(), rec.Body.String(), r.entries.entries})
	if err != nil || strings.Contains(string(data), "untrusted") {
		t.Fatal("cannot verify that the response and audit exclude the untrusted header")
	}
}

func TestConfirmationBindsStarterID(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"", "prn-replaced"} {
		t.Run("starter-"+id, func(t *testing.T) {
			t.Parallel()
			req, v, checker := signedVerdict(
				t,
				proofCase{"MFA", sessionauth.SignInPasswordMFA, time.Minute, job.ConfirmAuthMFA},
				confirmURL(testJob),
				goodConfirm,
			)
			svc := newActionsRig(t).svc
			j := runningJob(t, testJob)
			j.Spec.Operation, j.State, j.StartedByID = job.OperationDestroy, job.StateAwaitingApproval, id
			r := proofRig(t, nil, identity.KindPerson, func(cfg *jobsapi.Config) {
				cfg.Starter, cfg.Sessions, cfg.Now, cfg.Jobs = svc, checker, v.Now, newFakeJobs(j)
			})
			rec := httptest.NewRecorder()
			r.h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || len(svc.confirmed()) != 0 || rec.Header().Get("ETag") != "" ||
				len(r.entries.entries) != 1 {
				t.Fatal("want one denial before confirmation")
			}
			errcodetest.CheckAnswer(
				t,
				errcodetest.ShapeCamelCase,
				rec.Code,
				rec.Body.Bytes(),
				errcodetest.Want{Code: errcode.AccessDenied, Args: nil, RequestBody: nil},
			)
			e := r.entries.entries[0]
			const reason = "only the person who started the job can confirm or reject it on POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/confirmations"
			if e.Action != string(job.ActionUnitRunDestroy) || e.Object != "opentofu:acme/net" ||
				e.Namespace != "acme" ||
				e.Reason != reason {
				t.Fatal("wrong denial")
			}
		})
	}
}

func TestRejectConfirmationBindsSessionOwnerWithoutStep(t *testing.T) {
	t.Parallel()
	req, v, checker := signedVerdict(
		t,
		proofCase{"former owner", sessionauth.SignInPassword, time.Minute, ""},
		confirmURL(testJob),
		`{"verdict":"reject"}`,
	)
	svc := newActionsRig(t).svc
	r := proofRig(t, nil, identity.KindPerson, func(cfg *jobsapi.Config) {
		cfg.Starter, cfg.Sessions, cfg.Now = svc, checker, v.Now
	})
	rec := httptest.NewRecorder()
	r.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || len(svc.confirmed()) != 0 || rec.Header().Get("ETag") != "" ||
		len(r.entries.entries) != 1 {
		t.Fatal("want one denial before rejection")
	}
	errcodetest.CheckAnswer(
		t,
		errcodetest.ShapeCamelCase,
		rec.Code,
		rec.Body.Bytes(),
		errcodetest.Want{Code: errcode.AccessDenied, Args: nil, RequestBody: nil},
	)
}
