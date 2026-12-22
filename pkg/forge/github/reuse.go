package github

import (
	"context"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/forge"
)

// ownerRecheck is the shortest time between two reads of the owner of the
// installation that a repository of another owner causes.
const ownerRecheck = time.Minute

// Stale reports that no more callers may get f. It is true after GitHub
// refused the key or a token of f, after it reported that the installation was
// removed or suspended, and after a Check. A caller that has f can still use it.
func (f *gitHub) Stale() bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.stale
}

func (f *gitHub) markStale() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.stale = true
}

// turn is a signed call that runs now. The other callers that need its answer
// wait for done. They read the other fields only after done is closed.
type turn struct {
	done  chan struct{}
	value string
	err   error
	// left is true when the caller of the turn stopped before GitHub gave an
	// answer, for example because its context ended. That error is its own.
	left bool
}

// shared returns the value that kept finds, or else the answer of ask. Of all
// the callers with one key, one runs ask and the others wait for its answer,
// also when it is an error: a GitHub that does not answer must not hold the
// callers one after the other. When the caller that runs ask leaves, one of the
// others takes over and the rest still wait. ask keeps the value that kept
// finds.
func (f *gitHub) shared(
	ctx context.Context, key string, kept func() (string, bool), ask func() (string, error),
) (string, error) {
	for {
		if value, found := kept(); found {
			return value, nil
		}

		t, mine := f.join(key)
		if mine {
			return f.lead(ctx, key, t, kept, ask)
		}

		select {
		case <-t.done:
		case <-ctx.Done():
			return "", networkError(ctx.Err())
		}

		if !t.left {
			return t.value, t.err
		}
	}
}

// join returns the turn of key, and whether the caller must run it.
func (f *gitHub) join(key string) (*turn, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if t, busy := f.turns[key]; busy {
		return t, false
	}

	t := &turn{done: make(chan struct{}), value: "", err: nil, left: true}
	f.turns[key] = t

	return t, true
}

// lead runs the turn t of key and ends it, also when ask panics.
func (f *gitHub) lead(
	ctx context.Context, key string, t *turn, kept func() (string, bool), ask func() (string, error),
) (string, error) {
	defer func() {
		f.mu.Lock()
		delete(f.turns, key)
		f.mu.Unlock()
		close(t.done)
	}()

	// Another turn may have ended after the caller looked.
	if value, found := kept(); found {
		t.value, t.left = value, false

		return value, nil
	}

	t.value, t.err = ask()
	t.left = t.err != nil && ctx.Err() != nil

	return t.value, t.err
}

// keptOwner returns the login of the account of the installation, and whether
// the adapter read it.
func (f *gitHub) keptOwner() (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.owner, f.owner != ""
}

// requireAccount returns forge.ErrNotFound unless r is in the account of the
// installation.
//
// Defense in depth: the token request names the repository, and GitHub refuses
// a repository that the installation cannot see. This check stays so that a
// connection never asks for a token for a repository of another account, whose
// name may equal the name of a repository of the installation, also when the
// app is installed there. It does not rely on GitHub or on the caller.
func (f *gitHub) requireAccount(ctx context.Context, r repoName) error {
	owner, err := f.installationOwner(ctx)
	if err != nil {
		return err
	}

	// The account can have a new name since the adapter read it.
	if !strings.EqualFold(owner, r.owner) && f.dropOldOwner() {
		if owner, err = f.installationOwner(ctx); err != nil {
			return err
		}
	}

	if !strings.EqualFold(owner, r.owner) {
		return fmt.Errorf("%w: the repository is not in the account of the installation", forge.ErrNotFound)
	}

	return nil
}

// dropOldOwner forgets the owner when the adapter read it ownerRecheck ago or
// earlier, and reports whether it did. The limit keeps a caller that asks for
// repositories of other accounts from signing a call each time.
func (f *gitHub) dropOldOwner() bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.o.now().Sub(f.ownerAt) < ownerRecheck {
		return false
	}

	f.owner = ""

	return true
}
