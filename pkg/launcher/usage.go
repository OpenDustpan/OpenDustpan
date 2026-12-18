package launcher

import (
	"path"
	"strings"
)

// The least and the most arguments of a request for help: the program and the
// help flag, or the program, the mode and the help flag.
const (
	helpMinArgs = 2
	helpMaxArgs = 3
)

// isHelpFlag reports whether arg asks for the usage text.
func isHelpFlag(arg string) bool {
	return arg == "--help" || arg == "-h"
}

// HelpRequested reports whether argv asks for the usage text: "--help" or "-h"
// as the only argument, or after the mode run or copy. A program that starts
// under the name of a helper never asks for it: the helper modes read their
// arguments from the tool that starts them.
func HelpRequested(argv []string) bool {
	if len(argv) < helpMinArgs || len(argv) > helpMaxArgs {
		return false
	}

	switch path.Base(argv[0]) {
	case HelperOpenTofu, HelperGit, StepChild, SweepHelper:
		return false
	default:
		// The launcher binary runs under its own name or under another name.
	}

	if len(argv) == helpMinArgs {
		return isHelpFlag(argv[1])
	}

	return (argv[1] == string(ModeRun) || argv[1] == string(ModeCopy)) && isHelpFlag(argv[2])
}

// Usage returns the usage text of the launcher: each mode and each flag, with
// its default.
func Usage() string {
	var b strings.Builder

	b.WriteString(`usage:
  dustpan-launcher run --server <URL> --handoff <handoff> [flags]
  dustpan-launcher copy --dest <directory>
  dustpan-launcher --help

The launcher runs one claimed phase of a job. Each flag takes one value.

Flags of run:
  --server <URL>              The https URL of the server. Required.
  --handoff <handoff>         How the launcher gets its token: stdin, vsock, pipe or
                              kubernetes. Required.
  --coordinator <URL>         The https URL of the coordinator. Handoff kubernetes only.
  --ca-file <file>            The certificate authority of the coordinator. Handoff
                              kubernetes only.
  --token-file <file>         The projected service account token. Handoff kubernetes
                              only.
  --work-dir <directory>      The checkout and the outputs of the steps.
                              Default: ` + DefaultWorkDir + `
  --secrets-dir <directory>   The memory-backed volume of the credential files. The
                              launcher refuses a directory that is not on tmpfs or ramfs.
                              Default: ` + DefaultSecretsDir + `
  --step-uid <number>         The user of the steps. Give it with --step-gid.
                              Default: the user of the launcher.
  --step-gid <number>         The group of the steps. Give it with --step-uid.
                              Default: the group of the launcher.
  --allow-tls12 <true|false>  true lets every connection of the launcher use TLS 1.2.
                              Default: false (TLS 1.3 only)
  --tls12-destinations <list> A comma-separated list of exact host:port values that may
                              use TLS 1.2. Default: none

Flag of copy:
  --dest <directory>          The absolute path of the directory that gets the launcher
                              binary, with mode 0711. Required.

The launcher stops with exit code 64 for a command line that is not valid.
`)

	return b.String()
}
