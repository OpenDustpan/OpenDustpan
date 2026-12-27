package run

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/helper"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// errGitCredential reports a git credential of the server that the launcher
// does not give to git.
var errGitCredential = errors.New("the git credential is not usable")

// stepGitCredential returns the git credential that the helper server of a
// step answers with, from the credential got of the server. It returns the
// zero value, which is no credential, when the server sent none, when the
// assignment does not have the git credential mode forge, and when the
// credential is not valid. The step still runs then: git gets no credential.
//
// The token goes to the masks of the log before any other use, also when the
// credential is dropped after that. A mask that fails returns an error, and
// the step does not start. No log line and no error holds the token.
func (r *phaseRun) stepGitCredential(
	ctx context.Context, step *protocol.Step, got *protocol.GitCredential, log launcher.Masker,
) (gitCredential, error) {
	var none gitCredential

	if got == nil {
		return none, nil
	}

	if got.Token != "" {
		if err := log.Add([]byte(got.Token)); err != nil {
			return none, fmt.Errorf("mask the git token: %w", err)
		}
	}

	// Defense in depth: the server gives a git credential only for a pool with
	// the mode forge. This check stays so that an answer of the server cannot
	// turn the mode on: the assignment of the claim decides.
	if r.sess.Assignment.GitCredentials != string(runner.GitCredentialsForge) {
		r.log.WarnContext(ctx, "dropped a git credential: the git credential mode of the assignment is not forge",
			slog.String("step", step.Name))

		return none, nil
	}

	// Defense in depth: the server checks the host, the repository, the user
	// name, the token and the expiry before it answers. This check stays so that a credential
	// of another release, or of a server that skips a check, never reaches git.
	if err := checkGitCredential(got, r.now()); err != nil {
		r.log.WarnContext(ctx, "dropped a git credential that is not valid",
			slog.String("step", step.Name), slog.String("error", err.Error()))

		return none, nil
	}

	return gitCredential{
		host: got.Host, repository: got.Repository, username: got.Username, token: got.Token, expires: got.ExpiresAt,
		hidden: nil,
	}, nil
}

// checkGitCredential returns an error that wraps errGitCredential for a
// credential that the launcher does not give to git. The error names the
// field and never holds its value.
func checkGitCredential(c *protocol.GitCredential, now time.Time) error {
	switch {
	case !helper.ValidHost(c.Host):
		return fmt.Errorf("%w: the host is not a host name", errGitCredential)
	case !helper.ValidRepository(c.Repository):
		// Fail closed: with no repository the launcher cannot tell a request
		// for another repository.
		return fmt.Errorf("%w: the repository is not a repository path", errGitCredential)
	case c.Username == "" || !visibleASCII(c.Username) || strings.ContainsAny(c.Username, ":="):
		// Git reads the user name in a line of the form key=value, and the Git
		// host reads it in front of a colon.
		return fmt.Errorf("%w: the user name is empty or holds a character that is not allowed", errGitCredential)
	case c.Token == "" || !visibleASCII(c.Token):
		return fmt.Errorf("%w: the token is empty or holds a character that is not allowed", errGitCredential)
	case !now.Before(c.ExpiresAt):
		return fmt.Errorf("%w: the credential expired", errGitCredential)
	default:
		return nil
	}
}

// visibleASCII reports whether each character of s is a visible ASCII
// character: no space, no control character such as a line break or a NUL,
// and no character above '~'.
func visibleASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool {
		return r < '!' || r > '~'
	})
}
