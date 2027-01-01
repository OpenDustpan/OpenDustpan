package profile

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func exportLeaf(value any) *jobLeaf {
	return &jobLeaf{
		value: value, marks: noJobMarks(), final: false, unknown: false,
		from: fixedProfile{ID: "prf-1", Name: "app", Revision: 1},
	}
}

func secretLeaf(value any) *jobLeaf {
	l := exportLeaf(value)
	l.marks.put(&jobSecret{path: "k", from: l.from, access: "", text: "s3cret-value", derived: false, exact: false})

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
		if !errors.Is(err, ErrInvalid) || strings.Contains(fmt.Sprint(err), "s3cret") {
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

	c := jobExports{root: exportTree(t, leaves), names: map[string]string{}}
	if err := c.files(); !errors.Is(err, ErrLimit) {
		t.Errorf("%d files = %v, want ErrLimit", launcher.MaxCredentialFiles+1, err)
	}
}

// TestJobExportsHaveAJSONForm exports a number that JSON cannot hold.
func TestJobExportsHaveAJSONForm(t *testing.T) {
	t.Parallel()

	c := jobExports{root: exportTree(t, map[string]*jobLeaf{"opentofu/k": exportLeaf(math.Inf(1))}), names: nil}
	if err := c.openTofu(); !errors.Is(err, ErrInvalid) || !strings.Contains(fmt.Sprint(err), "JSON") {
		t.Errorf("an endless number = %v, want ErrInvalid", err)
	}
}

// TestValuesAtHoldsOnlyTheReads reads a part of a computed map.
func TestValuesAtHoldsOnlyTheReads(t *testing.T) {
	t.Parallel()

	tree := exportTree(t, map[string]*jobLeaf{
		"m": exportLeaf(map[string]any{"a": 1, "b": 2}), "n/x": exportLeaf(3), "n/y": exportLeaf(4),
	})

	got := tree.valuesAt([][]string{{"m", "a"}, {"n", "x"}, {"gone", "z"}})
	want := map[string]any{"m": map[string]any{"a": 1}, "n": map[string]any{"x": 3}}

	delete(got, "gone")

	if !reflect.DeepEqual(got, want) {
		t.Errorf("valuesAt = %v, want %v", got, want)
	}

	if all := tree.valuesAt([][]string{{"n", "x"}, {}}); len(all) != 2 {
		t.Errorf("a read of all values = %v, want the whole tree", all)
	}
}

// TestJobLoaderLimitsItsReads loads more revisions than a job holds, with no
// check of the pins after it.
func TestJobLoaderLimitsItsReads(t *testing.T) {
	t.Parallel()

	var svc Service

	svc.store = &movingStore{Store: nil, reads: 0}
	l := newJobLoader(&svc, "acme")

	for i := range MaxOpenRevisions {
		if _, err := l.load(t.Context(), ID(fmt.Sprintf("prf-%d", i)), At{Number: 1, Tag: ""}); err != nil {
			t.Fatalf("revision %d: %v", i, err)
		}
	}

	if _, err := l.load(t.Context(), "prf-last", At{Number: 1, Tag: ""}); !errors.Is(err, ErrLimit) {
		t.Errorf("one more revision = %v, want ErrLimit", err)
	}
}

// TestPinsOfChecksThePins gives the pins of one attachment on another unit to the
// last layer.
func TestPinsOfChecksThePins(t *testing.T) {
	t.Parallel()

	web, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	pin := fixedPin{
		Attachment: "pat-1", Object: web.WithUnitID("ws-2"), Authority: "prn-boss",
		Root: fixedProfile{ID: "prf-1", Name: "app", Revision: 1}, Reads: nil,
	}

	if _, err := pinsOf(web.WithUnitID("ws-2"), []fixedPin{pin}); err != nil {
		t.Fatalf("own pin = %v, want nil", err)
	}

	if out, err := pinsOf(web.WithUnitID("ws-1"), []fixedPin{pin}); err == nil {
		t.Errorf("a pin of another unit = %+v, want an error", out)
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

		got, err := l.reads(root)
		if err != nil || len(got) != 1 || got[0].Target.Revision != 1 {
			t.Errorf("reads of app revision %d = %+v, %v, want base at revision 1", number, got, err)
		}
	}

	if got, err := l.reads(fixedProfile{ID: "prf-app", Name: "app", Revision: 9}); !errors.Is(err, ErrInvalid) {
		t.Errorf("reads of a revision that load did not read = %+v, %v, want ErrInvalid", got, err)
	}
}
