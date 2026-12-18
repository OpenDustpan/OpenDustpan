// Package connect picks the model adapter for a connection document and
// checks the base URL against the egress rules before it returns the model.
package connect

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/modeladapter"
	"opendustpan.org/opendustpan/internal/modeladapter/chatcompletions"
	"opendustpan.org/opendustpan/internal/modeladapter/messages"
	"opendustpan.org/opendustpan/pkg/egress"
)

// errNoHMACKey reports a call of NewModel with no key for the conversation
// key.
var errNoHMACKey = errors.New("the HMAC key of the installation is missing")

// ConnectedModel is the model of a connection. It holds the adapter that the
// format picked, and gives the port of ADR 121 through it.
type ConnectedModel struct {
	agent.Model
}

// ModelDeps is what NewModel needs besides the connection.
type ModelDeps struct {
	// Open reads the value of a secret item at the call.
	Open func(context.Context, agent.SecretRef) ([]byte, error)
	// HMACKey is the key of the installation. It makes the conversation key.
	HMACKey []byte
	// Allow and PublicOnly are the egress rules of the installation.
	Allow      egress.Allowlist
	PublicOnly egress.PublicOnly
	// Now is the clock of the adapter. It reads the time of a wait.
	Now func() time.Time
	// Log is the logger of the adapter.
	Log *slog.Logger
}

// NewModel returns the model of ADR 121 for a connection. It picks the
// adapter by the format of the document from a fixed list, and fails closed
// with agent.ErrFormatNotSupported for any other format. The adapter reads
// each secret through open at the call, and never keeps a value.
//
// NewModel checks the base URL against the egress rules before it returns,
// and the client of the adapter checks each resolved address when the
// connection opens, with a guard that is made from the same rules.
// Defense in depth: the document is checked when an administrator saves it;
// these checks stay so that a document that an older release stored, or a
// rule that changed since, cannot reach a refused address.
func NewModel(spec agent.ConnectionSpec, deps ModelDeps) (*ConnectedModel, error) {
	settings := spec.Settings()

	switch settings.Format {
	case chatcompletions.Format, messages.Format:
	default:
		return nil, fmt.Errorf("%w: %q", agent.ErrFormatNotSupported, settings.Format)
	}

	if deps.Open == nil || deps.Now == nil || deps.Log == nil {
		return nil, fmt.Errorf("%w: the secret reader, the clock and the logger are required", agent.ErrInvalid)
	}

	if len(deps.HMACKey) == 0 {
		return nil, errNoHMACKey
	}

	if err := egress.CheckModelURL(settings.BaseURL, deps.Allow, deps.PublicOnly); err != nil {
		return nil, fmt.Errorf("the base URL of the connection is refused: %w", err)
	}

	ep := &modeladapter.Endpoint{
		Settings:    settings,
		Path:        "",
		Open:        deps.Open,
		Client:      modeladapter.NewClient(modeladapter.NewDialGuard(deps.Allow, deps.PublicOnly)),
		Clock:       deps.Now,
		Log:         deps.Log,
		HMACKey:     deps.HMACKey,
		Accept:      "",
		IdleTimeout: 0,
	}

	if settings.Format == messages.Format {
		m, err := messages.New(ep)
		if err != nil {
			return nil, fmt.Errorf("messages adapter: %w", err)
		}

		return &ConnectedModel{Model: m}, nil
	}

	m, err := chatcompletions.New(ep)
	if err != nil {
		return nil, fmt.Errorf("chat completions adapter: %w", err)
	}

	return &ConnectedModel{Model: m}, nil
}
