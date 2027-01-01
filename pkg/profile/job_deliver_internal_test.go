package profile

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// TestMaskCapacityFitsTheLauncher proves that the masks of a job's profiles fit
// the masker of the launcher beside its run variables, its tokens and its files.
func TestMaskCapacityFitsTheLauncher(t *testing.T) {
	t.Parallel()

	total := MaxJobMasks + launcher.MaxRunVariableTexts + launcher.MaxCredentialFiles + tokenMasks
	if total > launcher.MaxMaskValues {
		t.Errorf("the masks of a job, %d, its run variables, %d, its files, %d, and its tokens, %d, exceed %d values",
			MaxJobMasks, launcher.MaxRunVariableTexts, launcher.MaxCredentialFiles, tokenMasks, launcher.MaxMaskValues)
	}
}

// deliverRig is an evaluation with one leaf that carries n derived texts that the leaf
// does not hold, and one secret that it holds.
func deliverRig(t *testing.T, n int) (*jobMasks, *jobLeaf) {
	t.Helper()

	eval, root := workEval(t, nil, "values: {a: 1}\n")
	leaf := &jobLeaf{value: "the s3cret-value", marks: noJobMarks(), final: false, unknown: false, from: root}
	leaf.marks.put(&jobSecret{path: "k", from: root, access: "", text: "s3cret-value", derived: false, exact: false})

	for range n {
		leaf.marks.put(&jobSecret{path: "k", from: root, access: "", text: "another text", derived: true, exact: true})
	}

	return &jobMasks{
		eval: eval, forms: nil, seen: map[string]bool{}, added: map[*jobSecret]bool{}, size: 0,
	}, leaf
}

// TestDeliverPaysForEachSearch proves that the job pays for each leaf, for each mark and
// for each search in the value of a leaf.
func TestDeliverPaysForEachSearch(t *testing.T) {
	t.Parallel()

	const texts = 100

	m, leaf := deliverRig(t, texts)
	if err := m.addLeaf(t.Context(), leaf); err != nil {
		t.Fatal(err)
	}

	// The value is one text, the leaf has one mark more than texts, and each derived text
	// needs one search.
	want := 1 + (texts + 1) + texts
	if used := MaxJobWork - m.eval.work; used != want {
		t.Errorf("work = %d, want %d", used, want)
	}

	for left := range want {
		m, leaf = deliverRig(t, texts)
		m.eval.work = left

		if err := m.addLeaf(t.Context(), leaf); !errors.Is(err, ErrLimit) {
			t.Fatalf("addLeaf with %d of %d = %v, want ErrLimit", left, want, err)
		}
	}
}

// TestDeliverAddsASecretOnce proves that a second leaf with the same text costs no
// search and no new form.
func TestDeliverAddsASecretOnce(t *testing.T) {
	t.Parallel()

	m, leaf := deliverRig(t, 0)
	leaf.marks.put(&jobSecret{path: "k", from: leaf.from, access: "", text: "the s3", derived: true, exact: true})

	var used [2]int
	for i := range used {
		before := m.eval.work
		if err := m.addLeaf(t.Context(), leaf); err != nil {
			t.Fatal(err)
		}

		used[i] = before - m.eval.work
	}

	if used[0] != used[1]+1 {
		t.Errorf("work = %v, want one search less in the second leaf", used)
	}
}

// TestDeliverStopsWithItsContext proves that the time limit of the job holds for the
// delivery too.
func TestDeliverStopsWithItsContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	m, leaf := deliverRig(t, 0)
	if err := m.addLeaf(ctx, leaf); !errors.Is(err, context.Canceled) {
		t.Errorf("addLeaf = %v, want context.Canceled", err)
	}
}

// TestTextCost counts long texts too.
func TestTextCost(t *testing.T) {
	t.Parallel()

	long := make([]byte, 10*expressionWork)
	if got := textCost(map[string]bool{string(long): false, "a": false}); got != 2+10 {
		t.Errorf("textCost = %d, want 12", got)
	}
}

// listReader is manyTexts for an expression that reads values.a and values.l.
type listReader struct{ manyTexts }

func (*listReader) Reads(string) ([][]string, error) { return [][]string{{"a"}, {"l"}}, nil }

// TestWorkOfTheReads proves that a job pays for the public texts at the reads of an
// expression, and for the marks that its value has already.
func TestWorkOfTheReads(t *testing.T) {
	t.Parallel()

	work := func(document string) int {
		engine := &listReader{manyTexts{calls: 0, n: 10}}

		eval, root := workEval(t, engine, "values: {a: {$secret: s3cret-value}, "+document+"}\n")
		eval.secrets = func(context.Context, *jobRevision) (map[string]string, error) {
			return map[string]string{"a": "s3cret-value"}, nil
		}

		if _, err := eval.compute(t.Context(), []fixedProfile{root}); err != nil {
			t.Fatal(err)
		}

		return MaxJobWork - eval.work
	}

	// The list has 3 texts more, in the same leaf.
	few, many := work("l: [x], b: '${ [values.a, values.l] }'"), work("l: [x, y, z, w], b: '${ [values.a, values.l] }'")
	if many != few+3 {
		t.Errorf("work = %d and %d, want 3 more", few, many)
	}

	// The second expression of one value compares with the 10 texts of the first one.
	one, two := work("l: [x], b: ['${ values.a }']"), work("l: [x], b: ['${ values.a }', '${ values.a }']")
	if none := work("l: [x], b: 1"); two-one != one-none+10 {
		t.Errorf("work = %d, %d and %d, want 10 more for the second expression", none, one, two)
	}
}

// TestFilesOfNeedContentAndVariable sends files that lack a part directly to the
// delivery, with no check of the exports in front.
func TestFilesOfNeedContentAndVariable(t *testing.T) {
	t.Parallel()

	for name, parts := range map[string][]string{
		"no content":  {fileKeyVariable},
		"no variable": {fileKeyContent},
	} {
		masks, leaf := deliverRig(t, 0)
		exports := newJobNode()

		file := newJobNode()
		for _, part := range parts {
			file.kids[part] = newJobNode()
			file.kids[part].leaf = leaf
		}

		files := newJobNode()
		files.kids["key"] = file
		exports.kids[exportFiles] = files

		got, _, err := filesOf(t.Context(), exports, masks)
		if !errors.Is(err, ErrInvalid) || len(got) != 0 {
			t.Errorf("%s: filesOf = %v, %v, want no file and ErrInvalid", name, got, err)
		}
	}
}

// TestDeliverHidesTheNormalForm proves that the log hides the text that OpenTofu makes
// from a secret with a separate accent, also when a longer value holds it.
func TestDeliverHidesTheNormalForm(t *testing.T) {
	t.Parallel()

	const separate, composed = "cafe\u0301-pw", "caf\u00e9-pw"

	m, leaf := deliverRig(t, 0)
	leaf.value = "the " + separate
	leaf.marks = noJobMarks()
	leaf.marks.put(&jobSecret{path: "k", from: leaf.from, access: "", text: separate, derived: false, exact: false})

	if err := m.addLeaf(t.Context(), leaf); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{separate, composed, base64.StdEncoding.EncodeToString([]byte(composed))} {
		if !m.seen[want] {
			t.Errorf("the forms = %q, want %q in them", m.forms, want)
		}
	}
}

// TestDeliverRefusesAShortNormalForm proves that a secret counts with the length that it
// has in OpenTofu. The log cannot hide a text of 3 bytes.
func TestDeliverRefusesAShortNormalForm(t *testing.T) {
	t.Parallel()

	for _, derived := range []bool{false, true} {
		m, leaf := deliverRig(t, 0)
		leaf.value = "ae\u0301"
		leaf.marks = noJobMarks()
		leaf.marks.put(
			&jobSecret{path: "k", from: leaf.from, access: "", text: "ae\u0301", derived: derived, exact: false},
		)

		if err := m.addLeaf(t.Context(), leaf); !errors.Is(err, ErrInvalid) {
			t.Errorf("addLeaf of a secret with 3 bytes in NFC (derived %t) = %v, want ErrInvalid", derived, err)
		}
	}
}
