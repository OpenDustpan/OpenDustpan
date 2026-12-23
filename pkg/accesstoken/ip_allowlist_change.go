package accesstoken

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
)

// listTarget names the token whose IP allowlist a change sets, and the scope
// of the caller.
type listTarget struct {
	scope Scope
	id    string
}

// SetOwnIPAllowlist replaces the IP allowlist of the own personal token id of
// caller with the parsed items, and returns the token with its new list. Only
// the maker sets the list of a personal token: a token of another person
// answers ErrNotFound. A list with no item is refused with
// ipallow.ErrInvalidList (use ClearOwnIPAllowlist), as are a bad item, more
// than ipallow.MaxEntries items and a list over ipallow.MaxListBytes. A
// request made with the token id itself may only narrow its list
// (ErrListWidening). The change asks for no fresh step and no sign-in, as a
// revoke does. e is the audit entry of the caller; the store writes it in the
// transaction of the change.
func (s *Service) SetOwnIPAllowlist(
	ctx context.Context, caller identity.Principal, e audit.Entry, id string, items []string,
) (Token, error) {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return Token{}, err
	}

	return s.setIPAllowlist(ctx, caller, e, listTarget{scope: ScopeOwn, id: id}, items)
}

// SetServiceIPAllowlist is SetOwnIPAllowlist for a service token or a token of
// a trust rule. The caller needs principal:manage-tokens on the principal of
// the token; a personal token answers ErrWrongKind.
func (s *Service) SetServiceIPAllowlist(
	ctx context.Context, caller identity.Principal, e audit.Entry, id string, items []string,
) (Token, error) {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return Token{}, err
	}

	return s.setIPAllowlist(ctx, caller, e, listTarget{scope: ScopeService, id: id}, items)
}

// ClearOwnIPAllowlist removes the IP allowlist of the own personal token id of
// caller, with the checks of SetOwnIPAllowlist. A clear of a stored list is a
// widening, so a request made with the token id itself is refused with
// ErrListWidening when the token has a list.
func (s *Service) ClearOwnIPAllowlist(
	ctx context.Context, caller identity.Principal, e audit.Entry, id string,
) (Token, error) {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return Token{}, err
	}

	return s.clearIPAllowlist(ctx, caller, e, listTarget{scope: ScopeOwn, id: id})
}

// ClearServiceIPAllowlist is ClearOwnIPAllowlist for a service token or a
// token of a trust rule, with the checks of SetServiceIPAllowlist.
func (s *Service) ClearServiceIPAllowlist(
	ctx context.Context, caller identity.Principal, e audit.Entry, id string,
) (Token, error) {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return Token{}, err
	}

	return s.clearIPAllowlist(ctx, caller, e, listTarget{scope: ScopeService, id: id})
}

// setIPAllowlist parses items and writes the list of the token of target.
func (s *Service) setIPAllowlist(
	ctx context.Context, caller identity.Principal, e audit.Entry, target listTarget, items []string,
) (Token, error) {
	id := target.id

	if len(items) == 0 {
		return Token{}, fmt.Errorf("set the IP allowlist of access token %q: %w: no addresses, "+
			"delete the list to remove it", id, ipallow.ErrInvalidList)
	}

	list, err := ipallow.ParseList(items)
	if err != nil {
		return Token{}, fmt.Errorf("set the IP allowlist of access token %q: %w", id, err)
	}

	// Defense in depth: the grammar of ParseList keeps a list of
	// ipallow.MaxEntries entries under the limit, and the store and the
	// restore check the size too. This check stays so that a change of the
	// grammar cannot store a longer list.
	if size := len(list.Encode()); size > ipallow.MaxListBytes {
		return Token{}, fmt.Errorf("set the IP allowlist of access token %q: %w: the list holds %d bytes, "+
			"the limit is %d", id, ipallow.ErrInvalidList, size, ipallow.MaxListBytes)
	}

	t, err := s.changeIPAllowlist(ctx, caller, e, target, list)
	if err != nil {
		return Token{}, fmt.Errorf("set the IP allowlist of access token %q: %w", id, err)
	}

	return t, nil
}

// clearIPAllowlist removes the list of the token of target.
func (s *Service) clearIPAllowlist(
	ctx context.Context, caller identity.Principal, e audit.Entry, target listTarget,
) (Token, error) {
	t, err := s.changeIPAllowlist(ctx, caller, e, target, ipallow.List{})
	if err != nil {
		return Token{}, fmt.Errorf("remove the IP allowlist of access token %q: %w", target.id, err)
	}

	return t, nil
}

// changeIPAllowlist checks caller for the token of target, checks the guard
// of a request made with the token itself, and writes list. The zero List
// removes the list.
func (s *Service) changeIPAllowlist(
	ctx context.Context, caller identity.Principal, e audit.Entry, target listTarget, list ipallow.List,
) (Token, error) {
	scope := target.scope

	t, err := s.store.GetToken(ctx, target.id)
	if err != nil {
		return Token{}, s.ownerFirst(ctx, caller, scope, err)
	}

	// The owner check runs before any answer about the kind, so an own route
	// tells a person nothing about the row of another person.
	if scope == ScopeOwn {
		if ownerErr := s.checkOwner(ctx, caller, t.PrincipalID); ownerErr != nil {
			return Token{}, ownerErr
		}
	}

	// Defense in depth: the store decode and the store write refuse an
	// unknown kind too. This check stays so that a store adapter that skips
	// them never lets a change act on a row of an unknown kind.
	if !t.Kind.Valid() {
		return Token{}, fmt.Errorf("%w: %q", ErrUnknownKind, string(t.Kind))
	}

	if err := s.authorizeListChange(ctx, caller, scope, t); err != nil {
		return Token{}, err
	}

	narrowOnly := caller.TokenID != "" && caller.TokenID == t.ID

	// Defense in depth: the store compares the lists in the write
	// transaction too. This check stays so that a store adapter that skips
	// the flag never lets a request widen the list of its own token.
	if narrowOnly && widens(t.IPAllowlist(), list) {
		return Token{}, ErrListWidening
	}

	entry := change(e, s.Now(), TokenRef(t.PrincipalID, t.ID))
	if err := s.store.SetTokenIPAllowlist(ctx, t.ID, list, narrowOnly, entry); err != nil {
		return Token{}, err
	}

	return t.WithIPAllowlist(list), nil
}

// authorizeListChange checks that caller can change the list of the token t
// in scope. It is the check of a revoke, except for ScopePersonal: a holder
// of server:manage-tokens can revoke the personal token of another person,
// but only its maker sets its list.
func (s *Service) authorizeListChange(ctx context.Context, caller identity.Principal, scope Scope, t Token) error {
	// Defense in depth: no exported method takes ScopePersonal. This check
	// stays so that a new caller of changeIPAllowlist cannot let a holder of
	// server:manage-tokens set the list of a personal token of another person.
	if scope == ScopePersonal {
		return fmt.Errorf("%w: only the maker of a personal token sets its IP allowlist, "+
			"through /api/dustpan/v1/me/tokens/{id}/ip-allowlist", identity.ErrDenied)
	}

	return s.authorizeRevoke(ctx, caller, scope, t)
}

// widens reports whether next admits an address that stored refuses. A token
// with no list admits every address, so no next widens it. A clear of a
// stored list, and a list that stored does not cover, widen it.
func widens(stored, next ipallow.List) bool {
	if stored.IsEmpty() {
		return false
	}

	if next.IsEmpty() {
		return true
	}

	return !stored.Covers(next)
}
