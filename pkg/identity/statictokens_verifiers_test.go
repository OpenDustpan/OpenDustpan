package identity_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

func staticTokenList(n int) []string {
	out := make([]string, 0, n)
	for i := range n {
		out = append(out, fmt.Sprintf("static-token-%03d-%s", i, strings.Repeat("x", 32)))
	}

	return out
}

func TestStaticTokensLimit(t *testing.T) {
	t.Parallel()

	if _, err := identity.NewStaticTokens(staticTokenList(identity.MaxStaticTokens)...); err != nil {
		t.Errorf("a list of %d tokens: %v", identity.MaxStaticTokens, err)
	}

	_, err := identity.NewStaticTokens(staticTokenList(identity.MaxStaticTokens + 1)...)
	if !errors.Is(err, identity.ErrTooManyTokens) || !strings.Contains(err.Error(), "the limit is 32") {
		t.Errorf("a list above the limit: %v, want ErrTooManyTokens with the limit", err)
	}
}

// errDerive is the error of a derive function that fails.
var errDerive = errors.New("no memory")

func TestVerifiers(t *testing.T) {
	t.Parallel()

	tokens := staticTokenList(2)

	list, err := identity.NewStaticTokens(tokens...)
	if err != nil {
		t.Fatalf("NewStaticTokens: %v", err)
	}

	derive := func(digest string) (string, error) { return "v-" + digest, nil }

	want := make([]string, 0, len(tokens))

	for _, token := range tokens {
		sum := sha256.Sum256([]byte(token))
		want = append(want, "v-"+hex.EncodeToString(sum[:]))
	}

	for name, source := range map[string]interface {
		Verifiers(derive func(digest string) (string, error)) ([]string, error)
	}{"list": list, "chain": identity.Chain{identity.Chain{}, list}} {
		got, deriveErr := source.Verifiers(derive)
		if deriveErr != nil || (!slices.Equal(got, want)) {
			t.Errorf("%s: Verifiers = %v, %v, want %v", name, got, deriveErr, want)
		}
	}

	got, err := list.Verifiers(func(string) (string, error) { return "", errDerive })
	if got != nil || !errors.Is(err, errDerive) || !strings.Contains(err.Error(), "token 1") {
		t.Errorf("Verifiers = %v, %v, want the error of derive with the position", got, err)
	}
}
