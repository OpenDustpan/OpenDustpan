package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/servertext"
)

// TestSeedErrorHoldsNoToken seeds a server that sends the token back in its
// error.
func TestSeedErrorHoldsNoToken(t *testing.T) {
	t.Parallel()

	const fakeToken = "fake-token-for-tests"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad header "+r.Header.Get("Authorization"), http.StatusBadRequest)
	}))
	defer srv.Close()

	err := runSeed(t.Context(), io.Discard, srv.URL, fakeToken, seedOptions{skipBackup: true})
	if err == nil || strings.Contains(err.Error(), fakeToken) || !strings.Contains(err.Error(), servertext.Removed) {
		t.Errorf("error = %v, want no token", err)
	}
}

var errSeedFailed = errors.New("seed failed")

// TestTheOutputHoldsNoToken gives the token directly to the output layer, as
// if the transport did not remove it.
func TestTheOutputHoldsNoToken(t *testing.T) {
	t.Parallel()

	const fakeToken = "fake-token-for-tests"

	var out bytes.Buffer

	err := withoutToken(&out, fakeToken, func(w io.Writer) error {
		if _, err := fmt.Fprint(w, "created "+fakeToken); err != nil {
			return fmt.Errorf("print: %w", err)
		}

		return fmt.Errorf("%w: %s", errSeedFailed, fakeToken)
	})

	want := "seed failed: " + servertext.Removed
	if err == nil || !errors.Is(err, errSeedFailed) || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}

	if want := "created " + servertext.Removed; out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
}
