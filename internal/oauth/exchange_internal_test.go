package oauth

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

// roundTrip is a transport that is a function.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// answer returns a transport that gives each request the status, the Location
// header and the JSON body.
func answer(status int, location, body string) roundTrip {
	return func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "application/json")

		if location != "" {
			rec.Header().Set("Location", location)
		}

		rec.WriteHeader(status)

		if _, err := rec.WriteString(body); err != nil {
			return nil, fmt.Errorf("write the answer: %w", err)
		}

		resp := rec.Result()
		resp.Request = r

		return resp, nil
	}
}

// TestExchangeErrorsHoldNoSecret gives the client answers that echo its request.
func TestExchangeErrorsHoldNoSecret(t *testing.T) {
	t.Parallel()

	const echo = "code=c0de&code_verifier=ver1fier&client_secret=s3cret"

	for _, tc := range []struct {
		name, location, body, want string
		status                     int
	}{
		{"location", "https://other.example/%zz?" + echo, "", "status 307", http.StatusTemporaryRedirect},
		{"found", "https://other.example/%zz?" + echo, "", "status 302", http.StatusFound},
		{"error code", "", `{"error":"` + echo + `"}`, "status 400", http.StatusBadRequest},
		{"error code of an answer 200", "", `{"error":"` + echo + `"}`, "status 200", http.StatusOK},
		{"description", "", `{"error":"invalid_grant","error_description":"` + echo + `"}`, `"invalid_grant"`, 400},
		{"long error code", "", `{"error":"` + strings.Repeat("a", 900_000) + `"}`, "status 400", 400},
		{"body", "", echo, "status 400", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var (
				client http.Client
				cfg    oauth2.Config
			)

			client.Transport = answer(tc.status, tc.location, tc.body)
			cfg.ClientID, cfg.ClientSecret = "cid", "s3cret"
			cfg.Endpoint.TokenURL, cfg.Endpoint.AuthStyle = "https://idp.example/token", oauth2.AuthStyleInParams

			_, err := exchangeCode(t.Context(), &client, &cfg, "c0de", "ver1fier")
			if !errors.Is(err, ErrProvider) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("exchangeCode error = %.300v, want ErrProvider with %s", err, tc.want)
			}

			for _, secret := range []string{"c0de", "ver1fier", "s3cret"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("the error holds %q", secret)
				}
			}

			if n := len(err.Error()); n > 300 {
				t.Errorf("the error has %d bytes, want at most 300", n)
			}
		})
	}
}

// TestExchangeClientAlone checks each rule of the client of the token request
// with no help of the other one.
func TestExchangeClientAlone(t *testing.T) {
	t.Parallel()

	var base http.Client

	base.Transport = answer(http.StatusTemporaryRedirect, "https://other.example/token", "")
	base.Timeout = 7 * time.Second

	c := exchangeClient(&base)
	if c.Timeout != base.Timeout {
		t.Errorf("timeout = %s, want %s", c.Timeout, base.Timeout)
	}

	if err := c.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Errorf("redirect rule = %v, want ErrUseLastResponse", err)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://idp.example/token", http.NoBody)

	resp, err := c.Transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if got := resp.Header.Get("Location"); got != "" {
		t.Errorf("Location = %q, want none", got)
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
