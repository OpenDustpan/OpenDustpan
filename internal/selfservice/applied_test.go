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
		Credential: identity.CredentialAccessToken, TokenID: "tok-1", Job: "", NoWrite: false,
	}
}

func noWriteFacts() selfservice.AppliedFacts {
	return selfservice.AppliedFacts{
		Version: "", Subject: "", PrincipalKind: "", Credential: "", TokenID: "", Job: "job-1", NoWrite: true,
	}
}

// TestNewAppliedRefusesIncompleteFacts proves that no applied revision can have
// facts that are missing, hostile or in conflict.
func TestNewAppliedRefusesIncompleteFacts(t *testing.T) {
	t.Parallel()

	var none selfservice.AppliedFacts

	for name, edit := range map[string]func(f *selfservice.AppliedFacts){
		"no facts":              func(f *selfservice.AppliedFacts) { *f = none },
		"no version":            func(f *selfservice.AppliedFacts) { f.Version = "" },
		"no subject":            func(f *selfservice.AppliedFacts) { f.Subject = "" },
		"an unknown kind":       func(f *selfservice.AppliedFacts) { f.PrincipalKind = "robot" },
		"no credential":         func(f *selfservice.AppliedFacts) { f.Credential = "" },
		"an unknown credential": func(f *selfservice.AppliedFacts) { f.Credential = "ci" },
		"the server":            func(f *selfservice.AppliedFacts) { f.Credential = identity.CredentialServer },
		"a job with no token":   func(f *selfservice.AppliedFacts) { f.Job = "job-1" },
		"a job token of no job": func(f *selfservice.AppliedFacts) { f.Credential = identity.CredentialJobToken },
		"a long version":        func(f *selfservice.AppliedFacts) { f.Version = strings.Repeat("a", 257) },
		"a long token ID":       func(f *selfservice.AppliedFacts) { f.TokenID = strings.Repeat("a", 257) },
		"a hidden character":    func(f *selfservice.AppliedFacts) { f.TokenID = "tok\n1" },
		"no write and no job": func(f *selfservice.AppliedFacts) {
			*f = noWriteFacts()
			f.Job = ""
		},
		"no write and a version": func(f *selfservice.AppliedFacts) {
			*f = noWriteFacts()
			f.Version = "sv-1"
		},
		"a long job ID": func(f *selfservice.AppliedFacts) {
			*f = noWriteFacts()
			f.Job = job.ID(strings.Repeat("a", audit.MaxJobIDLen+1))
		},
	} {
		f := writeFacts()
		edit(&f)

		if a, err := selfservice.NewApplied(f); !errors.Is(err, selfservice.ErrInvalid) || a != nil {
			t.Errorf("NewApplied(%s) = %v, %v, want ErrInvalid", name, a, err)
		}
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
		{identity.CredentialSession, "", "", selfservice.ApplyOriginUnknown},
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
