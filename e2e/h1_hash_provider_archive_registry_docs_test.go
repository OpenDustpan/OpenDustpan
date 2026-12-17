//go:build e2e

package e2e_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
)

const publishGuidePage = "docs/guides/registry-publish.md"

// TestRegistryPublishGuideCommands reads the sh blocks of the publish guide and
// sends the request of each curl command to the test server: a limits read, four uploads, a
// publish that the server refuses because the stated protocols differ from the
// manifest file, four uploads again, and the publish that works. Then the real OpenTofu CLI runs
// the init command of the guide. The test changes only the host, the namespace,
// the token, the upload tokens and the file bytes. A command that the test does
// not know fails the test.
func TestRegistryPublishGuideCommands(t *testing.T) {
	t.Parallel()

	tool := e2e.OpenTofu()

	if runtime.GOOS != "linux" {
		t.Skipf("the OpenTofu suite needs Linux, not %s", runtime.GOOS)
	}

	commands := publishGuideCommands(t)
	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, label := range tool.Versions() {
		t.Run(label, func(t *testing.T) {
			t.Parallel()

			installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
			defer cancel()

			cli, installErr := fetcher.Install(installCtx, tool, label)
			if installErr != nil {
				t.Fatalf("install %s %s: %v", tool.Name, label, installErr)
			}

			for _, db := range databases {
				t.Run(string(db), func(t *testing.T) {
					t.Parallel()
					runPublishGuideOnStore(t, cli, db, commands)
				})
			}
		})
	}
}

// publishGuideCommands returns the curl commands of the sh blocks of the guide.
func publishGuideCommands(t *testing.T) []guideCurl {
	t.Helper()

	raw, err := os.ReadFile("../" + publishGuidePage)
	if err != nil {
		t.Fatalf("read %s: %v", publishGuidePage, err)
	}

	var commands []guideCurl

	for _, block := range guideShBlock.FindAllStringSubmatch(string(raw), -1) {
		for line := range strings.SplitSeq(strings.ReplaceAll(block[1], "\\\n", " "), "\n") {
			if strings.TrimSpace(line) != "" {
				commands = append(commands, parseGuideCurl(t, line))
			}
		}
	}

	if len(commands) != 11 {
		t.Fatalf("%s holds %d curl commands, want 11", publishGuidePage, len(commands))
	}

	const limitsURL = "https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/limits"
	if commands[0].method != http.MethodGet || commands[0].url != limitsURL {
		t.Fatalf("%s must read the publish limits before the first upload", publishGuidePage)
	}

	return commands
}

// runPublishGuideOnStore sends each command of the guide to a server on the
// store, and then installs the published provider.
func runPublishGuideOnStore(t *testing.T, cli e2e.Install, db e2e.Store, commands []guideCurl) {
	t.Helper()

	if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()
	env := e2e.NewEnv(ctx, t, cli, db)
	signer := pgpfixture.NewSigner(t)
	api := registryAPI{env: env, base: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/registry"}
	api.addKey(ctx, t, signer)

	release := buildProvider(t, signer, "1.0.0")
	tokens := map[string]string{}

	for _, c := range commands {
		sendPublishGuideCommand(t, env, release, c, tokens)
	}

	address := env.RegistryAddress(providerName)
	dir := env.WriteRegistryProject(t, "project-guide", fmt.Sprintf(registryConfig, address, "1.0.0"))

	const name = "guide init"

	sc := &registryScenario{env: env, api: api, signer: signer, address: address, good: release}
	env.StepIn(ctx, t, dir, step(name, sc.checkInit(name, dir, release), "init", "-input=false", "-no-color"))
}

// guideFileBytes returns the bytes of the file that an upload command names,
// and the placeholder of its upload token in the publish commands.
func guideFileBytes(t *testing.T, release registryProvider, file string) ([]byte, string) {
	t.Helper()

	switch {
	case file == release.sumsName()+".sig":
		return release.signature, "<signature-token>"
	case file == release.sumsName():
		return release.sums, "<sums-token>"
	case file == release.archiveName:
		return release.archive, "<archive-token>"
	case file == release.manifestName():
		return release.manifest, "<manifest-token>"
	default:
		t.Fatalf("the guide uploads the file %q, which the test does not know", file)

		return nil, ""
	}
}

// sendPublishGuideCommand sends the request of c. An upload stores its token in
// tokens under its placeholder. The publish that states protocols 6.0 must
// answer 400 registry.invalid; every other command must answer 2xx.
func sendPublishGuideCommand(
	t *testing.T, env *e2e.Env, release registryProvider, c guideCurl, tokens map[string]string,
) {
	t.Helper()

	tokenVar := guideTokenVariable(t, c)

	sub := strings.NewReplacer(
		"https://dustpan.example.com", "", "/namespaces/acme/", "/namespaces/"+e2e.Namespace+"/",
		"<sums-token>", tokens["<sums-token>"], "<signature-token>", tokens["<signature-token>"],
		"<archive-token>", tokens["<archive-token>"], "<manifest-token>", tokens["<manifest-token>"],
		tokenVar, env.TokenA(),
	).Replace

	path, body := sub(c.url), sub(c.data)
	if strings.ContainsAny(path+body, "$<>") || strings.Contains(path, "example.com") {
		t.Fatalf("the command %q holds a value that the test does not replace: %q %q", c.url, path, body)
	}

	headers := make(map[string]string, len(c.header))
	for name, value := range c.header {
		headers[name] = sub(value)
	}

	isUpload := strings.HasSuffix(path, "/uploads")
	placeholder := ""

	if isUpload {
		var data []byte

		data, placeholder = guideFileBytes(t, release, c.archive)
		body = string(data)
	}

	want, wantCode := http.StatusOK, ""

	switch {
	case isUpload:
		want = http.StatusCreated
	case strings.Contains(body, `"protocols": ["6.0"]`):
		want, wantCode = http.StatusBadRequest, "registry.invalid"
	default:
	}

	var answer string

	env.APIStepWithHeaders(t.Context(), t, e2e.APIStepSpec{
		Name: c.method + " " + path + " " + c.archive, Method: c.method, Path: path, Body: body, Want: want,
		UserAgent: "", Scheme: "token",
		Check: func(got string) error {
			answer = got

			if !strings.Contains(got, wantCode) {
				return fmt.Errorf("%w: the answer %q lacks %q", errUnexpected, got, wantCode)
			}

			return nil
		},
	}, headers)

	if isUpload {
		tokens[placeholder] = uploadToken(t, answer)
	}
}
