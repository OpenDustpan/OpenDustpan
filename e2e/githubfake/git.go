package githubfake

import (
	"fmt"
	"net/http"
	"strings"
)

// gitUser is the user name of a token in the Basic authentication of the git protocol.
const gitUser = "x-access-token"

// ServeGit makes the fake serve the git protocol of the repository fullName, which
// AddRepo made. The fake checks the token of each request, and backend answers the
// request. The commits of backend are not the ones of the REST calls: the fake makes
// IDs of its own for those.
func (f *Fake) ServeGit(fullName string, backend http.Handler) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if _, found := f.repos[fullName]; !found {
		return fmt.Errorf("%w: %s", ErrNoRepo, fullName)
	}

	f.git[fullName] = backend

	return nil
}

// answerGit answers a request of the git protocol. It needs an installation token
// with the permission to read the repository.
func (f *Fake) answerGit(w http.ResponseWriter, r *http.Request) {
	name, isRepo := strings.CutSuffix(r.PathValue("repo"), ".git")
	fullName := r.PathValue("owner") + "/" + name

	user, token, _ := r.BasicAuth()
	t := f.tokens[token]

	if user != gitUser || t == nil || t.revoked || !t.expires.After(f.peek()) || f.faults.refuseAll {
		w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		w.WriteHeader(http.StatusUnauthorized)

		return
	}

	backend, found := f.git[fullName]
	if !isRepo || !found || !f.reaches(t, fullName, "contents", levelNameRead) {
		w.WriteHeader(http.StatusNotFound)

		return
	}

	backend.ServeHTTP(w, r)
}
