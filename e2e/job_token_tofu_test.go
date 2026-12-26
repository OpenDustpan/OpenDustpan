//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestJobTokenRunsOpenTofu proves, for each version of the matrix and on each
// store, that OpenTofu with a cloud block initializes and plans with the job token
// of a plan phase as its only credential. It then proves that the same token
// reads no other organization, lists no workspaces and cannot apply.
func TestJobTokenRunsOpenTofu(t *testing.T) {
	t.Parallel()

	fetcher := sharedFetcher(t)

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	for _, version := range e2e.OpenTofu().Versions() {
		tofu, err := fetcher.Install(installCtx, e2e.OpenTofu(), version)
		if err != nil {
			t.Fatalf("install OpenTofu %s: %v", version, err)
		}

		for _, store := range stores {
			t.Run(version+"/"+string(store), func(t *testing.T) {
				t.Parallel()

				jobTokenRunsOpenTofu(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store), tofu)
			})
		}
	}
}

// jobTokenRunsOpenTofu runs the CLI with the job token of the first step of a job.
func jobTokenRunsOpenTofu(t *testing.T, env *e2e.Env, tofu e2e.Install) {
	t.Helper()

	ctx := t.Context()
	_, issued := jobTokenOfAJob(t, env)
	dir := env.TofuDirOfWorkspace(t, issued.Token, jobsUnit)

	for _, args := range [][]string{{"init", "-input=false"}, {"plan", "-input=false"}} {
		result, err := env.RunTofuIn(ctx, tofu, dir, args...)
		if err != nil || result.ExitCode != 0 {
			t.Fatalf(
				"tofu %s with the job token = %d, %v:\n%s",
				args[0],
				result.ExitCode,
				err,
				result.Stdout+result.Stderr,
			)
		}
	}

	result, err := env.RunTofuIn(ctx, tofu, dir, "apply", "-auto-approve", "-input=false")
	if err != nil || result.ExitCode == 0 {
		t.Fatalf(
			"tofu apply with the token of a plan phase = %d, %v, want a failure:\n%s",
			result.ExitCode,
			err,
			result.Stdout+result.Stderr,
		)
	}

	jobTokenReadsNoOtherOrganization(t, env, issued.Token)
}

// jobTokenReadsNoOtherOrganization makes a second namespace as the person who started
// the job, and the server gives that person a grant on it. So the 404 comes from the rule of job tokens,
// and not from an unknown name or a missing grant. The
// body is the same as for an unknown organization, and each refusal in a known
// namespace writes a denied entry there.
func jobTokenReadsNoOtherOrganization(t *testing.T, env *e2e.Env, jobToken string) {
	t.Helper()

	const known, unknown = "second-org", "unknown-org"

	ctx := t.Context()
	env.CreateNamespace(ctx, t, known)

	refused := func(path string) string {
		status, body, err := env.TFEStatus(ctx, jobToken, http.MethodGet, path, "")
		if err != nil || status != http.StatusNotFound {
			t.Errorf("GET %s with the job token = %d, %v, want 404: %s", path, status, err, body)
		}

		return body
	}

	entitlements := func(ns string) string { return "/api/v2/organizations/" + ns + "/entitlement-set" }

	got, want := refused(entitlements(known)), refused(entitlements(unknown))
	if strings.ReplaceAll(got, known, unknown) != want {
		t.Errorf("the refusals differ: %s for a known organization, %s for an unknown one", got, want)
	}

	refused("/api/v2/organizations/" + e2e.Namespace + "/workspaces")

	for _, ns := range []string{known, e2e.Namespace} {
		wantDeniedNamespaceRead(t, env, ns)
	}
}

// wantDeniedNamespaceRead checks that the audit log of ns has a denied read of the
// namespace. It reads the log through the API, so it runs on each kind of server.
func wantDeniedNamespaceRead(t *testing.T, env *e2e.Env, ns string) {
	t.Helper()

	path := "/api/audit/entries?organization=" + url.QueryEscape(ns) + "&pageSize=200"

	status, body, err := env.APIStatus(t.Context(), http.MethodGet, path, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET %s = %d, %v: %s", path, status, err, body)
	}

	var listing struct {
		Entries []auditListItem `json:"entries"`
	}

	if err := json.Unmarshal([]byte(body), &listing); err != nil {
		t.Fatalf("decode the audit entries of %s: %v", ns, err)
	}

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Outcome == string(audit.OutcomeDenied) && e.Action == string(identity.ActionNamespaceRead) {
			return
		}
	}

	t.Errorf("the audit log of %s has no denied entry of the job token", ns)
}
