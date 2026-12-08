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
		// text is a part of the message that the error must hold, or empty.
		text string
	}{
		{"the example of the design", filesDoc(good), "", nil, ""},
		{"a name of 63 bytes", filesDoc(fileEntry(strings.Repeat("a", 63), "KUBECONFIG", ref)), "", nil, ""},
		{"variable LD_PRELOAD", filesDoc(fileEntry(key, "LD_PRELOAD", ref)), key, profile.ErrInvalid, ""},
		{
			"variable DUSTPAN_HELPER_SOCKET",
			filesDoc(fileEntry(key, "DUSTPAN_HELPER_SOCKET", ref)), key, profile.ErrInvalid, "",
		},
		{"no variable", filesDoc("    gcp-key.json:\n      content: " + ref + "\n"), key, profile.ErrInvalid, ""},
		{"no content", filesDoc("    gcp-key.json:\n      variable: KUBECONFIG\n"), key, profile.ErrInvalid, ""},
		{"an unknown key", filesDoc(good + "      mode: 0777\n"), key, profile.ErrInvalid, ""},
		{"a literal content", filesDoc(fileEntry(key, "KUBECONFIG", "literal")), key, profile.ErrInvalid, ""},
		{
			"content with text around a reference",
			filesDoc(fileEntry(key, "KUBECONFIG", `"x `+ref+`"`)), key, profile.ErrInvalid, "",
		},
		{
			"two entries with one variable",
			filesDoc(good + fileEntry("other.json", gcpVar, ref)), "", profile.ErrInvalid, "",
		},
		{"file name ../x", filesDoc(fileEntry(`"../x"`, "KUBECONFIG", ref)), "../x", profile.ErrInvalid, ""},
		{"file name A.json", filesDoc(fileEntry("A.json", "KUBECONFIG", ref)), "A.json", profile.ErrInvalid, ""},
		{"file name of 64 bytes", filesDoc(fileEntry(longName, "KUBECONFIG", ref)), longName, profile.ErrInvalid, ""},
		{"65 entries", manyFilesDoc(65), "", profile.ErrInvalid, "more than 64 files"},
		{
			"file name a..b",
			filesDoc(fileEntry("a..b", "KUBECONFIG", ref)), "a..b", profile.ErrInvalid, `do not use ".."`,
		},
		{
			"an entry that is a number",
			filesDoc("    gcp-key.json: 7\n"), key, profile.ErrInvalid, "must be a map with",
		},
		{
			"an entry that is a map of the wrong kind",
			filesDoc("    gcp-key.json:\n      variable: { a: b }\n      content: " + ref + "\n"),
			key, profile.ErrInvalid, `needs a "variable" of text`,
		},
		{
			"a content that is a map",
			filesDoc("    gcp-key.json:\n      variable: KUBECONFIG\n      content: { a: b }\n"),
			key, profile.ErrInvalid, "content must be text",
		},
		{
			"a content that is a number",
			filesDoc("    gcp-key.json:\n      variable: KUBECONFIG\n      content: 7\n"),
			key, profile.ErrInvalid, "content must be text",
		},
		{"files as a list", filesDoc("    - gcp-key.json\n"), "", profile.ErrInvalid, "must be a map"},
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

			checkFilesError(t, err, tc.want, tc.file, tc.text)
		})
	}
}

// checkFilesError checks that err is want, names the file when file is not
// empty, and holds text when text is not empty.
func checkFilesError(t *testing.T, err, want error, file, text string) {
	t.Helper()

	if !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}

	if file != "" && !strings.Contains(err.Error(), file) {
		t.Fatalf("error %q does not name the file %q", err, file)
	}

	if text != "" && !strings.Contains(err.Error(), text) {
		t.Fatalf("error %q does not hold %q", err, text)
	}
}
