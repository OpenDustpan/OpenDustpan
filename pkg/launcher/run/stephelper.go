package run

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// toolHelper is the helper socket of one tool step and the server that
// answers on it.
type toolHelper struct {
	server *helperServer
}

// startToolHelper gives a step of the role tool its run variables and its
// credentials. In this order: it writes the file of the variables, asks the server for the credentials of the step,
// adds each secret
// to the masks, writes the credential files and binds the socket (each in a
// child with the step credential), starts the helper server and sets the
// variables of the command. It returns nil for a step of any other role: such
// a step gets no socket, no profile directory and no variable. A failure
// returns the result of the failed step before its process starts, and no
// helper runs then.
func (r *phaseRun) startToolHelper(
	ctx context.Context, step *protocol.Step, cmd *exec.Cmd, log launcher.Masker,
) (*toolHelper, stepResult, bool) {
	// Defense in depth: command allows the roles tool and hook only, and the
	// server stores the role of each step; this check stays so that a role of
	// another release never gets a socket, and a hook step never does.
	if step.Role != string(job.RoleTool) {
		return nil, stepResult{exitCode: 0, reason: "", unstored: nil}, false
	}

	var tool *toolHelper

	err := r.addVariables(step, cmd)
	if err == nil {
		tool, err = r.openToolHelper(ctx, step, cmd, log)
	}

	if err != nil {
		reason := "the launcher could not give the credentials to the tool step: " + oneLine(err.Error())
		r.log.WarnContext(ctx, "give the credentials to a tool step", slog.String("step", step.Name),
			slog.Any("error", err))
		r.note(log, reason)

		return nil, stepResult{exitCode: -1, reason: reason, unstored: nil}, true
	}

	return tool, stepResult{exitCode: 0, reason: "", unstored: nil}, false
}

// openToolHelper does the work of startToolHelper. It closes the helper when a
// later part fails.
func (r *phaseRun) openToolHelper(
	ctx context.Context, step *protocol.Step, cmd *exec.Cmd, log launcher.Masker,
) (*toolHelper, error) {
	sDir := r.stepDirPath
	if sDir == "" || !filepath.IsAbs(sDir) {
		return nil, fmt.Errorf("%w: the step has no directory", ErrStepRefused)
	}

	server, err := url.Parse(r.sess.Assignment.ServerURL)
	if err != nil || server.Host == "" {
		return nil, fmt.Errorf("%w: the server URL of the job is not valid", ErrStepRefused)
	}

	creds, git, err := r.stepCredentials(ctx, step, log)
	if err != nil {
		return nil, err
	}

	git.hidden = r.variables

	lines, err := prepareToolFiles(&creds, r.identity, sDir, log)
	if err != nil {
		return nil, err
	}

	files := make(map[string]string, len(lines)+1)

	for _, line := range lines {
		name, path, _ := strings.Cut(line, "=")
		files[name] = path
	}

	err = r.addToolFiles(sDir, creds.Token, step.Env, files)
	if err != nil {
		return nil, err
	}

	err = r.addProfile(step, &creds, files, cmd, log)
	if err != nil {
		return nil, err
	}

	helper, err := r.identity.startStepHelper(sDir, server, creds.Token, git)
	if err != nil {
		return nil, err
	}

	env, err := r.stepEnv(step, &toolEnv{socket: filepath.Join(sDir, launcher.SocketHelper), files: files})
	if err != nil {
		return nil, closeHelperAfter(helper, err)
	}

	cmd.Env = env

	return &toolHelper{server: helper}, nil
}

// askCredentials asks the server for the credentials of the step and adds their
// tokens to the mask of the log. It refuses a token that the log cannot mask.
func (r *phaseRun) askCredentials(ctx context.Context, step string) (protocol.CredentialsResponse, error) {
	var creds protocol.CredentialsResponse

	ask := func() error {
		var err error

		creds, err = r.sess.Credentials(ctx, step)

		return err
	}

	if err := r.retry(ctx, ask); err != nil {
		return creds, fmt.Errorf("ask for the credentials: %w", err)
	}

	if err := r.mask.addCredentials(&creds); err != nil {
		return creds, fmt.Errorf("read the credentials: %w", err)
	}

	return creds, nil
}

// stepCredentials asks the server for the credentials of a tool step. It masks the
// git token and keeps the profile secrets for masking in later steps.
func (r *phaseRun) stepCredentials(
	ctx context.Context, step *protocol.Step, log launcher.Masker,
) (protocol.CredentialsResponse, gitCredential, error) {
	var none protocol.CredentialsResponse
	creds, err := r.askCredentials(ctx, step.Name)
	if err != nil {
		return none, gitCredential{}, err
	}

	// The git token goes to the masks first: no later line of this function
	// runs with a git token that the log does not mask.
	git, err := r.stepGitCredential(ctx, step, creds.Git, log)
	if err != nil {
		return none, gitCredential{}, err
	}

	if !slices.Equal(creds.Profiles, r.sess.Assignment.Profiles) {
		return none, gitCredential{}, fmt.Errorf(
			"%w: the server did not open the profiles of the job",
			ErrProfileValues,
		)
	}

	// The masks stay for the later steps before a file exists.
	r.keepProfileMasks(&creds)

	return creds, git, nil
}

// closeHelperAfter closes the helper after a failure and returns the failure.
func closeHelperAfter(h *helperServer, cause error) error {
	if _, err := h.Close(); err != nil {
		return fmt.Errorf("%w; %w", cause, err)
	}

	return cause
}

// closeToolHelper closes the helper of a step that ended: no new connection,
// no open connection. It keeps the denials and the refused git requests for the
// step end, and logs each refused git request. A failed close
// fails the step that has no other failure. The removal of the directory of
// the step runs after this, so no connection can open the socket again.
func (r *phaseRun) closeToolHelper(
	ctx context.Context, step *protocol.Step, tool *toolHelper, res stepResult,
) stepResult {
	if tool == nil {
		return res
	}

	denials, err := tool.server.Close()

	r.mu.Lock()
	r.helperDenials = denials
	r.gitRefusals = tool.server.gitRefusals()
	refusals := r.gitRefusals
	r.mu.Unlock()

	for _, g := range refusals {
		r.log.WarnContext(ctx, "refused a git request of a step", slog.String("step", step.Name),
			slog.String("reason", string(g.Reason)), slog.String("repository", g.Repository),
			slog.Int64("count", g.Count))
	}

	if err == nil {
		return res
	}

	r.log.WarnContext(ctx, "close the helper socket of a step", slog.String("step", step.Name), slog.Any("error", err))

	if res.reason != "" {
		return res
	}

	return stepResult{exitCode: -1, reason: "the launcher could not close the helper socket of the step", unstored: nil}
}

// takeHelperDenials returns the denials of the helper socket of the step that
// just ended, and clears them.
func (r *phaseRun) takeHelperDenials() []protocol.HelperDenial {
	r.mu.Lock()
	defer r.mu.Unlock()

	d := r.helperDenials
	r.helperDenials = nil

	return d
}

// takeGitRefusals returns the refused git requests of the step that just
// ended, and clears them.
func (r *phaseRun) takeGitRefusals() []protocol.GitRefusal {
	r.mu.Lock()
	defer r.mu.Unlock()

	g := r.gitRefusals
	r.gitRefusals = nil

	return g
}
