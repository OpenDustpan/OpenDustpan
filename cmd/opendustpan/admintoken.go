package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/cli/client"
	"opendustpan.org/opendustpan/pkg/identity"
)

// adminAuthenticator builds the bootstrap authenticator of serve from the
// admin tokens that loadAdminTokens reads, with the environment as the file
// source. Tests use it with the environment lookup.
func adminAuthenticator(ctx context.Context, lookup cli.LookupFunc) (*identity.StaticTokens, error) {
	return adminAuthenticatorSource(ctx, lookup, cli.SourceEnv)
}

// adminAuthenticator answers the bootstrap authenticator of serve from the
// resolved token settings.
func (f *serveFlags) adminAuthenticator(ctx context.Context) (*identity.StaticTokens, error) {
	return adminAuthenticatorSource(
		ctx, cli.LayeredLookup(os.LookupEnv, f.file),
		cli.ResolvedSource(f.resolved, adminTokenFileEnvVar),
	)
}

// adminAuthenticatorSource builds the bootstrap authenticator of serve from
// the admin tokens that loadAdminTokensSource reads. source names the layer
// that supplies DUSTPAN_ADMIN_TOKEN_FILE, for its refusal.
func adminAuthenticatorSource(
	ctx context.Context, lookup cli.LookupFunc, source cli.Source,
) (*identity.StaticTokens, error) {
	tokens, err := loadAdminTokensSource(ctx, lookup, source)
	if err != nil {
		return nil, err
	}

	authn, err := identity.NewStaticTokens(tokens...)
	if err != nil {
		return nil, fmt.Errorf("admin token: %w", err)
	}

	return authn, nil
}

// loadAdminTokens returns the bootstrap admin tokens for serve. It reads
// DUSTPAN_ADMIN_TOKEN (comma-separated) or, when that variable is empty, the
// file in DUSTPAN_ADMIN_TOKEN_FILE. The variable wins when both are set, as
// for the key-encryption key. It clears DUSTPAN_ADMIN_TOKEN from the process
// environment after the read, so child processes do not inherit the tokens.
// lookup reads the token file name.
func loadAdminTokens(ctx context.Context, lookup cli.LookupFunc) ([]string, error) {
	return loadAdminTokensSource(ctx, lookup, cli.SourceEnv)
}

// loadAdminTokensSource is loadAdminTokens, with source naming the layer that
// supplies the token file path.
func loadAdminTokensSource(
	ctx context.Context, lookup cli.LookupFunc, source cli.Source,
) ([]string, error) {
	if raw, ok := os.LookupEnv(adminTokenEnvVar); ok && strings.TrimSpace(raw) != "" {
		if err := os.Unsetenv(adminTokenEnvVar); err != nil {
			return nil, fmt.Errorf("%s: clear variable: %w", adminTokenEnvVar, err)
		}

		return strings.Split(raw, ","), nil
	}

	return client.LoadAdminTokensFromSource(ctx, lookup, source)
}
