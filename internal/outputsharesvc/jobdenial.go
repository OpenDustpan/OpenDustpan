package outputsharesvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// limiterSubject is the subject of an entry that carries the count of
// denials that a limiter held back, and that no single caller made.
const limiterSubject = "denial-limiter"

// maxEntryIDBytes bounds a stable ID from a request path in an audit entry.
const maxEntryIDBytes = 128

// invalidPathValue stands in an audit entry for a path value that is not a
// valid name or ID. The entry never holds request text that failed its check.
const invalidPathValue = "(invalid)"

// unknownPathValue stands in an audit entry for the namespace of a request
// path that names no namespace.
const unknownPathValue = "(unknown)"

// jobKey returns the key of the denial budget of the job token of p. The scope
// is the namespace of the job, where the count of an ended window goes. It is
// empty when the job is not known; that count then goes to the installation.
func jobKey(p identity.Principal, jobNamespace namespace.Name) denylimit.Key {
	return denylimit.Key{
		Principal: p.JobTokenID(),
		Action:    string(identity.ActionUnitReadOutputs),
		Kind:      "job",
		Scope:     jobNamespace.String(),
	}
}

// withSuppressed returns reason with the count of the denials that the limiter
// held back since the last entry of the key. The count stays in the reason
// when the reason must get shorter.
func withSuppressed(reason string, suppressed int) string {
	if suppressed <= 0 {
		return reason
	}

	tail := fmt.Sprintf("; %d further refusals since the last entry", suppressed)
	if room := audit.MaxReasonLen - len(tail); len(reason) > room {
		reason = reason[:max(0, room)]
	}

	return reason + tail
}

// writeLimited writes the denied entry through limiter. It also writes the
// counts of the keys whose window ended, so that no denial leaves its count. It
// returns ErrJobReadLimited when the limiter holds the entry back, and
// ErrJobReadAudit when the append fails. A namespace of the entry that does not
// exist gives no entry and no error.
func (c *Checker) writeLimited(
	ctx context.Context,
	limiter *denylimit.Limiter,
	key denylimit.Key,
	entry audit.Entry,
) error {
	decision := limiter.Allow(key)
	defer c.flushPending(ctx, decision.Flush)

	if !decision.Write {
		return ErrJobReadLimited
	}

	if decision.Overflow {
		entry = limiterEntry(c.now(), audit.ServerScope, "denials of untracked principals", fmt.Sprintf(
			"%d refusals were not recorded one by one: too many principals in one window", decision.Suppressed,
		))
	} else {
		entry.Reason = withSuppressed(entry.Reason, decision.Suppressed)
	}

	err := c.appendEntry(ctx, entry)
	if errors.Is(err, namespace.ErrNotFound) {
		return nil
	}

	if err != nil {
		// Give the write back, so the next denial of this key writes an entry
		// and a failed append never hides the denials of its window.
		limiter.Release(key, decision)

		return ErrJobReadAudit
	}

	return nil
}

// flushPending writes one entry for each key whose window ended with denials
// that no entry carries yet. A failed write is logged; the count is lost only
// then, and the log says so.
func (c *Checker) flushPending(ctx context.Context, pending []denylimit.Pending) {
	for i := range pending {
		p := &pending[i]
		scope := namespace.Name(p.Key.Scope)
		if p.Overflow || scope == "" || p.Key.Scope == denylimit.AggregateMark {
			scope = audit.ServerScope
		}

		e := limiterEntry(c.now(), scope, p.Key.Kind, fmt.Sprintf(
			"%d further refusals of %s in the last window were not recorded one by one",
			p.Suppressed, ident.Echo(p.Key.Principal),
		))
		e.JobID = p.Key.Job()

		err := c.appendEntry(ctx, e)
		if errors.Is(err, namespace.ErrNotFound) {
			e.Namespace = audit.ServerScope
			err = c.appendEntry(ctx, e)
		}

		if err != nil {
			c.logger.WarnContext(ctx, "audit entry of the count of denied output reads failed",
				slog.Int("suppressed", p.Suppressed))
		}
	}
}

// limiterEntry returns a denied entry that the limiter makes, with no request
// data.
func limiterEntry(at time.Time, scope namespace.Name, object, reason string) audit.Entry {
	return audit.Entry{
		At:            at.UTC(),
		Namespace:     scope,
		Subject:       limiterSubject,
		IDPSubject:    "",
		TokenID:       "",
		Action:        string(identity.ActionUnitReadOutputs),
		Object:        object,
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.NormalizeChannel(""),
		Kind:          audit.KindToolOperation,
		Outcome:       audit.OutcomeDenied,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        reason,
		Origin:        nil,
	}
}

// errNoServerStore reports an entry of the installation scope and an audit
// store that cannot write that scope.
var errNoServerStore = errors.New("the audit store cannot write the installation scope")

// appendEntry writes e in its namespace, or in the installation scope. It
// returns an error that wraps namespace.ErrNotFound when the namespace of e
// does not exist.
func (c *Checker) appendEntry(ctx context.Context, e audit.Entry) error {
	if e.Namespace == audit.ServerScope {
		ss, ok := c.audit.(audit.ServerStore)
		if !ok {
			return errNoServerStore
		}

		if _, err := ss.AppendServer(ctx, e); err != nil {
			return fmt.Errorf("append installation entry: %w", err)
		}

		return nil
	}

	ns, err := c.namespaces.Get(ctx, e.Namespace)
	if err != nil {
		return fmt.Errorf("read namespace %s: %w", e.Namespace, err)
	}

	if _, err := c.audit.Append(ctx, ns.Fence(), e); err != nil {
		return fmt.Errorf("append entry: %w", err)
	}

	return nil
}

// jobRefusal is the check that refused a job read and, for a job of a trigger,
// the class of the cause.
type jobRefusal struct {
	check string
	cause triggerDenialError
}

// writeJobRefusal writes the denied entry of a job read that a check refuses
// before the checker can name a producer: a job that is not live, a unit of
// another namespace than the job, or a unit that does not exist. The caller
// answers the same 404 in each case, and nothing of the entry reaches the job.
//
// The entry goes to the namespace of the request path when it exists: its
// administrators own the outputs that the job tried to read. Else it goes to
// the namespace of the job, and else to the installation. It names the job,
// the token ID, the path namespace and unit ID, and the check. For a job of a
// trigger it also names the class cause. An empty cause adds nothing.
func (c *Checker) writeJobRefusal(
	ctx context.Context,
	p identity.Principal,
	pathNamespace, unitID string,
	refusal jobRefusal,
) {
	if c.jobs == nil {
		return
	}

	// The write outlives the request: a canceled request must not lose the
	// entry of the denial.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), denialWriteTimeout)
	defer cancel()

	var jobNamespace namespace.Name
	if u, err := c.jobUnit(ctx, p); err == nil {
		jobNamespace = u.Namespace()
	}

	// The path values are request text: check each one against its
	// allowlist before it goes into an entry.
	path, pathOK, pathText := pathNamespaceText(pathNamespace)

	idText := invalidPathValue
	if ident.Valid(unitID, maxEntryIDBytes) {
		idText = unitID
	}

	jobText := invalidPathValue
	if ident.Valid(p.JobTokenID(), audit.MaxJobIDLen) {
		jobText = p.JobTokenID()
	}

	e := c.readEntry(p, identity.Object{})
	withRequestFacts(ctx, &e)
	e.Object = "unit:" + pathText + "/" + idText
	e.ObjectID = ""
	if idText != invalidPathValue {
		e.ObjectID = idText
	}
	if jobText != invalidPathValue {
		e.JobID = jobText
	}
	e.Reason = fmt.Sprintf("%s%s for job %s on unit %s of namespace %s",
		denialReasonPrefix, refusal.check, jobText, idText, pathText)
	if refusal.cause != "" {
		e.Reason += ": " + string(refusal.cause)
	}
	candidates := []namespace.Name{jobNamespace}
	if pathOK {
		candidates = []namespace.Name{path, jobNamespace}
	}
	e.Namespace = c.refusalScope(ctx, candidates)

	err := c.writeLimited(ctx, c.jobs.limiter, jobKey(p, jobNamespace), e)
	if err != nil && !errors.Is(err, ErrJobReadLimited) {
		c.logger.WarnContext(
			ctx,
			"audit entry of a refused job output read failed",
			slog.String("check", refusal.check),
		)
	}
}

// pathNamespaceText checks the namespace of a request path against its
// allowlist. It returns the name and true when it passes, and the text that an
// audit entry shows for it: the name, unknownPathValue for a path with no
// namespace, or invalidPathValue. The entry never holds request text that
// failed its check.
func pathNamespaceText(raw string) (namespace.Name, bool, string) {
	path, err := namespace.ParseName(raw)
	switch {
	case err == nil:
		return path, true, path.String()
	case raw == "":
		// A TFE route names a workspace or a state version by its ID
		// alone, so the request path holds no namespace.
		return "", false, unknownPathValue
	default:
		return "", false, invalidPathValue
	}
}

// refusalScope returns the namespace of the entry of a job refusal: the first
// of candidates that exists, else the installation scope. The candidates are
// the path namespace when it is valid, then the namespace of the job.
func (c *Checker) refusalScope(ctx context.Context, candidates []namespace.Name) namespace.Name {
	for _, ns := range candidates {
		if ns == "" {
			continue
		}

		if _, err := c.namespaces.Get(ctx, ns); err == nil {
			return ns
		}
	}

	return audit.ServerScope
}

// RecordJobRefusal records the denied entry of a job read that a route
// refuses before the checker, as Reader.JobRefusal does. A route that names
// the unit by its ID alone passes an empty pathNamespace: the entry then goes
// to the namespace of the job. A principal that is not a job gets no entry
// here; the route records its refusal.
func (c *Checker) RecordJobRefusal(ctx context.Context, p identity.Principal, pathNamespace, id, check string) {
	if p.JobTokenID() == "" {
		return
	}

	c.writeJobRefusal(ctx, p, pathNamespace, id, jobRefusal{check: check, cause: ""})
}

// JobRefusal records the denied entry of a job read that a route refuses
// before the checker, with the check that refused it: outputshare.CheckCaller
// for a job that is not live or a unit of another namespace,
// outputshare.CheckProducer for a unit that does not exist. The route still
// answers the 404 of an unknown unit. The entry goes through the denial
// budget of the job.
func (r *Reader) JobRefusal(ctx context.Context, p identity.Principal, pathNamespace, unitID, check string) {
	c, ok := r.checker.(*Checker)
	if !ok || p.JobTokenID() == "" {
		return
	}

	c.writeJobRefusal(ctx, p, pathNamespace, unitID, jobRefusal{check: check, cause: ""})
}
