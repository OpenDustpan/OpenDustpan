package gitfetch

import (
	"net/url"
	"strings"

	"opendustpan.org/opendustpan/pkg/forge"
)

// RepositoryName returns the name of repository on the Git host of conn, and
// false when repository is not a repository of the connection. It is the rule
// of the fetch: a path is a repository of the connection when conn gives a git
// address for it, and a URL is one only when it is the git address that conn gives
// for the repository that its path names. The credential of a connection serves no other URL.
func RepositoryName(conn forge.Forge, repository string) (string, bool) {
	if !strings.Contains(repository, urlMark) {
		_, err := conn.GitURL(repository)

		return repository, err == nil
	}

	u, err := url.Parse(repository)
	if err != nil || strings.ContainsAny(repository, "?#%") {
		return "", false
	}

	// Defense in depth: the check of a code location refuses a user part too. This
	// check stays so that a new caller cannot name a repository with a credential.
	if u.User != nil {
		return "", false
	}

	name := strings.TrimSuffix(strings.Trim(u.Path, "/"), gitSuffix)

	return name, isGitAddress(conn, name, u)
}
