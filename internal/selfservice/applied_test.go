package selfservice_test

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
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
// and with at most the version and the job, which the reader takes back.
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
		if got.Cause() != tc.want || got.Origin() != selfservice.ApplyOriginNotRecorded {
			t.Errorf("RecordApplied(%s) = %+v, want the cause %s", tc.name, got, tc.want)
		}

		if again, err := selfservice.NewUnrecorded(got.Cause(), got.Facts()); err != nil || *again != *got {
			t.Errorf("NewUnrecorded(%s) = %+v, %v, want the record %+v", tc.name, again, err, got)
		}
	}
}

// kept returns facts with only a version and a job.
func kept(version string, id job.ID) selfservice.AppliedFacts {
	var f selfservice.AppliedFacts

	f.Version, f.Job = version, id

	return f
}

// TestKeptFacts proves that a record with a cause keeps the version and the job
// when each one is valid by itself, and never the writer.
func TestKeptFacts(t *testing.T) {
	t.Parallel()

	byJob := writeFacts()
	byJob.Credential, byJob.Job = identity.CredentialJobToken, "job-1"

	for _, tc := range []struct {
		edit func(f *selfservice.AppliedFacts)
		name string
		want string
	}{
		{
			func(f *selfservice.AppliedFacts) { f.PrincipalKind = "robot" }, "an unknown kind",
			"principal-kind-unknown apply-state-version=sv-1 apply-job=job-1",
		},
		{
			func(f *selfservice.AppliedFacts) { f.Bootstrap = true }, "a conflict of the writer",
			"facts-conflict apply-state-version=sv-1 apply-job=job-1",
		},
		{
			func(f *selfservice.AppliedFacts) { f.TokenID = "t\n" }, "a token ID that is not valid",
			"id-not-valid apply-state-version=sv-1 apply-job=job-1",
		},
		{
			func(f *selfservice.AppliedFacts) { f.Version = "s\n" }, "a version that is not valid",
			"id-not-valid apply-job=job-1",
		},
		{
			func(f *selfservice.AppliedFacts) { f.Job = "j\n" }, "a job that is not valid",
			"id-not-valid apply-state-version=sv-1",
		},
		{
			func(f *selfservice.AppliedFacts) { f.Version = "" }, "no version",
			"state-version-missing apply-job=job-1",
		},
		{
			func(f *selfservice.AppliedFacts) { f.Credential = identity.CredentialAccessToken },
			"a job with no job token", "facts-conflict apply-state-version=sv-1",
		},
		{
			func(f *selfservice.AppliedFacts) { f.Credential = "ci" }, "a job with an unknown credential",
			"credential-unknown apply-state-version=sv-1",
		},
	} {
		f := byJob
		tc.edit(&f)

		got := changesText(selfservice.RecordApplied(selfservice.HomeGit, f))
		if want := "apply-origin=not-recorded apply-cause=" + tc.want; got != want {
			t.Errorf("RecordApplied(%s) = %s, want %s", tc.name, got, want)
		}
	}
}

// TestNewUnrecordedIsStrict proves that the reader refuses each record that
// RecordApplied cannot make.
func TestNewUnrecordedIsStrict(t *testing.T) {
	t.Parallel()

	withWriter := kept("sv-1", "job-1")
	withWriter.Subject = "alice"

	for _, tc := range []struct {
		name  string
		cause selfservice.ApplyCause
		kept  selfservice.AppliedFacts
	}{
		{"a raw text", "the disk is full", kept("", "")},
		{"no cause", "", kept("sv-1", "job-1")},
		{"a subject", selfservice.ApplyCauseConflict, withWriter},
		{"no write", selfservice.ApplyCauseConflict, noWriteFacts()},
		{"a version that is not plain", selfservice.ApplyCauseID, kept("sv\n", "")},
		{"a long job ID", selfservice.ApplyCauseID, kept("", job.ID(strings.Repeat("a", audit.MaxJobIDLen+1)))},
		{"missing facts and a version", selfservice.ApplyCauseMissing, kept("sv-1", "")},
		{"missing facts and a job", selfservice.ApplyCauseMissing, kept("", "job-1")},
		{"a missing version and a version", selfservice.ApplyCauseVersion, kept("sv-1", "")},
		{"a missing subject and no version", selfservice.ApplyCausePrincipal, kept("", "job-1")},
		{"an unknown kind and no version", selfservice.ApplyCauseKind, kept("", "job-1")},
		{"an unknown credential and no version", selfservice.ApplyCauseAuth, kept("", "")},
		{"an unknown credential and a job", selfservice.ApplyCauseAuth, kept("sv-1", "job-1")},
	} {
		if a, err := selfservice.NewUnrecorded(tc.cause, tc.kept); !errors.Is(err, selfservice.ErrInvalid) || a != nil {
			t.Errorf("NewUnrecorded(%s) = %+v, %v, want ErrInvalid", tc.name, a, err)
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
	if a.Cause() != selfservice.ApplyCauseConflict || a.Facts() != kept("", "job-1") {
		t.Errorf("RecordApplied(git, no write) = %+v, want a conflict and the job", a)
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

// TestCheckAppliedHome proves that a state write of another job can apply a
// request in git, and that only the job of the revision applies a
// request with another home.
func TestCheckAppliedHome(t *testing.T) {
	t.Parallel()

	written := writeFacts()
	written.Credential, written.Job = identity.CredentialJobToken, "job-2"

	other := noWriteFacts()
	other.Job = "job-2"

	for name, tt := range map[string]struct {
		home  selfservice.HomeKind
		facts selfservice.AppliedFacts
		job   job.ID
		ok    bool
	}{
		"git, a state write of another job":         {selfservice.HomeGit, written, "job-1", true},
		"git, a state write of the job":             {selfservice.HomeGit, written, "job-2", true},
		"git, no state write":                       {selfservice.HomeGit, other, "job-2", false},
		"the server, a state write of another job":  {selfservice.HomeOpenDustpan, written, "job-1", false},
		"the server, a state write of the job":      {selfservice.HomeOpenDustpan, written, "job-2", true},
		"the server, no state write of another job": {selfservice.HomeOpenDustpan, other, "job-1", false},
		"the server, no state write of the job":     {selfservice.HomeOpenDustpan, other, "job-2", true},
	} {
		a, err := selfservice.NewApplied(tt.facts)
		if err != nil {
			t.Fatalf("%s: NewApplied() = %v", name, err)
		}

		if err = selfservice.CheckAppliedHome(tt.home, tt.job, a); (err == nil) != tt.ok ||
			(err != nil && !errors.Is(err, selfservice.ErrInvalid)) {
			t.Errorf("%s: CheckAppliedHome() = %v, want ok = %t", name, err, tt.ok)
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

	forged := func(key string) audit.Entry {
		out := e
		out.Changes = append(slices.Clone(e.Changes), audit.Change{
			Key: key, Old: nil, New: "forged", Layer: "", TakesEffect: "",
		})

		return out
	}

	var plain audit.Entry

	for name, bad := range map[string][]audit.Entry{
		"a forged job":                  {forged("apply-job")},
		"a forged key with capitals":    {forged("Apply-Job")},
		"a forged token in another one": {e, forged("apply-token")},
		"a key that no record has":      {forged("apply-ci")},
		"no entry with a fact":          {plain},
	} {
		if err := selfservice.CheckAppliedEntry(bad, a); !errors.Is(err, audit.ErrInvalidEntry) {
			t.Errorf("CheckAppliedEntry(%s) = %v, want ErrInvalidEntry", name, err)
		}
	}

	if err := selfservice.CheckAppliedEntry([]audit.Entry{e}, nil); !errors.Is(err, audit.ErrInvalidEntry) {
		t.Errorf("CheckAppliedEntry(facts of no apply) = %v, want ErrInvalidEntry", err)
	}

	if err := selfservice.CheckAppliedEntry([]audit.Entry{plain, e}, a); err != nil {
		t.Errorf("CheckAppliedEntry(two entries) = %v, want nil", err)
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

// TestAppliedTakesEachSubject proves that each subject of an identity provider
// has one safe form, which the audit log takes in each field, that an ordinary
// subject stays as it is, and that two subjects never have the same form.
func TestAppliedTakesEachSubject(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", 5000)
	seen := map[string]string{}

	for _, tc := range []struct{ subject, want string }{
		{"alice", "alice"},
		{"\u00e9lodie@example.com", "\u00e9lodie@example.com"},
		{`a\nb "c"`, `a\nb "c"`},
		{"\ufffd", "\ufffd"},
		{strings.Repeat("a", 1024), strings.Repeat("a", 1024)},
		{"alice\nroot", `"alice\nroot"`},
		{`"alice\nroot"`, `"\"alice\\nroot\""`},
		{"alice\u202e", `"alice\u202e"`},
		{"alice\x00", `"alice\x00"`},
		{"\xff", `"\xff"`},
		{"\xfe", `"\xfe"`},
		{long, `"` + long[:128] + `" sha256:`},
		{long + "b", `"` + long[:128] + `" sha256:`},
		{`x" sha256:` + long, `"x\" sha256:` + long[:118] + `" sha256:`},
		{strings.Repeat(` sha256:`, 200), `"` + strings.Repeat(` sha256:`, 16) + `" sha256:`},
		{strings.Repeat("\x01", 1024), `"` + strings.Repeat(`\x01`, 128) + `" sha256:`},
	} {
		f := writeFacts()
		f.Subject = tc.subject

		a, err := selfservice.NewApplied(f)
		if err != nil {
			t.Errorf("NewApplied(%q) = %v, want nil", tc.subject, err)

			continue
		}

		got := a.Facts().Subject
		if got != tc.want && (!strings.HasSuffix(tc.want, "sha256:") || !strings.HasPrefix(got, tc.want)) {
			t.Errorf("the safe form of %q = %q, want %q", tc.subject, got, tc.want)
		}

		if other, ok := seen[got]; ok {
			t.Errorf("%q and %q have the same safe form %q", tc.subject, other, got)
		}

		seen[got] = tc.subject

		checkSubjectUse(t, f, a)
	}
}

// checkSubjectUse proves that the audit log, RecordApplied and the store take
// the safe form of the subject of f.
func checkSubjectUse(t *testing.T, f selfservice.AppliedFacts, a *selfservice.Applied) {
	t.Helper()

	if r := selfservice.RecordApplied(selfservice.HomeGit, f); r.Facts() != a.Facts() {
		t.Errorf("RecordApplied(%q) = %+v, want %+v", f.Subject, r, a)
	}

	var e audit.Entry

	e.Namespace, e.Subject, e.At = "payments", a.Facts().Subject, time.UnixMilli(1)
	e.Action, e.Object, e.Changes = selfservice.ActionStateApply, "payments/postgres", a.Changes()
	e.Channel, e.Kind, e.Outcome = audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess

	if err := e.Validate(); err != nil {
		t.Errorf("the entry of %q = %v, want nil", f.Subject, err)
	}

	if again, err := selfservice.StoredApplied(a.Facts()); err != nil || *again != *a {
		t.Errorf("StoredApplied(the facts of %q) = %v, %v, want the same facts", f.Subject, again, err)
	}
}

// TestStoredAppliedTakesOnlyTheSafeForm proves that a changed row cannot show a
// subject that looks different from its bytes.
func TestStoredAppliedTakesOnlyTheSafeForm(t *testing.T) {
	t.Parallel()

	start, sum := strings.Repeat("a", 128), strings.Repeat("0a", 32)

	for _, subject := range []string{
		"alice\n", "alice\u202e", "\xff", strings.Repeat("a", 1025), "",
		`"alice`, `"`, `"a" b`, `"alice"`, `"\u0061\n"`, `"\u00e9"`,
		`"` + start + `"`,
		`"` + start + `" sha256:`,
		`"` + start + `" sha256:` + sum[2:],
		`"` + start + `" sha256:` + sum + "0a",
		`"` + start + `" sha256:` + strings.ToUpper(sum),
		`"` + start + `" sha256:` + strings.Repeat("x", 64),
		`"` + start + `" sha256:` + sum + " b",
		`"` + start[1:] + `" sha256:` + sum,
		`"` + start + `a" sha256:` + sum,
		`"\u0061` + start[1:] + `" sha256:` + sum,
	} {
		f := writeFacts()
		f.Subject = subject

		if a, err := selfservice.StoredApplied(f); !errors.Is(err, selfservice.ErrInvalid) || a != nil {
			t.Errorf("StoredApplied(%q) = %v, %v, want ErrInvalid", subject, a, err)
		}
	}
}

// TestEachCredentialHasAnOrigin reads each kind of credential from the source of
// the identity package. A new kind fails it until someone decides its origin
// here. Until then the server records it as an apply that is not recorded.
func TestEachCredentialHasAnOrigin(t *testing.T) {
	t.Parallel()

	decided := map[identity.Credential]selfservice.ApplyOrigin{
		identity.CredentialSession:     selfservice.ApplyOriginUnknown,
		identity.CredentialAccessToken: selfservice.ApplyOriginUnknown,
		identity.CredentialJobToken:    selfservice.ApplyOriginJob,
		identity.CredentialTrustToken:  selfservice.ApplyOriginWorkload,
		// No request has the credential of the server.
		identity.CredentialServer: selfservice.ApplyOriginNotRecorded,
	}

	found := credentialsOfTheCode(t)
	if len(found) != len(decided) {
		t.Errorf("the code has the credentials %v, and %d have a decided origin", found, len(decided))
	}

	for _, c := range found {
		want, ok := decided[c]
		if !ok {
			t.Errorf("the credential %q has no decided origin", c)

			continue
		}

		f := writeFacts()
		if f.Credential = c; c == identity.CredentialJobToken {
			f.Job = "job-1"
		}

		if got := selfservice.RecordApplied(selfservice.HomeGit, f).Origin(); got != want {
			t.Errorf("the origin of the credential %q = %s, want %s", c, got, want)
		}
	}
}

// credentialsOfTheCode returns each constant of the type identity.Credential.
func credentialsOfTheCode(t *testing.T) []identity.Credential {
	t.Helper()

	files, err := filepath.Glob("../../pkg/identity/*.go")
	if err != nil {
		t.Fatalf("list the identity package: %v", err)
	}

	var out []identity.Credential

	for _, name := range files {
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}

		for _, decl := range file.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok {
				for _, spec := range gen.Specs {
					out = append(out, credentialsOf(t, spec)...)
				}
			}
		}
	}

	return out
}

// credentialsOf returns the values that spec declares with the type Credential.
func credentialsOf(t *testing.T, spec ast.Spec) []identity.Credential {
	t.Helper()

	values, ok := spec.(*ast.ValueSpec)
	if !ok {
		return nil
	}

	if kind, ok := values.Type.(*ast.Ident); !ok || kind.Name != "Credential" {
		return nil
	}

	var out []identity.Credential

	for _, v := range values.Values {
		lit, ok := v.(*ast.BasicLit)
		if !ok {
			t.Fatalf("the credential %v is not a literal", values.Names)
		}

		text, err := strconv.Unquote(lit.Value)
		if err != nil {
			t.Fatalf("read %s: %v", lit.Value, err)
		}

		out = append(out, identity.Credential(text))
	}

	return out
}
