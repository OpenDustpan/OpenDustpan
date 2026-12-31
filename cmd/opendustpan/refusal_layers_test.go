package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/pkg/dustpan"
)

// TestCheckS3EndpointRefusesASecret sends endpoints that hold a credential to
// the check of serve alone, as if the resolve of the settings had let them
// pass.
func TestCheckS3EndpointRefusesASecret(t *testing.T) {
	t.Parallel()

	for _, endpoint := range []string{
		"https://s3.example/?token=" + usageCanary, "https://s3.example/#" + usageCanary, "https://%zz" + usageCanary,
		usageCanary, "ftp://" + usageCanary, fakecred.URL("https", "app", usageCanary, "s3.example", ""),
	} {
		err := checkS3Endpoint(endpoint)
		if err == nil || !errors.Is(err, errS3Endpoint) || strings.Contains(err.Error(), usageCanary) {
			t.Errorf("checkS3Endpoint(%q) = %v, want errS3Endpoint with no value", endpoint, err)
		}
	}
}

// TestHostOpenErrorHidesTheDatabase proves that the advice after a failed open
// names the setting. It gets only the error, so it cannot show the URL.
func TestHostOpenErrorHidesTheDatabase(t *testing.T) {
	t.Parallel()

	for _, cause := range []error{dustpan.ErrStoreMigrationsPending, dustpan.ErrStoreInUse} {
		err := hostOpenError(fmt.Errorf("open: %w", cause))
		if !errors.Is(err, cause) || !strings.Contains(err.Error(), "run the command again") {
			t.Errorf("hostOpenError = %v, want the cause and the advice", err)
		}
	}
}

// TestAnOverriddenValueIsNotShown gives a setting a good flag and a wrong
// variable. The start checks only the value that applies, so the line about
// the two layers must not show the other one.
func TestAnOverriddenValueIsNotShown(t *testing.T) {
	t.Chdir(t.TempDir())

	for _, name := range []string{"installation", "listen", "public-url", "blob-store", "log-level"} {
		t.Run(name, func(t *testing.T) {
			s := cli.ByFlag(name)

			good := map[string]string{
				"installation": "acme", "listen": "127.0.0.1:0", "public-url": "https://dustpan.example",
				"blob-store": "fs", "log-level": "info",
			}[name]

			t.Setenv("DUSTPAN_ADMIN_TOKEN", adminTestToken)
			t.Setenv(s.Env, usageCanary)

			output, err := startWith(t, s, cli.SourceFlag, good)
			if outputText := output; (err != nil && leak(err.Error(), usageCanary) != "") ||
				leak(outputText, usageCanary) != "" {
				t.Errorf("the start shows the value that does not apply: %v\n%s", err, output)
			}

			if !strings.Contains(output, "more than one layer") {
				t.Errorf("the log does not name the two layers: %v\n%s", err, output)
			}
		})
	}
}

// TestLDAPSettingsWithNoURLAreRefused proves that the start stops before the
// log of the settings when an LDAP setting has no URL to apply to.
func TestLDAPSettingsWithNoURLAreRefused(t *testing.T) {
	t.Parallel()

	err := parseCheckFlags(t, "--ldap-bind-dn", usageCanary).check()
	if err == nil || !errors.Is(err, errNoLDAPURL) || strings.Contains(err.Error(), usageCanary) {
		t.Fatalf("check = %v, want errNoLDAPURL with no value", err)
	}
}
