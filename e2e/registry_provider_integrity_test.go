//go:build e2e

package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
)

// TestRegistryProviderIntegrityTofu lets OpenTofu trigger the flag. Both
// projects accept both versions, so the index must change the selection.
func TestRegistryProviderIntegrityTofu(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the provider fixture contains only a linux_amd64 archive")
	}

	tool := e2e.OpenTofu()
	stores := databasesUnderTest(t)
	sums := e2e.PinnedSums(tool)

	for _, label := range tool.Versions() {
		t.Run(label, func(t *testing.T) {
			t.Parallel()

			if sums[e2e.ArchiveNameFor(tool, label, runtime.GOOS, runtime.GOARCH)] == "" {
				t.Skip("this test needs a pinned OpenTofu release")
			}

			cli := installCLI(t, tool, label)
			for _, store := range stores {
				t.Run(string(store), func(t *testing.T) {
					t.Parallel()
					skipWithoutPostgres(t, store)
					runProviderIntegrity(t, cli, store)
				})
			}
		})
	}
}

func runProviderIntegrity(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()

	ctx := t.Context()
	env := e2e.NewEnv(ctx, t, cli, store)
	signer := pgpfixture.NewSigner(t)
	sc := registryScenario{
		env:     env,
		api:     pluginAPI(env),
		signer:  signer,
		address: env.RegistryAddress(providerName),
		good:    buildProvider(t, signer, "1.0.0"),
	}
	sc.api.addKey(ctx, t, signer)
	newer := buildProvider(t, signer, "1.1.0")

	releases := []registryProvider{sc.good, newer}
	for i := range releases {
		p := &releases[i]
		if resp := sc.api.publish(ctx, t, *p, p.asBuilt()); resp.Status != http.StatusOK {
			t.Fatalf("publish %s returned %d, want 200", p.version, resp.Status)
		}
	}

	// Keep the size and the published digest. Only the stored bytes change.
	damaged := bytes.Clone(newer.archive)
	damaged[0] ^= 1
	env.CorruptRegistryBlob(ctx, t, newer.archiveSHA(), damaged)

	config := fmt.Sprintf(registryConfig, sc.address, ">= 1.0")
	first := env.WriteRegistryProject(t, "project-damaged", config)
	const failed = "registry init with a damaged archive"

	refusal := failStep(failed, func(r e2e.Result) error {
		if r.ExitCode != 1 || strings.Contains(r.Stdout, "Installed "+sc.address) {
			return fmt.Errorf("%w: want exit 1 without a provider installation", errUnexpected)
		}

		return sc.checkProviderSelection(failed, newer, sc.good.version, http.StatusInternalServerError)
	}, "init", "-input=false", "-no-color")
	// The CLI can include the signed file address in a diagnostic.
	refusal.Redact = true
	env.StepIn(ctx, t, first, refusal)

	path := "/providers/" + providerName + "/versions/" + newer.version
	got := sc.api.call(ctx, t, http.MethodGet, path, "")
	if got.Status != http.StatusOK || !strings.Contains(got.Body, `"served":false`) ||
		!strings.Contains(got.Body, `"notServedReason":"file_corrupt"`) ||
		!strings.Contains(got.Body, `"corruptFiles":["`+newer.archiveSHA()+`"]`) {
		t.Fatal("the release does not show the flag for the damaged archive")
	}

	// A new directory shares neither the lock file nor the installed provider.
	fresh := env.WriteRegistryProject(t, "project-after-flag", config)
	const next = "registry init after the archive flag"

	install := step(next, func(r e2e.Result) error {
		if err := sc.checkInit(next, fresh, sc.good)(r); err != nil {
			return fmt.Errorf("%w: want a signed install and the healthy archive hash", errUnexpected)
		}

		return sc.checkProviderSelection(next, sc.good, newer.version, http.StatusOK)
	}, "init", "-input=false", "-no-color")
	install.Redact = true
	env.StepIn(ctx, t, fresh, install)
}

// checkProviderSelection checks the CLI's own responses before the step
// redacts them. A cached provider cannot satisfy the archive request.
func (sc *registryScenario) checkProviderSelection(
	name string, selected registryProvider, other string, status int,
) error {
	base := "/v1/providers/" + e2e.Namespace + "/" + providerName + "/"
	download := "/download/linux/amd64"
	archive := base + selected.version + "/files/" + selected.archiveSHA()
	entries := stepEntries(sc.env, name)
	if len(providerGETs(entries, base+other+download)) != 0 {
		return fmt.Errorf("%w: unexpected download of %s", errUnexpected, other)
	}

	want := []string{sc.good.version}
	if status == http.StatusInternalServerError {
		want = append(want, selected.version)
	}

	index := providerGETs(entries, base+"versions")
	if len(index) != 1 || !providerIndexMatches(index[0], want) {
		return fmt.Errorf("%w: unexpected provider index during %s", errUnexpected, name)
	}

	doc := providerGETs(entries, base+selected.version+download)
	if len(doc) != 1 || doc[0].Status != http.StatusOK {
		return fmt.Errorf("%w: missing download document for %s", errUnexpected, selected.version)
	}

	files := providerGETs(entries, archive)
	if len(files) == 0 {
		return fmt.Errorf("%w: missing archive request for %s", errUnexpected, selected.version)
	}

	for _, file := range files {
		if file.Status != status {
			return fmt.Errorf("%w: archive returned %d, want %d", errUnexpected, file.Status, status)
		}
		// A retry after the first integrity failure sees the flag.
		if status == http.StatusInternalServerError {
			status = http.StatusNotFound
		}
	}

	return nil
}

func providerGETs(entries []e2e.Entry, path string) []*e2e.Entry {
	var matches []*e2e.Entry
	for i := range entries {
		if entries[i].Method == http.MethodGet && entries[i].Path == path {
			matches = append(matches, &entries[i])
		}
	}

	return matches
}

type tofuIntegrityProviderVersion struct {
	Version string `json:"version"`
}

func providerIndexMatches(req *e2e.Entry, want []string) bool {
	var index struct {
		Versions []tofuIntegrityProviderVersion `json:"versions"`
	}

	if req.Status != http.StatusOK || req.ResponseCut || json.Unmarshal([]byte(req.ResponseBody), &index) != nil {
		return false
	}

	got := make([]string, 0, len(index.Versions))
	for _, v := range index.Versions {
		got = append(got, v.Version)
	}
	slices.Sort(got)

	return slices.Equal(got, want)
}
