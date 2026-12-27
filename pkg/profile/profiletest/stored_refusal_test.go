package profiletest_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/secret"
)

const (
	unsealedDoc      = "schemaVersion: 1\nvalues:\n  a: { $secret: hidden }\n"
	foreignSealedDoc = "schemaVersion: 1\nvalues:\n  a: { $sealed: AAAA }\n"
)

// TestRollbackWithNoFinderHidesTheBlock rolls back to a block that reads a stack on a
// server that finds none. Only a caller with profile:read learns that the old document
// has such a block. Each refusal has one entry.
func TestRollbackWithNoFinderHidesTheBlock(t *testing.T) {
	t.Parallel()

	f := newSourceFixture(t)
	old := f.storeRevision(t, unitReadOf(goodUnit, "[a]"), profile.UnitRead{Block: "net", Key: "core", Unit: f.network})
	newest := f.storeRevision(t, importDoc())
	f.build(t, grantsFunc(f.grants), nil)

	for _, tc := range []struct {
		actions []identity.Action
		named   bool
	}{{[]identity.Action{read, write, open}, true}, {[]identity.Action{write, open}, false}} {
		f.grants["author"] = tc.actions
		before := len(f.m.entries[f.ns])

		_, err := f.rollback(t, newest, old)
		if !errors.Is(err, profile.ErrProvider) || strings.Contains(err.Error(), "outputs/") != tc.named {
			t.Errorf("rollback with %v = %v, want ErrProvider with the block = %t", tc.actions, err, tc.named)
		}

		e := lastEntry(t, f.openFixture)
		if n := len(f.m.entries[f.ns]) - before; n != 1 || e.Version != "2" ||
			e.Reason != "refused: the server cannot use a login block of the document" {
			t.Errorf("%d entries, the last with version %q and reason %q", n, e.Version, e.Reason)
		}
	}
}

// TestSaveOfABadSealedValueNamesIt saves a $sealed value of another profile as a caller
// with no profile:read. The answer names the fault and there is no entry, because the
// value is in the text that the caller sent.
func TestSaveOfABadSealedValueNamesIt(t *testing.T) {
	t.Parallel()

	f := newSourceFixture(t)
	f.grants["author"] = []identity.Action{write}
	before := len(f.m.entries[f.ns])

	_, err := saveAs(t, f.openFixture, "author", "app", foreignSealedDoc)
	if !errors.Is(err, profile.ErrInvalid) || !strings.Contains(err.Error(), "$sealed") {
		t.Errorf("save = %v, want ErrInvalid that names $sealed", err)
	}

	if n := len(f.m.entries[f.ns]) - before; n != 0 {
		t.Errorf("new entries = %d, want none", n)
	}
}

// TestRollbackKeepsAFaultOfTheSeal rolls back while the key service is down. That is no
// refusal: the caller gets the fault, and no entry says that the document is refused.
func TestRollbackKeepsAFaultOfTheSeal(t *testing.T) {
	t.Parallel()

	f := newSourceFixture(t)
	old := f.storeRevision(t, unsealedDoc)
	newest := f.storeRevision(t, importDoc())
	f.svc = withSealer(t, f.openFixture, encryptFault{scopedSealer: scopedSealer{}, err: errSealFault})

	before := len(f.m.entries[f.ns])

	_, err := f.rollback(t, newest, old)
	if !errors.Is(err, errSealFault) || errors.Is(err, profile.ErrInvalid) {
		t.Errorf("rollback = %v, want only the fault of the seal", err)
	}

	if n := len(f.m.entries[f.ns]) - before; n != 0 {
		t.Errorf("new entries = %d, want none", n)
	}
}

// decryptFault fails each Decrypt with err.
type decryptFault struct {
	scopedSealer

	err error
}

func (f decryptFault) Decrypt(context.Context, secret.Scope, [][]byte) ([][]byte, error) {
	return nil, f.err
}

// TestKeyFaultIsNoRefusal rolls back to a $sealed value and saves one on a server with
// no key and with another key. The document can be good, so the error is no
// ErrInvalid and no entry says that the server refused the document.
func TestKeyFaultIsNoRefusal(t *testing.T) {
	t.Parallel()

	for _, cause := range []error{secret.ErrKeyNotConfigured, secret.ErrWrapperMismatch} {
		f := newSourceFixture(t)
		old := f.storeRevision(t, foreignSealedDoc)
		newest := f.storeRevision(t, importDoc())
		f.svc = withSealer(t, f.openFixture, decryptFault{
			scopedSealer: scopedSealer{}, err: fmt.Errorf("%w: %w", secret.ErrDecrypt, cause),
		})
		before := len(f.m.entries[f.ns])

		_, rollback := f.rollback(t, newest, old)
		_, save := saveAs(t, f.openFixture, "author", "app", foreignSealedDoc)

		for name, err := range map[string]error{"rollback": rollback, "save": save} {
			if !errors.Is(err, cause) || errors.Is(err, profile.ErrInvalid) {
				t.Errorf("%s = %v, want only the fault %v", name, err, cause)
			}
		}

		if n := len(f.m.entries[f.ns]) - before; n != 0 {
			t.Errorf("new entries = %d, want none", n)
		}
	}
}

// TestRefusedSourceOfASaveNamesTheRevision saves a block whose source the caller cannot
// read. The entry names the revision that the save replaces.
func TestRefusedSourceOfASaveNamesTheRevision(t *testing.T) {
	t.Parallel()

	f := newSourceFixture(t)
	latest := f.storeRevision(t, importDoc())

	if _, err := saveAs(t, f.openFixture, "author", "app", unitReadOf(goodUnit, "[a]")); err == nil {
		t.Fatal("save = nil, want a refusal of the source")
	}

	e := lastEntry(t, f.openFixture)
	if e.Version != strconv.Itoa(latest) || !strings.HasPrefix(e.Reason, "refused: a source") {
		t.Errorf("entry with version %q and reason %q, want revision %d and the source", e.Version, e.Reason, latest)
	}
}
