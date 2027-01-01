// Package refusal writes the audit entry of a request that the Authorizer
// refuses. The tool adapters check their routes through Recorder.Authorize, so
// a refusal writes its entry the same way for every tool.
//
// The limiter of a Recorder holds at most denylimit.DefaultMaxKeys keys. The keys
// of clients that no credential verified (KeyHint.ByClient) use at most
// denylimit.DefaultMaxClientKeys of them: one quarter, so 1024 with the default.
// Half of that room is for single clients and half for the aggregate keys of
// networks, an IPv4 /24 or an IPv6 /48. Beyond both, refusals go into the one
// overflow entry.
package refusal

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/clientip"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/recheck"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/requestid"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// channelHeader names the request header that tells the channel of a request.
const channelHeader = "Dustpan-Channel"

// ErrNoStore reports that New got no audit store. A recorder with no store
// would let a refusal pass with no entry, so New fails closed.
var ErrNoStore = errors.New("refusal recorder needs an audit store")

// errNoServerStore reports that the audit store cannot write the scope of the
// installation.
var errNoServerStore = errors.New("audit store has no installation scope")

// errNoNamespaces reports a Recorder that has no namespace reader and an entry
// for a namespace.
var errNoNamespaces = errors.New("recorder has no namespace reader")

// Namespaces reads a namespace to take its fence. The namespace service
// implements it.
type Namespaces interface {
	Get(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// GrantHolders tells whether a principal holds a grant that applies to a
// namespace. The Authorizer of package access implements it.
type GrantHolders interface {
	HoldsGrantIn(ctx context.Context, p identity.Principal, ns namespace.Name) (bool, error)
}

// Bounds of the text that an entry takes from a request. Each value is cut
// after it is cleaned.
const (
	maxSubjectBytes = 255
	maxObjectBytes  = 512
	maxRouteBytes   = 200
)

// Reasons that the middleware writes. A caller of Record in a domain package
// gives its own reason.
const (
	// ReasonPolicy is the reason of a refusal by the Authorizer.
	ReasonPolicy = "denied by policy"
	// ReasonFailed is the reason when the Authorizer returned an error that is
	// not a refusal. The entry never holds the text of that error.
	ReasonFailed = "authorization failed"
	// ReasonStoreLost is the reason when the server could not decide because
	// the store did not answer. No rule refused the principal.
	ReasonStoreLost = "the store did not answer"
)

// storeLostCode is the code of an outage in the key of the limiter. A refusal
// and an outage in the same window then each write an entry.
const storeLostCode = "store-lost"

// MaxCodeBytes bounds the code of a KeyHint in the key of the limiter. Record cuts
// a longer code to this length, so two codes that share their first MaxCodeBytes
// bytes share a key. A caller keeps each of its codes at most this long.
const MaxCodeBytes = 64

// unknownScope is the scope in the key of the limiter for a namespace that does
// not exist. A caller can name any namespace, so all such names count as one.
const unknownScope = "@unknown"

// writeTimeout bounds the append of the entry of one refusal, and, apart from
// it, the append of the flush entries that the refusal writes after it. The
// appends run after the request context is done too, so a client that closes
// the connection cannot make an entry get lost.
const writeTimeout = 5 * time.Second

// grantTimeout bounds the read of the grants of a refused caller. It is a part
// of writeTimeout.
const grantTimeout = 2 * time.Second

// suppressedSubject is the subject of the entries that count denials which
// no entry of their own carries.
const suppressedSubject = "denial-limiter"

// Recorder asks the Authorizer and writes one audit entry of the outcome
// denied for each refusal, within the bound of its limiter: for one principal,
// action, object kind and namespace it writes the first refusal of each
// window, and counts the others. A Recorder always has a store: New refuses
// a nil store, so no refusal goes unrecorded.
type Recorder struct {
	authz      identity.Authorizer
	store      audit.Store
	namespaces Namespaces
	logger     *slog.Logger
	onFailure  func()
	limiter    *denylimit.Limiter
	surface    string
	pause      *backoff
	now        func() time.Time
	// scoped is true for a Recorder that WithGrantScope made.
	scoped  bool
	holders GrantHolders
}

// Denial is what a refusal was about: the action, the object and the reason.
type Denial struct {
	Action identity.Action
	Object identity.Object
	// Reason says why, in a short sentence.
	Reason string
	// ReasonWithin returns the reason inside limit bytes, when the reason has
	// a part that can get shorter without losing its meaning. A reach reason
	// uses it, so that the route and the count of suppressed refusals stay and
	// only the list of actions gets shorter. Nil keeps Reason unchanged apart
	// from the cut.
	ReasonWithin func(limit int) string
	// Window is the window of the limiter for this refusal. Zero means the
	// window of the limiter of the Recorder. A caller uses one window for each
	// action and object kind.
	Window time.Duration
}

// KeyHint changes the key of the limiter of one refusal. The zero value keeps
// the key that Record has always used: the subject, the action, the kind of
// the object and the scope.
type KeyHint struct {
	// Code is a fixed code for the cause of the refusal. It is part of the key,
	// so refusals with different causes never share an entry: a flood of one
	// cause cannot hide another one in the same window. The caller takes the
	// code from a small set that its code fixes, and never from a request. Record
	// cuts it to a bounded length in any case.
	Code string
	// ByClient makes the client the principal of the key, in place of the
	// subject. A refusal of a caller that no credential verified has the same
	// subject for every client, so one client that floods the route would use the
	// entry of all others. An IPv4 client is its address. An IPv6 client is its
	// /64 prefix: one network of that size has 2^64 addresses, and a flood from
	// it must not open a key for each one. The text is cleaned and bounded.
	//
	// The keys of clients have their own room in the table of the limiter: one
	// quarter of denylimit.DefaultMaxKeys, half of it for single clients. When that
	// room is full, a new client goes into one aggregate key for its network: an
	// IPv4 /24 or an IPv6 /48, with the same code. The aggregate counts the
	// refusals and names the first client of its window. When the aggregates
	// are full too, the refusal goes into the overflow entry. A flood of clients
	// never takes the keys of authenticated principals.
	ByClient bool
}

// New returns a Recorder. OnFailure runs when an append fails. Nil means no
// counter. It returns ErrNoStore when store is nil.
func New(
	authz identity.Authorizer,
	store audit.Store,
	namespaces Namespaces,
	logger *slog.Logger,
	onFailure func(),
) (*Recorder, error) {
	// Defense in depth: every adapter and NewServer check for a nil store
	// too; this check stays so that a new caller cannot build a recorder
	// that drops refusals.
	if store == nil {
		return nil, ErrNoStore
	}

	return &Recorder{
		authz:      authz,
		store:      store,
		namespaces: namespaces,
		logger:     logger,
		onFailure:  onFailure,
		surface:    "",
		pause:      new(backoff),
		now:        time.Now,
		scoped:     false,
		holders:    nil,
		limiter: denylimit.New(
			denylimit.Config{Window: 0, MaxKeys: 0, MaxFlush: 0, Now: nil, MaxKeysPerPrincipal: 0},
		),
	}, nil
}

// WithLimiter sets the limiter and returns r. The default is a limiter with
// the default bounds of package denylimit. A nil limiter keeps the default.
func (r *Recorder) WithLimiter(l *denylimit.Limiter) *Recorder {
	if l != nil {
		r.limiter = l
	}

	return r
}

// WithClock sets the time source of the back-off of r and returns r. The
// default is time.Now. A nil clock keeps the default.
func (r *Recorder) WithClock(now func() time.Time) *Recorder {
	if now != nil {
		r.now = now
	}

	return r
}

// WithSurface names the adapter of r and returns r. The name is part of the
// key of the limiter, so the refusals of two adapters of one tool (the
// TFE-compatible API and the OpenTofu HTTP backend) in one window write one
// entry each. The names are fixed in code, so the keys stay bounded.
func (r *Recorder) WithSurface(name string) *Recorder {
	r.surface = Clean(name, maxSubjectBytes)

	return r
}

// WithGrantScope returns a copy of r that writes a refusal about a namespace in
// the log of that namespace only when the caller holds a grant that applies to
// it. Every other refusal goes to the installation scope, so a caller with no
// grant cannot add entries to the log of a namespace. The count of a window
// follows the entry of its key. The copy shares the limiter and the back-off of
// r. With a nil h no caller is known to hold a grant, so each refusal goes to
// the installation scope.
func (r *Recorder) WithGrantScope(h GrantHolders) *Recorder {
	c := *r
	c.scoped, c.holders = true, h

	return &c
}

// Authorize asks the Authorizer whether p may do action on obj, and returns
// its answer. A refusal of an authenticated principal writes an entry before
// Authorize returns, unless the limiter holds it back. The entry records the
// principal, the action, the object, the route and the reason, never the
// request body or a header value. An error of the Authorizer that is not a
// refusal gets an entry too, with the reason of FailureReason. A failed
// append logs and counts the failure. It does not change the answer: the
// error is still returned, and a refusal never turns into a success.
//
// The same check runs again after the last byte of the body of the request, see
// package recheck, so a grant that somebody removes during a slow body does not
// count. That refusal writes its entry too.
func (r *Recorder) Authorize(
	ctx context.Context, req *http.Request, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if err := r.decideAndRecord(ctx, req, p, action, obj); err != nil {
		return err
	}

	r.Repeat(ctx, req, p, action, obj)

	return nil
}

// Repeat has the check of p, action and obj run again after the last byte of the body
// of the request. Authorize calls it. A caller of the Authorizer that decides a write
// before the body, and that does not use Authorize, must call it too.
func (r *Recorder) Repeat(
	ctx context.Context, req *http.Request, p identity.Principal, action identity.Action, obj identity.Object,
) {
	recheck.Add(ctx, recheck.Check{
		Repeat: func() error { return r.Decide(ctx, p, action, obj) },
		Denied: func(cause error) {
			code, _ := limitOf(cause)
			r.RecordKeyed(
				ctx,
				req,
				p,
				Denial{Action: action, Object: obj, Reason: ReasonFor(cause), ReasonWithin: nil, Window: 0},
				KeyHint{Code: code, ByClient: false},
			)
		},
		Caller: p, Action: string(action), Object: obj.String(), Reason: "",
	})
}

// Decide asks the Authorizer whether p may do action on obj, and returns its
// answer. It writes no entry. The caller must record each refusal that it
// returns to the client with Record, and give the entry the reason that
// ReasonFor returns, as Authorize does.
func (r *Recorder) Decide(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	// Defense in depth: the rule of job tokens in the Authorizer refuses an
	// access change of a job too, and so do the services of these changes. This
	// check stays so that each route of each adapter refuses it alone.
	if err := identity.RefuseJobAction(&p, action, obj); err != nil {
		return fmt.Errorf("refuse the job token: %w", err)
	}

	return r.authz.Authorize(ctx, p, action, obj)
}

// limitOf returns the code and the ID of the decision record of a refusal by an
// access limit, and empty values for each other error.
func limitOf(err error) (string, gate.RecordID) {
	refused, ok := errors.AsType[*gate.RefusalError](err)
	if !ok {
		return "", ""
	}

	code, ok := gate.Code(refused)
	if !ok {
		return "", ""
	}

	return code, refused.Record
}

// ReasonFor returns the reason of the entry for a refusal of the Authorizer. For
// an access limit it holds the error code and the ID of the decision record,
// which names the limit.
// A request that the Authorizer could not decide is refused too. It gets an
// entry with a fixed reason, never the text of the error.
func ReasonFor(err error) string {
	if !errors.Is(err, identity.ErrDenied) {
		return FailureReason(err)
	}

	code, record := limitOf(err)

	switch {
	case code == "":
		return ReasonPolicy
	case record == "":
		return ReasonPolicy + " with " + code
	default:
		return ReasonPolicy + " with " + code + ", decision record " + string(record)
	}
}

// FailureReason returns the reason of the entry for a request that the
// Authorizer could not decide: ReasonStoreLost for a store that did not
// answer, and ReasonFailed for any other error.
func FailureReason(err error) string {
	if errors.Is(err, namespace.ErrUnavailable) {
		return ReasonStoreLost
	}

	return ReasonFailed
}

// Record writes the entry of a refusal that the caller decided, for example a
// domain package that refuses a lock release by a principal that is not the
// holder. Reason says why, in a short sentence. The limiter, the cleaning of
// the text and the handling of a failed append are the same as for Authorize.
// Record never returns an error: the caller returns its own refusal.
func (r *Recorder) Record(ctx context.Context, req *http.Request, p identity.Principal, d Denial) {
	r.RecordKeyed(ctx, req, p, d, KeyHint{Code: "", ByClient: false})
}

// RecordKeyed is Record with a hint for the key of the limiter. The limit is
// per key, so a caller whose refusals have several causes, or whose subject is
// the same for every client, gives the hint that keeps one cause or one client
// from using up the entry of another.
// With no code in the hint, a denial with the reason ReasonStoreLost has its own
// key in the limiter, so an outage never hides a refusal, and a refusal never
// hides an outage.
func (r *Recorder) RecordKeyed(
	ctx context.Context, req *http.Request, p identity.Principal, d Denial, hint KeyHint,
) {
	if hint.Code == "" && d.Reason == ReasonStoreLost {
		hint.Code = storeLostCode
	}

	r.RecordVersion(ctx, req, p, d, VersionKey{Hint: hint, Version: ""})
}

// VersionKey carries the limiter hint and the version that the denial entry
// names. The limiter key does not hold the version: the repeated refusals of
// one key in one window give one entry, which names the version of the first
// refusal, and the limiter counts the others.
type VersionKey struct {
	Hint    KeyHint
	Version string
}

// RecordVersion records a refusal for a server-issued version ID. It returns
// true if the recorder wrote the entry or counted it in the current window.
// A caller that requires a durable denial can fail closed on a write error.
func (r *Recorder) RecordVersion(
	ctx context.Context, req *http.Request, p identity.Principal, d Denial, keyInfo VersionKey,
) bool {
	hint := keyInfo.Hint

	// Defense in depth: the watch of the body has the entry of a refused caller
	// written. This check stays so that a handler that goes on after the failed read
	// leaves no second entry.
	if recheck.Recorded(ctx) {
		return true
	}

	// A guest has no subject. The adapters authenticate a caller before they
	// check its routes, so a guest reaches here only through a bug, and it
	// writes nothing.
	if p.Subject == "" {
		return false
	}

	// The writes outlive the request: a canceled request context must not lose
	// the entry of the refusal. The timeout bounds them.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()

	scope, target := r.scopeOf(ctx, p, d.Object, hint)
	key := r.limiterKey(req, p, d, hint, target)

	var decision denylimit.Decision
	if hint.ByClient {
		decision = r.limiter.AllowClient(key, ClientNetwork(clientip.String(req)), d.Window)
	} else {
		decision = r.limiter.AllowWindow(key, d.Window)
	}

	// The counts of earlier windows go out after the entry of this refusal,
	// so a slow store cannot use up the time of that entry.
	defer r.flushAfter(ctx, decision.Flush)

	if !decision.Write {
		return true
	}

	if decision.Overflow {
		if !r.write(ctx, overflowEntry(decision.Suppressed)) {
			r.limiter.Release(key, decision)
			return false
		}

		return true
	}

	entry := deniedEntry(ctx, req, p, d, scope)
	if hint.Code == sharingCheck && d.Action == identity.ActionUnitReadOutputs {
		entry.Kind = audit.KindToolOperation
	}
	entry.Version = keyInfo.Version
	entry.Reason = reasonOf(req, d, decision.Suppressed, decision.Network)

	if !r.writeTarget(ctx, target, entry) {
		// Give the write back, so the next refusal of this key writes an entry
		// and a failed append never hides the refusals of its window.
		r.limiter.Release(key, decision)
		return false
	}
	return true
}

// unparsedNetwork is the network of a client address that does not parse. The
// text of such an address is request text, so all of them count as one network.
const unparsedNetwork = "@unparsed"

// ClientKey returns the text of the client of the key: an IPv4 address in full,
// an IPv6 address as its /64 prefix, and for an address that does not parse the
// cleaned and bounded text. addr is the answer of clientip.String.
func ClientKey(addr string) string {
	parsed, err := netip.ParseAddr(addr)
	if err != nil {
		return Clean(addr, maxSubjectBytes)
	}

	return clientip.Client(parsed)
}

// ClientNetwork returns the network of the client for the aggregate key: an IPv4
// /24 or an IPv6 /48. An address that does not parse gives unparsedNetwork. addr
// is the answer of clientip.String.
func ClientNetwork(addr string) string {
	parsed, err := netip.ParseAddr(addr)
	if err != nil {
		return unparsedNetwork
	}

	return clientip.Network(parsed)
}

// Flush writes the counts that the limiter still holds, as entries of their
// own, and empties the limiter. The server calls it once at shutdown, with a
// context that has a short timeout. Flush returns after the writes ended or
// ctx is done.
func (r *Recorder) Flush(ctx context.Context) {
	r.writeAll(ctx, r.limiter.Drain())
}

// decideAndRecord returns the answer of Decide and writes the entry of a refusal.
func (r *Recorder) decideAndRecord(
	ctx context.Context, req *http.Request, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	err := r.Decide(ctx, p, action, obj)
	if err == nil {
		return nil
	}

	reason := ReasonFor(err)

	code, _ := limitOf(err)
	r.RecordKeyed(
		ctx,
		req,
		p,
		Denial{Action: action, Object: obj, Reason: reason, ReasonWithin: nil, Window: 0},
		KeyHint{Code: code, ByClient: false},
	)

	return err
}

// scopeOf returns the log of a refusal on obj, and its target. An object with
// no namespace (the installation, a person) lands in the installation log. With
// WithGrantScope, so does a refusal in a namespace where p holds no grant.
func (r *Recorder) scopeOf(
	ctx context.Context, p identity.Principal, obj identity.Object, hint KeyHint,
) (namespace.Name, target) {
	scope := obj.Namespace()
	if obj.IsServer() || scope == "" {
		scope = audit.ServerScope
	}

	found := r.resolve(ctx, scope)

	if r.scoped && !found.unknown && scope != audit.ServerScope && !r.holdsGrant(ctx, p, hint, scope) {
		installation := r.resolve(ctx, audit.ServerScope)
		installation.about = scope

		return audit.ServerScope, installation
	}

	return scope, found
}

// holdsGrant reports whether p holds a grant that applies to ns. It fails
// closed: a caller that no credential verified, a Recorder with no holders and a
// failed read give false. The log has the cause of a failed read.
func (r *Recorder) holdsGrant(
	ctx context.Context, p identity.Principal, hint KeyHint, ns namespace.Name,
) bool {
	if hint.ByClient || r.holders == nil {
		return false
	}

	// The read gets a part of the time only, so a slow grant store leaves time
	// for the append of the entry.
	ctx, cancel := context.WithTimeout(ctx, grantTimeout)
	defer cancel()

	held, err := r.holders.HoldsGrantIn(ctx, p, ns)
	if err != nil {
		faultlog.LogFault(ctx, r.logger, "read of the grants failed for a refused request",
			faultlog.Cause(err), "refusal.grants")

		return false
	}

	return held
}

// jobOf returns the job of a job token as an audit entry names it.
func jobOf(p identity.Principal) string { return Clean(p.JobID, audit.MaxJobIDLen) }

// limiterKey returns the key of the limiter for one refusal.
func (r *Recorder) limiterKey(
	req *http.Request, p identity.Principal, d Denial, hint KeyHint, t target,
) denylimit.Key {
	principal := Clean(p.Subject, maxSubjectBytes)
	if hint.ByClient {
		principal = ClientKey(clientip.String(req))
	}

	kind := r.keyKind(d.Object)
	if hint.Code != "" {
		kind += ":" + Clean(hint.Code, MaxCodeBytes)
	}

	// A refusal in the log of the installation keeps its namespace in the key.
	// So the refusals of one caller in two namespaces give two entries, and the
	// entry with a count names the namespace.
	if t.about != "" {
		kind += " in " + t.about.String()
	}

	key := denylimit.Key{Principal: principal, Action: string(d.Action), Kind: kind, Scope: t.key}

	// A key by client has no verified principal, so it names no job either.
	if hint.ByClient {
		return key
	}

	return key.ForJob(jobOf(p))
}

// flushAfter writes the entries that carry the counts of pending, with a
// timeout of its own. It does not use the deadline of ctx, so the entry of
// the refusal and the flush entries each get the full writeTimeout.
func (r *Recorder) flushAfter(ctx context.Context, pending []denylimit.Pending) {
	if len(pending) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()

	r.writeAll(ctx, pending)
}

// writeAll appends the entry of each count. It stops at the first count that it cannot write, because ctx is
// done, a pause is on, or the append failed, and gives that count and the rest
// back to the limiter, which returns them in a later flush. The limiter is
// shared by the recorders of all adapters, so a count of a paused recorder is
// not lost when that recorder gets no further refusal, and the flush at
// shutdown still writes it.
func (r *Recorder) writeAll(ctx context.Context, pending []denylimit.Pending) {
	for i := range pending {
		if ctx.Err() != nil || !r.write(ctx, flushEntry(pending[i])) {
			r.limiter.Hold(pending[i:])

			return
		}
	}
}

// target is the scope of one refusal: the key for the limiter, and the
// namespace when the scope is one that exists.
type target struct {
	key namespace.Name
	// ns is set when the scope is a namespace that exists.
	ns *namespace.Namespace
	// unknown is true when the namespace does not exist.
	unknown bool
	// about is the namespace of a refusal that goes to the log of the
	// installation because the caller holds no grant there. It exists.
	about namespace.Name
}

// resolve reads the namespace of scope once. The key of a namespace that does
// not exist is one fixed value, so the names that a caller makes up do not make
// keys.
func (r *Recorder) resolve(ctx context.Context, scope namespace.Name) target {
	t := target{key: scope, ns: nil, unknown: false, about: ""}

	if scope == audit.ServerScope || r.namespaces == nil {
		return t
	}

	ns, err := r.namespaces.Get(ctx, scope)

	switch {
	case errors.Is(err, namespace.ErrNotFound):
		t.key, t.unknown = unknownScope, true
	case err == nil:
		t.ns = &ns
	default:
		// Another error: the append reads the namespace again and reports it.
		// The raw scope is request text, so the key holds a cleaned, bounded copy.
		t.key = namespace.Name(Clean(scope.String(), maxSubjectBytes))
	}

	return t
}

// writeTarget appends entry in the scope that resolve found. It reports
// whether the append worked; it logged and counted a failure.
func (r *Recorder) writeTarget(ctx context.Context, t target, entry audit.Entry) bool {
	switch {
	case t.unknown:
		return r.write(ctx, unknownEntry(entry))
	case t.ns != nil:
		return r.guarded(ctx, func() error {
			if _, err := r.store.Append(ctx, t.ns.Fence(), entry); err != nil {
				return fmt.Errorf("append entry: %w", err)
			}

			return nil
		})
	default:
		return r.write(ctx, entry)
	}
}

// unknownEntry moves entry to the installation scope and says that the
// namespace it named does not exist.
func unknownEntry(entry audit.Entry) audit.Entry {
	entry.Reason = Clean(entry.Reason+" (namespace "+Clean(entry.Namespace.String(), maxSubjectBytes)+
		" does not exist)", audit.MaxReasonLen)
	entry.Namespace = audit.ServerScope

	return entry
}

// write appends entry in its scope, and logs and counts a failure. It reports
// whether the append worked.
func (r *Recorder) write(ctx context.Context, entry audit.Entry) bool {
	return r.guarded(ctx, func() error { return r.append(ctx, entry) })
}

// guarded runs one append of the Recorder inside the back-off, and reports
// whether it worked. Each append of the Recorder goes through it, so no path
// reaches the store during a pause.
func (r *Recorder) guarded(ctx context.Context, do func() error) bool {
	// A store that kept failing gets no append during a pause. The caller
	// treats the refusal as a failed append, so the limiter keeps its count.
	admit := r.pause.allow(r.now())
	if admit == admitNone {
		return false
	}

	if err := do(); err != nil {
		r.fail(ctx, err, admit == admitProbe)

		return false
	}

	r.pause.succeeded()

	return true
}

// fail counts an append that failed, and starts or lengthens a pause after
// failuresBeforePause failures in a row. A failure that starts a pause writes
// the line of the pause in place of its own line, and a failure during a pause
// or during its probe writes no line, so a pause writes one line. probe is true
// for the probe of the end of a pause.
func (r *Recorder) fail(ctx context.Context, err error, probe bool) {
	pause, failures, line := r.pause.failed(r.now(), probe)

	// A failure during a pause writes no line: the line of the pause is
	// written. Any other answer writes the line of the failure.
	if line == logPause {
		r.logPause(ctx, pause, failures)
	} else if line != logNone {
		r.logFault(ctx, err)
	}

	if r.onFailure != nil {
		r.onFailure()
	}
}

// logFault writes the line of one failed append.
func (r *Recorder) logFault(ctx context.Context, err error) {
	faultlog.LogFault(ctx, r.logger, "audit append failed for a refused request", faultlog.Cause(err), "refusal.audit")
}

// append writes entry in its namespace, or in the installation scope. A
// namespace that does not exist (a caller can name any) falls back to the
// installation scope, so the refusal is not lost.
func (r *Recorder) append(ctx context.Context, entry audit.Entry) error {
	if entry.Namespace == audit.ServerScope {
		return r.appendServer(ctx, entry)
	}

	if r.namespaces == nil {
		return errNoNamespaces
	}

	ns, err := r.namespaces.Get(ctx, entry.Namespace)
	if errors.Is(err, namespace.ErrNotFound) {
		return r.appendServer(ctx, unknownEntry(entry))
	}

	if err != nil {
		return fmt.Errorf("read namespace: %w", err)
	}

	if _, err := r.store.Append(ctx, ns.Fence(), entry); err != nil {
		return fmt.Errorf("append entry: %w", err)
	}

	return nil
}

// appendServer writes entry in the installation scope.
func (r *Recorder) appendServer(ctx context.Context, entry audit.Entry) error {
	ss, ok := r.store.(audit.ServerStore)
	if !ok {
		return errNoServerStore
	}

	if _, err := ss.AppendServer(ctx, entry); err != nil {
		return fmt.Errorf("append installation entry: %w", err)
	}

	return nil
}

// keyKind returns the kind in the key of the limiter: the kind of obj, after
// the surface of r when it has one.
func (r *Recorder) keyKind(obj identity.Object) string {
	if r.surface == "" {
		return objectKind(obj)
	}

	return r.surface + "/" + objectKind(obj)
}

// objectKind names the kind of obj for the key of the limiter.
func objectKind(obj identity.Object) string {
	switch {
	case obj.IsServer():
		return "server"
	case obj.IsUnit():
		// The tool is in the kind: a stack and a workspace in one namespace
		// are different objects. The set of tools is fixed, so the keys stay
		// bounded; Clean cuts the text in any case.
		return "unit:" + Clean(obj.Tool(), maxSubjectBytes)
	case obj.IsCollection():
		return "collection"
	case obj.IsProfile():
		return "profile"
	case obj.IsProfileFolder():
		return "profile-folder"
	case obj.IsPrincipal():
		return "principal"
	case obj.IsCaller():
		return "caller"
	default:
		return "namespace"
	}
}

// reasonOf returns the reason text: the cleaned reason and route, and the
// number of refusals that the limiter held back before this entry. The route
// and the count come first in the budget, so a long reason gets shorter and
// they stay.
func reasonOf(req *http.Request, d Denial, suppressed int, network string) string {
	tail := ""

	if route := routeOf(req); route != "" {
		tail += " on " + route
	}

	if suppressed > 0 {
		tail += fmt.Sprintf("; %d further refusals since the last entry", suppressed)
	}

	// The entry opens the window of the aggregate key of a network: the client
	// of this refusal is the first client of the window, and the key counts the
	// later clients of the network.
	if network != "" {
		tail += "; counts the clients of network " + Clean(network, maxSubjectBytes) + " from now on"
	}

	limit := max(0, audit.MaxReasonLen-len(tail))

	var reason string
	if d.ReasonWithin != nil {
		reason = Clean(d.ReasonWithin(limit), limit)
	} else {
		reason = Clean(d.Reason, limit)
	}

	return Clean(reason+tail, audit.MaxReasonLen)
}

// routeOf returns the route of req: the matched pattern when the mux set one,
// else the method and the path. It never holds the query or a header value.
func routeOf(req *http.Request) string {
	if req == nil {
		return ""
	}

	if req.Pattern != "" {
		return Clean(req.Pattern, maxRouteBytes)
	}

	if req.URL == nil {
		return Clean(req.Method, maxRouteBytes)
	}

	return Clean(req.Method+" "+req.URL.Path, maxRouteBytes)
}

// flushEntry returns the entry that carries the count of refusals of one key
// that the limiter held back in a window that ended. The count of a namespace
// that does not exist, and the count of the aggregate key of a principal, go in
// the installation scope.
func flushEntry(pending denylimit.Pending) audit.Entry {
	if pending.Overflow {
		return overflowEntry(pending.Suppressed)
	}

	scope := pending.Key.Scope
	if pending.Key.Scope == unknownScope || pending.Key.Scope == denylimit.AggregateMark {
		scope = audit.ServerScope
	}

	e := baseEntry(scope, pending.Key.Principal, pending.Key.Action)
	e.Object = pending.Key.Kind
	e.JobID = pending.Key.Job()
	pending.Network = Clean(pending.Network, maxSubjectBytes)
	pending.First = Clean(pending.First, maxSubjectBytes)
	e.Reason = pending.Reason()

	return e
}

// overflowEntry returns the entry that stands for the refusals of principals
// that the limiter had no room to track.
func overflowEntry(suppressed int) audit.Entry {
	e := baseEntry(audit.ServerScope, suppressedSubject, "denials:suppressed")
	e.Object = "denials of untracked principals"
	e.Reason = denylimit.OverflowReason(suppressed)

	return e
}

// baseEntry returns a denied entry with no request data.
func baseEntry(scope namespace.Name, subject, action string) audit.Entry {
	return audit.Entry{
		At:            time.Now().UTC(),
		Namespace:     scope,
		Subject:       subject,
		IDPSubject:    "",
		TokenID:       "",
		Action:        action,
		Object:        "",
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.NormalizeChannel(""),
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeDenied,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// deniedEntry returns the entry of one refusal, with the outcome denied. The
// text of the principal and the object is cleaned and bounded.
func deniedEntry(
	ctx context.Context, req *http.Request, p identity.Principal, d Denial, scope namespace.Name,
) audit.Entry {
	action, obj := d.Action, d.Object

	// A caller of Record may have no request. The entry then has no address,
	// no user agent and the default channel. A request that the session
	// cookie signed in is the console, whatever its channel header says, as
	// in every other audit entry of a request.
	channel := audit.NormalizeChannel("")
	if req != nil {
		channel = sessionauth.AuditChannel(req, channelHeader)
	}

	facts := requestfacts.Read(req, channel)

	return audit.Entry{
		At:            time.Now().UTC(),
		Namespace:     scope,
		Subject:       Clean(p.Subject, maxSubjectBytes),
		IDPSubject:    "",
		TokenID:       Clean(p.TokenID, maxSubjectBytes),
		Action:        string(action),
		Object:        Clean(obj.String(), maxObjectBytes),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      facts.SourceIP(),
		UserAgent:     facts.UserAgent(),
		Channel:       facts.Channel(),
		Kind:          kindOf(action),
		Outcome:       audit.OutcomeDenied,
		RequestID:     requestid.FromContext(ctx),
		ObjectID:      Clean(obj.UnitID(), maxSubjectBytes),
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: principalKind(p.Kind),
		JobID:         jobOf(p),
		Origin:        nil,
	}
}

// kindOf returns the audit kind of the entry for the refused action.
func kindOf(action identity.Action) audit.Kind {
	switch {
	case action == identity.ActionUnitReadSecrets:
		return audit.KindReveal
	case action == identity.ActionProfileOpen:
		return audit.KindAccess
	case action == identity.ActionUnitWriteForced, action == identity.ActionUnitWriteUnlocked:
		return audit.KindOverride
	case strings.HasSuffix(string(action), ":read"):
		return audit.KindToolOperation
	default:
		return audit.KindChange
	}
}

// principalKind returns the kind of the principal for the denied entry. The
// audit log refuses an entry with a kind that it does not know, so an unknown
// kind is recorded as no kind. The denial is still written.
//
// Defense in depth: audit.Entry.Validate refuses an unknown kind too; this
// allowlist stays so that a principal from an authenticator outside this
// repository cannot make the denial entry fail to append.
func principalKind(k identity.Kind) string {
	if k.Known() {
		return string(k)
	}

	return ""
}
