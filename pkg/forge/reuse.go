package forge

import (
	"crypto/sha256"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// keptForgeLife is the longest time that Open answers one Forge again. An
// installation token lives one hour, and the margin is ten minutes.
const keptForgeLife = 50 * time.Minute

// maxKeptForges is the most Forges that a service keeps, one for each
// connection.
const maxKeptForges = 1000

// reusableForge is a Forge that the service may give to several callers, also
// at the same time. Opener describes the method Stale. A Forge without the
// method serves one Open only.
type reusableForge interface {
	Forge
	Stale() bool
}

// forgeOrigin is everything that a Forge was made from. Open reads each value
// again at each call, so a Forge with another origin is a Forge from before a
// change. It holds the digest of the sealed key and never the key.
type forgeOrigin struct {
	connection   ConnectionRecord
	assignment   Assignment
	kind         Kind
	appID        string
	baseURL      string
	addressInUse string
	hookID       string
	keySetID     string
	keyCreatedAt time.Time
	registration int64
	sealedKey    [sha256.Size]byte
}

// originOf returns the origin of the Forge of rec. The times lose their
// location, so that == compares the instants.
func originOf(rec *ConnectionRecord, a *Assignment, reg *Registration) forgeOrigin {
	o := forgeOrigin{
		connection: *rec, assignment: *a, kind: reg.Kind, appID: reg.AppID, baseURL: reg.BaseURL,
		addressInUse: reg.Digest(), hookID: reg.HookID, keySetID: reg.KeySetID,
		keyCreatedAt: reg.KeyCreatedAt.UTC(), registration: reg.Version, sealedKey: sha256.Sum256(reg.SealedKey),
	}
	o.connection.CreatedAt, o.connection.UpdatedAt = rec.CreatedAt.UTC(), rec.UpdatedAt.UTC()
	o.assignment.CreatedAt, o.assignment.UpdatedAt = a.CreatedAt.UTC(), a.UpdatedAt.UTC()

	return o
}

// keptKey names a connection. The namespace is part of it, so that two
// namespaces never use one entry, whatever the IDs that a store serves.
type keptKey struct {
	namespace  namespace.Name
	connection string
}

func keyOf(rec *ConnectionRecord) keptKey {
	return keptKey{namespace: rec.Namespace, connection: rec.ID}
}

type keptForge struct {
	forge  reusableForge
	from   forgeOrigin
	openAt time.Time
}

// usable reports whether k may serve an Open at now of a connection with the
// origin from. A clock that went back makes the age negative: the age is then
// not known, and k is not usable.
func (k *keptForge) usable(from *forgeOrigin, now time.Time) bool {
	return k.from == *from && k.young(now) && !k.forge.Stale()
}

func (k *keptForge) young(now time.Time) bool {
	age := now.Sub(k.openAt)

	return age >= 0 && age < keptForgeLife
}

// keptForges holds the last Forge of each connection, so that the Opens of one
// connection share its installation tokens. It lives in the memory of one
// server. A Forge that it does not have costs a new one and never a refusal.
type keptForges struct {
	mu           sync.Mutex
	byConnection map[keptKey]*keptForge
}

func newKeptForges() *keptForges {
	return &keptForges{mu: sync.Mutex{}, byConnection: map[keptKey]*keptForge{}}
}

// take returns the Forge of the connection key that was made from from, or
// nil. It drops each Forge that is too old, and the one of key when it is not
// usable.
func (s *keptForges) take(key keptKey, from *forgeOrigin, now time.Time) *keptForge {
	s.mu.Lock()
	defer s.mu.Unlock()

	for other, k := range s.byConnection {
		if !k.young(now) {
			delete(s.byConnection, other)
		}
	}

	k, found := s.byConnection[key]
	if !found {
		return nil
	}

	if !k.usable(from, now) {
		delete(s.byConnection, key)

		return nil
	}

	return k
}

// keep keeps f for the next Opens of key. When another call kept a usable Forge
// since take, keep returns that one and not f, so that parallel Opens share
// one. When the store is full, it drops the oldest Forge. It returns nil for a
// Forge that serves one Open only.
func (s *keptForges) keep(key keptKey, from *forgeOrigin, f Forge, now time.Time) *keptForge {
	r, ok := f.(reusableForge)
	if !ok || nilPointer(f) {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if k, found := s.byConnection[key]; found && k.usable(from, now) {
		return k
	}

	delete(s.byConnection, key)

	for len(s.byConnection) >= maxKeptForges {
		s.dropOldest()
	}

	k := &keptForge{forge: r, from: *from, openAt: now}
	s.byConnection[key] = k

	return k
}

// dropOldest drops the Forge that was made first. The caller holds the lock.
func (s *keptForges) dropOldest() {
	var (
		oldest keptKey
		at     time.Time
		found  bool
	)

	for key, k := range s.byConnection {
		if !found || k.openAt.Before(at) {
			oldest, at, found = key, k.openAt, true
		}
	}

	delete(s.byConnection, oldest)
}

// drop drops the Forge of the connection key.
func (s *keptForges) drop(key keptKey) {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.byConnection, key)
}
