package run_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// profileSecret is the secret of the profile in these tests.
const profileSecret = "s3cret-of-the-profile"

// tofuScript is a program named tofu that shows its arguments, the variable
// REGION and the values file.
const tofuScript = `#!/bin/sh
echo "args=$*"
echo "region=$REGION"
for a in "$@"; do
  case "$a" in
  -var-file=*)
    f="${a#-var-file=}"
    echo "file=$f"
    find "$f" -prune -perm 0600 -exec echo mode=600 \;
    cat "$f"
    echo ;;
  esac
done
`

// profileCredentials returns an answer with one variable, the values and their
// secret.
func profileCredentials() protocol.CredentialsResponse {
	return protocol.CredentialsResponse{
		Withheld: nil,
		Token:    stubBearer(), ExpiresAt: credentialExpiry(), Git: nil, Files: nil,
		Variables: []protocol.CredentialVariable{{Name: "REGION", Value: "eu-1"}},
		Values:    json.RawMessage(`{"password":"` + profileSecret + `","size":3}`),
		Secrets:   [][]byte{[]byte(profileSecret)},
		Profiles:  jobProfiles(),
	}
}

// jobProfiles returns the profiles of the job in these tests.
func jobProfiles() []protocol.AssignmentProfile {
	return []protocol.AssignmentProfile{{Name: "app\r\nfake line", Revision: 3}}
}

// runTofu runs one tool step with the arguments args of the program tofu, and
// returns the fake server and the directory of the memory volume.
func runTofu(t *testing.T, creds protocol.CredentialsResponse, takes bool, env map[string]string, args ...string,
) (*fakeServer, string) {
	t.Helper()

	bin := t.TempDir()
	// #nosec G306 -- the step runs the script.
	if err := os.WriteFile(filepath.Join(bin, "tofu"), []byte(tofuScript), 0o755); err != nil {
		t.Fatal(err)
	}

	s := step("plan", append([]string{"tofu"}, args...)...)
	s.Role, s.TakesValues, s.Env = string(job.RoleTool), takes, env

	f := newFake(s)
	f.assignment.Profiles = jobProfiles()
	f.credentials = func(string) *session.Response { return answer(200, &creds) }

	rc := config(t, f)
	rc.Path = bin + string(os.PathListSeparator) + rc.Path
	wantExit(t, rc, launcher.ExitOK)

	return f, rc.SecretsDir
}

// TestProfileDelivery proves that a step of OpenTofu gets the variables and the
// values of its profiles, that the log hides the secret, and that the file is
// gone after the step.
func TestProfileDelivery(t *testing.T) {
	t.Parallel()

	creds := profileCredentials()
	creds.Withheld = []string{"exports.files.a\nfake line"}
	f, volume := runTofu(t, creds, true, nil, "plan", "-input=false")

	log := f.log("plan")
	if f.finish == nil || !f.finish.Succeeded {
		t.Fatalf("finish = %+v, want success; log %q", f.finish, log)
	}

	for _, want := range []string{
		"args=plan -var-file=" + volume, "/" + launcher.FileProfileValues + " -input=false\n", "region=eu-1\n",
		"mode=600\n", `{"password":"` + launcher.MaskText + `","size":3}`,
		`the step uses revision 3 of profile "app??fake line"`,
		"the step does not get exports.files.a?fake line of the profile: it needs a secret of the other phase\n",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("log = %q, want %q", log, want)
		}
	}

	if strings.Contains(log, profileSecret) {
		t.Error("the log holds the secret of the profile")
	}

	left, err := filepath.Glob(filepath.Join(volume, "*", "*", launcher.FileProfileValues))
	if err != nil || len(left) != 0 {
		t.Errorf("values files after the step = %q, %v, want none", left, err)
	}
}

// TestProfileValuesNotTaken proves that a step without the mark runs with no file,
// and that its log says so.
func TestProfileValuesNotTaken(t *testing.T) {
	t.Parallel()

	f, _ := runTofu(t, profileCredentials(), false, nil, "init")

	log := f.log("plan")
	if !strings.Contains(log, "args=init\n") || !strings.Contains(log, "this step does not take them") {
		t.Errorf("log = %q, want the arguments with no file and a note", log)
	}
}

// TestProfileDeliveryRefused gives the launcher answers that a correct server
// never gives. Each stops the step before its program starts, and no text shows a
// value.
func TestProfileDeliveryRefused(t *testing.T) {
	t.Parallel()

	variable := func(name, value string) func(*protocol.CredentialsResponse) {
		return func(c *protocol.CredentialsResponse) {
			c.Variables = append(c.Variables, protocol.CredentialVariable{Name: name, Value: value})
		}
	}

	for name, c := range map[string]struct {
		change func(*protocol.CredentialsResponse)
		env    map[string]string
		arg    string
		want   string
	}{
		"a variable of the loader": {variable("LD_PRELOAD", profileSecret), nil, "plan", "LD_PRELOAD"},
		"a name with a line":       {variable("A\nB", profileSecret), nil, "plan", "not a variable name"},
		"a NUL byte":               {variable("A", profileSecret+"\x00"), nil, "plan", "variable A"},
		"a long value":             {variable("A", strings.Repeat("x", 32<<10+1)), nil, "plan", "variable A"},
		"a variable twice":         {variable("REGION", profileSecret), nil, "plan", "REGION is set twice"},
		"a variable of the step": {
			func(*protocol.CredentialsResponse) {},
			map[string]string{"REGION": "us"},
			"plan",
			"the profile and the step plan set the variable REGION",
		},
		"too many variables": {
			func(c *protocol.CredentialsResponse) { c.Variables = make([]protocol.CredentialVariable, 257) },
			nil, "plan", "257 variables",
		},
		"values that are a list": {
			func(c *protocol.CredentialsResponse) { c.Values = json.RawMessage(`["` + profileSecret + `"]`) },
			nil, "plan", "not one JSON object",
		},
		"values over the limit": {
			func(c *protocol.CredentialsResponse) {
				c.Values = json.RawMessage(`{"a":"` + strings.Repeat("x", 64<<10) + `"}`)
			}, nil, "plan", "more than 65536 bytes",
		},
		"a secret that no mask holds": {
			func(c *protocol.CredentialsResponse) {
				c.Secrets = append(c.Secrets, make([]byte, launcher.MaxMaskLen+1))
			},
			nil, "plan", "mask secret 1",
		},
		"values that are null": {
			func(c *protocol.CredentialsResponse) { c.Values = json.RawMessage(`null`) },
			nil, "plan", "not one JSON object",
		},
		"no profile": {
			func(c *protocol.CredentialsResponse) {
				c.Files, c.Variables, c.Values, c.Secrets, c.Profiles = nil, nil, nil, nil, nil
			},
			nil, "plan", "the server did not open the profiles of the job",
		},
		"another revision": {
			func(c *protocol.CredentialsResponse) { c.Profiles[0].Revision = 2 },
			nil, "plan", "the server did not open the profiles of the job",
		},
		"the mark on another command": {func(*protocol.CredentialsResponse) {}, nil, "init", "no command of OpenTofu"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			creds := profileCredentials()
			c.change(&creds)

			f, _ := runTofu(t, creds, true, c.env, c.arg)

			log := f.log("plan")
			if f.finish == nil || f.finish.Succeeded || strings.Contains(log, "args=") {
				t.Fatalf("finish = %+v, want a refused step; log %q", f.finish, log)
			}

			if !strings.Contains(f.finish.Message, c.want) {
				t.Errorf("reason = %q, want %q", f.finish.Message, c.want)
			}

			if strings.Contains(log+f.finish.Message, profileSecret) {
				t.Error("the reason or the log holds a value")
			}
		})
	}
}
