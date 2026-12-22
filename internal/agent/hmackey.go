package agent

import (
	"context"
	"errors"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// HMACKeyID identifies the installation secret and its sealed row.
const HMACKeyID = "agent-hmac-key"

// ErrHMACKeyMissing permits creation. ErrHMACKey stops startup.
var (
	ErrHMACKeyDeferred = errors.New("agent HMAC key creation is deferred")
	ErrHMACKeyMissing  = errors.New("the agent HMAC key is absent")
	ErrHMACKey         = errors.New("cannot initialize the agent HMAC key")
)

// HMACKeyStore holds one sealed installation key. Only an empty table
// returns ErrHMACKeyMissing. All other failures return ErrHMACKey.
// CreateAgentHMACKey records creation in the same transaction and leaves
// an existing key and its audit history unchanged.
type HMACKeyStore interface {
	// GetState confirms maintenance mode before startup defers creation.
	GetState(ctx context.Context) (maintenance.State, error)
	ReadAgentHMACKey(ctx context.Context) ([]byte, error)
	CreateAgentHMACKey(ctx context.Context, sealed []byte, at time.Time) error
}

// HMACKeyEntry records the successful insert without key material.
func HMACKeyEntry(at time.Time) audit.Entry {
	var e audit.Entry
	e.At, e.Namespace, e.Subject = at, audit.ServerScope, "@server"
	e.Action, e.Object = "agent:hmac-key:create", HMACKeyID
	e.Channel, e.Kind, e.Outcome = audit.ChannelStartup, audit.KindChange, audit.OutcomeSuccess
	return e
}
