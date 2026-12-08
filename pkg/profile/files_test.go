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

// fileEntry returns one entry of exports.files with the file name, the
// variable and the content, indented for filesDoc.
func fileEntry(name, variable, content string) string {
	return "    " + name + ":\n      variable: " + variable + "\n      content: " + content + "\n"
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

	const (
		gcpVar = "GOOGLE_APPLICATION_CREDENTIALS"
		key    = "gcp-key.json"
		ref    = "${ values.gcp.key }"
	)

	good := fileEntry(key, gcpVar, ref)
	longName := strings.Repeat("a", 64)

	tests := []struct {
		name string
		doc  string
		// file is the file name that the message must hold, or empty.
		file string
		want error
	}{
		{"the example of the design", filesDoc(good), "", nil},
		{"a name of 63 bytes", filesDoc(fileEntry(strings.Repeat("a", 63), "KUBECONFIG", ref)), "", nil},
		{"variable LD_PRELOAD", filesDoc(fileEntry(key, "LD_PRELOAD", ref)), key, profile.ErrInvalid},
		{
			"variable DUSTPAN_HELPER_SOCKET",
			filesDoc(fileEntry(key, "DUSTPAN_HELPER_SOCKET", ref)), key, profile.ErrInvalid,
		},
		{"no variable", filesDoc("    gcp-key.json:\n      content: " + ref + "\n"), key, profile.ErrInvalid},
		{"no content", filesDoc("    gcp-key.json:\n      variable: KUBECONFIG\n"), key, profile.ErrInvalid},
		{"an unknown key", filesDoc(good + "      mode: 0777\n"), key, profile.ErrInvalid},
		{"a literal content", filesDoc(fileEntry(key, "KUBECONFIG", "literal")), key, profile.ErrInvalid},
		{
			"content with text around a reference",
			filesDoc(fileEntry(key, "KUBECONFIG", `"x `+ref+`"`)), key, profile.ErrInvalid,
		},
		{
			"two entries with one variable",
			filesDoc(good + fileEntry("other.json", gcpVar, ref)), "", profile.ErrInvalid,
		},
		{"file name ../x", filesDoc(fileEntry(`"../x"`, "KUBECONFIG", ref)), "../x", profile.ErrInvalid},
		{"file name A.json", filesDoc(fileEntry("A.json", "KUBECONFIG", ref)), "A.json", profile.ErrInvalid},
		{"file name of 64 bytes", filesDoc(fileEntry(longName, "KUBECONFIG", ref)), longName, profile.ErrInvalid},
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
