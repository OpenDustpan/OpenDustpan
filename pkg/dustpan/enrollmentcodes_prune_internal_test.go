package dustpan

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// pruneEntry returns a base entry of the prune test.
func pruneEntry(at time.Time, action string) audit.Entry {
	var e audit.Entry

	e.At, e.Namespace, e.Subject = at, audit.ServerScope, "test"
	e.Action, e.Object, e.Channel = action, "principal:prn-ann", audit.ChannelAPI
	e.Kind, e.Outcome = audit.KindChange, audit.OutcomeSuccess

	return e
}

// TestPruneEnrollmentCodesOnSchedule proves that the run of the sign-in prune
// also deletes the enrollment codes that expired.
func TestPruneEnrollmentCodesOnSchedule(t *testing.T) {
	t.Parallel()

	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	start := time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC)

	var p principal.Principal

	p.ID, p.Subject, p.DisplayName, p.Kind = "prn-ann", "ann", "ann", principal.KindPerson
	p.Source, p.CreatedAt, p.UpdatedAt = principal.SourceLocal, start, start

	if err = st.CreatePrincipal(t.Context(), p, pruneEntry(start, "test")); err != nil {
		t.Fatalf("create the person: %v", err)
	}

	code := mfa.EnrollmentCode{
		CreatedAt: start, ExpiresAt: start.Add(mfa.DefaultEnrollmentCodeLife), ID: "enc-one", PersonID: p.ID,
		CreatedBy: "prn-boss", Reason: "new laptop",
	}

	denied := pruneEntry(start, "test")
	denied.Outcome = audit.OutcomeDenied

	err = st.IssueEnrollmentCode(t.Context(), code, mfa.DigestOf([]byte("code")),
		func(mfa.EnrollmentCode) audit.Entry { return pruneEntry(start, "test") }, pruneEntry(start, "test"), denied)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}

	now := func() time.Time { return code.ExpiresAt }

	codes, err := mfasvc.NewEnrollmentCodes(mfasvc.EnrollmentCodesConfig{
		Store: st, Audit: st, Locks: st, Now: now, Log: nil, Authorizer: nil, Reach: nil, FreshWindow: nil,
		Life: func(context.Context) (time.Duration, error) { return mfa.DefaultEnrollmentCodeLife, nil },
	})
	if err != nil {
		t.Fatalf("enrollment codes: %v", err)
	}

	sessions, err := session.NewSessions(
		session.SessionsConfig{Store: st, Providers: nil, Inactivity: nil, Now: now},
	)
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	log := &bytes.Buffer{}
	srv := sweepChainServer(t, log, nil, nil, nil)
	srv.signInRequests, srv.enrollmentCodes = sessions, codes

	srv.pruneSignInRequestsOnce(t.Context())

	if !strings.Contains(log.String(), "pruned the expired enrollment codes") {
		t.Fatalf("log = %q, want a prune of the code", log.String())
	}
}
