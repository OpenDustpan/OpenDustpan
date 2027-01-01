package profiletest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/secret"
)

// masked returns what a job log shows of text after an open with the answer v.
func masked(t *testing.T, v *profile.JobValues, text string) string {
	t.Helper()

	var log bytes.Buffer

	m := launcher.NewMasker(func(b []byte) error {
		log.Write(b)

		return nil
	})

	for _, s := range v.Secrets {
		if err := m.Add(s); err != nil {
			t.Fatal(err)
		}
	}

	if err := m.Mask([]byte(text)); err != nil {
		t.Fatal(err)
	}

	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	return log.String()
}

const (
	maskValues = "values:\n  k: {$secret: s3cret-value}\n  j: {$secret: 'app:pass-word'}\n"
	maskTofu   = "exports:\n  opentofu:\n    a: "
)

// TestMasksOfComputedTexts prints what a tool could print, and proves that the log
// hides each text that an expression makes from a secret.
func TestMasksOfComputedTexts(t *testing.T) {
	t.Parallel()

	for name, row := range map[string]struct {
		// base is a profile that the document imports, or empty.
		base, doc, prints, hidden string
	}{
		"list":         {"", maskValues + maskTofu + "['${ upper(values.k) }']\n", "a = S3CRET-VALUE", "S3CRET"},
		"made map":     {"", maskValues + maskTofu + "'${ {\"p\": upper(values.k)} }'\n", "p = S3CRET-VALUE", "S3CRET"},
		"made list":    {"", maskValues + maskTofu + "'${ [upper(values.k)] }'\n", "- S3CRET-VALUE", "S3CRET"},
		"part of text": {"", maskValues + maskTofu + "'pw=${ upper(values.k) };x'\n", "the pw is S3CRET-VALUE", "S3CRET"},
		"made key":     {"", maskValues + maskTofu + "'${ {(values.k): 1} }'\n", "s3cret-value = 1", "s3cret"},
		"part of a secret": {
			"", maskValues + maskTofu + "'${ values.j[4:13] }'\n", "word: pass-word", "pass-word",
		},
		"map inside text": {
			"", maskValues + maskTofu + "'x ${ {\"p\": upper(values.k) + \"<\"} }'\n", `p: S3CRET-VALUE\u003c`, "S3CRET",
		},
		"lines with an indent": {
			"", "values:\n  k: {$secret: \"line one\\nline two\"}\n" + maskTofu + "'${ upper(values.k) }'\n",
			"    LINE ONE\n    LINE TWO\n", "LINE",
		},
		"line of a file": {
			maskValues + "  f: \"user: x\\npassword: ${ upper(values.k) }\\n\"\n",
			"imports: [base]\nexports: {files: {a: {variable: KUBECONFIG, content: '${ values.f }'}}}\n",
			"password: S3CRET-VALUE", "S3CRET",
		},
		// JSON gives the character < an escape, and the second encoding gives the
		// escape another one.
		"JSON inside JSON": {
			"", "values:\n  k: {$secret: 's3<cret'}\n  t: 'j=${ [upper(values.k)] }'\n" + maskTofu + "'z=${ [values.t] }'\n",
			"k = S3<CRET", "S3<CRET",
		},
		// The text is a name of the expression too, but as a value it is a secret.
		"text that is also a key": {
			"", maskValues + maskTofu + "'${ {s3cr: values.k[0:4]} }'\n", "a = s3cr", "s3cr",
		},
		"through another value": {
			"", maskValues + "  up: '${ {\"p\": upper(values.k)} }'\n" + maskTofu + "'x-${ values.up.p }'\n",
			"p: S3CRET-VALUE", "S3CRET",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newJobFixture(t)
			if row.base != "" {
				createOpenProfile(t, fx.openFixture, "base", "schemaVersion: 1\n"+row.base)
			}

			fx.save(t, "app", row.doc)

			got, err := fx.svc.OpenForJob(t.Context(), openActor("runner"), fx.start(t))
			if err != nil {
				t.Fatal(err)
			}

			if log := masked(t, &got, row.prints); strings.Contains(log, row.hidden) {
				t.Errorf("log = %q, want no %q", log, row.hidden)
			}
		})
	}
}

// TestMaskOfATextThatAnEarlierValueDoesNotHold proves that a text of a secret that
// the first value read but does not hold stays hidden when a later value holds it.
func TestMaskOfATextThatAnEarlierValueDoesNotHold(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	fx.save(t, "app", maskValues+"  t: '${ upper(values.k) }'\n"+maskTofu+
		"'${ len(values.t) > 3 ? \"aaaaa\" : \"bbbbb\" }'\n    b: '${ values.t }'\n")

	got, err := fx.svc.OpenForJob(t.Context(), openActor("runner"), fx.start(t))
	if err != nil {
		t.Fatal(err)
	}

	if log := masked(t, &got, "b = S3CRET-VALUE"); strings.Contains(log, "S3CRET") {
		t.Errorf("log = %q, want no secret", log)
	}
}

// TestComputedTextsThatNoLogCanHide refuses a short text that comes from a secret,
// and passes a short text that everyone can read in the document.
func TestComputedTextsThatNoLogCanHide(t *testing.T) {
	t.Parallel()

	for name, row := range map[string]struct {
		value string
		want  error
	}{
		"two bytes of a secret":            {"'${ values.k[0:2] }'", profile.ErrInvalid},
		"short text in a made list":        {"'${ [values.k[0:2]] }'", profile.ErrInvalid},
		"short text inside text":           {"'pin ${ values.k[0:2] }.'", profile.ErrInvalid},
		"short number of a secret":         {"'${ len(values.k) }'", profile.ErrInvalid},
		"literal of the expression":        {"'${ values.k == \"\" ? \"no\" : \"yes\" }'", nil},
		"name of the expression":           {"'${ {p: values.k} }'", nil},
		"number of the expression":         {"'${ values.k == \"\" ? 1 : 22 }'", nil},
		"boolean":                          {"'${ values.k == \"\" }'", nil},
		"empty text":                       {"'${ values.k[0:0] }'", nil},
		"public value beside the secret":   {"'${ {\"r\": values.region, \"k\": values.k} }'", nil},
		"map with a public value":          {"'${ values.db }'", nil},
		"public text of a computed value":  {"'${ values.both }'", nil},
		"part of a map with a short field": {"'${ values.parsed.word }'", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newJobFixture(t)
			fx.save(t, "app", maskValues+"  region: eu\n  both: '${ {\"r\": \"us\", \"p\": upper(values.k)} }'\n"+
				"  db: {u: me, p: {$secret: db-password}}\n"+
				"  parsed: '${ {\"user\": values.j[0:3], \"word\": values.j[4:13]} }'\n"+maskTofu+row.value+"\n")

			_, err := fx.svc.OpenForJob(t.Context(), openActor("runner"), fx.start(t))
			if !errors.Is(err, row.want) {
				t.Errorf("OpenForJob = %v, want %v", err, row.want)
			}
		})
	}
}

// TestJobMaskBytes refuses forms that the answer to the launcher cannot hold.
func TestJobMaskBytes(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)

	var doc strings.Builder

	doc.WriteString("values:\n  m:\n")

	for i := range 15 {
		fmt.Fprintf(&doc, "    k%d: {$secret: 'n%d-%s'}\n", i, i, strings.Repeat("<", 10<<10))
	}

	doc.WriteString(maskTofu + "'${ len(values.m) > 0 }'\n")
	fx.save(t, "app", doc.String())
	fx.refused(t, fx.start(t), profile.ErrLimit, "limit")
}

// TestJobVariableBytes counts the JSON form of a variable: it can have six bytes for
// one byte of the value.
func TestJobVariableBytes(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)

	var doc strings.Builder

	fmt.Fprintf(&doc, "values: {pad: '%s'}\nexports:\n  variables:\n", strings.Repeat("<", 30<<10))

	for i := range 10 {
		fmt.Fprintf(&doc, "    V%d: '${ values.pad }'\n", i)
	}

	fx.save(t, "app", doc.String())
	fx.refused(t, fx.start(t), profile.ErrLimit, "limit")
}

// fileVariables returns the names that a file of a profile can have.
func fileVariables() []string {
	return []string{
		"AWS_SHARED_CREDENTIALS_FILE", "AWS_WEB_IDENTITY_TOKEN_FILE", "GOOGLE_APPLICATION_CREDENTIALS", "KUBECONFIG",
		"ARM_CLIENT_CERTIFICATE_PATH", "ARM_CLIENT_ID_FILE_PATH", "ARM_CLIENT_SECRET_FILE_PATH",
		"ARM_OIDC_TOKEN_FILE_PATH",
	}
}

// exportsDoc returns a document with exports of 40 KiB for a file, 60 KiB for the
// value of OpenTofu, and 30 KiB for a variable.
func exportsDoc(files, tofu, variables int) string {
	var doc strings.Builder

	fmt.Fprintf(&doc, "values: {pad: '%s', half: '%s', key: {$secret: '%s'}}\nexports:\n  variables:\n",
		strings.Repeat("x", 60<<10), strings.Repeat("x", 30<<10), strings.Repeat("s3cret", 40<<10/6))

	for i := range variables {
		fmt.Fprintf(&doc, "    V%d: '${ values.half }'\n", i)
	}

	if tofu > 0 {
		doc.WriteString("  opentofu: {a: '${ values.pad }'}\n")
	}

	if files > 0 {
		doc.WriteString("  files:\n")
	}

	for i, variable := range fileVariables()[:files] {
		fmt.Fprintf(&doc, "    f%d: {variable: %s, content: '${ values.key }'}\n", i, variable)
	}

	return doc.String()
}

// TestJobExportBytes proves that the limit of all exports, 1024 KiB, counts the
// files and the values of OpenTofu too.
func TestJobExportBytes(t *testing.T) {
	t.Parallel()

	for name, row := range map[string]struct {
		files, tofu, variables int
		want                   error
	}{
		"all below the limit":       {8, 0, 22, nil},
		"with files":                {8, 0, 24, profile.ErrLimit},
		"the same with no files":    {0, 0, 24, nil},
		"with a value of OpenTofu":  {8, 1, 22, profile.ErrLimit},
		"one file less makes place": {7, 1, 22, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newJobFixture(t)

			fx.save(t, "app", exportsDoc(row.files, row.tofu, row.variables))

			if _, err := fx.svc.OpenForJob(t.Context(), openActor("runner"), fx.start(t)); !errors.Is(err, row.want) {
				t.Errorf("OpenForJob = %v, want %v", err, row.want)
			}
		})
	}
}

// endedAudit is an audit store that writes nothing for a request that ended.
type endedAudit struct{ audit.Store }

func (a endedAudit) Append(ctx context.Context, f namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if err := ctx.Err(); err != nil {
		return audit.Entry{}, fmt.Errorf("append: %w", err)
	}

	return a.Store.Append(ctx, f, e)
}

var errRequestEnded = errors.New("the request ended")

// endingSealer ends the request of the runner during the open, and then fails.
type endingSealer struct {
	scopedSealer

	end context.CancelFunc
}

func (s endingSealer) Decrypt(context.Context, secret.Scope, [][]byte) ([][]byte, error) {
	s.end()

	return nil, errRequestEnded
}

// TestRefusalEntryOfAnEndedRequest proves that a runner that ends its request does
// not stop the entry of the refusal.
func TestRefusalEntryOfAnEndedRequest(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	fx.save(t, "app", maskValues+maskTofu+"'${ values.k }'\n")
	in := fx.start(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	svc := fx.with(t, endedAudit{Store: memAudit{m: fx.m}}, endingSealer{scopedSealer: scopedSealer{}, end: cancel})
	if _, err := svc.OpenForJob(ctx, openActor("runner"), in); err == nil {
		t.Fatal("OpenForJob = nil, want an error")
	}

	if got := fx.opens(t); len(got) != 1 || got[0].Outcome != audit.OutcomeFailure {
		t.Errorf("entries = %+v, want one failure", got)
	}
}

// unfinishedEvaluator finishes no expression. It runs during at each run.
type unfinishedEvaluator struct {
	stubEvaluator

	during func()
}

func (e unfinishedEvaluator) Eval(context.Context, string, map[string]any) (profile.Evaluation, error) {
	e.during()

	return profile.Evaluation{}, fmt.Errorf("%w: %w", profile.ErrUnfinished, context.DeadlineExceeded)
}

// TestOpenOfASlowExpressionIsNoDenial proves that the entry of an open names a
// failure of the server when an expression does not finish, and when the runner ends
// its request in an expression.
func TestOpenOfASlowExpressionIsNoDenial(t *testing.T) {
	t.Parallel()

	for name, row := range map[string]struct {
		ends   bool
		want   error
		reason string
	}{
		"slow server":   {false, profile.ErrUnfinished, "unfinished"},
		"ended request": {true, context.Canceled, "server-error"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newJobFixture(t)
			fx.save(t, "app", maskValues+maskTofu+"'${ upper(values.k) }'\n")
			in := fx.start(t)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			during := func() {}
			if row.ends {
				during = cancel
			}

			slow := unfinishedEvaluator{stubEvaluator: stubEvaluator{}, during: during}
			svc := fx.withEvaluator(t, memAudit{m: fx.m}, scopedSealer{}, slow)
			if _, err := svc.OpenForJob(ctx, openActor("runner"), in); !errors.Is(err, row.want) {
				t.Fatalf("OpenForJob = %v, want %v", err, row.want)
			}

			got := fx.opens(t)
			if len(got) != 1 || got[0].Outcome != audit.OutcomeFailure || got[0].Reason != row.reason {
				t.Errorf("entries = %+v, want one failure with the reason %s", got, row.reason)
			}
		})
	}
}
