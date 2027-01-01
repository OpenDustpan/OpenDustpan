package profiletest_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/secret"
)

// saveAccess saves the profile "app", whose exports read a secret of each access
// directly, through another value and together. The values come from the import "base",
// because a file can read a changed form of a secret only from another profile.
func (fx jobFixture) saveAccess(t *testing.T, write string) {
	t.Helper()

	createOpenProfile(t, fx.openFixture, "base", `schemaVersion: 1
values:
  r: {$secret: read-value-1, $access: read}
  w: {$secret: "`+write+`", $access: write}
  b: {$secret: both-value-1}
  made: 'x-${ upper(values.w) }'
  mixed: '${ values.r }${ values.w }'
  passed: '${ values.w }'
  picked: '${ values.w == "write-value-1" ? "one" : nil }'
`)
	fx.save(t, "app", `imports: [base]
exports:
  files:
    r: {variable: KUBECONFIG, content: '${ values.r }'}
    w: {variable: GOOGLE_APPLICATION_CREDENTIALS, content: '${ values.passed }'}
    made: {variable: AWS_SHARED_CREDENTIALS_FILE, content: '${ values.made }'}
    mixed: {variable: ARM_CLIENT_ID_FILE_PATH, content: '${ values.mixed }'}
    picked: {variable: ARM_CLIENT_SECRET_FILE_PATH, content: '${ values.picked }'}
  opentofu:
    b: '${ values.b }'
    plain: 1
`)
}

// openIn opens the profiles of the unit in phase and returns the values and the
// text of the audit entry.
func (fx jobFixture) openIn(t *testing.T, phase job.PhaseKind) (profile.JobValues, string) {
	t.Helper()

	in := fx.start(t)
	in.Phase = phase

	got, err := fx.svc.OpenForJob(t.Context(), openActor("runner"), in)
	if err != nil {
		t.Fatalf("OpenForJob in the phase %q: %v", phase, err)
	}

	entries := fx.opens(t)
	if len(entries) == 0 {
		t.Fatal("the open wrote no entry")
	}

	for _, c := range entries[len(entries)-1].Changes {
		if c.Key == "withheld" {
			return got, c.New
		}
	}

	t.Fatal("the entry does not say what the open left out")

	return got, ""
}

// TestOpenForJobGivesThePhaseItsSecrets proves that a plan gets no write secret
// and an apply no read secret, that each export that needs one is left out as a
// whole, and that the audit entry names it.
func TestOpenForJobGivesThePhaseItsSecrets(t *testing.T) {
	t.Parallel()

	for phase, want := range map[job.PhaseKind]struct {
		values, file, withheld string
		hidden                 []string
	}{
		job.PhasePlan: {
			values:   `{"b":"both-value-1","plain":1}`,
			file:     "KUBECONFIG=read-value-1",
			withheld: "exports.files.made,exports.files.mixed,exports.files.picked,exports.files.w",
			hidden:   []string{"write-value", "WRITE-VALUE"},
		},
		job.PhaseApply: {
			values: `{"b":"both-value-1","plain":1}`,
			file: "AWS_SHARED_CREDENTIALS_FILE=x-WRITE-VALUE-1,ARM_CLIENT_SECRET_FILE_PATH=one," +
				"GOOGLE_APPLICATION_CREDENTIALS=write-value-1",
			withheld: "exports.files.mixed,exports.files.r",
			hidden:   []string{"read-value"},
		},
		job.PhaseDeliver: {
			values: `{"plain":1}`, file: "",
			withheld: "exports.files.made,exports.files.mixed,exports.files.picked,exports.files.r," +
				"exports.files.w,exports.opentofu.b",
			hidden: []string{"read-value", "write-value", "WRITE-VALUE", "both-value"},
		},
	} {
		t.Run(string(phase), func(t *testing.T) {
			t.Parallel()

			fx := newJobFixture(t)
			fx.saveAccess(t, "write-value-1")
			got, withheld := fx.openIn(t, phase)

			if text := filesText(got.Files); string(got.Values) != want.values || text != want.file {
				t.Errorf("values = %s, files = %s, want %s and %s", got.Values, text, want.values, want.file)
			}

			if withheld != want.withheld || strings.Join(got.Withheld, ",") != want.withheld {
				t.Errorf("withheld = %s, want %s", withheld, want.withheld)
			}

			checkHidden(t, &got, want.hidden)
		})
	}
}

// filesText returns each file as its variable and its content.
func filesText(files []profile.JobFile) string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.Variable+"="+string(f.Content))
	}

	return strings.Join(out, ",")
}

// checkHidden proves that no value and no mask of got holds one of the texts.
func checkHidden(t *testing.T, got *profile.JobValues, texts []string) {
	t.Helper()

	all := fmt.Sprintf("%s %s %q %v", got.Values, filesText(got.Files), got.Secrets, got.Variables)
	for _, text := range texts {
		if strings.Contains(all, text) {
			t.Errorf("the job gets a text with %q", text)
		}
	}
}

// TestPlanCannotTellAWriteSecret opens a plan with two values of the write
// secret. One of them makes an expression null. The two answers are the same.
func TestPlanCannotTellAWriteSecret(t *testing.T) {
	t.Parallel()

	answer := func(write string) string {
		fx := newJobFixture(t)
		fx.saveAccess(t, write)
		got, withheld := fx.openIn(t, job.PhasePlan)

		return fmt.Sprintf("%+v %s", got, withheld)
	}

	if one, two := answer("write-value-1"), answer("another"); one != two {
		t.Errorf("the plan can tell the values of a write secret:\n%s\n%s", one, two)
	}
}

// TestPlanGetsNoWriteSecretOfAnotherProfile reads the write secret through an
// import, and replaces the value of a wider attachment with it. The plan does
// not get the value that it replaced.
func TestPlanGetsNoWriteSecretOfAnotherProfile(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	fx.save(t, "wide", "values: {v: {$secret: wide-value}}\n"+
		"exports: {files: {token: {variable: KUBECONFIG, content: '${ values.v }'}}}\n")
	createOpenProfile(t, fx.openFixture, "base",
		"schemaVersion: 1\nvalues: {w: {$secret: write-value-1, $access: write}}\n")
	fx.save(t, "app", "imports: [base]\n"+
		"exports: {files: {token: {variable: KUBECONFIG, content: '${ values.w }'}}}\n")

	got, withheld := fx.openIn(t, job.PhasePlan)
	if len(got.Files) != 0 || withheld != "exports.files.token" {
		t.Errorf("files = %s, withheld = %q, want no file and the name of the export", filesText(got.Files), withheld)
	}

	checkHidden(t, &got, []string{"wide-value", "write-value"})
}

// TestStartRefusesAnAccessInAVariableOfOpenTofu starts a job whose variable of OpenTofu
// reads a secret of one phase. The saved plan would carry a read secret to the apply,
// where no log could hide it.
func TestStartRefusesAnAccessInAVariableOfOpenTofu(t *testing.T) {
	t.Parallel()

	for name, value := range map[string]string{
		"itself":                "'${ values.s }'",
		"a part of a text":      "'x-${ values.s }'",
		"a changed form":        "'${ upper(values.s) }'",
		"a value that reads it": "'${ values.made }'",
		"a condition":           `'${ values.s == "a" ? 1 : 2 }'`,
		"a nested value":        "{user: app, password: '${ values.s }'}",
		"a list":                "['${ values.s }']",
	} {
		for _, access := range []string{profile.AccessRead, profile.AccessWrite} {
			t.Run(access+" "+name, func(t *testing.T) {
				t.Parallel()

				fx := newJobFixture(t)
				fx.save(
					t,
					"app",
					"values: {s: {$secret: s3cret-value-1, $access: "+access+"}, made: '${ values.s }'}\n"+
						"exports: {opentofu: {token: "+value+"}}\n",
				)

				pins, err := fx.svc.FixForUnit(t.Context(), fx.unit)
				if !errors.Is(err, profile.ErrInvalid) || pins != nil {
					t.Fatalf("FixForUnit = %v, want ErrInvalid and no pin", err)
				}

				checkAccessText(t, err.Error(), access)
			})
		}
	}
}

// checkAccessText proves that the refusal names the export, the secret and its access,
// and holds no part of the secret.
func checkAccessText(t *testing.T, text, access string) {
	t.Helper()

	for _, want := range []string{"exports.opentofu.token", "secret s of", "$access: " + access} {
		if !strings.Contains(text, want) {
			t.Errorf("the error does not name %q: %s", want, text)
		}
	}

	if strings.Contains(text, "s3cret") {
		t.Error("the error holds the secret")
	}
}

// countSealer counts the texts that it decrypts.
type countSealer struct {
	profile.Sealer

	texts *int
}

func (s countSealer) Decrypt(ctx context.Context, scope secret.Scope, sealed [][]byte) ([][]byte, error) {
	*s.texts += len(sealed)

	return s.Sealer.Decrypt(ctx, scope, sealed)
}

// TestPlanDoesNotDecryptAWriteSecret proves the first layer alone: the server
// does not decrypt a secret that the phase does not get.
func TestPlanDoesNotDecryptAWriteSecret(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	fx.saveAccess(t, "write-value-1")
	in := fx.start(t)

	texts := 0
	svc := fx.with(t, memAudit{m: fx.m}, countSealer{Sealer: scopedSealer{}, texts: &texts})

	if _, err := svc.OpenForJob(t.Context(), openActor("runner"), in); err != nil {
		t.Fatal(err)
	}

	if texts != 2 {
		t.Errorf("the plan decrypted %d secrets, want 2: the read secret and the one with no access", texts)
	}
}
