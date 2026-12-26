package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// HMACKeyID identifies the installation secret and its sealed row.
const HMACKeyID = "agent-hmac-key"

// SealedHMACKeySize is the length of the sealed row: one format byte, a nonce
// of 12 bytes, the key of 32 bytes and a tag of 16 bytes.
const SealedHMACKeySize = 1 + 12 + 32 + 16

// ErrHMACKeyMissing permits creation. ErrHMACKey stops startup outside
// maintenance mode. ErrHMACKeyDeferred lets a server in maintenance mode start
// without a usable key.
var (
	ErrHMACKeyDeferred = errors.New("the agent HMAC key waits for the end of maintenance mode")
	ErrHMACKeyMissing  = errors.New("the agent HMAC key is absent")
	ErrHMACKey         = errors.New("cannot initialize the agent HMAC key")
)

// The causes of ErrHMACKey. Each text is fixed, so an operator can see which
// part failed and no error of the database or the key wrapper gets out.
var (
	ErrHMACKeyRead    = fmt.Errorf("%w: the read of the stored key or of its installation key failed", ErrHMACKey)
	ErrHMACKeyInvalid = fmt.Errorf("%w: the stored key is not valid", ErrHMACKey)
	ErrHMACKeyOpen    = fmt.Errorf("%w: the installation key does not open the stored key", ErrHMACKey)
	ErrHMACKeyState   = fmt.Errorf("%w: the server cannot confirm the maintenance state", ErrHMACKey)
	ErrHMACKeyCreate  = fmt.Errorf("%w: the server cannot make and store a key", ErrHMACKey)
)

// HMACKeyStore holds one sealed installation key. Only an empty table
// returns ErrHMACKeyMissing. A read returns ErrHMACKeyRead or
// ErrHMACKeyInvalid. A write returns ErrHMACKeyInvalid for an empty key or a
// zero time, and ErrHMACKeyCreate for all other failures.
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
