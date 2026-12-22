package main

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"opendustpan.org/opendustpan/internal/cli"
)

// usagef writes a part of a usage text. flag.FlagSet.Usage returns nothing, so
// a failed write has no caller to tell. The text goes to stderr, and a write
// that fails there leaves nothing to report to.
func usagef(w io.Writer, format string, args ...any) {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return
	}
}

// setServeUsage prints the flags of serve and then the variables that hold a
// secret. A flag does not set them, so the list of flags does not show them.
func setServeUsage(fs *flag.FlagSet, w io.Writer) {
	fs.Usage = func() {
		usagef(w, "Usage of %s:\n", fs.Name())

		cli.PrintDefaults(fs)

		usagef(w, "\nVariables that hold a secret (each has a _FILE form that names a file):\n  %s\n",
			strings.Join(cli.SensitiveEnvs(), "\n  "))
	}
}

// setHostUsage prints the flags of a host command.
func setHostUsage(fs *flag.FlagSet, w io.Writer) {
	fs.Usage = func() {
		usagef(w, "Usage of %s:\n", fs.Name())

		cli.PrintDefaults(fs)
	}
}

// setDevUsage prints the flags of dev and then the variables that dev reads.
func setDevUsage(fs *flag.FlagSet, w io.Writer) {
	fs.Usage = func() {
		usagef(w, "Usage of %s:\n", fs.Name())

		cli.PrintDefaults(fs)

		usagef(w, "\ndev reads only these variables: %s, %s.\n"+
			"The variable names in the flag text above apply to serve; dev ignores them.\n",
			cli.DevDataDirEnv, cli.DevAdminTokenEnv)
	}
}
