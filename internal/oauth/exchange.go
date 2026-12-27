package oauth

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Client authentication methods of a token endpoint, as OpenID Connect names
// them.
const (
	authMethodBasic = "client_secret_basic"
	authMethodPost  = "client_secret_post"
)

// tokenAuthStyle returns how the client authenticates at the token endpoint
// of p. It uses HTTP Basic when the discovery document names it or names no
// method, because OpenID Connect Discovery makes it the default. It sends
// the secret in the body only when the document names that method and not
// HTTP Basic. It returns ErrProvider when the document names neither.
func tokenAuthStyle(p *oidc.Provider) (oauth2.AuthStyle, error) {
	var meta struct {
		Methods []string `json:"token_endpoint_auth_methods_supported"` //nolint:tagliatelle // The OpenID Connect wire name; it must not change.
	}

	if err := p.Claims(&meta); err != nil {
		return oauth2.AuthStyleAutoDetect, fmt.Errorf("%w: discovery: %w", ErrProvider, err)
	}

	switch {
	case len(meta.Methods) == 0, slices.Contains(meta.Methods, authMethodBasic):
		return oauth2.AuthStyleInHeader, nil
	case slices.Contains(meta.Methods, authMethodPost):
		return oauth2.AuthStyleInParams, nil
	default:
		return oauth2.AuthStyleAutoDetect, fmt.Errorf(
			"%w: discovery names no supported client authentication method %q, want %s or %s",
			ErrProvider, meta.Methods, authMethodBasic, authMethodPost,
		)
	}
}

// exchangeCode sends the code of a callback to the token endpoint of cfg one
// time. A code works once. So a second request after a timeout gets the
// answer invalid_grant, which hides the timeout, and a provider can treat it
// as a replay.
func exchangeCode(
	ctx context.Context, client *http.Client, cfg *oauth2.Config, code, verifier string,
) (*oauth2.Token, error) {
	// Defense in depth: each constructor sets the style. This check stays so
	// that a new constructor cannot leave the choice to the oauth2 package,
	// which sends the code again after any error.
	if cfg.Endpoint.AuthStyle == oauth2.AuthStyleAutoDetect {
		return nil, fmt.Errorf("%w: the client authentication method is not set", ErrConfig)
	}

	token, err := cfg.Exchange(
		context.WithValue(ctx, oauth2.HTTPClient, client), code, oauth2.VerifierOption(verifier),
	)
	if err != nil {
		return nil, exchangeError(err)
	}

	return token, nil
}
