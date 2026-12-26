package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/registry/modulecheck"
	"opendustpan.org/opendustpan/internal/registry/releasecheck"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// errReleaseRefused marks a release that the checks refuse.
var errReleaseRefused = errors.New("release refused")

var (
	// errStoreFailed marks an error of a store (the release store or the blob
	// store) that no domain sentinel names. PublishPlugin adds it with
	// markStoreFailure, so the reason class of the refusal is "store-error".
	errStoreFailed = errors.New("a store failed")
	// ErrPublishFailed is the error that a plugin publish returns for a refusal of
	// the class "store-error" or "internal". The text is fixed: the cause goes to
	// the log only, because it can hold a host, a user or a statement.
	ErrPublishFailed = errors.New("the publish failed: read the server log and run opendustpan doctor --server")
)

// refusalReason returns the reason class of a refused publish, and reports
// whether the error is a refusal.
func refusalReason(err error) (string, bool) {
	switch {
	case errors.Is(err, ErrTooLarge):
		return "archive-too-large", true
	case errors.Is(err, registry.ErrBadSignature), errors.Is(err, registry.ErrUntrustedKey):
		return "signature", true
	case errors.Is(err, releasecheck.ErrRefused):
		return "archive-set", true
	case errors.Is(err, modulecheck.ErrRefused):
		return "module-archive", true
	case errors.Is(err, registry.ErrVersionExists):
		return "version-exists", true
	case errors.Is(err, errReleaseRefused):
		return "release", true
	case errors.Is(err, ErrIntegrity):
		return "integrity", true
	case errors.Is(err, ErrNoKeys):
		return "no-signing-key", true
	case errors.Is(err, registry.ErrBlobDeleting):
		return "blob-deleting", true
	case errors.Is(err, registry.ErrHoldEnded):
		return "hold-ended", true
	}

	return "", false
}

// refusal records a refused publish in the namespace audit log and returns
// the error of the publish. The entry names the caller, the namespace, the
// version and the reason class. The audit log is the only record of a refused
// publish: a refused publish stores no release and no content blob.
//
// An error that names no reason class is returned unchanged. Request-field,
// not-staged and store errors stay unrecorded. Integrity and no-keys refusals
// are recorded.
//
// The publish stays refused when the append fails: the release is not stored,
// so the refusal is the answer. The answer carries the refusal text only, never
// the text of the audit store. The loss is logged and counted by the hooks of
// the service. The append uses the context of the request.
func (s *Service) refusal(ctx context.Context, c *Caller, rec namespace.Namespace, version string, err error) error {
	if err == nil {
		return nil
	}

	reason, ok := refusalReason(err)
	if !ok {
		return err
	}

	s.deny(ctx, c, rec, version, reason)

	return err
}

// Reason classes of a plugin publish refusal that refusalReason does not name.
const (
	reasonNotStaged   = "not-staged"
	reasonFenced      = "fenced"
	reasonStoreError  = "store-error"
	reasonInternal    = "internal"
	reasonArchive     = "archive"
	reasonRequest     = "request"
	reasonPublishDeny = "publish-denied"
)

// pluginRefusalReason returns the reason class of a refused plugin publish. It
// adds the classes of a plugin to those of refusalReason: an archive that is
// not a gzip tar stream gives "archive", a request that fails its checks gives
// "request", a staged file that is missing gives "not-staged", a fenced write
// gives "fenced", a store error gives "store-error", and every other error
// gives "internal". It never returns an empty class, so no refusal of a
// plugin publish writes no entry (fail closed).
func pluginRefusalReason(err error) string {
	if reason, ok := refusalReason(err); ok {
		return reason
	}

	switch {
	case errors.Is(err, registry.ErrBadArchive):
		return reasonArchive
	case errors.Is(err, ErrBadRequest), errors.Is(err, registry.ErrInvalid):
		return reasonRequest
	case errors.Is(err, identity.ErrDenied):
		return reasonPublishDeny
	case errors.Is(err, registry.ErrAuthorizeFailed):
		return reasonAuthorizeError
	case errors.Is(err, ErrNotStaged):
		return reasonNotStaged
	case errors.Is(err, namespace.ErrFenced):
		return reasonFenced
	case errors.Is(err, errStoreFailed):
		return reasonStoreError
	}

	return reasonInternal
}

// markStoreFailure marks err as a store error when no other class names it, so
// that pluginRefusalReason gives the class "store-error". A refusal that has its
// own class keeps its text.
func markStoreFailure(err error) error {
	if err == nil || pluginRefusalReason(err) != reasonInternal {
		return err
	}

	return fmt.Errorf("%w: %w", errStoreFailed, err)
}

// anonymousSubject is the subject of the installation entry of a refusal whose
// caller names nobody. An entry needs a subject, and this fixed text says that
// the caller had none.
const anonymousSubject = "anonymous"

// denyServer writes the audit entry of a refusal that names no namespace
// record, in the installation scope (audit.ServerScope), for the action
// (the registry read or the registry publish action). The entry holds the
// caller (the fixed subject anonymousSubject when it has none), the action and
// the fixed reason, and no text of the request. outcome is audit.OutcomeDenied
// for a refusal and audit.OutcomeFailure for a store failure. A failed append
// is logged with a fixed text and counted; the refusal stays the answer.
func (s *Service) denyServer(
	ctx context.Context, c *Caller, action identity.Action, outcome audit.Outcome, reason string,
) {
	s.denyServerWith(ctx, c, serverDenial{action: action, outcome: outcome, reason: reason, changes: nil})
}

// serverDenial is the content of a denied entry of the installation scope: the
// action, the outcome, the fixed reason and the changes. A caller passes only
// fields that it checked before, as text, never as a scope.
type serverDenial struct {
	action  identity.Action
	outcome audit.Outcome
	reason  string
	changes []audit.Change
}

// denyServerWith is denyServer with the changes of the entry.
func (s *Service) denyServerWith(ctx context.Context, c *Caller, d serverDenial) {
	s.appendServer(ctx, s.serverEntry(c, d))
}

// serverEntry returns the entry of the installation scope for the refusal d of
// c. The subject is the fixed anonymousSubject when c names nobody.
func (s *Service) serverEntry(c *Caller, d serverDenial) audit.Entry {
	var e audit.Entry

	if c != nil {
		e = c.By
		e.Subject = c.Principal.Subject
		e.TokenID = c.Principal.TokenID
	}

	if e.Subject == "" {
		e.Subject = anonymousSubject
	}

	if e.Channel == "" {
		e.Channel = audit.ChannelAPI
	}

	e.At = s.now().UTC()
	e.Namespace = audit.ServerScope
	e.Action = string(d.action)
	e.Object = audit.ServerScope.String()
	e.Kind = audit.KindToolOperation
	e.Outcome = d.outcome
	e.Reason = d.reason
	e.Version = ""
	e.Changes = d.changes

	return e
}

// appendServer writes e in the installation scope, and reports whether the
// append succeeded. A failed append is logged with a fixed text and counted.
func (s *Service) appendServer(ctx context.Context, e audit.Entry) bool {
	if _, err := s.server.AppendServer(context.WithoutCancel(ctx), e); err == nil {
		return true
	}

	// The cause is a fixed text: the error of the audit store can hold a host,
	// a user or a statement, and the log must not carry it.
	s.logger.ErrorContext(ctx, "audit append failed for a refusal in the installation scope",
		slog.String("reason", e.Reason), slog.String("cause", "audit store append failed"))
	s.onAudit()

	return false
}

// limiterKind starts the Kind of each denial limiter key of this service, so
// that its keys and the keys of the HTTP adapters stay separate. The reason
// follows it, and the set of reasons is fixed in code, so the keys stay bounded.
const limiterKind = "registry-service:"

// limiterSubject is the subject of the entry that stands for the refusals of
// principals that the denial limiter had no room to track.
const limiterSubject = "denial-limiter"

// denyServerLimited writes the denied entry of a refusal that a caller can
// repeat in the installation scope (a request that is not valid, a namespace
// that does not exist), through the shared denial limiter. The first refusal of
// a key in a window writes the entry. The later refusals of the window write
// nothing, and the next entry of the key carries their count. The counts of
// keys whose window ended go out as entries of their own.
func (s *Service) denyServerLimited(ctx context.Context, c *Caller, action identity.Action, reason string) {
	s.denyServerLimitedWith(ctx, c, serverDenial{
		action: action, outcome: audit.OutcomeDenied, reason: reason, changes: nil,
	})
}

// denyServerLimitedWith is denyServerLimited with the outcome and the changes
// of the entry, for example the namespace name as text. The key of the limiter
// holds the subject, the action and the reason, and not the changes, so a
// caller that varies the text of a request still writes one entry in a window.
func (s *Service) denyServerLimitedWith(ctx context.Context, c *Caller, d serverDenial) {
	s.denyLimited(ctx, d.reason, s.serverEntry(c, d), func(e audit.Entry) bool { return s.appendServer(ctx, e) })
}

// denyInNamespace writes the entry of a refusal d of a request of c for the
// namespace ns, through the shared denial limiter. The entry goes to the log of
// ns when c holds a grant that applies to ns, and to the installation scope
// otherwise, as the entry of the route does. So a caller with no grant cannot
// add entries to the log of a namespace.
func (s *Service) denyInNamespace(ctx context.Context, c *Caller, ns namespace.Name, d serverDenial) {
	rec, held := s.grantedNamespace(ctx, c, ns)
	if rec.Name == "" {
		s.denyServerLimitedWith(ctx, c, d)

		return
	}

	e := s.serverEntry(c, d)
	e.Object = identity.NamespaceObject(rec.Name).String()

	if !held {
		// The key keeps the namespace, so the refusals of one caller in two
		// namespaces give two entries, and the entry with a count names the
		// namespace.
		s.denyLimited(ctx, d.reason+" in "+rec.Name.String(), e, func(e audit.Entry) bool {
			return s.appendServer(ctx, e)
		})

		return
	}

	e.Namespace = rec.Name

	s.denyLimited(ctx, d.reason, e, func(e audit.Entry) bool { return s.appendNamespace(ctx, rec, e) })
}

// grantedNamespace returns the record of ns, and whether c holds a grant that
// applies to it. The record is empty for a service with no Grants, a caller with
// no subject, a name that is not valid and a namespace that cannot be read. It
// fails closed: each of these and a failed read of the grants give false.
// The log has the cause of a failed read.
func (s *Service) grantedNamespace(
	ctx context.Context, c *Caller, ns namespace.Name,
) (namespace.Namespace, bool) {
	var none namespace.Namespace

	if s.grants == nil || c.check() != nil {
		return none, false
	}

	// The refused request can hold any text as its namespace.
	name, err := namespace.ParseName(ns.String())
	if err != nil {
		return none, false
	}

	rec, err := s.namespaces.GetNamespace(ctx, name)
	if err != nil {
		return none, false
	}

	held, err := s.grants.HoldsGrantIn(ctx, c.Principal, rec.Name)
	if err != nil {
		s.logger.ErrorContext(ctx, "read of the grants failed for a registry refusal", slog.Any("cause", err))

		return rec, false
	}

	return rec, held
}

// appendNamespace writes e in the log of rec, and reports whether the append
// succeeded. A failed append is logged with a fixed text and counted.
func (s *Service) appendNamespace(ctx context.Context, rec namespace.Namespace, e audit.Entry) bool {
	if _, err := s.auditor.Append(context.WithoutCancel(ctx), rec.Fence(), e); err == nil {
		return true
	}

	// The cause is a fixed text: the error of the audit store can hold a host,
	// a user or a statement, and the log must not carry it.
	s.logger.ErrorContext(ctx, "audit append failed for a refusal in a namespace",
		slog.String("namespace", rec.Name.String()), slog.String("cause", "audit store append failed"))
	s.onAudit()

	return false
}

// denyLimited writes the entry e of a refusal with write, through the shared
// denial limiter. The scope of e is part of the key, so the count of a window
// goes to the same log as the entry. kind is the part of the key that separates
// the refusals: the reason, and for an entry of the installation scope about a
// namespace, its name.
func (s *Service) denyLimited(ctx context.Context, kind string, e audit.Entry, write func(audit.Entry) bool) {
	key := denylimit.Key{
		Principal: e.Subject,
		Action:    e.Action,
		Kind:      limiterKind + kind,
		Scope:     e.Namespace.String(),
	}.ForJob(e.JobID)

	decision := s.limiter.Allow(key)

	// The counts of earlier windows go out after the entry of this refusal.
	defer s.flushDenials(ctx, decision.Flush)

	if !decision.Write {
		return
	}

	if decision.Overflow {
		s.appendServer(ctx, s.overflowEntry(decision.Suppressed))

		return
	}

	if decision.Suppressed > 0 {
		e.Reason = fmt.Sprintf("%s; %d further refusals since the last entry", e.Reason, decision.Suppressed)
	}

	if !write(e) {
		// The count stays in the limiter, so the next refusal of the key writes it.
		s.limiter.Release(key, decision)
	}
}

// flushDenials writes one entry for each count of pending. The limiter is
// shared, so a count can belong to a key of another adapter: its entry goes in
// the namespace of the key when that namespace exists, and in the installation
// scope otherwise.
func (s *Service) flushDenials(ctx context.Context, pending []denylimit.Pending) {
	for i := range pending {
		p := &pending[i]
		if p.Overflow {
			s.appendServer(ctx, s.overflowEntry(p.Suppressed))

			continue
		}

		e := s.serverEntry(nil, serverDenial{
			action:  identity.Action(p.Key.Action),
			outcome: audit.OutcomeDenied,
			reason:  fmt.Sprintf("%d further refusals in the last window were not recorded one by one", p.Suppressed),
			changes: nil,
		})
		e.Subject = p.Key.Principal
		e.Object = p.Key.Kind
		e.JobID = p.Key.Job()

		s.appendFlush(ctx, p.Key.Scope, e)
	}
}

// appendFlush writes the flush entry e in the namespace scope when it names a
// namespace that exists, and in the installation scope otherwise.
func (s *Service) appendFlush(ctx context.Context, scope string, e audit.Entry) {
	name, err := namespace.ParseName(scope)
	if err != nil || name == audit.ServerScope {
		s.appendServer(ctx, e)

		return
	}

	rec, err := s.namespaces.GetNamespace(ctx, name)
	if err != nil {
		s.appendServer(ctx, e)

		return
	}

	e.Namespace = rec.Name

	if _, err := s.auditor.Append(context.WithoutCancel(ctx), rec.Fence(), e); err != nil {
		s.logger.ErrorContext(ctx, "audit append failed for a count of refusals",
			slog.String("namespace", rec.Name.String()), slog.String("cause", "audit store append failed"))
		s.onAudit()
	}
}

// overflowEntry returns the entry that stands for the refusals of principals
// that the denial limiter had no room to track.
func (s *Service) overflowEntry(suppressed int) audit.Entry {
	e := s.serverEntry(nil, serverDenial{
		action:  identity.Action("denials:suppressed"),
		outcome: audit.OutcomeDenied,
		reason:  fmt.Sprintf("%d refusals were not recorded one by one: too many principals in one window", suppressed),
		changes: nil,
	})
	e.Subject = limiterSubject
	e.Object = "denials of untracked principals"

	return e
}

// deny writes the denied audit entry of a refused publish. It is the only
// writer of this entry, for a provider and for a plugin. The entry holds the
// fixed reason class and no text of the request.
func (s *Service) deny(ctx context.Context, c *Caller, rec namespace.Namespace, version, reason string) {
	s.denyWith(ctx, c, rec, denial{version: version, reason: reason, changes: nil})
}

// ReasonPluginAnswerFailed is the fixed reason of the failure entry of a plugin
// publish whose answer the HTTP adapter cannot make from the stored release.
const ReasonPluginAnswerFailed = "plugin publish answer failed"

// RecordPluginAnswerFailure writes a failure entry for the registry publish
// action of c in the namespace ns, with the fixed reason
// ReasonPluginAnswerFailed. The HTTP adapter calls it when PublishPlugin stored
// the release and wrote its success entry, but the answer cannot be made, so
// the audit log shows that the caller got an error. The outcome is a failure
// and not a denial: the publish was not refused. The entry holds no text of
// the result. A caller with no subject writes no entry. A caller without the
// publish action writes no failure entry: it writes the entry of a refusal, in
// the log that denyInNamespace selects. When the namespace cannot be read, the entry goes to the
// installation scope. A failed append is
// logged with a fixed text and counted.
func (s *Service) RecordPluginAnswerFailure(ctx context.Context, c *Caller, ns namespace.Name) {
	if c.check() != nil {
		return
	}

	rec, err := s.namespaces.GetNamespace(ctx, ns)
	if err != nil {
		s.denyServer(ctx, c, identity.ActionRegistryPublish, audit.OutcomeFailure, ReasonPluginAnswerFailed)

		return
	}

	// Defense in depth: the HTTP adapter calls this method only after the
	// publish route authorized the action and PublishPlugin stored the release.
	// This check stays so that a new caller cannot write a failure entry into the
	// audit log of a namespace for a principal without the publish action. It does
	// not rely on the adapter or on the order of its calls.
	object := identity.NamespaceObject(rec.Name)

	authErr := s.authorizer.Authorize(ctx, c.Principal, identity.ActionRegistryPublish, object)
	if authErr != nil {
		s.refuseAnswerFailure(ctx, c, rec.Name, authErr)

		return
	}

	e := s.entry(c, rec.Name, identity.ActionRegistryPublish, rec.Name.String())
	e.Outcome = audit.OutcomeFailure
	e.Reason = ReasonPluginAnswerFailed
	e.Changes = nil

	if _, appendErr := s.auditor.Append(context.WithoutCancel(ctx), rec.Fence(), e); appendErr != nil {
		// The cause is a fixed text: the error of the audit store can hold a host,
		// a user or a statement, and the log must not carry it.
		s.logger.ErrorContext(ctx, "audit append failed for a failed publish answer",
			slog.String("namespace", rec.Name.String()), slog.String("cause", "audit store append failed"))
		s.onAudit()
	}
}

// refuseAnswerFailure writes the entry of a refusal in place of the failure
// entry that RecordPluginAnswerFailure did not write, because the authorizer
// refused the publish action in ns or failed. A failure of the authorizer goes to the log
// only, with the fixed reason of the failure.
func (s *Service) refuseAnswerFailure(ctx context.Context, c *Caller, ns namespace.Name, authErr error) {
	d := serverDenial{
		action: identity.ActionRegistryPublish, outcome: audit.OutcomeDenied, reason: reasonPublishDeny, changes: nil,
	}

	if !errors.Is(authErr, identity.ErrDenied) {
		s.logger.ErrorContext(ctx, "authorizer failed for a plugin publish answer failure", slog.Any("cause", authErr))

		d.outcome, d.reason = audit.OutcomeFailure, reasonAuthorizeError
	}

	s.denyInNamespace(ctx, c, ns, d)
}

// denial is the content of a denied entry: the version, the fixed reason class
// and the changes. A caller passes only fields that it checked before.
type denial struct {
	version string
	reason  string
	changes []audit.Change
}

// denyWith is deny with the changes of the entry.
func (s *Service) denyWith(ctx context.Context, c *Caller, rec namespace.Namespace, d denial) {
	reason := d.reason

	e := s.entry(c, rec.Name, identity.ActionRegistryPublish, rec.Name.String())
	e.Version = d.version
	e.Outcome = audit.OutcomeDenied
	e.Reason = reason
	e.Changes = d.changes

	if _, appendErr := s.auditor.Append(ctx, rec.Fence(), e); appendErr != nil {
		// The cause is a fixed text: the error of the audit store can hold a host,
		// a user or a statement, and the log must not carry it.
		s.logger.ErrorContext(ctx, "audit append failed for a refused publish",
			slog.String("namespace", rec.Name.String()), slog.String("reason", reason),
			slog.String("cause", "audit store append failed"))
		s.onAudit()
	}
}
