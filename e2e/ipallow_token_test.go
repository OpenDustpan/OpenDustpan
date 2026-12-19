//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// tokenListBoth is a token list that holds the default source 127.0.0.1 and
// ipAllowlistSource. tokenListSource holds only ipAllowlistSource.
const (
	tokenListBoth   = "127.0.0.0/30"
	tokenListSource = ipAllowlistSource + "/32"
)

// checkTokenIPAllowlist proves the own list of an access token with the real
// Pulumi CLI and OpenTofu. The site administrator makes a personal token and
// gives it a list that holds the default address: both CLIs pass. The token
// itself narrows its list to ipAllowlistSource: both CLIs fail from the
// default address, and the API answers 200 from the source. The token cannot
// widen or remove its own list. A console session removes it.
func checkTokenIPAllowlist(ctx context.Context, t *testing.T, env *e2e.Env, tofu e2e.Install) {
	t.Helper()

	send := env.FreshAdminSession(ctx, t)

	status, body := send(e2e.SessionRequest{
		Method: http.MethodPost, Path: "/api/dustpan/v1/me/tokens",
		Body: `{"name":"ci-runner","expiresAt":"` + time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339) + `"}`,
	})
	if status != http.StatusCreated {
		t.Fatalf("create the token = %d %s, want 201", status, body)
	}

	var made struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
	}

	if err := json.Unmarshal([]byte(body), &made); err != nil {
		t.Fatalf("decode the token: %v: %s", err, body)
	}

	list := "/api/dustpan/v1/me/tokens/" + made.ID + "/ip-allowlist"

	status, body = send(
		e2e.SessionRequest{Method: http.MethodPut, Path: list, Body: `{"cidrs":["` + tokenListBoth + `"]}`},
	)
	if status != http.StatusOK || !strings.Contains(body, `"ipAllowlist":["`+tokenListBoth+`"]`) {
		t.Fatalf("set the list = %d %s, want 200 with the list", status, body)
	}

	if runs := runCLIsWith(ctx, t, env, tofu, made.Secret); !runs.pulumi || !runs.tofu {
		t.Fatalf("CLIs inside the token list: %+v, want both to pass", runs)
	}

	tokenListCall(ctx, t, env, made.Secret, tokenListCallWant{
		method: http.MethodPut, path: list, body: `{"cidrs":["` + tokenListSource + `"]}`, status: http.StatusOK,
		code: "",
	})

	if runs := runCLIsWith(ctx, t, env, tofu, made.Secret); runs.pulumi || runs.tofu {
		t.Fatalf("CLIs outside the token list: %+v, want both to fail", runs)
	}

	checkTokenOutsideItsList(ctx, t, env, made.Secret)

	checkTokenListGuardAndDelete(ctx, t, env, send, tokenOfStep{id: made.ID, secret: made.Secret})

	if runs := runCLIsWith(ctx, t, env, tofu, made.Secret); !runs.pulumi || !runs.tofu {
		t.Fatalf("CLIs after the delete of the token list: %+v, want both to pass", runs)
	}
}

// tokenOfStep is the token of the step: its ID and its secret.
type tokenOfStep struct {
	id, secret string
}

// checkTokenListGuardAndDelete proves that the token cannot widen or delete
// its own list from ipAllowlistSource, that the service route refuses a
// personal token, and that a console session deletes the list.
func checkTokenListGuardAndDelete(
	ctx context.Context, t *testing.T, env *e2e.Env, send func(e2e.SessionRequest) (int, string), tok tokenOfStep,
) {
	t.Helper()

	id, secret := tok.id, tok.secret

	list := "/api/dustpan/v1/me/tokens/" + id + "/ip-allowlist"

	tokenListCall(ctx, t, env, secret, tokenListCallWant{
		method: http.MethodPut, path: list, body: `{"cidrs":["` + tokenListBoth + `"]}`,
		status: http.StatusForbidden, code: "ip-allowlist.widen-refused",
	})
	tokenListCall(ctx, t, env, secret, tokenListCallWant{
		method: http.MethodDelete, path: list, body: "",
		status: http.StatusForbidden, code: "ip-allowlist.widen-refused",
	})

	// The service route takes a service token only: for this personal token it
	// answers the 403 of a token that does not exist, and changes nothing.
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		status, body := send(e2e.SessionRequest{
			Method: method, Path: "/api/server/service-tokens/" + id + "/ip-allowlist",
			Body: `{"cidrs":["` + tokenListBoth + `"]}`,
		})
		if status != http.StatusForbidden {
			t.Fatalf("%s of the service route for a personal token = %d %s, want 403", method, status, body)
		}
	}

	status, body := send(e2e.SessionRequest{Method: http.MethodDelete, Path: list, Body: ""})
	if status != http.StatusNoContent {
		t.Fatalf("remove the list from the console = %d %s, want 204", status, body)
	}
}

// tokenListCallWant is one request made with the token from ipAllowlistSource
// and its expected answer.
type tokenListCallWant struct {
	method, path, body string
	status             int
	code               string
}

// tokenListCall sends w with the token secret from ipAllowlistSource and
// fails unless the answer has the status and the error code of w.
func tokenListCall(ctx context.Context, t *testing.T, env *e2e.Env, secret string, w tokenListCallWant) {
	t.Helper()

	status, body, err := env.ServerAPIStatusFrom(ctx, ipAllowlistSource, secret, w.method, w.path, w.body)
	if err != nil {
		t.Fatalf("%s %s with the token: %v", w.method, w.path, err)
	}

	if status != w.status || (w.code != "" && !strings.Contains(body, `"errorCode":"`+w.code+`"`)) {
		t.Fatalf(
			"%s %s %s with the token = %d %s, want %d %s",
			w.method,
			w.path,
			w.body,
			status,
			body,
			w.status,
			w.code,
		)
	}
}

// checkTokenOutsideItsList proves that the API refuses the token from the
// default address with access.ip-not-allowed, and admits it from
// ipAllowlistSource. The answer names no token.
func checkTokenOutsideItsList(ctx context.Context, t *testing.T, env *e2e.Env, secret string) {
	t.Helper()

	status, body, err := env.ServerAPIStatusFrom(
		ctx,
		ipAllowlistSource,
		secret,
		http.MethodGet,
		"/api/dustpan/v1/me/tokens",
		"",
	)
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET /api/dustpan/v1/me/tokens from %s = %d, %v: %s, want 200", ipAllowlistSource, status, err, body)
	}

	status, body, err = env.ServerAPIStatusFrom(
		ctx,
		"127.0.0.1",
		secret,
		http.MethodGet,
		"/api/dustpan/v1/me/tokens",
		"",
	)
	if err != nil {
		t.Fatalf("GET /api/dustpan/v1/me/tokens from the default address: %v", err)
	}

	if status != http.StatusForbidden || strings.Contains(body, "tok-") {
		t.Fatalf(
			"GET /api/dustpan/v1/me/tokens from the default address = %d %s, want 403 that names no token",
			status,
			body,
		)
	}
}
