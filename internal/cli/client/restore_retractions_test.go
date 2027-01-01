package client_test

import (
	"bytes"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli/client"
)

// TestRestorePrintsTheRetractions proves that the command prints each profile
// revision that somebody retracted after the backup, the tags that the server
// refuses, and the command that moves one. The test sets the admin token, so
// it cannot run in parallel.
func TestRestorePrintsTheRetractions(t *testing.T) {
	t.Setenv(client.AdminTokenEnvVar, "test-token")

	const revision = `{"namespace":"acme","profile":"prf-a1","profileName":"team/app","revision":2,`

	move := `curl -q -fsS -H @access.header -X PUT -d '{"revision": %}' ` +
		`"$server/api/dustpan/v1/namespaces/acme/profiles/prf-a1/tags/canary"`

	for _, tc := range []struct {
		name, revision string
		want, not      []string
	}{
		{
			name: "another replacement",
			revision: revision + `"retracted":true,"newest":true,"replacement":1,"replacementChanged":true,` +
				`"replacementBefore":3,"tags":["canary","stable"]}`,
			want: []string{
				"retracted after the backup: 1 profile revisions stay retracted (1 with another replacement or none), " +
					"2 tags are refused, 1 revisions are not retracted\n",
				"  revision 2 of profile team/app (prf-a1) in acme stays retracted, replacement 1 in place of 3\n",
				"each open of the profile fails: roll back to revision 1\n",
				"refused tags: canary, stable\n", strings.Replace(move, "%", "1", 1), "and 1 more, see the audit log",
			},
			not: []string{"save a new revision"},
		},
		{
			name: "no replacement",
			revision: revision + `"retracted":true,"newest":true,"replacementChanged":true,"replacementBefore":3,` +
				`"tags":["canary"]}`,
			want: []string{
				"stays retracted, with no replacement in place of 3\n",
				"no other revision can be used: save a new revision\n", strings.Replace(move, "%", "<revision>", 1),
			},
			not: []string{"roll back"},
		},
		{
			name: "another number",
			revision: revision + `"revisionBefore":4,"retracted":true,"newest":false,"replacement":1,` +
				`"replacementChanged":true,"replacementBefore":3}`,
			want: []string{"revision 2 of profile team/app (prf-a1) in acme, which was revision 4 before the restore, " +
				"stays retracted, replacement 1 in place of 3\n"},
			not: []string{"curl"},
		},
		{
			name: "another number with the same replacement",
			revision: revision + `"revisionBefore":4,"retracted":true,"newest":false,"replacement":1,` +
				`"replacementChanged":true,"replacementBefore":1}`,
			want: []string{"stays retracted, replacement 1\n"},
			not:  []string{"in place of 1"},
		},
		{
			name:     "another document",
			revision: revision + `"retracted":false,"newest":false,"replacementChanged":false}`,
			want:     []string{"is not retracted: the backup holds another document with this number."},
			not:      []string{"stays retracted,", "curl"},
		},
		{
			name: "hostile texts",
			revision: `{"namespace":"a$(id)","profile":"prf-a1\"; id; \"","profileName":"a\u001b[2J\nb","revision":2,` +
				`"retracted":true,"newest":false,"replacement":1,"replacementChanged":false,"tags":["x\"; id"]}`,
			want: []string{"stays retracted, replacement 1\n"}, not: []string{"curl", "\x1b", "a\nb"},
		},
	} {
		srv := serveRestoreAnswer(t, "succeeded", `,"retractions":{"kept":1,"changedReplacements":1,"refusedTags":2,`+
			`"otherDocuments":1,"revisions":[`+tc.revision+`]}`)

		var stdout, stderr bytes.Buffer

		err := client.RestoreCommand(
			t.Context(), []string{"--server", srv.URL, "--backup", "bkp-aaa"}, &stdout, &stderr,
		)
		if err != nil {
			t.Fatalf("%s: restore = %v", tc.name, err)
		}

		for _, want := range tc.want {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("%s: the output lacks %q:\n%s", tc.name, want, stdout.String())
			}
		}

		for _, not := range tc.not {
			if strings.Contains(stdout.String(), not) {
				t.Errorf("%s: the output holds %q:\n%s", tc.name, not, stdout.String())
			}
		}
	}
}
