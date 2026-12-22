package gitfetch_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/internal/gitfetch"
	"opendustpan.org/opendustpan/pkg/forge"
)

// addressHost is a connection with the git address of a repository only.
type addressHost struct{ forge.Forge }

func (addressHost) GitURL(repo string) (string, error) {
	if repo != "acme/infra" {
		return "", forge.ErrInvalid
	}

	return "https://git.example.com/acme/infra.git", nil
}

// TestRepositoryName proves that a URL is a repository of the connection only when
// it is the git address of the repository.
func TestRepositoryName(t *testing.T) {
	t.Parallel()

	for repository, want := range map[string]string{
		"acme/infra":                             "acme/infra",
		"https://git.example.com/acme/infra":     "acme/infra",
		"https://git.example.com/acme/infra.git": "acme/infra",
		"":                                       "",
		"https://evil.example.com/acme/infra":    "",
		"https://git.example.com.evil.test/acme/infra":                          "",
		"https://git.example.com:8443/acme/infra":                               "",
		"https://git.example.com@evil.test/acme/infra":                          "",
		fakecred.URL("https", "user", "word", "git.example.com", "/acme/infra"): "",
		"http://git.example.com/acme/infra":                                     "",
		"ssh://git.example.com/acme/infra":                                      "",
		"https://git.example.com/acme/infra?x=1":                                "",
		"https://git.example.com/acme/infra#x":                                  "",
		"https://git.example.com/acme%2finfra":                                  "",
		"https://git.example.com/acme/infra/../secrets":                         "",
		"https://git.example.com/":                                              "",
		"https://git.example.com/%zz":                                           "",
	} {
		got, ok := gitfetch.RepositoryName(addressHost{Forge: nil}, repository)
		if ok != (want != "") || (ok && got != want) {
			t.Errorf("RepositoryName(%q) = %q, %v; want %q", repository, got, ok, want)
		}
	}
}
