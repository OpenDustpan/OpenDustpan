package session

import "fmt"

// Used returns the copy of p that a sign-in carries from the read of the provider to
// the write of the session, with no client secret. The store compares it with the
// provider of now, so a sign-in through an old directory never starts a session after
// a rebind.
func (p ProviderConfig) Used() *ProviderConfig {
	p.SealedSecret = nil

	return &p
}

// CheckCurrent compares p, the provider that a sign-in read, with what the store
// holds for its ID now: the record binding of what identifies the people, which is
// empty when it is lost, the version, and whether the provider is on. It returns
// ErrProviderDisabled for a disabled provider, ErrProviderChanged for another
// version, ErrBindingLost for a lost record, and an error that matches
// ErrIssuerChanged for a record that names another directory, subject attribute or
// issuer. A p with no ID is ErrInvalidProvider.
func (p ProviderConfig) CheckCurrent(binding string, version int64, enabled bool) error {
	used := p.Binding()

	switch {
	case p.ID == "":
		return fmt.Errorf("%w: a sign-in with no stored provider", ErrInvalidProvider)
	case !enabled:
		return fmt.Errorf("%w: %s", ErrProviderDisabled, p.ID)
	case version != p.Version:
		return fmt.Errorf("%w: %s has the version %d, and the sign-in used the version %d", ErrProviderChanged,
			p.ID, version, p.Version)
	case binding == "":
		return fmt.Errorf("%w: restore a backup with the record of stored provider %q", ErrBindingLost, p.ID)
	case !used.matches(binding):
		return used.changed(binding)
	default:
		return nil
	}
}
