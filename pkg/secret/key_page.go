package secret

import (
	"context"
	"fmt"
	"io"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// keyPage holds the stored data keys of many scopes, read with one statement.
type keyPage struct {
	svc    *Service
	stored map[Scope]WrappedKey
}

// LoadStateKeys reads the stored keys of the scopes with one read of the key
// store, and returns the function that opens state with them. It never creates a key. The function
// opens a stream sealed by SealState as Service.OpenState does. A scope that has no key is not an error here: OpenState
// on that
// scope fails as OpenState of the Service does, with ErrDecrypt.
func (s *Service) LoadStateKeys(
	ctx context.Context,
	scopes []Scope,
) (func(ctx context.Context, ns namespace.Name, workspaceID, versionID string, r io.Reader) (io.ReadCloser, error), error) {
	keys, err := s.keys.GetKeys(ctx, scopes)
	if err != nil {
		return nil, fmt.Errorf("get keys: %w", err)
	}

	wanted := make(map[Scope]struct{}, len(scopes))
	for _, scope := range scopes {
		wanted[scope] = struct{}{}
	}

	stored := make(map[Scope]WrappedKey, len(keys))

	for _, key := range keys {
		// Defense in depth: the store returns only the scopes that the
		// caller named; this check stays so that a faulty adapter cannot
		// give a key to a scope that did not ask for it.
		if _, ok := wanted[key.Scope]; ok {
			stored[key.Scope] = key
		}
	}

	return (&keyPage{svc: s, stored: stored}).OpenState, nil
}

// OpenState implements StateKeys.
func (p *keyPage) OpenState(
	ctx context.Context, ns namespace.Name, workspaceID, versionID string, r io.Reader,
) (io.ReadCloser, error) {
	scope, err := NewScope(ns, workspaceID)
	if err != nil {
		return nil, err
	}

	binding, err := bindingOf(versionID)
	if err != nil {
		return nil, err
	}

	if bindErr := checkBinding(binding); bindErr != nil {
		return nil, bindErr
	}

	stored, ok := p.stored[scope]
	readErr := error(nil)

	if !ok {
		readErr = ErrKeyNotFound
	}

	dek, err := p.svc.unwrapRead(ctx, scope, stored, readErr, false)
	if err != nil {
		return nil, err
	}

	return openStreamWith(dek, scope, binding, r, false), nil
}
