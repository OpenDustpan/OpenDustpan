package egress_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func TestCheckProviderNetworksRefusals(t *testing.T) {
	t.Parallel()

	many := strings.TrimSuffix(strings.Repeat("10.0.0.0/8=*;", egress.MaxProviderNetworks+1), ";")
	namespaces := make([]string, egress.MaxProviderNetworkNamespaces+1)

	for i := range namespaces {
		namespaces[i] = fmt.Sprintf("ns-n%d", i)
	}

	for _, value := range []string{
		"0.0.0.0/0=*",
		"::/0=*",
		"10.0.0.0/7=*",
		"127.0.0.0/8=*",
		"127.0.0.1/32=*",
		"169.254.0.0/16=*",
		"169.254.169.254/32=*",
		"fe80::/10=*",
		"::1/128=*",
		"::ffff:10.0.0.0/104=*",
		"10.0.0.1/8=*",
		"10.0.0.0/8 =*",
		"10.0.0.0/8",
		"=*",
		"vault.internal:8200=",
		"vault.internal=*",
		"vault.internal:0=*",
		"vault.internal:65536=*",
		"vault.internal:+80=*",
		"vault.internal:080=*",
		"Vault.internal:8200=*",
		"vault_internal:8200=*",
		"-vault.internal:8200=*",
		"vault..internal:8200=*",
		"localhost:8200=*",
		"db.localhost:5432=*",
		"2130706433:80=*",
		"0x7f.1:80=*",
		"127.0.0.1:8200=*",
		"169.254.169.254:80=*",
		"[::1]:8200=*",
		"[fe80::1%eth0]:80=*",
		"[fd00:ec2::254]:80=*",
		"[::ffff:10.0.0.5]:80=*",
		"100.64.0.1:80=*",
		"8.8.8.8:53=*",
		"vault.internal:8200=team",
		"vault.internal:8200=ns-a,ns-a",
		"vault.internal:8200=*,ns-a",
		"vault.internal:8200=ns-a,",
		"vault.internal:8200=ns-a;;10.0.0.0/8=*",
		"vault.internal:8200=ns-a;",
		many,
		"vault.internal:8200=" + strings.Join(namespaces, ","),
	} {
		t.Run(value[:min(len(value), 40)], func(t *testing.T) {
			t.Parallel()

			err := egress.CheckProviderNetworks(value)
			if !errors.Is(err, egress.ErrProviderNetwork) {
				t.Fatalf("ParseProviderNetworks(%q) = %v, want ErrProviderNetwork", value, err)
			}

			if strings.Contains(err.Error(), "vault") || strings.Contains(err.Error(), "ns-a") {
				t.Error("the error message echoes the value")
			}
		})
	}
}

func TestCheckProviderNetworksAccepts(t *testing.T) {
	t.Parallel()

	for _, value := range []string{
		"",
		"  ",
		"10.20.0.0/16=*",
		"vault.internal:8200=ns-team",
		"vault.internal:8200=ns-team,ns-ops; 10.20.0.0/16=*",
		"[fd00::5]:8200=*",
		"10.0.0.5:443=ns-team",
		"fd00:ec2::/32=*",
	} {
		if err := egress.CheckProviderNetworks(value); err != nil {
			t.Errorf("ParseProviderNetworks(%q) = %v", value, err)
		}
	}
}

func TestCheckProviderDial(t *testing.T) {
	t.Parallel()

	const networks = "vault.internal:8200=ns-team;10.30.0.0/16=ns-team,ns-ops;[fd00::5]:8200=*;" +
		"10.40.0.5:443=*;fd00:ec2::/32=*;100.64.0.0/16=*"

	if err := egress.CheckProviderNetworks(networks); err != nil {
		t.Fatalf("CheckProviderNetworks: %v", err)
	}

	const (
		team  = namespace.ID("ns-team")
		ops   = namespace.ID("ns-ops")
		other = namespace.ID("ns-other")
	)

	for _, tc := range []struct {
		want    error
		ns      namespace.ID
		host    string
		network string
		address string
		name    string
	}{
		{nil, other, "example.com", "tcp", "93.184.216.34:443", "public address"},
		{nil, other, "example.com", "tcp6", "[2606:4700::1]:8200", "public IPv6 address on another port"},
		{egress.ErrRefused, team, "vault.internal", "tcp", "127.0.0.1:8200", "loopback for a listed host"},
		{egress.ErrRefused, team, "vault.internal", "tcp6", "[::1]:8200", "IPv6 loopback for a listed host"},
		{egress.ErrRefused, team, "vault.internal", "tcp", "[::ffff:127.0.0.1]:8200", "mapped loopback"},
		{egress.ErrRefused, team, "metadata", "tcp", "169.254.169.254:80", "link-local metadata address"},
		{egress.ErrRefused, team, "vault.internal", "tcp", "169.254.10.1:8200", "link-local for a listed host"},
		{egress.ErrRefused, team, "vault.internal", "tcp6", "[fe80::1]:8200", "IPv6 link-local"},
		{egress.ErrRefused, team, "x.internal", "tcp6", "[fd00:ec2::254]:80", "metadata inside a listed range"},
		{egress.ErrRefused, team, "x.internal", "tcp", "100.64.0.1:443", "shared address space in a listed range"},
		{egress.ErrRefused, team, "x.internal", "tcp", "0.0.0.0:443", "unspecified address"},
		{egress.ErrRefused, team, "x.internal", "tcp", "224.0.0.1:443", "multicast address"},
		{egress.ErrRefused, team, "other.internal", "tcp", "192.168.1.10:443", "unlisted private address"},
		{egress.ErrRefused, team, "other.internal", "tcp", "10.1.2.3:8200", "listed port, unlisted host"},
		{nil, team, "vault.internal", "tcp", "10.1.2.3:8200", "listed host:port for its namespace"},
		{nil, team, "VAULT.internal.", "tcp", "10.1.2.3:8200", "listed host in another case"},
		{egress.ErrRefused, other, "vault.internal", "tcp", "10.1.2.3:8200", "listed host:port, other namespace"},
		{egress.ErrRefused, ops, "vault.internal", "tcp", "10.1.2.3:8200", "listed host:port, namespace of a range"},
		{egress.ErrRefused, team, "vault.internal", "tcp", "10.1.2.3:8201", "listed host on another port"},
		{nil, ops, "db.internal", "tcp", "10.30.1.1:5432", "listed range for its namespace"},
		{nil, ops, "db.internal", "tcp6", "[::ffff:10.30.1.1]:5432", "mapped address in a listed range"},
		{egress.ErrRefused, other, "db.internal", "tcp", "10.30.1.1:5432", "listed range, other namespace"},
		{nil, other, "kc.internal", "tcp6", "[fd00::5]:8200", "listed address for each namespace"},
		{egress.ErrRefused, other, "kc.internal", "tcp6", "[fd00::5]:22", "listed address on another port"},
		{nil, other, "any.internal", "tcp", "10.40.0.5:443", "listed address with any host name"},
		{egress.ErrRefused, team, "vault.internal", "udp", "10.1.2.3:8200", "not tcp"},
		{egress.ErrRefused, "team", "vault.internal", "tcp", "10.1.2.3:8200", "namespace that is not an ID"},
		{egress.ErrRefused, "", "example.com", "tcp", "93.184.216.34:443", "no namespace"},
		{egress.ErrRefused, team, "vault.internal", "tcp6", "[fd00::5%eth0]:8200", "address with a zone"},
		{egress.ErrRefused, team, "vault.internal", "tcp", "10.1.2.3", "address with no port"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := egress.CheckProviderDial(networks, tc.ns, tc.host, tc.network, tc.address)
			if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Fatalf("CheckProviderDial = %v, want %v", err, tc.want)
			}
		})
	}

	t.Run("no entries", func(t *testing.T) {
		t.Parallel()

		err := egress.CheckProviderDial("", team, "vault.internal", "tcp", "10.1.2.3:8200")
		if !errors.Is(err, egress.ErrRefused) {
			t.Errorf("CheckProviderDial of a private address = %v, want ErrRefused", err)
		}

		if err := egress.CheckProviderDial("", team, "example.com", "tcp", "93.184.216.34:443"); err != nil {
			t.Errorf("CheckProviderDial of a public address = %v", err)
		}
	})
}

func TestProviderNetworksWiden(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		old, next string
		want      bool
	}{
		{"", "", false},
		{"10.0.0.0/8=*", "", false},
		{"", "10.0.0.0/8=*", true},
		{"10.0.0.0/8=*", "10.20.0.0/16=ns-a", false},
		{"10.20.0.0/16=*", "10.0.0.0/8=*", true},
		{"10.0.0.0/8=ns-a", "10.0.0.0/8=ns-a,ns-b", true},
		{"10.0.0.0/8=ns-a", "10.0.0.0/8=*", true},
		{"10.0.0.0/8=ns-a,ns-b", "10.0.0.0/8=ns-b", false},
		{"10.0.0.0/8=*", "10.0.0.5:443=ns-a", false},
		{"10.0.0.5:443=*", "10.0.0.0/30=*", true},
		{"vault.internal:8200=ns-a", "vault.internal:8200=ns-a", false},
		{"vault.internal:8200=ns-a", "vault.internal:8201=ns-a", true},
		{"vault.internal:8200=ns-a", "vault2.internal:8200=ns-a", true},
		{"10.0.0.0/8=*", "vault.internal:8200=ns-a", true},
		{"vault.internal:8200=ns-a;vault.internal:8200=ns-b", "vault.internal:8200=ns-a,ns-b", false},
	} {
		t.Run(tc.old+" to "+tc.next, func(t *testing.T) {
			t.Parallel()

			if got := egress.ProviderNetworksWiden(tc.old, tc.next); got != tc.want {
				t.Errorf("ProviderNetworksWiden = %v, want %v", got, tc.want)
			}
		})
	}
}
