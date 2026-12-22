package claimcond_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/claimcond"
)

var errInvalid = errors.New("the sentinel of the caller")

// TestCheck sends hostile conditions straight to the shared checks.
func TestCheck(t *testing.T) {
	t.Parallel()

	many := make([]string, claimcond.MaxValues+1)
	for i := range many {
		many[i] = strconv.Itoa(i)
	}

	cases := []struct {
		name   string
		claim  string
		values []string
		ok     bool
	}{
		{name: "one value", claim: "user_login", values: []string{"bot"}, ok: true},
		{name: "a name with each kind of character", claim: "https:a.b-c_D9", values: []string{"x"}, ok: true},
		{name: "the most values", claim: "user_login", values: many[:claimcond.MaxValues], ok: true},
		{
			name:   "the longest name",
			claim:  strings.Repeat("a", claimcond.MaxClaimLength),
			values: []string{"x"},
			ok:     true,
		},
		{
			name:   "the longest value",
			claim:  "a",
			values: []string{strings.Repeat("a", claimcond.MaxValueLength)},
			ok:     true,
		},
		{name: "no name", claim: "", values: []string{"x"}, ok: false},
		{
			name:   "a name that is too long",
			claim:  strings.Repeat("a", claimcond.MaxClaimLength+1),
			values: []string{"x"},
			ok:     false,
		},
		{name: "a name with a space", claim: "user login", values: []string{"x"}, ok: false},
		{name: "a name with a line feed", claim: "user\nlogin", values: []string{"x"}, ok: false},
		{name: "a name that is not ASCII", claim: "us\u0435r", values: []string{"x"}, ok: false},
		{name: "iss", claim: "iss", values: []string{"x"}, ok: false},
		{name: "aud", claim: "aud", values: []string{"x"}, ok: false},
		{name: "exp", claim: "exp", values: []string{"x"}, ok: false},
		{name: "nbf", claim: "nbf", values: []string{"x"}, ok: false},
		{name: "iat", claim: "iat", values: []string{"x"}, ok: false},
		{name: "jti", claim: "jti", values: []string{"x"}, ok: false},
		{name: "no value", claim: "a", values: nil, ok: false},
		{name: "too many values", claim: "a", values: many, ok: false},
		{name: "an empty value", claim: "a", values: []string{""}, ok: false},
		{name: "a value twice", claim: "a", values: []string{"x", "y", "x"}, ok: false},
		{
			name:   "a value that is too long",
			claim:  "a",
			values: []string{strings.Repeat("a", claimcond.MaxValueLength+1)},
			ok:     false,
		},
		{name: "a value that is not UTF-8", claim: "a", values: []string{"\xff"}, ok: false},
		{name: "a value with white space at the end", claim: "a", values: []string{"x "}, ok: false},
		{name: "a value with a zero width space", claim: "a", values: []string{"a\u200bb"}, ok: false},
		{name: "a value with a carriage return", claim: "a", values: []string{"a\rb"}, ok: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := claimcond.Check(errInvalid, tc.claim, tc.values)
			if tc.ok && err != nil {
				t.Fatalf("Check = %v, want nil", err)
			}

			if !tc.ok && !errors.Is(err, errInvalid) {
				t.Fatalf("Check = %v, want the sentinel of the caller", err)
			}
		})
	}
}
