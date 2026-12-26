//go:build e2e

package e2e

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// gotQueryHeader is the header in which the test backend returns the query that
// it got, as a quoted string.
const gotQueryHeader = "Got-Query"

// TestProxiesKeepTheQuery sends each query through both proxies of the suite
// and requires the same bytes at the backend. ReverseProxy removes a part that
// it cannot parse, so a test of the refusal of such a query would get the
// answer to another request. Remove keepQuery from a proxy and its cases fail.
func TestProxiesKeepTheQuery(t *testing.T) {
	t.Parallel()

	backend := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(gotQueryHeader, strconv.Quote(r.URL.RawQuery))
	}))
	t.Cleanup(backend.Close)

	one := startRecordingProxy(t, new(Recorder), backend.URL, nil)

	several := reserveHAProxy(t, new(Recorder), nil, nil, clusterOf(t, backend))
	several.StartTLS()

	for name, proxy := range map[string]*httptest.Server{"one server": one, "several instances": several} {
		for _, query := range []string{
			"organization=@server&objectID=a;b", "a=%zz", "a=1&%zz=2&b=3", "b=2&a=1", "a=%2f&b=+", "",
		} {
			t.Run(name+"/"+query, func(t *testing.T) {
				t.Parallel()

				if got := queryThrough(t, proxy, query); got != query {
					t.Errorf("the backend got the query %q, want %q", got, query)
				}
			})
		}
	}
}

// clusterOf returns a cluster with one healthy instance: backend.
func clusterOf(t *testing.T, backend *httptest.Server) *HACluster {
	t.Helper()

	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: backend.Certificate().Raw})
	file := filepath.Join(t.TempDir(), "backend.pem")

	if err := os.WriteFile(file, cert, 0o600); err != nil {
		t.Fatalf("write the certificate: %v", err)
	}

	var cfg backendConfig

	cfg.certFile = file

	cluster, err := newHACluster(cfg, 1)
	if err != nil {
		t.Fatalf("make the cluster: %v", err)
	}

	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatalf("parse the backend URL: %v", err)
	}

	instance := cluster.instances[0]
	instance.port = target.Port()
	instance.healthy.Store(true)
	t.Cleanup(instance.transport.CloseIdleConnections)

	return cluster
}

// queryThrough sends one GET with the raw query through proxy and returns the
// query that the backend got.
func queryThrough(t *testing.T, proxy *httptest.Server, query string) string {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, proxy.URL, http.NoBody)
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	req.URL.RawQuery = query

	resp, err := proxy.Client().Do(req)
	if err != nil {
		t.Fatalf("GET through the proxy: %v", err)
	}

	if err = resp.Body.Close(); err != nil {
		t.Fatalf("close the answer: %v", err)
	}

	got, err := strconv.Unquote(resp.Header.Get(gotQueryHeader))
	if err != nil {
		t.Fatalf("GET through the proxy = %d with no query of the backend: %v", resp.StatusCode, err)
	}

	return got
}
