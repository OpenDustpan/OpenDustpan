// Package denylimit bounds how many audit entries repeated denials write. A
// denial storm from one principal must not fill the audit log, and it must
// not cost unbounded memory.
//
// The rule: for each key, the first denial of a window writes an entry. Each
// later denial in the same window is counted and writes nothing. The count
// goes out with the first entry of the next window of that key, or, when the
// key stays quiet, with a flush entry that the first call after the window
// returns. A Limiter tracks at most MaxKeys keys, and at most MaxKeysPerPrincipal
// keys for each principal. A denial of a new key of a principal beyond its bound
// goes into the aggregate key of that principal, so its entry still names the
// principal and one principal cannot use the room of the others. The calls of a job
// token have a bound for each job, and one more bound for all jobs of a principal.
// So a job cannot use the room of its principal or of another job. A denial of a
// new key beyond MaxKeys goes into one aggregate for all principals: one entry
// for each window, with the count of the denials that it stands for.
//
// The key of a client that no credential verified (AllowClient) is a special
// case: a flood can make any number of such keys. A Limiter holds at most
// DefaultMaxClientKeys of them, one quarter of MaxKeys. Half of that room holds
// the keys of single clients. When it is full, a new client key goes into one
// aggregate key for the network of the client, with the same action, kind and
// scope. The aggregate keeps the count and the first client of its window. When
// the other half is full too, the denial goes into the aggregate of all
// principals, as for a full table. So client keys never use more than their
// share, and the other keys keep the rest of the table. The room has a floor of
// one key: a table of MaxKeys 1 to 3 holds one client key, no aggregate key of
// a network, and a new client then goes into the aggregate of all principals.
// The room is part of each key that the Limiter holds, so the key of a client,
// the aggregate key of a network and the key of a principal are never equal,
// whatever their text. The Limiter starts no goroutine.
package denylimit

import (
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// Default bounds. The values keep one principal to one entry for each action,
// object kind and scope for each minute. At usual key lengths the table holds a
// few hundred kilobytes. When each key string has its maximum length of 255
// bytes, the table can hold a few megabytes.
const (
	DefaultWindow   = time.Minute
	DefaultMaxKeys  = 4096
	DefaultMaxFlush = 32
	// DefaultMaxKeysPerPrincipal is the number of keys that one principal may
	// hold. The aggregate key of the principal is not in the count.
	DefaultMaxKeysPerPrincipal = 64
	// DefaultMaxJobKeysPerPrincipal is the number of keys that all jobs of one
	// principal may hold in all, with the aggregate key of each job. One job may
	// hold DefaultMaxKeysPerPrincipal of them.
	DefaultMaxJobKeysPerPrincipal = DefaultMaxKeysPerPrincipal * jobShare
	// DefaultMaxClientKeys is the number of keys that the clients that no
	// credential verified may hold in all: one quarter of DefaultMaxKeys. Half of
	// it is for the keys of single clients, and half for the aggregate keys of
	// networks.
	DefaultMaxClientKeys = DefaultMaxKeys / clientShare
)

// clientShare is the part of the table for client keys: one of clientShare.
const clientShare = 4

// jobShare is the number of jobs of one principal that can fill their bound at the
// same time.
const jobShare = 4

// networkShare is the part of the client room for the aggregate keys of networks:
// one of networkShare.
const networkShare = 2

// AggregateMark is the value of the Action, Kind and Scope of the aggregate key
// of a principal.
const AggregateMark = "*"

// Key names one stream of denials. The Kind of a unit holds its tool, for
// example "unit:opentofu", so a stack and a workspace in one namespace have
// separate keys. The Kind also starts with the name of the adapter, so the
// refusals of two adapters of one tool have separate keys. The sets of tools
// and adapters are fixed in code, so the keys stay bounded.
//
// Scope is the namespace whose audit log gets the count of the denials, or the
// installation scope. A recorder that shares the limiter writes the count of
// another recorder there, so any other value belongs in Kind.
type Key struct {
	Principal string
	Action    string
	Kind      string
	Scope     namespace.Name
	// job is the job of the job token that made the call. Only ForJob sets it.
	// The refusals of two jobs of one person, and those of the person, then have
	// separate entries, and each entry names its job.
	job string
	// room says which room of the table the key uses. Only AllowClient sets it,
	// so a key that a caller makes is never equal to the key of a client or to
	// the aggregate key of a network, whatever its text.
	room slotKind
}

// ForJob returns the key k for a call of the job jobID. An empty jobID gives the
// key of a call of no job. The keys of a job do not count in the bound of the
// principal. They have a bound for the job and one for all jobs of the principal.
func (k Key) ForJob(jobID string) Key {
	k.job = jobID

	return k
}

// Job returns the job that ForJob set. It is empty for a call of no job, and for
// the aggregate key of a principal.
func (k Key) Job() string { return k.job }

// Pending is a count of denials that no entry carries yet, found after the
// window of its key ended.
type Pending struct {
	Key        Key
	Suppressed int
	// Overflow is true for the aggregate of the denials of keys beyond MaxKeys.
	// Key is empty then.
	Overflow bool
	// Network is the network of an aggregate key of a network. It is empty for
	// any other key.
	Network string
	// First is the first client of the window of an aggregate key of a network.
	// It is empty for any other key.
	First string
}

// anyChannel says that the channel of an entry with a count is not the source of the
// denials: the limiter keeps no channel, and one key can count denials of a console
// session and of an access token.
const anyChannel = "they can come from any channel"

// Reason returns the audit reason of the entry that carries only the count of p.
// Each API that writes such an entry uses it, because the limiter is shared, and
// one API can write the count of another one.
func (p *Pending) Reason() string {
	switch {
	case p.Overflow:
		return OverflowReason(p.Suppressed)
	case p.Network != "":
		return fmt.Sprintf(
			"%d further refusals of clients of network %s were not recorded one by one; first client %s; %s",
			p.Suppressed, plain(p.Network), plain(p.First), anyChannel,
		)
	default:
		return fmt.Sprintf("%d further refusals in the last window were not recorded one by one; %s",
			p.Suppressed, anyChannel)
	}
}

// maxClientRunes bounds the text of a client or a network in an audit reason.
const maxClientRunes = 100

// plain returns text with only its printable characters, and at most
// maxClientRunes of them.
//
// Defense in depth: the caller of AllowClient cleans the client and the network, and
// the audit store refuses a reason with a hidden character. This step stays so that
// a new caller cannot put the text of a request into a reason, and so that the store
// never refuses the entry, which would lose the count.
func plain(text string) string {
	kept := []rune(strings.Map(func(r rune) rune {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			return -1
		}

		return r
	}, text))

	return string(kept[:min(len(kept), maxClientRunes)])
}

// OverflowReason returns the audit reason of the entry that stands for the
// denials of the principals that the limiter had no room to track.
func OverflowReason(suppressed int) string {
	return fmt.Sprintf("%d refusals were not recorded one by one: too many principals in one window; %s",
		suppressed, anyChannel)
}

// Decision is the answer of Allow.
type Decision struct {
	// Write is true when the caller must write the entry of this denial.
	Write bool
	// Suppressed is the number of denials of this key that no entry carries yet.
	// It is not zero only when Write is true.
	Suppressed int
	// Overflow is true when the entry is the aggregate of the denials of keys
	// beyond MaxKeys. Suppressed then counts the denials of the aggregate.
	Overflow bool
	// Network is the network of the aggregate key that this denial joined, when
	// Write is true and the denial of a client opened a window of that key.
	Network string
	// First is the first client of that window.
	First string
	// slotKey is the key whose slot counted this denial, for Release: a client key or
	// an aggregate key. It is the zero Key when the key of the call counted it.
	slotKey Key
	// Flush holds counts of earlier windows that the caller writes as entries of
	// their own. It holds at most Config.MaxFlush items.
	Flush []Pending
}

// Config sets the bounds of a Limiter. A zero field takes its default.
type Config struct {
	Window   time.Duration
	MaxKeys  int
	MaxFlush int
	// MaxKeysPerPrincipal bounds the keys of one principal.
	MaxKeysPerPrincipal int
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
}

type slot struct {
	start      time.Time
	suppressed int
	// window is the window of this key. Zero means the window of the Limiter.
	window time.Duration
	// kind says which room of the table the key uses.
	kind slotKind
	// first is the first client of the window of an aggregate key of a network.
	first string
}

// slotKind says which room of the table a key uses.
type slotKind int

const (
	// slotNormal is a key of an authenticated principal, or an aggregate key.
	slotNormal slotKind = iota
	// slotSingle is the key of one client that no credential verified.
	slotSingle
	// slotNet is the aggregate key of the clients of one network.
	slotNet
)

// noKey returns the Key with no field set.
func noKey() Key {
	return Key{Principal: "", Action: "", Kind: "", Scope: "", job: "", room: slotNormal}
}

// networkKindPrefix starts the Kind of the aggregate key of a network, so that
// it never equals the key of a principal.
const networkKindPrefix = "network:"

// span returns the window of s: its own, or def when s has none.
func (s *slot) span(def time.Duration) time.Duration {
	if s.window > 0 {
		return s.window
	}

	return def
}

// holder is who holds keys of the normal room: a principal, or one of its jobs.
type holder struct {
	principal string
	job       string
}

// Limiter decides which denials write an entry. It is safe for concurrent use.
type Limiter struct {
	window   time.Duration
	maxKeys  int
	maxFlush int
	perPrin  int
	// maxSingle and maxNet bound the keys of single clients and the aggregate
	// keys of networks. Together they are DefaultMaxClientKeys at the default
	// table, and one quarter of MaxKeys in any case.
	maxSingle int
	maxNet    int
	now       func() time.Time

	mu        sync.Mutex
	keys      map[Key]*slot
	perCount  map[holder]int
	jobCount  map[string]int
	singles   int
	nets      int
	overflow  slot
	lastSweep time.Time
	// held holds the counts that a caller gave back with Hold. It never holds
	// more than maxKeys items. heldOverflow counts the denials of the items
	// that did not fit.
	held         []Pending
	heldOverflow int
}

// New returns a Limiter.
func New(cfg Config) *Limiter {
	l := &Limiter{
		window:    cfg.Window,
		maxKeys:   cfg.MaxKeys,
		maxFlush:  cfg.MaxFlush,
		perPrin:   cfg.MaxKeysPerPrincipal,
		now:       cfg.Now,
		mu:        sync.Mutex{},
		keys:      make(map[Key]*slot),
		perCount:  make(map[holder]int),
		jobCount:  make(map[string]int),
		singles:   0,
		nets:      0,
		overflow:  slot{start: time.Time{}, suppressed: 0, window: 0, kind: slotNormal, first: ""},
		lastSweep: time.Time{},
		maxSingle: 0,
		maxNet:    0,
		held:      nil,

		heldOverflow: 0,
	}

	if l.window <= 0 {
		l.window = DefaultWindow
	}

	if l.maxKeys <= 0 {
		l.maxKeys = DefaultMaxKeys
	}

	if l.maxFlush <= 0 {
		l.maxFlush = DefaultMaxFlush
	}

	if l.perPrin <= 0 {
		l.perPrin = DefaultMaxKeysPerPrincipal
	}

	if l.now == nil {
		l.now = time.Now
	}

	// One quarter of the table is for clients, at least one key. A network key
	// takes half of it.
	clientKeys := max(l.maxKeys/clientShare, 1)
	l.maxNet = clientKeys / networkShare
	l.maxSingle = clientKeys - l.maxNet

	return l
}

// RecordDeliveryProofDenial limits denials of a delivery receipt by
// namespace. The caller writes only the reason and the system identity
// in the fenced namespace. A failed write gives the window back.
func (l *Limiter) RecordDeliveryProofDenial(ns namespace.Name, write func(string) error) {
	const reason = "trigger.delivery-proof"
	key := Key{Principal: "system", Action: reason, Kind: "trigger", Scope: ns, job: "", room: slotNormal}
	d := l.Allow(key)
	// Leave counts from other scopes for the shared recorder.
	l.Hold(d.Flush)
	if !d.Write {
		return
	}
	text := reason
	if d.Suppressed > 0 {
		text = fmt.Sprintf("%s (%d suppressed)", reason, d.Suppressed)
	}
	if err := write(text); err != nil {
		l.Release(key, d)
	}
}

// Allow records one denial of key and says whether it writes an entry. The
// window of the key is the window of the Limiter.
func (l *Limiter) Allow(key Key) Decision {
	return l.AllowWindow(key, 0)
}

// AllowWindow is Allow with a window for key. The window applies when the key
// opens its first window; a window of zero or less means the window of the
// Limiter. A caller uses one window for each key.
func (l *Limiter) AllowWindow(key Key, window time.Duration) Decision {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	d := newDecision(l.sweep(now, key))

	// The key of a caller is in the normal room, whatever its text.
	key.room = slotNormal

	if s, ok := l.keys[key]; ok {
		// Defense in depth: the room is part of the key, so a slot of another
		// kind cannot be here. This check stays so that a later change of the
		// key never lets a call count a denial in the slot of a client or of a
		// network; it does not rely on the room of the key.
		if s.kind != slotNormal {
			return l.overflowDecision(d, now)
		}

		return l.touch(d, s, now)
	}

	// A holder at its bound counts a new key in an aggregate key. The entry of the
	// aggregate still names the principal.
	if bounded := l.bounded(key); bounded != key {
		key, d.slotKey = bounded, bounded

		if s, ok := l.keys[key]; ok {
			return l.touch(d, s, now)
		}
	}

	if len(l.keys) < l.maxKeys {
		l.keys[key] = &slot{start: now, suppressed: 0, window: max(window, 0), kind: slotNormal, first: ""}

		l.count(key, 1)

		d.Write = true

		return d
	}

	// The table is full: this denial joins the aggregate.
	return l.overflowDecision(d, now)
}

// add adds n to the count of k in m, and removes a count that is zero.
func add[K comparable](m map[K]int, k K, n int) {
	if m[k] += n; m[k] <= 0 {
		delete(m, k)
	}
}

// newDecision returns the Decision of a denial that is not written yet.
func newDecision(flush []Pending) Decision {
	return Decision{
		Write:      false,
		Suppressed: 0,
		Overflow:   false,
		Network:    "",
		First:      "",
		slotKey:    noKey(),
		Flush:      flush,
	}
}

// AllowClient is AllowWindow for a client that no credential verified. key
// names the client as its Principal, and network names the network of the
// client, for example "192.0.2.0/24". The caller fixes the network by the
// client, so one client is always in one network. Single clients have room for
// the first keys. The next client goes into the aggregate key of its network,
// which has the action, the kind and the scope of key and the network as its
// Principal. A decision that opens the window of such a key has Network and
// First. When both rooms are full, the denial goes into the aggregate of all
// principals. The keys of clients never use more than one quarter of MaxKeys.
func (l *Limiter) AllowClient(key Key, network string, window time.Duration) Decision {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()

	// The key of a client is in the room of single clients, so it is never equal
	// to the key of a principal, whatever its text.
	key.room = slotSingle
	d := newDecision(l.sweep(now, key))
	d.slotKey = key

	if s, ok := l.keys[key]; ok {
		// Defense in depth: the room is part of the key, so a slot of another
		// kind cannot be here. This check stays so that a later change of the
		// key never lets a client count a denial in the slot of a principal or
		// of a network; it does not rely on the room of the key.
		if s.kind != slotSingle {
			return l.overflowDecision(d, now)
		}

		return l.touch(d, s, now)
	}

	if l.singles < l.maxSingle && len(l.keys) < l.maxKeys {
		l.keys[key] = &slot{start: now, suppressed: 0, window: max(window, 0), kind: slotSingle, first: ""}
		l.singles++
		d.Write = true

		return d
	}

	agg := Key{
		Principal: network,
		Action:    key.Action,
		Kind:      networkKindPrefix + key.Kind,
		Scope:     key.Scope,
		job:       "",
		room:      slotNet,
	}

	if s, ok := l.keys[agg]; ok {
		// Defense in depth: see the check of the key of the client above.
		if s.kind != slotNet {
			return l.overflowDecision(d, now)
		}

		d.slotKey = agg
		d = l.touch(d, s, now)

		if d.Write {
			s.first = key.Principal
			d.Network, d.First = network, key.Principal
		}

		return d
	}

	if l.nets < l.maxNet && len(l.keys) < l.maxKeys {
		l.keys[agg] = &slot{start: now, suppressed: 0, window: max(window, 0), kind: slotNet, first: key.Principal}
		l.nets++
		d.Write, d.Network, d.First, d.slotKey = true, network, key.Principal, agg

		return d
	}

	return l.overflowDecision(d, now)
}

// Release gives back the write of d, the decision of Allow for key, when the
// caller could not write its entry. The denial of d and the count that d
// carried stay in the table, and the next denial of key writes an entry
// that carries them. A window whose entry failed so never hides the next
// denial. Release does nothing for a decision that did not write.
func (l *Limiter) Release(key Key, d Decision) {
	if !d.Write {
		return
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	s := l.slotOf(key, d)
	if s == nil {
		return
	}

	s.start = time.Time{}
	s.suppressed += d.Suppressed + 1
}

// aggregateKey returns the key that holds the denials beyond the bound of the job of
// principal. An empty job gives the aggregate key of the principal.
func aggregateKey(principal, job string) Key {
	return Key{
		Principal: principal, Action: AggregateMark, Kind: AggregateMark, Scope: AggregateMark,
		job: job, room: slotNormal,
	}
}

// isAggregate reports whether key is the aggregate key of its principal or job.
func isAggregate(key Key) bool {
	return key == aggregateKey(key.Principal, key.job)
}

// Hold gives back the counts of pending that the caller could not write, for
// example because the audit store failed. The Limiter keeps them, and the next
// sweep or Drain returns them again, so no count is lost. Hold keeps at most
// MaxKeys items; the counts of the items beyond that join one overflow count.
func (l *Limiter) Hold(pending []Pending) {
	l.mu.Lock()
	defer l.mu.Unlock()

	for i := range pending {
		p := &pending[i]

		switch {
		case p.Suppressed <= 0:
			continue
		case p.Overflow, len(l.held) >= l.maxKeys:
			l.heldOverflow += p.Suppressed
		default:
			l.held = append(l.held, *p)
		}
	}
}

// Drain removes every key and returns the counts that no entry carries yet, with
// no bound on their number except MaxKeys. The server calls it once at
// shutdown, so that a count is not lost. The Limiter is empty afterward.
func (l *Limiter) Drain() []Pending {
	l.mu.Lock()
	defer l.mu.Unlock()

	out := l.held

	for k, s := range l.keys {
		if s.suppressed > 0 {
			out = append(out, pendingOf(k, s))
		}
	}

	if overflow := l.overflow.suppressed + l.heldOverflow; overflow > 0 {
		out = append(out, Pending{
			Key:        noKey(),
			Suppressed: overflow, Overflow: true, Network: "", First: "",
		})
	}

	l.held, l.heldOverflow = nil, 0

	l.keys = make(map[Key]*slot)
	l.perCount = make(map[holder]int)
	l.jobCount = make(map[string]int)
	l.singles, l.nets = 0, 0
	l.overflow = slot{start: time.Time{}, suppressed: 0, window: 0, kind: slotNormal, first: ""}

	return out
}

// Len returns the number of tracked keys. It never exceeds MaxKeys.
func (l *Limiter) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()

	return len(l.keys)
}

// bounded returns the key that counts a denial of the new key: key itself, or an
// aggregate key when the holder of key is at its bound. The caller holds l.mu.
func (l *Limiter) bounded(key Key) Key {
	if l.perCount[holder{principal: key.Principal, job: key.job}] >= l.perPrin {
		key = aggregateKey(key.Principal, key.job)

		if _, ok := l.keys[key]; ok {
			return key
		}
	}

	// All jobs of a principal have one more bound, so many jobs of one person
	// cannot fill the table. The aggregate key of a job counts in it.
	if key.job != "" && l.jobCount[key.Principal] >= l.perPrin*jobShare {
		return aggregateKey(key.Principal, "")
	}

	return key
}

// count adds n to the counts of the holder of key. An aggregate key counts only in
// the bound of all jobs. The caller holds l.mu.
func (l *Limiter) count(key Key, n int) {
	if key.job != "" {
		add(l.jobCount, key.Principal, n)
	}

	if !isAggregate(key) {
		add(l.perCount, holder{principal: key.Principal, job: key.job}, n)
	}
}

// takeHeld removes up to room held counts and returns them. The overflow count
// of the held items comes last, when there is room for it. It reports whether
// it took all of them. The caller holds l.mu.
func (l *Limiter) takeHeld(room int) ([]Pending, bool) {
	n := min(room, len(l.held))
	out := append([]Pending(nil), l.held[:n]...)
	l.held = l.held[n:]

	if l.heldOverflow > 0 && len(out) < room {
		out = append(out, Pending{Key: noKey(), Suppressed: l.heldOverflow, Overflow: true, Network: "", First: ""})
		l.heldOverflow = 0
	}

	if len(l.held) == 0 {
		l.held = nil
	}

	return out, len(l.held) == 0 && l.heldOverflow == 0
}

// overflowDecision counts a denial in the aggregate of all principals. The
// caller holds l.mu.
func (l *Limiter) overflowDecision(d Decision, now time.Time) Decision {
	d.Overflow = true

	if !l.overflow.start.IsZero() && now.Sub(l.overflow.start) < l.window {
		l.overflow.suppressed++

		return d
	}

	d.Write, d.Suppressed = true, l.overflow.suppressed
	l.overflow = slot{start: now, suppressed: 0, window: 0, kind: slotNormal, first: ""}

	return d
}

// slotOf returns the slot that counted the denial of d for key, or nil when the
// table no longer holds it. The caller holds l.mu.
func (l *Limiter) slotOf(key Key, d Decision) *slot {
	if d.Overflow {
		return &l.overflow
	}

	if d.slotKey != noKey() {
		key = d.slotKey
	}

	if s, ok := l.keys[key]; ok {
		// Defense in depth: the key already holds its room, and a slot of
		// another kind is never the slot of this denial. This check stays so
		// that a later change of the key cannot make a client count land in
		// a slot of the normal room.
		if s.kind != key.room {
			return nil
		}

		return s
	}

	// Only a key of the normal room has the aggregate of its principal. A
	// swept key of a client room has no such slot: its count is lost, as for
	// any swept key, and never lands in the aggregate of a principal with the
	// same text.
	if key.room != slotNormal {
		return nil
	}

	return l.keys[aggregateKey(key.Principal, key.job)]
}

// sweep drops the keys whose window ended and returns their counts that no
// entry carries. It runs at most once in a quarter of a window. It returns at
// most maxFlush items; the rest stay and the next sweep returns them. The key
// named current is skipped. The caller holds l.mu.
func (l *Limiter) sweep(now time.Time, current Key) []Pending {
	if now.Sub(l.lastSweep) < l.window/4 {
		return nil
	}

	// The counts that a caller gave back go out first.
	out, complete := l.takeHeld(l.maxFlush)

	for k, s := range l.keys {
		// The key of this denial is not flushed: Allow carries its count in the
		// entry of this denial.
		if k == current || now.Sub(s.start) < s.span(l.window) {
			continue
		}

		if s.suppressed == 0 {
			l.forget(k, s)

			continue
		}

		if len(out) >= l.maxFlush {
			complete = false

			continue
		}

		out = append(out, pendingOf(k, s))

		l.forget(k, s)
	}

	if !l.overflow.start.IsZero() && now.Sub(l.overflow.start) >= l.window && l.overflow.suppressed > 0 &&
		len(out) < l.maxFlush {
		out = append(out, Pending{
			Key:        noKey(),
			Suppressed: l.overflow.suppressed, Overflow: true, Network: "", First: "",
		})
		l.overflow = slot{start: time.Time{}, suppressed: 0, window: 0, kind: slotNormal, first: ""}
	}

	if complete {
		l.lastSweep = now
	}

	return out
}

// touch counts a denial of a key that the table holds, or opens its next window.
func (l *Limiter) touch(d Decision, s *slot, now time.Time) Decision {
	if now.Sub(s.start) < s.span(l.window) {
		s.suppressed++

		return d
	}

	d.Write, d.Suppressed = true, s.suppressed
	s.start, s.suppressed = now, 0

	return d
}

// pendingOf returns the count of the slot s of key as a Pending.
func pendingOf(key Key, s *slot) Pending {
	p := Pending{Key: key, Suppressed: s.suppressed, Overflow: false, Network: "", First: ""}

	// The room of a key is not part of the entry.
	p.Key.room = slotNormal

	if s.kind == slotNet {
		// The entry names the kind of the denials, not the key of the aggregate.
		p.Key.Kind = strings.TrimPrefix(key.Kind, networkKindPrefix)
		p.Network, p.First = key.Principal, s.first
	}

	return p
}

// forget removes key, whose slot is s, from the table and from the count of its
// room. The caller holds l.mu.
func (l *Limiter) forget(key Key, s *slot) {
	delete(l.keys, key)

	if s.kind == slotSingle {
		l.singles--

		return
	}

	if s.kind == slotNet {
		l.nets--

		return
	}

	l.count(key, -1)
}
