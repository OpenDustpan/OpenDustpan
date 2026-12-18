package main

import (
	"bytes"
	"flag"
	"strings"
	"testing"
)

func TestServeUsageListsSecretVariables(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(&out)
	setServeUsage(fs, &out)
	fs.Usage()

	for _, want := range []string{"DUSTPAN_ADMIN_TOKEN\n", "DUSTPAN_OIDC_CLIENT_SECRET\n", "DUSTPAN_LDAP_BIND_PASSWORD\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("serve usage lacks %q:\n%s", want, out.String())
		}
	}
}

func TestDevUsageNamesTheVariablesThatDevReads(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	fs := flag.NewFlagSet("dev", flag.ContinueOnError)
	fs.SetOutput(&out)
	setDevUsage(fs, &out)
	fs.Usage()

	for _, want := range []string{"DUSTPAN_DATA_DIR", "DUSTPAN_DEV_ADMIN_TOKEN", "dev ignores them"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dev usage lacks %q:\n%s", want, out.String())
		}
	}
}
