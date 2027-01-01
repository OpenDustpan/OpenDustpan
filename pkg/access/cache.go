package access

import (
	"context"
	"slices"
	"sync"

	"opendustpan.org/opendustpan/pkg/gate"
)

// requestCache keeps what the decisions of one request read: the subjects
// of each caller and the custom roles. It lives as long as the context of
// the request, never longer, so a change takes effect on the next request.
type requestCache struct {
	subjects map[string][]Subject
	roles    map[string]Role
	units    map[string]string
	// reach is the value of the setting that decides whether a grant on the
	// installation reaches each namespace. It is nil until a decision reads it.
	reach *bool
	mu    sync.Mutex
}

// requestCacheKey is the context key of the request cache.
type requestCacheKey struct{}

// WithRequestCache returns a context that keeps the reads of the decisions
// made with it: the subjects of a caller are read once, and each custom
// role is read once. The access checks ask one time whether a limit exists. The
// HTTP adapter calls it once for each request. A context without it reads on
// each decision.
func WithRequestCache(ctx context.Context) context.Context {
	ctx = gate.WithLimitMemo(ctx)

	return context.WithValue(ctx, requestCacheKey{}, &requestCache{
		subjects: map[string][]Subject{},
		roles:    map[string]Role{},
		units:    map[string]string{},
		reach:    nil,
		mu:       sync.Mutex{},
	})
}

// WithoutRequestCache returns a context that keeps no reads, under a
// context that may keep them: a check after a write reads the current state,
// not the state that the request read before the write.
func WithoutRequestCache(ctx context.Context) context.Context {
	return context.WithValue(gate.WithoutLimitMemo(ctx), requestCacheKey{}, (*requestCache)(nil))
}

// currentCallersKey is the context key of WithCurrentCallers.
type currentCallersKey struct{}

// WithCurrentCallers returns a context for a check that decides whether a
// value leaves the server. The decisions made with it use nothing that the request
// read before, and they give nothing to a principal that is disabled now. The
// subject of starter counts only for the principal with the ID of starter, so
// a new principal with the same subject gets nothing. An empty starter compares
// no ID: use it when the caller does not know the ID. The decisions share
// their own reads, so one check reads the subjects of each caller once.
func WithCurrentCallers(ctx context.Context, starter Maker) context.Context {
	return WithRequestCache(context.WithValue(ctx, currentCallersKey{}, starter))
}

// currentCallersOf returns the starter of WithCurrentCallers, and false for a
// context without it.
func currentCallersOf(ctx context.Context) (Maker, bool) {
	starter, ok := ctx.Value(currentCallersKey{}).(Maker)

	return starter, ok
}

// ForgetRequestCache drops the reads that the request cache of ctx keeps, so the
// next decision reads the current state. The server calls it when the body of a
// request ends: the reads before a slow body can be old. It does nothing for a
// context with no cache.
func ForgetRequestCache(ctx context.Context) {
	gate.ForgetLimitMemo(ctx)

	c := cacheOf(ctx)
	if c == nil {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	clear(c.subjects)
	clear(c.roles)
	clear(c.units)
	c.reach = nil
}

// cacheOf returns the request cache of ctx, or nil when ctx has none. Each
// method of a nil cache keeps nothing and finds nothing.
func cacheOf(ctx context.Context) *requestCache {
	c, ok := ctx.Value(requestCacheKey{}).(*requestCache)
	if !ok {
		return nil
	}

	return c
}

func (c *requestCache) subjectsOf(subject string) ([]Subject, bool) {
	if c == nil {
		return nil, false
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	s, ok := c.subjects[subject]

	return slices.Clone(s), ok
}

func (c *requestCache) keepSubjects(subject string, subjects []Subject) {
	if c == nil {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.subjects[subject] = slices.Clone(subjects)
}

func (c *requestCache) role(id string) (Role, bool) {
	if c == nil {
		return Role{}, false //nolint:exhaustruct_v5 // The zero role answers no role.
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	r, ok := c.roles[id]

	return r, ok
}

func (c *requestCache) keepRole(r Role) {
	if c == nil {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.roles[r.ID] = r
}

// reachValue returns the kept value of the reach setting, and nil when the
// cache has not read it.
func (c *requestCache) reachValue() *bool {
	if c == nil {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	return c.reach
}

func (c *requestCache) keepReach(value bool) {
	if c == nil {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.reach = &value
}

// unitID returns the stable ID of the unit with the wire form ref, "" for a
// unit that does not exist, and false when the cache has not read it.
func (c *requestCache) unitID(ref string) (string, bool) {
	if c == nil {
		return "", false
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	id, ok := c.units[ref]

	return id, ok
}

func (c *requestCache) keepUnitID(ref, id string) {
	if c == nil {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.units[ref] = id
}
