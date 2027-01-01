//go:build e2e

package e2e

import (
	"context"
	"testing"
)

// NewRecoveryEnv starts the server binary for a run of the recovery of an
// administrator, also when E2E_SERVER does not ask for the binary: the host
// command and the restart with other options need a server process. The public
// URL has the host name localhost, so the server serves the passkey routes.
func NewRecoveryEnv(ctx context.Context, tb testing.TB, store Store) *Env {
	tb.Helper()
	skipSeveralInstances(tb)

	// The public URL of a binary run follows the tool of the CLI. The run
	// starts no CLI, so the value has no binary.
	cli := NoCLI()
	cli.Tool = ToolTofu

	in := defaultEnvInput(tb, cli, store)
	in.passkeys = true

	return newBinaryEnv(ctx, in)
}

// NewRecoveryEnvWithSignIn starts the server binary as NewRecoveryEnv does,
// with the test OpenID provider in its flags and no passkey routes.
func NewRecoveryEnvWithSignIn(ctx context.Context, tb testing.TB, store Store) *Env {
	tb.Helper()
	skipSeveralInstances(tb)

	return startSignInEnvWith(ctx, tb, NoCLI(), store, signInEnvOptions{
		issuer: nil, ldap: nil, ldapGroups: false, realTime: true, ipAllowlists: false,
		secretInVariable: false, binary: true, storedLDAP: nil,
	})
}

// skipSeveralInstances skips the test before it starts a server when the run
// asks for several instances: the recovery restarts one server with other
// options.
func skipSeveralInstances(tb testing.TB) {
	tb.Helper()

	if instanceCount() > 1 {
		tb.Skip("the run restarts one server with other options")
	}
}

// DropSignInFlags makes the next StartServer leave out the flags of the test
// OpenID provider, as an operator does when the provider is broken. The public
// URL stays the same. The returned function puts the flags back for the
// StartServer after it. The env must come from
// NewRecoveryEnvWithSignIn.
func (e *Env) DropSignInFlags(tb testing.TB) func() {
	tb.Helper()

	flags := e.backendCfg.signIn
	if flags == nil {
		tb.Fatal("DropSignInFlags needs an env with the test OpenID provider in its flags")
	}

	e.backendCfg.publicURL = flags.publicURL
	e.backendCfg.signIn = nil

	return func() { e.backendCfg.signIn = flags }
}

// ServerBinary returns the path of the server binary of the env.
func (e *Env) ServerBinary(tb testing.TB) string {
	tb.Helper()

	if e.binPath == "" {
		tb.Fatal("the env runs no server binary: use NewRecoveryEnv")
	}

	return e.binPath
}
