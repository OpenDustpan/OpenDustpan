package profiletest_test

import (
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"opendustpan.org/opendustpan/pkg/profile"
)

// newSecretPath is the secret that the expressions of computeSecret read.
const newSecretPath = "accepted-documents-secret"

// readsOldValue is the first line of a document with an expression that reads a value
// before the document replaces it. The server computes the expressions in the order of
// the document, so the expression reads the never-store value of the import.
const readsOldValue = "# reads an old value\n"

// acceptedDocuments returns the documents of the examples in the API reference, and one
// document of each shape that the tests of this package and of the HTTP API use. The
// server opens each of them.
func acceptedDocuments(t *testing.T) []string {
	t.Helper()

	stored, err := os.ReadFile("testdata/accepted_documents.txt")
	if err != nil {
		t.Fatalf("read the documents: %v", err)
	}

	page, err := os.ReadFile("../../../docs/reference/profiles-api.md")
	if err != nil {
		t.Fatalf("read the API reference: %v", err)
	}

	docs := strings.Split(string(stored), "---\n")
	examples := 0

	for _, m := range regexp.MustCompile(`(?ms)^\x60{3}yaml\n(.*?)^\x60{3}`).FindAllStringSubmatch(string(page), -1) {
		// An example with no values shows a part of a document only.
		if strings.HasPrefix(m[1], "values:") {
			docs = append(docs, "schemaVersion: 1\n"+m[1])
			examples++
		}
	}

	if examples == 0 {
		t.Error("the API reference has no example document")
	}

	return docs
}

// documentWith returns text with the imports in place of its own ones, after change ran on
// each secret of its values.
func documentWith(t *testing.T, text string, imports []string, change func(secret *yaml.Node)) string {
	t.Helper()

	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatalf("read %q: %v", text, err)
	}

	root := doc.Content[0]
	kept := make([]*yaml.Node, 0, len(root.Content))

	for i := 0; i < len(root.Content); i += 2 {
		key := root.Content[i].Value
		if key == "imports" {
			continue
		}

		if key == "values" {
			eachSecret(root.Content[i+1], change)
		}

		kept = append(kept, root.Content[i], root.Content[i+1])
	}

	root.Content = kept

	raw, err := yaml.Marshal(&doc)
	if err != nil {
		t.Fatalf("write %q: %v", text, err)
	}

	// openDocs adds the version.
	out := strings.Replace(string(raw), "schemaVersion: 1\n", "", 1)
	if len(imports) == 0 {
		return out
	}

	return out + "imports: [" + strings.Join(imports, ", ") + "]\n"
}

// eachSecret calls change with each map under n that has the key $secret.
func eachSecret(n *yaml.Node, change func(secret *yaml.Node)) {
	if n.Kind == yaml.MappingNode {
		for i := 0; i < len(n.Content); i += 2 {
			if n.Content[i].Value == "$secret" {
				change(n)

				return
			}
		}
	}

	for _, child := range n.Content {
		eachSecret(child, change)
	}
}

func keepSecret(*yaml.Node) {}

// neverStoreSecret gives a secret the flag of a value that no session stores.
func neverStoreSecret(secret *yaml.Node) {
	var flag yaml.Node

	flag.SetString("$neverStore")

	value := flag
	value.Value, value.Tag = "true", "!!bool"
	secret.Content = append(secret.Content, &flag, &value)
}

// computeSecret puts an expression that reads another secret in the place of a secret.
func computeSecret(secret *yaml.Node) {
	secret.Content, secret.Style = nil, 0
	secret.SetString(`${ values["` + newSecretPath + `"] }`)
}

// TestOpenAcceptsEachDocument opens each of the documents alone, and over an import that
// has the same document with never-store secrets. The document replaces each of these
// secrets, by a secret or by an expression, so nothing of them stays and the open works.
func TestOpenAcceptsEachDocument(t *testing.T) {
	t.Parallel()

	for _, doc := range acceptedDocuments(t) {
		if _, err := openDocs(t, [][2]string{{"root", documentWith(t, doc, nil, keepSecret)}}); err != nil {
			t.Errorf("alone: %v\n%s", err, doc)
		}

		// A second value over a final one, and a never-store value, stop an open on purpose.
		if strings.Contains(doc, "$final") || strings.Contains(doc, "$neverStore") {
			continue
		}

		readsOld := strings.HasPrefix(doc, readsOldValue)

		if err := openOverNeverStore(t, doc, keepSecret); err != nil && !readsOld {
			t.Errorf("over never-store secrets: %v\n%s", err, doc)
		}

		err := openOverNeverStore(t, doc, computeSecret)
		if readsOld && !errors.Is(err, profile.ErrNeverStore) {
			t.Errorf("with expressions that read an old value: %v, want ErrNeverStore\n%s", err, doc)
		}

		if err != nil && !readsOld {
			t.Errorf("with expressions over never-store secrets: %v\n%s", err, doc)
		}
	}
}

// openOverNeverStore opens doc after change ran on its secrets. It imports the same
// document with never-store secrets.
func openOverNeverStore(t *testing.T, doc string, change func(secret *yaml.Node)) error {
	t.Helper()

	_, err := openDocs(t, [][2]string{
		{"base", documentWith(t, doc, nil, neverStoreSecret)},
		{"secret", "values: { " + newSecretPath + ": { $secret: s } }\n"},
		{"root", documentWith(t, doc, []string{"base", "secret"}, change)},
	})

	return err
}
