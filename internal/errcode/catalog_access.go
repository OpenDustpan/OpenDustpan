package errcode

import "fmt"

// AccessCollectionUnitCap means that the export of a collection holds more units than its cap allows.
const AccessCollectionUnitCap = "access.collection-unit-cap"

// AccessGrantOutOfPurpose means that a grant to a housekeeping principal names a role that its purpose does not hold.
const AccessGrantOutOfPurpose = "access.grant-out-of-purpose"

// AccessLastSiteAdministrator means that the change would leave the installation with no site administrator,
// or with none that can sign in and whose role has no end.
const AccessLastSiteAdministrator = "access.last-site-administrator"

// AccessTrustDecisionRequired means that a grant would leave a group protected with no decision on the trust of the
// group.
const AccessTrustDecisionRequired = "access.trust-decision-required"

// accessSpecs are the codes of a request that the access rules refuse.
func accessSpecs() []Spec {
	return []Spec{
		{
			Code:    AccessCollectionUnitCap,
			Meaning: "the export of a collection holds more units than its cap allows",
			Args: []Arg{
				{Name: "count", Kind: KindQuantity},
				{Name: "cap", Kind: KindQuantity},
				{Name: argKey, Kind: KindIdentifier},
			},
		},
		{
			// A denial that does not carry the action answers without
			// arguments, and the catalog gives every declared argument to
			// every answer of a code. So the code declares none, and the
			// answer of a denial that names the action and the kind of the
			// object takes its two arguments from DeniedArgs.
			Code:    AccessDenied,
			Meaning: "the caller has no permission for the request",
			Args:    nil,
		},
		{
			Code:    AccessGrantOutOfPurpose,
			Meaning: "a grant to a housekeeping principal names a role that its purpose does not hold",
			Args:    []Arg{{Name: "purpose", Kind: KindIdentifier}},
		},
		{
			Code:    AccessIPNotAllowed,
			Meaning: "the request comes from an address outside the IP allowlist of the namespace",
			Args:    nil,
		},
		{
			Code:    AccessLastSiteAdministrator,
			Meaning: "the change would leave the installation with no site administrator that can sign in and whose role has no end",
			Args:    nil,
		},
		{
			Code:    AccessNoAction,
			Meaning: "the route declares no authorization action for the object of the request, so the server refuses it",
			Args:    nil,
		},
		{
			Code:    AccessTrustDecisionRequired,
			Meaning: "the grant leaves a group protected and gives no decision on the trust of the group",
			Args:    nil,
		},
	}
}

// DeniedArgs returns the arguments of the answer of a denial: the action that
// the caller lacks and the kind of the object of the action. The code
// AccessDenied declares no argument, because a denial that does not carry the
// action answers without them. It fails for an action or a kind that an
// argument cannot hold, so a caller answers the two arguments only when they
// are valid, and never an argument of another form.
func DeniedArgs(action, objectKind string) (map[string]any, error) {
	values := []Value{Identifier("action", action), Identifier("objectKind", objectKind)}

	args := make(map[string]any, len(values))

	for _, v := range values {
		wire, err := v.wire()
		if err != nil {
			return nil, fmt.Errorf("the denial argument %q: %w", v.name, err)
		}

		args[v.name] = wire
	}

	return args, nil
}
