package egresshttp_test

import (
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/egress/egresshttp"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// A same-origin target passes the URL and dial checks. Only NoRedirect
// prevents the client from sending the request again.
func TestDialGuardRefusalsRedirect(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		policy   egress.Redirects
		status   int
		requests int32
	}{
		{"refuse", egress.NoRedirect, http.StatusTemporaryRedirect, 1},
		{"follow", egress.SameHost, http.StatusNoContent, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkSameOriginRedirect(t, tc.policy, tc.status, tc.requests)
		})
	}
}

func checkSameOriginRedirect(t *testing.T, policy egress.Redirects, status int, count int32) {
	t.Helper()

	var requests atomic.Int32

	srv, pool := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)

		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/target", http.StatusTemporaryRedirect)

			return
		}

		w.WriteHeader(http.StatusNoContent)
	})
	client := egresshttp.ClientWith(
		loopbackRules(t), policy, egress.HTTPSOnly,
		egresshttp.Options{TLS: tlspolicy.Policy{}, RootCAs: pool, Resolver: nil},
	)
	t.Cleanup(client.CloseIdleConnections)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/start", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := client.Do(req)
	if err == nil {
		if cerr := resp.Body.Close(); cerr != nil {
			t.Error(cerr)
		}
	}

	if n := requests.Load(); n != count {
		t.Errorf("received %d requests, want %d", n, count)
	}

	if policy == egress.NoRedirect {
		if !errors.Is(err, egress.ErrRefused) || errors.Is(err, egresshttp.ErrDialRefused) {
			t.Errorf("Do = %v, want a redirect refusal", err)
		}
	} else if err != nil {
		t.Fatalf("Do = %v, want nil", err)
	}

	checkRedirectResponse(t, resp, policy, status)
}

func checkRedirectResponse(t *testing.T, resp *http.Response, policy egress.Redirects, status int) {
	t.Helper()

	if resp == nil {
		t.Fatal("missing response")
	}

	if resp.StatusCode != status {
		t.Errorf("status = %d, want %d", resp.StatusCode, status)
	}

	if policy == egress.NoRedirect && resp.Header.Get("Location") != "/target" {
		t.Error("want the original redirect to /target")
	}
}
