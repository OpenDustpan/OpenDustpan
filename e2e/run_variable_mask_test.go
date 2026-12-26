//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/launcher"
)

// maskCode prints the variable in a resource and in an output.
const maskCode = `variable "v" {}
resource "terraform_data" "a" {
  input = var.v
}
output "v" {
  value = var.v
}
`

// TestOpenTofuPrintsNoRunVariable proves, for each version of OpenTofu, that the
// masks of a run variable match each form in which the CLI prints the value: in
// the plan, in the saved plan and in the JSON of the plan. The values hold the
// text LEAK in each part that is secret.
func TestOpenTofuPrintsNoRunVariable(t *testing.T) {
	t.Parallel()

	const key = `-----BEGIN KEY-----\n  LEAKline1\nLEAK\"line2 $${x}\n-----END KEY-----\n`

	values := map[string]string{
		"string":        `"LEAK one"`,
		"signs":         `"LEAK<&>\"$${x} %%{y}\\\t"`,
		"lines":         `"` + key + `"`,
		"JSON":          `"{\"type\":\"LEAKtype\",\"private_key\":\"LEAK1\\nLEAK<2\\n\",\"a b\":[\"LEAK\\\"3\"]}"`,
		"JSON in lines": `"{\n  \"id\": \"LEAK<id\"\n}\n"`,
		"JSON and text": `"{\"k\":\"LEAKtrail\",\"n\":1e999} tail"`,
		"JSON lines":    `"{\"k\":\"LEAK1\"}\n{\"k\":\"LEAK2\"}\n"`,
		"object":        "{\n  a = [\"LEAK<a\", 5]\n  \"LEAK b\" = \"" + key + "\"\n}",
	}

	for _, version := range e2e.OpenTofu().Versions() {
		cli := installCLI(t, e2e.OpenTofu(), version)

		for name, value := range values {
			t.Run(version+"/"+name, func(t *testing.T) {
				t.Parallel()
				noRunVariable(t, cli, value)
			})
		}
	}
}

// maskErrorCode is code whose error message has the value of the variable in quotes.
const maskErrorCode = `variable "v" {}

output "n" {
  value = tonumber(var.v)
}
`

// TestOpenTofuErrorPrintsNoRunVariable proves that the masks match a value in the
// message of an error, in the JSON output. There the value has two layers of escapes.
func TestOpenTofuErrorPrintsNoRunVariable(t *testing.T) {
	t.Parallel()

	const value = `"<a href=\"LEAK\">&LEAK $${x}\\</a>"`

	for _, version := range e2e.OpenTofu().Versions() {
		cli := installCLI(t, e2e.OpenTofu(), version)

		t.Run(version, func(t *testing.T) {
			t.Parallel()

			dir, vars := maskDir(t, maskErrorCode, value)

			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()

			out, err := cleanCommand(ctx, dir, []string{"HOME=" + dir, "TF_IN_AUTOMATION=1"}, cli.Binary(),
				"plan", "-input=false", "-json", "-var-file=run.tfvars")
			if err == nil || !strings.Contains(out, `"@level":"error"`) || !strings.Contains(out, "LEAK") {
				t.Fatalf("the error does not print the value, so it proves nothing:\n%s", out)
			}

			if got := maskedText(t, vars, out); strings.Contains(got, "LEAK") {
				t.Errorf("the error shows a part of the value:\n%s", got)
			}
		})
	}
}

// maskDir returns a directory with code and a file with the variable v, and the texts
// to mask.
func maskDir(t *testing.T, code, value string) (string, *launcher.RunVariables) {
	t.Helper()

	vars, err := launcher.NewRunVariables([]launcher.RunVariable{{Name: "v", Value: value}})
	if err != nil {
		t.Fatalf("NewRunVariables: %v", err)
	}

	dir := t.TempDir()
	for name, content := range map[string][]byte{"main.tf": []byte(code), "run.tfvars": vars.File()} {
		if err = os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	return dir, vars
}

// noRunVariable runs the commands of a plan with the variable v, masks their
// output as the launcher does, and fails when a part of the value is left.
func noRunVariable(t *testing.T, cli e2e.Install, value string) {
	t.Helper()

	dir, vars := maskDir(t, maskCode, value)

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	for _, args := range [][]string{
		{"init", "-input=false", "-no-color"},
		{"plan", "-input=false", "-no-color", "-var-file=run.tfvars", "-out=tfplan"},
		{"plan", "-input=false", "-var-file=run.tfvars"},
		{"show", "-no-color", "tfplan"},
		{"show", "-json", "tfplan"},
	} {
		out, runErr := cleanCommand(ctx, dir, []string{"HOME=" + dir, "TF_IN_AUTOMATION=1"}, cli.Binary(), args...)
		if runErr != nil {
			t.Fatalf("tofu %v: %v\n%s", args, runErr, out)
		}

		if args[0] != "init" && !strings.Contains(out, "LEAK") {
			t.Errorf("tofu %v does not print the value, so it proves nothing", args)
		}

		if got := maskedText(t, vars, out); strings.Contains(got, "LEAK") {
			t.Errorf("tofu %v shows a part of the value:\n%s", args, got)
		}
	}
}

// maskedText returns out with the texts of vars masked.
func maskedText(t *testing.T, vars *launcher.RunVariables, out string) string {
	t.Helper()

	var got bytes.Buffer

	masker := launcher.NewMasker(func(p []byte) error {
		got.Write(p)

		return nil
	})

	for _, text := range vars.Texts() {
		if err := masker.Add([]byte(text)); err != nil {
			t.Fatalf("add a mask: %v", err)
		}
	}

	if err := masker.Mask([]byte(out)); err != nil {
		t.Fatalf("mask: %v", err)
	}

	if err := masker.Close(); err != nil {
		t.Fatalf("close the masker: %v", err)
	}

	return got.String()
}
