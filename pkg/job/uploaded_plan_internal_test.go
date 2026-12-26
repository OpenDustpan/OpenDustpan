package job

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"opendustpan.org/opendustpan/pkg/blob"
)

const abcSHA256 = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"

func TestUploadedPlanPartHashMismatch(t *testing.T) {
	t.Parallel()

	var zero checkedPlanPart

	for _, kind := range []OutputKind{OutputPlanApply, OutputPlanDisplay} {
		want := PlanCommitPart{Kind: kind, Size: 3, SHA256: abcSHA256}
		got, err := checkUploadedPlan(want, strings.NewReader("abd"))
		if !errors.Is(err, ErrHashMismatch) || got != zero {
			t.Errorf("%s: want a hash mismatch and no part", kind)
		}
	}
}

func TestUploadedPlanDeclaration(t *testing.T) {
	t.Parallel()

	var zero checkedPlanPart
	for _, want := range []PlanCommitPart{
		{Kind: "canary", Size: 3, SHA256: abcSHA256},
		{Kind: OutputPlanApply, Size: -1, SHA256: abcSHA256},
		{Kind: OutputPlanApply, Size: MaxPlanPart + 1, SHA256: abcSHA256},
		{Kind: OutputPlanApply, Size: 3, SHA256: strings.ToUpper(abcSHA256)},
		{Kind: OutputPlanApply, Size: 3, SHA256: abcSHA256[1:]},
		{Kind: OutputPlanApply, Size: 3, SHA256: "z" + abcSHA256[1:]},
	} {
		body := strings.NewReader("abc")
		got, err := checkUploadedPlan(want, body)
		if !errors.Is(err, ErrInvalid) || got != zero || body.Len() != 3 || strings.Contains(err.Error(), "canary") {
			t.Error("want an invalid declaration without a read or a part")
		}
	}
}

func TestUploadedPlanPlaintext(t *testing.T) {
	t.Parallel()

	var zero checkedPlanPart
	want := PlanCommitPart{Kind: OutputPlanDisplay, Size: 3, SHA256: abcSHA256}
	got, err := checkUploadedPlan(want, strings.NewReader("abc"))
	if err != nil || got.plain != want {
		t.Fatal("valid display part refused")
	}
	got, err = checkUploadedPlan(want, io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(io.ErrUnexpectedEOF)))
	if !errors.Is(err, io.ErrUnexpectedEOF) || got != zero {
		t.Error("lost read error after matching bytes")
	}
	want.Size++
	got, err = checkUploadedPlan(want, strings.NewReader("abc"))
	if !errors.Is(err, ErrHashMismatch) || got != zero {
		t.Error("want size mismatch and no part")
	}
}

func TestUploadedPlanEmpty(t *testing.T) {
	t.Parallel()

	var zero checkedPlanPart
	want := PlanCommitPart{
		Kind:   OutputPlanApply,
		Size:   0,
		SHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
	}
	got, err := checkUploadedPlan(want, nil)
	if !errors.Is(err, ErrInvalid) || got != zero {
		t.Error("want invalid for missing reader")
	}
	got, err = checkUploadedPlan(want, strings.NewReader(""))
	if err != nil || got.plain != want {
		t.Error("valid empty part refused")
	}
}

type planZeros struct{}

func (planZeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestUploadedPlanLimit(t *testing.T) {
	t.Parallel()

	var zero checkedPlanPart
	// SHA-256 of MaxPlanPart zero bytes. The longer stream has the same prefix.
	want := PlanCommitPart{
		Kind:   OutputPlanApply,
		Size:   MaxPlanPart,
		SHA256: "a6d72ac7690f53be6ae46ba88506bd97302a093f7108472bd9efc3cefda06484",
	}
	got, err := checkUploadedPlan(want, io.LimitReader(planZeros{}, MaxPlanPart))
	if err != nil || got.plain != want {
		t.Fatal("valid part at limit refused")
	}
	body := &io.LimitedReader{R: planZeros{}, N: MaxPlanPart + 2}
	got, err = checkUploadedPlan(want, body)
	if !errors.Is(err, ErrInvalid) || got != zero || body.N != 1 {
		t.Error("want refusal after one byte above the limit")
	}
}

func TestUploadedPlanCommitPart(t *testing.T) {
	t.Parallel()

	sealed := blob.DigestBytes([]byte("sealed"))
	for _, kind := range []OutputKind{OutputPlanApply, OutputPlanDisplay} {
		want := PlanPart{
			Kind: kind, Size: 3, SHA256: abcSHA256, Secret: kind == OutputPlanApply,
			StoredSize: sealed.Size, StoredMD5: "0bead884803fe8c5643dda0dcb94b1bc",
		}
		claim := want
		claim.StoredSize, claim.StoredMD5 = 0, ""
		m, err := measurePlaintext(kind, &claim, strings.NewReader("abc"))
		if err != nil {
			t.Fatal(err)
		}

		m.stored = sealed
		got, err := m.commitPart()
		if err != nil || got != want {
			t.Errorf("%s: wrong committed part or sealed digest: %v", kind, err)
		}
	}
}

func TestUploadedPlanCommitRequiresCheck(t *testing.T) {
	t.Parallel()

	repeat, err := measurePlaintext(OutputPlanApply, nil, strings.NewReader("abc"))
	if err != nil || repeat.repeatHash != abcSHA256 {
		t.Fatal("repeat upload did not measure the plaintext")
	}

	var zero PlanPart
	var missing measuredPart
	for _, m := range []measuredPart{missing, repeat} {
		m.stored = blob.DigestBytes([]byte("sealed"))
		got, commitErr := m.commitPart()
		if !errors.Is(commitErr, ErrInvalid) || got != zero {
			t.Error("want invalid and no committed part without a plaintext check")
		}
	}
}
