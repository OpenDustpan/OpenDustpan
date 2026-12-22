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

// tokenRefusalAudit wraps the access token service under the failure gate. It
// writes the audit entries of the refusals of values of the form of a secret in
// the scope of the server, and never changes the answer.
//
// The limiter bounds the entries: a caller without a valid credential can
// repeat a refusal, and each entry is a write to the audit log. The first
// refusal of a key in a window writes its entry. The limiter counts each later
// refusal of the window, and the next entry of the key says how many refusals it
// stands for, so no refusal leaves the count. The server gives a limiter to
// each decorator. With no limiter, each refusal writes its entry.
type tokenRefusalAudit struct {
	next      identity.Authenticator
	store     audit.ServerStore
	limiter   *denylimit.Limiter
	logger    *slog.Logger
	now       func() time.Time
	onFailure func()
}

var _ identity.Authenticator = tokenRefusalAudit{
	next: nil, store: nil, limiter: nil, logger: nil, now: nil, onFailure: nil,
}

// AuthenticateToken implements identity.Authenticator.
func (a tokenRefusalAudit) AuthenticateToken(ctx context.Context, raw string) (identity.Principal, error) {
	p, err := a.next.AuthenticateToken(ctx, raw)
	if err == nil {
		return p, nil
	}

	// A refusal that a middle layer wraps reaches the audit too. A rate-limit
	// answer, a store error and a value that is not a secret write no entry.
	refusal, ok := accesstoken.AsRefusal(err)
	if !ok || refusal.Reason == accesstoken.ReasonNotSecret {
		return p, err
	}

	a.write(ctx, refusal)

	return p, err
}

// write records refusal within the bound of the limiter.
func (a tokenRefusalAudit) write(ctx context.Context, refusal *accesstoken.RefusalError) {
	if a.limiter == nil {
		a.append(ctx, a.entry(ctx, refusal))

		return
	}

	decision, giveBack := a.allow(ctx, refusal)

	a.writePendings(ctx, decision.Flush)

	if !decision.Write {
		return
	}

	entry := a.entry(ctx, refusal)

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
	ctx context.Context, refusal *accesstoken.RefusalError,
) (denylimit.Decision, func()) {
	addr := clientip.FromContext(ctx)

	client, network := clientip.Client(addr), clientip.Network(addr)
	if client == "" || network == "" {
		client, network = unknownClient, unknownClient
	}

	var decision denylimit.Decision

	token := tokenSubjectOf(refusal.TokenID)
	key := denylimit.Key{
		Principal: client, Action: accesstoken.ActionAuthenticate, Kind: refusalReasonOf(refusal.Reason),
		Scope: audit.ServerScope.String(),
	}

	if token.id == "" {
		decision = a.limiter.AllowClient(key, network, 0)
	} else {
		key.Principal, key.Scope = token.subject, client
		decision = a.limiter.Allow(key)
	}

	return decision, func() { a.limiter.Release(key, decision) }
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

// flush writes the counts that the limiter still holds. The server calls it
// once at shutdown.
func (a tokenRefusalAudit) flush(ctx context.Context) {
	if a.limiter == nil {
		return
	}

	a.writePendings(ctx, a.limiter.Drain())
}

// writePendings writes one entry for each count of pendings. At the first entry
// that the store does not keep, it gives that count and the rest back to the
// limiter: a store that fails must not hold the request for one timeout for
// each count.
func (a tokenRefusalAudit) writePendings(ctx context.Context, pendings []denylimit.Pending) {
	for i := range pendings {
		if !a.append(ctx, a.pendingEntry(pendings[i])) {
			a.limiter.Hold(pendings[i:])

			return
		}
	}
}

// pendingEntry returns the entry of the count of a window that ended with no
// later refusal of its key.
func (a tokenRefusalAudit) pendingEntry(p denylimit.Pending) audit.Entry {
	if p.Overflow {
		return a.overflowEntry(p.Suppressed)
	}

	// The key of a token holds the subject of the token as its principal and the
	// client as its scope. Any other key holds the client or the network as its
	// principal.
	token, client := tokenSubjectOf(""), p.Key.Principal
	if id, ok := strings.CutPrefix(p.Key.Principal, tokenSubjectPrefix); ok {
		token, client = tokenSubjectOf(id), p.Key.Scope
	}

	e := a.baseEntry(token)

	reason := ""
	if p.Key.Kind != denylimit.AggregateMark && p.Network == "" {
		reason = p.Key.Kind + "; "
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
	case client != denylimit.AggregateMark && client != unknownClient:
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

// append writes e and reports whether the store kept it. A failed write is
// logged and counted: the refusal stays.
func (a tokenRefusalAudit) append(ctx context.Context, e audit.Entry) bool {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenRefusalWriteTimeout)
	defer cancel()

	if _, err := a.store.AppendServer(writeCtx, e); err != nil {
		a.logger.ErrorContext(ctx, "audit write of a refused access token failed",
			slog.String("reason", e.Reason), slog.Any("error", err))

		if a.onFailure != nil {
			a.onFailure()
		}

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
