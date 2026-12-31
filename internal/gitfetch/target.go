package gitfetch

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/gitwire"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/forge"
)

// target is the address of one fetch, with the credential for it.
type target struct {
	url string
	// credential is nil for an address that is not the git address of a
	// repository of the connection.
	credential *gitwire.Credential
	// secrets holds the token and the forms in which a request carries it.
	// No error text may hold one of them.
	secrets []string
	// name is the repository that token is for. token is the token of the
	// connection in credential.
	name  string
	token forge.Token
}

// dropRefused tells conn that the Git host refused the token of t, when err is
// that refusal, so that the next fetch gets a new token. It reports whether err
// is that refusal.
func (t target) dropRefused(conn forge.Forge, err error) bool {
	status, refused := errors.AsType[*gitwire.StatusError](err)
	if !refused || t.credential == nil {
		return false
	}

	if status.Code != http.StatusUnauthorized && status.Code != http.StatusForbidden {
		return false
	}

	conn.DropSharedToken(t.name, t.token)

	return true
}

// urlMark is in a repository that is a URL, and never in one that is a
// path.
const urlMark = "://"

// gitSuffix can end the path of a repository address.
const gitSuffix = ".git"

// target returns the address of the fetch of repository, and the token of
// the connection when the address is the git address that the Forge port
// gives for a repository of the connection.
//
// A repository that is a path, such as acme/infra, is a repository of the
// connection. A repository that is an https URL gets the token only when it
// is the git address of the repository that its path names. Any other URL
// gets no token: the credential of a connection goes only to its own Git
// host.
func (f *Fetcher) target(ctx context.Context, conn forge.Forge, repository string) (target, error) {
	if !strings.Contains(repository, urlMark) {
		address, err := conn.GitURL(repository)
		if err != nil {
			return target{}, forgeError("get the git address of the repository", err)
		}

		return f.withToken(ctx, conn, repository, address)
	}

	// Defense in depth: the server checks the repository of a code location
	// when it takes the location, and the HTTP client checks the URL of each
	// request again. This check stays so that the adapter asks for no token
	// and opens no connection for an address that the rules refuse as it is
	// written.
	if err := f.a.rules.CheckURL(repository, egress.HTTPSOnly); err != nil {
		return target{}, fmt.Errorf("check the address of the repository: %w", err)
	}

	u, err := url.Parse(repository)
	if err != nil {
		return target{}, fmt.Errorf("%w: the address of the repository does not parse", egress.ErrRefused)
	}

	// Defense in depth: the git client refuses such an address before it
	// sends a request. This check stays so that the adapter asks the forge
	// for no token for an address that the client then refuses.
	if strings.ContainsAny(repository, "?#%") {
		return target{}, fmt.Errorf("%w: the address of the repository has a query, a fragment or a '%%'",
			gitwire.ErrInvalid)
	}

	name := strings.TrimSuffix(strings.Trim(u.Path, "/"), gitSuffix)

	if !isGitAddress(conn, name, u) {
		var plain target

		plain.url = repository

		return plain, nil
	}

	return f.withToken(ctx, conn, name, repository)
}

// withToken returns the target address with the token of the connection for
// the repository name. The fetch runs in the server and gives the token to
// the Git host only, so it takes the shared token.
func (*Fetcher) withToken(ctx context.Context, conn forge.Forge, name, address string) (target, error) {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return target{}, failed(errNoHost)
	}

	tok, err := conn.SharedRepoToken(ctx, name)
	if err != nil {
		// The target has the address for the audit entry of a refusal.
		var refused target

		refused.url = address

		return refused, forgeError("get a token for the repository", err)
	}

	cred, err := gitwire.NewCredential(u.Host, tok.Username, tok.Value)
	if err != nil {
		return target{}, failed(errToken)
	}

	basic := base64.StdEncoding.EncodeToString([]byte(tok.Username + ":" + string(tok.Value)))

	return target{
		url: address, credential: &cred, secrets: []string{string(tok.Value), basic}, name: name, token: tok,
	}, nil
}

// secretStart is the number of bytes at the start of a token that make a text a leak.
const secretStart = 8

// leaks reports whether text holds the start of the token of the target in one
// of its forms. The start is enough, because the git client cuts the message of
// a Git host, and the cut can be in the middle of the token.
func (t target) leaks(text string) bool {
	return slices.ContainsFunc(t.secrets, func(secret string) bool {
		return strings.Contains(text, secret[:min(len(secret), secretStart)])
	})
}

// isGitAddress reports whether u is the git address that conn gives for the
// repository name: the same scheme and host, with no regard to case, and the
// same path, with no regard to one "/" and one ".git" at its end. A name
// that the connection refuses has no git address.
func isGitAddress(conn forge.Forge, name string, u *url.URL) bool {
	address, err := conn.GitURL(name)
	if err != nil {
		return false
	}

	want, err := url.Parse(address)
	if err != nil {
		return false
	}

	return want.Scheme == u.Scheme && want.Host != "" && strings.EqualFold(want.Host, u.Host) &&
		repoPath(want) == repoPath(u)
}

// repoPath returns the path of u with no "/" and no ".git" at its end.
func repoPath(u *url.URL) string {
	return strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"), gitSuffix)
}

var (
	errNoHost = errors.New("the git address of the repository has no host")
	errToken  = errors.New("the token of the connection is not valid for the git protocol")
)
