package workspace

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// SweepAccess is the identity of a housekeeping sweep: the principal that it
// acts as, the authorizer that decides each run from stored grants, and the
// audit log of the installation that receives the entry of a denied run. All
// three fields are required.
type SweepAccess struct {
	// Principal is the principal of the sweep. Its Subject must not be empty.
	Principal identity.Principal
	// Authorizer decides each run. It has no rule for this principal.
	Authorizer identity.Authorizer
	// Audit receives the entry of a denied run, in the scope of the
	// installation.
	Audit audit.ServerStore
}

// check returns ErrMissingDependency, naming what for, when a field of a is
// missing.
func (a SweepAccess) check(what string) error {
	switch {
	case a.Principal.Subject == "":
		return fmt.Errorf("%w: principal of the %s", ErrMissingDependency, what)
	// Defense in depth: the caller passes principal.Housekeeping, which never
	// holds a server subject. This check stays so that a caller cannot build the
	// sweep as the installation. It does not rely on the authorizer or on the
	// caller.
	case strings.HasPrefix(a.Principal.Subject, "@"):
		return fmt.Errorf("%w: principal of the %s is a server subject", ErrMissingDependency, what)
	case a.Authorizer == nil:
		return fmt.Errorf("%w: authorizer of the %s", ErrMissingDependency, what)
	case a.Audit == nil:
		return fmt.Errorf("%w: audit log of the %s", ErrMissingDependency, what)
	}

	return nil
}

// errBlobSweepRefused marks the error of a blob sweep that the authorizer
// refused, so that a caller does not ask again in the same run.
var errBlobSweepRefused = errors.New("blob sweep refused")

// authorizeBlobSweep asks the authorizer whether the principal of the blob
// sweep may sweep the blobs of the installation. A denial, and an error of the
// authorizer, both stop the sweep: it fails closed. A denied sweep writes an
// audit entry with the outcome denied that names the principal. A failed write
// of that entry is returned with the refusal, so the caller sees both.
func (s *Service) authorizeBlobSweep(ctx context.Context) error {
	err := s.blobSweep.Authorizer.Authorize(
		ctx, s.blobSweep.Principal, identity.ActionServerSweepBlobs, identity.ServerObject(),
	)
	if err == nil {
		return nil
	}

	refused := fmt.Errorf("sweep state content: %w: %w", errBlobSweepRefused, err)

	if writeErr := s.recordBlobSweepDenied(ctx, err); writeErr != nil {
		return errors.Join(refused, writeErr)
	}

	return refused
}

// recordBlobSweepDenied appends the audit entry of a denied blob sweep. It
// returns a failure to append. The sweep stays denied in both cases. The reason
// names a missing grant only when the authorizer denied the sweep. An
// authorizer that could not decide gets its own reason.
func (s *Service) recordBlobSweepDenied(ctx context.Context, cause error) error {
	// The entry must reach the log also when the caller canceled the request.
	ctx = context.WithoutCancel(ctx)

	reason := "sweep of state content denied: no grant of " + string(identity.ActionServerSweepBlobs)
	if !errors.Is(cause, identity.ErrDenied) {
		reason = "sweep of state content denied: the authorizer could not decide"
	}

	entry := audit.Entry{
		At: s.clock().UTC(), Namespace: audit.ServerScope, Subject: s.blobSweep.Principal.Subject, IDPSubject: "",
		TokenID: "", Action: string(identity.ActionServerSweepBlobs), Object: identity.ServerObject().String(),
		Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "",
		Channel: audit.ChannelFrom(ctx), Kind: audit.KindSecurity, Outcome: audit.OutcomeDenied, RequestID: "",
		ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		PrincipalKind: audit.PrincipalKindService, JobID: "",
		Reason: reason, Origin: nil,
	}

	if _, err := s.blobSweep.Audit.AppendServer(ctx, entry); err != nil {
		return fmt.Errorf("blob sweep: write the denial entry: %w", err)
	}

	return nil
}
