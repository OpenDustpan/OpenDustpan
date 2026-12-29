package sandboxroute

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/runner"
)

// ErrNoProxyEnv is the error for a sandbox spec with no proxy variable. A
// claim whose unit has no proxy rules carries none, and its sandbox keeps
// the routing that it has.
var ErrNoProxyEnv = errors.New("the sandbox spec holds no proxy variable")

// ErrProxyEnv is the error for a sandbox spec that breaks the contract of
// the proxy variables: a name that is not one of the four, or the session
// credential in the arguments of the launcher.
var ErrProxyEnv = errors.New("the sandbox spec breaks the contract of the proxy variables")

// isProxyEnvName reports whether name is one of the four variables that give
// a step the address and the session credential of the job proxy of its
// claim. The coordinator sets only these in the environment of the spec.
func isProxyEnvName(name string) bool {
	switch name {
	case "HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy":
		return true
	default:
		return false
	}
}

// ProxyEnv returns the proxy variables of spec, so that a sandbox adapter
// puts the four proxy variables in the environment of the steps. A spec of a
// claim with no proxy rules has none: the adapter returns the error and
// starts the steps with the environment of the image.
//
// It returns an error that wraps ErrProxyEnv when spec.Env holds a name that
// is not one of the four proxy variables, or when the session credential of
// the variables is also in spec.Args: the credential reaches the steps
// through the variables only, never through the command line.
func ProxyEnv(spec runner.SandboxSpec) ([]string, error) {
	var (
		out         []string
		credentials []string
	)

	for _, kv := range spec.Env {
		name, value, found := strings.Cut(kv, "=")
		if !found || !isProxyEnvName(name) {
			return nil, fmt.Errorf("%w: the name of the variable is not one of the four proxy variables",
				ErrProxyEnv)
		}

		// Each variable has its own password: the check below covers all of
		// them, not only the last.
		if u, err := url.Parse(value); err == nil && u.User != nil {
			if password, ok := u.User.Password(); ok && password != "" {
				credentials = append(credentials, password)
			}
		}

		out = append(out, kv)
	}

	if len(out) == 0 {
		return nil, ErrNoProxyEnv
	}

	// Defense in depth: the coordinator builds the spec and the fake sandbox
	// of the coordinator tests checks it too; this check stays so that an
	// adapter that reads the spec cannot start a step with the credential on
	// its command line, where a process of the host can read it.
	for _, credential := range credentials {
		if slices.ContainsFunc(spec.Args, func(a string) bool { return strings.Contains(a, credential) }) {
			return nil, fmt.Errorf("%w: the credential is in Args", ErrProxyEnv)
		}
	}

	return out, nil
}
