package runnerapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/clientip"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

const (
	// unverifiedSubject is the subject of the entry of a refused handoff token
	// when no runner proved its key: a launcher has no identity before its
	// session opens.
	unverifiedSubject = "unverified-launcher"
	// handoffAuditTimeout bounds the append of the entry of one refusal. The
	// append runs after the request context is done too, so a client that
	// closes the connection cannot make an entry get lost.
	handoffAuditTimeout = 5 * time.Second
	// handoffKeyKind starts the Kind of the limiter key of a handoff refusal.
	handoffKeyKind = "runner:handoff:"
)

// recordUnverifiedHandoffRefusal writes the entry of a refused exchange of a
// handoff token, when err is a refusal of a token or a claim. The request body
// has no runner ID and names no runner before the session opens, so the entry
// holds no runner ID and lands in the installation scope.
func (h *Handler) recordUnverifiedHandoffRefusal(ctx context.Context, r *http.Request, err error) {
	ref, ok := runner.NewHandoffRefusal(err)
	if !ok {
		return
	}

	h.recordHandoffRefusal(ctx, r, &ref, "")
}

// recordHandoffRefusal writes the audit entry of ref. It runs after the refused
// store call, outside its transaction, which rolled back. It returns nothing:
// the refusal stays a refusal when the append fails (fail closed), and the
// failure is logged and counted. The entry never holds the token, its hash or
// the text of an error.
//
// ns is the namespace of a verified runner. It is empty for an unverified
// request, whose entry lands in the installation scope.
func (h *Handler) recordHandoffRefusal(
	ctx context.Context, r *http.Request, ref *runner.HandoffRefusal, ns namespace.Name,
) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), handoffAuditTimeout)
	defer cancel()

	// Any caller can reach the exchange route with no credential, so the
	// entries need a bound. The key holds the client address, the reason and
	// the scope. The limiter bounds its own number of keys.
	key := denylimit.Key{
		Principal: "",
		Action:    string(runner.AuditRules()[ref.Event()].Action),
		Kind:      handoffKeyKind + string(ref.Reason),
		Scope:     handoffScope(ns),
	}

	var decision denylimit.Decision
	if ref.Verified && runner.ValidRunnerID(ref.Runner) {
		key.Principal = ref.Runner
		decision = h.limiter.Allow(key)
	} else {
		decision = h.allowClient(key, clientip.String(r))
	}

	// The counts of earlier windows go out after the entry of this refusal, so a
	// slow store cannot use up the time of that entry. Each flush write has its
	// own timeout.
	defer h.flushHandoffPending(ctx, r, decision.Flush)

	if !decision.Write {
		// The refusal stays and no entry is written. The counter says how many
		// entries the limit dropped.
		if h.onHandoffSuppressed != nil {
			h.onHandoffSuppressed()
		}

		return
	}

	if decision.Overflow {
		// The table is full: this entry stands for the refusals of all keys
		// beyond the bound, with their count.
		if appendErr := h.appendServerEntry(ctx, handoffOverflowEntry(h.now(), decision.Suppressed)); appendErr != nil {
			h.limiter.Release(key, decision)
			h.handoffAppendFailed(ctx, appendErr)
		}

		return
	}

	if appendErr := h.appendHandoffRefusal(ctx, r, ref, ns, decision); appendErr != nil {
		// Give the write back, so the next refusal of this key writes an entry.
		h.limiter.Release(key, decision)
		h.handoffAppendFailed(ctx, appendErr)
	}
}

// allowClient asks the limiter for a request that no credential verified, from
// the client address addr. The keys of such clients have a part of the table of
// their own. So a client with many addresses cannot fill the table, and the
// reports of the sessions keep their room.
//
// Defense in depth: the client address parser returns a parsed IP address
// only; refusal.ClientKey cleans and bounds any other text, so a new source of
// addr cannot put CR, LF or an unbounded value into the key.
func (h *Handler) allowClient(key denylimit.Key, addr string) denylimit.Decision {
	key.Principal = refusal.ClientKey(addr)

	return h.limiter.AllowClient(key, refusal.ClientNetwork(addr), 0)
}

// handoffAppendFailed logs and counts an append that failed. The log holds the
// cause by its type, never the text of the error.
func (h *Handler) handoffAppendFailed(ctx context.Context, appendErr error) {
	faultlog.LogFault(ctx, h.logger, "audit append failed for a refused handoff token", faultlog.Cause(appendErr),
		"runnerapi.handoff-refused")

	if h.onAuditErr != nil {
		h.onAuditErr()
	}
}

// flushHandoffPending writes one entry for each count that the limiter held back
// in a window that ended. The keys can come from other adapters that share the
// limiter, so each entry lands in the installation scope. A failed append logs
// and counts the failure, and the limiter keeps that count and the rest for a
// later flush.
func (h *Handler) flushHandoffPending(ctx context.Context, r *http.Request, pending []denylimit.Pending) {
	if len(pending) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), handoffAuditTimeout)
	defer cancel()

	for i := range pending {
		if ctx.Err() != nil {
			h.limiter.Hold(pending[i:])

			return
		}

		if err := h.appendServerEntry(ctx, h.handoffPendingEntry(r, &pending[i])); err != nil {
			h.handoffAppendFailed(ctx, err)
			h.limiter.Hold(pending[i:])

			return
		}
	}
}

// appendServerEntry appends e in the installation scope.
func (h *Handler) appendServerEntry(ctx context.Context, e audit.Entry) error {
	ss, ok := h.audit.(audit.ServerStore)
	if !ok {
		return errNoServerAudit
	}

	if _, err := ss.AppendServer(ctx, e); err != nil {
		return fmt.Errorf("append installation entry: %w", err)
	}

	return nil
}

// handoffPendingEntry returns the entry for the count of one key of the
// limiter. It names no request: the count stands for earlier requests.
func (h *Handler) handoffPendingEntry(r *http.Request, p *denylimit.Pending) audit.Entry {
	if p.Overflow {
		return handoffOverflowEntry(h.now(), p.Suppressed)
	}

	e := h.entry(r, audit.ServerScope, refusal.Clean(p.Key.Principal, maxSessionID),
		runner.AuditRules()[runner.EventHandoffRefused], h.now())
	e.SourceIP, e.UserAgent, e.Channel = "", "", audit.NormalizeChannel("")
	e.Action = refusal.Clean(p.Key.Action, audit.MaxReasonLen)
	e.Object = refusal.Clean(p.Key.Kind, audit.MaxReasonLen)
	e.Outcome = audit.OutcomeDenied
	e.JobID = refusal.Clean(p.Key.Job(), audit.MaxJobIDLen)
	e.Reason = p.Reason()

	return e
}

// handoffOverflowEntry returns the entry that stands for the refusals of keys
// that the limiter had no room to track.
func handoffOverflowEntry(at time.Time, suppressed int) audit.Entry {
	return audit.Entry{
		At: at, Namespace: audit.ServerScope, Subject: "denial-limiter", IDPSubject: "", TokenID: "",
		Action: "denials:suppressed", Object: "denials of untracked principals", Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.NormalizeChannel(""),
		Kind: audit.KindChange, Outcome: audit.OutcomeDenied, RequestID: "", ObjectID: "", PrevHash: "", Hash: "",
		Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "",
		Reason: denylimit.OverflowReason(suppressed),
		Origin: nil,
	}
}

// recordHandoffClaimRefusal writes the entry of a refused request for the
// handoff token of a claim, by a runner that the proof of its key
// authenticated. Only a lost claim is a refusal: another error (an unknown
// operation, an unavailable store) writes nothing.
func (h *Handler) recordHandoffClaimRefusal(ctx context.Context, r *http.Request, err error, rn *runner.Runner) {
	// Defense in depth: NewVerifiedHandoffRefusal classifies err again and
	// returns false for an error that is not a refusal. This pre-filter stays
	// so that a later change of that classifier cannot make an unavailable
	// store write a refusal entry. It does not rely on that classifier.
	if !errors.Is(err, runner.ErrClaimLost) {
		return
	}

	if ref, ok := runner.NewVerifiedHandoffRefusal(err, rn.ID); ok {
		h.recordHandoffRefusal(ctx, r, &ref, rn.Namespace)
	}
}

// endRefusalKeyKind starts the Kind of the limiter key of an unverified exit
// report refusal.
const endRefusalKeyKind = "runner:step-end:"

// recordUnverifiedEndRefusal writes the entry of an exit report that the
// session layer refused before the proof check, or at it, for the reason why.
// No proof authenticated the request, so the entry holds the session ID only
// as a short hash, an unverified mark, no runner, no claim, no job and no token
// text, and lands in the installation scope. sessionID is empty when no subject
// is parsed and inside the bounds: the entry then holds no hash. It returns
// nothing: the refusal stays when the limiter denies the entry or the append
// fails (fail closed), and a failure is logged and counted. addr is the client
// address of r. The entry has its own context, so a client that closes the
// request before the append does not remove the entry.
func (h *Handler) recordUnverifiedEndRefusal(ctx context.Context, r *http.Request, addr, why, sessionID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), handoffAuditTimeout)
	defer cancel()

	// Any caller can send a request that this route refuses, so the entries need
	// a bound. The key holds the client address, the action, the reason and the
	// scope.
	key := denylimit.Key{
		Principal: "",
		Action:    string(actionStepEndRefused),
		Kind:      endRefusalKeyKind + why,
		Scope:     handoffScope(""),
	}

	decision := h.allowClient(key, addr)

	defer h.flushHandoffPending(ctx, r, decision.Flush)

	if !decision.Write {
		if h.onHandoffSuppressed != nil {
			h.onHandoffSuppressed()
		}

		return
	}

	if decision.Overflow {
		if appendErr := h.appendServerEntry(ctx, handoffOverflowEntry(h.now(), decision.Suppressed)); appendErr != nil {
			h.limiter.Release(key, decision)
			h.handoffAppendFailed(ctx, appendErr)
		}

		return
	}

	e := h.unverifiedEndRefusalEntry(r, addr, why, sessionID, decision)
	if appendErr := h.appendServerEntry(ctx, e); appendErr != nil {
		h.limiter.Release(key, decision)
		h.handoffAppendFailed(ctx, appendErr)
	}
}

// unverifiedEndRefusalEntry returns the entry of an exit report refused for the
// reason why before the proof check, or at it. It has the session hash only
// when sessionID is not empty. addr is the client address of r.
func (h *Handler) unverifiedEndRefusalEntry(
	r *http.Request,
	addr, why, sessionID string,
	d denylimit.Decision,
) audit.Entry {
	e := h.entry(r, audit.ServerScope, unverifiedSubject, runner.AuditRules()[runner.EventHandoffRefused], h.now())
	// Defense in depth: the client address parser returns a parsed IP address
	// only; this cleaning stays so that a new source of addr cannot put CR, LF
	// or an unbounded value into the entry. It does not rely on the cleaning of
	// the limiter key.
	e.SourceIP = refusal.Clean(addr, maxSessionID)
	e.Action = string(actionStepEndRefused)
	e.Object = audit.ServerScope.String()
	e.Outcome = audit.OutcomeDenied
	e.Reason = why
	e.Changes = []audit.Change{auditChange(changeReason, why)}

	if sessionID != "" {
		e.Changes = append(e.Changes, auditChange("session", sha256Hex(sessionID)[:sessionLogHash]))
	}

	e.Changes = append(e.Changes, auditChange("sessionVerified", "false"))

	e.Changes = append(e.Changes, limitChanges(d)...)

	return e
}

// limitChanges returns the changes that say what an entry stands for: the number
// of earlier refusals that no entry carries, and the network when the entry
// stands for each client of it.
func limitChanges(d denylimit.Decision) []audit.Change {
	var changes []audit.Change

	if d.Suppressed > 0 {
		changes = append(changes, auditChange("suppressed", strconv.Itoa(d.Suppressed)))
	}

	if d.Network != "" {
		changes = append(changes, auditChange("network", d.Network))
	}

	return changes
}

// auditChange returns the change of key to value, with no old value.
func auditChange(key, value string) audit.Change {
	return audit.Change{Key: key, Old: nil, New: value, Layer: "", TakesEffect: ""}
}

// appendHandoffRefusal appends the entry of ref in the namespace ns, or in the
// installation scope when ns is empty or does not exist.
func (h *Handler) appendHandoffRefusal(
	ctx context.Context, r *http.Request, ref *runner.HandoffRefusal, ns namespace.Name, d denylimit.Decision,
) error {
	// Fail closed to the installation scope: with no namespace reader, the
	// entry still lands somewhere an administrator reads.
	if ns != "" && h.namespaces != nil {
		n, err := h.namespaces.Get(ctx, ns)

		switch {
		case err == nil:
			if _, err = h.audit.Append(ctx, n.Fence(), h.handoffRefusalEntry(r, ref, ns, d)); err != nil {
				return fmt.Errorf("append entry: %w", err)
			}

			return nil
		case !errors.Is(err, namespace.ErrNotFound):
			return fmt.Errorf("read namespace: %w", err)
		}
	}

	ss, ok := h.audit.(audit.ServerStore)
	if !ok {
		return errNoServerAudit
	}

	if _, err := ss.AppendServer(ctx, h.handoffRefusalEntry(r, ref, audit.ServerScope, d)); err != nil {
		return fmt.Errorf("append installation entry: %w", err)
	}

	return nil
}

// errNoServerAudit reports an audit store that cannot write the installation
// scope.
var errNoServerAudit = errors.New("audit store has no installation scope")

// handoffScope returns the scope part of the limiter key of ns.
func handoffScope(ns namespace.Name) namespace.Name {
	if ns == "" {
		return audit.ServerScope
	}

	return ns
}

// handoffRefusalEntry returns the entry of ref in the scope. Its outcome is
// denied and its reason is the reason code. d is the decision of the limiter,
// with the count of the earlier refusals of this key that no entry carries.
func (h *Handler) handoffRefusalEntry(
	r *http.Request, ref *runner.HandoffRefusal, scope namespace.Name, d denylimit.Decision,
) audit.Entry {
	rule := runner.AuditRules()[ref.Event()]

	// Defense in depth: runner.NewVerifiedHandoffRefusal checks the form of
	// the runner ID too. This allowlist check stays so that a refusal built
	// without that constructor, even with Verified set, cannot put a token or
	// other text in the subject or the changes. It does not rely on that
	// constructor. An ID that fails the check gives an empty runner and the
	// unverified subject.
	runnerID := ""
	if runner.ValidRunnerID(ref.Runner) {
		runnerID = ref.Runner
	}

	subject := unverifiedSubject
	if ref.Verified && runnerID != "" {
		subject = runnerID
	}

	e := h.entry(r, scope, subject, rule, h.now())
	e.Outcome = audit.OutcomeDenied
	e.Reason = string(ref.Reason)

	if scope == audit.ServerScope {
		e.Object = audit.ServerScope.String()
	} else {
		e.Object = identity.NamespaceObject(scope).String()
	}

	e.Changes = []audit.Change{
		{Key: changeEvent, Old: nil, New: string(ref.Event()), Layer: "", TakesEffect: ""},
		{Key: changeReason, Old: nil, New: string(ref.Reason), Layer: "", TakesEffect: ""},
		{Key: "runner", Old: nil, New: runnerID, Layer: "", TakesEffect: ""},
		{Key: "runnerVerified", Old: nil, New: strconv.FormatBool(ref.Verified), Layer: "", TakesEffect: ""},
	}

	e.Changes = append(e.Changes, limitChanges(d)...)

	return e
}

// recordHandoffReplacement writes the entry of a new handoff token tok that
// replaced an earlier token of its claim: the runner, the claim, and the state
// and the expiry of the earlier token. The replacement comes first. When the
// append fails, the error is logged and returned, the answer holds no token,
// and the earlier token stays void. The entry never holds a token or its hash.
// The append uses a context that the end of the request does not stop.
func (h *Handler) recordHandoffReplacement(
	r *http.Request, rn *runner.Runner, tok *runner.HandoffToken, old runner.HandoffReplacement,
) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), handoffAuditTimeout)
	defer cancel()

	err := h.appendHandoffReplacement(ctx, r, rn, tok, old)
	if err != nil {
		faultlog.LogFault(ctx, h.logger, "audit append failed for a replaced handoff token, and the replacement stays",
			faultlog.Cause(err), "runnerapi.handoff-replaced")

		if h.onAuditErr != nil {
			h.onAuditErr()
		}
	}

	return err
}

func (h *Handler) appendHandoffReplacement(
	ctx context.Context, r *http.Request, rn *runner.Runner, tok *runner.HandoffToken, old runner.HandoffReplacement,
) error {
	fence, err := h.fenceOf(r.WithContext(ctx), rn.Namespace)
	if err != nil {
		return err
	}

	e := h.entry(r, rn.Namespace, rn.ID, runner.AuditRules()[runner.EventHandoffReplaced], tok.IssuedAt)
	e.Outcome = audit.OutcomeSuccess
	e.Changes = []audit.Change{
		auditChange(changeEvent, string(runner.EventHandoffReplaced)),
		auditChange(changeOperation, tok.Operation),
		auditChange("sessionKind", string(tok.Kind)),
		auditChange("replacedState", string(old.State)),
		auditChange("replacedExpiresAt", old.ExpiresAt.UTC().Format(time.RFC3339)),
	}

	if _, err = h.audit.Append(ctx, fence, e); err != nil {
		return fmt.Errorf("append entry of a replaced handoff token: %w", err)
	}

	return nil
}
