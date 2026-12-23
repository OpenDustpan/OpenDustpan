package forgetest

import (
	"bytes"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/forge"
)

// repoTokenLife is the longest life that the port allows for a token with
// Scoped set.
const repoTokenLife = time.Hour

// scopedToken asks for the token of the repository of the case and checks the
// fields that every scoped token has.
func scopedToken(t *testing.T, h Harness) forge.Token {
	t.Helper()

	tok, err := h.Forge.RepoToken(t.Context(), h.Repo)
	if err != nil {
		t.Fatalf("RepoToken = %v", err)
	}

	if !tok.Scoped || tok.Username == "" || len(tok.Value) == 0 {
		t.Fatalf(
			"RepoToken = user %q, scoped %v, %d bytes; want a scoped token with a user name",
			tok.Username,
			tok.Scoped,
			len(tok.Value),
		)
	}

	if bytes.Equal(tok.Value, h.Credential.Secret) {
		t.Fatal("RepoToken answered the secret of the credential of the connection")
	}

	return tok
}

func caseRepoTokenReadsOneRepository(t *testing.T, h Harness) {
	t.Helper()

	tok := scopedToken(t, h)

	own, err := h.Fixture.TokenAccess(t.Context(), tok.Value, h.Repo)
	if err != nil {
		t.Fatalf("access to the repository: %v", err)
	}

	if !own.Read {
		t.Fatal("the token does not read its repository")
	}

	other, err := h.Fixture.Clone(t.Context())
	if err != nil {
		t.Fatalf("clone: %v", err)
	}

	got, err := h.Fixture.TokenAccess(t.Context(), tok.Value, other)
	if err != nil {
		t.Fatalf("access to the other repository: %v", err)
	}

	if got.Read || got.Write {
		t.Fatalf("the token reaches another repository of the account: %+v", got)
	}
}

func caseRepoTokenCannotWrite(t *testing.T, h Harness) {
	t.Helper()

	tok := scopedToken(t, h)

	got, err := h.Fixture.TokenAccess(t.Context(), tok.Value, h.Repo)
	if err != nil {
		t.Fatalf("access to the repository: %v", err)
	}

	if got.Write {
		t.Fatal("the token writes its repository")
	}
}

func caseRepoTokenExpires(t *testing.T, h Harness) {
	t.Helper()

	before := h.now()
	tok := scopedToken(t, h)

	if tok.ExpiresAt.IsZero() || !tok.ExpiresAt.After(before) || tok.ExpiresAt.After(h.now().Add(repoTokenLife)) {
		t.Fatalf("ExpiresAt = %v, want after %v and at most one hour after the call", tok.ExpiresAt, before)
	}
}

func caseRepoTokenOfAToken(t *testing.T, h Harness) {
	t.Helper()

	if h.Connection.Auth != forge.AuthToken {
		t.Skip("only a token connection answers its own token")
	}

	tok, err := h.Forge.RepoToken(t.Context(), h.Repo)
	if err != nil {
		t.Fatalf("RepoToken = %v", err)
	}

	if tok.Scoped || tok.Username == "" || !bytes.Equal(tok.Value, h.Credential.Secret) {
		t.Fatalf(
			"RepoToken = user %q, scoped %v; want the own token of the connection, not scoped",
			tok.Username,
			tok.Scoped,
		)
	}
}

// caseRepoTokenHasOneHolder checks that no two answers of RepoToken are the
// same token, and that none is the token that the server uses itself: each
// holder of a token can revoke it.
func caseRepoTokenHasOneHolder(t *testing.T, h Harness) {
	t.Helper()

	seen := map[string]bool{}

	for range 2 {
		seen[string(sharedToken(t, h).Value)] = true
	}

	for range 3 {
		value := string(scopedToken(t, h).Value)
		if seen[value] {
			t.Fatal("RepoToken answered a token that another caller has")
		}

		seen[value] = true
	}

	last := sharedToken(t, h)
	if !last.Kept {
		t.Fatal("SharedRepoToken answered a token from before with Kept not set")
	}

	h.Forge.DropSharedToken(h.Repo, last)

	next := sharedToken(t, h)
	if next.Kept {
		t.Fatal("SharedRepoToken answered the new token with Kept set")
	}

	if bytes.Equal(next.Value, last.Value) {
		t.Fatal("SharedRepoToken answered a token that the Git host refused")
	}
}

// sharedToken asks for the token of the server for the repository of the case.
func sharedToken(t *testing.T, h Harness) forge.Token {
	t.Helper()

	tok, err := h.Forge.SharedRepoToken(t.Context(), h.Repo)
	if err != nil {
		t.Fatalf("SharedRepoToken = %v", err)
	}

	if tok.Scoped || tok.Username == "" || len(tok.Value) == 0 {
		t.Fatalf("SharedRepoToken = user %q, scoped %v, %d bytes; want a token with a user name, not scoped",
			tok.Username, tok.Scoped, len(tok.Value))
	}

	return tok
}

func caseSharedRepoToken(t *testing.T, h Harness) {
	t.Helper()

	got, err := h.Fixture.TokenAccess(t.Context(), sharedToken(t, h).Value, h.Repo)
	if err != nil {
		t.Fatalf("access to the repository: %v", err)
	}

	if !got.Read {
		t.Fatal("the shared token does not read its repository")
	}

	// A token connection has no other token to try with.
	if h.Connection.Auth == forge.AuthToken && sharedToken(t, h).Kept {
		t.Fatal("SharedRepoToken answered the own token of the connection with Kept set")
	}
}

func caseSharedRepoTokenIsNarrow(t *testing.T, h Harness) {
	t.Helper()

	tok := sharedToken(t, h)

	other, err := h.Fixture.Clone(t.Context())
	if err != nil {
		t.Fatalf("clone: %v", err)
	}

	for _, repo := range []string{h.Repo, other} {
		got, err := h.Fixture.TokenAccess(t.Context(), tok.Value, repo)
		if err != nil {
			t.Fatalf("access to %s: %v", repo, err)
		}

		if got.Write || got.Read != (repo == h.Repo) {
			t.Fatalf("the shared token of %s has the access %+v to %s", h.Repo, got, repo)
		}
	}
}

// caseGitURL checks the git address of the repository of the case: an https
// address with a host, with no user name, query or fragment, whose path
// names the repository. The same call gives the same address.
func caseGitURL(t *testing.T, h Harness) {
	t.Helper()

	got, err := h.Forge.GitURL(h.Repo)
	if err != nil {
		t.Fatalf("GitURL = %v", err)
	}

	u, err := url.Parse(got)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		strings.ContainsAny(got, "?#@") {
		t.Fatalf("GitURL = %q (%v), want an https address with a host and no user name, query or fragment", got, err)
	}

	if path := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git"); !strings.HasSuffix(path, h.Repo) {
		t.Fatalf("GitURL = %q, want a path that ends with the repository %q", got, h.Repo)
	}

	again, err := h.Forge.GitURL(h.Repo)
	if err != nil || again != got {
		t.Fatalf("second GitURL = %q, %v; want %q", again, err, got)
	}
}

// caseGitURLInvalid checks that a repository name that is not valid gives
// ErrInvalid and no address, so that a name cannot change the host or the
// path of the address.
func caseGitURLInvalid(t *testing.T, h Harness) {
	t.Helper()

	for _, repo := range []string{
		"", "/", "..", "../..", h.Repo + "/..", h.Repo + "?x=1", h.Repo + "#x", "evil.example@" + h.Repo,
		h.Repo + "%2f..", h.Repo + "\r\nHost: evil.example", "https://evil.example/" + h.Repo, h.Repo + "\x00",
	} {
		got, err := h.Forge.GitURL(repo)
		if !errors.Is(err, forge.ErrInvalid) || got != "" {
			t.Errorf("GitURL(%q) = %q, %v; want no address and ErrInvalid", repo, got, err)
		}
	}
}
