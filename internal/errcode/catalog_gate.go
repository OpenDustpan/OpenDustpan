package errcode

import "slices"

// The codes of the area. A code is never removed and never changes its
// meaning.
const (
	// GateApproversCountAbove means that the approval count is above the number of eligible approvers.
	GateApproversCountAbove = "gate.approvers-count-above"
	// GateApproversGroupInvalid means that an approver group name is not a valid group name.
	GateApproversGroupInvalid = "gate.approvers-group-invalid"
	// GateApproversGroupMissing means that an approver group does not exist.
	GateApproversGroupMissing = "gate.approvers-group-missing"
	// GateApproversMachineMissing means that a machine ID names no enabled service principal or person.
	GateApproversMachineMissing = "gate.approvers-machine-missing"
	// GateApproversUnmet means that no one can meet the approver list, and the caller may not read the principals.
	GateApproversUnmet = "gate.approvers-unmet"
	// GateApproversUserInvalid means that an approver user name is not a valid name.
	GateApproversUserInvalid = "gate.approvers-user-invalid"
	// GateApproversUserMissing means that the named user does not exist, is disabled or cannot approve.
	GateApproversUserMissing = "gate.approvers-user-missing"
	// GateDenied means that a gate refused the request.
	GateDenied = "gate.denied"
	// GateFinal means that a final gate forbids the change to the gate configuration, or that the change needs a
	// reason.
	GateFinal = "gate.final"
	// GateHeldLocks means that locks are held on units in the scope of a gate, and the save does not accept them.
	GateHeldLocks = "gate.held-locks"
	// GateInvalid means that a gate, an access limit or another object of the gate configuration is not valid.
	GateInvalid = "gate.invalid"
	// GateLimit means that a write to the gate configuration is over a limit of its scope.
	GateLimit = "gate.limit"
	// GateLimitGroupReach means that an access limit names a group that its author may not manage.
	GateLimitGroupReach = "gate.limit-group-reach"
	// GateLimitMembership means that a membership test of principal in an access limit or a gate names a value
	// that is not a named group or a set of named groups.
	GateLimitMembership = "gate.limit-membership"
	// GateNotFound means that the gate configuration has no such object at the scope.
	GateNotFound = "gate.not-found"
	// GateNotInError means that no break-glass can pass the write of a decision record: no gate in error alone
	// refused the write.
	GateNotInError = "gate.not-in-error"
	// GatePassIssued means that the refused write of a decision record already has a break-glass pass.
	GatePassIssued = "gate.pass-issued"
	// GateRecordTooOld means that a decision record is too old for a break-glass pass.
	GateRecordTooOld = "gate.record-too-old"
	// GateUnavailable means that the gates could not decide the request, so the server refuses it.
	GateUnavailable = "gate.unavailable"
	// GateObjectExists means that a request to only make a gate configuration object found one.
	GateObjectExists = "gate.object-exists"
	// GateVersionConflict means that the stored version of a gate configuration object is not the version of the
	// request.
	GateVersionConflict = "gate.version-conflict"
)

// gateSpecs are the codes of a request that a gate or an access limit
// refuses.
func gateSpecs() []Spec {
	return slices.Concat(accessLimitSpecs(), breakGlassPassSpecs(), gateApproverSpecs(), []Spec{
		{Code: GateDenied, Meaning: "a gate refused the request", Args: nil},
		{
			Code:    GateFinal,
			Meaning: "a final gate forbids the change to the gate configuration, or the change needs a reason",
			Args:    nil,
		},
		{
			Code:    GateHeldLocks,
			Meaning: "locks are held on units in the scope of a gate, and the save does not accept them",
			Args:    nil,
		},
		{
			Code:    GateInvalid,
			Meaning: "a gate, an access limit or another object of the gate configuration is not valid",
			Args:    nil,
		},
		{Code: GateLimit, Meaning: "a write to the gate configuration is over a limit of its scope", Args: nil},
		{
			Code:    GateLimitGroupReach,
			Meaning: "an access limit names a group that its author may not manage",
			Args:    nil,
		},
		{
			Code: GateLimitMembership,
			Meaning: "a membership test of principal in an access limit or a gate names a value that is not a " +
				"named group or a set of named groups",
			Args: nil,
		},
		{Code: GateNotFound, Meaning: "the gate configuration has no such object at the scope", Args: nil},
		{Code: GateUnavailable, Meaning: "the gates could not decide the request, so the server refuses it", Args: nil},
		{
			Code:    GateObjectExists,
			Meaning: "a request to only make a gate configuration object found one, so nothing changed",
			Args:    nil,
		},
		{
			Code:    GateVersionConflict,
			Meaning: "the stored version of a gate configuration object is not the version of the request",
			Args:    nil,
		},
	})
}

// breakGlassPassSpecs are the codes of a request for a break-glass pass.
func breakGlassPassSpecs() []Spec {
	return []Spec{
		{
			Code: GateNotInError,
			Meaning: "no break-glass can pass the write of a decision record, because no gate in error alone " +
				"refused it",
			Args: nil,
		},
		{
			Code:    GatePassIssued,
			Meaning: "the refused write of a decision record already has a break-glass pass",
			Args:    nil,
		},
		{
			Code:    GateRecordTooOld,
			Meaning: "a decision record is not of the last 24 hours, so it gives no break-glass pass",
			Args:    nil,
		},
	}
}

// gateApproverSpecs are the codes of a gate whose approver list is not usable.
func gateApproverSpecs() []Spec {
	return []Spec{
		{
			Code:    GateApproversCountAbove,
			Meaning: "the approval count is above the number of eligible approvers",
			Args:    []Arg{{Name: "people", Kind: KindQuantity}},
		},
		{Code: GateApproversGroupInvalid, Meaning: "an approver group name is not a valid group name", Args: nil},
		{Code: GateApproversGroupMissing, Meaning: "an approver group does not exist", Args: nil},
		{
			Code:    GateApproversMachineMissing,
			Meaning: "a machine ID names no enabled service principal or person",
			Args:    nil,
		},
		{
			Code:    GateApproversUnmet,
			Meaning: "no one can meet the approver list, and the caller may not read the principals",
			Args:    nil,
		},
		{Code: GateApproversUserInvalid, Meaning: "an approver user name is not a valid name", Args: nil},
		{
			Code:    GateApproversUserMissing,
			Meaning: "the named user does not exist, is disabled or cannot approve",
			Args:    nil,
		},
	}
}

// accessLimitSpecs are the codes of a request that an access limit refuses.
func accessLimitSpecs() []Spec {
	return []Spec{
		{Code: GateLimited, Meaning: "an access limit forbids the request", Args: nil},
		{
			Code: GateLimitPrincipal,
			Meaning: "an access limit covers the object, and the server cannot evaluate a limit for the kind of the " +
				"principal",
			Args: nil,
		},
		{
			Code:    GateRuleFailed,
			Meaning: "a gate or an access limit refused the request because it failed to evaluate",
			Args:    nil,
		},
	}
}
