package profile

import (
	"errors"
	"fmt"
)

// ErrFileVariable reports a variable that is not a credential file variable.
// It is always wrapped with ErrInvalid.
var ErrFileVariable = errors.New("variable is not a credential file variable")

// fileVariables is the allowlist of the variables that name the path of a
// credential file for a tool. Each name holds only a path. The launcher sets
// the variable to the path of the file. The catalog of code rules gives the
// tool, the file and the source of each name.
//
// A name on this list does not limit the content of its file. A credential
// file can run code, for example through an AWS credential_process. That is an
// accepted risk, and it is documented in the catalog of code rules.
var fileVariables = map[string]struct{}{
	"AWS_SHARED_CREDENTIALS_FILE":    {},
	"AWS_WEB_IDENTITY_TOKEN_FILE":    {},
	"GOOGLE_APPLICATION_CREDENTIALS": {},
	"KUBECONFIG":                     {},
	"ARM_CLIENT_CERTIFICATE_PATH":    {},
	"ARM_CLIENT_ID_FILE_PATH":        {},
	"ARM_CLIENT_SECRET_FILE_PATH":    {},
	"ARM_OIDC_TOKEN_FILE_PATH":       {},
}

// CheckFileVariable returns nil when name is on the allowlist of the credential
// file variables. Otherwise it returns an error that wraps ErrInvalid and
// ErrFileVariable. The lookup is exact: the case and the spelling must match.
func CheckFileVariable(name string) error {
	if _, ok := fileVariables[name]; ok {
		return nil
	}

	return fmt.Errorf("%w: %q is not a credential file variable: %w", ErrInvalid, truncate(name), ErrFileVariable)
}
