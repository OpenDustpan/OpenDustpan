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
	maskSecret = "values:\n  k: {$secret: s3cret-value}\n  j: {$secret: 'app:pass-word'}\n"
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
		"list":         {"", maskSecret + maskTofu + "['${ upper(values.k) }']\n", "a = S3CRET-VALUE", "S3CRET"},
		"made map":     {"", maskSecret + maskTofu + "'${ {\"p\": upper(values.k)} }'\n", "p = S3CRET-VALUE", "S3CRET"},
		"made list":    {"", maskSecret + maskTofu + "'${ [upper(values.k)] }'\n", "- S3CRET-VALUE", "S3CRET"},
		"part of text": {"", maskSecret + maskTofu + "'pw=${ upper(values.k) };x'\n", "the pw is S3CRET-VALUE", "S3CRET"},
		"made key":     {"", maskSecret + maskTofu + "'${ {(values.k): 1} }'\n", "s3cret-value = 1", "s3cret"},
		"part of a secret": {
			"", maskSecret + maskTofu + "'${ values.j[4:13] }'\n", "word: pass-word", "pass-word",
		},
		"map inside text": {
			"", maskSecret + maskTofu + "'x ${ {\"p\": upper(values.k) + \"<\"} }'\n", `p: S3CRET-VALUE\u003c`, "S3CRET",
		},
		"lines with an indent": {
			"", "values:\n  k: {$secret: \"line one\\nline two\"}\n" + maskTofu + "'${ upper(values.k) }'\n",
			"    LINE ONE\n    LINE TWO\n", "LINE",
		},
		"line of a file": {
			maskSecret + "  f: \"user: x\\npassword: ${ upper(values.k) }\\n\"\n",
			"imports: [base]\nexports: {files: {a: {variable: KUBECONFIG, content: '${ values.f }'}}}\n",
			"password: S3CRET-VALUE", "S3CRET",
		},
		"through another value": {
			"", maskSecret + "  up: '${ {\"p\": upper(values.k)} }'\n" + maskTofu + "'x-${ values.up.p }'\n",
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
		"public value beside the secret":   {"'${ {\"r\": values.region, \"k\": values.k} }'", nil},
		"map with a public value":          {"'${ values.db }'", nil},
		"public text of a computed value":  {"'${ values.both }'", nil},
		"part of a map with a short field": {"'${ values.parsed.word }'", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newJobFixture(t)
			fx.save(t, "app", maskSecret+"  region: eu\n  both: '${ {\"r\": \"us\", \"p\": upper(values.k)} }'\n  db: {u: me, p: {$secret: db-password}}\n"+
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
	fx.refused(t, fx.start(t), profile.ErrLimit, audit.OutcomeDenied, "limit")
}

// TestJobVariableBytes counts the JSON form of a variable: it can have six bytes for
// one byte of the value.
func TestJobVariableBytes(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)

	doc := "values: {pad: '" + strings.Repeat("<", 30<<10) + "'}\nexports:\n  variables:\n"
	for i := range 10 {
		doc += fmt.Sprintf("    V%d: '${ values.pad }'\n", i)
	}

	fx.save(t, "app", doc)
	fx.refused(t, fx.start(t), profile.ErrLimit, audit.OutcomeDenied, "limit")
}

// endedAudit is an audit store that writes nothing for a request that ended.
type endedAudit struct{ audit.Store }

func (a endedAudit) Append(ctx context.Context, f namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if err := ctx.Err(); err != nil {
		return audit.Entry{}, err
	}

	return a.Store.Append(ctx, f, e)
}

// endingSealer ends the request of the runner during the open, and then fails.
type endingSealer struct {
	scopedSealer
	end context.CancelFunc
}

func (s endingSealer) Decrypt(context.Context, secret.Scope, [][]byte) ([][]byte, error) {
	s.end()

	return nil, errors.New("the request ended")
}

// TestRefusalEntryOfAnEndedRequest proves that a runner that ends its request does
// not stop the entry of the refusal.
func TestRefusalEntryOfAnEndedRequest(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	fx.save(t, "app", maskSecret+maskTofu+"'${ values.k }'\n")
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
