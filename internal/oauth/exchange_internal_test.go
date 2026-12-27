package oauth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coreos/go-oidc/v3/oidc"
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

// TestTokenAuthStyleOfHostileDocuments sends the choice of the method one value
// of the discovery document at a time.
func TestTokenAuthStyleOfHostileDocuments(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, value string
		want        oauth2.AuthStyle
	}{
		{"null", `null`, oauth2.AuthStyleInHeader},
		{"empty list", `[]`, oauth2.AuthStyleInHeader},
		{"text", `"client_secret_basic"`, oauth2.AuthStyleAutoDetect},
		{"object", `{"client_secret_basic":true}`, oauth2.AuthStyleAutoDetect},
		{"numbers", `[1,2]`, oauth2.AuthStyleAutoDetect},
		{"control characters", `["none\r\nlevel=INFO"]`, oauth2.AuthStyleAutoDetect},
		{"long list", `["` + strings.Repeat(`x","`, 100_000) + `x"]`, oauth2.AuthStyleAutoDetect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := tokenAuthStyle(providerWithMethods(t, tc.value))
			if got != tc.want {
				t.Errorf("style = %v, want %v", got, tc.want)
			}

			checkStyleError(t, err, tc.want == oauth2.AuthStyleAutoDetect)
		})
	}
}

// checkStyleError fails unless err is ErrProvider with a short text on one line
// when the choice was refused, and nil when it was not.
func checkStyleError(t *testing.T, err error, refused bool) {
	t.Helper()

	switch {
	case !refused && err != nil:
		t.Errorf("error = %v, want nil", err)
	case refused && !errors.Is(err, ErrProvider):
		t.Fatalf("error = %v, want ErrProvider", err)
	case refused && (len(err.Error()) > 1000 || strings.ContainsAny(err.Error(), "\r\n")):
		t.Errorf("error has %d bytes or a line break, want at most 1000 on one line", len(err.Error()))
	default:
	}
}

// providerWithMethods reads a discovery document whose list of client
// authentication methods is the JSON text methods.
func providerWithMethods(t *testing.T, methods string) *oidc.Provider {
	t.Helper()

	var srv *httptest.Server

	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		doc := `{"issuer":"` + srv.URL + `","token_endpoint_auth_methods_supported":` + methods + `}`
		if _, err := w.Write([]byte(doc)); err != nil {
			t.Errorf("write the document: %v", err)
		}
	}))
	t.Cleanup(srv.Close)

	p, err := oidc.NewProvider(oidc.ClientContext(t.Context(), srv.Client()), srv.URL)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}

	return p
}
