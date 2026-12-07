package tlspolicy_test

import (
	"crypto/tls"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

const (
	testDest    = "ldap.corp.example:636"
	testSetting = "--tls12-destinations"
)

// fakeError is an error with a fixed text, for a handshake error of the test.
type fakeError string

// Error answers the text of the error.
func (e fakeError) Error() string {
	return string(e)
}

// TestNew proves that New accepts only an exact host:port key and refuses
// every other form, with ErrBadKey.
func TestNew(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		keys  []string
		valid bool
	}{
		{name: "exact key", keys: []string{testDest}, valid: true},
		{name: "upper case is normalized", keys: []string{"LDAP.Corp.Example:636"}, valid: true},
		{name: "IPv4 literal", keys: []string{"10.1.2.3:636"}, valid: true},
		{name: "IPv6 literal", keys: []string{"[2001:db8::1]:636"}, valid: true},
		{name: "wildcard host", keys: []string{"*.corp.example:636"}, valid: false},
		{name: "CIDR range", keys: []string{"10.0.0.0/8"}, valid: false},
		{name: "CIDR range with a port", keys: []string{"10.0.0.0/8:636"}, valid: false},
		{name: "no port", keys: []string{"ldap.corp.example"}, valid: false},
		{name: "no host", keys: []string{":636"}, valid: false},
		{name: "port zero", keys: []string{"ldap.corp.example:0"}, valid: false},
		{name: "port above 65535", keys: []string{"ldap.corp.example:65536"}, valid: false},
		{name: "port not a number", keys: []string{"ldap.corp.example:ldap"}, valid: false},
		{name: "IPv6 zone", keys: []string{"[fe80::1%eth0]:636"}, valid: false},
		{name: "empty key", keys: []string{""}, valid: false},
		{name: "duplicate key", keys: []string{testDest, "LDAP.corp.example:636"}, valid: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := tlspolicy.New(false, tc.keys)

			if tc.valid {
				if err != nil {
					t.Fatalf("New(%q) = %v, want no error", tc.keys, err)
				}

				return
			}

			if !errors.Is(err, tlspolicy.ErrBadKey) {
				t.Fatalf("New(%q) = %v, want ErrBadKey", tc.keys, err)
			}
		})
	}
}

// TestMinVersionFor proves that a destination gets TLS 1.2 only through an
// exact normalized key or through allowAll, and TLS 1.3 in every other case.
func TestMinVersionFor(t *testing.T) {
	t.Parallel()

	listed, err := tlspolicy.New(false, []string{testDest})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	mixed, err := tlspolicy.New(false, []string{"LDAP.Corp.Example:636"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	all, err := tlspolicy.New(true, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	tests := []struct {
		name     string
		policy   tlspolicy.Policy
		hostport string
		want     uint16
	}{
		{name: "zero policy", policy: tlspolicy.Policy{}, hostport: testDest, want: tls.VersionTLS13},
		{name: "listed key", policy: listed, hostport: testDest, want: tls.VersionTLS12},
		{
			name: "key written in mixed case, lower-case value", policy: mixed,
			hostport: testDest, want: tls.VersionTLS12,
		},
		{name: "same host, other port", policy: listed, hostport: "ldap.corp.example:389", want: tls.VersionTLS13},
		{name: "key in another case", policy: listed, hostport: "LDAP.corp.example:636", want: tls.VersionTLS12},
		{name: "trailing dot", policy: listed, hostport: "ldap.corp.example.:636", want: tls.VersionTLS13},
		{name: "no port", policy: listed, hostport: "ldap.corp.example", want: tls.VersionTLS13},
		{name: "port zero", policy: listed, hostport: "ldap.corp.example:0", want: tls.VersionTLS13},
		{name: "all connections", policy: all, hostport: "other.example:443", want: tls.VersionTLS12},
		{name: "all connections, value that does not parse", policy: all, hostport: "::::", want: tls.VersionTLS13},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := tc.policy.MinVersionFor(tc.hostport)
			if got != tc.want {
				t.Fatalf("MinVersionFor(%q) = %#x, want %#x", tc.hostport, got, tc.want)
			}

			// No value of the policy is lower than TLS 1.2 (ADR 399 decision 4).
			if got != tls.VersionTLS12 && got != tls.VersionTLS13 {
				t.Fatalf("MinVersionFor(%q) = %#x, which is below TLS 1.2", tc.hostport, got)
			}
		})
	}
}

// TestListenerIgnoresDestinationKeys proves that the listener takes TLS 1.2
// only from allowAll: a destination key never changes it (ADR 399 decision 2).
func TestListenerIgnoresDestinationKeys(t *testing.T) {
	t.Parallel()

	keyed, err := tlspolicy.New(false, []string{testDest})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	all, err := tlspolicy.New(true, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	allAndKeyed, err := tlspolicy.New(true, []string{testDest})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	tests := []struct {
		name   string
		policy tlspolicy.Policy
		want   uint16
	}{
		{name: "zero policy", policy: tlspolicy.Policy{}, want: tls.VersionTLS13},
		{name: "destination key, server host", policy: keyed, want: tls.VersionTLS13},
		{name: "all connections", policy: all, want: tls.VersionTLS12},
		{name: "all connections with a key", policy: allAndKeyed, want: tls.VersionTLS12},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.policy.Listener(); got != tc.want {
				t.Fatalf("Listener() = %#x, want %#x", got, tc.want)
			}
		})
	}
}

// TestWrapHandshake proves that only a handshake that fails on the version is
// wrapped with ErrVersionRefused. Every other error comes back as it is.
func TestWrapHandshake(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		// want is "refused" for a version failure, "kept" for an error that
		// comes back as it is, and "nil" for a nil error.
		want string
	}{
		{
			name: "protocol version alert",
			err:  fakeError("remote error: tls: protocol version not supported"),
			want: "refused",
		},
		{
			name: "server selected an unsupported version",
			err:  fakeError("tls: server selected unsupported protocol version 301"),
			want: "refused",
		},
		{
			name: "dial timeout",
			err:  fakeError("dial tcp 10.0.0.5:636: i/o timeout"),
			want: "kept",
		},
		{name: "no error", err: nil, want: "nil"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := tlspolicy.WrapHandshake(tc.err, testDest, testSetting)

			switch tc.want {
			case "nil":
				checkNilWrap(t, got)
			case "kept":
				checkKeptWrap(t, got, tc.err)
			default:
				checkRefusedWrap(t, got)
			}
		})
	}
}

// checkNilWrap checks that WrapHandshake answers nil for a nil error.
func checkNilWrap(t *testing.T, got error) {
	t.Helper()

	if got != nil {
		t.Fatalf("WrapHandshake(nil) = %v, want nil", got)
	}
}

// checkKeptWrap checks that WrapHandshake answers the error in as it is: the
// same text, with no wrap.
func checkKeptWrap(t *testing.T, got, in error) {
	t.Helper()

	if got == nil || got.Error() != in.Error() {
		t.Fatalf("WrapHandshake = %v, want the error as it is", got)
	}
}

// checkRefusedWrap checks that WrapHandshake answers a refusal that wraps
// ErrVersionRefused and names the destination and the setting.
func checkRefusedWrap(t *testing.T, got error) {
	t.Helper()

	if !errors.Is(got, tlspolicy.ErrVersionRefused) {
		t.Fatalf("WrapHandshake = %v, want ErrVersionRefused", got)
	}

	for _, part := range []string{testDest, testSetting, "--allow-tls12"} {
		if !strings.Contains(got.Error(), part) {
			t.Fatalf("WrapHandshake = %q, want it to name %q", got, part)
		}
	}
}
