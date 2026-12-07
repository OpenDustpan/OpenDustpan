package profile_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// filesDoc returns a document whose values hold one secret and whose
// exports.files map is body, indented by four spaces.
func filesDoc(body string) string {
	return `schemaVersion: 1
values:
  gcp:
    key: { $secret: example-key-json }
exports:
  files:
` + body
}

// manyFilesDoc returns a document with n files, all of one variable.
func manyFilesDoc(n int) string {
	var sb strings.Builder

	for i := range n {
		fmt.Fprintf(&sb, "    f%03d.json:\n      variable: KUBECONFIG\n      content: ${ values.gcp.key }\n", i)
	}

	return filesDoc(sb.String())
}

func TestParseExportsFiles(t *testing.T) {
	t.Parallel()

	const good = "    gcp-key.json:\n      variable: GOOGLE_APPLICATION_CREDENTIALS\n      content: ${ values.gcp.key }\n"

	longName := strings.Repeat("a", 64)

	tests := []struct {
		name string
		doc  string
		// file is the file name that the message must hold, or empty.
		file string
		want error
	}{
		{"the example of the design", filesDoc(good), "", nil},
		{"a name of 63 bytes", filesDoc("    " + strings.Repeat("a", 63) + ":\n      variable: KUBECONFIG\n      content: ${ values.gcp.key }\n"), "", nil},
		{"variable LD_PRELOAD", filesDoc(strings.Replace(good, "GOOGLE_APPLICATION_CREDENTIALS", "LD_PRELOAD", 1)), "gcp-key.json", profile.ErrInvalid},
		{"variable DUSTPAN_HELPER_SOCKET", filesDoc(strings.Replace(good, "GOOGLE_APPLICATION_CREDENTIALS", "DUSTPAN_HELPER_SOCKET", 1)), "gcp-key.json", profile.ErrInvalid},
		{"no variable", filesDoc("    gcp-key.json:\n      content: ${ values.gcp.key }\n"), "gcp-key.json", profile.ErrInvalid},
		{"no content", filesDoc("    gcp-key.json:\n      variable: KUBECONFIG\n"), "gcp-key.json", profile.ErrInvalid},
		{"an unknown key", filesDoc(good + "      mode: 0777\n"), "gcp-key.json", profile.ErrInvalid},
		{"a literal content", filesDoc("    gcp-key.json:\n      variable: KUBECONFIG\n      content: literal\n"), "gcp-key.json", profile.ErrInvalid},
		{"content with text around a reference", filesDoc("    gcp-key.json:\n      variable: KUBECONFIG\n      content: \"x ${ values.gcp.key }\"\n"), "gcp-key.json", profile.ErrInvalid},
		{"two entries with one variable", filesDoc(good + "    other.json:\n      variable: GOOGLE_APPLICATION_CREDENTIALS\n      content: ${ values.gcp.key }\n"), "", profile.ErrInvalid},
		{"file name ../x", filesDoc("    \"../x\":\n      variable: KUBECONFIG\n      content: ${ values.gcp.key }\n"), "../x", profile.ErrInvalid},
		{"file name A.json", filesDoc("    A.json:\n      variable: KUBECONFIG\n      content: ${ values.gcp.key }\n"), "A.json", profile.ErrInvalid},
		{"file name of 64 bytes", filesDoc("    " + longName + ":\n      variable: KUBECONFIG\n      content: ${ values.gcp.key }\n"), longName, profile.ErrInvalid},
		{"65 entries", manyFilesDoc(65), "", profile.ErrInvalid},
		{"files as a list", filesDoc("    - gcp-key.json\n"), "", profile.ErrInvalid},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := profile.ParseDocument([]byte(tc.doc))
			if tc.want == nil {
				if err != nil {
					t.Fatalf("error = %v, want nil", err)
				}

				return
			}

			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}

			if tc.file != "" && !strings.Contains(err.Error(), tc.file) {
				t.Fatalf("error %q does not name the file %q", err, tc.file)
			}
		})
	}
}
