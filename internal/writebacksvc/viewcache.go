package writebacksvc

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
)

const (
	// keepViews is the time in which the server answers with a view from memory. An
	// older view leaves the memory at the next lookup.
	keepViews = 5 * time.Minute
	// maxKeptViews is the most views in memory, and maxKeptBytes is the size of the
	// largest one. A larger view is read again each time.
	maxKeptViews = 64
	maxKeptBytes = 256 << 10
)

// viewKey is the digest of all data that a view comes from.
type viewKey [sha256.Size]byte

// viewKeyOf returns the key of the view of j. The base commit and the edits of a
// job never change. The key has them all the same, so a job that a restore of a
// backup replaced never gets the view of the earlier one.
func viewKeyOf(j *job.Job) (viewKey, error) {
	raw, err := json.Marshal([]any{
		j.ID,
		j.Spec.Unit.Namespace().String(),
		j.Spec.Unit.String(),
		j.Spec.Unit.UnitID(),
		j.Spec.Location,
		j.Spec.Edits,
	})
	if err != nil {
		return viewKey{}, fmt.Errorf("%w: the edits have no form in JSON", job.ErrInvalid)
	}

	return sha256.Sum256(raw), nil
}

type keptView struct {
	view View
	at   time.Time
}

// viewCache keeps the last views in memory, so that many reads of one job call
// the Git host one time. It decides nothing about access: the viewer checks the
// caller and writes the audit entry before each lookup.
type viewCache struct {
	mu   sync.Mutex
	kept map[viewKey]keptView
}

func newViewCache() *viewCache {
	return &viewCache{mu: sync.Mutex{}, kept: map[viewKey]keptView{}}
}

func (c *viewCache) get(key viewKey, now time.Time) (View, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.expire(now)

	k, ok := c.kept[key]

	return k.view.clone(), ok
}

func (c *viewCache) put(key viewKey, v View, now time.Time) {
	if v.size() > maxKeptBytes {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.expire(now)

	if _, ok := c.kept[key]; !ok && len(c.kept) >= maxKeptViews {
		c.dropOldest()
	}

	c.kept[key] = keptView{view: v.clone(), at: now}
}

func (c *viewCache) expire(now time.Time) {
	for key, k := range c.kept {
		if now.Sub(k.at) >= keepViews {
			delete(c.kept, key)
		}
	}
}

func (c *viewCache) dropOldest() {
	var (
		oldest viewKey
		at     time.Time
		found  bool
	)

	for key, k := range c.kept {
		if !found || k.at.Before(at) {
			oldest, at, found = key, k.at, true
		}
	}

	delete(c.kept, oldest)
}

// clone returns a copy, so that no caller changes a view in memory.
func (v View) clone() View {
	v.Values = slices.Clone(v.Values)
	for i := range v.Values {
		v.Values[i].Before = bytes.Clone(v.Values[i].Before)
		v.Values[i].After = bytes.Clone(v.Values[i].After)
	}

	return v
}

// size returns the number of the bytes of the texts of v.
func (v View) size() int {
	n := 0

	for i := range v.Values {
		e := &v.Values[i]
		n += len(e.Path) + len(e.Key) + len(e.Before) + len(e.After)
	}

	return n
}
