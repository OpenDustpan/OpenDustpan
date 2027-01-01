//go:build e2e

package e2e_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/ldaptest"
)

// ldapWrongPasswordText is the text of the 401 answer of a sign-in with a
// wrong password.
const ldapWrongPasswordText = "The user name or the password is wrong."

// TestLDAPSignInBinary signs a person in through the LDAP provider of the
// flags of the server binary, on each store. The binary refuses a directory
// on the loopback, so the test directory listens on a private address of
// this host, and --ldap-allowed-ranges allows that one address. The password
// of the service account comes from the file of
// DUSTPAN_LDAP_BIND_PASSWORD_FILE and is not in the environment of the
// process. A good password starts a session, and a wrong password gets 401
// with the fixed text.
func TestLDAPSignInBinary(t *testing.T) {
	t.Parallel()

	ip, ok := e2e.PrivateAddress()
	if !ok {
		t.Skip("this host has no private address that is not the loopback: the server binary refuses a directory " +
			"on the loopback")
	}

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	versions := e2e.Pulumi().Versions()
	if len(versions) == 0 {
		t.Fatal("the Pulumi tool needs at least one version in its matrix")
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	cli, err := fetcher.Install(installCtx, e2e.Pulumi(), versions[0])
	if err != nil {
		t.Fatalf("install %s %s: %v", e2e.Pulumi().Name, versions[0], err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			runLDAPSignInBinaryOnStore(t, cli, db, ip)
		})
	}
}

// runLDAPSignInBinaryOnStore runs the steps of TestLDAPSignInBinary on store,
// with the test directory on ip.
func runLDAPSignInBinaryOnStore(t *testing.T, cli e2e.Install, store e2e.Store, ip net.IP) {
	t.Helper()

	ctx := t.Context()

	dir := ldaptest.StartOn(t, ip)
	dir.AddUser(ldaptest.User{
		Attributes: map[string][]string{
			"entryUUID": {ldapE2EUUID},
		},
		UserName: "alice",
		Password: ldapE2EPassword,
	})

	env := e2e.NewEnvWithLDAPBinary(ctx, t, cli, store, e2e.LDAPDirectories{Static: dir, Stored: nil})
	checkReady(ctx, t, env)

	holds, err := env.ServerEnvironmentHolds(t, dir.ServicePassword())

	switch {
	case errors.Is(err, e2e.ErrNoProcessEnvironment):
		t.Logf("the environment check needs Linux: %v", err)
	case err != nil:
		t.Fatalf("read the environment of the server binary: %v", err)
	case holds:
		t.Fatal("the environment of the server binary holds the password of the service account")
	default:
		// The environment holds no password.
	}

	c := ldapClient{env: env, browser: env.BrowserClient(t)}

	c.signIn(ctx, t, e2e.LDAPTLSProvider, http.StatusNoContent)
	c.checkSession(ctx, t)

	wrong := ldapClient{env: env, browser: env.BrowserClient(t)}

	body := wrong.signInWith(ctx, t, e2e.LDAPTLSProvider, "wrong-password-of-alice", http.StatusUnauthorized)
	if !strings.Contains(string(body), ldapWrongPasswordText) {
		t.Fatalf("answer of a wrong password = %s, want the text %q", body, ldapWrongPasswordText)
	}
}
