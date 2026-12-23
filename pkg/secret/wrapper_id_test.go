package secret_test

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/secret"
)

// idWrapper is a wrapper that has only an ID.
type idWrapper struct {
	secret.Wrapper

	id string
}

// ID implements secret.Wrapper.
func (w idWrapper) ID() string { return w.id }

// invalidWrapperIDs returns one hostile ID for each rule of the form.
func invalidWrapperIDs() map[string]string {
	return map[string]string{
		"empty":           "",
		"too long":        strings.Repeat("k", secret.MaxWrapperIDBytes+1),
		"a space":         "kek 1",
		"a comma":         "kek-1,kek-2",
		"a line feed":     "kek\n1",
		"a delete":        "kek\x7f",
		"not ASCII":       "kek-\u00e9",
		"8 MiB of zeroes": strings.Repeat("\x00", 8<<20),
	}
}

func TestCheckWrapperID(t *testing.T) {
	t.Parallel()

	for _, id := range []string{
		"k", "builtin-0123456789abcdef", "arn:aws:kms:eu-west-1:1:key/a_b.c", strings.Repeat("~", secret.MaxWrapperIDBytes),
	} {
		if err := secret.CheckWrapperID(id); err != nil {
			t.Errorf("check %q: %v", id, err)
		}
	}

	for name, id := range invalidWrapperIDs() {
		err := secret.CheckWrapperID(id)
		if err == nil || !errors.Is(err, secret.ErrInvalidWrapperID) {
			t.Errorf("%s: err = %v, want ErrInvalidWrapperID", name, err)

			continue
		}

		if n := len(err.Error()); n > 1024 {
			t.Errorf("%s: the error has %d bytes, want 1024 at most", name, n)
		}
	}
}

// TestCheckWrapperRefusesAnInvalidID proves that a server does not start with a
// key whose ID no backup accepts, also when the store holds no key.
func TestCheckWrapperRefusesAnInvalidID(t *testing.T) {
	t.Parallel()

	for name, id := range invalidWrapperIDs() {
		keys := &memKeys{keys: map[secret.Scope]secret.WrappedKey{}, mu: sync.Mutex{}}

		err := secret.CheckWrapper(t.Context(), keys, idWrapper{Wrapper: nil, id: id})
		if !errors.Is(err, secret.ErrInvalidWrapperID) {
			t.Errorf("%s: err = %v, want ErrInvalidWrapperID", name, err)
		}
	}
}
