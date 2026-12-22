package profile

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// runVariableRe is the shape of the name of a run variable.
var runVariableRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// CheckRunVariable returns nil when a profile may set the variable name for a
// tool, and ErrInvalid otherwise. It refuses each name that changes how the
// step, the shell, the loader, an interpreter, git, ssh, the tool or a runner
// starts, each proxy variable, and each credential file variable: the launcher
// sets that one to the path of a file.
//
// The start of a job and the launcher both call it, and neither relies on the
// other.
func CheckRunVariable(name string) error {
	if !runVariableRe.MatchString(name) {
		return fmt.Errorf("%w: %q is not a variable name: use 1 to 128 of A-Z, a-z, 0-9 and \"_\", "+
			"and do not start with a digit", ErrInvalid, truncate(name))
	}

	// The case of a name decides nothing here: some tools read a variable in
	// lower case too, for example a proxy variable.
	upper := strings.ToUpper(name)
	reserved := slices.ContainsFunc(reservedVariablePrefixes(), func(p string) bool {
		return strings.HasPrefix(upper, p)
	})

	if reserved || slices.Contains(reservedVariables(), upper) || CheckFileVariable(upper) == nil {
		return fmt.Errorf("%w: a profile must not set the variable %s", ErrInvalid, name)
	}

	return nil
}

// reservedVariables are the exact names that CheckRunVariable refuses.
func reservedVariables() []string {
	return []string{
		"PATH", "HOME", "TMPDIR", "SHELL", "ENV", "BASH_ENV", "IFS",
		"NODE_OPTIONS", "PYTHONPATH", "PYTHONSTARTUP", "PERL5OPT", "RUBYOPT",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "FTP_PROXY",
	}
}

// reservedVariablePrefixes are the first letters that CheckRunVariable refuses.
func reservedVariablePrefixes() []string {
	return []string{
		"LD_", "DYLD_", "GIT_", "SSH_", "TF_", "TOFU_", "PULUMI_", "DUSTPAN_", "OPENDUSTPAN_", "RUNNER_", "BASH_FUNC_",
	}
}
