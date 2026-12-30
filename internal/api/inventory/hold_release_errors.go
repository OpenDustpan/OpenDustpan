package inventory

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/holdername"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// HoldReleaseErrors answers refusals of the release only. A route must check
// visibility first. It must translate an untyped read denial to ErrUnitNotFound
// before checking forced write access on a visible unit.
func HoldReleaseErrors(logger *slog.Logger) problem.Writer {
	return problem.Writer{Logger: logger, KeepDenied: holdReleaseDenied, Classify: classifyHoldRelease}
}

func holdReleaseDenied(err error) (problem.Problem, bool) {
	denial, ok := errors.AsType[*identity.DeniedError](err)
	if ok && denial != nil &&
		(denial.Action == identity.ActionUnitRead || denial.Action == identity.ActionNamespaceRead) {
		return classifyHoldTargetMissing(), true
	}

	return problem.Denied(err, "Only a person with unit:write-forced can release a change hold.")
}

func classifyHoldTargetMissing() problem.Problem {
	return problem.New(
		http.StatusNotFound,
		errcode.LockTargetNotFound,
		"The stack or workspace does not exist or you cannot read it.",
	)
}

func releaseTargetMissing(err error) bool {
	return errors.Is(err, namespace.ErrNotFound) || errors.Is(err, coreinventory.ErrUnitNotFound) ||
		errors.Is(err, manuallock.ErrTargetNotFound) || errors.Is(err, access.ErrUnitMissing) ||
		errors.Is(err, workspace.ErrNotFound) || errors.Is(err, stack.ErrNotFound)
}

func classifyHoldRelease(err error) (problem.Problem, bool) {
	switch {
	case errors.Is(err, errInvalidQuery):
		return problem.New(
			http.StatusBadRequest,
			errcode.RequestInvalidQuery,
			"Send the live unit path without query parameters.",
		), true
	case releaseTargetMissing(err):
		return classifyHoldTargetMissing(), true
	case errors.Is(err, changehold.ErrInvalidRelease):
		if large, ok := errors.AsType[*textbody.TooLargeError](err); ok && large != nil {
			return problem.New(http.StatusRequestEntityTooLarge, errcode.RequestBodyTooLarge, large.Error(),
				errcode.Quantity("maxBytes", large.Limit)), true
		}
		return problem.New(http.StatusBadRequest, errcode.RequestBodyInvalid,
			"Send the job IDs of all open holds and a reason of 1 to 500 characters."), true
	case errors.Is(err, changehold.ErrOpeningPending):
		return problem.New(http.StatusConflict, errcode.ChangeHoldChanged,
			"The server is recording the opening. Read the holds again before release."), true
	case errors.Is(err, changehold.ErrChanged):
		return problem.New(http.StatusConflict, errcode.ChangeHoldChanged, changehold.ErrChanged.Error()), true
	case errors.Is(err, changehold.ErrNone):
		return problem.New(http.StatusConflict, errcode.ChangeHoldNone, changehold.ErrNone.Error()), true
	case errors.Is(err, changehold.ErrJobRuns):
		return problem.New(http.StatusConflict, errcode.ChangeHoldJobRuns, changehold.ErrJobRuns.Error()), true
	default:
		return classifyReleaseStateConflict(err)
	}
}

func classifyReleaseStateConflict(err error) (problem.Problem, bool) {
	switch {
	case errors.Is(err, stack.ErrUpdateConflict):
		return problem.New(http.StatusConflict, errcode.UpdateConflict,
			"The server cannot verify that the running update belongs to the held job."), true
	case errors.Is(err, workspace.ErrConcurrentModification):
		return problem.New(http.StatusConflict, errcode.WorkspaceChangedConcurrently,
			"The workspace changed. Read the current state and holds again."), true
	case errors.Is(err, workspace.ErrClientEncrypted):
		return problem.New(http.StatusConflict, errcode.WorkspaceClientEncrypted,
			"The client encrypted the state. Release needs both forced-write switches on."), true
	default:
		return classifyHoldReleaseInUse(err)
	}
}

// Name only the stored holder. Neither the lock token nor the claim ID nor
// any detail from the error wrap belongs in the response.
func classifyHoldReleaseInUse(err error) (problem.Problem, bool) {
	if c, ok := errors.AsType[*changehold.ClaimInUseError](err); ok && c != nil {
		return classifyHoldInUse(c.Principal, "has a live apply claim. Wait for the claim to end."), true
	}
	if l, ok := errors.AsType[*changehold.LockInUseError](err); ok && l != nil {
		return classifyHoldInUse(l.Principal, holdLockDetail), true
	}
	if errors.Is(err, workspace.ErrLockedByOther) {
		if lock, ok := workspace.RefusingLock(err); ok && lock.Locked() {
			return classifyHoldInUse(lock.Holder, holdLockDetail), true
		}
	}
	if errors.Is(err, changehold.ErrInUse) {
		return classifyHoldInUse(holdername.Other, "uses the unit."), true
	}

	return problem.Pass()
}

func classifyHoldInUse(holder, detail string) problem.Problem {
	return problem.New(http.StatusConflict, errcode.ChangeHoldInUse, fmt.Sprintf("%q %s", holder, detail),
		errcode.Identifier("holder", holder))
}

const holdLockDetail = "holds the state lock. If the run stopped, use the TFE-compatible force-unlock with a reason first."
