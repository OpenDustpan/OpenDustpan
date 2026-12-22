package setting_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/setting"
)

// TestServiceOfTheListLimit is the hostile table of the service layer. Each
// row sends one value to the service that stores the installation list, as if
// the HTTP handler and the store had already failed. The rows hold
// both sides of the boundary of the limit of 4096 bytes and the longest list
// that the grammar admits.
func TestServiceOfTheListLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		value   string
		wantErr bool
	}{
		{
			name:    "a value over the limit",
			value:   boundaryList(t, "::", 4097),
			wantErr: true,
		},
		{
			name:    "a value of exactly the limit",
			value:   boundaryList(t, "192.168.255.0/24", 4096),
			wantErr: false,
		},
		{
			name:    "a list of 64 IPv6 entries in the longest form",
			value:   longestList(t),
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			svc, m := newLimitService(t)

			req := request("@server")
			req.Fresh = setting.FreshStepPassed

			patch := setting.Patch{{Key: ipallow.SettingInstallation, Value: tc.value, Delete: false}}

			_, err := svc.Patch(t.Context(), setting.InstallationScope(), patch, req)
			if tc.wantErr {
				if !errors.Is(err, setting.ErrInvalidValue) {
					t.Fatalf("Patch of a value of %d bytes = %v, want ErrInvalidValue", len(tc.value), err)
				}

				checkNothingWritten(t, m)

				return
			}

			if err != nil {
				t.Fatalf("Patch of a value of %d bytes: %v", len(tc.value), err)
			}
		})
	}
}

// TestDeclarationRefusesNegativeLimit is the hostile table of the declaration
// layer. A declaration with a negative limit is invalid, so no registry ever
// holds it.
func TestDeclarationRefusesNegativeLimit(t *testing.T) {
	t.Parallel()

	d := negativeLimitDecl()

	if err := d.Validate(); !errors.Is(err, setting.ErrInvalidDeclaration) {
		t.Fatalf("Validate of a limit of -1 = %v, want ErrInvalidDeclaration", err)
	}
}

// TestCheckValueRefusesEveryValueWithNegativeLimit is the hostile table of a
// declaration that a caller builds by hand and never validates. A negative
// limit refuses every value, even the empty one: the check fails closed, so a
// declaration with a bad limit cannot store a value.
func TestCheckValueRefusesEveryValueWithNegativeLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		value string
	}{
		{name: "empty", value: ""},
		{name: "one byte", value: "x"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			d := negativeLimitDecl()

			if err := d.CheckValue(tc.value); !errors.Is(err, setting.ErrInvalidValue) {
				t.Fatalf("CheckValue(%q) with a limit of -1 = %v, want ErrInvalidValue", tc.value, err)
			}
		})
	}
}

// negativeLimitDecl returns a string declaration with a negative limit. It has
// no database layer, so Validate checks only the shape: the test fails only
// when the negative-limit guard is removed, not when the default check
// refuses the value.
func negativeLimitDecl() setting.Declaration {
	return setting.Declaration{
		Key: "test.label", Level: setting.LevelInstallation, Kind: setting.KindString, Default: "",
		Secret: false, Database: false, StaticCredentialHost: false, Apply: setting.ApplyLive, Check: nil,
		ReducesSecurity: nil, Doc: "A setting of the test suite.",
		Limit: -1,
	}
}

// newLimitService returns a service over the declarations of the IP allowlist
// and a store that holds nothing.
func newLimitService(t *testing.T) (*setting.Service, *memStore) {
	t.Helper()

	reg, err := setting.NewRegistry(ipallow.SettingDeclarations())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	m := newMemStore()
	now := func() time.Time { return time.UnixMilli(1_700_000_000_123) }

	return setting.NewService(m, reg, nil, nil, now), m
}

// boundaryList returns a value of exactly size bytes that the check of the
// list accepts. The items are copies of one prefix, so the list holds one
// distinct prefix and the size is free to hit the boundary exactly: the
// longest list of distinct entries is 64 x 43 bytes plus 63 commas, which is
// 2815 bytes and is under the limit.
func boundaryList(t *testing.T, item string, size int) string {
	t.Helper()

	step := len(item) + 1
	if (size+1)%step != 0 {
		t.Fatalf("%d bytes of %q: the size is not a whole number of items", size, item)
	}

	n := (size + 1) / step

	value := strings.Repeat(item+",", n-1) + item
	if len(value) != size {
		t.Fatalf("the value holds %d bytes, want %d", len(value), size)
	}

	if _, err := ipallow.DecodeList(value); err != nil {
		t.Fatalf("DecodeList of the boundary value: %v", err)
	}

	return value
}

// longestList returns a list of MaxEntries IPv6 entries in the longest form:
// each entry is a full address with a /128, which is 43 bytes, and the
// entries are distinct, so the list holds the largest number of entries that
// the grammar admits.
func longestList(t *testing.T) string {
	t.Helper()

	items := make([]string, 0, ipallow.MaxEntries)
	for i := range ipallow.MaxEntries {
		items = append(items, fmt.Sprintf("ffff:ffff:ffff:ffff:ffff:ffff:ffff:%04x/128", 0x1000+i))
	}

	value := strings.Join(items, ",")

	want := ipallow.MaxEntries*43 + ipallow.MaxEntries - 1
	if len(value) != want {
		t.Fatalf("the longest list holds %d bytes, want %d", len(value), want)
	}

	if _, err := ipallow.DecodeList(value); err != nil {
		t.Fatalf("DecodeList of the longest list: %v", err)
	}

	return value
}
