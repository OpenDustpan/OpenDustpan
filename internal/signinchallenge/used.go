package signinchallenge

import (
	"container/list"
	"crypto/sha256"
	"sync"
	"time"
)

// MaxUsed is the most used challenges that a Used keeps.
const MaxUsed = 10000

// Used keeps the challenges that an end of a sign-in named, in the memory of
// the process, until each one expires. So one challenge gives one try, and bad
// ends write no database row. Over MaxUsed it forgets the oldest one. A
// forgotten challenge, or a second server, gives one more try. That is
// harmless: a try costs one signature check, and nobody can guess a signature.
//
// Used does not make a sign-in work once. The record of a response that passed
// does that, in the database, for all servers. It is safe for concurrent use.
type Used struct {
	// byDigest holds the element of each digest in order, the oldest first.
	byDigest map[[sha256.Size]byte]*list.Element
	order    list.List
	mu       sync.Mutex
}

// used is one element of Used.order.
type used struct {
	expiresAt time.Time
	digest    [sha256.Size]byte
}

// NewUsed returns an empty Used.
func NewUsed() *Used {
	return &Used{byDigest: map[[sha256.Size]byte]*list.Element{}, order: list.List{}, mu: sync.Mutex{}}
}

// Take uses the challenge of c up at now, in one step. It returns false when an
// earlier call used it up.
func (u *Used) Take(c *Claims, now time.Time) bool {
	digest := sha256.Sum256(c.Challenge[:])

	u.mu.Lock()
	defer u.mu.Unlock()

	if el, ok := u.byDigest[digest]; ok {
		if old, isUsed := el.Value.(used); isUsed && now.Before(old.expiresAt) {
			return false
		}
	}

	// Each start has the same lifetime, so the oldest elements expire first.
	// The cap bounds the memory when they do not. A challenge that is refused
	// removes none.
	for front := u.order.Front(); front != nil; front = u.order.Front() {
		old, ok := front.Value.(used)
		if ok && now.Before(old.expiresAt) && u.order.Len() < MaxUsed {
			break
		}

		delete(u.byDigest, old.digest)
		u.order.Remove(front)
	}

	u.byDigest[digest] = u.order.PushBack(used{expiresAt: c.ExpiresAt, digest: digest})

	return true
}

// GiveBack makes the challenge of c usable again. It is for an end that the
// server did not check, because no place was free.
func (u *Used) GiveBack(c *Claims) {
	digest := sha256.Sum256(c.Challenge[:])

	u.mu.Lock()
	defer u.mu.Unlock()

	if el, ok := u.byDigest[digest]; ok {
		u.order.Remove(el)
		delete(u.byDigest, digest)
	}
}
