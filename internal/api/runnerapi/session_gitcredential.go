package runnerapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/logtext"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// ForgeConnections opens the forge connection of a namespace. The Git host
// service implements it. Nil means this server gives no git credential.
type ForgeConnections interface {
	// Open returns the forge of the connection id of ns. It returns
	// forge.ErrConnectionNotFound for an unknown connection and an error that
	// wraps forge.ErrAuth for a connection that the server may not use. e is
	// the entry of the caller, for the audit of a refusal.
	Open(ctx context.Context, e audit.Entry, ns namespace.Name, id string) (forge.Forge, error)
}

// Events of the entries of the git credential of a step.
const (
	eventGitIssued  = "git-credential-issued"
	eventGitRefused = "git-credential-refused"
)

// Reason codes of the denial entries of the git credential of a step.
const (
	reasonGitNoLocation        = "git-no-location"
	reasonGitNotConnectionRepo = "git-not-a-connection-repository"
	reasonGitConnectionRefused = "git-connection-refused"
	reasonGitNotScoped         = "git-token-not-scoped"
	reasonGitAddressInvalid    = "git-address-invalid"
	reasonGitTokenRefused      = "git-token-refused"
)

const (
	// maxGitTokenLife is the longest life of a git token that a runner gets.
	maxGitTokenLife = time.Hour
	// maxGitRepository is the longest repository path of a code location that
	// gets a git token.
	maxGitRepository = protocol.MaxGitRepository
	// maxGitHost is the longest host of a git address, with its port. The
	// helper of the launcher has the same limit.
	maxGitHost = 261
	// schemeHTTPS is the one scheme of a git address that gets a token.
	schemeHTTPS = "https"
	// minGitRepositoryParts is the number of parts of the shortest repository
	// path: an owner and a name.
	minGitRepositoryParts = 2
	// changeStep is the key of the step of an entry of the credentials path.
	changeStep = "step"
)

var (
	// errNoForge reports a Git host service that opened a connection and
	// answered no forge.
	errNoForge = errors.New("the Git host service gave no Git host")
	// errNoGitAudit reports a server with no audit store: a git credential
	// with no entry is not given.
	errNoGitAudit = errors.New("this server has no audit store for the entry of a git credential")
)

// gitRefusal is a refusal of the git credential of a step with its reason
// code.
type gitRefusal struct {
	reason string
}

// gitFailureError is a failure of the forge that a retry can pass. It keeps
// the text of its cause and hides the chain, so that the answer is the 5xx of
// an unknown error whatever the forge wrapped: the launcher asks again, and
// the request gets no job token. wait is the time that the forge or the budget
// of its app asks to wait, or 0: the answer passes it on as Retry-After.
type gitFailureError struct {
	cause error
	wait  time.Duration
}

// Error returns the text of the cause. A forge error holds no token.
func (e *gitFailureError) Error() string {
	return "get the git credential of the step: " + e.cause.Error()
}

// gitFailure returns the failure of the credentials request for cause.
func gitFailure(jobID string, cause error) *credentialsFailure {
	wait, _ := forge.RetryAfter(cause)

	return &credentialsFailure{err: &gitFailureError{cause: cause, wait: wait}, job: jobID, reason: ""}
}

// gitCredential returns the git credential of the step of in, for a pool with
// the git credential mode forge: a token that reads only the repository of
// the code location of the job, for the host of the git address of that
// repository. It runs before the job token is issued.
//
// It returns nil and no failure when the step gets no git credential: the
// mode of the pool is not forge, or the server refused. A refusal writes one
// denial entry with its reason code, and the step still runs. It returns a
// failure when the forge did not answer or the entry of the credential could
// not be written: the request then fails with a 5xx answer, and no job token
// is issued. No entry, log line or error holds the token.
func (h *Handler) gitCredential(r *http.Request, in *issueInput) (*protocol.GitCredential, *credentialsFailure) {
	// The mode of the pool decides. A sweep has no job and no code location.
	if in.phase.sweep || in.phase.pool.GitCredentials.Mode != runner.GitCredentialsForge {
		return nil, nil
	}

	cred, refusal, failure := h.mintGitCredential(r, in)
	if failure != nil {
		return nil, failure
	}

	if refusal != nil {
		h.recordGitRefusal(r, in, refusal.reason)

		return nil, nil
	}

	return cred, nil
}

// mintGitCredential runs the checks of the git credential in their order.
// Each check stops the credential alone. It returns the credential, or a
// refusal, or a failure.
func (h *Handler) mintGitCredential(
	r *http.Request, in *issueInput,
) (*protocol.GitCredential, *gitRefusal, *credentialsFailure) {
	jobID := string(in.job.ID)
	loc := in.job.Spec.Location

	if refusal := h.gitLocationRefusal(&loc); refusal != nil {
		return nil, refusal, nil
	}

	rule := runner.AuditRules()[runner.EventCredentialsIssued]
	ns := in.phase.claim.Fence.Namespace

	e := h.entry(r, ns, in.sess.ID, rule, h.now())
	e.JobID = jobID

	// A connection that does not exist, or that the server may not use, is a
	// refusal. Any other error is a failure that a retry can pass.
	f, err := h.forges.Open(r.Context(), e, ns, loc.Connection)
	if errors.Is(err, forge.ErrConnectionNotFound) || errors.Is(err, forge.ErrAuth) {
		return nil, &gitRefusal{reason: reasonGitConnectionRefused}, nil
	}

	if err != nil {
		return nil, nil, gitFailure(jobID, fmt.Errorf("open the connection: %w", err))
	}

	// Fail closed: a service that answers no forge and no error gives no
	// credential, and a call on a nil forge would stop the request.
	if isNilForge(f) {
		return nil, nil, gitFailure(jobID, fmt.Errorf("open the connection: %w", errNoForge))
	}

	return h.mintGitToken(r, in, f)
}

// gitLocationRefusal returns the refusal of a code location that gets no git
// token, or nil.
func (h *Handler) gitLocationRefusal(loc *job.Location) *gitRefusal {
	// Fail closed: a server with no Git host service, and a job with no code
	// location, has no repository to give a token for.
	if h.forges == nil || loc.Connection == "" || loc.Repository == "" {
		return &gitRefusal{reason: reasonGitNoLocation}
	}

	// The token is for the repository of the code location only, and only as
	// a repository of the connection: an address of another host gets none.
	if !validGitRepository(loc.Repository) {
		return &gitRefusal{reason: reasonGitNotConnectionRepo}
	}

	return nil
}

// mintGitToken asks the open connection f for the token of the repository of
// the code location of the job, and checks the token. It returns the
// credential, or a refusal, or a failure.
func (h *Handler) mintGitToken(
	r *http.Request, in *issueInput, f forge.Forge,
) (*protocol.GitCredential, *gitRefusal, *credentialsFailure) {
	jobID := string(in.job.ID)
	repo := in.job.Spec.Location.Repository

	// A connection whose token is not limited to one repository never asks
	// for a token for a runner: its own token would leave the server.
	if !f.Capabilities().Has(forge.CapRepoToken) {
		return nil, &gitRefusal{reason: reasonGitNotScoped}, nil
	}

	addr, ok := gitAddressOf(f, repo)
	if !ok {
		return nil, &gitRefusal{reason: reasonGitAddressInvalid}, nil
	}

	tok, err := f.RepoToken(r.Context(), repo)
	// The token is in memory only until the answer is built.
	defer clear(tok.Value)

	if err != nil {
		if gitTokenRefused(err) {
			return nil, &gitRefusal{reason: reasonGitTokenRefused}, nil
		}

		return nil, nil, gitFailure(jobID, fmt.Errorf("get the repository token: %w", err))
	}

	// Defense in depth: the capability check before the call and the adapter
	// of the forge already give a token of one repository that expires in one
	// hour at most. This check stays so that an adapter that answers another
	// token, or a token that git or the launcher cannot use safely, never
	// reaches a runner. It does not rely on the capability check, on the
	// adapter or on the checks of the launcher.
	if !gitTokenUsable(&tok, h.now()) {
		return nil, &gitRefusal{reason: reasonGitNotScoped}, nil
	}

	cred := &protocol.GitCredential{
		Host:       addr.host,
		Repository: addr.path,
		Username:   tok.Username,
		Token:      string(tok.Value),
		ExpiresAt:  tok.ExpiresAt.UTC(),
	}

	// Fail closed: a credential with no entry is not given.
	if err = h.recordGitIssued(r, in, cred); err != nil {
		return nil, nil, gitFailure(jobID, err)
	}

	return cred, nil, nil
}

// isNilForge reports whether f is nil or holds a nil pointer.
func isNilForge(f forge.Forge) bool {
	if f == nil {
		return true
	}

	v := reflect.ValueOf(f)

	return v.Kind() == reflect.Pointer && v.IsNil()
}

// gitTokenRefused reports whether err of RepoToken is a refusal that a retry
// does not change.
func gitTokenRefused(err error) bool {
	return errors.Is(err, forge.ErrNotFound) || errors.Is(err, forge.ErrAuth) ||
		errors.Is(err, forge.ErrUnsupported) || errors.Is(err, forge.ErrInvalid)
}

// validGitRepository reports whether repo is a repository path of a
// connection, for example "acme/infra" or "group/subgroup/infra": two or more
// parts of ASCII letters, digits, '.', '_' and '-', with '/' between them. An
// address with a scheme, a host or a user is not a repository path: a part
// allows no ':' and no '@', and no part is empty.
func validGitRepository(repo string) bool {
	if repo == "" || len(repo) > maxGitRepository {
		return false
	}

	parts := strings.Split(repo, "/")
	if len(parts) < minGitRepositoryParts {
		return false
	}

	for _, p := range parts {
		if !validGitRepositoryPart(p) {
			return false
		}
	}

	return true
}

// validGitRepositoryPart reports whether p is one part of a repository path:
// ASCII letters, digits, '.', '_' and '-', and not "." or "..".
func validGitRepositoryPart(p string) bool {
	if p == "" || p == "." || p == ".." {
		return false
	}

	return !strings.ContainsFunc(p, func(c rune) bool {
		return !asciiLetterOrDigit(c) && !strings.ContainsRune("._-", c)
	})
}

// asciiLetterOrDigit reports whether c is an ASCII letter or digit.
func asciiLetterOrDigit(c rune) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// visibleASCII reports whether each character of s is a visible ASCII
// character: no space, no control character such as a line break or a NUL,
// and no character above '~'. The launcher accepts the same characters.
func visibleASCII(s string) bool {
	return !strings.ContainsFunc(s, func(c rune) bool {
		return c < '!' || c > '~'
	})
}

// gitAddress is the host and the repository path of a git address.
type gitAddress struct {
	host, path string
}

// gitAddressOf returns the host of the git address of repo on f, with its port
// when the address has one, and the path of the repository on that host, with
// no ".git" at its end. It reports false for an address that is not an https
// address with a host and no user, query or fragment, and for a path that does
// not end with repo.
func gitAddressOf(f forge.Forge, repo string) (gitAddress, bool) {
	var none gitAddress

	raw, err := f.GitURL(repo)
	if err != nil {
		return none, false
	}

	u, err := url.Parse(raw)
	if err != nil || u.Scheme != schemeHTTPS || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return none, false
	}

	if !validGitHost(u.Host) || u.Hostname() == "" {
		return none, false
	}

	// The escaped path keeps a percent sign, which a repository path does not
	// have.
	path := strings.TrimSuffix(strings.TrimPrefix(u.EscapedPath(), "/"), ".git")
	if !validGitRepository(path) {
		return none, false
	}

	// Defense in depth: the adapter of the forge builds the address from repo.
	// This check stays so that an adapter that answers the address of another
	// repository cannot make the launcher accept that repository. It does not
	// rely on the scope of the token.
	if path != repo && !strings.HasSuffix(path, "/"+repo) {
		return none, false
	}

	return gitAddress{host: u.Host, path: path}, true
}

// validGitHost reports whether h is a host name or an IP address, with an
// optional port: 1 to maxGitHost ASCII letters, digits, '.', '-', ':', '['
// and ']'. The helper of the launcher accepts the same hosts.
func validGitHost(h string) bool {
	if h == "" || len(h) > maxGitHost {
		return false
	}

	return !strings.ContainsFunc(h, func(c rune) bool {
		return !asciiLetterOrDigit(c) && !strings.ContainsRune(".-:[]", c)
	})
}

// gitTokenUsable reports whether tok is a token that a runner may get: it
// reads one repository only, it expires after now and at most
// maxGitTokenLife after now, and its user name and its value hold visible
// ASCII characters only, so that neither changes a line that git reads. The
// user name holds no ':' and no '='.
func gitTokenUsable(tok *forge.Token, now time.Time) bool {
	switch {
	case !tok.Scoped:
		return false
	case !tok.ExpiresAt.After(now):
		// A token with no expiry has the zero time, which is not after now.
		return false
	case tok.ExpiresAt.After(now.Add(maxGitTokenLife)):
		return false
	case tok.Username == "" || !visibleASCII(tok.Username) || strings.ContainsAny(tok.Username, ":="):
		return false
	case len(tok.Value) == 0 || !visibleASCII(string(tok.Value)):
		return false
	default:
		return true
	}
}

// recordGitIssued appends the entry of a git credential that the server
// gives, with the fence of the claim. The entry names the step, the host, the
// repository, the connection and the expiry, and never the token or the user
// name.
func (h *Handler) recordGitIssued(r *http.Request, in *issueInput, cred *protocol.GitCredential) error {
	if h.audit == nil {
		return errNoGitAudit
	}

	loc := in.job.Spec.Location
	rule := runner.AuditRules()[runner.EventCredentialsIssued]

	e := h.entry(r, in.phase.claim.Fence.Namespace, in.sess.ID, rule, h.now())
	e.Object = in.job.Spec.Unit.String()
	e.JobID = string(in.job.ID)
	e.Changes = []audit.Change{
		{Key: changeEvent, Old: nil, New: eventGitIssued, Layer: "", TakesEffect: ""},
		{Key: changeStep, Old: nil, New: in.step.Name, Layer: "", TakesEffect: ""},
		{Key: "host", Old: nil, New: cred.Host, Layer: "", TakesEffect: ""},
		{Key: "repository", Old: nil, New: logtext.Clean(loc.Repository), Layer: "", TakesEffect: ""},
		{Key: "connection", Old: nil, New: logtext.Clean(loc.Connection), Layer: "", TakesEffect: ""},
		{Key: "expiresAt", Old: nil, New: cred.ExpiresAt.UTC().Format(time.RFC3339), Layer: "", TakesEffect: ""},
	}

	if _, err := h.audit.Append(r.Context(), in.phase.claim.Fence, e); err != nil {
		return fmt.Errorf("append the entry of the git credential: %w", err)
	}

	h.logger.InfoContext(r.Context(), "launcher got a git credential",
		slog.String("session", in.sess.ID), slog.String("step", in.step.Name), slog.String("host", cred.Host),
		slog.String("repository", logtext.Clean(loc.Repository)),
		slog.String("connection", logtext.Clean(loc.Connection)))

	return nil
}

// recordGitRefusal writes the denial entry and the log line of a git
// credential that the server refused. The refusal stays when the entry cannot
// be written: the step gets no git credential in each case.
func (h *Handler) recordGitRefusal(r *http.Request, in *issueInput, reason string) {
	ctx := r.Context()
	loc := in.job.Spec.Location

	h.logger.WarnContext(ctx, "git credential refused",
		slog.String("session", in.sess.ID), slog.String("step", in.step.Name), slog.String("reason", reason),
		slog.String("repository", logtext.Clean(loc.Repository)),
		slog.String("connection", logtext.Clean(loc.Connection)))

	h.appendCredentialsEntry(ctx, r, in.sess, &credentialsEntry{
		event: eventGitRefused, outcome: audit.OutcomeDenied, step: in.step.Name,
		job: string(in.job.ID), reason: reason,
	})
}
