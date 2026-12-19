package egresshttp_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/egress/egresshttp"
	"opendustpan.org/opendustpan/internal/egress/providernet"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

const providerTeam = namespace.ID("ns-team")

func providerNetworks(t *testing.T) string {
	t.Helper()

	const n = "vault.internal:8200=ns-team;10.30.0.0/16=ns-team"
	if err := providernet.CheckNetworks(n); err != nil {
		t.Fatalf("CheckProviderNetworks: %v", err)
	}

	return n
}

// The dial guard alone: each case calls the Control function with the
// resolved address, as the dialer does after the name lookup.
func TestProviderControl(t *testing.T) {
	t.Parallel()

	n := providerNetworks(t)

	for _, tc := range []struct {
		want    error
		ns      namespace.ID
		host    string
		address string
		name    string
	}{
		{nil, providerTeam, "vault.internal", "10.1.2.3:8200", "listed host:port"},
		{nil, "ns-other", "example.com", "93.184.216.34:443", "public address"},
		{egress.ErrRefused, "ns-other", "vault.internal", "10.1.2.3:8200", "listed host:port, other namespace"},
		{egress.ErrRefused, providerTeam, "vault.internal", "127.0.0.1:8200", "loopback"},
		{egress.ErrRefused, providerTeam, "vault.internal", "169.254.169.254:8200", "link-local"},
		{egress.ErrRefused, providerTeam, "other.internal", "192.168.0.5:443", "unlisted private address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := egresshttp.ProviderControl(n, tc.ns, tc.host)("tcp4", tc.address, nil)
			if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Fatalf("Control = %v, want %v", err, tc.want)
			}

			if err != nil && !errors.Is(err, egresshttp.ErrDialRefused) {
				t.Error("the refusal is not ErrDialRefused")
			}
		})
	}
}

// The client: each URL is refused before or at the dial, and no connection
// opens.
func TestProviderClientRefusals(t *testing.T) {
	t.Parallel()

	port, accepts := countingListener(t)

	for _, tc := range []struct {
		answer netip.Addr
		ns     namespace.ID
		url    string
		name   string
	}{
		{netip.Addr{}, providerTeam, "http://vault.internal:" + port + "/", "plain http"},
		{netip.Addr{}, providerTeam, "https://user@vault.internal:" + port + "/", "user information"},
		{netip.Addr{}, providerTeam, "https://vault.internal:" + port + "/#f", "fragment"},
		{netip.Addr{}, providerTeam, "https://localhost:" + port + "/", "localhost"},
		{netip.Addr{}, providerTeam, "https://2130706433:" + port + "/", "host that is a number"},
		{netip.Addr{}, providerTeam, "https://127.0.0.1:" + port + "/", "loopback literal"},
		{netip.Addr{}, providerTeam, "https://[::1]:" + port + "/", "IPv6 loopback literal"},
		{netip.Addr{}, providerTeam, "https://169.254.169.254/", "metadata literal"},
		{netip.Addr{}, "ns-other", "https://10.30.0.9/", "listed range, other namespace"},
		{netip.Addr{}, providerTeam, "https://10.99.0.9/", "unlisted private literal"},
		// An IP literal in an opened range skips the rules of a host name, so
		// each of these is refused by its own check of the URL alone.
		{netip.Addr{}, providerTeam, "http://10.30.0.9/", "plain http to an opened literal"},
		{netip.Addr{}, providerTeam, "https://user@10.30.0.9/", "user information on an opened literal"},
		{netip.Addr{}, providerTeam, "https://10.30.0.9/#f", "fragment on an opened literal"},
		{netip.MustParseAddr("127.0.0.1"), providerTeam, "https://vault.internal:" + port + "/", "listed name on loopback"},
		{netip.MustParseAddr("169.254.169.254"), providerTeam, "https://vault.internal:8200/", "listed name on metadata"},
		{netip.MustParseAddr("10.30.0.9"), "ns-other", "https://vault.internal:8200/", "listed name, other namespace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			opts := egresshttp.Options{TLS: tlspolicy.Policy{}, RootCAs: nil, Resolver: nil}
			if tc.answer.IsValid() {
				opts.Resolver = fakeResolver(t, []netip.Addr{tc.answer})
			}

			c, err := egresshttp.ProviderClient(providerNetworks(t), tc.ns, nil, opts)
			if err != nil {
				t.Fatalf("ProviderClient: %v", err)
			}

			t.Cleanup(c.CloseIdleConnections)

			err = get(t, c, tc.url)
			if !errors.Is(err, egress.ErrRefused) {
				t.Fatalf("Do = %v, want ErrRefused", err)
			}

			// A URL with no name to resolve is refused before any dial, by
			// the check of the URL alone.
			if !tc.answer.IsValid() && errors.Is(err, egresshttp.ErrDialRefused) {
				t.Errorf("the dial guard refused %s, want a refusal of the URL check", tc.url)
			}
		})
	}

	if accepts.Load() != 0 {
		t.Errorf("%d connections opened", accepts.Load())
	}
}

// get sends a GET of url with c and returns the error of the request.
func get(t *testing.T, c *http.Client, url string) error {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("get: %w", err)
	}

	if cerr := resp.Body.Close(); cerr != nil {
		t.Error(cerr)
	}

	return nil
}

func TestProviderClientRefusesARedirectAndABadNamespace(t *testing.T) {
	t.Parallel()

	opts := egresshttp.Options{TLS: tlspolicy.Policy{}, RootCAs: nil, Resolver: nil}

	c, err := egresshttp.ProviderClient(providerNetworks(t), providerTeam, nil, opts)
	if err != nil {
		t.Fatalf("ProviderClient: %v", err)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://vault.internal:8200/b", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	if rerr := c.CheckRedirect(req, []*http.Request{req}); !errors.Is(rerr, egress.ErrRefused) {
		t.Errorf("CheckRedirect = %v, want ErrRefused", rerr)
	}

	_, err = egresshttp.ProviderClient("127.0.0.1:80=*", providerTeam, nil, opts)
	if !errors.Is(err, egress.ErrRefused) {
		t.Errorf("ProviderClient with a loopback entry = %v, want ErrRefused", err)
	}

	for _, ns := range []namespace.ID{"", "team", "ns-"} {
		if _, err := egresshttp.ProviderClient(providerNetworks(t), ns, nil, opts); !errors.Is(err, egress.ErrRefused) {
			t.Errorf("ProviderClient(%q) = %v, want ErrRefused", ns, err)
		}
	}
}
