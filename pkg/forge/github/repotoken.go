package github

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/forge"
)

// repoTokenUser is the user name that GitHub expects with an installation
// token over HTTPS.
const repoTokenUser = "x-access-token"

// repoTokenLife is the longest life of a token that RepoToken answers.
const repoTokenLife = time.Hour

// repoTokenMargin is the shortest remaining life of a token that RepoToken
// answers. A token with this life or less is refused.
const repoTokenMargin = time.Minute

// RepoToken returns a token for the git protocol over HTTPS for repo.
//
// An app connection answers a new installation token for that repository
// only, with the permission to read the contents and no other, and an expiry
// of at most one hour from the call, with Scoped set. It never answers a token
// that another caller got: the caller may give the token to a runner, needs
// the full life, and can revoke the token. It returns an error, and no token,
// when GitHub gives a token for more repositories or with more permissions than
// the request, or a token that has expired.
//
// A token connection answers its own token with Scoped not set, after one
// read of the repository, so that a missing repository is forge.ErrNotFound
// and a refused token is forge.ErrAuth.
//
// It returns forge.ErrInvalid for a repository name that fails the check of
// the other methods, before any call.
func (f *gitHub) RepoToken(ctx context.Context, repo string) (forge.Token, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return forge.Token{}, err
	}

	if f.auth != forge.AuthApp {
		if _, readErr := f.repositoryID(ctx, r, f.token); readErr != nil {
			return forge.Token{}, readErr
		}

		return forge.Token{
			Username: repoTokenUser, Value: []byte(f.token), ExpiresAt: time.Time{}, Scoped: false, Kept: false,
		}, nil
	}

	started := f.o.now()

	if accountErr := f.requireAccount(ctx, r); accountErr != nil {
		return forge.Token{}, accountErr
	}

	t, err := f.mintToken(ctx, r.name, levelRead)
	if err != nil {
		return forge.Token{}, err
	}

	// A repository token goes to a runner, so its expiry must be known. Do
	// not use the assumed life of a read token here: refuse the token.
	if !t.given {
		return forge.Token{}, forge.Unavailable(0, "GitHub gave a repository token with no valid expiry")
	}

	// The one-hour limit starts at the call. Check the earlier expiry again
	// after the requests because either deadline can pass while we wait. The
	// token must stay valid for more than repoTokenMargin, so that it does
	// not expire before the runner uses it.
	expires := earlier(t.expires, started.Add(repoTokenLife))
	if expires.Sub(f.o.now()) <= repoTokenMargin {
		return forge.Token{}, forge.Unavailable(0, "the repository token expires in one minute or less")
	}

	return forge.Token{
		Username:  repoTokenUser,
		Value:     []byte(t.value),
		ExpiresAt: expires,
		Scoped:    true,
		Kept:      false,
	}, nil
}

// SharedRepoToken returns the token that the server reads repo with. An app
// connection answers the installation token of its other reads, which has the
// permission to read the contents of that repository and no other. A token
// connection answers its own token, after one read of the repository. Scoped is
// never set: see forge.Tokens for the rule that keeps the token in the server.
// Kept is set when this call did not ask GitHub for the token.
func (f *gitHub) SharedRepoToken(ctx context.Context, repo string) (forge.Token, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return forge.Token{}, err
	}

	if f.auth != forge.AuthApp {
		if _, readErr := f.repositoryID(ctx, r, f.token); readErr != nil {
			return forge.Token{}, readErr
		}
	}

	value, kept, err := f.keptBearer(ctx, r, levelRead)
	if err != nil {
		return forge.Token{}, err
	}

	return forge.Token{
		Username: repoTokenUser, Value: []byte(value), ExpiresAt: time.Time{}, Scoped: false, Kept: kept,
	}, nil
}

// DropSharedToken forgets t, unless the adapter has a newer token for repo.
func (f *gitHub) DropSharedToken(repo string, t forge.Token) {
	r, err := splitRepo(repo)
	if err != nil {
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	key := tokenKey(r, levelRead)
	if kept, found := f.readTokens[key]; found && kept.value == string(t.Value) {
		delete(f.readTokens, key)
	}
}

// The hosts of GitHub whose API has a host name of its own.
const (
	// apiHostPrefix starts the host name of the API of github.com and of
	// an enterprise of GitHub Enterprise Cloud with data residency.
	apiHostPrefix = "api."
	hostGitHub    = "github.com"
	// suffixResidency ends the host name of such an enterprise.
	suffixResidency = ".ghe.com"
	// pathServerAPI is the path of the REST API of GitHub Enterprise
	// Server.
	pathServerAPI = "/api/v3"
	gitSuffix     = ".git"
)

// GitURL returns the https address of repo for the git protocol. It makes no
// call to GitHub.
//
// The address has the host of the web address of GitHub, which the API
// address of the connection names: https://api.github.com serves the git
// protocol at https://github.com, an enterprise with data residency at
// https://api.NAME.ghe.com serves it at https://NAME.ghe.com, and GitHub
// Enterprise Server with the API at https://HOST/api/v3 serves it at
// https://HOST. For any other API address it is the host of that address.
//
// It returns forge.ErrInvalid for a repository name that fails the check of
// the other methods, so that a name cannot change the host or the path of the
// address.
func (f *gitHub) GitURL(repo string) (string, error) {
	r, err := splitRepo(repo)
	if err != nil {
		return "", err
	}

	u, err := url.Parse(f.base)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("%w: the GitHub API address has no host", forge.ErrInvalid)
	}

	host := u.Host
	if rest, ok := strings.CutPrefix(strings.ToLower(u.Hostname()), apiHostPrefix); ok && u.Path != pathServerAPI &&
		(rest == hostGitHub || strings.HasSuffix(rest, suffixResidency)) {
		host = rest
		if port := u.Port(); port != "" {
			host = net.JoinHostPort(rest, port)
		}
	}

	return schemeHTTPS + "://" + host + "/" + r.owner + "/" + r.name + gitSuffix, nil
}

// earlier returns the earlier of two times.
func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}

	return a
}
