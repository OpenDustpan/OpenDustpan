package charttest_test

import (
	"bytes"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// update rewrites the golden files.
//
//nolint:gochecknoglobals // A test flag is read once; passing it as a parameter adds nothing.
var update = flag.Bool("update", false, "write the golden files of testdata")

const chartDir = "../opendustpan"

// kubeVersion is the Kubernetes version of the renders. The default of helm
// template is older than the kubeVersion of Chart.yaml.
const kubeVersion = "1.35.0"

// result holds the output of one helm run.
type result struct {
	stdout string
	stderr string
	err    error
}

// TestTemplateGolden compares the output of helm template with the golden
// file of each values profile. Run `go test ./deploy/helm/charttest -update`
// to write the golden files after a change to the chart.
func TestTemplateGolden(t *testing.T) {
	t.Parallel()

	helm := requireHelm(t)

	tests := []struct {
		name   string
		values string // path from the chart directory
	}{
		{name: "minimal", values: "ci/minimal-values.yaml"},
		{name: "s3", values: "ci/s3-values.yaml"},
		{name: "tls-dir-backup", values: "ci/tls-dir-backup-values.yaml"},
		{name: "numeric-secret-key", values: "ci/numeric-secret-key-values.yaml"},
		{name: "ha", values: "ci/ha.yaml"},
		{name: "plain-http", values: "ci/plain-http-values.yaml"},
		{name: "insecure-database", values: "ci/insecure-database-values.yaml"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			args := []string{
				"template",
				"release",
				chartDir,
				"--kube-version",
				kubeVersion,
				"--namespace",
				"dustpan",
				"--values",
				filepath.Join(chartDir, tc.values),
			}

			res := run(t, helm, args)
			if res.err != nil {
				t.Fatalf("helm template: %v\n%s", res.err, res.stderr)
			}

			compareGolden(t, filepath.Join("testdata", tc.name+".golden.yaml"), res.stdout)
		})
	}
}

// TestNetworkPolicySelector checks that the NetworkPolicy selects the server
// and worker pods by component, and that no part of it selects the backup
// CronJob pods as its subject, because the backup client must reach the
// server and the policy limits egress of the pods it selects.
func TestNetworkPolicySelector(t *testing.T) {
	t.Parallel()

	helm := requireHelm(t)

	res := run(t, helm, []string{
		"template", "release", chartDir, "--kube-version", kubeVersion,
		"--namespace", "dustpan",
		"--values", filepath.Join(chartDir, "ci", "ha.yaml"),
		"--show-only", "templates/networkpolicy.yaml",
	})
	if res.err != nil {
		t.Fatalf("helm template: %v\n%s", res.err, res.stderr)
	}

	want := "  podSelector:\n    matchLabels:\n      app.kubernetes.io/name: opendustpan\n" +
		"      app.kubernetes.io/instance: release\n    matchExpressions:\n" +
		"      - key: app.kubernetes.io/component\n        operator: In\n        values:\n" +
		"          - server\n          - worker\n"
	if !strings.Contains(res.stdout, want) {
		t.Errorf("NetworkPolicy podSelector does not select component In [server, worker]:\n%s", res.stdout)
	}

	if !strings.Contains(res.stdout, "app.kubernetes.io/component: backup") {
		t.Errorf("NetworkPolicy ingress has no rule for the backup pods:\n%s", res.stdout)
	}
}

// TestTemplateRefused renders values that the chart refuses, and expects the
// helm error to name each setting that is wrong. The default values are one
// case: an install with no Secret names fails. Helm versions write the path
// of a schema error in different forms, so each wanted text is a group of
// forms, and one match of the group is enough.
func TestTemplateRefused(t *testing.T) {
	t.Parallel()

	helm := requireHelm(t)

	// A valid base: the three required Secret names and an https public URL.
	base := []string{
		"--set", "database.existingSecret.name=db",
		"--set", "keyEncryptionKey.existingSecret.name=kek",
		"--set", "adminToken.existingSecret.name=admin-token-secret",
		"--set", "server.publicURL=https://dustpan.example",
	}

	tests := []struct {
		name     string
		useBase  bool
		set      []string
		wantText [][]string
	}{
		{
			name:    "default values",
			useBase: false,
			set:     nil,
			wantText: [][]string{
				// Helm v3.18.6 and later write the path as a JSON pointer,
				// earlier versions write it with dots.
				{"/database/existingSecret/name", "database.existingSecret.name:"},
				{"/keyEncryptionKey/existingSecret/name", "keyEncryptionKey.existingSecret.name:"},
				{"/adminToken/existingSecret/name", "adminToken.existingSecret.name:"},
			},
		},
		{
			// Defense in depth: the template refuses an empty name when the
			// schema check is off.
			name:    "no admin token Secret without the schema check",
			useBase: true,
			set: []string{
				"--set", "adminToken.existingSecret.name=",
				"--skip-schema-validation",
			},
			wantText: [][]string{
				{"adminToken.existingSecret.name is empty"},
				{"kubectl create secret generic opendustpan-admin-token"},
			},
		},
		{
			name:    "database and key in one Secret and key",
			useBase: true,
			set: []string{
				"--set", "keyEncryptionKey.existingSecret.name=db",
				"--set", "keyEncryptionKey.existingSecret.key=database-url",
			},
			wantText: [][]string{{"name the same Secret and key"}},
		},
		{
			name:    "backup token is the admin token",
			useBase: true,
			set: []string{
				"--set", "backup.target.type=s3",
				"--set", "backup.target.s3.bucket=backup-bucket",
				"--set", "adminToken.existingSecret.name=adm",
				"--set", "backup.schedule.enabled=true",
				"--set", "backup.schedule.tokenSecret.name=adm",
				"--set", "backup.schedule.tokenSecret.key=admin-token",
			},
			wantText: [][]string{{"backup.schedule.tokenSecret names the same Secret and key"}},
		},
		{
			name:    "metrics token is the admin token",
			useBase: true,
			set: []string{
				"--set", "adminToken.existingSecret.name=adm",
				"--set", "metrics.serviceMonitor.enabled=true",
				"--set", "metrics.serviceMonitor.tokenSecret.name=adm",
				"--set", "metrics.serviceMonitor.tokenSecret.key=admin-token",
			},
			wantText: [][]string{{"metrics.serviceMonitor.tokenSecret names the same Secret and key"}},
		},
		{
			name:     "several replicas with the fs blob store",
			useBase:  true,
			set:      []string{"--set", "replicas=2"},
			wantText: [][]string{{"replicas is 2 and blobStore.type is fs"}},
		},
		{
			name:    "several replicas with a dir backup target",
			useBase: true,
			set: append(s3Blob(),
				"--set", "replicas=3",
				"--set", "backup.target.type=dir",
			),
			wantText: [][]string{{"replicas is 3 and backup.target.type is dir"}},
		},
		{
			name:    "several replicas with a file audit sink",
			useBase: true,
			set: append(s3Blob(),
				"--set", "replicas=2",
				"--set", "server.extraEnv[0].name=DUSTPAN_AUDIT_SINK",
				"--set-string", "server.extraEnv[0].value=blob:audit siem=file:/var/log/audit.log",
			),
			wantText: [][]string{{"server.extraEnv DUSTPAN_AUDIT_SINK has a file: sink"}},
		},
		{
			name:    "several replicas with a file log sink",
			useBase: true,
			set: append(s3Blob(),
				"--set", "replicas=2",
				"--set", "server.extraEnv[0].name=DUSTPAN_LOG_SINK",
				"--set-string", "server.extraEnv[0].value=file:/var/log/server.log",
			),
			wantText: [][]string{{"server.extraEnv DUSTPAN_LOG_SINK has a file: sink"}},
		},
		{
			name:    "several replicas with SQLite",
			useBase: true,
			set: append(s3Blob(),
				"--set", "replicas=2",
				"--set", "server.extraEnv[0].name=DUSTPAN_STATE_DATABASE",
				"--set-string", "server.extraEnv[0].value=sqlite:/data/state.db",
			),
			wantText: [][]string{{"starts with sqlite:"}},
		},
		{
			name:    "preStop wait not longer than the readiness period",
			useBase: true,
			set: append(s3Blob(),
				"--set", "replicas=2",
				"--set", "preStopSeconds=10",
			),
			wantText: [][]string{{"the preStop wait must be longer than probes.readiness.periodSeconds"}},
		},
		{
			name:    "grace period below the preStop wait, the drain and the shutdown timeout",
			useBase: true,
			set: append(s3Blob(),
				"--set", "replicas=2",
				"--set", "terminationGracePeriodSeconds=40",
			),
			wantText: [][]string{{"must be at least preStopSeconds (15) + 40"}},
		},
		{
			name:    "minAvailable not less than replicas",
			useBase: true,
			set: append(s3Blob(),
				"--set", "replicas=2",
				"--set", "podDisruptionBudget.minAvailable=2",
			),
			wantText: [][]string{{"podDisruptionBudget.minAvailable (2) must be less than replicas (2)"}},
		},
		{
			name:     "plain HTTP with no TLS, no https public URL and no opt-in",
			useBase:  true,
			set:      []string{"--set", "server.publicURL="},
			wantText: [][]string{{"serve refuses plain HTTP there"}, {"server.allowPlainHTTP"}},
		},
		{
			name:     "plain HTTP with an http public URL",
			useBase:  true,
			set:      []string{"--set", "server.publicURL=http://dustpan.example"},
			wantText: [][]string{{"Set server.publicURL to the https URL"}},
		},
		{
			name:    "an opt-in that is not a boolean",
			useBase: true,
			set: []string{
				"--set", "server.publicURL=",
				"--set-string", "server.allowPlainHTTP=yes",
			},
			wantText: [][]string{{"/server/allowPlainHTTP", "server.allowPlainHTTP:"}},
		},
		{
			// Defense in depth: the template refuses an opt-in that is not
			// the boolean true when the schema check is off.
			name:    "an opt-in that is not a boolean without the schema check",
			useBase: true,
			set: []string{
				"--set", "server.publicURL=",
				"--set-string", "server.allowPlainHTTP=yes",
				"--skip-schema-validation",
			},
			wantText: [][]string{{"serve refuses plain HTTP there"}},
		},
		{
			// Defense in depth: the template refuses an http public URL when
			// the schema check is off.
			name:    "an https text inside an http public URL without the schema check",
			useBase: true,
			set: []string{
				"--set", "server.publicURL=http://dustpan.example/https://x",
				"--skip-schema-validation",
			},
			wantText: [][]string{{"serve refuses plain HTTP there"}},
		},
		{
			name:     "worker with the fs blob store",
			useBase:  true,
			set:      []string{"--set", "worker.enabled=true"},
			wantText: [][]string{{"worker.enabled is true and blobStore.type is fs"}},
		},
		{
			name:    "worker with a dir backup target",
			useBase: true,
			set: append(s3Blob(),
				"--set", "worker.enabled=true",
				"--set", "backup.target.type=dir",
			),
			wantText: [][]string{{"worker.enabled is true and backup.target.type is dir"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			args := []string{"template", "release", chartDir, "--kube-version", kubeVersion}
			if tc.useBase {
				args = append(args, base...)
			}

			args = append(args, tc.set...)

			res := run(t, helm, args)
			if res.err == nil {
				t.Fatalf("helm template succeeded, want an error with %q", tc.wantText)
			}

			for _, forms := range tc.wantText {
				if !containsAny(res.stderr, forms) {
					t.Errorf("helm error = %q, want one of %q", res.stderr, forms)
				}
			}
		})
	}
}

// s3Blob returns the settings that move the blob store to a bucket, so that a
// case tests one refusal at a time.
func s3Blob() []string {
	return []string{
		"--set", "blobStore.type=s3",
		"--set", "blobStore.s3.bucket=state-bucket",
	}
}

// containsAny reports whether s contains at least one of texts.
func containsAny(s string, texts []string) bool {
	for _, text := range texts {
		if strings.Contains(s, text) {
			return true
		}
	}

	return false
}

func requireHelm(t *testing.T) string {
	t.Helper()

	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH: install it (https://helm.sh/docs/intro/install/) to run the chart tests")
	}

	//nolint:gosec // The binary is helm from PATH; the arguments are literals.
	out, err := exec.CommandContext(t.Context(), helm, "version", "--short").Output()
	if err != nil {
		t.Skipf("helm version failed: %v: install Helm 3 to run the chart tests", err)
	}

	if !strings.HasPrefix(strings.TrimSpace(string(out)), "v3.") {
		t.Skipf("helm version is %q: the chart tests need Helm 3 (v3.x)", strings.TrimSpace(string(out)))
	}

	return helm
}

func run(t *testing.T, bin string, args []string) result {
	t.Helper()

	var outBuf, errBuf bytes.Buffer

	//nolint:gosec // The binary is helm from PATH; the arguments are literals of this test.
	cmd := exec.CommandContext(t.Context(), bin, args...)
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	err := cmd.Run()

	return result{stdout: outBuf.String(), stderr: errBuf.String(), err: err}
}

func compareGolden(t *testing.T, path, got string) {
	t.Helper()

	if *update {
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatalf("write golden file: %v", err)
		}

		return
	}

	want, err := os.ReadFile(path) //nolint:gosec // The path is a literal name in testdata.
	if err != nil {
		t.Fatalf("read golden file %s: %v (run with -update to write it)", path, err)
	}

	if string(want) != got {
		t.Fatalf(
			"helm template output differs from %s: run `go test ./deploy/helm/charttest -update` and review the diff",
			path,
		)
	}
}
