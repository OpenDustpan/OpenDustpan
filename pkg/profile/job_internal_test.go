package profile

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func exportLeaf(value any) *jobLeaf {
	return &jobLeaf{
		value: value, marks: jobMarks{secrets: nil, never: false}, final: false, unknown: false,
		from: FixedProfile{ID: "prf-1", Name: "app", Revision: 1},
	}
}

func secretLeaf(value any) *jobLeaf {
	l := exportLeaf(value)
	l.marks.secrets = []*jobSecret{{path: "k", from: l.from, text: "s3cret-value"}}

	return l
}

func exportTree(t *testing.T, leaves map[string]*jobLeaf) *jobNode {
	t.Helper()

	out := newJobNode()

	for path, leaf := range leaves {
		if err := out.put(strings.Split(path, "/"), leaf); err != nil {
			t.Fatal(err)
		}
	}

	return out
}

// TestJobExportsHostile sends exports to the check that a save refuses.
func TestJobExportsHostile(t *testing.T) {
	t.Parallel()

	variable, content := exportLeaf("KUBECONFIG"), secretLeaf("s3cret-value")

	for name, leaves := range map[string]map[string]*jobLeaf{
		"path in a file name":  {"files/..a/variable": variable, "files/..a/content": content},
		"slash in a file name": {"files/a\\b/variable": variable, "files/a\\b/content": content},
		"another key":          {"files/a/variable": variable, "files/a/content": content, "files/a/mode": variable},
		"no variable":          {"files/a/content": content},
		"no content":           {"files/a/variable": variable},
		"file that is text":    {"files/a": variable},
		"content that is a map": {
			"files/a/variable": variable, "files/a/content/x": content,
		},
		"another variable":  {"files/a/variable": exportLeaf("PATH"), "files/a/content": content},
		"secret variable":   {"files/a/variable": secretLeaf("KUBECONFIG"), "files/a/content": content},
		"plain content":     {"files/a/variable": variable, "files/a/content": exportLeaf("x")},
		"content not text":  {"files/a/variable": variable, "files/a/content": secretLeaf(7)},
		"variable a number": {"files/a/variable": exportLeaf(7), "files/a/content": content},
	} {
		err := checkJobExports(exportTree(t, leaves), string(launcher.ToolOpenTofu))
		if !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s = %v, want ErrInvalid with no value", name, err)
		}
	}

	ok := exportTree(t, map[string]*jobLeaf{"files/a/variable": variable, "files/a/content": content})
	if err := checkJobExports(ok, string(launcher.ToolOpenTofu)); err != nil {
		t.Errorf("valid file = %v, want nil", err)
	}
}

// TestJobExportsLimitFiles merges more files than a step takes.
func TestJobExportsLimitFiles(t *testing.T) {
	t.Parallel()

	leaves := map[string]*jobLeaf{}

	// The check of the number comes before the check of the variables, which
	// has fewer names than the limit of the files.
	for i := range launcher.MaxCredentialFiles + 1 {
		leaves[fmt.Sprintf("files/f%d/variable", i)] = exportLeaf("KUBECONFIG")
		leaves[fmt.Sprintf("files/f%d/content", i)] = secretLeaf("s3cret-value")
	}

	c := jobExports{root: exportTree(t, leaves), names: nil}
	if err := c.countFiles(); !errors.Is(err, ErrLimit) {
		t.Errorf("%d files = %v, want ErrLimit", launcher.MaxCredentialFiles+1, err)
	}
}

// movingStore answers another revision for the tag of base at each read.
type movingStore struct {
	Store

	reads int
}

func (*movingStore) Get(_ context.Context, ns namespace.Name, ref Ref) (Profile, error) {
	id, name := ref.ID, ref.Name
	if id == "" {
		id = "prf-" + ID(name)
	}

	var p Profile

	p.ID, p.Name, p.Namespace = id, Name(strings.TrimPrefix(string(id), "prf-")), ns

	return p, nil
}

func (s *movingStore) Revision(_ context.Context, _ namespace.Name, id ID, at At) (Revision, error) {
	var r Revision

	r.Profile, r.Number, r.Document = id, at.Number, []byte("schemaVersion: 1\n")

	if id == "prf-app" {
		r.Document, r.Reads = []byte("schemaVersion: 1\nimports: [base@stable]\n"), []ID{"prf-base"}
	} else if at.Tag != "" {
		s.reads++
		r.Number = s.reads
	}

	return r, nil
}

// TestOneImportNamesOneRevision reads two revisions of a profile with the same
// import while the tag moves. The pins name an import by its profile and its
// text, so both must give one revision.
func TestOneImportNamesOneRevision(t *testing.T) {
	t.Parallel()

	var s Service

	s.store = &movingStore{Store: nil, reads: 0}
	l := newJobLoader(&s, "acme")

	for number := 1; number <= 2; number++ {
		root, err := l.load(t.Context(), "prf-app", At{Number: number, Tag: ""})
		if err != nil {
			t.Fatal(err)
		}

		if got := l.reads(root); len(got) != 1 || got[0].Target.Revision != 1 {
			t.Errorf("reads of app revision %d = %+v, want base at revision 1", number, got)
		}
	}
}
