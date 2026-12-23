package gitfetch_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/internal/gitfetch"
)

// repositoryNames returns repositories of a code location, each with its name on the
// Git host https://git.example.com, or "" when it is not a repository of it.
func repositoryNames() map[string]string {
	return map[string]string{
		"acme/infra":                                    "acme/infra",
		"https://git.example.com/acme/infra":            "acme/infra",
		"https://git.example.com/acme/infra.git":        "acme/infra",
		"https://git.example.com/acme/infra/":           "acme/infra",
		"HTTPS://GIT.EXAMPLE.COM/acme/infra":            "acme/infra",
		"":                                              "",
		"acme":                                          "",
		"acme/infra/x":                                  "",
		"../acme/infra":                                 "",
		"acme/infra?x=1":                                "",
		"git@git.example.com:acme/infra":                "",
		"//git.example.com/acme/infra":                  "",
		"https://evil.example.com/acme/infra":           "",
		"https://git.example.com.evil.test/acme/infra":  "",
		"https://git.example.com:443/acme/infra":        "",
		"https://git.example.com:8443/acme/infra":       "",
		"https://git.example.com@evil.test/acme/infra":  "",
		"https://git.example.com//acme/infra":           "",
		"https://git.example.com/ACME/infra.git.git":    "ACME/infra.git",
		"http://git.example.com/acme/infra":             "",
		"ssh://git.example.com/acme/infra":              "",
		"https://git.example.com/acme/infra?x=1":        "",
		"https://git.example.com/acme/infra?":           "",
		"https://git.example.com/acme/infra#x":          "",
		"https://git.example.com/acme%2finfra":          "",
		"https://git.example.com/acme/infra/../secrets": "",
		"https://git.example.com/":                      "",
		"https://git.example.com/%zz":                   "",
		"https:///acme/infra":                           "",

		fakecred.URL("https", "user", "word", "git.example.com", "/acme/infra"): "",
	}
}

// TestRepositoryName gives the rule of the job start and the fetch the same
// repositories and compares their answers. The answer of the fetch is the name that
// it asks a token for. So a start cannot ask the Git host for one repository when the
// fetch then gets another one, or uses no credential.
func TestRepositoryName(t *testing.T) {
	t.Parallel()

	for repository, want := range repositoryNames() {
		t.Run(repository, func(t *testing.T) {
			t.Parallel()

			// The address rules refuse the address of the resolver, so no fetch opens a
			// connection.
			h := newHarness(t, strict("10.0.0.5"))
			h.forge.set(func(f *fakeForge) { f.base = "https://git.example.com" })

			name, ok := gitfetch.RepositoryName(h.forge, repository)
			if ok != (want != "") || (ok && name != want) {
				t.Errorf("RepositoryName(%q) = %q, %v; want %q", repository, name, ok, want)
			}

			var start []string
			if ok {
				start = []string{name}
			}

			if res := h.fetch(t.Context(), request(repository, scriptedCommit())); res.err == nil {
				t.Error("the fetch got a pack from an address that the rules refuse")
			}

			if fetch := h.forge.tokenNames(); !slices.Equal(fetch, start) {
				t.Errorf("%q: the start asks for %q, and the fetch gets a token for %q", repository, start, fetch)
			}
		})
	}
}
