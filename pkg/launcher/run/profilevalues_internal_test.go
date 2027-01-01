package run

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestMovesToolFiles names each variable that moves the files of a tool, with no help
// from the rule of the profiles.
func TestMovesToolFiles(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]bool{
		"XDG_DATA_HOME": true, "xdg_data_home": true, "PULUMI_CREDENTIALS_PATH": true, "AWS_REGION": false,
	} {
		if got := movesToolFiles(name); got != want {
			t.Errorf("movesToolFiles(%s) = %t, want %t", name, got, want)
		}
	}
}

// TestProfileVariablesCannotMoveToolFiles proves that the rule applies to the variables
// of a profile. The text tells its error from the one of the rule of the profiles.
func TestProfileVariablesCannotMoveToolFiles(t *testing.T) {
	t.Parallel()

	in := []protocol.CredentialVariable{{Name: "XDG_DATA_HOME", Value: "/tmp"}}

	err := addProfileVariables(new(protocol.Step), in, map[string]string{})
	if !errors.Is(err, ErrProfileValues) || !strings.Contains(fmt.Sprint(err), "moves the files of the tool") {
		t.Errorf("addProfileVariables = %v, want the error of the moved files", err)
	}
}

// TestKeepProfileMasks proves that the log of a later step hides each file and each
// secret of a tool step, each once.
func TestKeepProfileMasks(t *testing.T) {
	t.Parallel()

	creds := new(protocol.CredentialsResponse)
	creds.Files = []protocol.CredentialFile{{Name: "a", Content: []byte("whole file"), PathVariable: "A"}}
	creds.Secrets = [][]byte{[]byte("s3cret-value")}

	r := new(phaseRun)
	for range 2 {
		r.keepProfileMasks(creds)
	}

	if got := string(bytes.Join(r.profileMasks, []byte("|"))); got != "whole file|s3cret-value" {
		t.Errorf("masks = %q, want the file and the secret", got)
	}
}
