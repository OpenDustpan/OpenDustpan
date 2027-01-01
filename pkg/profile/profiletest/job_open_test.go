package profiletest_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/secret"
)

const appDoc = "values:\n" + secretDB + `  region: eu
exports:
  variables: {REGION: '${ values.region }', COUNT: 3}
  files: {db: {variable: KUBECONFIG, content: '${ values.db.password }'}}
  opentofu: {password: '${ values.db.password }', loud: '${ upper(values.db.password) }', size: 2}
`

// start fixes the profiles of the unit, as a job start does.
func (fx jobFixture) start(t *testing.T) profile.JobOpen {
	t.Helper()

	pins, err := fx.svc.FixForUnit(t.Context(), fx.unit)
	if err != nil {
		t.Fatal(err)
	}

	return profile.JobOpen{Job: "job-1", Phase: job.PhasePlan, Step: "plan", Unit: fx.unit, Profiles: pins}
}

func (fx jobFixture) opens(t *testing.T) []audit.Entry {
	t.Helper()

	var out []audit.Entry

	for _, entries := range fx.m.entries {
		for i := range entries {
			if entries[i].JobID != "" {
				out = append(out, entries[i])
			}
		}
	}

	return out
}

// refused opens in and checks the refusal, its one entry, and that no value got out.
func (fx jobFixture) refused(t *testing.T, in profile.JobOpen, want error, reason string) {
	t.Helper()

	fx.checkRefusal(t, in, want, reason, audit.OutcomeDenied)
}

func (fx jobFixture) checkRefusal(t *testing.T, in profile.JobOpen, want error, reason string, outcome audit.Outcome) {
	t.Helper()

	got, err := fx.svc.OpenForJob(t.Context(), openActor("runner"), in)
	if !errors.Is(err, want) {
		t.Fatalf("OpenForJob = %v, want %v", err, want)
	}

	if got.Files != nil || got.Variables != nil || got.Values != nil || got.Secrets != nil {
		t.Error("a refused open answered values")
	}

	if strings.Contains(err.Error(), "s3cret") {
		t.Error("the error holds a secret")
	}

	entries := fx.opens(t)
	if len(entries) != 1 || entries[0].Outcome != outcome || entries[0].Reason != reason {
		t.Errorf("entries = %+v, want one %s with the reason %s", entries, outcome, reason)
	}
}

func TestOpenForJob(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	fx.save(t, "app", appDoc)
	in := fx.start(t)

	// The job keeps its revision.
	storeOpenRevision(t, fx.openFixture, "app", "schemaVersion: 1\nvalues: {region: us}\n")

	got, err := fx.svc.OpenForJob(t.Context(), openActor("runner"), in)
	if err != nil {
		t.Fatal(err)
	}

	checkAppValues(t, &got)
	checkOpenEntry(t, fx)
}

// checkAppValues checks each value of appDoc and its masks.
func checkAppValues(t *testing.T, got *profile.JobValues) {
	t.Helper()

	if len(got.Variables) != 2 || got.Variables["REGION"] != "eu" || got.Variables["COUNT"] != "3" {
		t.Errorf("variables = %v", got.Variables)
	}

	if len(got.Files) != 1 || got.Files[0].Variable != "KUBECONFIG" || string(got.Files[0].Content) != "s3cret-value" {
		t.Errorf("files = %+v", got.Files)
	}

	if want := `{"loud":"S3CRET-VALUE","password":"s3cret-value","size":2}`; string(got.Values) != want {
		t.Errorf("values = %s, want %s", got.Values, want)
	}

	for _, want := range []string{
		"s3cret-value", "S3CRET-VALUE", base64.StdEncoding.EncodeToString([]byte("s3cret-value")),
	} {
		if !slices.ContainsFunc(got.Secrets, func(b []byte) bool { return string(b) == want }) {
			t.Errorf("no mask for %q", want)
		}
	}
}

// checkOpenEntry checks the one audit entry of an open of app.
func checkOpenEntry(t *testing.T, fx jobFixture) {
	t.Helper()

	entries := fx.opens(t)
	if len(entries) != 1 {
		t.Fatalf("entries = %+v, want 1", entries)
	}

	e := entries[0]
	if e.JobID != "job-1" || e.Object != fx.unit.String() || e.Kind != audit.KindAccess ||
		e.Action != string(identity.ActionProfileOpen) || e.Outcome != audit.OutcomeSuccess {
		t.Errorf("entry = %+v", e)
	}

	text := fmt.Sprintf("%+v", e)
	for _, want := range []string{"app@1", "pat-1", "prn-boss", "plan", "launcher"} {
		if !strings.Contains(text, want) {
			t.Errorf("the entry does not name %q: %s", want, text)
		}
	}

	if strings.Contains(strings.ToLower(text), "s3cret") {
		t.Error("the entry holds a secret")
	}
}

func TestOpenForJobWithNoProfile(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)

	got, err := fx.svc.OpenForJob(t.Context(), openActor("runner"), fx.start(t))
	if err != nil || got.Files != nil || got.Variables != nil || got.Values != nil || len(fx.opens(t)) != 0 {
		t.Errorf("OpenForJob = %+v, %v, want nothing and no entry", got, err)
	}
}

// TestOpenForJobPulumi proves that a stack gets no OpenTofu value.
func TestOpenForJobPulumi(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)

	unit, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatal(err)
	}

	fx.unit = unit.WithUnitID("stk-1")
	fx.save(t, "app", appDoc)

	got, err := fx.svc.OpenForJob(t.Context(), openActor("runner"), fx.start(t))
	if err != nil || got.Values != nil || len(got.Files) != 1 {
		t.Errorf("OpenForJob = %+v, %v, want one file and no value of OpenTofu", got, err)
	}
}

// TestOpenForJobChecksAgain changes the world between the start and the open.
func TestOpenForJobChecksAgain(t *testing.T) {
	t.Parallel()

	for name, row := range map[string]struct {
		change func(t *testing.T, fx *jobFixture, in *profile.JobOpen)
		want   error
		reason string
	}{
		"authority is gone": {func(_ *testing.T, fx *jobFixture, _ *profile.JobOpen) {
			fx.world.gone["prn-boss"] = true
		}, profile.ErrAttachmentAuthority, "attachment-authority"},
		"authority lost profile:open": {func(_ *testing.T, fx *jobFixture, _ *profile.JobOpen) {
			fx.grants["boss"] = []identity.Action{attachAction, manageUnit}
		}, profile.ErrAttachmentAuthority, "attachment-authority"},
		"authority lost profile:attach": {func(_ *testing.T, fx *jobFixture, _ *profile.JobOpen) {
			fx.grants["boss"] = []identity.Action{open, manageUnit}
		}, profile.ErrAttachmentAuthority, "attachment-authority"},
		"authority lost unit:manage": {func(_ *testing.T, fx *jobFixture, _ *profile.JobOpen) {
			fx.grants["boss"] = []identity.Action{open, attachAction}
		}, profile.ErrAttachmentAuthority, "attachment-authority"},
		"retracted revision": {func(t *testing.T, fx *jobFixture, _ *profile.JobOpen) {
			t.Helper()
			storeOpenRevision(t, fx.openFixture, "app", "schemaVersion: 1\nvalues: {region: us}\n")
			target := profile.Target{Namespace: fx.ns, Ref: profile.RefByName("app")}
			leaked := openActor("admin")
			leaked.By.Reason = "leaked"
			if _, _, err := fx.svc.Retract(t.Context(), leaked, target, 1, 2); err != nil {
				t.Fatal(err)
			}
		}, profile.ErrRetracted, "retracted"},
		"pins of another unit": {func(_ *testing.T, fx *jobFixture, in *profile.JobOpen) {
			in.Unit = fx.unit.WithUnitID("ws-2")
		}, profile.ErrInvalid, "invalid"},
		"revision that no start checked": {func(t *testing.T, fx *jobFixture, in *profile.JobOpen) {
			t.Helper()
			storeOpenRevision(t, fx.openFixture, "app", "schemaVersion: 1\n"+
				"exports: {variables: {LD_PRELOAD: x}}\n")
			p := in.Profiles[0].Params()
			p.Root.Revision, p.Reads = 2, nil
			in.Profiles = []job.ProfilePin{newPin(t, p)}
		}, profile.ErrInvalid, "invalid"},
		"import that no pin holds": {func(t *testing.T, _ *jobFixture, in *profile.JobOpen) {
			t.Helper()
			p := in.Profiles[0].Params()
			p.Reads = nil
			in.Profiles = []job.ProfilePin{newPin(t, p)}
		}, profile.ErrInvalid, "invalid"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newJobFixture(t)
			createOpenProfile(t, fx.openFixture, "base", "schemaVersion: 1\nvalues: {zone: a}\n")
			fx.save(t, "app", "imports: [base]\n"+appDoc)
			in := fx.start(t)

			row.change(t, &fx, &in)
			fx.refused(t, in, row.want, row.reason)
		})
	}
}

func newPin(t *testing.T, p job.ProfilePinParams) job.ProfilePin {
	t.Helper()

	pin, err := job.NewProfilePin(p)
	if err != nil {
		t.Fatal(err)
	}

	return pin
}

// TestOpenForJobValues holds the refusals that only the values can show.
func TestOpenForJobValues(t *testing.T) {
	t.Parallel()

	lines := make([]string, 0, profile.MaxJobMasks+1)
	for i := range profile.MaxJobMasks + 1 {
		lines = append(lines, fmt.Sprintf("line-%04d", i))
	}

	tofu := "exports: {opentofu: {k: '${ values.k }'}}\n"
	secretOf := func(text string) string { return "values: {k: {$secret: \"" + text + "\"}}\n" }
	file := "exports: {files: {a: {variable: KUBECONFIG, content: '${ values.k }'}}}\n"

	many := make([]string, 0, 36)
	for i := range cap(many) {
		many = append(many, fmt.Sprintf("v%d: '${ values.pad }'", i))
	}

	for name, row := range map[string]struct {
		doc    string
		want   error
		reason string
	}{
		"secret of three bytes":           {secretOf("abc") + tofu, profile.ErrInvalid, "invalid"},
		"secret of three bytes in a file": {secretOf("abc") + file, profile.ErrInvalid, "invalid"},
		"secret with too many lines":      {secretOf(strings.Join(lines, "\\n")) + tofu, profile.ErrLimit, "limit"},
		"secret too large for its base64": {secretOf(strings.Repeat("x", 50<<10)) + tofu, profile.ErrLimit, "limit"},
		"file over the limit": {
			"values: {k: {$secret: s3cret-value}, pad: '" + strings.Repeat("x", 64<<10) +
				"', all: '${ values.k }${ values.pad }'}\n---\n" +
				"imports: [base]\nexports: {files: {a: {variable: KUBECONFIG, content: '${ values.all }'}}}\n",
			profile.ErrLimit, "limit",
		},
		"values over the limit of the file": {
			"values: {pad: '" + strings.Repeat("x", 30<<10) + "'}\nexports: {opentofu: {" +
				strings.Join(many[:3], ", ") + "}}\n",
			profile.ErrLimit, "limit",
		},
		"exports over the limit of a step": {
			"values: {pad: '" + strings.Repeat("x", 30<<10) + "'}\nexports: {variables: {" + strings.Join(many, ", ") + "}}\n",
			profile.ErrLimit, "limit",
		},
		"content that is a number": {
			"values: {k: {$secret: s3cret-value}, n: '${ len(values.k) }'}\n---\n" +
				"imports: [base]\nexports: {files: {a: {variable: KUBECONFIG, content: '${ values.n }'}}}\n",
			profile.ErrInvalid, "invalid",
		},
		"computed value too large to hide": {
			"values: {k: {$secret: s3cret-value}, pad: '" + strings.Repeat("x", 64<<10) + "'}\n" +
				"exports: {opentofu: {k: '${ values.k }${ values.pad }'}}\n",
			profile.ErrLimit, "limit",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newJobFixture(t)
			// A document before "---" is the profile that the other one imports.
			if base, app, both := strings.Cut(row.doc, "---\n"); both {
				createOpenProfile(t, fx.openFixture, "base", "schemaVersion: 1\n"+base)
				row.doc = app
			}

			fx.save(t, "app", row.doc)
			fx.refused(t, fx.start(t), row.want, row.reason)
		})
	}

	t.Run("empty secret", func(t *testing.T) {
		t.Parallel()

		fx := newJobFixture(t)
		fx.save(t, "app", secretOf("")+tofu)

		got, err := fx.svc.OpenForJob(t.Context(), openActor("runner"), fx.start(t))
		if err != nil || len(got.Secrets) != 0 || string(got.Values) != `{"k":""}` {
			t.Errorf("OpenForJob = %+v, %v, want an empty value", got, err)
		}
	})
}

// TestMasksOfLines hides each line of a secret, and its JSON forms.
func TestMasksOfLines(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	fx.save(t, "app", "values: {k: {$secret: \"first<line\\nab\\nsecond\\tline\"}}\n"+
		"exports: {opentofu: {k: '${ values.k }'}}\n")

	got, err := fx.svc.OpenForJob(t.Context(), openActor("runner"), fx.start(t))
	if err != nil {
		t.Fatal(err)
	}

	have := make([]string, 0, len(got.Secrets))
	for _, b := range got.Secrets {
		have = append(have, string(b))
	}

	for _, want := range []string{
		"first<line", `first\u003cline`, "second\tline", `second\tline`, `first<line\nab\nsecond\tline`,
	} {
		if !slices.Contains(have, want) {
			t.Errorf("no mask for %q in %q", want, have)
		}
	}

	if slices.Contains(have, "ab") {
		t.Error("a line of two bytes became a mask")
	}
}

// failingAudit fails each entry of an open for a job.
type failingAudit struct{ audit.Store }

func (failingAudit) Append(context.Context, namespace.Fence, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errAuditDown
}

var errAuditDown = errors.New("audit store is down")

// TestOpenForJobNeedsItsEntry proves that no value gets out with no entry.
func TestOpenForJobNeedsItsEntry(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	fx.save(t, "app", appDoc)
	in := fx.start(t)

	svc := fx.with(t, failingAudit{Store: memAudit{m: fx.m}}, scopedSealer{})

	got, err := svc.OpenForJob(t.Context(), openActor("runner"), in)
	if !errors.Is(err, errAuditDown) || got.Files != nil || got.Variables != nil || got.Values != nil ||
		got.Secrets != nil {
		t.Errorf("OpenForJob = %v, want the error of the audit store and no value", err)
	}
}

// TestOpenForJobRefusalWithNoEntry proves that a refused open for a job with no
// audit entry answers the fault with no text of the refusal and no value.
func TestOpenForJobRefusalWithNoEntry(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	fx.save(t, "app", appDoc)
	in := fx.start(t)

	svc := fx.with(t, failingAudit{Store: memAudit{m: fx.m}}, shortSealer{scopedSealer: scopedSealer{}})

	got, err := svc.OpenForJob(t.Context(), openActor("runner"), in)
	if err == nil || !errors.Is(err, errAuditDown) || errors.Is(err, profile.ErrInvalid) ||
		strings.Contains(err.Error(), "invalid") {
		t.Errorf("OpenForJob = %v, want the fault of the audit store alone", err)
	}

	if got.Files != nil || got.Variables != nil || got.Values != nil || got.Secrets != nil {
		t.Error("a refused open answered values")
	}
}

// shortSealer loses the last value.
type shortSealer struct{ scopedSealer }

func (s shortSealer) Decrypt(ctx context.Context, scope secret.Scope, sealed [][]byte) ([][]byte, error) {
	out, err := s.scopedSealer.Decrypt(ctx, scope, sealed)
	if err != nil || len(out) == 0 {
		return nil, err
	}

	return out[:len(out)-1], nil
}

func TestOpenForJobShortSealer(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	fx.save(t, "app", appDoc)
	in := fx.start(t)
	fx.svc = fx.with(t, memAudit{m: fx.m}, shortSealer{scopedSealer: scopedSealer{}})
	fx.refused(t, in, profile.ErrInvalid, "invalid")
}

// with returns the service of fx with another audit store and another sealer.
func (fx jobFixture) with(t *testing.T, entries audit.Store, sealer profile.Sealer) *profile.Service {
	t.Helper()

	return fx.withEvaluator(t, entries, sealer, newEvaluator(t))
}

// withEvaluator is with, with another expression engine too.
func (fx jobFixture) withEvaluator(
	t *testing.T, entries audit.Store, sealer profile.Sealer, eval profile.Evaluator,
) *profile.Service {
	t.Helper()

	svc, err := profile.NewService(profile.Config{
		Store: fx.m, Namespaces: memNamespaces{m: fx.m}, Sealer: sealer, Audit: entries,
		Authorizer: grantsFunc(fx.grants), Sessions: memSessions{m: fx.m}, Evaluator: eval,
		Notifier: nil, Now: openNow, Retention: 0, Logger: nil,
	}, profile.WithJobs(fx.world, fx.world.LivePrincipal))
	if err != nil {
		t.Fatal(err)
	}

	return svc
}
