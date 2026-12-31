package forgetest

import (
	"bytes"
	"context"
	"testing"
)

// prover is the interface Prover of an adapter. The type of the adapter stays in
// its package, because no other package of the port names it.
type prover interface {
	Ready() bool
	Seal(ctx context.Context, binding []byte) ([]byte, error)
	Open(ctx context.Context, binding, proof []byte) (bool, error)
}

// RunProver runs the conformance suite of the Prover of an adapter. ready returns a Prover
// that has its key, and other returns one with another key. noKey returns one
// with no key.
func RunProver[P prover](t *testing.T, ready, other, noKey func(t *testing.T) P) {
	t.Helper()

	t.Run("a proof opens for its binding only", func(t *testing.T) {
		t.Parallel()
		caseProverBinding(t, ready(t))
	})
	t.Run("the proof of another key does not open", func(t *testing.T) {
		t.Parallel()

		binding := []byte("binding")
		if opens(t, ready(t), binding, seal(t, other(t), binding)) {
			t.Fatal("a proof of another key opens")
		}
	})
	t.Run("a Prover with no key says that it cannot decide", func(t *testing.T) {
		t.Parallel()

		p, binding := noKey(t), []byte("binding")
		if p.Ready() {
			t.Error("Ready = true with no key")
		}

		if proof, err := p.Seal(t.Context(), binding); err == nil || len(proof) != 0 {
			t.Errorf("Seal with no key = %x, %v; want an error", proof, err)
		}

		if ok, err := p.Open(t.Context(), binding, seal(t, ready(t), binding)); err == nil || ok {
			t.Errorf("Open with no key = %v, %v; want an error", ok, err)
		}
	})
}

func seal(t *testing.T, p prover, binding []byte) []byte {
	t.Helper()

	proof, err := p.Seal(t.Context(), binding)
	if err != nil || len(proof) == 0 {
		t.Fatalf("Seal = %x, %v", proof, err)
	}

	return proof
}

// opens calls Open and fails the test on an error: a proof that does not open
// is no error.
func opens(t *testing.T, p prover, binding, proof []byte) bool {
	t.Helper()

	ok, err := p.Open(t.Context(), binding, proof)
	if err != nil {
		t.Errorf("Open = %v, want no error", err)
	}

	return ok
}

func caseProverBinding(t *testing.T, p prover) {
	t.Helper()

	if !p.Ready() {
		t.Fatal("Ready = false with a key")
	}

	binding := []byte("repository 7\x00Dustpan-Job: j-1\x00base")
	proof := seal(t, p, binding)
	second := seal(t, p, binding)

	if !opens(t, p, binding, proof) || !opens(t, p, binding, second) {
		t.Fatal("a proof does not open for its binding")
	}

	// A Prover may refuse an empty binding with an error.
	if ok, err := p.Open(t.Context(), nil, proof); ok {
		t.Errorf("a proof opens for an empty binding, with the error %v", err)
	}

	changed := bytes.Clone(proof)
	changed[len(changed)-1] ^= 1

	for _, tt := range []struct {
		name           string
		binding, proof []byte
	}{
		{"another binding", []byte("repository 8\x00Dustpan-Job: j-1\x00base"), proof},
		{"a prefix of the binding", binding[:len(binding)-1], proof},
		{"a longer binding", append(bytes.Clone(binding), 0), proof},
		{"a changed proof", binding, changed},
		{"a proof that is cut", binding, proof[:len(proof)-1]},
		{"a longer proof", binding, append(bytes.Clone(proof), 0)},
		{"no proof", binding, nil},
		{"the binding as the proof", binding, binding},
	} {
		if opens(t, p, tt.binding, tt.proof) {
			t.Errorf("%s: the proof opens", tt.name)
		}
	}
}
