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

// turn makes the callers that need the same signed call run one after the
// other, so that the second caller can use the answer of the first. key names
// what the call gets. The caller runs the returned function after it kept the
// answer.
//
// A caller waits for one other caller at most. When that one failed, the
// callers that waited go on together: a GitHub that does not answer must not
// hold them one after the other.
func (f *gitHub) turn(ctx context.Context, key string) (func(), error) {
	f.mu.Lock()

	running, busy := f.turns[key]
	if !busy {
		mine := make(chan struct{})
		f.turns[key] = mine
		f.mu.Unlock()

		return func() {
			f.mu.Lock()
			delete(f.turns, key)
			f.mu.Unlock()
			close(mine)
		}, nil
	}

	f.mu.Unlock()

	select {
	case <-running:
		return func() {}, nil
	case <-ctx.Done():
		return nil, networkError(ctx.Err())
	}
}

// keptOwner returns the login of the account of the installation, or an empty
// text when the adapter did not read it.
func (f *gitHub) keptOwner() string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.owner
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
