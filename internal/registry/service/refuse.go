package service

import (
	"context"
	"errors"
	"log/slog"

	"opendustpan.org/opendustpan/internal/registry/modulecheck"
	"opendustpan.org/opendustpan/internal/registry/releasecheck"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// errReleaseRefused marks a release that the checks refuse.
var errReleaseRefused = errors.New("release refused")

// errAuthorizeFailed marks an authorizer that failed with an error that is not
// a denial. The publish is refused (fail closed).
var errAuthorizeFailed = errors.New("the authorizer failed")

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

// pluginRefusalReason returns the reason class of a refused plugin publish. It
// adds the classes of a plugin to those of refusalReason: an archive that is
// not a gzip tar stream gives "archive", and a request that fails its checks
// gives "request".
func pluginRefusalReason(err error) (string, bool) {
	if reason, ok := refusalReason(err); ok {
		return reason, true
	}

	switch {
	case errors.Is(err, registry.ErrBadArchive):
		return "archive", true
	case errors.Is(err, ErrBadRequest), errors.Is(err, registry.ErrInvalid):
		return "request", true
	case errors.Is(err, identity.ErrDenied):
		return "publish-denied", true
	case errors.Is(err, errAuthorizeFailed):
		return "authorize-failed", true
	}

	return "", false
}

// anonymousSubject is the subject of the installation entry of a refusal whose
// caller names nobody. An entry needs a subject, and this fixed text says that
// the caller had none.
const anonymousSubject = "anonymous"

// denyServer writes the audit entry of a refusal that names no namespace
// record, in the installation scope (audit.ServerScope), for the registry read
// action. The entry holds the caller (the fixed subject anonymousSubject when it
// has none), the action and the fixed reason, and no text of the request.
// outcome is audit.OutcomeDenied for a refusal and audit.OutcomeFailure for a
// store failure. A failed append, and a store that cannot write the
// installation scope, are logged with a fixed text and counted; the refusal
// stays the answer.
func (s *Service) denyServer(ctx context.Context, c *Caller, outcome audit.Outcome, reason string) {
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
	e.Action = string(identity.ActionRegistryRead)
	e.Object = audit.ServerScope.String()
	e.Kind = audit.KindToolOperation
	e.Outcome = outcome
	e.Reason = reason
	e.Version = ""
	e.Changes = nil

	if s.server != nil {
		if _, err := s.server.AppendServer(context.WithoutCancel(ctx), e); err == nil {
			return
		}
	}

	// The cause is a fixed text: the error of the audit store can hold a host,
	// a user or a statement, and the log must not carry it.
	s.logger.ErrorContext(ctx, "audit append failed for a refusal in the installation scope",
		slog.String("reason", reason), slog.String("cause", "audit store append failed"))
	s.onAudit()
}

// deny writes the denied audit entry of a refused publish. It is the only
// writer of this entry, for a provider and for a plugin. The entry holds the
// fixed reason class and no text of the request.
func (s *Service) deny(ctx context.Context, c *Caller, rec namespace.Namespace, version, reason string) {
	s.denyWith(ctx, c, rec, denial{version: version, reason: reason, changes: nil})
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
