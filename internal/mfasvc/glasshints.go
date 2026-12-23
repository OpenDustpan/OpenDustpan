package mfasvc

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/turngate"
	"opendustpan.org/opendustpan/pkg/principal"
)

// The numbers of the queues for the break-glass passkeys that the process knows.
const (
	// GlassReload is the time between two loads of the break-glass passkeys.
	GlassReload = time.Minute
	// glassLoadTimeout bounds one load.
	glassLoadTimeout = 30 * time.Second
	// glassWaiting and glassWaitingPerAddress bound the ends in the queue of one
	// passkey. An end over a bound takes the common queue.
	glassWaiting           = 64
	glassWaitingPerAddress = 8
)

// glassHints holds a queue for each break-glass passkey that the process knows,
// by the SHA-256 digest of its credential ID. It is only a hint for the queue:
// the store decides the account, the lane and the result of the sign-in. An old
// or wrong hint gives nobody a right.
type glassHints struct {
	queues map[[sha256.Size]byte]*glassQueue
	// added holds the digests that came during a load, which the load may have
	// missed.
	added map[[sha256.Size]byte]struct{}
	mu    sync.Mutex
	// loading is held for a whole load, so that only one runs at a time.
	loading sync.Mutex
}

// glassQueue is the queue of one passkey. Its one place holds the end until its
// check is done, so in this queue a person who knows one credential ID uses one
// connection of the store and one turn of the break-glass lane. The ends over the
// bound take the common queue, and glassFailures counts the failures outside of the requests.
type glassQueue struct {
	place   *turngate.Gate
	waiting *turngate.Cap
}

// newGlassHints returns the hints of a process that knows no passkey.
func newGlassHints() *glassHints {
	return &glassHints{queues: map[[sha256.Size]byte]*glassQueue{}, added: nil, mu: sync.Mutex{}, loading: sync.Mutex{}}
}

// newGlassQueue returns an empty queue.
func newGlassQueue() *glassQueue {
	return &glassQueue{
		place: turngate.New(1, turngate.NoLimit), waiting: turngate.NewCap(glassWaitingPerAddress, glassWaiting),
	}
}

// queueOf returns the queue of the passkey with the credential ID id, or nil. It
// does the same work for each ID.
func (g *glassHints) queueOf(id []byte) *glassQueue {
	digest := sha256.Sum256(id)

	g.mu.Lock()
	defer g.mu.Unlock()

	return g.queues[digest]
}

// add makes the passkey with the credential ID id known.
func (g *glassHints) add(id []byte) {
	digest := sha256.Sum256(id)

	g.mu.Lock()
	defer g.mu.Unlock()

	if g.added != nil {
		g.added[digest] = struct{}{}
	}

	if g.queues[digest] == nil {
		g.queues[digest] = newGlassQueue()
	}
}

// load replaces the known passkeys with those that read returns. An error of
// read changes nothing. A passkey that stays known keeps its queue, and one that
// add gave during the read stays. A second load waits for the first one.
func (g *glassHints) load(read func() ([][]byte, error)) error {
	g.loading.Lock()
	defer g.loading.Unlock()

	g.mu.Lock()
	g.added = map[[sha256.Size]byte]struct{}{}
	g.mu.Unlock()

	ids, err := read()

	g.mu.Lock()
	defer g.mu.Unlock()

	digests := g.added
	g.added = nil

	if err != nil {
		return err
	}

	for _, id := range ids {
		digests[sha256.Sum256(id)] = struct{}{}
	}

	next := make(map[[sha256.Size]byte]*glassQueue, len(digests))

	for digest := range digests {
		if next[digest] = g.queues[digest]; next[digest] == nil {
			next[digest] = newGlassQueue()
		}
	}

	g.queues = next

	return nil
}

// RunGlassHints loads the break-glass passkeys now and each GlassReload until
// ctx is done. After a failed load the process keeps what it knows and logs the
// error. With no load at all, each sign-in takes the common queue.
func (s *Service) RunGlassHints(ctx context.Context) {
	tick := time.NewTicker(GlassReload)
	defer tick.Stop()

	for {
		if err := s.loadGlassHints(ctx); err != nil && ctx.Err() == nil {
			s.log.ErrorContext(ctx, "the break-glass passkeys cannot be read; the server keeps the ones that it knows",
				slog.String("error", err.Error()))
		}

		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// loadGlassHints reads the passkeys of the break-glass accounts of the
// installation and of each namespace.
func (s *Service) loadGlassHints(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, glassLoadTimeout)
	defer cancel()

	return s.glass.load(func() ([][]byte, error) {
		var ids [][]byte

		q := principal.Query{After: "", Low: "", High: "", Limit: principal.MaxLimit, InstallationOnly: false}

		for {
			people, _, err := s.principals.ListPrincipals(ctx, q, principal.KindPerson, "")
			if err != nil {
				return nil, fmt.Errorf("list the persons: %w", err)
			}

			for i := range people {
				own, err := s.glassIDs(ctx, &people[i])
				if err != nil {
					return nil, err
				}

				ids = append(ids, own...)
			}

			if len(people) < q.Limit {
				return ids, nil
			}

			q.After = people[len(people)-1].Subject
		}
	})
}

// glassIDs returns the credential IDs of the person p, or none when p is not a
// break-glass account.
func (s *Service) glassIDs(ctx context.Context, p *principal.Principal) ([][]byte, error) {
	if !p.BreakGlass {
		return nil, nil
	}

	keys, err := s.store.Passkeys(ctx, p.ID)
	if err != nil {
		return nil, fmt.Errorf("list the passkeys of a break-glass account: %w", err)
	}

	ids := make([][]byte, 0, len(keys))
	for i := range keys {
		ids = append(ids, keys[i].CredentialID)
	}

	return ids, nil
}

// noteGlassPasskey makes a new passkey known at once when its person is a
// break-glass account. When the person cannot be read, the next load does it.
func (s *Service) noteGlassPasskey(ctx context.Context, personID string, credentialID []byte) {
	p, err := s.principals.GetPrincipal(ctx, personID)
	if err != nil {
		s.log.WarnContext(ctx, "the person of a new passkey cannot be read", slog.String("error", err.Error()))

		return
	}

	if p.BreakGlass {
		s.glass.add(credentialID)
	}
}
