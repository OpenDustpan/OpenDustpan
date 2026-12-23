// Package share divides a fixed number of units, for example bytes of memory or
// slots, between owners. One owner gets at most a part of the units, so the others
// can go on. It never waits: a caller that does not fit gets an error at once.
//
// A hold must live until the work ends, and not only until its time limit passes:
// work that still runs after its limit still uses the units.
package share

import (
	"errors"
	"sync"
)

var (
	// ErrFull reports that the free units of the gate are not enough.
	ErrFull = errors.New("no free capacity")
	// ErrOwnerFull reports that the owner holds its part of the units.
	ErrOwnerFull = errors.New("the owner holds its part of the capacity")
	// ErrNoOwner reports a hold for no owner. Such a hold would have no limit of
	// its own.
	ErrNoOwner = errors.New("the hold has no owner")
	// ErrAmount reports a number of units below zero.
	ErrAmount = errors.New("the amount is below zero")
	// ErrReleased reports the growth of a hold that ended.
	ErrReleased = errors.New("the hold ended")
)

// Owner is whom a hold counts for. Two owners are equal only when the same function
// made them from the same text, so work of the server never counts for a person.
type Owner struct {
	kind ownerKind
	name string
}

type ownerKind int

const (
	kindPerson ownerKind = iota + 1
	kindServer
)

// Person returns the owner of the requests of a subject: a person or a service
// account.
func Person(subject string) Owner { return Owner{kind: kindPerson, name: subject} }

// Server returns the owner of work that the server does for no person. work names
// it.
func Server(work string) Owner { return Owner{kind: kindServer, name: work} }

// Gate holds the units. It is safe for concurrent use.
type Gate struct {
	mu     sync.Mutex
	total  int64
	each   int64
	used   int64
	owners map[Owner]*part
}

// part is what one owner holds.
type part struct {
	units int64
	holds int
}

// New returns a gate with total units, of which one owner gets at most each.
//
// The only hold of an owner may be larger than each. So one request that needs
// more than the part of an owner can still run, and the same owner gets no second
// hold before it ends.
func New(total, each int64) *Gate {
	return &Gate{mu: sync.Mutex{}, total: total, each: each, used: 0, owners: map[Owner]*part{}}
}

// Total returns the number of units of the gate.
func (g *Gate) Total() int64 { return g.total }

// Each returns the number of units that one owner gets.
func (g *Gate) Each() int64 { return g.each }

// Used returns the number of units in all holds.
func (g *Gate) Used() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.used
}

// Take gives owner a hold of n units, or ErrFull, ErrOwnerFull, ErrNoOwner or
// ErrAmount.
func (g *Gate) Take(owner Owner, n int64) (*Hold, error) {
	if owner.name == "" {
		return nil, ErrNoOwner
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	p := g.owners[owner]
	if p == nil {
		p = &part{units: 0, holds: 0}
	}

	if err := g.fits(p, n, p.holds == 0); err != nil {
		return nil, err
	}

	g.used += n
	p.units += n
	p.holds++
	g.owners[owner] = p

	return &Hold{gate: g, owner: owner, part: p, units: n, ended: false}, nil
}

// fits checks n more units for p. alone says that p has no hold other than the one
// that asks. The caller has the lock.
func (g *Gate) fits(p *part, n int64, alone bool) error {
	switch {
	case n < 0:
		// It would lower the count and open the gate for the next callers.
		return ErrAmount
	case !alone && n > g.each-p.units:
		return ErrOwnerFull
	case n > g.total-g.used:
		return ErrFull
	}

	return nil
}

// Hold is a number of units that one owner has. It is safe for concurrent use.
type Hold struct {
	gate  *Gate
	owner Owner
	// part is the part of owner. The gate keeps it while the owner has a hold.
	part  *part
	units int64
	ended bool
}

// Grow adds n units to the hold. It changes nothing when it returns an error:
// ErrFull, ErrOwnerFull, ErrAmount or ErrReleased.
func (h *Hold) Grow(n int64) error {
	h.gate.mu.Lock()
	defer h.gate.mu.Unlock()

	if h.ended {
		return ErrReleased
	}

	if err := h.gate.fits(h.part, n, h.part.holds == 1); err != nil {
		return err
	}

	h.add(n)

	return nil
}

// Shrink gives n units of the hold back. It changes nothing when it returns an
// error: ErrAmount for a number that is negative or above the size of the hold, or
// ErrReleased.
func (h *Hold) Shrink(n int64) error {
	h.gate.mu.Lock()
	defer h.gate.mu.Unlock()

	if h.ended {
		return ErrReleased
	}

	if n < 0 || n > h.units {
		return ErrAmount
	}

	h.add(-n)

	return nil
}

// Size returns the number of units of the hold. It is 0 after Release.
func (h *Hold) Size() int64 {
	h.gate.mu.Lock()
	defer h.gate.mu.Unlock()

	return h.units
}

// Release ends the hold. A second call does nothing.
func (h *Hold) Release() {
	h.gate.mu.Lock()
	defer h.gate.mu.Unlock()

	if h.ended {
		return
	}

	h.add(-h.units)
	h.part.holds--

	if h.part.holds == 0 {
		// The map keeps no owner without a hold, so it cannot grow for ever.
		delete(h.gate.owners, h.owner)
	}

	h.ended = true
}

// add changes the size of the hold by n units. The caller has the lock.
func (h *Hold) add(n int64) {
	h.gate.used += n
	h.part.units += n
	h.units += n
}
