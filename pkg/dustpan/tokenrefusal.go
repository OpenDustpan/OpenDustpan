package dustpan

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/clientip"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// tokenRefusalWriteTimeout bounds the audit write of one refusal.
const tokenRefusalWriteTimeout = 5 * time.Second

// unlistedReason is the reason of an entry when a refusal holds a reason that
// is not in accesstoken.Reasons.
const unlistedReason = "unlisted"

// The subjects of the entries of refused access tokens.
const (
	// tokenSubjectPrefix starts the subject of a token that has an ID.
	tokenSubjectPrefix = "token:"
	// unknownTokenSubject is the subject of a value that names no token.
	unknownTokenSubject = tokenSubjectPrefix + "unknown"
)

// unknownClient is the client and the network of a request with no address.
const unknownClient = "unknown"

// clientMark stands between the reason and the client in the kind of the key of
// a stored token. No reason and no client holds this mark.
const clientMark = " client "

// tokenRefusalAudit wraps the access token service under the failure gate. It
// writes the audit entries of the refusals of values of the form of a secret in
// the scope of the server, and never changes the answer.
//
// The limiter bounds the entries: a caller without a valid credential can
// repeat a refusal, and each entry is a write to the audit log. The first
// refusal of a key in a window writes its entry. The limiter counts each later
// refusal of the window, and the next entry of the key says how many refusals it
// stands for, so no refusal leaves the count.
//
// The queue runs the limiter and the write after the answer. Each decorator of
// the server has the same queue.
type tokenRefusalAudit struct {
	next      identity.Authenticator
	store     audit.ServerStore
	queue     *refusalQueue
	logger    *slog.Logger
	now       func() time.Time
	onFailure func()
}

var _ identity.Authenticator = tokenRefusalAudit{
	next: nil, store: nil, queue: nil, logger: nil, now: nil, onFailure: nil,
}

// noRefusalEntry is the key of withoutRefusalEntry.
type noRefusalEntry struct{}

// withoutRefusalEntry returns ctx for the second lookup of a token at the end of a
// body. The watch of the body has the one entry of that refusal written.
func withoutRefusalEntry(ctx context.Context) context.Context {
	return context.WithValue(ctx, noRefusalEntry{}, true)
}

// AuthenticateToken implements identity.Authenticator.
func (a tokenRefusalAudit) AuthenticateToken(ctx context.Context, raw string) (identity.Principal, error) {
	p, err := a.next.AuthenticateToken(ctx, raw)
	if err == nil {
		return p, nil
	}

	if ctx.Value(noRefusalEntry{}) != nil {
		return p, err
	}

	// A refusal that a middle layer wraps reaches the audit too. A rate-limit
	// answer, a store error and a value that is not a secret write no entry.
	refusal, ok := accesstoken.AsRefusal(err)
	if !ok || refusal.Reason == accesstoken.ReasonNotSecret {
		return p, err
	}

	// The entry holds the time and the address of the request. The steps from
	// here are the same for each refusal: they must not tell a caller whether the
	// value was a token once.
	entry, addr := a.entry(ctx, refusal), clientip.FromContext(ctx)

	lane := namedLane
	if entry.TokenID == "" {
		lane = unknownLane
	}

	a.queue.add(lane, func() {
		jobCtx, end := a.queue.hold(ctx)
		defer end()

		if !a.guarded(jobCtx, func() { a.write(jobCtx, addr, refusal, entry) }) {
			a.queue.countLost(lane)
		}
	}, func(lane refusalLane, count int) bool {
		jobCtx, end := a.queue.hold(ctx)
		defer end()

		return a.writeLost(jobCtx, lane, count)
	})

	return p, err
}

// writeLost writes the entry that stands for count refusals of lane.
func (a tokenRefusalAudit) writeLost(ctx context.Context, lane refusalLane, count int) bool {
	kept := false

	return a.guarded(ctx, func() { kept = a.append(ctx, a.lostEntry(lane, count)) }) && kept
}

// guarded runs work and reports whether it ended without a panic. No request
// waits for the work, so nothing else would stop a panic from ending the server.
// The log names the type of the panic value, because its text can hold data of
// the entry.
//
// Defense in depth: append guards the write to the store with it, so that the
// counts of the refusal go back to the limiter. The jobs of the queue use it
// again and do not rely on append: a panic in the limiter, or in the code that
// builds an entry, must not end the server either.
func (a tokenRefusalAudit) guarded(ctx context.Context, work func()) bool {
	ended := false

	func() {
		defer func() {
			if v := recover(); v != nil {
				a.logger.ErrorContext(ctx, "audit write of a refused access token panicked",
					slog.String("panic", fmt.Sprintf("%T", v)))
				a.failed()
			}
		}()

		work()

		ended = true
	}()

	return ended
}

// failed counts a failed audit write.
func (a tokenRefusalAudit) failed() {
	if a.onFailure != nil {
		a.onFailure()
	}
}

// write records refusal within the bound of the limiter. entry is the entry of
// the refusal alone.
func (a tokenRefusalAudit) write(
	ctx context.Context, addr netip.Addr, refusal *accesstoken.RefusalError, entry audit.Entry,
) {
	decision, giveBack := a.allow(addr, refusal)

	a.writePendings(ctx, decision.Flush)

	if !decision.Write {
		return
	}

	switch {
	case decision.Overflow:
		// The entry of the aggregate stands for this refusal too.
		entry = a.overflowEntry(decision.Suppressed + 1)
	default:
		entry.Reason += countText(decision)
	}

	if !a.append(ctx, entry) {
		giveBack()
	}
}

// allow asks the limiter about refusal. The function that it returns gives the
// write back when the append fails.
//
// The key of a refusal that names a token is the token, the reason and the
// client. A caller cannot make such keys at will, because only the secret of a
// stored token gives its ID. A value that names no token is keyed by its
// client, in the room of the limiter for clients that no credential verified.
// So a flood of guesses never hides the refusal of a stored token.
func (a tokenRefusalAudit) allow(
	addr netip.Addr, refusal *accesstoken.RefusalError,
) (denylimit.Decision, func()) {
	client, network := clientip.Client(addr), clientip.Network(addr)
	if client == "" || network == "" {
		client, network = unknownClient, unknownClient
	}

	var decision denylimit.Decision

	token := tokenSubjectOf(refusal.TokenID)
	key := denylimit.Key{
		Principal: client, Action: accesstoken.ActionAuthenticate, Kind: refusalReasonOf(refusal.Reason),
		Scope: audit.ServerScope,
	}

	if token.id == "" {
		decision = a.queue.limiter.AllowClient(key, network, 0)
	} else {
		key.Principal, key.Kind = token.subject, key.Kind+clientMark+client
		decision = a.queue.limiter.Allow(key)
	}

	return decision, func() { a.queue.limiter.Release(key, decision) }
}

// countText returns the end of the reason of the entry that opens the window of
// d: the count of the refusals that wrote no entry, and the network when the
// key counts the clients of a network.
func countText(d denylimit.Decision) string {
	text := ""
	if d.Suppressed > 0 {
		text = fmt.Sprintf("; %d further refusals since the last entry", d.Suppressed)
	}

	if d.Network != "" {
		text += "; counts the clients of network " + d.Network + " from now on"
	}

	return text
}

// flush waits for the queue and writes the counts that the limiter still holds.
// The server calls it once at shutdown. It ends when ctx ends, and logs the
// number of refusals that have no entry then. When ctx ends first, no job that
// waits writes to the store after the flush.
func (a tokenRefusalAudit) flush(ctx context.Context) {
	if !a.queue.wait(ctx) {
		a.queue.stop(ctx)
	}

	a.queue.writeLost(func(lane refusalLane, count int) bool { return a.writeLost(ctx, lane, count) })

	left := a.writePendings(ctx, a.queue.limiter.Drain()) + a.queue.unwritten()
	if left > 0 {
		a.logger.ErrorContext(ctx, "refusals of access tokens have no audit entry", slog.Int("refusals", left))
	}
}

// writePendings writes one entry for each count of pendings. At the first entry
// that the store does not keep, it gives that count and the rest back to the
// limiter: a store that fails must not hold the request for one timeout for
// each count.
//
// It stops when ctx ends too, and returns the number of refusals that it gave
// back.
func (a tokenRefusalAudit) writePendings(ctx context.Context, pendings []denylimit.Pending) int {
	for i := range pendings {
		if ctx.Err() == nil && a.append(ctx, a.pendingEntry(pendings[i])) {
			continue
		}

		a.queue.limiter.Hold(pendings[i:])

		left := 0
		for j := range pendings[i:] {
			left += pendings[i+j].Suppressed
		}

		return left
	}

	return 0
}

// pendingEntry returns the entry of the count of a window that ended with no
// later refusal of its key.
func (a tokenRefusalAudit) pendingEntry(p denylimit.Pending) audit.Entry {
	if p.Overflow {
		return a.overflowEntry(p.Suppressed)
	}

	// The key of a token holds the subject of the token as its principal, and the
	// client after the reason in its kind. The aggregate key of a token holds no
	// client. Any other key holds the client or the network as its principal.
	token, client := tokenSubjectOf(""), p.Key.Principal

	kind, tokenClient, _ := strings.Cut(p.Key.Kind, clientMark)
	if id, ok := strings.CutPrefix(p.Key.Principal, tokenSubjectPrefix); ok {
		token, client = tokenSubjectOf(id), tokenClient
	}

	e := a.baseEntry(token)

	reason := ""
	if kind != denylimit.AggregateMark && p.Network == "" {
		reason = kind + "; "
	}

	e.Reason = fmt.Sprintf(
		"%s%d further refusals in the last window were not recorded one by one", reason, p.Suppressed,
	)

	switch {
	case p.Network != "":
		e.Reason = fmt.Sprintf(
			"%d further refusals of clients of network %s were not recorded one by one; first client %s",
			p.Suppressed, p.Network, p.First,
		)
	case client != "" && client != denylimit.AggregateMark && client != unknownClient:
		e.Reason += "; client " + client

		// An IPv6 client is a prefix, which is not an address.
		if addr, err := netip.ParseAddr(client); err == nil {
			e.SourceIP = addr.String()
		}
	default:
	}

	return e
}

// overflowEntry returns the entry that stands for count refusals of clients that
// the limiter had no room to track.
func (a tokenRefusalAudit) overflowEntry(count int) audit.Entry {
	e := a.baseEntry(tokenSubjectOf(""))
	e.Reason = fmt.Sprintf("%d refusals were not recorded one by one: too many clients in one window", count)

	return e
}

// lostEntry returns the entry that stands for count refusals that found lane
// full.
func (a tokenRefusalAudit) lostEntry(lane refusalLane, count int) audit.Entry {
	values := "stored tokens"
	if lane == unknownLane {
		values = "unknown values"
	}

	e := a.baseEntry(tokenSubjectOf(""))
	e.Reason = fmt.Sprintf(
		"%d refusals of %s were not recorded one by one: the audit log was too slow, or a write failed", count, values,
	)

	return e
}

// append writes e and reports whether the store kept it. A failed write is
// logged and counted: the refusal stays. A store that panics is a failed write.
func (a tokenRefusalAudit) append(ctx context.Context, e audit.Entry) bool {
	kept := false

	return a.guarded(ctx, func() { kept = a.appendEntry(ctx, e) }) && kept
}

// appendEntry writes e within its timeout.
func (a tokenRefusalAudit) appendEntry(ctx context.Context, e audit.Entry) bool {
	writeCtx, cancel := context.WithTimeout(ctx, tokenRefusalWriteTimeout)
	defer cancel()

	if _, err := a.store.AppendServer(writeCtx, e); err != nil {
		a.logger.ErrorContext(ctx, "audit write of a refused access token failed",
			slog.String("reason", e.Reason), slog.Any("error", err))

		a.failed()

		return false
	}

	return true
}

// refusalReasonOf returns the text of reason, which is in the closed list.
func refusalReasonOf(reason accesstoken.Reason) string {
	if !reason.Valid() {
		return unlistedReason
	}

	return string(reason)
}

// tokenSubject is the subject and the token ID of an entry.
type tokenSubject struct{ subject, id string }

// tokenSubjectOf returns the subject and the token ID of an entry for the token
// ID id. The subject of an ID that is not of the token ID form is
// unknownTokenSubject, and its ID is empty.
//
// Defense in depth: the token service makes each ID with its own prefix and
// random letters and digits, and the store keeps only the ID that the service
// made. This check does not rely on either of them: an ID that is not of the
// token ID form never reaches the entry, so a store that returns other text
// cannot forge a field or a line in a log that reads the entry. Both audit
// fields use the same checked ID.
func tokenSubjectOf(id string) tokenSubject {
	if !accesstoken.ValidID(id) {
		return tokenSubject{subject: unknownTokenSubject, id: ""}
	}

	return tokenSubject{subject: tokenSubjectPrefix + id, id: id}
}

// entry builds the audit entry of refusal. It holds the reason from the closed
// list, the token ID and the request data, and never the raw value.
func (a tokenRefusalAudit) entry(ctx context.Context, refusal *accesstoken.RefusalError) audit.Entry {
	e := a.baseEntry(tokenSubjectOf(refusal.TokenID))

	req := requestOf(ctx)
	e.SourceIP, e.RequestID = req.SourceIP, req.RequestID
	e.Reason = refusalReasonOf(refusal.Reason)

	return e
}

// baseEntry returns the entry of a refusal with no request data and no reason.
func (a tokenRefusalAudit) baseEntry(token tokenSubject) audit.Entry {
	return audit.Entry{
		At:         a.now().UTC(),
		Namespace:  audit.ServerScope,
		Subject:    token.subject,
		IDPSubject: "",
		TokenID:    token.id,
		Action:     accesstoken.ActionAuthenticate,
		Object:     audit.ServerScope.String(),
		ObjectID:   "",
		Version:    "",
		ValuePath:  "",
		ValueCount: nil,
		Changes:    nil,
		SourceIP:   "",
		UserAgent:  "",
		Channel:    audit.ChannelAPI,
		Kind:       audit.KindChange,
		Outcome:    audit.OutcomeDenied,
		RequestID:  "",
		PrevHash:   "", Hash: "", Sequence: 0, FenceVersion: 0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}
