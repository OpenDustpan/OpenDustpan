package stack

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
)

var (
	// ErrDeploymentNotReadable reports a deployment whose resources the server cannot
	// count.
	ErrDeploymentNotReadable = errors.New("the deployment is not readable")
	// ErrPendingCreate reports a deployment that holds no resource and records a create
	// that did not finish. The resource of such a create can exist.
	ErrPendingCreate = errors.New("the deployment records a create that did not finish")
)

// remainingDeployment is the part of a deployment that RemainingResources reads.
type remainingDeployment struct {
	Resources []remainingEntry `json:"resources"`
	// Pending is the member "pending_operations". The decode of this type ignores the
	// letter case and the underscores of a name.
	Pending []remainingEntry `json:"pendingOperations"`
	// Deployment is there in an envelope around a deployment only.
	Deployment jsontext.Value `json:"deployment"`
}

// remainingEntry is a resource, or an operation that did not finish.
type remainingEntry struct {
	Type string `json:"type"`
}

// RemainingResources counts the resources in deployment beyond the automatic stack
// resource. Use it for a proof that a stack is empty. CountManagedResources is for a
// guard: it gives 1 for each deployment that it cannot read.
//
// It returns ErrDeploymentNotReadable for a deployment that does not parse, that repeats
// a key in the same or in another letter case, or that is an envelope. It returns
// ErrPendingCreate when no resource is left and a create did not finish.
func RemainingResources(deployment []byte) (int64, error) {
	var doc *remainingDeployment

	// The match of names with no regard to case is the rule of the Pulumi CLI. With it,
	// a second key in another letter case is a repeated key, which is an error.
	err := jsonv2.Unmarshal(deployment, &doc, jsonv2.MatchCaseInsensitiveNames(true))
	if err != nil || doc == nil || doc.Deployment != nil {
		// The error of the decoder can quote the state, so it stays out.
		return 0, fmt.Errorf("%w: %w", ErrDeploymentNotReadable, errNotDeployment)
	}

	var n int64

	for _, r := range doc.Resources {
		if r.Type != stackResourceType {
			n++
		}
	}

	if n > 0 {
		return n, nil
	}

	for _, op := range doc.Pending {
		switch op.Type {
		case "creating":
			return 0, ErrPendingCreate
		case "updating", "deleting", "reading", "importing":
			// The resource of these is in the list of resources, or this stack did not
			// make it.
		default:
			return 0, fmt.Errorf("%w: unknown pending operation", ErrDeploymentNotReadable)
		}
	}

	return 0, nil
}
