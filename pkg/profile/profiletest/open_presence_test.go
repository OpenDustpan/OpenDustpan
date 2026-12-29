package profiletest_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// openDocs saves docs in order and opens the last one, which has the name root, for the
// API with paths. It returns the values and the paths with a secret mark.
func openDocs(t *testing.T, docs [][2]string, paths ...string) (profile.SessionData, error) {
	t.Helper()

	fx := newOpenFixture(t)
	for _, doc := range docs {
		createOpenProfile(t, fx, doc[0], "schemaVersion: 1\n"+doc[1])
	}

	opened, err := openAs(t, fx, "admin", openSpec{
		ref: profile.RefByName("root"), paths: paths, consumer: profile.OpenConsumerAPI, duration: 0,
	})
	if err != nil {
		return profile.SessionData{}, err
	}

	data, err := fx.svc.ReadSession(t.Context(), openActor("admin"), fx.ns, opened.SessionID, nil)
	if err != nil {
		t.Fatalf("read session: %v", err)
	}

	return data, nil
}

// TestOpenForgetsAReplacedSecret opens profiles that replace a secret of an import. The
// secret is a literal value, so it is there for each of its values, and the other values
// of the profile tell nothing about it.
func TestOpenForgetsAReplacedSecret(t *testing.T) {
	t.Parallel()

	const neverStore = "{ $secret: s, $neverStore: true }"

	common := [2]string{"common", "values: { db: { port: p } }\n"}
	mid := [2]string{"mid", "imports: [base]\nvalues: { db: { host: h } }\n"}

	for name, tc := range map[string]struct {
		docs    [][2]string
		paths   []string
		want    map[string]any
		secrets map[string]bool
	}{
		"a value beside the new one": {
			docs: [][2]string{
				{"base", "values: { db: " + neverStore + " }\n"}, mid, common, {"root", "imports: [common, mid]\n"},
			},
			paths: nil, want: map[string]any{"db.host": "h", "db.port": "p"}, secrets: nil,
		},
		"the other order": {
			docs: [][2]string{
				{"base", "values: { db: " + neverStore + " }\n"}, mid, common, {"root", "imports: [mid, common]\n"},
			},
			paths: nil, want: map[string]any{"db.host": "h", "db.port": "p"}, secrets: nil,
		},
		"asked": {
			docs: [][2]string{
				{"base", "values: { db: " + neverStore + " }\n"}, mid, common, {"root", "imports: [common, mid]\n"},
			},
			paths: []string{"db.port"}, want: map[string]any{"db.port": "p"}, secrets: nil,
		},
		"a read secret": {
			docs: [][2]string{
				{"base", "values: { db: { $secret: s, $access: read } }\n"},
				mid, common,
				{"root", "imports: [common, mid]\n"},
			},
			paths: nil, want: map[string]any{"db.host": "h", "db.port": "p"}, secrets: nil,
		},
		"a copy of a map with a new secret": {
			docs: [][2]string{
				{"base", "values: { m: { user: u, token: " + neverStore + " } }\n"},
				{"root", "imports: [base]\nvalues: { m: { token: { $secret: dev } }, copy: '${ values.m }' }\n"},
			},
			paths: []string{"copy"}, want: map[string]any{"copy": map[string]any{"user": "u", "token": "dev"}},
			secrets: map[string]bool{"copy": true},
		},
		"a copy of a map in the place of the secret": {
			docs: [][2]string{
				{"base", "values: { db: " + neverStore + " }\n"},
				{"root", "imports: [base]\nvalues: { db: { host: h }, copy: '${ values.db }' }\n"},
			},
			paths: nil, want: map[string]any{"db.host": "h", "copy": map[string]any{"host": "h"}}, secrets: nil,
		},
		"an expression in the place of the secret": {
			docs: [][2]string{
				{"base", "values: { region: eu, token: " + neverStore + " }\n"},
				{"root", "imports: [base]\nvalues: { dev: { $secret: d }, token: '${ values.dev }' }\n"},
			},
			paths: nil, want: map[string]any{"region": "eu", "dev": "d", "token": "d"},
			secrets: map[string]bool{"dev": true, "token": true},
		},
		"a value that a computed value replaced": {
			docs: [][2]string{
				{"common", "values: { region: eu, db: { port: p } }\n"},
				{"base", "values: { n: " + neverStore + ", db: '${ values.n }' }\n"},
				{"root", "imports: [common, base]\nvalues: { n: null, db: { host: h }, copy: '${ values.db }' }\n"},
			},
			paths: nil, want: map[string]any{"region": "eu", "db.host": "h", "copy": map[string]any{"host": "h"}},
			secrets: nil,
		},
		"no value at the path of the secret": {
			docs: [][2]string{
				{"common", "values: { k: 1s, m: v }\n"},
				{"base", "values: { m: { y: " + neverStore + " } }\n"},
				{"root", "imports: [common, base]\nvalues: { m: { y: null } }\n"},
			},
			paths: nil, want: map[string]any{"k": "1s"}, secrets: nil,
		},
		"a value beside a removed expression": {
			docs: [][2]string{
				{"common", "values: { m: v }\n"},
				{"base", "values: { n: " + neverStore + ", m: { x: '${ values.n == \"s\" ? nil : 2 }' } }\n"},
				{"root", "imports: [common, base]\nvalues: { n: null, m: { x: null, y: w } }\n"},
			},
			paths: nil, want: map[string]any{"m.y": "w"}, secrets: nil,
		},
		"a value over a removed expression": {
			docs: [][2]string{
				{"common", "values: { m: v }\n"},
				{"base", "values: { n: " + neverStore + ", m: { x: '${ values.n == \"s\" ? nil : 2 }' } }\n"},
				{"root", "imports: [common, base]\nvalues: { n: null, m: w }\n"},
			},
			paths: nil, want: map[string]any{"m": "w"}, secrets: nil,
		},
		"a map in the place of a computed value": {
			docs: [][2]string{
				{"base", "values: { n: " + neverStore + ", m: '${ values.n }' }\n"},
				{"root", "imports: [base]\nvalues: { n: null, m: { host: h } }\n"},
			},
			paths: nil, want: map[string]any{"m.host": "h"}, secrets: nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			data, err := openDocs(t, tc.docs, tc.paths...)
			if err != nil {
				t.Fatalf("open: %v", err)
			}

			if !reflect.DeepEqual(data.Values, tc.want) {
				t.Errorf("values = %v, want %v", data.Values, tc.want)
			}

			for path := range data.Values {
				if data.Secrets[path] != tc.secrets[path] {
					t.Errorf("secret mark of %s = %t, want %t", path, data.Secrets[path], tc.secrets[path])
				}
			}
		})
	}
}

// TestOpenAnswersTheSameForEachNeverStoreValue opens profiles in which a never-store
// value decides if an expression gives null. The refusal must be the same for both
// results, and it must not name a path that has nothing to do with the value.
func TestOpenAnswersTheSameForEachNeverStoreValue(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		first, root string
		paths       []string
		want        string
	}{
		"the null goes away": {
			"values: { m: 5, k: 1 }\n", "values: { n: null, m: { x: null } }\n", nil, `paths ["m"]`,
		},
		"over a null": {
			"values: { m: null, k: 1 }\n", "values: { n: null, m: { x: null } }\n", nil, `paths ["m"]`,
		},
		"the null stays": {
			"values: { m: 5, k: 1 }\n", "values: { n: null }\n", nil, `paths ["m" "m.x"]`,
		},
		"the map is asked": {
			"values: { m: 5, k: 1 }\n", "values: { n: null }\n", []string{"k", "m"}, `paths ["m"]`,
		},
		"a part is asked": {
			"values: { m: 5, k: 1 }\n", "values: { n: null }\n", []string{"m.x"}, `paths ["m.x"]`,
		},
		"a part that is not there is asked": {
			"values: { m: 5, k: 1 }\n", "values: { n: null }\n", []string{"m.other"}, `paths ["m.other"]`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			secrets := []string{"a", "b"}
			texts := make([]string, 0, len(secrets))

			for _, secret := range secrets {
				_, err := openDocs(t, [][2]string{
					{"first", tc.first},
					{"second", "values:\n  n: { $secret: " + secret + ", $neverStore: true }\n" +
						"  m: { x: '${ values.n == \"a\" ? nil : 2 }' }\n"},
					{"root", "imports: [first, second]\n" + tc.root},
				}, tc.paths...)
				if !errors.Is(err, profile.ErrNeverStore) {
					t.Fatalf("n = %s: open error = %v, want ErrNeverStore", secret, err)
				}

				texts = append(texts, err.Error())
			}

			if texts[0] != texts[1] || !strings.Contains(texts[0], tc.want) {
				t.Errorf("errors = %q, want the same text with %s", texts, tc.want)
			}
		})
	}
}
