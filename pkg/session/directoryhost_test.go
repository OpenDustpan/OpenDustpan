package session_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
)

// TestValidDirectoryHostRefusesAZone proves that the check of the host refuses
// a zone alone, without the check of the URL.
func TestValidDirectoryHostRefusesAZone(t *testing.T) {
	t.Parallel()

	label := strings.Repeat("a", 63)
	for url, want := range map[string]bool{
		"ldaps://a..b":               false,
		"ldaps://-a.example":         false,
		"ldaps://a-.example":         false,
		"ldaps://a!.example":         false,
		"ldaps://" + label + "a.org": false,
		"ldaps://" + strings.Repeat(label+".", 3) + label[:62]: false,
		"ldaps://" + strings.Repeat(label+".", 3) + label[:61]: true,
		"ldaps://[fe80::1]":         true,
		"ldaps://[fe80::1%25eth0]":  false,
		"ldaps://192.0.2.1:636":     true,
		"ldaps://dir.example.com":   true,
		"ldaps://dir_x.example.com": true,
	} {
		if got := session.ValidDirectoryHost(url); got != want {
			t.Errorf("ValidDirectoryHost(%q) = %t, want %t", url, got, want)
		}
	}
}

// TestValidateRefusesAnotherDirectoryHost proves that the stored provider refuses a host
// with a character that is not ASCII, although the URL is in its normal form.
func TestValidateRefusesAnotherDirectoryHost(t *testing.T) {
	t.Parallel()

	p := sessiontest.NewDirectoryConfig("corp", "ldaps://böse.example.org")

	err := p.Validate()
	if err == nil || !errors.Is(err, session.ErrInvalidProvider) || !strings.Contains(err.Error(), "the host must be") {
		t.Errorf("Validate = %v, want ErrInvalidProvider with the rule of the host", err)
	}
}
