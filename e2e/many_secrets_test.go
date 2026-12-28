//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

const (
	manySecretsReportSuffix = "-many-secrets"
	// manySecrets is more than the CLI sends in one batch for the state, which is
	// 1,000 values. Some versions send all secrets of the config in one batch.
	manySecrets = 1100
	// fewConfigSecrets is the number of the config secrets for a CLI that decrypts
	// each of them with a request of its own.
	fewConfigSecrets = 100
)

// configSecrets returns the number of the config secrets for the CLI version.
// CLI 3.200.0 sends one request for each config secret when it reads the config,
// and six in an update. With 1,100 config secrets the update passed its time limit
// on a busy machine. That version sends batches for the state only, and the number
// of the secret outputs is the same for each version.
func configSecrets(version string) int {
	if version == "3.200.0" {
		return fewConfigSecrets
	}

	return manySecrets
}

// TestPulumiManySecrets proves that a stack with many secrets works on every
// Pulumi version in the matrix, below the limit of the values in one batch. It
// has 1,100 secret config values, or 100 for a CLI that decrypts them one by one.
// It runs an update that makes 1,100 secret outputs from them, and reads all
// values again from the config and the state.
func TestPulumiManySecrets(t *testing.T) {
	t.Parallel()

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	tool := e2e.Pulumi()

	for _, label := range tool.Versions() {
		t.Run(label, func(t *testing.T) {
			t.Parallel()

			installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
			defer cancel()

			cli, err := fetcher.Install(installCtx, tool, label)
			if err != nil {
				for _, db := range databases {
					writeReport(t, e2e.NotRun(tool.Name, label+manySecretsReportSuffix, db, err.Error(), false))
				}

				t.Fatalf("install %s %s: %v", tool.Name, label, err)
			}

			for _, db := range databases {
				t.Run(string(db), func(t *testing.T) {
					t.Parallel()
					runManySecrets(t, cli, db)
				})
			}
		})
	}
}

func runManySecrets(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()

	if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()
	env := e2e.NewEnv(ctx, t, cli, store)

	t.Cleanup(func() {
		run := e2e.NewRun(env)
		run.Label += manySecretsReportSuffix
		writeReport(t, run)
	})

	count := configSecrets(cli.Version)
	wantConfig, wantOutputs := map[string]string{}, map[string]string{}
	plain := make([][]byte, 0, count)

	var config, outputs strings.Builder

	for i := range count {
		key := fmt.Sprintf("k%d", i)
		wantConfig[key] = fmt.Sprintf("s3cr3t-%d", i)
		plain = append(plain, []byte(wantConfig[key]))

		fmt.Fprintf(&config, "  %s: {type: string, secret: true}\n", key)
	}

	// Each output has a value of its own, also when two outputs use one secret.
	for i := range manySecrets {
		key, source := fmt.Sprintf("o%d", i), fmt.Sprintf("k%d", i%count)
		wantOutputs[key] = fmt.Sprintf("%s-o%d", wantConfig[source], i)

		fmt.Fprintf(&outputs, "  %s: ${%s}-%s\n", key, source, key)
	}

	env.WritePulumiProject(t,
		"name: "+e2e.Project+"\nruntime: yaml\nconfig:\n"+config.String()+"outputs:\n"+outputs.String())

	env.Step(ctx, t, step("login", contains(env.URL), "login"))
	env.Step(
		ctx,
		t,
		step("stack init", nil, "stack", "init", fmt.Sprintf("%s/%s/%s", e2e.Namespace, e2e.Project, stackName)),
	)
	writeSecretConfig(ctx, t, env, plain)
	env.Step(ctx, t, secretStep("read many config secrets", func(r e2e.Result) error {
		var doc configSecretsDoc
		if err := json.Unmarshal([]byte(r.Stdout), &doc); err != nil {
			return fmt.Errorf("%w: decode the config: %w", errUnexpected, err)
		}

		got := map[string]string{}

		for full, entry := range doc {
			_, key, _ := strings.Cut(full, ":")
			got[key] = entry.Value
		}

		return sameSecrets(got, wantConfig)
	}, "config", "--show-secrets", "--json"))
	env.Step(ctx, t, secretStep("up with many secrets", nil, "up", "--yes", "--non-interactive", "--skip-preview"))
	env.Step(ctx, t, secretStep("read many secret outputs", func(r e2e.Result) error {
		got := map[string]string{}
		if err := json.Unmarshal([]byte(r.Stdout), &got); err != nil {
			return fmt.Errorf("%w: decode the outputs: %w", errUnexpected, err)
		}

		return sameSecrets(got, wantOutputs)
	}, "stack", "output", "--show-secrets", "--json"))
}

// writeSecretConfig writes the stack file with the value i of plain as the secret
// k<i>. The config command of the CLI makes one request for each value, which takes
// minutes for this number of values, so the test encrypts them in one batch.
func writeSecretConfig(ctx context.Context, t *testing.T, env *e2e.Env, plain [][]byte) {
	t.Helper()

	body, err := json.Marshal(map[string][][]byte{"plaintexts": plain})
	if err != nil {
		t.Fatal(err)
	}

	path := fmt.Sprintf("/api/stacks/%s/%s/%s/batch-encrypt", e2e.Namespace, e2e.Project, stackName)

	status, answer, err := env.APIStatus(ctx, http.MethodPost, path, string(body))
	if err != nil || status != http.StatusOK {
		t.Fatalf("batch-encrypt = %d, %v", status, err)
	}

	var got struct {
		Ciphertexts []string `json:"ciphertexts"`
	}
	if err := json.Unmarshal([]byte(answer), &got); err != nil || len(got.Ciphertexts) != len(plain) {
		t.Fatalf("batch-encrypt gives %d values, %v, want %d", len(got.Ciphertexts), err, len(plain))
	}

	var file strings.Builder

	file.WriteString("config:\n")

	for i, text := range got.Ciphertexts {
		fmt.Fprintf(&file, "  %s:k%d:\n    secure: %s\n", e2e.Project, i, text)
	}

	env.WriteFile(t, filepath.Join(env.ProjectDir(), "Pulumi."+stackName+".yaml"), file.String())
}

// secretStep is a step whose arguments and output stay out of the log and the
// report.
func secretStep(name string, check func(e2e.Result) error, args ...string) e2e.StepSpec {
	return e2e.StepSpec{Check: check, Name: name, Args: args, Env: nil, Stdin: "", Fail: false, Redact: true}
}

// sameSecrets compares two sets of secrets. The error names a key and no value.
func sameSecrets(got, want map[string]string) error {
	if len(got) != len(want) {
		return fmt.Errorf("%w: %d values, want %d", errUnexpected, len(got), len(want))
	}

	for key, value := range want {
		if got[key] != value {
			return fmt.Errorf("%w: the value of %s differs", errUnexpected, key)
		}
	}

	return nil
}
