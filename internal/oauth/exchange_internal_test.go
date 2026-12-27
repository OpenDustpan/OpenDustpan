package oauth

import (
	"errors"
	"net/http"
	"testing"

	"golang.org/x/oauth2"
)

// noRequest fails the test on any request.
type noRequest struct{ t *testing.T }

func (n noRequest) RoundTrip(*http.Request) (*http.Response, error) {
	n.t.Error("the client sent a request, want none")

	return nil, errors.ErrUnsupported
}

func TestExchangeCodeNeedsAStyle(t *testing.T) {
	t.Parallel()

	var (
		client http.Client
		cfg    oauth2.Config
	)

	client.Transport = noRequest{t: t}
	cfg.Endpoint.TokenURL = "https://idp.example/token"

	if _, err := exchangeCode(t.Context(), &client, &cfg, "code", "verifier"); !errors.Is(err, ErrConfig) {
		t.Fatalf("exchangeCode error = %v, want ErrConfig", err)
	}
}
