package secret_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// countingKeys counts the reads of one key by scope.
type countingKeys struct {
	*memKeys

	gets atomic.Int64
}

func (c *countingKeys) GetKey(ctx context.Context, sc secret.Scope) (secret.WrappedKey, error) {
	c.gets.Add(1)

	return c.memKeys.GetKey(ctx, sc)
}

// greedyKeys is a key store whose batch read returns every key it holds, as a
// faulty adapter would.
type greedyKeys struct{ *memKeys }

func (g greedyKeys) GetKeys(_ context.Context, _ []secret.Scope) ([]secret.WrappedKey, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	out := make([]secret.WrappedKey, 0, len(g.keys))
	for _, k := range g.keys {
		out = append(out, k)
	}

	return out, nil
}

// serviceOver returns a service over the key store keys and the wrapper of f.
func serviceOver(t *testing.T, f fixture, keys secret.KeyStore) *secret.Service {
	t.Helper()

	namespaces, err := namespace.NewService(namespace.Config{Store: oneNamespace{}, Now: nil, Installation: "local"})
	if err != nil {
		t.Fatalf("namespaces: %v", err)
	}

	svc, err := secret.NewService(secret.Config{
		Keys: keys, Wrapper: f.wrapper, Namespaces: namespaces, Now: nil, MaxBatchBytes: 0,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	return svc
}

// sealedState seals plain for scope and version, and returns the bytes.
func sealedState(t *testing.T, f fixture, sc secret.Scope, version, plain string) []byte {
	t.Helper()

	r, err := f.svc.SealState(t.Context(), sc.Namespace, sc.ID, version, strings.NewReader(plain))
	if err != nil {
		t.Fatalf("seal state: %v", err)
	}

	sealed, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read sealed state: %v", err)
	}

	return sealed
}

// newKeyMap returns an empty key store in memory.
func newKeyMap() *memKeys {
	return &memKeys{keys: map[secret.Scope]secret.WrappedKey{}, mu: sync.Mutex{}}
}

// TestStateKeysOpenWithoutKeyReads proves that the opener of a key load opens
// the state of each scope it loaded, and that no open reads a key on its own.
func TestStateKeysOpenWithoutKeyReads(t *testing.T) {
	t.Parallel()

	keys := &countingKeys{memKeys: newKeyMap(), gets: atomic.Int64{}}
	f := newFixture(t, "kek-1", keys.memKeys)
	first, second := scope(t, "ws-1"), scope(t, "ws-2")
	sealedFirst := sealedState(t, f, first, "sv-1", "state one")
	sealedSecond := sealedState(t, f, second, "sv-2", "state two")

	counted := serviceOver(t, f, keys)

	page, err := counted.LoadStateKeys(t.Context(), []secret.Scope{first, second})
	if err != nil {
		t.Fatalf("load state keys: %v", err)
	}

	for _, tc := range []struct {
		sc      secret.Scope
		version string
		sealed  []byte
		want    string
	}{
		{first, "sv-1", sealedFirst, "state one"},
		{second, "sv-2", sealedSecond, "state two"},
	} {
		opened, openErr := page(t.Context(), tc.sc.Namespace, tc.sc.ID, tc.version, bytes.NewReader(tc.sealed))
		if openErr != nil {
			t.Fatalf("open %s: %v", tc.sc, openErr)
		}

		got, readErr := io.ReadAll(opened)

		if closeErr := opened.Close(); closeErr != nil || readErr != nil || string(got) != tc.want {
			t.Fatalf("open %s = %q, read %v, close %v; want %q", tc.sc, got, readErr, closeErr, tc.want)
		}
	}

	if reads := keys.gets.Load(); reads != 0 {
		t.Errorf("the opens read %d keys on their own, want 0", reads)
	}
}

// TestStateKeysRefuseHostileOpens sends hostile input to the opener: a scope
// that the load did not name, the bytes of another version, and an empty
// version. Each fails closed and opens no content.
func TestStateKeysRefuseHostileOpens(t *testing.T) {
	t.Parallel()

	f := newFixture(t, "kek-1", nil)
	first, second := scope(t, "ws-1"), scope(t, "ws-2")
	sealedFirst := sealedState(t, f, first, "sv-1", "state one")
	_ = sealedState(t, f, second, "sv-2", "state two")

	page, err := f.svc.LoadStateKeys(t.Context(), []secret.Scope{first})
	if err != nil {
		t.Fatalf("load state keys: %v", err)
	}

	_, notLoaded := page(t.Context(), second.Namespace, second.ID, "sv-2", bytes.NewReader(sealedFirst))
	if !errors.Is(notLoaded, secret.ErrDecrypt) {
		t.Errorf("open of a scope that the load did not name: err = %v, want ErrDecrypt", notLoaded)
	}

	opened, openErr := page(t.Context(), first.Namespace, first.ID, "sv-other", bytes.NewReader(sealedFirst))
	if openErr == nil {
		got, readErr := io.ReadAll(opened)
		closeErr := opened.Close()

		if readErr == nil || closeErr != nil || bytes.Contains(got, []byte("state one")) {
			t.Errorf("bytes of another version opened: %q, read %v, close %v", got, readErr, closeErr)
		}
	}

	_, emptyErr := page(t.Context(), first.Namespace, first.ID, "", bytes.NewReader(sealedFirst))
	if !errors.Is(emptyErr, secret.ErrInvalidBinding) {
		t.Errorf("open with an empty version: err = %v, want ErrInvalidBinding", emptyErr)
	}
}

// TestStateKeysDropAKeyThatWasNotAsked proves the load keeps no key of a scope
// that the caller did not name, whatever the store returns: the open of that
// scope fails as for a scope with no key.
func TestStateKeysDropAKeyThatWasNotAsked(t *testing.T) {
	t.Parallel()

	keys := newKeyMap()
	f := newFixture(t, "kek-1", keys)
	asked, other := scope(t, "ws-1"), scope(t, "ws-2")
	_ = sealedState(t, f, asked, "sv-1", "state one")
	sealedOther := sealedState(t, f, other, "sv-2", "state two")

	page, err := serviceOver(t, f, greedyKeys{keys}).LoadStateKeys(t.Context(), []secret.Scope{asked})
	if err != nil {
		t.Fatalf("load state keys: %v", err)
	}

	_, openErr := page(t.Context(), other.Namespace, other.ID, "sv-2", bytes.NewReader(sealedOther))
	if !errors.Is(openErr, secret.ErrDecrypt) {
		t.Errorf("open of a scope that was not asked: err = %v, want ErrDecrypt", openErr)
	}
}
