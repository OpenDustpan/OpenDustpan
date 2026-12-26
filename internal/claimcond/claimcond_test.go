package claimcond_test

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/claimcond"
)

var errInvalid = errors.New("the sentinel of the caller")

// check checks a condition as the trust rules do: its name and then its values.
func check(claim string, values []string) error {
	if err := claimcond.CheckName(errInvalid, claim); err != nil {
		return fmt.Errorf("name: %w", err)
	}

	if err := claimcond.CheckValues(errInvalid, claim, values); err != nil {
		return fmt.Errorf("values: %w", err)
	}

	return nil
}

// TestCheck sends hostile conditions straight to the shared checks.
func TestCheck(t *testing.T) {
	t.Parallel()

	many := make([]string, 33)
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
		{name: "the most values", claim: "user_login", values: many[:32], ok: true},
		{
			name:   "the longest name",
			claim:  strings.Repeat("a", 64),
			values: []string{"x"},
			ok:     true,
		},
		{
			name:   "the longest value",
			claim:  "a",
			values: []string{strings.Repeat("a", 512)},
			ok:     true,
		},
		{name: "no name", claim: "", values: []string{"x"}, ok: false},
		{
			name:   "a name that is too long",
			claim:  strings.Repeat("a", 65),
			values: []string{"x"},
			ok:     false,
		},
		{name: "a name with a space", claim: "user login", values: []string{"x"}, ok: false},
		{name: "a name with a slash", claim: "a/b", values: []string{"x"}, ok: false},
		{name: "a name with an at sign", claim: "a@b", values: []string{"x"}, ok: false},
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
			values: []string{strings.Repeat("a", 513)},
			ok:     false,
		},
		{name: "a value that is not UTF-8", claim: "a", values: []string{"\xff"}, ok: false},
		{name: "a value with white space at the end", claim: "a", values: []string{"x "}, ok: false},
		{name: "a value with white space at the start", claim: "a", values: []string{" x"}, ok: false},
		{name: "a value with a zero width space", claim: "a", values: []string{"a\u200bb"}, ok: false},
		{name: "a value with a carriage return", claim: "a", values: []string{"a\rb"}, ok: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := check(tc.claim, tc.values)
			if tc.ok && err != nil {
				t.Fatalf("Check = %v, want nil", err)
			}

			if !tc.ok && !errors.Is(err, errInvalid) {
				t.Fatalf("Check = %v, want the sentinel of the caller", err)
			}
		})
	}
}

// TestErrorTexts pins the texts that a person reads when a rule is refused.
func TestErrorTexts(t *testing.T) {
	t.Parallel()

	const sentinel = "the sentinel of the caller: "

	for _, tc := range []struct {
		claim, value, want string
	}{
		{claim: "", value: "x", want: "name: " + sentinel + "a claim name is 1 to 64 characters"},
		{
			claim: "iss", value: "x",
			want: "name: " + sentinel + `the claim "iss" is checked by the exchange, so a condition cannot name it`,
		},
		{claim: "a", value: "", want: "values: " + sentinel + "missing value of a"},
		{claim: "a", value: "x ", want: "values: " + sentinel + "the value of a starts or ends with white space"},
		{
			claim: "a", value: "x\u200by",
			want: "values: " + sentinel + "the value of a holds the control, format or separator character U+200B",
		},
	} {
		if err := check(tc.claim, []string{tc.value}); err == nil || err.Error() != tc.want {
			t.Errorf("check(%q, %q) = %v, want %s", tc.claim, tc.value, err, tc.want)
		}
	}
}
