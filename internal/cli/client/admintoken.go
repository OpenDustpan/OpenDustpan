package client

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/servertext"
)

const (
	// AdminTokenFileEnvVar names the file that holds the bootstrap admin
	// tokens, as an alternative to AdminTokenEnvVar.
	AdminTokenFileEnvVar = "DUSTPAN_ADMIN_TOKEN_FILE" //nolint:gosec // The value names the setting; it holds no credential.
	// tokenFilePrivateBits are the permission bits a token file must not
	// set: group or other access of any kind, as for the key-encryption
	// key file.
	tokenFilePrivateBits = 0o077
)

var (
	// ErrAdminTokenMissing reports that neither DUSTPAN_ADMIN_TOKEN nor
	// DUSTPAN_ADMIN_TOKEN_FILE holds a token.
	ErrAdminTokenMissing = errors.New("no admin token is set")
	// ErrAdminTokenFilePermissions reports a token file that group or other
	// users can access.
	ErrAdminTokenFilePermissions = errors.New("admin token file allows group or other access")
)

// LoadAdminTokensFrom reads the admin tokens with lookup instead of the
// process environment and changes nothing in it. The variable holds
// comma-separated tokens; the file holds tokens separated by commas or new
// lines, and blank lines are skipped. The order of the tokens gives the
// administrator names: admin, admin-2, and so on. It hides the tokens from what
// the client command of ctx prints. For serve, ctx has no such output. The
// caller that reads the file from the environment uses this wrapper; a caller
// that reads another source names it with LoadAdminTokensFromSource.
func LoadAdminTokensFrom(ctx context.Context, lookup func(key string) (string, bool)) ([]string, error) {
	return LoadAdminTokensFromSource(ctx, lookup, cli.SourceEnv)
}

// LoadAdminTokensFromSource reads the admin tokens as LoadAdminTokensFrom does,
// and names source in the refusal of the token file.
func LoadAdminTokensFromSource(
	ctx context.Context, lookup func(key string) (string, bool), source cli.Source,
) ([]string, error) {
	tokens, err := readAdminTokens(lookup, source)
	servertext.Hide(ctx, tokens...)

	return tokens, err
}

// readAdminTokens is LoadAdminTokensFromSource with no effect on the output.
func readAdminTokens(lookup func(key string) (string, bool), source cli.Source) ([]string, error) {
	if raw, ok := lookup(AdminTokenEnvVar); ok && strings.TrimSpace(raw) != "" {
		return strings.Split(raw, ","), nil
	}

	if path, ok := lookup(AdminTokenFileEnvVar); ok && strings.TrimSpace(path) != "" {
		return ReadAdminTokenFile(strings.TrimSpace(path), source)
	}

	return nil, fmt.Errorf(
		"%w: set %s or %s",
		ErrAdminTokenMissing,
		AdminTokenEnvVar,
		AdminTokenFileEnvVar,
	)
}

// refuseTokenFile answers the refusal of the token file from source. The path
// can be a token that was put in the wrong variable, so it is not shown.
func refuseTokenFile(source cli.Source, reason cli.ReasonError, cause error) error {
	return cli.ByEnv(AdminTokenFileEnvVar).Refuse(source, reason, cause)
}

// ReadAdminTokenFile reads the tokens in the file at path, which source names.
// Like the key-encryption key file, it refuses a file that group or other users
// can access.
func ReadAdminTokenFile(path string, source cli.Source) ([]string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, refuseTokenFile(source, cli.ErrFileRead, err)
	}

	if perm := info.Mode().Perm(); perm&tokenFilePrivateBits != 0 {
		return nil, refuseTokenFile(source, cli.ErrFileMode, ErrAdminTokenFilePermissions)
	}

	raw, err := os.ReadFile(path) //nolint:gosec // The operator names the token file through the environment.
	if err != nil {
		return nil, refuseTokenFile(source, cli.ErrFileRead, err)
	}

	var tokens []string

	for line := range strings.SplitSeq(string(raw), "\n") {
		for entry := range strings.SplitSeq(line, ",") {
			if token := strings.TrimSpace(entry); token != "" {
				tokens = append(tokens, token)
			}
		}
	}

	if len(tokens) == 0 {
		return nil, refuseTokenFile(source, cli.ErrFileNoToken, ErrAdminTokenMissing)
	}

	return tokens, nil
}
