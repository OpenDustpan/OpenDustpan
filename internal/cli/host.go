package cli

import (
	"strings"
)

// HostCreateTempAdminCommand answers the host row of the command table with
// run: a direct store command, not a client of the REST API. It reaches the
// database without the public listener, the identity provider or DNS, so an
// operator with host access recovers after every administrator is lost. The
// person comes from the command line, never from a configuration file, and
// no token is read from one either: the command mints the credential.
func HostCreateTempAdminCommand(run RunFunc) Command {
	return Command{
		Path:     []string{commandHost, commandCreateTempAdmin},
		Synopsis: "Create a temporary administrator for one named person.",
		Settings: SettingsFor(
			"database", AllowInsecureDatabaseFlag, "reason", "recovery-mode", "disable-host-recovery", "allow-tls12",
			"tls12-destinations",
		),
		Run: run,
	}
}

// HostRecoveryOff reads the off switch of the host command with lookup:
// true for `true` or `1`, false when the variable is unset, empty, `false`
// or `0`. Any other value is an error, so a typo in the switch never turns
// the command on.
func HostRecoveryOff(lookup LookupFunc) (bool, error) {
	return ByFlag("disable-host-recovery").EnvBoolStrict(lookup)
}

// EnvWith reads the variable key with lookup, or answers fallback when it
// is unset, as Env does with the process environment.
func EnvWith(lookup LookupFunc, key, fallback string) string {
	if value, ok := lookup(key); ok {
		return value
	}

	return fallback
}

// EnvBoolStrict reads the bool variable of the declaration with lookup: true for `true`
// or `1`, false when it is unset, empty, `false` or `0`, with no case and
// no surrounding space. Any other value returns ErrBadBool.
func (s *Setting) EnvBoolStrict(lookup LookupFunc) (bool, error) {
	raw, ok := lookup(s.Env)
	if !ok {
		return false, nil
	}

	switch strings.ToLower(strings.TrimSpace(raw)) {
	case valueTrue, "1":
		return true, nil
	case "", "false", "0":
		return false, nil
	default:
		// The error names the variable, never the value: a wrong value can be a
		// secret that was put in the wrong variable, and the value can hold CR,
		// LF or a terminal escape.
		return false, s.Refuse(SourceEnv, ErrBadBool, nil)
	}
}
