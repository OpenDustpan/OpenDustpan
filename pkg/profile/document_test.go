package profile_test

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/expr"
	"opendustpan.org/opendustpan/pkg/profile"
)

func TestParseDocument(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want error
	}{
		{"minimal", "schemaVersion: 1\n", nil},
		{
			"values and entries",
			"schemaVersion: 1\nvalues:\n  region: eu-west-1\n  token:\n    $secret: abc\n    $neverStore: true\n",
			nil,
		},
		{"empty", "", profile.ErrInvalid},
		{"not a map", "- a\n", profile.ErrInvalid},
		{"no schema version", "values: {}\n", profile.ErrInvalid},
		{"higher schema version", "schemaVersion: 2\n", profile.ErrSchemaVersion},
		{"unknown top-level key", "schemaVersion: 1\nfoo: 1\n", profile.ErrInvalid},
		{"duplicate key", "schemaVersion: 1\nvalues:\n  a: 1\n  a: 2\n", profile.ErrInvalid},
		{"block with an empty use", "schemaVersion: 1\nproviders:\n  p: { use: null }\n", profile.ErrInvalid},
		{"key that does not fit its tag", "schemaVersion: 1\nvalues:\n  !!null x: 1\n", profile.ErrInvalid},
		{"alias", "schemaVersion: 1\nvalues:\n  a: &x 1\n  b: *x\n", profile.ErrInvalid},
		{
			"error in a later document",
			"schemaVersion: 1\nvalues:\n  a: 1\n---\nvalues:\n  b:\n    $secret: hunter2\n  c: [unterminated\n",
			profile.ErrInvalid,
		},
		{"document end marker", "schemaVersion: 1\nvalues:\n  a: 1\n...\n", nil},
		{
			"binary key",
			"schemaVersion: 1\nvalues:\n  a:\n    $value:\n      !!binary JHNlY3JldA==: x\n",
			profile.ErrInvalid,
		},
		{
			"binary value that hides a read",
			"schemaVersion: 1\nvalues:\n  a: !!binary JHsgdmFsdWVzLmIgfQ==\n  b: 1\n",
			profile.ErrInvalid,
		},
		{
			"binary value in an entry",
			"schemaVersion: 1\nvalues:\n  a: { $value: !<tag:yaml.org,2002:binary> JHsgdmFsdWVzLmIgfQ== }\n",
			profile.ErrInvalid,
		},
		{
			"binary value in a block",
			"schemaVersion: 1\nproviders:\n  p: { use: login/x, in: { u: !!binary JHsgdmFsdWVzLmIgfQ== } }\n",
			profile.ErrInvalid,
		},
		{"two documents", "schemaVersion: 1\n---\nschemaVersion: 1\n", profile.ErrInvalid},
		{
			"entry with two forms",
			"schemaVersion: 1\nvalues:\n  a:\n    $value: 1\n    $secret: x\n",
			profile.ErrInvalid,
		},
		{"entry with no form", "schemaVersion: 1\nvalues:\n  a:\n    $final: true\n", profile.ErrInvalid},
		{"entry mixed with user key", "schemaVersion: 1\nvalues:\n  a:\n    $value: 1\n    b: 2\n", profile.ErrInvalid},
		{"unknown entry key", "schemaVersion: 1\nvalues:\n  a:\n    $value: 1\n    $bogus: 2\n", profile.ErrInvalid},
		{
			"final is not a boolean",
			"schemaVersion: 1\nvalues:\n  a:\n    $value: 1\n    $final: yes please\n",
			profile.ErrInvalid,
		},
		{
			"never store on a plain value",
			"schemaVersion: 1\nvalues:\n  a:\n    $value: 1\n    $neverStore: true\n",
			profile.ErrInvalid,
		},
		{
			"bad type kind",
			"schemaVersion: 1\nvalues:\n  a:\n    $value: 1\n    $type: {kind: blob}\n",
			profile.ErrInvalid,
		},
		{
			"secret in a list under a plain key",
			"schemaVersion: 1\nvalues:\n  list: [{$secret: hunter2}]\n",
			profile.ErrInvalid,
		},
		{"secret in a top-level list", "schemaVersion: 1\nvalues: [{$secret: hunter2}]\n", profile.ErrInvalid},
		{
			"secret inside a value",
			"schemaVersion: 1\nvalues:\n  a: {$value: {$secret: hunter2}}\n",
			profile.ErrInvalid,
		},
		{
			"secret key inside a type",
			"schemaVersion: 1\nvalues:\n  a: {$value: x, $type: {kind: string, $secret: hunter2}}\n",
			profile.ErrInvalid,
		},
		{
			"merge key",
			"schemaVersion: 1\nvalues: {\"<<\": {$secret: hunter2}}\n",
			profile.ErrInvalid,
		},
		{"provider without use", "schemaVersion: 1\nproviders:\n  a: {}\n", profile.ErrInvalid},
		{
			"secret under providers",
			"schemaVersion: 1\nproviders:\n  a:\n    use: login/x\n    with: { token: { $secret: abc } }\n",
			profile.ErrInvalid,
		},
		{
			"sealed under providers",
			"schemaVersion: 1\nproviders:\n  a:\n    use: login/x\n    with: { token: { $sealed: abc } }\n",
			profile.ErrInvalid,
		},
		{
			"secret under rotators",
			"schemaVersion: 1\nrotators:\n  a:\n    use: rotate/x\n    with: { token: { $secret: abc } }\n",
			profile.ErrInvalid,
		},
		{
			"secret under exports variables",
			"schemaVersion: 1\nexports:\n  variables:\n    TOKEN: { $secret: abc }\n",
			profile.ErrInvalid,
		},
		{"export key", "schemaVersion: 1\nexports:\n  bogus: {}\n", profile.ErrInvalid},
		{"import with bad name", "schemaVersion: 1\nimports: [Bad Name]\n", profile.ErrInvalid},
		{"import with tag", "schemaVersion: 1\nimports: [aws/prod@stable]\n", nil},
		{
			"document over the limit",
			"schemaVersion: 1\ndescription: " + strings.Repeat("a", profile.MaxDocumentBytes),
			profile.ErrLimit,
		},
		{
			"description over the limit",
			"schemaVersion: 1\ndescription: " + strings.Repeat("a", 1001) + "\n",
			profile.ErrInvalid,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := profile.ParseDocument([]byte(tc.in))
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestEntries(t *testing.T) {
	t.Parallel()

	doc := mustDoc(t, `schemaVersion: 1
values:
  region: eu-west-1
  db:
    host: db.internal
    password: { $secret: hunter2, $description: Admin password }
  tags: [a, b]
  a.b: dotted
  key:
    $value: v
    $final: true
    $type: { kind: string }
  never:
    $secret: x
    $neverStore: true
`)

	got := map[string]profile.Entry{}
	for _, e := range doc.Entries() {
		got[e.Path] = e
	}

	tests := []struct {
		path       string
		secret     bool
		final      bool
		neverStore bool
	}{
		{"region", false, false, false},
		{"db.host", false, false, false},
		{"db.password", true, false, false},
		{"tags", false, false, false},
		{`a\.b`, false, false, false},
		{"key", false, true, false},
		{"never", true, false, true},
	}

	if len(got) != len(tests) {
		t.Fatalf("got %d entries, want %d: %+v", len(got), len(tests), got)
	}

	for _, tc := range tests {
		e, ok := got[tc.path]
		if !ok {
			t.Errorf("no entry at %q", tc.path)

			continue
		}

		if e.Secret != tc.secret || e.Final != tc.final || e.NeverStore != tc.neverStore {
			t.Errorf("%s = %+v, want secret %v final %v neverStore %v", tc.path, e, tc.secret, tc.final, tc.neverStore)
		}

		if e.Secret && e.Value != nil {
			t.Errorf("%s: a secret entry holds a value", tc.path)
		}
	}

	if got["key"].Kind != "string" {
		t.Errorf("kind = %q, want string", got["key"].Kind)
	}
}

func TestSealReplacesSecretsAndKeepsTheRest(t *testing.T) {
	t.Parallel()

	doc := mustDoc(t, "# keep this comment\nschemaVersion: 1\nvalues:\n  a: 1\n  s:\n    $secret: hunter2\n")

	text, err := doc.Seal(func(plain [][]byte) ([][]byte, error) {
		out := make([][]byte, len(plain))
		for i, p := range plain {
			out[i] = append([]byte("sealed:"), p...)
		}

		return out, nil
	})
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}

	s := string(text)
	if strings.Contains(s, "hunter2") || strings.Contains(s, "$secret") {
		t.Errorf("sealed text still holds the secret:\n%s", s)
	}

	if !strings.Contains(s, "$sealed") || !strings.Contains(s, "# keep this comment") {
		t.Errorf("sealed text lost the sealed key or the comment:\n%s", s)
	}

	back := mustDoc(t, s)

	secrets, err := back.Secrets()
	if err != nil || len(secrets) != 1 || string(secrets[0].Sealed) != "sealed:hunter2" {
		t.Errorf("Secrets() = %+v, %v", secrets, err)
	}
}

func TestSealWithoutSecretsKeepsTheText(t *testing.T) {
	t.Parallel()

	in := "schemaVersion: 1\nvalues:   {a:    1}\n"

	text, err := mustDoc(t, in).Seal(func([][]byte) ([][]byte, error) {
		t.Error("sealer called for a document with no secret")

		return nil, nil
	})
	if err != nil || string(text) != in {
		t.Errorf("Seal() = %q, %v, want the text as written", text, err)
	}
}

func TestRoutingChanges(t *testing.T) {
	t.Parallel()

	base := `schemaVersion: 1
providers:
  vault:
    use: login/vault
    with: { address: "${ values.vaultHost }", role: payments }
  other:
    use: secrets/vault
    with: { path: "${ values.paths.db }" }
values:
  vaultHost: https://vault.internal
  region: eu-west-1
  paths: { db: secret/db, cache: secret/cache }
  note: hello
exports:
  variables: { AWS_REGION: "${ values.region }" }
`

	tests := []struct {
		name  string
		after string
		want  []string
	}{
		{"same", base, nil},
		{"plain value no block reads", strings.Replace(base, "note: hello", "note: bye", 1), nil},
		{
			"value that a block reads",
			strings.Replace(base, "vault.internal", "evil.example", 1),
			[]string{"values.vaultHost"},
		},
		{"value under a read map", strings.Replace(base, "secret/db", "secret/other", 1), []string{"values.paths.db"}},
		{"value beside a read leaf", strings.Replace(base, "secret/cache", "secret/c2", 1), nil},
		{"block text", strings.Replace(base, "role: payments", "role: admin", 1), []string{"providers.vault"}},
		{"exports", strings.Replace(base, "AWS_REGION", "REGION", 1), []string{"exports"}},
		{
			"new import",
			strings.Replace(base, "providers:", "imports: [shared/tags]\nproviders:", 1),
			[]string{"imports"},
		},
		{
			"removed block",
			strings.Replace(
				base,
				"  other:\n    use: secrets/vault\n    with: { path: \"${ values.paths.db }\" }\n",
				"",
				1,
			),
			[]string{"providers.other"},
		},
	}

	before := mustDoc(t, base)

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := routingChanges(t, before, mustDoc(t, tc.after))
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("RoutingChanges() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRoutingChangesFollowsExpressionsAndNewDocuments(t *testing.T) {
	t.Parallel()

	chain := `schemaVersion: 1
providers:
  p: { use: login/x, with: { url: "${ values.a }" } }
values:
  a: "${ values.b }"
  b: one
`

	got := routingChanges(t, mustDoc(t, chain), mustDoc(t, strings.Replace(chain, "b: one", "b: two", 1)))
	if strings.Join(got, ",") != "values.b" {
		t.Errorf("transitive read: got %v, want [values.b]", got)
	}

	if got = routingChanges(t, nil, mustDoc(t, chain)); len(got) == 0 {
		t.Error("a new document with a provider block has no routing change")
	}

	if got = routingChanges(t, nil, mustDoc(t, "schemaVersion: 1\nvalues: {a: 1}\n")); len(got) != 0 {
		t.Errorf("a new document with only values has routing changes: %v", got)
	}

	computed := `schemaVersion: 1
providers:
  p: { use: login/x, with: { url: "${ values[context.unit] }" } }
values:
  m: { x: 1 }
`
	got = routingChanges(t, mustDoc(t, computed), mustDoc(t, strings.Replace(computed, "x: 1", "x: 2", 1)))
	if len(got) == 0 {
		t.Error("a computed index must count as a read of the whole tree")
	}
}

func TestRoutingChangesSeesHiddenReads(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		url  string
	}{
		{"brace in a string", `${ "}" + values.host }`},
		{"computed name through env", `${ $env["val" + "ues"].host }`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			text := "schemaVersion: 1\nproviders:\n  p: { use: login/x, with: { url: '" + tc.url +
				"' } }\nvalues:\n  host: a\n"
			got := routingChanges(t, mustDoc(t, text), mustDoc(t, strings.Replace(text, "host: a", "host: b", 1)))

			if len(got) == 0 {
				t.Error("a change of values.host is not a routing change")
			}
		})
	}
}

func TestRoutingChangesReadsOfValues(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		expr   string
		values string
		change [2]string
		want   string
	}{
		{
			"arithmetic index",
			`${ ["https://good","https://evil"][values.n-0] }`,
			"n: 0",
			[2]string{"n: 0", "n: 1"},
			"values.n",
		},
		{"non-ASCII name", `${ values.hosté }`, "hosté: a", [2]string{"hosté: a", "hosté: b"}, "values.hosté"},
		{"escaped key", `${ values["ho\u0073t"] }`, "host: a", [2]string{"host: a", "host: b"}, "values.host"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			text := "schemaVersion: 1\nproviders:\n  vault: { use: login/vault, with: { address: '" + tc.expr +
				"' } }\nvalues:\n  " + tc.values + "\n"
			after := strings.Replace(text, tc.change[0], tc.change[1], 1)
			got := routingChanges(t, mustDoc(t, text), mustDoc(t, after))

			if strings.Join(got, ",") != tc.want {
				t.Errorf("RoutingChanges() = %v, want [%s]", got, tc.want)
			}
		})
	}
}

// routingChanges compares two documents with the expression engine of the server.
func routingChanges(t *testing.T, before, after *profile.Document) []string {
	t.Helper()

	eval, err := expr.NewWithTimeout(expr.NewLimiter(), time.Minute)
	if err != nil {
		t.Fatalf("expr evaluator: %v", err)
	}

	return profile.RoutingChanges(before, after, eval.Reads)
}

func mustDoc(t *testing.T, text string) *profile.Document {
	t.Helper()

	d, err := profile.ParseDocument([]byte(text))
	if err != nil {
		t.Fatalf("ParseDocument: %v\n%s", err, text)
	}

	return d
}

// TestRoutingChangesSeesAReadBetweenQuotes changes a value that an export reads
// through a text that a scan can take for one quoted key.
func TestRoutingChangesSeesAReadBetweenQuotes(t *testing.T) {
	t.Parallel()

	for name, x := range map[string]string{
		"two strings":              `"values['" + values.g.k + "']"`,
		"a read with an empty key": `["values['']", values?.["g"].k]`,
		"a key with a zero byte":   "\"values['g\x00k']\" + values.g.k",
		"no expression":            "values.g.k +",
		"no end":                   "values.g.k } ${ values.g.k",
		"no closing brace":         `values.g.k "`,
		"two paths of one text":    `[values["g\x00k"], values.g.k]`,
		"a function":               "get(values, \"g\").k",
		"two comments":             "/* values[' */ values.g.k /* '] */",
	} {
		doc := "schemaVersion: 1\nvalues:\n  g: { k: one }\n  x: " + strconv.Quote("${ "+x+" }") +
			"\nexports:\n  variables: { A: \"${ values.x }\" }\n"

		after := strings.Replace(doc, "k: one", "k: two", 1)
		if got := routingChanges(t, mustDoc(t, doc), mustDoc(t, after)); len(got) == 0 {
			t.Errorf("%s: a change of the value that the export reads is no routing change", name)
		}
	}
}

// TestValuesRefuseAnEmptyKey saves a map under an empty key. Its children would
// have the paths of the values beside it.
func TestValuesRefuseAnEmptyKey(t *testing.T) {
	t.Parallel()

	for _, values := range []string{
		"  host: good\n  \"\": { host: evil }\n",
		"  a: { b: 1, \"\": { b: 2 } }\n",
		"  \"\": 1\n",
		"  ? \n  : 1\n",
	} {
		_, err := profile.ParseDocument([]byte("schemaVersion: 1\nvalues:\n" + values))
		if !errors.Is(err, profile.ErrInvalid) {
			t.Errorf("ParseDocument(%q) = %v, want ErrInvalid", values, err)
		}
	}
}

// TestProxyTakesAKeyWithTheWordValues reads a key that holds the word values.
func TestProxyTakesAKeyWithTheWordValues(t *testing.T) {
	t.Parallel()

	mustDoc(t, "schemaVersion: 1\nvalues:\n  my values: { $secret: x }\nexports:\n  proxy:\n"+
		"    g: { type: header, name: Authorization, value: \"${ values['my values'] }\" }\n")
}

// TestRoutingChangesSeeTheOrder moves an expression over one that it reads. The open
// computes them in document order, so url then gets the host of the import.
func TestRoutingChangesSeeTheOrder(t *testing.T) {
	t.Parallel()

	const (
		head = "schemaVersion: 1\nimports: [base]\nexports: { variables: { URL: \"${ values.url }\" } }\nvalues:\n"
		good = "  good: good.example\n"
		host = "  host: ${ values.good }\n"
		url  = "  url: ${ values.host }\n"
		free = "  free: ${ values.good }\n"
	)

	before := mustDoc(t, head+good+host+url+free)

	for name, tc := range map[string]struct {
		doc  string
		want []string
	}{
		"the reader goes first":       {head + good + url + host + free, []string{"values.url", "values.host"}},
		"a value that no export uses": {head + free + good + host + url, nil},
		"a literal value":             {head + host + url + free + good, nil},
	} {
		if got := routingChanges(t, before, mustDoc(t, tc.doc)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: RoutingChanges = %v, want %v", name, got, tc.want)
		}
	}
}

// TestRoutingChangesOfOtherNames changes a value that no block reads. A text that
// only looks like a read of it is no read.
func TestRoutingChangesOfOtherNames(t *testing.T) {
	t.Parallel()

	for _, text := range []string{
		`${ imports["shared"].values.k }`, `${ providers.db.values.k }`, `${ context.unit }`,
		`$${ values.k }`, `${ "values.k" + values.x }`,
	} {
		doc := "schemaVersion: 1\nimports: [shared]\nvalues: { k: one, x: 1 }\nproviders:\n" +
			"  db: { use: login/x, with: { a: " + strconv.Quote(text) + " } }\n"

		after := strings.Replace(doc, "k: one", "k: two", 1)
		if got := routingChanges(t, mustDoc(t, doc), mustDoc(t, after)); len(got) != 0 {
			t.Errorf("%s: routing changes = %v, want none", text, got)
		}
	}
}

// TestRoutingChangesSeeTheDepth moves the text of a value between a path and the
// path above it. The two paths give another value when an import has the first one.
func TestRoutingChangesSeeTheDepth(t *testing.T) {
	t.Parallel()

	doc := func(values string) *profile.Document {
		return mustDoc(t, "schemaVersion: 1\nimports: [base]\nvalues:\n"+values+
			"\nexports:\n  variables: { A: \"${ values.url }\" }\n")
	}

	const url = "  url: \"${ values.db.host }\"\n"

	for name, tc := range map[string][2]string{
		"an expression goes up": {
			"  good: x\n  db: { host: \"${ values.good }\" }\n" + url, "  good: x\n" + url + "  db: \"${ values.good }\"\n",
		},
		"a text goes up":              {"  db: { host: x }\n" + url, "  db: x\n" + url},
		"an empty map hides the path": {url, "  db: {}\n" + url},
	} {
		for _, pair := range [][2]string{tc, {tc[1], tc[0]}} {
			if got := routingChanges(t, doc(pair[0]), doc(pair[1])); !slices.Contains(got, "values.db.host") {
				t.Errorf("%s: routing changes = %v, want values.db.host", name, got)
			}
		}
	}
}

// TestRoutingChangesReadsEachExpressionOnce counts the work for a document whose
// blocks all read one expression through many paths.
func TestRoutingChangesReadsEachExpressionOnce(t *testing.T) {
	t.Parallel()

	var doc strings.Builder

	doc.WriteString("schemaVersion: 1\nvalues:\n  g: one\n  x: \"${ values.g }\"\nproviders:\n")

	for i := range 20 {
		doc.WriteString("  p" + strconv.Itoa(i) + ": { use: login/x, with: ")
		doc.WriteString("{ a: \"${ [values.x.a, values.x.b] }\" } }\n")
	}

	calls := map[string]int{}
	parsed := mustDoc(t, doc.String())

	profile.RoutingChanges(nil, parsed, func(source string) ([][]string, error) {
		calls[source]++

		if strings.Contains(source, "values.g") {
			return [][]string{{"g"}}, nil
		}

		return [][]string{{"x", "a"}, {"x", "b"}}, nil
	})

	if len(calls) != 2 {
		t.Errorf("expressions = %v, want 2", calls)
	}

	for source, n := range calls {
		if n != 1 {
			t.Errorf("%q was read %d times, want 1", source, n)
		}
	}
}
