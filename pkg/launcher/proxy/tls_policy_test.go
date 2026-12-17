package proxy_test

import (
	"crypto/tls"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/proxy"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

func tlsEnv(t *testing.T, version uint16, mode string) *env {
	t.Helper()
	var key string
	return newEnv(t, func(o *options) { o.maxTLS = version }, withRules(func(port int) string {
		key = net.JoinHostPort(testHost, strconv.Itoa(port))
		return defaultRules(port)
	}), withConfig(func(cfg proxy.Config) proxy.Config {
		var keys []string
		switch mode {
		case "match":
			keys = []string{key}
		case "wrong port":
			keys = []string{testHost + ":443"}
		case "default", "all":
		default:
			t.Fatalf("unknown TLS mode %q", mode)
		}
		policy, err := tlspolicy.New(mode == "all", keys)
		if err != nil {
			t.Fatal(err)
		}
		cfg.TLS = policy
		return cfg
	}))
}

func TestUpstreamTLSUsesPolicy(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"default", "match", "wrong port"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			e := tlsEnv(t, tls.VersionTLS12, mode)
			r := e.get(t, http1, "/v1/item")
			rec := e.sink.lastReq(t, 1)
			if mode == "match" {
				if r.status != http.StatusOK || rec.Reason != proxy.ReasonNone {
					t.Errorf("expected success: %+v, %+v", r, rec)
				}
				return
			}
			want := testHost + ":" + portOf(e)
			if r.status != http.StatusBadGateway || rec.Reason != proxy.ReasonTLSVersion || rec.Host != want ||
				!strings.Contains(string(rec.Reason), "--tls12-destinations") {
				t.Fatalf("want dial failure with %q, got %+v and %+v", want, r, rec)
			}
		})
	}
}

func TestEndTLSUsesListener(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"match", "all"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			e := tlsEnv(t, tls.VersionTLS13, mode)
			c := stepTLS12(t, e)
			r, err := tryGet(t, c, e.base()+"/v1/item", "")
			if mode == "match" {
				if err == nil || len(e.up.requests()) != 0 {
					t.Errorf("destination key changed listener: %+v, %v", r, err)
				}
				return
			}
			if err != nil || r.status != http.StatusOK {
				t.Errorf("all: %+v, %v", r, err)
			}
		})
	}
}

func stepTLS12(t *testing.T, e *env) *http.Client {
	t.Helper()
	c := e.client(t, http1)
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatal("expected HTTP transport")
	}
	tr.TLSClientConfig.MaxVersion = tls.VersionTLS12
	return c
}
