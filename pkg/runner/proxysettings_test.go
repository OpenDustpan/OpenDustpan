package runner_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner"
)

// TestNewProxySettings is the hostile table of the pool proxy settings. Each
// row is a value that a save must refuse, and the constructor is the only
// layer of this check that the store and the handler rely on.
func TestNewProxySettings(t *testing.T) {
	t.Parallel()

	manyRanges := make([]string, 65)
	for i := range manyRanges {
		manyRanges[i] = fmt.Sprintf("10.%d.0.0/16", i)
	}

	tests := []struct {
		name   string
		ranges []string
		url    string
	}{
		{"loopback range", []string{"127.0.0.0/8"}, ""},
		{"link-local range", []string{"169.254.0.0/16"}, ""},
		{"default route", []string{"0.0.0.0/0"}, ""},
		{"IPv6 loopback", []string{"::1/128"}, ""},
		{"IPv4 prefix below the minimum", []string{"10.0.0.0/4"}, ""},
		{"range with a host bit", []string{"10.0.0.1/8"}, ""},
		{"65 ranges", manyRanges, ""},
		{"URL with ftp scheme", nil, "ftp://proxy.example:21"},
		{"URL with javascript scheme", nil, "javascript:alert(1)"},
		{"URL with user information", nil, "http://user:pw@proxy.example:3128"},
		{"URL with a fragment", nil, "http://proxy.example:3128#x"},
		{"URL with no host", nil, "http://"},
		{"URL that names loopback", nil, "http://127.0.0.1:3128"},
		{"URL that names the metadata address", nil, "http://169.254.169.254:80"},
		{"URL with a host of 10 kB", nil, "http://" + strings.Repeat("a", 10_000) + ".example:3128"},
		{"URL over the length limit", nil, "http://proxy.example:3128/" + strings.Repeat("a", 2048)},
		{"host over 253 characters", nil, "http://" + strings.Repeat("a.", 127) + "com"},
		{"host label over 63 characters", nil, "http://" + strings.Repeat("a", 64) + ".example"},
		{"host with an empty label", nil, "http://proxy..example"},
		{"host with two trailing dots", nil, "http://proxy.example..:3128"},
		{"host that is only a dot", nil, "http://.:3128"},
		{"host with an underscore", nil, "http://pro_xy.example:3128"},
		{"host label that starts with a hyphen", nil, "http://-proxy.example:3128"},
		{"host label that ends with a hyphen", nil, "http://proxy-.example:3128"},
		{"host with a percent escape", nil, "http://pro%78y.example:3128"},
		{"host with a non-ASCII letter", nil, "http://pr\u00f6xy.example:3128"},
		{"host with a Cyrillic letter that looks like a Latin one", nil, "https://pr\u043exy.example:3128"},
		{"host with a control byte", nil, "http://proxy\x01.example:3128"},
		{"host that is a short IPv4 spelling", nil, "http://127.1:3128"},
		{"host that is an IPv4 address as one number", nil, "http://2130706433:3128"},
		{"host that is an IPv4 address in hex", nil, "http://0x7f.0.0.1:3128"},
		{"host that is one hex number", nil, "http://0x7f000001:3128"},
		{"host with a numeric last label and a trailing dot", nil, "http://proxy.127.:3128"},
		{"host with a hex last label", nil, "http://proxy.0XA9:3128"},
		{"URL with port 0", nil, "http://proxy.example:0"},
		{"URL with a port over 65535", nil, "http://proxy.example:65536"},
		{"URL with a long port", nil, "http://proxy.example:0000003128"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := runner.NewProxySettings(tc.ranges, tc.url)
			if !errors.Is(err, runner.ErrInvalid) {
				t.Fatalf(
					"NewProxySettings(%d ranges, %q) = %v, want %v",
					len(tc.ranges),
					tc.url,
					err,
					runner.ErrInvalid,
				)
			}

			if tc.url != "" && strings.Contains(err.Error(), tc.url) {
				t.Fatalf("error text %q repeats the upstream URL", err)
			}
		})
	}
}

// TestNewProxySettingsValid checks the values that a save may keep, and that
// the constructor returns them as they were given.
func TestNewProxySettingsValid(t *testing.T) {
	t.Parallel()

	s, err := runner.NewProxySettings([]string{"10.0.0.0/8", "fd00::/48"}, "https://proxy.example:3128")
	if err != nil {
		t.Fatalf("NewProxySettings: %v", err)
	}

	if got := s.AllowedRanges(); len(got) != 2 || got[0] != "10.0.0.0/8" || got[1] != "fd00::/48" {
		t.Fatalf("AllowedRanges = %v", got)
	}

	if got := s.UpstreamURL(); got != "https://proxy.example:3128" {
		t.Fatalf("UpstreamURL = %q", got)
	}

	for _, raw := range []string{
		"http://localhost:3128", "http://proxy.example.:3128", "http://Proxy-1.Example.com:3128", "https://[fd00::1]:3128",
		"http://" + strings.Repeat("a", 63) + ".example", "http://proxy.example",
		"http://proxy.example:1", "http://proxy.example:65535", "http://10-0-0-1.example", "http://proxy.0xg",
	} {
		if _, hostErr := runner.NewProxySettings([]string{"fd00::/48"}, raw); hostErr != nil {
			t.Errorf("NewProxySettings(%q) = %v, want no error", raw, hostErr)
		}
	}

	none, err := runner.NewProxySettings(nil, "")
	if err != nil || len(none.AllowedRanges()) != 0 || none.UpstreamURL() != "" {
		t.Fatalf("NewProxySettings(nil, \"\") = %+v, %v; want the default", none, err)
	}
}

// TestNewProxySettingsNamesTheField checks that each refusal names the field
// and holds no text of the input.
func TestNewProxySettingsNamesTheField(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		ranges []string
		url    string
		field  string
	}{
		{"range text", []string{"ZZ-marker"}, "", "allowedRanges"},
		{"range with a host bit", []string{"10.0.0.1/8"}, "", "allowedRanges"},
		{"upstream scheme", nil, "ZZ-marker://x", "upstreamProxy"},
		{"upstream user information", nil, "http://ZZ-marker:pw@proxy.example:3128", "upstreamProxy"},
		{"upstream empty fragment", nil, "http://proxy.example.com#", "upstreamProxy"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := runner.NewProxySettings(tc.ranges, tc.url)

			fe, ok := errors.AsType[*runner.FieldError](err)
			if !ok || fe.Field() != tc.field {
				t.Fatalf("NewProxySettings error = %v, want a field error of %s", err, tc.field)
			}

			if strings.Contains(err.Error(), "ZZ-marker") || strings.Contains(err.Error(), "10.0.0.1") {
				t.Errorf("error text %q repeats the input", err)
			}
		})
	}
}
