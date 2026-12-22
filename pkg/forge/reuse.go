package forge

import (
	"crypto/sha256"
	"maps"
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

// purgeEvery is the time between two purges of the kept Forges.
const purgeEvery = time.Minute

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
//
// A Forge holds the parsed key of the app and its tokens, so it must not stay
// when no caller comes. Two layers remove it. The service drops the Forges of
// each thing that it changes. The purge drops each Forge at the end of its
// life: another server can make the change, and an Open that started before a
// change can keep its Forge after it.
type keptForges struct {
	now func() time.Time
	// after runs f once, after d. It is time.AfterFunc outside a test: a
	// waiting timer is no goroutine, so the service needs no stop.
	after func(d time.Duration, f func())

	mu           sync.Mutex
	byConnection map[keptKey]*keptForge
	// waiting is true while a timer for the next purge runs.
	waiting bool
}

func newKeptForges(now func() time.Time) *keptForges {
	return &keptForges{
		now: now, after: func(d time.Duration, f func()) { time.AfterFunc(d, f) },
		mu: sync.Mutex{}, byConnection: map[keptKey]*keptForge{}, waiting: false,
	}
}

// purge drops each Forge that no Open may get because of its age or because it
// is stale.
func (s *keptForges) purge() {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	maps.DeleteFunc(s.byConnection, func(_ keptKey, k *keptForge) bool { return !k.young(now) || k.forge.Stale() })

	s.waiting = false
	s.planPurge()
}

// planPurge starts the timer of the next purge, unless it runs or there is no
// Forge. The caller holds the lock.
func (s *keptForges) planPurge() {
	if s.waiting || len(s.byConnection) == 0 {
		return
	}

	s.waiting = true
	s.after(purgeEvery, s.purge)
}

// take returns the Forge of the connection key that was made from from, or
// nil. It drops the Forge of key when it is not usable.
func (s *keptForges) take(key keptKey, from *forgeOrigin, now time.Time) *keptForge {
	s.mu.Lock()
	defer s.mu.Unlock()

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
	s.planPurge()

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

// dropFrom drops each Forge whose origin matches.
func (s *keptForges) dropFrom(matches func(from *forgeOrigin) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	maps.DeleteFunc(s.byConnection, func(_ keptKey, k *keptForge) bool { return matches(&k.from) })
}

// dropKind drops the Forges of the app of kind.
func (s *keptForges) dropKind(kind Kind) {
	s.dropFrom(func(from *forgeOrigin) bool { return from.kind == kind })
}

// dropInstallation drops the Forges of the installation id.
func (s *keptForges) dropInstallation(id string) {
	s.dropFrom(func(from *forgeOrigin) bool { return from.assignment.InstallationID == id })
}

// dropNamespace drops the Forges of the connections of ns.
func (s *keptForges) dropNamespace(ns namespace.Name) {
	s.dropFrom(func(from *forgeOrigin) bool { return from.connection.Namespace == ns })
}
