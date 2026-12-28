package sessionkeytest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/session"
)

// ErrStoreDown is the error of a MemKeyStore method that a case made fail.
var ErrStoreDown = errors.New("session key store is down")

// MemKeyStore is a session.KeyStore in memory, for the tests of the ring. It
// keeps the rules of the port, so the conformance suite runs over it too. A
// case can make a method fail, empty the store as a restore does, and read
// the entries and the count of lists.
type MemKeyStore struct {
	mu         sync.Mutex
	keys       []session.WrappedKey
	entries    []audit.Entry
	lists      int
	failList   bool
	failRetire bool
	// inMode is true while the installation is in maintenance mode, which
	// refuses each write.
	inMode bool
}

// NewMemKeyStore returns an empty store.
func NewMemKeyStore() *MemKeyStore {
	return &MemKeyStore{
		mu: sync.Mutex{}, keys: nil, entries: nil, lists: 0, failList: false, failRetire: false, inMode: false,
	}
}

// AddKey implements session.KeyStore.
func (s *MemKeyStore) AddKey(_ context.Context, k session.WrappedKey, e audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.writable(); err != nil {
		return err
	}

	return s.addLocked(k, e)
}

// AddFirstKey implements session.KeyStore.
func (s *MemKeyStore) AddFirstKey(_ context.Context, k session.WrappedKey, e audit.Entry) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := validAdd(k, e); err != nil {
		return false, err
	}

	if err := s.writable(); err != nil {
		return false, err
	}

	if len(s.openSorted()) > 0 {
		return false, nil
	}

	if err := s.addLocked(k, e); err != nil {
		return false, err
	}

	return true, nil
}

// validAdd returns the error of a version or an entry that fails validation.
func validAdd(k session.WrappedKey, e audit.Entry) error {
	if err := k.Validate(); err != nil {
		return err
	}

	if err := e.Validate(); err != nil {
		return fmt.Errorf("%w: %w", audit.ErrInvalidEntry, err)
	}

	return nil
}

// ListKeys implements session.KeyStore.
func (s *MemKeyStore) ListKeys(_ context.Context) ([]session.WrappedKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.lists++

	if s.failList {
		return nil, ErrStoreDown
	}

	open := s.openSorted()
	out := make([]session.WrappedKey, 0, len(open))

	for _, i := range open {
		k := s.keys[i]
		k.Ciphertext = slices.Clone(k.Ciphertext)
		out = append(out, k)
	}

	return out, nil
}

// RetireKeys implements session.KeyStore.
func (s *MemKeyStore) RetireKeys(_ context.Context, ids []string, at time.Time, e audit.Entry) error {
	if len(ids) == 0 || at.IsZero() {
		return fmt.Errorf("%w: a retire needs key IDs and a time", session.ErrInvalid)
	}

	if err := e.Validate(); err != nil {
		return fmt.Errorf("%w: %w", audit.ErrInvalidEntry, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.retirable(); err != nil {
		return err
	}

	open := s.openSorted()

	var idx []int

	for _, id := range ids {
		if err := session.ValidKeyID(id); err != nil {
			return err
		}

		i := slices.IndexFunc(s.keys, func(w session.WrappedKey) bool { return w.ID == id })

		switch {
		case i < 0:
			return fmt.Errorf("%w: %s", session.ErrKeyNotFound, id)
		case !s.keys[i].RetiredAt.IsZero():
			return fmt.Errorf("%w: %s", session.ErrKeyRetired, id)
		case len(open) > 0 && open[0] == i:
			return fmt.Errorf("%w: the newest session key cannot retire", session.ErrInvalid)
		}

		idx = append(idx, i)
	}

	for _, i := range idx {
		s.keys[i].RetiredAt = at
	}

	s.setSealsUntil()
	s.entries = append(s.entries, e)

	return nil
}

// SetMaintenance makes each write fail with maintenance.ErrInMaintenance, as
// maintenance mode does, or ends that.
func (s *MemKeyStore) SetMaintenance(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.inMode = on
}

// Entries returns the entries that the store appended, in order.
func (s *MemKeyStore) Entries() []audit.Entry {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.entries)
}

// Lists returns the count of calls of ListKeys.
func (s *MemKeyStore) Lists() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.lists
}

// SetFailList makes ListKeys fail with ErrStoreDown while fail is true.
func (s *MemKeyStore) SetFailList(fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.failList = fail
}

// SetFailRetire makes RetireKeys fail with ErrStoreDown while fail is true.
func (s *MemKeyStore) SetFailRetire(fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.failRetire = fail
}

// Empty removes each version, as a restore does.
func (s *MemKeyStore) Empty() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.keys = nil
}

// Put stores k with no check, so a case can store a hostile row.
func (s *MemKeyStore) Put(k session.WrappedKey) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.keys = append(s.keys, k)
}

// Raw returns each stored version, retired ones too, in the order of the
// adds.
func (s *MemKeyStore) Raw() []session.WrappedKey {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.keys)
}

// setSealsUntil sets SealsUntil of each version that is not retired to the
// earliest SealsFrom of a newer one, and clears it for the newest. The
// caller holds s.mu.
func (s *MemKeyStore) setSealsUntil() {
	open := s.openSorted()

	var until time.Time

	for n, i := range open {
		if n == 0 {
			s.keys[i].SealsUntil = time.Time{}
			until = s.keys[i].SealsFrom

			continue
		}

		s.keys[i].SealsUntil = until
		if s.keys[i].SealsFrom.Before(until) {
			until = s.keys[i].SealsFrom
		}
	}
}

// openSorted returns the indexes of the versions that are not retired,
// newest first. The caller holds s.mu.
func (s *MemKeyStore) openSorted() []int {
	var out []int

	for i := range s.keys {
		if s.keys[i].RetiredAt.IsZero() {
			out = append(out, i)
		}
	}

	slices.SortFunc(out, func(a, b int) int {
		ks := []session.WrappedKey{s.keys[a], s.keys[b]}
		session.SortKeys(ks)

		if ks[0].ID == s.keys[a].ID {
			return -1
		}

		return 1
	})

	return out
}

// retirable returns the refusal of a retire: ErrStoreDown after SetFailRetire,
// or the one of maintenance mode. The caller holds s.mu.
func (s *MemKeyStore) retirable() error {
	if s.failRetire {
		return ErrStoreDown
	}

	return s.writable()
}

// writable returns the refusal of a write in maintenance mode. The caller holds
// s.mu.
func (s *MemKeyStore) writable() error {
	if s.inMode {
		return fmt.Errorf("transaction: %w", maintenance.ErrInMaintenance)
	}

	return nil
}

// addLocked adds k and e. The caller holds the mutex of s.
func (s *MemKeyStore) addLocked(k session.WrappedKey, e audit.Entry) error {
	if err := validAdd(k, e); err != nil {
		return err
	}

	if slices.ContainsFunc(s.keys, func(w session.WrappedKey) bool { return w.ID == k.ID }) {
		return fmt.Errorf("%w: session key %s", session.ErrAlreadyExists, k.ID)
	}

	k.Ciphertext = slices.Clone(k.Ciphertext)
	s.keys = append(s.keys, k)
	s.setSealsUntil()
	s.entries = append(s.entries, e)

	return nil
}
