package selfservice_test

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

func writeFacts() selfservice.AppliedFacts {
	return selfservice.AppliedFacts{
		Version: "sv-1", Subject: "alice", PrincipalKind: identity.KindPerson,
		Credential: identity.CredentialAccessToken, TokenID: "tok-1", Bootstrap: false, Job: "", NoWrite: false,
	}
}

func noWriteFacts() selfservice.AppliedFacts {
	return selfservice.AppliedFacts{
		Version:       "",
		Subject:       "",
		PrincipalKind: "",
		Credential:    "",
		TokenID:       "",
		Bootstrap:     false,
		Job:           "job-1",
		NoWrite:       true,
	}
}

func bootstrapFacts() selfservice.AppliedFacts {
	f := writeFacts()
	f.Subject, f.PrincipalKind, f.TokenID, f.Bootstrap = "admin", "", "", true

	return f
}

// TestIncompleteFacts proves that NewApplied refuses facts that are missing,
// hostile or in conflict, and that RecordApplied gives a record with the cause
// and with none of the facts.
func TestIncompleteFacts(t *testing.T) {
	t.Parallel()

	var none selfservice.AppliedFacts

	write, noWrite, bootstrap := writeFacts(), noWriteFacts(), bootstrapFacts()

	for _, tc := range []struct {
		edit func(f *selfservice.AppliedFacts)
		name string
		want selfservice.ApplyCause
		from selfservice.AppliedFacts
	}{
		{func(f *selfservice.AppliedFacts) { *f = none }, "no facts", selfservice.ApplyCauseMissing, write},
		{func(f *selfservice.AppliedFacts) { f.Version = "" }, "no version", selfservice.ApplyCauseVersion, write},
		{func(f *selfservice.AppliedFacts) { f.Subject = "" }, "no subject", selfservice.ApplyCausePrincipal, write},
		{func(f *selfservice.AppliedFacts) { f.PrincipalKind = "" }, "no kind", selfservice.ApplyCauseKind, write},
		{
			func(f *selfservice.AppliedFacts) { f.PrincipalKind = "robot" },
			"an unknown kind", selfservice.ApplyCauseKind, write,
		},
		{
			func(f *selfservice.AppliedFacts) { f.PrincipalKind = selfservice.ApplyKindBootstrap },
			"a kind that claims the bootstrap administrator", selfservice.ApplyCauseKind, write,
		},
		{
			func(f *selfservice.AppliedFacts) { f.Subject, f.PrincipalKind = "admin", "" },
			"a subject that looks like the bootstrap administrator", selfservice.ApplyCauseKind, write,
		},
		{
			func(f *selfservice.AppliedFacts) { f.Credential = "" },
			"no credential", selfservice.ApplyCauseAuth, write,
		},
		{
			func(f *selfservice.AppliedFacts) { f.Credential = "ci" },
			"an unknown credential", selfservice.ApplyCauseAuth, write,
		},
		{
			func(f *selfservice.AppliedFacts) { f.Credential = identity.CredentialServer },
			"the server", selfservice.ApplyCauseAuth, write,
		},
		{
			func(f *selfservice.AppliedFacts) { f.Job = "job-1" },
			"a job with no job token", selfservice.ApplyCauseConflict, write,
		},
		{
			func(f *selfservice.AppliedFacts) { f.Credential = identity.CredentialJobToken },
			"a job token of no job", selfservice.ApplyCauseConflict, write,
		},
		{
			func(f *selfservice.AppliedFacts) { f.Version = strings.Repeat("a", 257) },
			"a long version", selfservice.ApplyCauseID, write,
		},
		{
			func(f *selfservice.AppliedFacts) { f.TokenID = strings.Repeat("a", 257) },
			"a long token ID", selfservice.ApplyCauseID, write,
		},
		{
			func(f *selfservice.AppliedFacts) { f.TokenID = "tok\n1" },
			"a hidden character", selfservice.ApplyCauseID, write,
		},
		{
			func(f *selfservice.AppliedFacts) { f.Version = "sv\xff" },
			"an ID of no UTF-8", selfservice.ApplyCauseID, write,
		},
		{
			func(f *selfservice.AppliedFacts) { f.PrincipalKind = identity.KindPerson },
			"a bootstrap administrator with a record", selfservice.ApplyCauseConflict, bootstrap,
		},
		{
			func(f *selfservice.AppliedFacts) { f.TokenID = "tok-1" },
			"a bootstrap administrator with a stored token", selfservice.ApplyCauseConflict, bootstrap,
		},
		{
			func(f *selfservice.AppliedFacts) { f.Credential = identity.CredentialSession },
			"a bootstrap administrator with a session", selfservice.ApplyCauseConflict, bootstrap,
		},
		{func(f *selfservice.AppliedFacts) { f.Job = "" }, "no write, no job", selfservice.ApplyCauseConflict, noWrite},
		{
			func(f *selfservice.AppliedFacts) { f.Version = "sv-1" },
			"no write and a version", selfservice.ApplyCauseConflict, noWrite,
		},
		{
			func(f *selfservice.AppliedFacts) { f.Job = job.ID(strings.Repeat("a", audit.MaxJobIDLen+1)) },
			"a long job ID", selfservice.ApplyCauseID, noWrite,
		},
	} {
		f := tc.from
		tc.edit(&f)

		if a, err := selfservice.NewApplied(f); !errors.Is(err, selfservice.ErrInvalid) || a != nil {
			t.Errorf("NewApplied(%s) = %v, %v, want ErrInvalid", tc.name, a, err)
		}

		got := selfservice.RecordApplied(selfservice.HomeOpenDustpan, f)
		if got.Cause() != tc.want || got.Facts() != none || got.Origin() != selfservice.ApplyOriginNotRecorded {
			t.Errorf("RecordApplied(%s) = %+v, want the cause %s and no fact", tc.name, got, tc.want)
		}

		if c := changesText(got); c != "apply-origin=not-recorded apply-cause="+string(tc.want) {
			t.Errorf("Changes(%s) = %s, want only the cause", tc.name, c)
		}
	}
}

func changesText(a *selfservice.Applied) string {
	out := make([]string, 0, len(a.Changes()))
	for _, c := range a.Changes() {
		out = append(out, c.Key+"="+c.New)
	}

	return strings.Join(out, " ")
}

// TestRecordApplied proves that facts that agree stay as they are, and that a
// request in git has no apply without a state write.
func TestRecordApplied(t *testing.T) {
	t.Parallel()

	for _, f := range []selfservice.AppliedFacts{writeFacts(), bootstrapFacts(), noWriteFacts()} {
		if a := selfservice.RecordApplied(selfservice.HomeOpenDustpan, f); a.Cause() != "" || a.Facts() != f {
			t.Errorf("RecordApplied(%+v) = %+v, want the facts", f, a)
		}
	}

	a := selfservice.RecordApplied(selfservice.HomeGit, noWriteFacts())
	if a.Cause() != selfservice.ApplyCauseConflict {
		t.Errorf("RecordApplied(git, no write) = %+v, want a conflict", a)
	}

	if a, err := selfservice.NewUnrecorded("the disk is full"); !errors.Is(err, selfservice.ErrInvalid) || a != nil {
		t.Errorf("NewUnrecorded(a raw text) = %v, %v, want ErrInvalid", a, err)
	}
}

// TestBootstrapApplied proves that the bootstrap administrator has its own kind,
// also for a job that it started.
func TestBootstrapApplied(t *testing.T) {
	t.Parallel()

	const want = "apply-origin=unknown apply-state-version=sv-1 apply-subject=admin " +
		"apply-principal-kind=bootstrap-administrator apply-credential=access-token"

	a := selfservice.RecordApplied(selfservice.HomeGit, bootstrapFacts())
	if got := changesText(a); got != want || a.PrincipalKind() != selfservice.ApplyKindBootstrap {
		t.Errorf("Changes() = %s, want %s", got, want)
	}

	f := bootstrapFacts()
	f.Credential, f.Job = identity.CredentialJobToken, "job-1"

	if a := selfservice.RecordApplied(selfservice.HomeGit, f); a.Origin() != selfservice.ApplyOriginJob {
		t.Errorf("RecordApplied(a job of the bootstrap administrator) = %+v, want the origin job", a)
	}
}

// TestAppliedOrigin proves that the origin comes only from the credential, and
// that an access token and a session never count as a CI or a workstation.
func TestAppliedOrigin(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		credential identity.Credential
		kind       identity.Kind
		job        string
		want       selfservice.ApplyOrigin
	}{
		{identity.CredentialJobToken, identity.KindPerson, "job-1", selfservice.ApplyOriginJob},
		{identity.CredentialTrustToken, identity.KindWorkload, "", selfservice.ApplyOriginWorkload},
		{identity.CredentialAccessToken, identity.KindPerson, "", selfservice.ApplyOriginUnknown},
		{identity.CredentialAccessToken, identity.KindService, "", selfservice.ApplyOriginUnknown},
		{identity.CredentialAccessToken, identity.KindWorkload, "", selfservice.ApplyOriginUnknown},
		{identity.CredentialSession, identity.KindPerson, "", selfservice.ApplyOriginUnknown},
	} {
		f := writeFacts()
		f.Credential, f.PrincipalKind = tc.credential, tc.kind

		if tc.job != "" {
			f.Job = noWriteFacts().Job
		}

		a, err := selfservice.NewApplied(f)
		if err != nil {
			t.Fatalf("NewApplied(%s, %s) = %v, want nil", tc.credential, tc.kind, err)
		}

		if got := a.Origin(); got != tc.want || a.Facts() != f {
			t.Errorf("Origin(%s, %s) = %s, want %s", tc.credential, tc.kind, got, tc.want)
		}
	}

	a, err := selfservice.NewApplied(noWriteFacts())
	if err != nil || a.Origin() != selfservice.ApplyOriginJob {
		t.Errorf("NewApplied(no write) = %v, %v, want the origin job", a, err)
	}
}

// TestAppliedChanges proves that the audit entry must hold each fact.
func TestAppliedChanges(t *testing.T) {
	t.Parallel()

	a, err := selfservice.NewApplied(writeFacts())
	if err != nil {
		t.Fatalf("NewApplied() = %v, want nil", err)
	}

	got := make([]string, 0, len(a.Changes()))
	for _, c := range a.Changes() {
		got = append(got, c.Key+"="+c.New)
	}

	want := []string{
		"apply-origin=unknown", "apply-state-version=sv-1", "apply-subject=alice", "apply-principal-kind=person",
		"apply-credential=access-token", "apply-token=tok-1",
	}
	if !slices.Equal(got, want) {
		t.Errorf("Changes() = %v, want %v", got, want)
	}

	var e audit.Entry

	e.Changes = a.Changes()
	if err := selfservice.CheckAppliedEntry([]audit.Entry{e}, a); err != nil {
		t.Errorf("CheckAppliedEntry() = %v, want nil", err)
	}

	for i := range e.Changes {
		short := e
		short.Changes = slices.Delete(slices.Clone(e.Changes), i, i+1)

		wrong := e
		wrong.Changes = slices.Clone(e.Changes)
		wrong.Changes[i].New = "other"

		for _, bad := range []audit.Entry{short, wrong} {
			if err := selfservice.CheckAppliedEntry([]audit.Entry{bad}, a); !errors.Is(err, audit.ErrInvalidEntry) {
				t.Errorf("CheckAppliedEntry(without %s) = %v, want ErrInvalidEntry", e.Changes[i].Key, err)
			}
		}
	}
}

// TestAppliedTakesEachSubject proves that no subject of an identity provider
// keeps a revision in flight: the record and the audit log take each one.
func TestAppliedTakesEachSubject(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ subject, shown string }{
		"a line break":        {"alice\nroot", `"alice\nroot"`},
		"a right-to-left":     {"alice\u202e", `"alice\u202e"`},
		"a NUL":               {"alice\x00", "alice\uFFFD"},
		"a text of no UTF-8":  {"alice\xff", "alice\uFFFD"},
		"many bytes":          {strings.Repeat("a", 5000), strings.Repeat("a", 1024-len(" [cut]")) + " [cut]"},
		"another script":      {"\u00e9lodie", "\u00e9lodie"},
		"many hidden letters": {strings.Repeat("\n", 1024), strconv.Quote(strings.Repeat("\n", 1024))},
	} {
		f := writeFacts()
		f.Subject = tc.subject

		a, err := selfservice.NewApplied(f)
		if err != nil {
			t.Errorf("NewApplied(%s) = %v, want nil", name, err)

			continue
		}

		var e audit.Entry

		e.Namespace, e.Subject, e.At = "payments", "server", time.UnixMilli(1)
		e.Action, e.Object, e.Changes = selfservice.ActionStateApply, "payments/postgres", a.Changes()
		e.Channel, e.Kind, e.Outcome = audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess

		if err := e.Validate(); err != nil {
			t.Errorf("the entry of %s = %v, want nil", name, err)
		}

		if got := a.Changes()[2].New; got != tc.shown {
			t.Errorf("Changes(%s) subject = %q, want %q", name, got, tc.shown)
		}

		if again, err := selfservice.NewApplied(a.Facts()); err != nil || again.Facts() != a.Facts() {
			t.Errorf("NewApplied(the stored facts of %s) = %v, %v, want the same facts", name, again, err)
		}
	}
}
