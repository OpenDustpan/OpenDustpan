package githubfake

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	repoDirMode  = 0o700
	repoFileMode = 0o600
)

// GitRepo is a repository of the fake that a client can read with the git
// protocol. The REST calls and git give the same head of the default branch.
type GitRepo struct {
	fake *Fake
	name string
	dir  string
}

// AddGitRepo adds the repository fullName with an empty first commit. It needs the
// program git.
func (f *Fake) AddGitRepo(tb testing.TB, fullName string) *GitRepo {
	tb.Helper()

	root := tb.TempDir()
	r := &GitRepo{fake: f, name: fullName, dir: filepath.Join(root, fullName+".git")}

	if err := os.MkdirAll(r.dir, repoDirMode); err != nil {
		tb.Fatalf("make the repository: %v", err)
	}

	r.git(tb, r.dir, exec.CommandContext(tb.Context(), "git", "init", "--quiet", "--bare",
		"--initial-branch="+DefaultBranch, "."))

	if _, err := f.AddRepo(fullName, nil); err != nil {
		tb.Fatalf("add the repository: %v", err)
	}

	if err := f.ServeGit(fullName, GitBackend{Root: root}); err != nil {
		tb.Fatalf("serve the repository: %v", err)
	}

	return r
}

// Commit makes a commit with exactly files on the default branch and returns its ID.
func (r *GitRepo) Commit(tb testing.TB, files map[string]string) string {
	tb.Helper()

	work := tb.TempDir()

	for name, text := range files {
		path := filepath.Join(work, name)
		if err := os.MkdirAll(filepath.Dir(path), repoDirMode); err != nil {
			tb.Fatalf("make the directory of %s: %v", name, err)
		}

		if err := os.WriteFile(path, []byte(text), repoFileMode); err != nil {
			tb.Fatalf("write %s: %v", name, err)
		}
	}

	ctx := tb.Context()
	r.git(tb, work, exec.CommandContext(ctx, "git", "add", "--all", "."))
	r.git(tb, work, exec.CommandContext(ctx, "git", "commit", "--quiet", "--allow-empty", "-m", "change"))

	id := strings.TrimSpace(r.git(tb, work, exec.CommandContext(ctx, "git", "rev-parse", "HEAD")))
	if err := r.fake.PushID(r.name, DefaultBranch, id); err != nil {
		tb.Fatalf("push the commit: %v", err)
	}

	return id
}

// git runs cmd on the repository with the work tree dir, a fixed identity and no
// configuration of the machine.
func (r *GitRepo) git(tb testing.TB, dir string, cmd *exec.Cmd) string {
	tb.Helper()

	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
	)

	if dir != r.dir {
		cmd.Env = append(cmd.Env, "GIT_DIR="+r.dir, "GIT_WORK_TREE="+dir)
	}

	out, err := cmd.CombinedOutput()
	if err != nil {
		tb.Fatalf("%s: %v\n%s", strings.Join(cmd.Args, " "), err, out)
	}

	return string(out)
}
