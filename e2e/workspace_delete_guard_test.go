//go:build e2e

package e2e_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// Prefix of the workspaces of the delete guard test. The CLI shows the name
// without it.
const guardedPrefix = "guard-"

const (
	// guardedResource needs no provider download.
	guardedResource = "\nresource \"terraform_data\" \"one\" {\n  input = \"one\"\n}\n"

	// guardedEncryption encrypts the state in the CLI, so that the server cannot
	// read it. The passphrase is a constant of the test.
	guardedEncryption = `
terraform {
  encryption {
    key_provider "pbkdf2" "test" {
      passphrase = "a passphrase of the test only"
    }
    method "aes_gcm" "test" {
      keys = key_provider.pbkdf2.test
    }
    state {
      method = method.aes_gcm.test
    }
  }
}
`
)

// TestWorkspaceDeleteGuard deletes workspaces with each supported OpenTofu
// version on each store, through the remote backend. A maintainer cannot delete a
// workspace with resources, or with a state that the server cannot read. An admin
// can. A maintainer can delete a workspace with no resources.
func TestWorkspaceDeleteGuard(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skipf("the OpenTofu suite needs Linux, not %s", runtime.GOOS)
	}

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, label := range e2e.OpenTofu().Versions() {
		t.Run(label, func(t *testing.T) {
			t.Parallel()

			installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
			defer cancel()

			cli, err := fetcher.Install(installCtx, e2e.OpenTofu(), label)
			if err != nil {
				t.Fatalf("install %s %s: %v", e2e.OpenTofu().Name, label, err)
			}

			for _, db := range databases {
				t.Run(string(db), func(t *testing.T) {
					t.Parallel()
					runWorkspaceDeleteGuard(t, cli, db)
				})
			}
		})
	}
}

// guardRun is one run of the delete guard test.
type guardRun struct {
	env                      *e2e.Env
	cli                      e2e.Install
	maintainer, second       *refusalPerson
	admin                    *refusalPerson
	directory, configuration string
}

func runWorkspaceDeleteGuard(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()

	if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()
	env := e2e.NewEnvWithSignIn(ctx, t, cli, store)

	checkReady(ctx, t, env)
	env.CreateNamespace(ctx, t, refusalNamespace)

	g := guardRun{
		env:        env,
		cli:        cli,
		maintainer: issueRefusalPerson(ctx, t, env, "ann", "maintainer"),
		second:     issueRefusalPerson(ctx, t, env, "bo", "maintainer"),
		admin:      issueRefusalPerson(ctx, t, env, "cy", "admin"),
		directory:  filepath.Join(env.Home(), "tofu-guard"),
		configuration: fmt.Sprintf(`terraform {
  backend "remote" {
    hostname     = %q
    organization = %q
    workspaces {
      prefix = %q
    }
  }
}
`, env.Host(), refusalNamespace, guardedPrefix),
	}

	if err := os.MkdirAll(g.directory, 0o700); err != nil {
		t.Fatalf("make %s: %v", g.directory, err)
	}

	for _, p := range []*refusalPerson{g.maintainer, g.second, g.admin} {
		env.WriteFile(t, filepath.Join(env.Home(), "tofurc-refuse-"+p.name), fmt.Sprintf(
			"credentials %q {\n  token = %q\n}\n", env.Host(), p.token.Secret,
		))
	}

	// OpenTofu does not delete the selected workspace, so "stay" is selected at
	// each delete.
	g.write(t, "")
	g.createFirst(t, "stay")
	g.must(t, g.maintainer, "init", "-input=false", "-no-color")

	g.make(t, "full", guardedResource)
	g.refused(t, g.maintainer, "full", "-force")
	g.deleted(t, g.admin, "unit:delete-forced", "full", "-force")

	g.make(t, "empty", "")
	g.deleted(t, g.maintainer, "unit:manage", "empty")

	g.make(t, "sealed", guardedEncryption+"\noutput \"x\" {\n  value = 1\n}\n")
	// The log gets one denied entry of a person and an action in one minute, so
	// another maintainer makes this refusal.
	// OpenTofu sees no resources and asks for the delete with no -force.
	g.refused(t, g.second, "sealed")
	g.deleted(t, g.admin, "unit:delete-forced", "sealed", "-force")
}

// createFirst creates the first workspace through the API: tofu init with a prefix
// fails when no workspace has the prefix.
func (g *guardRun) createFirst(t *testing.T, name string) {
	t.Helper()

	path := "/api/v2/organizations/" + refusalNamespace + "/workspaces"
	body := `{"data":{"type":"workspaces","attributes":{"name":"` + guardedPrefix + name + `"}}}`

	status, answer, err := g.env.TFEStatusA(t.Context(), http.MethodPost, path, body)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("create workspace %s: status %d, body %q, err %v", name, status, answer, err)
	}
}

// write writes the configuration with extra at its end.
func (g *guardRun) write(t *testing.T, extra string) {
	t.Helper()
	g.env.WriteFile(t, filepath.Join(g.directory, "main.tf"), g.configuration+extra)
}

func (g *guardRun) run(t *testing.T, p *refusalPerson, args ...string) e2e.Result {
	t.Helper()

	rc := "TF_CLI_CONFIG_FILE=" + filepath.Join(g.env.Home(), "tofurc-refuse-"+p.name)

	res, err := g.env.RunAs(t.Context(), g.cli, g.directory, []string{rc}, args...)
	if err != nil {
		t.Fatalf("tofu %s as %s: %v", strings.Join(args, " "), p.name, err)
	}

	return res
}

func (g *guardRun) must(t *testing.T, p *refusalPerson, args ...string) {
	t.Helper()

	if res := g.run(t, p, args...); res.ExitCode != 0 {
		t.Fatalf("tofu %s as %s exits %d:\n%s%s", strings.Join(args, " "), p.name, res.ExitCode, res.Stdout, res.Stderr)
	}
}

// make creates the workspace name, applies the configuration with extra as the
// maintainer, and selects "stay" again.
func (g *guardRun) make(t *testing.T, name, extra string) {
	t.Helper()
	g.write(t, extra)
	g.must(t, g.maintainer, "init", "-input=false", "-no-color")
	g.must(t, g.maintainer, "workspace", "new", "-no-color", name)
	g.must(t, g.maintainer, "apply", "-input=false", "-auto-approve", "-no-color")
	g.must(t, g.maintainer, "workspace", "select", "-no-color", "stay")
}

// deleteArgs returns the arguments of tofu for the delete of the workspace name.
func deleteArgs(name string, flags []string) []string {
	return slices.Concat([]string{"workspace", "delete", "-no-color"}, flags, []string{name})
}

// refused checks that the delete of p fails with the text of the server, that the
// workspace stays, and that the log holds a denied entry.
func (g *guardRun) refused(t *testing.T, p *refusalPerson, name string, flags ...string) {
	t.Helper()

	before := g.entries(t, p, "denied", "unit:delete-forced")
	res := g.run(t, p, deleteArgs(name, flags)...)

	// OpenTofu breaks long lines.
	text := strings.Join(strings.Fields(strings.ReplaceAll(res.Stdout+res.Stderr, "│", " ")), " ")
	for _, want := range []string{"unit:delete-forced", "The workspace was not deleted.", "run tofu destroy first"} {
		if res.ExitCode == 0 || !strings.Contains(text, want) {
			t.Fatalf("the delete of %s exits %d, want a refusal with %q:\n%s%s",
				name, res.ExitCode, want, res.Stdout, res.Stderr)
		}
	}

	if got := g.status(t, name); got != http.StatusOK {
		t.Fatalf("workspace %s after the refused delete: status %d, want 200", name, got)
	}

	if after := g.entries(t, p, "denied", "unit:delete-forced"); after != before+1 {
		t.Fatalf("%d denied entries after the refusal, want %d", after, before+1)
	}
}

// deleted deletes a workspace as p, and checks the action of the audit entry.
func (g *guardRun) deleted(t *testing.T, p *refusalPerson, action, name string, flags ...string) {
	t.Helper()

	before := g.entries(t, p, "success", action)

	g.must(t, p, deleteArgs(name, flags)...)

	if got := g.status(t, name); got != http.StatusNotFound {
		t.Fatalf("workspace %s after the delete: status %d, want 404", name, got)
	}

	if after := g.entries(t, p, "success", action); after != before+1 {
		t.Fatalf("%d entries with the action %s after the delete of %s, want %d", after, action, name, before+1)
	}
}

// status returns the status of a read of the workspace.
func (g *guardRun) status(t *testing.T, name string) int {
	t.Helper()

	path := "/api/v2/organizations/" + refusalNamespace + "/workspaces/" + guardedPrefix + name

	status, _, err := g.env.TFEStatusA(t.Context(), http.MethodGet, path, "")
	if err != nil {
		t.Fatalf("read workspace %s: %v", name, err)
	}

	return status
}

// entries counts the audit entries of p with these values.
func (g *guardRun) entries(t *testing.T, p *refusalPerson, outcome, action string) int {
	t.Helper()

	all, err := fetchAuditEntries(t.Context(), g.env, refusalNamespace)
	if err != nil {
		t.Fatalf("list %s audit entries: %v", refusalNamespace, err)
	}

	subject := e2e.SignInSubject(p.name + "@example.com")

	return len(slices.DeleteFunc(all, func(e auditListItem) bool {
		return e.Subject != subject || e.Outcome != outcome || e.Action != action
	}))
}
