package connect_test

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/modeladapter/connect"
	"opendustpan.org/opendustpan/pkg/egress"
)

func spec(t *testing.T, format, base string) agent.ConnectionSpec {
	t.Helper()

	doc := `{"version":1,"format":"` + format + `","baseURL":"` + base + `","model":"m","auth":{"none":true},` +
		`"outputTokens":{"field":"max_tokens","max":100},"tools":{"choice":"auto","parallel":"omit"}}`

	s, err := agent.ParseConnectionSpec([]byte(doc))
	if err != nil {
		t.Fatalf("ParseConnectionSpec() = %v", err)
	}

	return s
}

func open(context.Context, agent.SecretRef) ([]byte, error) { return nil, nil }

func now() time.Time { return time.Time{} }

func deps(key []byte, allow egress.Allowlist) connect.ModelDeps {
	return connect.ModelDeps{
		Open: open, HMACKey: key, Allow: allow, PublicOnly: false, Now: now, Log: slog.Default(),
	}
}

func hostAllowlist() egress.Allowlist {
	return egress.Allowlist{Hosts: []string{"models.example.com"}, CIDRs: nil}
}

func TestNewModel_Formats(t *testing.T) {
	t.Parallel()

	for _, format := range []string{"chat-completions", "messages"} {
		m, err := connect.NewModel(spec(t, format, "https://models.example.com/v1"), deps([]byte("k"), hostAllowlist()))
		if err != nil {
			t.Fatalf("NewModel(%s) = %v", format, err)
		}

		if info := m.Info(); info.Provider != format || info.Model != "m" {
			t.Fatalf("Info() = %+v, want the format and the model", info)
		}
	}
}

func TestNewModel_FailsClosed(t *testing.T) {
	t.Parallel()

	metadataRule := egress.Allowlist{Hosts: []string{"models.example.com"}, CIDRs: []egress.CIDRRule{
		{CIDR: netip.MustParsePrefix("169.254.0.0/16"), Port: 80, HTTP: true},
	}}

	cases := []struct {
		name  string
		spec  agent.ConnectionSpec
		allow egress.Allowlist
		key   []byte
		want  error
	}{
		{"zero spec has no format", agent.ConnectionSpec{}, hostAllowlist(), []byte("k"), agent.ErrFormatNotSupported},
		{
			"host not in the allowlist", spec(t, "messages", "https://other.example.com/v1"),
			hostAllowlist(), []byte("k"), egress.ErrRefused,
		},
		{
			"loopback with no rule", spec(t, "messages", "https://127.0.0.1/v1"),
			hostAllowlist(), []byte("k"), egress.ErrRefused,
		},
		{
			"metadata with a rule", spec(t, "messages", "http://169.254.169.254:80/v1"),
			metadataRule, []byte("k"), egress.ErrRefused,
		},
		{"no HMAC key", spec(t, "messages", "https://models.example.com/v1"), hostAllowlist(), nil, nil},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			_, err := connect.NewModel(c.spec, deps(c.key, c.allow))
			if err == nil || (c.want != nil && !errors.Is(err, c.want)) {
				t.Fatalf("NewModel() = %v, want %v", err, c.want)
			}
		})
	}
}
