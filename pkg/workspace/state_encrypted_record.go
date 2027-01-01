package workspace

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// encryptionReadTimeout bounds the read of the stored content for one missing bit. A
// caller holds the lease of a phase while it waits.
const encryptionReadTimeout = 10 * time.Second

// FindClientEncryption finds out from the stored content whether the client encrypted
// the current state of the workspace id, and stores the answer, when the row does not
// say it. A restore of a portable backup makes such a row. The read verifies the
// content against its row, and a read that fails stores nothing, so the bit stays
// unknown. A workspace with no state, and a row that has a bit, need no work.
//
// An error that wraps ErrContentUnusable says that the stored content cannot give the
// answer: it is lost or damaged, or no key opens it. A later call can only meet the
// same error. Each other error can go away.
//
// The answer is for the version that this call read. A later claim reads the row of the
// version that is current then, in its own transaction.
func (s *Service) FindClientEncryption(ctx context.Context, id ID, fence namespace.Fence) error {
	sv, found, err := s.currentUnopened(ctx, id)
	if err != nil {
		return fmt.Errorf("find the client encryption of the state of %s: %w", id, err)
	}

	if !found || sv.ClientEncrypted.Known() {
		return nil
	}

	encrypted, err := s.boundedClientEncrypted(ctx, sv)
	if err != nil {
		return err
	}

	sv.ClientEncrypted = NewClientEncrypted(encrypted)

	if err := s.states.RecordClientEncrypted(ctx, sv, fence); err != nil {
		return fmt.Errorf("store the client encryption of %s: %w", sv.ID, err)
	}

	return nil
}

// currentUnopened returns the row of the current state version of id with its outputs
// still sealed, and false for a workspace with no state.
func (s *Service) currentUnopened(ctx context.Context, id ID) (StateVersion, bool, error) {
	var none StateVersion

	sv, err := s.states.CurrentStateVersion(ctx, id)
	if errors.Is(err, ErrNoState) {
		return none, false, nil
	}

	if err != nil {
		return none, false, fmt.Errorf("read the current state version: %w", err)
	}

	return sv, true, nil
}

// boundedClientEncrypted reads the bit from the content of sv with a limit on the time.
// The reader keeps the outputs of the state only, and it has its own limit for them.
func (s *Service) boundedClientEncrypted(ctx context.Context, sv StateVersion) (bool, error) {
	bounded, cancel := context.WithTimeout(ctx, encryptionReadTimeout)
	defer cancel()

	encrypted, err := s.clientEncryptedStreamed(bounded, sv)
	// A read that its context ended can look like cut content, so it proves nothing.
	if err != nil && bounded.Err() == nil && contentUnusable(err) {
		return false, fmt.Errorf("%w: %w", ErrContentUnusable, err)
	}

	return encrypted, err
}

// contentUnusable reports whether err of a read of stored state comes from the content
// and not from the storage, the key service or the database.
func contentUnusable(err error) bool {
	if errors.Is(err, errStorageRead) {
		return false
	}

	for _, lasting := range []error{
		blob.ErrNotFound, ErrSealedContent, ErrStoredContentMismatch, ErrInvalidState, ErrTooLarge,
	} {
		if errors.Is(err, lasting) {
			return true
		}
	}

	return false
}
